// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// bankFetchError classifies a failed Teller call.
type bankFetchError int

const (
	bankFetchFailed bankFetchError = iota
	bankFetchDisconnected
	bankFetchAccountClosed
)

// tellerWebhook is a verified Teller webhook, reduced to what the feed uses.
type tellerWebhook struct {
	Type         string
	EnrollmentID string
	Reason       string
	AccountIDs   []string
}

// tellerAPI is what the bank feed needs from Teller. The real implementation
// wraps internal/teller; tests use a fake.
type tellerAPI interface {
	Accounts(ctx context.Context, token string) ([]bankfeed.TellerAccount, error)
	Transactions(ctx context.Context, token, accountID string, from, to time.Time) ([]bankfeed.TellerTransaction, error)
	Balance(ctx context.Context, token, accountID string) (bankfeed.TellerBalance, error)
	DeleteEnrollment(ctx context.Context, token string) error
	VerifyConnect(signatures []string, nonce, accessToken, userID, enrollmentID string) error
	VerifyWebhook(header string, body []byte, now time.Time) (tellerWebhook, error)
	// Classify tells a disconnected bank login and a closed account apart from
	// other failures.
	Classify(err error) (kind bankFetchError, reason string)
}

// bankLinkNonceTTL is how long a Teller Connect session may take.
const bankLinkNonceTTL = 30 * time.Minute

// bankRefetchDays widens each fetch back past the last import: pending rows
// can change date or id when they post.
const bankRefetchDays = 10

