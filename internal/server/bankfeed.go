// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/plaid"
	"github.com/monstercameron/CashFlux/internal/pushnotice"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// plaidAPI is what the bank feed needs from Plaid. The real implementation
// wraps internal/plaid; tests use a fake.
type plaidAPI interface {
	CreateLinkToken(ctx context.Context, req plaid.LinkTokenRequest) (plaid.LinkToken, error)
	ExchangePublicToken(ctx context.Context, publicToken string) (plaid.Exchange, error)
	Accounts(ctx context.Context, accessToken string) (bankfeed.AccountsResponse, error)
	Sync(ctx context.Context, accessToken, cursor string) (plaid.SyncResult, error)
	RemoveItem(ctx context.Context, accessToken string) error
	VerifyWebhook(ctx context.Context, header string, body []byte, now time.Time) error
}

const (
	// bankLinkSessionTTL is how long a Link session may take, from StartLink
	// to CompleteLink.
	bankLinkSessionTTL = time.Hour
	// bankClientName is the app name Plaid Link shows.
	bankClientName = "CashFlux"
	// bankDaysRequested is how much history a new login asks for: Plaid
	// cannot add more later without a new login.
	bankDaysRequested = 730
	// bankLowConnections is how many of the plan's logins may be left before
	// a new link must be confirmed. It matches bankfeedview.LowConnections.
	bankLowConnections = 5
	// bankRefreshMinGap is how soon a login may be fetched again on request.
	bankRefreshMinGap = time.Minute
	// bankInboxMaxItems and bankInboxMaxAge bound a login's waiting stream:
	// past either, the next poll fetches the whole history as one Full item,
	// which replaces everything waiting.
	bankInboxMaxItems = 200
	bankInboxMaxAge   = 60 * 24 * time.Hour
	// bankHeartbeatEvery is how long a login may go without an item. A poll
	// that finds no new rows and no balance change still stores one past it,
	// so the app sees each balance confirmed and does not flag a quiet
	// account as out of date; it is well under the shortest freshness window
	// (14 days, for cards and loans).
	bankHeartbeatEvery = 3 * 24 * time.Hour
	// bankWebhookMaxBytes bounds a webhook body.
	bankWebhookMaxBytes = 1 << 20
)

