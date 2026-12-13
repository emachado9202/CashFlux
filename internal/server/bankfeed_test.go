// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeTeller is an in-memory Teller for the bank feed's tests.
type fakeTeller struct {
	mu           sync.Mutex
	accounts     []bankfeed.TellerAccount
	transactions map[string][]bankfeed.TellerTransaction
	disconnected bool
	verifyErr    error
	deleted      []string
	windows      []struct{ from, to time.Time }
	webhook      tellerWebhook
	webhookErr   error
}

var errFakeDisconnected = errors.New("fake: enrollment disconnected")

func (f *fakeTeller) Accounts(_ context.Context, token string) ([]bankfeed.TellerAccount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.disconnected {
		return nil, errFakeDisconnected
	}
	return f.accounts, nil
}

func (f *fakeTeller) Transactions(_ context.Context, _, accountID string, from, to time.Time) ([]bankfeed.TellerTransaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.windows = append(f.windows, struct{ from, to time.Time }{from, to})
	return f.transactions[accountID], nil
}

func (f *fakeTeller) Balance(_ context.Context, _, accountID string) (bankfeed.TellerBalance, error) {
	ledger := "100.00"
	return bankfeed.TellerBalance{AccountID: accountID, Ledger: &ledger}, nil
}

func (f *fakeTeller) DeleteEnrollment(_ context.Context, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, token)
	return nil
}

func (f *fakeTeller) VerifyConnect(_ []string, _, _, _, _ string) error { return f.verifyErr }

func (f *fakeTeller) VerifyWebhook(string, []byte, time.Time) (tellerWebhook, error) {
	return f.webhook, f.webhookErr
}

func (f *fakeTeller) Classify(err error) (bankFetchError, string) {
	if errors.Is(err, errFakeDisconnected) {
		return bankFetchDisconnected, "disconnected.user_action.mfa_required"
	}
	return bankFetchFailed, ""
}

type bankFixture struct {
	t        *testing.T
	store    *Store
	svc      *BankFeedService
	api      *fakeTeller
	owner    string
	keys     bankfeed.InboxKeyPair
	now      time.Time
	ws       backendrpc.BankWorkspace
	stranger string
}

func newBankFixture(t *testing.T) *bankFixture {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "cashflux-server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := Config{MasterKey: strings.Repeat("k", 32), Teller: TellerConfig{AppID: "app_test", Env: tellerEnvSandbox,
		SigningKey: "key", WebhookSecret: "secret", PollInterval: 4 * time.Hour}}
	api := &fakeTeller{
		accounts: []bankfeed.TellerAccount{{ID: "acc_1", EnrollmentID: "enr_1", Name: "Checking", Type: "depository", Currency: "USD", LastFour: "1234", Status: "open"}},
		transactions: map[string][]bankfeed.TellerTransaction{"acc_1": {
			{ID: "txn_1", AccountID: "acc_1", Amount: "-12.00", Date: "2026-12-10", Status: "posted", Description: "COFFEE"},
		}},
	}
	f := &bankFixture{t: t, store: store, api: api, svc: newBankFeedService(store, cfg, api),
		owner: mustLocalUser(t, store, "owner"), stranger: mustLocalUser(t, store, "stranger"),
		now: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC), ws: backendrpc.BankWorkspace{Workspace: "home"}}
	f.svc.now = func() time.Time { return f.now }
	f.svc.async = func(run func()) { run() }
	if f.keys, err = bankfeed.GenerateInboxKeyPair(); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *bankFixture) ctx() context.Context { return authCtx(f.owner) }

func (f *bankFixture) link() backendrpc.BankConnection {
	f.t.Helper()
	if _, err := f.svc.SetInboxKey(f.ctx(), backendrpc.SetBankInboxKeyRequest{BankWorkspace: f.ws, PublicKey: f.keys.Public}); err != nil {
		f.t.Fatal(err)
	}
	start, err := f.svc.StartLink(f.ctx(), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws})
	if err != nil || start.Nonce == "" || start.ApplicationID != "app_test" || start.Environment != tellerEnvSandbox {
		f.t.Fatalf("StartLink = %+v, %v", start, err)
	}
	resp, err := f.svc.CompleteLink(f.ctx(), backendrpc.CompleteBankLinkRequest{BankWorkspace: f.ws, Nonce: start.Nonce,
		AccessToken: "token_1", TellerUserID: "usr_1", EnrollmentID: "enr_1", Institution: "Chase", Signatures: []string{"sig"}})
	if err != nil {
		f.t.Fatal(err)
	}
	return resp.Connection
}