// BankFeedService serves the bank feed (docs/TELLER_BANK_FEED.md) and runs its
// background fetches.
type BankFeedService struct {
	store *Store
	cfg   Config
	api   tellerAPI
	log   *slog.Logger
	now   func() time.Time
	// async runs background fetches; tests run them inline.
	async func(func())

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func newBankFeedService(store *Store, cfg Config, api tellerAPI) *BankFeedService {
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	return &BankFeedService{store: store, cfg: cfg, api: api, log: log.With("component", "bankfeed"), now: time.Now,
		locks: map[string]*sync.Mutex{}, async: func(f func()) { go f() }}
}

func (s *BankFeedService) enabled() bool {
	return s != nil && s.store != nil && s.api != nil && s.cfg.Teller.Enabled()
}

// scope authenticates the caller and resolves the workspace it addresses.
func (s *BankFeedService) scope(ctx context.Context, ws backendrpc.BankWorkspace, write bool) (caller AuthUser, owner, workspace string, err error) {
	u, ok := AuthUserFromContext(ctx)
	if !ok || strings.TrimSpace(u.ID) == "" {
		return AuthUser{}, "", "", status.Error(codes.Unauthenticated, "authenticated user is required")
	}
	if !s.enabled() {
		return AuthUser{}, "", "", status.Error(codes.FailedPrecondition, "bank connections are not set up on this server")
	}
	if suspended, err := s.store.IsUserSuspended(u.ID); err != nil {
		return AuthUser{}, "", "", status.Error(codes.Internal, "account status check failed")
	} else if suspended {
		return AuthUser{}, "", "", status.Error(codes.PermissionDenied, "account is suspended")
	}
	workspace = strings.TrimSpace(ws.Workspace)
	if workspace == "" {
		return AuthUser{}, "", "", status.Error(codes.InvalidArgument, "workspace is required")
	}
	owner, err = resolveWorkspaceScope(ctx, s.cfg, s.store, u.ID, ws.Owner, workspace, write)
	if err != nil {
		return AuthUser{}, "", "", err
	}
	return u, owner, workspace, nil
}

// Status lists a workspace's bank connections. It answers Enabled=false
// instead of failing when the server has no Teller configuration.
func (s *BankFeedService) Status(ctx context.Context, req backendrpc.BankFeedStatusRequest) (backendrpc.BankFeedStatusResponse, error) {
	if s == nil || !s.cfg.Teller.Enabled() {
		if _, ok := AuthUserFromContext(ctx); !ok {
			return backendrpc.BankFeedStatusResponse{}, status.Error(codes.Unauthenticated, "authenticated user is required")
		}
		return backendrpc.BankFeedStatusResponse{}, nil
	}
	_, owner, workspace, err := s.scope(ctx, req.BankWorkspace, false)
	if err != nil {
		return backendrpc.BankFeedStatusResponse{}, err
	}
	inboxKey, hasKey, err := s.store.getBankInboxKey(ctx, owner, workspace)
	if err != nil {
		return backendrpc.BankFeedStatusResponse{}, status.Error(codes.Internal, "bank inbox lookup failed")
	}
	enrollments, err := s.store.listBankEnrollments(ctx, owner, workspace)
	if err != nil {
		return backendrpc.BankFeedStatusResponse{}, status.Error(codes.Internal, "bank connections lookup failed")
	}
	resp := backendrpc.BankFeedStatusResponse{Enabled: true, HasInboxKey: hasKey, InboxPublicKey: inboxKey, EnrollmentsLimit: s.cfg.Teller.EnrollmentLimit()}
	for _, e := range enrollments {
		conn, err := s.connection(ctx, e)
		if err != nil {
			return backendrpc.BankFeedStatusResponse{}, status.Error(codes.Internal, "bank accounts lookup failed")
		}
		resp.Connections = append(resp.Connections, conn)
	}
	if resp.EnrollmentsUsed, err = s.store.countBankEnrollments(ctx); err != nil {
		return backendrpc.BankFeedStatusResponse{}, status.Error(codes.Internal, "bank connections count failed")
	}
	return resp, nil
}

func (s *BankFeedService) connection(ctx context.Context, e bankEnrollment) (backendrpc.BankConnection, error) {
	accounts, err := s.store.listBankAccounts(ctx, e.EnrollmentID)
	if err != nil {
		return backendrpc.BankConnection{}, err
	}
	conn := backendrpc.BankConnection{EnrollmentID: e.EnrollmentID, Institution: e.Institution, Status: e.Status,
		StatusReason: e.StatusReason, CreatedAt: e.CreatedAt, LastSuccessAt: e.LastSuccessAt}
	for _, a := range accounts {
		conn.Accounts = append(conn.Accounts, backendrpc.BankAccount{AccountID: a.AccountID, Name: a.Name, Type: a.Type,
			Subtype: a.Subtype, Currency: a.Currency, LastFour: a.LastFour, Status: a.Status})
	}
	return conn, nil
}

// SetInboxKey registers the public key the workspace's devices open inbox
// items with. Items already waiting were sealed to the previous key and can no
// longer be opened, so they are dropped and the active connections fetched
// again; the import floor is untouched, so nothing they held is lost.
func (s *BankFeedService) SetInboxKey(ctx context.Context, req backendrpc.SetBankInboxKeyRequest) (backendrpc.SetBankInboxKeyResponse, error) {
	_, owner, workspace, err := s.scope(ctx, req.BankWorkspace, true)
	if err != nil {
		return backendrpc.SetBankInboxKeyResponse{}, err
	}
	if len(req.PublicKey) != 32 {
		return backendrpc.SetBankInboxKeyResponse{}, status.Error(codes.InvalidArgument, "inbox public key must be 32 bytes")
	}
	if _, _, err := bankfeed.SealInbox(req.PublicKey, owner, workspace, bankfeed.InboxPayload{}); err != nil {
		return backendrpc.SetBankInboxKeyResponse{}, status.Error(codes.InvalidArgument, "inbox public key is not a valid X25519 key")
	}
	current, ok, err := s.store.getBankInboxKey(ctx, owner, workspace)
	if err != nil {
		return backendrpc.SetBankInboxKeyResponse{}, status.Error(codes.Internal, "bank inbox lookup failed")
	}
	if ok && string(current) == string(req.PublicKey) {
		return backendrpc.SetBankInboxKeyResponse{}, nil
	}
	if err := s.store.putBankInboxKey(ctx, owner, workspace, req.PublicKey, s.now()); err != nil {
		return backendrpc.SetBankInboxKeyResponse{}, status.Error(codes.Internal, "bank inbox key could not be saved")
	}
	if ok {
		if err := s.store.clearBankInbox(ctx, owner, workspace); err != nil {
			return backendrpc.SetBankInboxKeyResponse{}, status.Error(codes.Internal, "bank inbox could not be cleared")
		}
	}
	// A first key, or a new one, means nothing waiting can be opened yet:
	// fetch again for it, from each login's import floor.
	bg := context.WithoutCancel(ctx)
	s.async(func() { s.refreshWorkspace(bg, owner, workspace, "", refreshForNewKey) })
	return backendrpc.SetBankInboxKeyResponse{}, nil
}

// bankLowConnections is how many of Teller's enrollments may be left before a
// new link must be confirmed.
const bankLowConnections = 5

// StartLink issues a single-use nonce for a Teller Connect session. A new
// link is refused once Teller's enrollment limit is reached, and needs
// UseLastConnections when only a few are left; a repair is always allowed.
func (s *BankFeedService) StartLink(ctx context.Context, req backendrpc.StartBankLinkRequest) (backendrpc.StartBankLinkResponse, error) {
	u, owner, workspace, err := s.scope(ctx, req.BankWorkspace, true)
	if err != nil {
		return backendrpc.StartBankLinkResponse{}, err
	}
	if req.RepairEnrollmentID != "" {
		if _, err := s.store.getBankEnrollment(ctx, owner, workspace, req.RepairEnrollmentID); err != nil {
			return backendrpc.StartBankLinkResponse{}, status.Error(codes.NotFound, "bank connection not found")
		}
	} else if limit := s.cfg.Teller.EnrollmentLimit(); limit > 0 {
		used, err := s.store.countBankEnrollments(ctx)
		if err != nil {
			return backendrpc.StartBankLinkResponse{}, status.Error(codes.Internal, "bank connections count failed")
		}
		switch {
		case used >= limit:
			return backendrpc.StartBankLinkResponse{}, status.Error(codes.ResourceExhausted, "this server has used all of its free bank connections")
		case limit-used <= bankLowConnections && !req.UseLastConnections:
			return backendrpc.StartBankLinkResponse{}, status.Error(codes.FailedPrecondition, "only a few free bank connections are left; confirm to use one")
		}
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return backendrpc.StartBankLinkResponse{}, status.Error(codes.Internal, "could not start the bank connection")
	}
	nonce := base64.RawURLEncoding.EncodeToString(raw)
	if err := s.store.putBankLinkNonce(ctx, nonce, owner, workspace, u.ID, s.now().Add(bankLinkNonceTTL)); err != nil {
		return backendrpc.StartBankLinkResponse{}, status.Error(codes.Internal, "could not start the bank connection")
	}
	return backendrpc.StartBankLinkResponse{ApplicationID: s.cfg.Teller.AppID, Environment: s.cfg.Teller.Env, Nonce: nonce}, nil
}

// CompleteLink verifies what Teller Connect returned, stores the connection
// and fetches it at once.
func (s *BankFeedService) CompleteLink(ctx context.Context, req backendrpc.CompleteBankLinkRequest) (backendrpc.CompleteBankLinkResponse, error) {
	u, owner, workspace, err := s.scope(ctx, req.BankWorkspace, true)
	if err != nil {
		return backendrpc.CompleteBankLinkResponse{}, err
	}
	if req.AccessToken == "" || req.EnrollmentID == "" || req.Nonce == "" {
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.InvalidArgument, "the bank connection is incomplete")
	}
	ok, err := s.store.consumeBankLinkNonce(ctx, req.Nonce, owner, workspace, u.ID, s.now())
	if err != nil {
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.Internal, "could not check the bank connection")
	}
	if !ok {
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.PermissionDenied, "this bank connection expired; start again")
	}
	if err := s.api.VerifyConnect(req.Signatures, req.Nonce, req.AccessToken, req.TellerUserID, req.EnrollmentID); err != nil {
		s.log.Warn("teller connect signature rejected", "enrollment_id", req.EnrollmentID)
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.PermissionDenied, "the bank connection could not be verified")
	}
	// Store the login before asking the bank anything: once Teller has created
	// an enrollment it counts against the limit, and a token dropped here could
	// never be repaired.
	e := bankEnrollment{EnrollmentID: req.EnrollmentID, OwnerID: owner, WorkspaceID: workspace,
		Institution: strings.TrimSpace(req.Institution), CreatedBy: u.ID, CreatedAt: s.now()}
	if err := s.store.putBankEnrollment(ctx, e, req.AccessToken, []byte(s.cfg.MasterKey), nil); err != nil {
		if errors.Is(err, errBankEnrollmentNotFound) {
			return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.PermissionDenied, "this bank login belongs to another workspace")
		}
		s.log.Error("store bank enrollment failed", "enrollment_id", req.EnrollmentID, "err", err)
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.Internal, "the bank connection could not be saved")
	}
	if accounts, err := s.api.Accounts(ctx, req.AccessToken); err == nil {
		if err := s.store.updateBankAccounts(ctx, req.EnrollmentID, bankAccountRows(req.EnrollmentID, accounts)); err != nil {
			s.log.Error("store bank accounts failed", "enrollment_id", req.EnrollmentID, "err", err)
		}
		s.log.Info("bank linked", "enrollment_id", req.EnrollmentID, "accounts", len(accounts))
	} else {
		// The connection is saved; its accounts arrive with the first fetch.
		s.log.Warn("teller accounts after link failed", "enrollment_id", req.EnrollmentID, "err", err)
	}
	stored, err := s.store.getBankEnrollment(ctx, owner, workspace, req.EnrollmentID)
	if err != nil {
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.Internal, "the bank connection could not be read back")
	}
	// The first fetch can be the bank's whole history, so it runs in the
	// background; the household's devices pick it up from the inbox.
	bg := context.WithoutCancel(ctx)
	s.async(func() { s.poll(bg, stored) })
	conn, err := s.connection(ctx, stored)
	if err != nil {
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.Internal, "the bank connection could not be read back")
	}
	return backendrpc.CompleteBankLinkResponse{Connection: conn}, nil
}