// BankFeedService serves the bank feed (docs/BANK_FEED_PLAID.md) and runs its
// background fetches.
type BankFeedService struct {
	store *Store
	cfg   Config
	api   plaidAPI
	log   *slog.Logger
	now   func() time.Time
	// async runs background fetches; tests run them inline.
	async func(func())
	// push sends the household's devices a notification when a fetch brings
	// new transactions or a login needs signing in again; nil sends nothing.
	push *PushService

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func newBankFeedService(store *Store, cfg Config, api plaidAPI) *BankFeedService {
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	return &BankFeedService{store: store, cfg: cfg, api: api, log: log.With("component", "bankfeed"), now: time.Now,
		locks: map[string]*sync.Mutex{}, async: func(f func()) { go f() }}
}

func (s *BankFeedService) enabled() bool {
	return s != nil && s.store != nil && s.api != nil && s.cfg.Plaid.Enabled()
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
	if write {
		// A read-only account may see the bank feed, never steer it.
		if role, err := s.store.UserRole(u.ID); err != nil {
			return AuthUser{}, "", "", status.Error(codes.Internal, "account role check failed")
		} else if role == RoleViewer {
			return AuthUser{}, "", "", status.Error(codes.PermissionDenied, "viewer role is read-only")
		}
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
// instead of failing when the server has no Plaid configuration.
func (s *BankFeedService) Status(ctx context.Context, req backendrpc.BankFeedStatusRequest) (backendrpc.BankFeedStatusResponse, error) {
	if s == nil || !s.cfg.Plaid.Enabled() {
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
	resp := backendrpc.BankFeedStatusResponse{Enabled: true, HasInboxKey: hasKey, InboxPublicKey: inboxKey, EnrollmentsLimit: s.cfg.Plaid.ItemLimit}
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
		StatusReason: e.StatusReason, UpdateStatus: e.UpdateStatus, CreatedAt: e.CreatedAt, LastSuccessAt: e.LastSuccessAt}
	for _, a := range accounts {
		conn.Accounts = append(conn.Accounts, backendrpc.BankAccount{AccountID: a.AccountID, Name: a.Name, Type: a.Type,
			Subtype: a.Subtype, Currency: a.Currency, LastFour: a.LastFour})
	}
	return conn, nil
}

// SetInboxKey registers the public key the workspace's devices open inbox
// items with. It is write-once while the workspace has a bank login: a session
// alone proves nothing about holding the household's data, so a replacement
// would hand its bank history to whoever stole one. Setting the registered key
// again changes nothing; replacing it then is the operator's
// reset-bank-inbox-key command. A first key fetches every login's whole
// history at once.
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
	changed, err := s.store.setBankInboxKey(ctx, owner, workspace, req.PublicKey, s.now())
	if errors.Is(err, errBankInboxKeyLocked) {
		s.log.Warn("bank inbox key replacement refused", "workspace", workspace)
		auditFromContext(ctx, s.store, "bankfeed.inbox_key.replace_refused", "workspace", bankAuditTarget(owner, workspace))
		return backendrpc.SetBankInboxKeyResponse{}, RichErrorInfo(codes.FailedPrecondition, backendrpc.BankErrKeyMismatch,
			"another bank key is registered and a bank is connected; only the server's operator can replace it", nil)
	}
	if err != nil {
		return backendrpc.SetBankInboxKeyResponse{}, status.Error(codes.Internal, "bank inbox key could not be saved")
	}
	if changed {
		bg := context.WithoutCancel(ctx)
		s.async(func() { s.refreshWorkspace(bg, owner, workspace, "", refreshForNewKey) })
	}
	return backendrpc.SetBankInboxKeyResponse{}, nil
}

// bankAuditTarget names a workspace in the audit log by its owner too, because
// workspace ids are only unique per account.
func bankAuditTarget(owner, workspace string) string { return owner + "/" + workspace }

// bankKeyMismatch refuses a link by a device whose inbox key is not the
// registered one, and records it: it is what a planted key looks like.
func (s *BankFeedService) bankKeyMismatch(ctx context.Context, owner, workspace string) error {
	s.log.Warn("bank link refused: the device's inbox key is not the registered one", "workspace", workspace)
	auditFromContext(ctx, s.store, "bankfeed.link.key_refused", "workspace", bankAuditTarget(owner, workspace))
	return RichErrorInfo(codes.FailedPrecondition, backendrpc.BankErrKeyMismatch,
		"this device's bank key is not the one registered for this workspace, so no bank was connected", nil)
}

// checkLinkKey refuses a link unless publicKey, the key the device holds, is
// the workspace's registered one. A request without a key comes from an older
// app, which cannot show that history would reach its household.
func (s *BankFeedService) checkLinkKey(ctx context.Context, owner, workspace string, publicKey []byte) error {
	if len(publicKey) == 0 {
		return RichErrorInfo(codes.InvalidArgument, backendrpc.BankErrClientOutdated,
			"this version of CashFlux is out of date; reload the app, then connect the bank", nil)
	}
	registered, ok, err := s.store.getBankInboxKey(ctx, owner, workspace)
	if err != nil {
		return status.Error(codes.Internal, "bank inbox lookup failed")
	}
	if !ok || !bytes.Equal(registered, publicKey) {
		return s.bankKeyMismatch(ctx, owner, workspace)
	}
	return nil
}

// clientUserID is the opaque id Plaid knows a workspace's person by: keyed by
// the master key, so it reveals neither the account nor the workspace.
func (s *BankFeedService) clientUserID(owner, workspace string) string {
	mac := hmac.New(sha256.New, []byte(s.cfg.MasterKey))
	mac.Write([]byte("cashflux/bankfeed/plaid-user\x00" + owner + "\x00" + workspace))
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// StartLink opens a Plaid Link session and issues a single-use session id for
// it. A new link is refused once the plan's login limit is reached, and needs
// UseLastConnections when only a few are left; a repair opens Link in update
// mode for the login and uses none. Either is refused before the person reaches
// the bank when the device does not hold the registered inbox key.
func (s *BankFeedService) StartLink(ctx context.Context, req backendrpc.StartBankLinkRequest) (backendrpc.StartBankLinkResponse, error) {
	u, owner, workspace, err := s.scope(ctx, req.BankWorkspace, true)
	if err != nil {
		return backendrpc.StartBankLinkResponse{}, err
	}
	linkReq := plaid.LinkTokenRequest{ClientName: bankClientName, ClientUserID: s.clientUserID(owner, workspace),
		WebhookURL: s.cfg.Plaid.WebhookURL, DaysRequested: bankDaysRequested}
	if req.RepairEnrollmentID != "" {
		if _, err := s.store.getBankEnrollment(ctx, owner, workspace, req.RepairEnrollmentID); err != nil {
			return backendrpc.StartBankLinkResponse{}, status.Error(codes.NotFound, "bank connection not found")
		}
	}
	if err := s.checkLinkKey(ctx, owner, workspace, req.PublicKey); err != nil {
		return backendrpc.StartBankLinkResponse{}, err
	}
	if req.RepairEnrollmentID != "" {
		token, err := s.store.bankToken(ctx, req.RepairEnrollmentID, []byte(s.cfg.MasterKey))
		if err != nil {
			s.log.Error("read bank token for repair failed", "enrollment_id", req.RepairEnrollmentID, "err", err)
			return backendrpc.StartBankLinkResponse{}, status.Error(codes.Internal, "could not start the bank connection")
		}
		linkReq.AccessToken = token
	} else if err := s.checkBudget(ctx, req.UseLastConnections); err != nil {
		return backendrpc.StartBankLinkResponse{}, err
	}
	link, err := s.api.CreateLinkToken(ctx, linkReq)
	if err != nil {
		s.log.Warn("plaid link token failed", "repair", req.RepairEnrollmentID != "", "code", plaid.Code(err))
		return backendrpc.StartBankLinkResponse{}, status.Error(codes.Unavailable, "the bank service could not be reached; try again")
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return backendrpc.StartBankLinkResponse{}, status.Error(codes.Internal, "could not start the bank connection")
	}
	session := base64.RawURLEncoding.EncodeToString(raw)
	if err := s.store.putBankLinkSession(ctx, session, owner, workspace, u.ID, req.RepairEnrollmentID, s.now().Add(bankLinkSessionTTL)); err != nil {
		return backendrpc.StartBankLinkResponse{}, status.Error(codes.Internal, "could not start the bank connection")
	}
	return backendrpc.StartBankLinkResponse{LinkToken: link.Token, Expiration: link.Expiration, Environment: s.cfg.Plaid.Env, SessionID: session}, nil
}

// checkBudget refuses a new login once the plan's limit is used, and asks for
// confirmation when only a few are left.
func (s *BankFeedService) checkBudget(ctx context.Context, useLast bool) error {
	limit := s.cfg.Plaid.ItemLimit
	if limit <= 0 {
		return nil
	}
	used, err := s.store.countBankEnrollments(ctx)
	if err != nil {
		return status.Error(codes.Internal, "bank connections count failed")
	}
	switch {
	case used >= limit:
		return status.Error(codes.ResourceExhausted, "this server has used all of its bank connections")
	case limit-used <= bankLowConnections && !useLast:
		return status.Error(codes.FailedPrecondition, "only a few bank connections are left; confirm to use one")
	}
	return nil
}

// CompleteLink finishes a Link session: it exchanges the public token, stores
// the login before asking the bank anything else, then reads its accounts and
// fetches it in the background. A repair session marks its login active
// instead, keeping its token. Completing a session again, after a lost reply,
// answers with the connection it already made.
//
// The device's inbox key is checked before the exchange, so a mismatch leaves
// the public token unused, and again in the transaction that stores the login,
// because the key may be replaced in between. A login refused that late is
// removed at Plaid.
func (s *BankFeedService) CompleteLink(ctx context.Context, req backendrpc.CompleteBankLinkRequest) (backendrpc.CompleteBankLinkResponse, error) {
	u, owner, workspace, err := s.scope(ctx, req.BankWorkspace, true)
	if err != nil {
		return backendrpc.CompleteBankLinkResponse{}, err
	}
	if req.SessionID == "" {
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.InvalidArgument, "the bank connection is incomplete")
	}
	sess, ok, err := s.store.getBankLinkSession(ctx, req.SessionID, owner, workspace, u.ID, s.now())
	if err != nil {
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.Internal, "could not check the bank connection")
	}
	if !ok {
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.PermissionDenied, "this bank connection expired; start again")
	}
	if sess.Used {
		return s.completed(ctx, owner, workspace, sess.EnrollmentID)
	}
	if err := s.checkLinkKey(ctx, owner, workspace, req.PublicKey); err != nil {
		return backendrpc.CompleteBankLinkResponse{}, err
	}
	if sess.RepairEnrollmentID != "" {
		if err := s.store.completeBankRepair(ctx, req.SessionID, sess.RepairEnrollmentID, req.PublicKey, s.now()); err != nil {
			return s.completeFailed(ctx, req.SessionID, owner, workspace, u.ID, sess.RepairEnrollmentID, err)
		}
		s.log.Info("bank repaired", "enrollment_id", sess.RepairEnrollmentID)
		return s.linked(ctx, owner, workspace, sess.RepairEnrollmentID)
	}
	if strings.TrimSpace(req.PublicToken) == "" {
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.InvalidArgument, "the bank connection is incomplete")
	}
	// The session stays usable when the exchange fails, so a retry can still
	// save a login Plaid already counts.
	ex, err := s.api.ExchangePublicToken(ctx, req.PublicToken)
	if err != nil {
		s.log.Warn("plaid public token exchange failed", "code", plaid.Code(err))
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.Unavailable, "the bank connection could not be finished; try again")
	}
	// Store the login before asking the bank anything else: once Plaid has
	// created an Item it counts against the limit, and a token dropped here
	// could never be repaired.
	e := bankEnrollment{EnrollmentID: ex.ItemID, OwnerID: owner, WorkspaceID: workspace, Institution: strings.TrimSpace(req.Institution),
		InstitutionID: strings.TrimSpace(req.InstitutionID), CreatedBy: u.ID, CreatedAt: s.now()}
	err = s.store.putBankEnrollment(ctx, e, ex.AccessToken, []byte(s.cfg.MasterKey), req.SessionID, req.PublicKey, s.now())
	if errors.Is(err, errBankLinkRefusedNewLogin) {
		// Nothing here will ever use this login, so its access ends at Plaid.
		if err := s.api.RemoveItem(context.WithoutCancel(ctx), ex.AccessToken); err != nil {
			s.log.Error("plaid item of a refused link could not be removed", "enrollment_id", ex.ItemID, "code", plaid.Code(err))
		}
	}
	if err != nil {
		return s.completeFailed(ctx, req.SessionID, owner, workspace, u.ID, ex.ItemID, err)
	}
	if resp, err := s.api.Accounts(ctx, ex.AccessToken); err == nil {
		if err := s.store.updateBankAccounts(ctx, ex.ItemID, bankAccountRows(ex.ItemID, resp.Accounts)); err != nil {
			s.log.Error("store bank accounts failed", "enrollment_id", ex.ItemID, "err", err)
		}
		s.log.Info("bank linked", "enrollment_id", ex.ItemID, "accounts", len(resp.Accounts))
	} else {
		// The login is saved; its accounts arrive with the first fetch.
		s.log.Warn("plaid accounts after link failed", "enrollment_id", ex.ItemID, "code", plaid.Code(err))
	}
	return s.linked(ctx, owner, workspace, ex.ItemID)
}