func (f *bankFixture) inbox() []bankfeed.InboxPayload {
	f.t.Helper()
	resp, err := f.svc.PullInbox(f.ctx(), backendrpc.PullBankInboxRequest{BankWorkspace: f.ws})
	if err != nil {
		f.t.Fatal(err)
	}
	var out []bankfeed.InboxPayload
	for _, it := range resp.Items {
		p, err := bankfeed.OpenInbox(f.keys.Private, f.owner, f.ws.Workspace, it.Encapsulated, it.Ciphertext)
		if err != nil {
			f.t.Fatalf("open inbox item %d: %v", it.ID, err)
		}
		out = append(out, p)
	}
	return out
}

func TestBankFeedLinksAndSealsTheFirstFetch(t *testing.T) {
	f := newBankFixture(t)
	conn := f.link()
	if conn.EnrollmentID != "enr_1" || conn.Status != bankStatusActive || conn.Institution != "Chase" || len(conn.Accounts) != 1 ||
		conn.Accounts[0].LastFour != "1234" {
		t.Fatalf("connection = %+v", conn)
	}
	items := f.inbox()
	if len(items) != 1 {
		t.Fatalf("inbox has %d items, want 1", len(items))
	}
	p := items[0]
	if !p.From.IsZero() || !p.To.Equal(dayOf(f.now)) || p.EnrollmentID != "enr_1" || len(p.Accounts) != 1 ||
		len(p.Accounts[0].Transactions) != 1 || p.Accounts[0].Balance == nil {
		t.Fatalf("first fetch = %+v, want the full history with a balance", p)
	}

	// The token is stored encrypted, never in the clear.
	var raw []byte
	if err := f.store.db.QueryRow(`SELECT token_ciphertext FROM bank_enrollments WHERE enrollment_id = 'enr_1'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "token_1") {
		t.Fatal("the access token is stored in the clear")
	}

	st, err := f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if err != nil || !st.Enabled || !st.HasInboxKey || len(st.Connections) != 1 || st.EnrollmentsUsed != 1 || !st.Connections[0].LastSuccessAt.Equal(f.now) {
		t.Fatalf("Status = %+v, %v", st, err)
	}
}

func TestBankFeedFetchesFromTheLastImportAndKeepsOneItem(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	pulled, _ := f.svc.PullInbox(f.ctx(), backendrpc.PullBankInboxRequest{BankWorkspace: f.ws})

	// Unacknowledged, a later fetch still starts from the full history and
	// replaces the waiting item rather than piling up.
	f.now = f.now.Add(5 * time.Hour)
	f.svc.pollDue(context.Background())
	if items := f.inbox(); len(items) != 1 || !items[0].From.IsZero() {
		t.Fatalf("unacknowledged refetch = %+v", items)
	}
	if acked, err := f.svc.AckInbox(f.ctx(), backendrpc.AckBankInboxRequest{BankWorkspace: f.ws, IDs: []int64{pulled.Items[0].ID}}); err != nil || acked.Acked != 0 {
		t.Fatalf("acknowledging a replaced item = %+v, %v; want nothing acknowledged", acked, err)
	}
	current, _ := f.svc.PullInbox(f.ctx(), backendrpc.PullBankInboxRequest{BankWorkspace: f.ws})
	if acked, err := f.svc.AckInbox(f.ctx(), backendrpc.AckBankInboxRequest{BankWorkspace: f.ws, IDs: []int64{current.Items[0].ID}}); err != nil || acked.Acked != 1 {
		t.Fatalf("AckInbox = %+v, %v", acked, err)
	}
	if items := f.inbox(); len(items) != 0 {
		t.Fatalf("inbox after ack = %d items", len(items))
	}

	// Not due yet: nothing is fetched.
	f.now = f.now.Add(time.Hour)
	f.svc.pollDue(context.Background())
	if items := f.inbox(); len(items) != 0 {
		t.Fatal("a connection was fetched before it was due")
	}

	f.now = f.now.Add(4 * time.Hour)
	f.svc.pollDue(context.Background())
	items := f.inbox()
	if len(items) != 1 {
		t.Fatalf("inbox = %d items", len(items))
	}
	wantFrom := dayOf(time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)).AddDate(0, 0, -bankRefetchDays)
	if !items[0].From.Equal(wantFrom) {
		t.Fatalf("fetch from = %s, want %s (ten days before the last import)", items[0].From, wantFrom)
	}
}

func TestBankFeedMarksALoginThatNeedsTheBankSignInAgain(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	f.api.disconnected = true
	f.now = f.now.Add(5 * time.Hour)
	f.svc.pollDue(context.Background())
	st, _ := f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if st.Connections[0].Status != bankStatusNeedsSignin || st.Connections[0].StatusReason != "disconnected.user_action.mfa_required" {
		t.Fatalf("connection = %+v", st.Connections[0])
	}
	if active, _ := f.store.listActiveBankEnrollments(context.Background()); len(active) != 0 {
		t.Fatal("the poller still fetches a login that needs signing in")
	}

	// Repairing through Teller Connect reuses the enrollment and restores it.
	f.api.disconnected = false
	f.link()
	st, _ = f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if st.Connections[0].Status != bankStatusActive || st.EnrollmentsUsed != 1 {
		t.Fatalf("after repair = %+v", st)
	}
}

func TestBankFeedRefusesBadLinks(t *testing.T) {
	f := newBankFixture(t)
	start, err := f.svc.StartLink(f.ctx(), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws})
	if err != nil {
		t.Fatal(err)
	}
	complete := func(ctx context.Context, nonce string) error {
		_, err := f.svc.CompleteLink(ctx, backendrpc.CompleteBankLinkRequest{BankWorkspace: f.ws, Nonce: nonce, AccessToken: "t", EnrollmentID: "enr_1"})
		return err
	}
	if err := complete(authCtx(f.stranger), start.Nonce); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("another user's nonce: %v", err)
	}
	f.api.verifyErr = errors.New("bad signature")
	if err := complete(f.ctx(), start.Nonce); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("bad signature: %v", err)
	}
	f.api.verifyErr = nil
	if err := complete(f.ctx(), start.Nonce); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a used nonce was accepted again: %v", err)
	}
	expired, _ := f.svc.StartLink(f.ctx(), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws})
	f.now = f.now.Add(bankLinkNonceTTL + time.Minute)
	if err := complete(f.ctx(), expired.Nonce); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("an expired nonce was accepted: %v", err)
	}
	if _, err := f.svc.SetInboxKey(f.ctx(), backendrpc.SetBankInboxKeyRequest{BankWorkspace: f.ws, PublicKey: []byte("short")}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("short inbox key: %v", err)
	}
}

func TestBankFeedKeepsWorkspacesApart(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	other := backendrpc.BankWorkspace{Owner: f.owner, Workspace: f.ws.Workspace}
	if _, err := f.svc.PullInbox(authCtx(f.stranger), backendrpc.PullBankInboxRequest{BankWorkspace: other}); status.Code(err) != codes.NotFound {
		t.Fatalf("a stranger read the inbox: %v", err)
	}
	if _, err := f.svc.Disconnect(authCtx(f.stranger), backendrpc.DisconnectBankRequest{BankWorkspace: other, EnrollmentID: "enr_1"}); status.Code(err) != codes.NotFound {
		t.Fatalf("a stranger disconnected the bank: %v", err)
	}
	// The stranger's own workspace of the same name has nothing.
	st, err := f.svc.Status(authCtx(f.stranger), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if err != nil || len(st.Connections) != 0 {
		t.Fatalf("stranger's status = %+v, %v", st, err)
	}

	// A member the owner shared the workspace with sees and refreshes it.
	if _, err := f.store.db.Exec(`INSERT INTO workspace_members(owner_user_id, workspace_id, member_user_id, role) VALUES(?, ?, ?, 'editor')`,
		f.owner, f.ws.Workspace, f.stranger); err != nil {
		t.Fatal(err)
	}
	if resp, err := f.svc.RefreshNow(authCtx(f.stranger), backendrpc.RefreshBankNowRequest{BankWorkspace: other}); err != nil || resp.Fetched != 0 {
		t.Fatalf("a refresh right after a fetch = %+v, %v; want it skipped", resp, err)
	}
	f.now = f.now.Add(2 * bankRefreshMinGap)
	if resp, err := f.svc.RefreshNow(authCtx(f.stranger), backendrpc.RefreshBankNowRequest{BankWorkspace: other}); err != nil || resp.Fetched != 1 {
		t.Fatalf("member refresh = %+v, %v", resp, err)
	}
}

func TestBankFeedDisconnectKeepsTheCount(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	if _, err := f.svc.Disconnect(f.ctx(), backendrpc.DisconnectBankRequest{BankWorkspace: f.ws, EnrollmentID: "enr_1"}); err != nil {
		t.Fatal(err)
	}
	if len(f.api.deleted) != 1 || f.api.deleted[0] != "token_1" {
		t.Fatalf("Teller access not removed: %v", f.api.deleted)
	}
	st, _ := f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if len(st.Connections) != 0 || st.EnrollmentsUsed != 1 {
		t.Fatalf("after disconnect = %+v", st)
	}
	if items := f.inbox(); len(items) != 0 {
		t.Fatal("the inbox kept a disconnected bank's item")
	}
}

func TestBankFeedForgetsTokensWhenTheAccountIsDeleted(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	if _, err := f.store.DeleteAccount(f.owner); err != nil {
		t.Fatal(err)
	}
	var tokens, inbox int
	_ = f.store.db.QueryRow(`SELECT COUNT(*) FROM bank_enrollments WHERE token_ciphertext IS NOT NULL`).Scan(&tokens)
	_ = f.store.db.QueryRow(`SELECT COUNT(*) FROM bank_inbox`).Scan(&inbox)
	if tokens != 0 || inbox != 0 {
		t.Fatalf("after account deletion: %d tokens, %d inbox items", tokens, inbox)
	}
	if n, _ := f.store.countBankEnrollments(context.Background()); n != 1 {
		t.Fatalf("enrollment count = %d, want it kept", n)
	}
}

func TestBankFeedSwitchedOff(t *testing.T) {
	svc := newBankFeedService(nil, Config{}, nil)
	st, err := svc.Status(authCtx("u"), backendrpc.BankFeedStatusRequest{BankWorkspace: backendrpc.BankWorkspace{Workspace: "w"}})
	if err != nil || st.Enabled {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	if _, err := svc.StartLink(authCtx("u"), backendrpc.StartBankLinkRequest{BankWorkspace: backendrpc.BankWorkspace{Workspace: "w"}}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("StartLink switched off: %v", err)
	}
	rec := httptest.NewRecorder()
	handleTellerWebhook(svc)(rec, httptest.NewRequest(http.MethodPost, "/v1/bankfeed/teller/webhook", strings.NewReader("{}")))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("webhook switched off = %d", rec.Code)
	}
}

func TestBankFeedWebhook(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	f.api.webhookErr = errors.New("bad signature")
	rec := httptest.NewRecorder()
	handleTellerWebhook(f.svc)(rec, httptest.NewRequest(http.MethodPost, "/v1/bankfeed/teller/webhook", strings.NewReader("{}")))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unverified webhook = %d", rec.Code)
	}

	f.api.webhookErr = nil
	f.api.webhook = tellerWebhook{Type: "enrollment.disconnected", EnrollmentID: "enr_1", Reason: "disconnected.credentials_invalid"}
	rec = httptest.NewRecorder()
	handleTellerWebhook(f.svc)(rec, httptest.NewRequest(http.MethodPost, "/v1/bankfeed/teller/webhook", strings.NewReader("{}")))
	if rec.Code != http.StatusOK {
		t.Fatalf("webhook = %d", rec.Code)
	}
	e, _ := f.store.bankEnrollmentByID(context.Background(), "enr_1")
	if e.Status != bankStatusNeedsSignin || e.StatusReason != "disconnected.credentials_invalid" {
		t.Fatalf("enrollment after webhook = %+v", e)
	}
}

// failingAccounts makes Accounts fail while everything else works.
type failingAccounts struct{ *fakeTeller }

func (failingAccounts) Accounts(context.Context, string) ([]bankfeed.TellerAccount, error) {
	return nil, errors.New("bank timed out")
}

func TestBankFeedKeepsALinkTheBankDidNotAnswer(t *testing.T) {
	f := newBankFixture(t)
	f.svc.api = failingAccounts{f.api}
	conn := f.link()
	if conn.EnrollmentID != "enr_1" || conn.Status != bankStatusActive {
		t.Fatalf("connection = %+v", conn)
	}
	if token, err := f.store.bankToken(context.Background(), "enr_1", []byte(f.svc.cfg.MasterKey)); err != nil || token != "token_1" {
		t.Fatalf("token kept = %q, %v", token, err)
	}
	f.svc.api = f.api
	f.now = f.now.Add(5 * time.Hour)
	f.svc.pollDue(context.Background())
	if items := f.inbox(); len(items) != 1 || len(items[0].Accounts) != 1 {
		t.Fatalf("the next fetch did not pick the connection up: %+v", items)
	}
}

func TestBankFeedGuardsTellersEnrollmentLimit(t *testing.T) {
	f := newBankFixture(t)
	f.svc.cfg.Teller.Env = tellerEnvDevelopment
	for i := 0; i < tellerDevelopmentLimit-bankLowConnections; i++ {
		if _, err := f.store.db.Exec(`INSERT INTO bank_enrollments(enrollment_id, owner_user_id, workspace_id, status, created_by, created_at)
VALUES(?, 'someone', 'w', 'removed', 'someone', '')`, "old_"+string(rune('a'+i%26))+time.Duration(i).String()); err != nil {
			t.Fatal(err)
		}
	}
	start := func(req backendrpc.StartBankLinkRequest) error {
		req.BankWorkspace = f.ws
		_, err := f.svc.StartLink(f.ctx(), req)
		return err
	}
	if err := start(backendrpc.StartBankLinkRequest{}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("near the limit without confirming: %v", err)
	}
	if err := start(backendrpc.StartBankLinkRequest{UseLastConnections: true}); err != nil {
		t.Fatalf("near the limit, confirmed: %v", err)
	}
	for i := 0; i < bankLowConnections; i++ {
		if _, err := f.store.db.Exec(`INSERT INTO bank_enrollments(enrollment_id, owner_user_id, workspace_id, status, created_by, created_at)
VALUES(?, 'someone', 'w', 'removed', 'someone', '')`, "last_"+time.Duration(i).String()); err != nil {
			t.Fatal(err)
		}
	}
	if err := start(backendrpc.StartBankLinkRequest{UseLastConnections: true}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("at the limit: %v", err)
	}
	if err := start(backendrpc.StartBankLinkRequest{RepairEnrollmentID: "missing"}); status.Code(err) != codes.NotFound {
		t.Fatalf("repairing an unknown login: %v", err)
	}
}

func TestBankFeedNewInboxKeyRefetchesAndFullHistoryResets(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	current, _ := f.svc.PullInbox(f.ctx(), backendrpc.PullBankInboxRequest{BankWorkspace: f.ws})
	if _, err := f.svc.AckInbox(f.ctx(), backendrpc.AckBankInboxRequest{BankWorkspace: f.ws, IDs: []int64{current.Items[0].ID}}); err != nil {
		t.Fatal(err)
	}

	// A device registers a different key: what waits is resealed for it.
	f.now = f.now.Add(time.Hour)
	if f.keys, _ = bankfeed.GenerateInboxKeyPair(); f.keys.Public == nil {
		t.Fatal("no key")
	}
	if _, err := f.svc.SetInboxKey(f.ctx(), backendrpc.SetBankInboxKeyRequest{BankWorkspace: f.ws, PublicKey: f.keys.Public}); err != nil {
		t.Fatal(err)
	}
	items := f.inbox()
	if len(items) != 1 || items[0].From.IsZero() {
		t.Fatalf("after a new key = %+v, want one item for the new key from the import floor", items)
	}
	st, _ := f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if string(st.InboxPublicKey) != string(f.keys.Public) {
		t.Fatal("Status does not report the key the server seals to")
	}

	// A newly linked account asks for the whole history again.
	if resp, err := f.svc.RefreshNow(f.ctx(), backendrpc.RefreshBankNowRequest{BankWorkspace: f.ws, FullHistory: true}); err != nil || resp.Fetched != 1 {
		t.Fatalf("full-history refresh = %+v, %v", resp, err)
	}
	if items := f.inbox(); len(items) != 1 || !items[0].From.IsZero() {
		t.Fatalf("full-history item = %+v", items)
	}
}

func TestBankFeedFirstInboxKeyFetchesWhatWasLinkedBefore(t *testing.T) {
	f := newBankFixture(t)
	start, err := f.svc.StartLink(f.ctx(), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CompleteLink(f.ctx(), backendrpc.CompleteBankLinkRequest{BankWorkspace: f.ws, Nonce: start.Nonce,
		AccessToken: "token_1", TellerUserID: "usr_1", EnrollmentID: "enr_1", Institution: "Chase", Signatures: []string{"sig"}}); err != nil {
		t.Fatal(err)
	}
	if items := f.inbox(); len(items) != 0 {
		t.Fatalf("sealed with no inbox key: %+v", items)
	}
	if _, err := f.svc.SetInboxKey(f.ctx(), backendrpc.SetBankInboxKeyRequest{BankWorkspace: f.ws, PublicKey: f.keys.Public}); err != nil {
		t.Fatal(err)
	}
	if items := f.inbox(); len(items) != 1 || !items[0].From.IsZero() {
		t.Fatalf("after the first key = %+v, want the full history", items)
	}
}