func bankAccountRows(enrollmentID string, accounts []bankfeed.TellerAccount) []bankAccountRow {
	rows := make([]bankAccountRow, 0, len(accounts))
	for _, a := range accounts {
		rows = append(rows, bankAccountRow{AccountID: a.ID, EnrollmentID: enrollmentID, Name: a.Name, Type: a.Type,
			Subtype: a.Subtype, Currency: a.Currency, LastFour: a.LastFour, Status: a.Status})
	}
	return rows
}

// PullInbox lists the workspace's waiting items.
func (s *BankFeedService) PullInbox(ctx context.Context, req backendrpc.PullBankInboxRequest) (backendrpc.PullBankInboxResponse, error) {
	_, owner, workspace, err := s.scope(ctx, req.BankWorkspace, false)
	if err != nil {
		return backendrpc.PullBankInboxResponse{}, err
	}
	items, err := s.store.listBankInbox(ctx, owner, workspace)
	if err != nil {
		return backendrpc.PullBankInboxResponse{}, status.Error(codes.Internal, "bank inbox lookup failed")
	}
	var resp backendrpc.PullBankInboxResponse
	for _, it := range items {
		resp.Items = append(resp.Items, backendrpc.BankInboxItem{ID: it.ID, EnrollmentID: it.EnrollmentID,
			Encapsulated: it.Encapsulated, Ciphertext: it.Ciphertext, CreatedAt: it.CreatedAt})
	}
	return resp, nil
}