// linked starts the first fetch of a login in the background and answers with
// its connection. Plaid prepares a new login's transactions over time, so the
// first fetch may find nothing yet; its notice, or the next check, brings
// them.
func (s *BankFeedService) linked(ctx context.Context, owner, workspace, enrollmentID string) (backendrpc.CompleteBankLinkResponse, error) {
	bg := context.WithoutCancel(ctx)
	s.async(func() { s.poll(bg, enrollmentID, false) })
	return s.completed(ctx, owner, workspace, enrollmentID)
}

// completed answers with the connection a session made.
func (s *BankFeedService) completed(ctx context.Context, owner, workspace, enrollmentID string) (backendrpc.CompleteBankLinkResponse, error) {
	if enrollmentID == "" {
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.PermissionDenied, "this bank connection expired; start again")
	}
	stored, err := s.store.getBankEnrollment(ctx, owner, workspace, enrollmentID)
	if err != nil {
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.NotFound, "bank connection not found")
	}
	conn, err := s.connection(ctx, stored)
	if err != nil {
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.Internal, "the bank connection could not be read back")
	}
	return backendrpc.CompleteBankLinkResponse{Connection: conn}, nil
}

// completeFailed maps a failed store of a completed session. A session another
// request completed first answers with that request's connection.
func (s *BankFeedService) completeFailed(ctx context.Context, sessionID, owner, workspace, userID, enrollmentID string, err error) (backendrpc.CompleteBankLinkResponse, error) {
	switch {
	case errors.Is(err, errBankSessionUsed):
		sess, ok, lookupErr := s.store.getBankLinkSession(ctx, sessionID, owner, workspace, userID, s.now())
		if lookupErr == nil && ok {
			return s.completed(ctx, owner, workspace, sess.EnrollmentID)
		}
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.PermissionDenied, "this bank connection expired; start again")
	case errors.Is(err, errBankInboxKeyMismatch):
		return backendrpc.CompleteBankLinkResponse{}, s.bankKeyMismatch(ctx, owner, workspace)
	case errors.Is(err, errBankEnrollmentNotFound):
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.PermissionDenied, "this bank login belongs to another workspace")
	default:
		s.log.Error("store bank enrollment failed", "enrollment_id", enrollmentID, "err", err)
		return backendrpc.CompleteBankLinkResponse{}, status.Error(codes.Internal, "the bank connection could not be saved")
	}
}

func bankAccountRows(enrollmentID string, accounts []bankfeed.BankAccountSnapshot) []bankAccountRow {
	rows := make([]bankAccountRow, 0, len(accounts))
	for _, a := range accounts {
		rows = append(rows, bankAccountRow{AccountID: a.AccountID, EnrollmentID: enrollmentID, Name: a.Name, Type: a.Type,
			Subtype: a.Subtype, Currency: a.Currency(), LastFour: a.Mask})
	}
	return rows
}

// PullInbox lists the workspace's waiting items, by login then seq.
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
		resp.Items = append(resp.Items, backendrpc.BankInboxItem{ID: it.ID, EnrollmentID: it.EnrollmentID, Seq: it.Seq, Full: it.Full,
			Encapsulated: it.Encapsulated, Ciphertext: it.Ciphertext, CreatedAt: it.CreatedAt})
	}
	return resp, nil
}

// AckInbox deletes items a device imported.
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

// RefreshNow fetches a workspace's logins now. A login fetched less than
// bankRefreshMinGap ago is skipped, unless the full history is asked for.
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
	mode := refreshAsked
	if req.FullHistory {
		mode = refreshFullHistory
	}
	return backendrpc.RefreshBankNowResponse{Fetched: s.refreshWorkspace(ctx, owner, workspace, req.EnrollmentID, mode)}, nil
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
	// so it is never skipped. The key change already reset the cursors.
	refreshForNewKey
)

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
		if mode == refreshAsked && !e.LastPolledAt.IsZero() && s.now().Sub(e.LastPolledAt) < bankRefreshMinGap {
			continue
		}
		if s.poll(ctx, e.EnrollmentID, mode == refreshFullHistory) {
			fetched++
		}
	}
	return fetched
}