// AckInbox records items a device imported.
func (s *BankFeedService) AckInbox(ctx context.Context, req backendrpc.AckBankInboxRequest) (backendrpc.AckBankInboxResponse, error) {
	_, owner, workspace, err := s.scope(ctx, req.BankWorkspace, true)
	if err != nil {
		return backendrpc.AckBankInboxResponse{}, err
	}
	var resp backendrpc.AckBankInboxResponse
	for _, id := range req.IDs {
		ok, err := s.store.ackBankInboxItem(ctx, owner, workspace, id)
		if err != nil {
			return backendrpc.AckBankInboxResponse{}, status.Error(codes.Internal, "bank inbox update failed")
		}
		if ok {
			resp.Acked++
		}
	}
	return resp, nil
}

// bankRefreshMinGap is how soon a connection may be fetched again on request.
const bankRefreshMinGap = time.Minute

// RefreshNow fetches a workspace's connections now. A connection fetched less
// than bankRefreshMinGap ago is skipped, unless the full history is asked for.
func (s *BankFeedService) RefreshNow(ctx context.Context, req backendrpc.RefreshBankNowRequest) (backendrpc.RefreshBankNowResponse, error) {
	_, owner, workspace, err := s.scope(ctx, req.BankWorkspace, true)
	if err != nil {
		return backendrpc.RefreshBankNowResponse{}, err
	}
	if req.EnrollmentID != "" {
		if _, err := s.store.getBankEnrollment(ctx, owner, workspace, req.EnrollmentID); err != nil {
			return backendrpc.RefreshBankNowResponse{}, status.Error(codes.NotFound, "bank connection not found")
		}
	}
	return backendrpc.RefreshBankNowResponse{Fetched: s.refreshWorkspace(ctx, owner, workspace, req.EnrollmentID, refreshMode(req.FullHistory))}, nil
}