// Disconnect removes a login at Plaid and forgets it here. The transactions
// already imported stay in the household's data.
func (s *BankFeedService) Disconnect(ctx context.Context, req backendrpc.DisconnectBankRequest) (backendrpc.DisconnectBankResponse, error) {
	_, owner, workspace, err := s.scope(ctx, req.BankWorkspace, true)
	if err != nil {
		return backendrpc.DisconnectBankResponse{}, err
	}
	if _, err := s.store.getBankEnrollment(ctx, owner, workspace, req.EnrollmentID); err != nil {
		return backendrpc.DisconnectBankResponse{}, status.Error(codes.NotFound, "bank connection not found")
	}
	l := s.lock(req.EnrollmentID)
	l.Lock()
	defer l.Unlock()
	if token, err := s.store.bankToken(ctx, req.EnrollmentID, []byte(s.cfg.MasterKey)); err == nil {
		if err := s.api.RemoveItem(ctx, token); err != nil {
			// Forget it here anyway: the token goes with the row, and the
			// person can revoke the access from their bank as well.
			s.log.Warn("plaid item remove failed", "enrollment_id", req.EnrollmentID, "code", plaid.Code(err))
		}
	}
	if err := s.store.removeBankEnrollment(ctx, req.EnrollmentID); err != nil {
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

// poll fetches one login's changes and appends them, sealed, to the
// workspace's inbox. full asks for the whole history. It reports whether a
// fetch was stored. Fetches of one login never run at the same time, and each
// reads the login afresh once it holds the lock.
func (s *BankFeedService) poll(ctx context.Context, enrollmentID string, full bool) bool {
	l := s.lock(enrollmentID)
	l.Lock()
	defer l.Unlock()
	e, err := s.store.bankEnrollmentByID(ctx, enrollmentID)
	if err != nil || e.Status != bankStatusActive {
		return false
	}
	now := s.now()
	log := s.log.With("enrollment_id", e.EnrollmentID)
	ok, updateStatus := s.fetch(ctx, e, full, now, log)
	if err := s.store.markBankPolled(ctx, e.EnrollmentID, now, ok, updateStatus); err != nil {
		log.Error("mark bank polled failed", "err", err)
	}
	return ok
}

// fetch runs one /transactions/sync loop for e and stores the result. The
// cursor moves only together with the sealed item holding its changes.
func (s *BankFeedService) fetch(ctx context.Context, e bankEnrollment, full bool, now time.Time, log *slog.Logger) (ok bool, updateStatus string) {
	// With no key nothing can be sealed, so Plaid is not asked: the cursor
	// must never move past changes nobody received.
	publicKey, hasKey, err := s.store.getBankInboxKey(ctx, e.OwnerID, e.WorkspaceID)
	if err != nil || !hasKey {
		log.Info("bank fetch skipped: the workspace has no inbox key yet")
		return false, ""
	}
	token, err := s.store.bankToken(ctx, e.EnrollmentID, []byte(s.cfg.MasterKey))
	if err != nil {
		log.Error("read bank token failed", "err", err)
		return false, ""
	}
	cursor := e.SyncCursor
	if full {
		cursor = ""
	} else if cursor != "" {
		n, oldest, err := s.store.bankInboxBacklog(ctx, e.EnrollmentID)
		if err != nil {
			log.Error("read bank inbox backlog failed", "err", err)
			return false, ""
		}
		if n > bankInboxMaxItems || (!oldest.IsZero() && now.Sub(oldest) > bankInboxMaxAge) {
			log.Info("bank inbox backlog too long; fetching the whole history", "waiting", n)
			cursor = ""
		}
	}
	isFull := cursor == ""
	res, err := s.api.Sync(ctx, token, cursor)
	if err != nil {
		s.fetchFailed(ctx, e, err, log)
		return false, ""
	}
	if isFull && res.UpdateStatus == bankfeed.PlaidUpdateNotReady {
		// An empty whole history must not be sealed as one: nothing is stored
		// until Plaid has the first transactions ready.
		log.Info("bank transactions not ready yet")
		return false, res.UpdateStatus
	}
	// A sync only carries the accounts that had transactions, so a loan or a
	// quiet savings account would never get its balance from it (checked in
	// Plaid's sandbox). /accounts/get is free and lists every account; the
	// sync's list is the fallback when it fails.
	listed := res.Accounts
	if resp, err := s.api.Accounts(ctx, token); err != nil {
		log.Warn("bank accounts read failed; using the accounts the sync carried", "err", err)
	} else {
		listed = resp.Accounts
	}
	accounts := make([]bankfeed.BankAccountSnapshot, len(listed))
	for i, a := range listed {
		a.EnrollmentID = e.EnrollmentID
		accounts[i] = a
	}
	sort.SliceStable(accounts, func(i, j int) bool { return accounts[i].AccountID < accounts[j].AccountID })
	digest, err := s.accountsDigest(e.EnrollmentID, accounts)
	if err != nil {
		log.Error("fingerprint bank accounts failed", "err", err)
		return false, ""
	}
	update := bankStreamUpdate{EnrollmentID: e.EnrollmentID, ExpectCursor: e.SyncCursor, ExpectSeq: e.InboxSeq, SealedTo: publicKey,
		NextCursor: res.NextCursor, Digest: digest}
	if isFull || res.Changes() > 0 || digest != e.AccountsDigest || now.Sub(e.LastItemAt) >= bankHeartbeatEvery {
		payload := bankfeed.InboxPayload{EnrollmentID: e.EnrollmentID, Institution: e.Institution, Seq: e.InboxSeq + 1, Full: isFull,
			FetchedAt: now, Accounts: accounts, Added: res.Added, Modified: res.Modified, Removed: res.Removed}
		encapsulated, ciphertext, err := bankfeed.SealInbox(publicKey, e.OwnerID, e.WorkspaceID, payload)
		if err != nil {
			log.Error("seal bank inbox item failed", "err", err)
			return false, ""
		}
		update.Item = &bankInboxItem{EnrollmentID: e.EnrollmentID, Seq: payload.Seq, Full: isFull, Encapsulated: encapsulated,
			Ciphertext: ciphertext, CreatedAt: now}
	}
	if err := s.store.appendBankStream(ctx, e.OwnerID, e.WorkspaceID, update); err != nil {
		if errors.Is(err, errBankInboxStale) {
			log.Info("bank fetch dropped: the inbox moved on while it ran")
		} else {
			log.Error("store bank inbox item failed", "err", err)
		}
		return false, ""
	}
	if len(accounts) > 0 {
		if err := s.store.updateBankAccounts(ctx, e.EnrollmentID, bankAccountRows(e.EnrollmentID, accounts)); err != nil {
			log.Error("update bank accounts failed", "err", err)
		}
	}
	if update.Item != nil && !isFull {
		if n := newBankRows(res.Added); n > 0 {
			s.push.Notify(e.OwnerID, e.WorkspaceID, pushnotice.NewTransactions(e.Institution, n))
		}
	}
	log.Info("bank fetched", "added", len(res.Added), "modified", len(res.Modified), "removed", len(res.Removed),
		"accounts", len(accounts), "full", isFull, "item_stored", update.Item != nil, "update_status", res.UpdateStatus)
	return true, res.UpdateStatus
}

// newBankRows counts the rows of a fetch that are new to the household. A
// pending row that posted comes back as a new row naming the pending one it
// replaces; the household was already told about that one, so it is not
// counted again.
func newBankRows(added []bankfeed.PlaidTransaction) int {
	n := 0
	for _, t := range added {
		if strings.TrimSpace(t.PendingTransactionID) == "" {
			n++
		}
	}
	return n
}

// notifySignInNeeded tells the household's devices that a login stopped
// working, once: e is the login as it was before the status changed, and a
// login already waiting for the person is not announced again.
func (s *BankFeedService) notifySignInNeeded(e bankEnrollment) {
	if e.Status == bankStatusNeedsSignin || e.Status == bankStatusRemoved {
		return
	}
	s.push.Notify(e.OwnerID, e.WorkspaceID, pushnotice.SignInNeeded(e.Institution))
}

// accountsDigest fingerprints a login's accounts and balances under the
// master key: equal digests mean nothing worth showing changed, and the
// digest reveals no balance at rest.
func (s *BankFeedService) accountsDigest(enrollmentID string, accounts []bankfeed.BankAccountSnapshot) (string, error) {
	plain, err := json.Marshal(accounts)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, []byte(s.cfg.MasterKey))
	mac.Write([]byte("cashflux/bankfeed/accounts\x00" + enrollmentID + "\x00"))
	mac.Write(plain)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func (s *BankFeedService) fetchFailed(ctx context.Context, e bankEnrollment, err error, log *slog.Logger) {
	code := plaid.Code(err)
	switch {
	case plaid.IsLoginRequired(err):
		log.Info("bank needs the person to sign in again", "code", code)
		if err := s.store.setBankEnrollmentStatus(ctx, e.EnrollmentID, bankStatusNeedsSignin, backendrpc.BankReasonLoginRequired); err != nil {
			log.Error("set bank status failed", "err", err)
		} else {
			s.notifySignInNeeded(e)
		}
	case plaid.IsRateLimited(err):
		log.Warn("bank fetch rate limited; the next check tries again", "code", code)
	default:
		log.Warn("bank fetch failed", "code", code, "err", err)
	}
}

// RunPoller fetches every active login that is due, every tick, until ctx
// ends. Logins are fetched one at a time.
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
		if !e.LastPolledAt.IsZero() && s.now().Sub(e.LastPolledAt) < s.cfg.Plaid.PollInterval {
			continue
		}
		s.poll(ctx, e.EnrollmentID, false)
	}
}

// Webhook outcomes HandleWebhook reports to the HTTP handler.
var (
	// errBankWebhookDisabled is returned when the feed is not configured.
	errBankWebhookDisabled = errors.New("bank feed webhooks are not configured")
	// errBankWebhookMalformed is returned for a verified body that does not
	// decode.
	errBankWebhookMalformed = errors.New("bank feed webhook body is malformed")
)

// HandleWebhook verifies and applies a Plaid webhook. New transactions fetch
// the login now; a login that needs signing in is marked so; a repaired login
// is active again and fetched; a login about to need the person is flagged;
// a revoked login is removed, its token wiped and still counted. A notice
// for a login this server does not know is accepted and ignored.
func (s *BankFeedService) HandleWebhook(ctx context.Context, header string, body []byte) error {
	if !s.enabled() {
		return errBankWebhookDisabled
	}
	if err := s.api.VerifyWebhook(ctx, header, body, s.now()); err != nil {
		if !errors.Is(err, plaid.ErrWebhookRejected) {
			err = fmt.Errorf("%w: %w", plaid.ErrWebhookRejected, err)
		}
		return err
	}
	hook, err := plaid.ParseWebhook(body)
	if err != nil {
		return errBankWebhookMalformed
	}
	e, err := s.store.bankEnrollmentByID(ctx, hook.ItemID)
	if errors.Is(err, errBankEnrollmentNotFound) {
		s.log.Info("plaid webhook for an unknown login ignored", "type", hook.Type, "code", hook.Code)
		return nil
	}
	if err != nil {
		return err
	}
	log := s.log.With("enrollment_id", e.EnrollmentID, "type", hook.Type, "code", hook.Code)
	bg := context.WithoutCancel(ctx)
	switch {
	case hook.Type == plaid.WebhookTypeTransactions && hook.Code == plaid.WebhookSyncUpdatesAvailable:
		if e.Status == bankStatusActive {
			s.async(func() { s.poll(bg, e.EnrollmentID, false) })
		}
	case hook.Type == plaid.WebhookTypeItem && hook.Code == plaid.WebhookItemError && hook.ErrorCode() == plaid.CodeItemLoginRequired:
		log.Info("bank needs the person to sign in again")
		if err := s.store.setBankEnrollmentStatus(ctx, e.EnrollmentID, bankStatusNeedsSignin, backendrpc.BankReasonLoginRequired); err != nil {
			return err
		}
		s.notifySignInNeeded(e)
	case hook.Type == plaid.WebhookTypeItem && hook.Code == plaid.WebhookLoginRepaired:
		log.Info("bank login repaired")
		if err := s.store.setBankEnrollmentStatus(ctx, e.EnrollmentID, bankStatusActive, ""); err != nil {
			return err
		}
		s.async(func() { s.poll(bg, e.EnrollmentID, false) })
	case hook.Type == plaid.WebhookTypeItem && hook.Code == plaid.WebhookPendingDisconnect:
		if e.Status == bankStatusActive {
			log.Info("bank login will soon need the person")
			return s.store.setBankEnrollmentStatus(ctx, e.EnrollmentID, bankStatusActive, backendrpc.BankReasonPendingDisconnect)
		}
	case hook.Type == plaid.WebhookTypeItem && hook.Code == plaid.WebhookUserPermissionRevoked:
		log.Info("bank access revoked by the person; login removed")
		l := s.lock(e.EnrollmentID)
		l.Lock()
		defer l.Unlock()
		return s.store.removeBankEnrollment(ctx, e.EnrollmentID)
	case hook.Type == plaid.WebhookTypeItem && hook.Code == plaid.WebhookItemError:
		log.Warn("plaid reported a login error", "error_code", hook.ErrorCode())
	}
	return nil
}

// handlePlaidWebhook serves Plaid's webhook. It answers 404 while the feed is
// not configured, 401 to a request whose verification fails, and 400 to a
// verified body that does not decode.
func handlePlaidWebhook(bank *BankFeedService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bankWebhookMaxBytes))
		if err != nil {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		err = bank.HandleWebhook(r.Context(), r.Header.Get("Plaid-Verification"), body)
		switch {
		case err == nil:
			w.WriteHeader(http.StatusOK)
		case errors.Is(err, errBankWebhookDisabled):
			http.NotFound(w, r)
		case errors.Is(err, errBankWebhookMalformed):
			http.Error(w, "malformed body", http.StatusBadRequest)
		case errors.Is(err, plaid.ErrWebhookRejected):
			bank.log.Warn("plaid webhook rejected", "err", err)
			http.Error(w, "invalid verification", http.StatusUnauthorized)
		default:
			bank.log.Error("plaid webhook failed", "err", err)
			http.Error(w, "webhook failed", http.StatusInternalServerError)
		}
	}
}