// bankRefresh says why a workspace's logins are fetched outside the schedule.
type bankRefresh int

const (
	// refreshAsked is a person asking; it is skipped within bankRefreshMinGap
	// of the last fetch.
	refreshAsked bankRefresh = iota
	// refreshFullHistory is a person asking for the whole history again, for
	// an account linked after its login's first import.
	refreshFullHistory
	// refreshForNewKey follows a new inbox key: nothing waiting can be opened,
	// so it is never skipped.
	refreshForNewKey
)

func refreshMode(fullHistory bool) bankRefresh {
	if fullHistory {
		return refreshFullHistory
	}
	return refreshAsked
}

func (s *BankFeedService) refreshWorkspace(ctx context.Context, owner, workspace, enrollmentID string, mode bankRefresh) int {
	enrollments, err := s.store.listBankEnrollments(ctx, owner, workspace)
	if err != nil {
		s.log.Error("list bank enrollments failed", "err", err)
		return 0
	}
	fetched := 0
	for _, e := range enrollments {
		if (enrollmentID != "" && e.EnrollmentID != enrollmentID) || e.Status != bankStatusActive {
			continue
		}
		if mode == refreshFullHistory {
			if err := s.store.resetBankImportFloor(ctx, e.EnrollmentID); err != nil {
				s.log.Error("reset bank import floor failed", "enrollment_id", e.EnrollmentID, "err", err)
				continue
			}
			e.ImportFloor = time.Time{}
		} else if mode == refreshAsked && !e.LastPolledAt.IsZero() && s.now().Sub(e.LastPolledAt) < bankRefreshMinGap {
			continue
		}
		if s.poll(ctx, e) {
			fetched++
		}
	}
	return fetched
}

// Disconnect removes a connection at Teller and forgets it here. The
// transactions already imported stay in the household's data.
func (s *BankFeedService) Disconnect(ctx context.Context, req backendrpc.DisconnectBankRequest) (backendrpc.DisconnectBankResponse, error) {
	_, owner, workspace, err := s.scope(ctx, req.BankWorkspace, true)
	if err != nil {
		return backendrpc.DisconnectBankResponse{}, err
	}
	if _, err := s.store.getBankEnrollment(ctx, owner, workspace, req.EnrollmentID); err != nil {
		return backendrpc.DisconnectBankResponse{}, status.Error(codes.NotFound, "bank connection not found")
	}
	if token, err := s.store.bankToken(ctx, req.EnrollmentID, []byte(s.cfg.MasterKey)); err == nil {
		if err := s.api.DeleteEnrollment(ctx, token); err != nil {
			// Forget it here anyway: the token is gone with the row, and the
			// person can revoke the access from their bank as well.
			s.log.Warn("teller delete enrollment failed", "enrollment_id", req.EnrollmentID, "err", err)
		}
	}
	if err := s.store.removeBankEnrollment(ctx, owner, workspace, req.EnrollmentID); err != nil {
		return backendrpc.DisconnectBankResponse{}, status.Error(codes.Internal, "the bank connection could not be removed")
	}
	s.log.Info("bank disconnected", "enrollment_id", req.EnrollmentID)
	return backendrpc.DisconnectBankResponse{}, nil
}

func (s *BankFeedService) lock(enrollmentID string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.locks[enrollmentID]
	if !ok {
		l = &sync.Mutex{}
		s.locks[enrollmentID] = l
	}
	return l
}

// poll fetches one enrollment and leaves the result sealed in the workspace's
// inbox. It reports whether a fetch was stored. Fetches of one enrollment never
// run at the same time.
func (s *BankFeedService) poll(ctx context.Context, e bankEnrollment) bool {
	l := s.lock(e.EnrollmentID)
	l.Lock()
	defer l.Unlock()
	now := s.now()
	log := s.log.With("enrollment_id", e.EnrollmentID)
	ok := s.fetch(ctx, e, now, log)
	if err := s.store.markBankPolled(ctx, e.EnrollmentID, now, ok); err != nil {
		log.Error("mark bank polled failed", "err", err)
	}
	return ok
}

func (s *BankFeedService) fetch(ctx context.Context, e bankEnrollment, now time.Time, log *slog.Logger) bool {
	publicKey, hasKey, err := s.store.getBankInboxKey(ctx, e.OwnerID, e.WorkspaceID)
	if err != nil || !hasKey {
		log.Info("bank fetch skipped: the workspace has no inbox key yet")
		return false
	}
	token, err := s.store.bankToken(ctx, e.EnrollmentID, []byte(s.cfg.MasterKey))
	if err != nil {
		log.Error("read bank token failed", "err", err)
		return false
	}
	accounts, err := s.api.Accounts(ctx, token)
	if err != nil {
		s.fetchFailed(ctx, e, err, log)
		return false
	}
	to := dayOf(now)
	var from time.Time
	if !e.ImportFloor.IsZero() {
		from = dayOf(e.ImportFloor).AddDate(0, 0, -bankRefetchDays)
	}
	payload := bankfeed.InboxPayload{EnrollmentID: e.EnrollmentID, Institution: e.Institution, From: from, To: to, FetchedAt: now}
	rows := bankAccountRows(e.EnrollmentID, accounts)
	transactions := 0
	for i, a := range accounts {
		af := bankfeed.AccountFetch{Account: a}
		if a.Status == "closed" {
			af.Closed = true
			payload.Accounts = append(payload.Accounts, af)
			continue
		}
		txns, err := s.api.Transactions(ctx, token, a.ID, from, to)
		if err != nil {
			if kind, _ := s.api.Classify(err); kind == bankFetchAccountClosed {
				af.Closed, rows[i].Status = true, "closed"
				payload.Accounts = append(payload.Accounts, af)
				continue
			}
			s.fetchFailed(ctx, e, err, log)
			return false
		}
		af.Transactions = txns
		transactions += len(txns)
		if bal, err := s.api.Balance(ctx, token, a.ID); err == nil {
			af.Balance = &bal
		} else if kind, _ := s.api.Classify(err); kind == bankFetchDisconnected {
			s.fetchFailed(ctx, e, err, log)
			return false
		} else {
			log.Warn("teller balance failed", "account_id", a.ID, "err", err)
		}
		payload.Accounts = append(payload.Accounts, af)
	}
	encapsulated, ciphertext, err := bankfeed.SealInbox(publicKey, e.OwnerID, e.WorkspaceID, payload)
	if err != nil {
		log.Error("seal bank inbox item failed", "err", err)
		return false
	}
	if _, err := s.store.replaceBankInboxItem(ctx, e.OwnerID, e.WorkspaceID, bankInboxItem{EnrollmentID: e.EnrollmentID,
		Encapsulated: encapsulated, Ciphertext: ciphertext, WindowFrom: from, WindowTo: to, CreatedAt: now}); err != nil {
		log.Error("store bank inbox item failed", "err", err)
		return false
	}
	if err := s.store.updateBankAccounts(ctx, e.EnrollmentID, rows); err != nil {
		log.Error("update bank accounts failed", "err", err)
	}
	log.Info("bank fetched", "accounts", len(accounts), "transactions", transactions, "full_history", from.IsZero())
	return true
}

func (s *BankFeedService) fetchFailed(ctx context.Context, e bankEnrollment, err error, log *slog.Logger) {
	kind, reason := s.api.Classify(err)
	if kind == bankFetchDisconnected {
		log.Info("bank needs the person to sign in again", "reason", reason)
		if err := s.store.setBankEnrollmentStatus(ctx, e.EnrollmentID, bankStatusNeedsSignin, reason); err != nil {
			log.Error("set bank status failed", "err", err)
		}
		return
	}
	log.Warn("bank fetch failed", "err", err)
}

func dayOf(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// RunPoller fetches every active connection that is due, every tick, until ctx
// ends. Connections are fetched one at a time.
func (s *BankFeedService) RunPoller(ctx context.Context, tick time.Duration) {
	if !s.enabled() {
		return
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		s.pollDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *BankFeedService) pollDue(ctx context.Context) {
	enrollments, err := s.store.listActiveBankEnrollments(ctx)
	if err != nil {
		s.log.Error("list active bank enrollments failed", "err", err)
		return
	}
	for _, e := range enrollments {
		if ctx.Err() != nil {
			return
		}
		if !e.LastPolledAt.IsZero() && s.now().Sub(e.LastPolledAt) < s.cfg.Teller.PollInterval {
			continue
		}
		s.poll(ctx, e)
	}
}

// HandleWebhook applies a verified Teller webhook: a disconnected login is
// marked for the person to sign in again, and new transactions fetch the
// connection now.
func (s *BankFeedService) HandleWebhook(ctx context.Context, header string, body []byte) error {
	if !s.enabled() || s.cfg.Teller.WebhookSecret == "" {
		return errBankWebhookDisabled
	}
	hook, err := s.api.VerifyWebhook(header, body, s.now())
	if err != nil {
		return err
	}
	switch hook.Type {
	case "enrollment.disconnected":
		if err := s.store.setBankEnrollmentStatus(ctx, hook.EnrollmentID, bankStatusNeedsSignin, hook.Reason); err != nil {
			return err
		}
		s.log.Info("bank needs the person to sign in again", "enrollment_id", hook.EnrollmentID, "reason", hook.Reason)
	case "transactions.processed":
		seen := map[string]bool{}
		for _, accountID := range hook.AccountIDs {
			e, err := s.store.bankEnrollmentForAccount(ctx, accountID)
			if err != nil || seen[e.EnrollmentID] || e.Status != bankStatusActive {
				continue
			}
			seen[e.EnrollmentID] = true
			bg, enrollment := context.WithoutCancel(ctx), e
			s.async(func() { s.poll(bg, enrollment) })
		}
	}
	return nil
}

// errBankWebhookDisabled is returned when webhooks are not configured.
var errBankWebhookDisabled = errors.New("bank feed webhooks are not configured")

// bankWebhookMaxBytes bounds a Teller webhook body.
const bankWebhookMaxBytes = 1 << 20

// handleTellerWebhook serves Teller's webhook. It answers 404 while the feed
// or its webhook secret is not configured, and 401 to a request whose
// signature does not verify.
func handleTellerWebhook(bank *BankFeedService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bankWebhookMaxBytes))
		if err != nil {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		err = bank.HandleWebhook(r.Context(), r.Header.Get("Teller-Signature"), body)
		switch {
		case err == nil:
			w.WriteHeader(http.StatusOK)
		case errors.Is(err, errBankWebhookDisabled):
			http.NotFound(w, r)
		default:
			if bank != nil {
				bank.log.Warn("teller webhook rejected", "err", err)
			}
			http.Error(w, "invalid signature", http.StatusUnauthorized)
		}
	}
}
