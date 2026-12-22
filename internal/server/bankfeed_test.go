// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/plaid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakePlaid is an in-memory Plaid for the bank feed's tests. history is the
// login's whole current history; queued are the changes the next sync from a
// stored cursor returns, after which they are consumed.
type fakePlaid struct {
	mu          sync.Mutex
	accounts    []bankfeed.BankAccountSnapshot
	history     []bankfeed.PlaidTransaction
	queued      plaid.SyncResult
	gen         int
	status      string
	syncErr     error
	exchangeErr error
	accountsErr error
	// syncAccounts, when set, is what a sync carries instead of every
	// account: Plaid's sync only lists accounts that had transactions.
	syncAccounts []bankfeed.BankAccountSnapshot
	verifyErr    error
	onSync       func()
	onExchange   func()
	linkReqs     []plaid.LinkTokenRequest
	syncCursors  []string
	removed      []string
	exchanges    int
}

func (f *fakePlaid) CreateLinkToken(_ context.Context, req plaid.LinkTokenRequest) (plaid.LinkToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.linkReqs = append(f.linkReqs, req)
	return plaid.LinkToken{Token: fmt.Sprintf("link-sandbox-%d", len(f.linkReqs))}, nil
}

func (f *fakePlaid) ExchangePublicToken(_ context.Context, publicToken string) (plaid.Exchange, error) {
	f.mu.Lock()
	hook := f.onExchange
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exchanges++
	if f.exchangeErr != nil {
		return plaid.Exchange{}, f.exchangeErr
	}
	return plaid.Exchange{AccessToken: "access-" + strings.TrimPrefix(publicToken, "public-"), ItemID: "item_" + strings.TrimPrefix(publicToken, "public-")}, nil
}

func (f *fakePlaid) Accounts(context.Context, string) (bankfeed.AccountsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.accountsErr != nil {
		return bankfeed.AccountsResponse{}, f.accountsErr
	}
	return bankfeed.AccountsResponse{Accounts: f.accounts}, nil
}

func (f *fakePlaid) Sync(_ context.Context, _, cursor string) (plaid.SyncResult, error) {
	f.mu.Lock()
	f.syncCursors = append(f.syncCursors, cursor)
	hook := f.onSync
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.syncErr != nil {
		return plaid.SyncResult{}, f.syncErr
	}
	f.gen++
	carried := f.accounts
	if f.syncAccounts != nil {
		carried = f.syncAccounts
	}
	res := plaid.SyncResult{Accounts: append([]bankfeed.BankAccountSnapshot(nil), carried...), NextCursor: fmt.Sprintf("cursor-%d", f.gen),
		UpdateStatus: f.status}
	if cursor == "" {
		res.Added = append(res.Added, f.history...)
		return res, nil
	}
	res.Added, res.Modified, res.Removed = f.queued.Added, f.queued.Modified, f.queued.Removed
	f.queued = plaid.SyncResult{}
	return res, nil
}

func (f *fakePlaid) RemoveItem(_ context.Context, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, token)
	return nil
}

func (f *fakePlaid) VerifyWebhook(context.Context, string, []byte, time.Time) error {
	return f.verifyErr
}

func (f *fakePlaid) cursors() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.syncCursors...)
}

func balance(s string) bankfeed.PlaidBalances {
	n := json.Number(s)
	return bankfeed.PlaidBalances{Current: &n, ISOCurrencyCode: "USD"}
}

func plaidRow(id, amount, date string) bankfeed.PlaidTransaction {
	return bankfeed.PlaidTransaction{TransactionID: id, AccountID: "acc_1", Amount: json.Number(amount), ISOCurrencyCode: "USD", Date: date, Name: "COFFEE"}
}

type bankFixture struct {
	t        *testing.T
	store    *Store
	svc      *BankFeedService
	api      *fakePlaid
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
	cfg := Config{MasterKey: strings.Repeat("k", 32), Plaid: PlaidConfig{ClientID: "client", Secret: "secret", Env: plaid.EnvSandbox,
		WebhookURL: "https://cash.example/v1/bankfeed/plaid/webhook", PollInterval: 4 * time.Hour, ItemLimit: plaidDefaultItemLimit}}
	api := &fakePlaid{
		accounts: []bankfeed.BankAccountSnapshot{{AccountID: "acc_1", Name: "Checking", Mask: "1234", Type: "depository", Subtype: "checking",
			Balances: balance("100.00")}},
		history: []bankfeed.PlaidTransaction{plaidRow("txn_1", "12.00", "2026-12-10")},
		status:  bankfeed.PlaidUpdateHistoricalComplete,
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

func (f *bankFixture) setKey() {
	f.t.Helper()
	if _, err := f.svc.SetInboxKey(f.ctx(), backendrpc.SetBankInboxKeyRequest{BankWorkspace: f.ws, PublicKey: f.keys.Public}); err != nil {
		f.t.Fatal(err)
	}
}

// connect runs StartLink and CompleteLink for publicToken on a workspace whose
// inbox key is already registered.
func (f *bankFixture) connect(publicToken string) backendrpc.BankConnection {
	f.t.Helper()
	start, err := f.svc.StartLink(f.ctx(), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws, PublicKey: f.keys.Public})
	if err != nil || start.SessionID == "" || start.LinkToken == "" || start.Environment != plaid.EnvSandbox {
		f.t.Fatalf("StartLink = %+v, %v", start, err)
	}
	resp, err := f.svc.CompleteLink(f.ctx(), backendrpc.CompleteBankLinkRequest{BankWorkspace: f.ws, SessionID: start.SessionID,
		PublicKey: f.keys.Public, PublicToken: publicToken, Institution: "Chase", InstitutionID: "ins_3"})
	if err != nil {
		f.t.Fatal(err)
	}
	return resp.Connection
}

func (f *bankFixture) link() backendrpc.BankConnection {
	f.t.Helper()
	f.setKey()
	return f.connect("public-1")
}

func (f *bankFixture) pull() backendrpc.PullBankInboxResponse {
	f.t.Helper()
	resp, err := f.svc.PullInbox(f.ctx(), backendrpc.PullBankInboxRequest{BankWorkspace: f.ws})
	if err != nil {
		f.t.Fatal(err)
	}
	return resp
}

func (f *bankFixture) inbox() []bankfeed.InboxPayload {
	f.t.Helper()
	var out []bankfeed.InboxPayload
	for _, it := range f.pull().Items {
		p, err := bankfeed.OpenInbox(f.keys.Private, f.owner, f.ws.Workspace, it.Encapsulated, it.Ciphertext)
		if err != nil {
			f.t.Fatalf("open inbox item %d: %v", it.ID, err)
		}
		if p.Seq != it.Seq || p.Full != it.Full || p.EnrollmentID != it.EnrollmentID {
			f.t.Fatalf("item %d header (seq %d full %v) does not match its payload (seq %d full %v)", it.ID, it.Seq, it.Full, p.Seq, p.Full)
		}
		out = append(out, p)
	}
	return out
}

func (f *bankFixture) ackAll() {
	f.t.Helper()
	var ids []int64
	for _, it := range f.pull().Items {
		ids = append(ids, it.ID)
	}
	if _, err := f.svc.AckInbox(f.ctx(), backendrpc.AckBankInboxRequest{BankWorkspace: f.ws, IDs: ids}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *bankFixture) enrollment() bankEnrollment {
	f.t.Helper()
	e, err := f.store.bankEnrollmentByID(context.Background(), "item_1")
	if err != nil {
		f.t.Fatal(err)
	}
	return e
}

// pollLater moves the clock past the poll interval and runs the poller.
func (f *bankFixture) pollLater() {
	f.now = f.now.Add(5 * time.Hour)
	f.svc.pollDue(context.Background())
}

func TestBankFeedLinksAndSealsTheFirstFetch(t *testing.T) {
	f := newBankFixture(t)
	conn := f.link()
	if conn.EnrollmentID != "item_1" || conn.Status != bankStatusActive || conn.Institution != "Chase" || len(conn.Accounts) != 1 ||
		conn.Accounts[0].LastFour != "1234" || conn.Accounts[0].Currency != "USD" {
		t.Fatalf("connection = %+v", conn)
	}
	req := f.api.linkReqs[0]
	if req.AccessToken != "" || req.DaysRequested != 730 || req.WebhookURL == "" || len(req.ClientUserID) != 32 || strings.Contains(req.ClientUserID, f.owner) {
		t.Fatalf("link token request = %+v", req)
	}
	items := f.inbox()
	if len(items) != 1 {
		t.Fatalf("inbox has %d items, want 1", len(items))
	}
	p := items[0]
	if !p.Full || p.Seq != 1 || p.EnrollmentID != "item_1" || p.Institution != "Chase" || len(p.Added) != 1 || len(p.Accounts) != 1 ||
		p.Accounts[0].EnrollmentID != "item_1" || p.Accounts[0].Balances.Current.String() != "100.00" {
		t.Fatalf("first fetch = %+v, want the full history with balances", p)
	}
	if cur := f.api.cursors(); len(cur) != 1 || cur[0] != "" {
		t.Fatalf("sync cursors = %q, want one sync from an empty cursor", cur)
	}
	if e := f.enrollment(); e.SyncCursor != "cursor-1" || e.InboxSeq != 1 || e.InstitutionID != "ins_3" || e.UpdateStatus != bankfeed.PlaidUpdateHistoricalComplete {
		t.Fatalf("enrollment = %+v", e)
	}

	// The token is stored encrypted, never in the clear.
	var raw []byte
	if err := f.store.db.QueryRow(`SELECT token_ciphertext FROM bank_enrollments WHERE enrollment_id = 'item_1'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "access-1") {
		t.Fatal("the access token is stored in the clear")
	}
	st, err := f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if err != nil || !st.Enabled || !st.HasInboxKey || len(st.Connections) != 1 || st.EnrollmentsUsed != 1 || st.EnrollmentsLimit != 10 ||
		!st.Connections[0].LastSuccessAt.Equal(f.now) || st.Connections[0].UpdateStatus != backendrpc.BankUpdateHistoricalComplete {
		t.Fatalf("Status = %+v, %v", st, err)
	}
}

func TestBankFeedAppendsAnOrderedChangeStream(t *testing.T) {
	f := newBankFixture(t)
	f.link()

	// Nothing changed and the balances are the same: nothing is stored, but
	// the cursor still moves.
	f.pollLater()
	if items := f.inbox(); len(items) != 1 {
		t.Fatalf("an unchanged poll stored an item: %d items", len(items))
	}
	if e := f.enrollment(); e.SyncCursor != "cursor-2" || e.InboxSeq != 1 {
		t.Fatalf("after an unchanged poll: %+v", e)
	}

	// New rows: one change item, after the first, continuing from the cursor.
	f.api.queued = plaid.SyncResult{Added: []bankfeed.PlaidTransaction{plaidRow("txn_2", "3.00", "2026-12-14")},
		Removed: []bankfeed.RemovedTransaction{{TransactionID: "txn_0", AccountID: "acc_1"}}}
	f.pollLater()
	items := f.inbox()
	if len(items) != 2 || items[0].Seq != 1 || items[1].Seq != 2 || items[1].Full || len(items[1].Added) != 1 || len(items[1].Removed) != 1 {
		t.Fatalf("stream = %+v", items)
	}
	if cur := f.api.cursors(); cur[len(cur)-1] != "cursor-2" {
		t.Fatalf("sync started from %q, want the stored cursor", cur[len(cur)-1])
	}

	// A balance change alone is worth an item.
	f.api.accounts[0].Balances = balance("88.00")
	f.pollLater()
	items = f.inbox()
	if len(items) != 3 || items[2].Seq != 3 || len(items[2].Added) != 0 || items[2].Accounts[0].Balances.Current.String() != "88.00" {
		t.Fatalf("after a balance change = %+v", items)
	}
	// No balance is stored readable on the server.
	var digest string
	_ = f.store.db.QueryRow(`SELECT accounts_digest FROM bank_enrollments WHERE enrollment_id = 'item_1'`).Scan(&digest)
	if digest == "" || strings.Contains(digest, "88") {
		t.Fatalf("accounts digest = %q", digest)
	}

	// Acknowledging deletes; acknowledging again changes nothing; seq never
	// goes back after acks.
	f.ackAll()
	if acked, _ := f.svc.AckInbox(f.ctx(), backendrpc.AckBankInboxRequest{BankWorkspace: f.ws, IDs: []int64{1}}); acked.Acked != 0 {
		t.Fatal("an acknowledged item was acknowledged again")
	}
	f.api.queued = plaid.SyncResult{Modified: []bankfeed.PlaidTransaction{plaidRow("txn_2", "3.50", "2026-12-14")}}
	f.pollLater()
	if items := f.inbox(); len(items) != 1 || items[0].Seq != 4 || len(items[0].Modified) != 1 {
		t.Fatalf("after acks = %+v", items)
	}

	// Not due yet: nothing is fetched.
	before := len(f.api.cursors())
	f.now = f.now.Add(time.Hour)
	f.svc.pollDue(context.Background())
	if len(f.api.cursors()) != before {
		t.Fatal("a login was fetched before it was due")
	}
}

func TestBankFeedConfirmsAQuietLoginEveryFewDays(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	f.ackAll()

	// Quiet polls within bankHeartbeatEvery store nothing.
	f.pollLater()
	if items := f.inbox(); len(items) != 0 {
		t.Fatalf("a quiet poll soon after an item stored %d items", len(items))
	}
	// Once the last item is bankHeartbeatEvery old, a quiet poll stores one
	// carrying the balances and nothing else, and the clock restarts.
	f.now = f.now.Add(bankHeartbeatEvery)
	f.pollLater()
	items := f.inbox()
	if len(items) != 1 || items[0].Full || len(items[0].Added)+len(items[0].Modified)+len(items[0].Removed) != 0 ||
		len(items[0].Accounts) == 0 || !items[0].FetchedAt.Equal(f.now) {
		t.Fatalf("heartbeat item = %+v", items)
	}
	if e := f.enrollment(); !e.LastItemAt.Equal(f.now) {
		t.Fatalf("LastItemAt = %v, want %v", e.LastItemAt, f.now)
	}
	f.pollLater()
	if items := f.inbox(); len(items) != 1 {
		t.Fatalf("a quiet poll right after the heartbeat stored another item: %d", len(items))
	}
}

func TestBankFeedWaitsUntilPlaidHasTransactions(t *testing.T) {
	f := newBankFixture(t)
	f.api.status, f.api.history = bankfeed.PlaidUpdateNotReady, nil
	f.link()
	if items := f.inbox(); len(items) != 0 {
		t.Fatalf("an empty whole history was sealed: %+v", items)
	}
	e := f.enrollment()
	if e.SyncCursor != "" || e.InboxSeq != 0 || e.UpdateStatus != bankfeed.PlaidUpdateNotReady || !e.LastSuccessAt.IsZero() {
		t.Fatalf("enrollment while not ready = %+v", e)
	}
	f.api.status, f.api.history = bankfeed.PlaidUpdateInitialComplete, []bankfeed.PlaidTransaction{plaidRow("txn_1", "1.00", "2026-12-12")}
	f.pollLater()
	if items := f.inbox(); len(items) != 1 || !items[0].Full || items[0].Seq != 1 || len(items[0].Added) != 1 {
		t.Fatalf("once ready = %+v", items)
	}
}

func TestBankFeedMarksALoginThatNeedsTheBankSignInAgain(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	f.api.syncErr = &plaid.APIError{Status: 400, Type: "ITEM_ERROR", Code: plaid.CodeItemLoginRequired}
	f.pollLater()
	st, _ := f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if st.Connections[0].Status != bankStatusNeedsSignin || st.Connections[0].StatusReason != backendrpc.BankReasonLoginRequired {
		t.Fatalf("connection = %+v", st.Connections[0])
	}
	if active, _ := f.store.listActiveBankEnrollments(context.Background()); len(active) != 0 {
		t.Fatal("the poller still fetches a login that needs signing in")
	}

	// Repair opens Link in update mode with the login's token, needs no
	// public token and uses no new login, even at the limit.
	f.svc.cfg.Plaid.ItemLimit = 1
	f.api.syncErr = nil
	start, err := f.svc.StartLink(f.ctx(), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws, RepairEnrollmentID: "item_1", PublicKey: f.keys.Public})
	if err != nil {
		t.Fatalf("repair at the limit: %v", err)
	}
	if req := f.api.linkReqs[len(f.api.linkReqs)-1]; req.AccessToken != "access-1" {
		t.Fatalf("repair link token request = %+v", req)
	}
	exchanges := f.api.exchanges
	resp, err := f.svc.CompleteLink(f.ctx(), backendrpc.CompleteBankLinkRequest{BankWorkspace: f.ws, SessionID: start.SessionID, PublicKey: f.keys.Public})
	if err != nil || resp.Connection.Status != bankStatusActive || resp.Connection.EnrollmentID != "item_1" || f.api.exchanges != exchanges {
		t.Fatalf("repair = %+v, %v (exchanges %d → %d)", resp, err, exchanges, f.api.exchanges)
	}
	st, _ = f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if st.Connections[0].Status != bankStatusActive || st.Connections[0].StatusReason != "" || st.EnrollmentsUsed != 1 {
		t.Fatalf("after repair = %+v", st)
	}
	// A repair session resolves only to its own login, even with a public
	// token for another.
	start, _ = f.svc.StartLink(f.ctx(), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws, RepairEnrollmentID: "item_1", PublicKey: f.keys.Public})
	resp, err = f.svc.CompleteLink(f.ctx(), backendrpc.CompleteBankLinkRequest{BankWorkspace: f.ws, SessionID: start.SessionID, PublicKey: f.keys.Public, PublicToken: "public-2"})
	if err != nil || resp.Connection.EnrollmentID != "item_1" || f.api.exchanges != exchanges {
		t.Fatalf("repair with a public token = %+v, %v", resp, err)
	}
}

func TestBankFeedLinkSessions(t *testing.T) {
	f := newBankFixture(t)
	f.setKey()
	start, err := f.svc.StartLink(f.ctx(), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws, PublicKey: f.keys.Public})
	if err != nil {
		t.Fatal(err)
	}
	complete := func(ctx context.Context, session, publicToken string) (backendrpc.CompleteBankLinkResponse, error) {
		return f.svc.CompleteLink(ctx, backendrpc.CompleteBankLinkRequest{BankWorkspace: f.ws, SessionID: session, PublicKey: f.keys.Public, PublicToken: publicToken})
	}
	if _, err := complete(authCtx(f.stranger), start.SessionID, "public-1"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("another user's session: %v", err)
	}
	if _, err := complete(f.ctx(), start.SessionID, ""); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("no public token: %v", err)
	}
	// A failed exchange leaves the session usable, so the retry still saves
	// the login Plaid already counts.
	f.api.exchangeErr = &plaid.APIError{Status: 500, Code: "INTERNAL_SERVER_ERROR"}
	if _, err := complete(f.ctx(), start.SessionID, "public-1"); status.Code(err) != codes.Unavailable {
		t.Fatalf("failed exchange: %v", err)
	}
	f.api.exchangeErr = nil
	first, err := complete(f.ctx(), start.SessionID, "public-1")
	if err != nil || first.Connection.EnrollmentID != "item_1" {
		t.Fatalf("retry after a failed exchange = %+v, %v", first, err)
	}
	// Completing the same session again (a lost reply) answers with the same
	// login and exchanges nothing.
	exchanges := f.api.exchanges
	again, err := complete(f.ctx(), start.SessionID, "public-1")
	if err != nil || again.Connection.EnrollmentID != "item_1" || f.api.exchanges != exchanges {
		t.Fatalf("second completion = %+v, %v", again, err)
	}
	expired, _ := f.svc.StartLink(f.ctx(), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws, PublicKey: f.keys.Public})
	f.now = f.now.Add(bankLinkSessionTTL + time.Minute)
	if _, err := complete(f.ctx(), expired.SessionID, "public-2"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("an expired session was accepted: %v", err)
	}
	if _, err := complete(f.ctx(), "", "public-2"); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("no session: %v", err)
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
	if _, err := f.svc.Disconnect(authCtx(f.stranger), backendrpc.DisconnectBankRequest{BankWorkspace: other, EnrollmentID: "item_1"}); status.Code(err) != codes.NotFound {
		t.Fatalf("a stranger disconnected the bank: %v", err)
	}
	if _, err := f.svc.StartLink(authCtx(f.stranger), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws, RepairEnrollmentID: "item_1", PublicKey: f.keys.Public}); status.Code(err) != codes.NotFound {
		t.Fatalf("a stranger repaired another workspace's login: %v", err)
	}
	st, err := f.svc.Status(authCtx(f.stranger), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if err != nil || len(st.Connections) != 0 {
		t.Fatalf("stranger's status = %+v, %v", st, err)
	}

	// A member the owner shared the workspace with sees and refreshes it,
	// at most once a minute.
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
	if _, err := f.svc.Disconnect(f.ctx(), backendrpc.DisconnectBankRequest{BankWorkspace: f.ws, EnrollmentID: "item_1"}); err != nil {
		t.Fatal(err)
	}
	if len(f.api.removed) != 1 || f.api.removed[0] != "access-1" {
		t.Fatalf("Plaid item not removed: %v", f.api.removed)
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
	var tokens, inbox, cursors int
	_ = f.store.db.QueryRow(`SELECT COUNT(*) FROM bank_enrollments WHERE token_ciphertext IS NOT NULL`).Scan(&tokens)
	_ = f.store.db.QueryRow(`SELECT COUNT(*) FROM bank_inbox`).Scan(&inbox)
	_ = f.store.db.QueryRow(`SELECT COUNT(*) FROM bank_enrollments WHERE sync_cursor != ''`).Scan(&cursors)
	if tokens != 0 || inbox != 0 || cursors != 0 {
		t.Fatalf("after account deletion: %d tokens, %d inbox items, %d cursors", tokens, inbox, cursors)
	}
	if n, _ := f.store.countBankEnrollments(context.Background()); n != 1 {
		t.Fatalf("login count = %d, want it kept", n)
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
	handlePlaidWebhook(svc)(rec, httptest.NewRequest(http.MethodPost, "/v1/bankfeed/plaid/webhook", strings.NewReader("{}")))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("webhook switched off = %d", rec.Code)
	}
}

func webhook(t *testing.T, f *bankFixture, body string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/bankfeed/plaid/webhook", strings.NewReader(body))
	req.Header.Set("Plaid-Verification", "token")
	handlePlaidWebhook(f.svc)(rec, req)
	return rec.Code
}

func TestBankFeedWebhook(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	f.api.verifyErr = errors.New("bad signature")
	if code := webhook(t, f, `{}`); code != http.StatusUnauthorized {
		t.Fatalf("unverified webhook = %d", code)
	}
	f.api.verifyErr = nil
	if code := webhook(t, f, `not json`); code != http.StatusBadRequest {
		t.Fatalf("malformed webhook = %d", code)
	}
	if code := webhook(t, f, `{"webhook_type":"TRANSACTIONS","webhook_code":"SYNC_UPDATES_AVAILABLE","item_id":"item_unknown"}`); code != http.StatusOK {
		t.Fatalf("unknown login = %d", code)
	}

	// New transactions fetch the login now, not waiting for the poller.
	f.api.queued = plaid.SyncResult{Added: []bankfeed.PlaidTransaction{plaidRow("txn_2", "3.00", "2026-12-14")}}
	if code := webhook(t, f, `{"webhook_type":"TRANSACTIONS","webhook_code":"SYNC_UPDATES_AVAILABLE","item_id":"item_1"}`); code != http.StatusOK {
		t.Fatalf("sync updates = %d", code)
	}
	if items := f.inbox(); len(items) != 2 || items[1].Seq != 2 {
		t.Fatalf("after SYNC_UPDATES_AVAILABLE = %+v", items)
	}

	webhook(t, f, `{"webhook_type":"ITEM","webhook_code":"PENDING_DISCONNECT","item_id":"item_1"}`)
	if e := f.enrollment(); e.Status != bankStatusActive || e.StatusReason != backendrpc.BankReasonPendingDisconnect {
		t.Fatalf("after PENDING_DISCONNECT = %+v", e)
	}
	// The early warning survives the next fetch; only a repair clears it.
	f.pollLater()
	if e := f.enrollment(); e.StatusReason != backendrpc.BankReasonPendingDisconnect {
		t.Fatalf("a fetch cleared the PENDING_DISCONNECT warning: %+v", e)
	}
	webhook(t, f, `{"webhook_type":"ITEM","webhook_code":"ERROR","item_id":"item_1","error":{"error_type":"ITEM_ERROR","error_code":"ITEM_LOGIN_REQUIRED"}}`)
	if e := f.enrollment(); e.Status != bankStatusNeedsSignin || e.StatusReason != backendrpc.BankReasonLoginRequired {
		t.Fatalf("after ITEM_LOGIN_REQUIRED = %+v", e)
	}
	f.api.queued = plaid.SyncResult{Added: []bankfeed.PlaidTransaction{plaidRow("txn_3", "4.00", "2026-12-15")}}
	webhook(t, f, `{"webhook_type":"ITEM","webhook_code":"LOGIN_REPAIRED","item_id":"item_1"}`)
	if e := f.enrollment(); e.Status != bankStatusActive || e.StatusReason != "" || e.InboxSeq != 3 {
		t.Fatalf("after LOGIN_REPAIRED = %+v, want active and fetched", e)
	}
	webhook(t, f, `{"webhook_type":"ITEM","webhook_code":"USER_PERMISSION_REVOKED","item_id":"item_1"}`)
	st, _ := f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if len(st.Connections) != 0 || st.EnrollmentsUsed != 1 {
		t.Fatalf("after USER_PERMISSION_REVOKED = %+v", st)
	}
	var tokens int
	_ = f.store.db.QueryRow(`SELECT COUNT(*) FROM bank_enrollments WHERE token_ciphertext IS NOT NULL`).Scan(&tokens)
	if tokens != 0 {
		t.Fatal("a revoked login kept its token")
	}
	// Notices that arrive after the login is gone never bring it back.
	webhook(t, f, `{"webhook_type":"ITEM","webhook_code":"LOGIN_REPAIRED","item_id":"item_1"}`)
	webhook(t, f, `{"webhook_type":"ITEM","webhook_code":"ERROR","item_id":"item_1","error":{"error_type":"ITEM_ERROR","error_code":"ITEM_LOGIN_REQUIRED"}}`)
	webhook(t, f, `{"webhook_type":"ITEM","webhook_code":"PENDING_DISCONNECT","item_id":"item_1"}`)
	var stored string
	_ = f.store.db.QueryRow(`SELECT status FROM bank_enrollments WHERE enrollment_id = 'item_1'`).Scan(&stored)
	if stored != bankStatusRemoved {
		t.Fatalf("a removed login came back as %q", stored)
	}
	if st, _ = f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws}); len(st.Connections) != 0 {
		t.Fatalf("a removed login is listed again: %+v", st.Connections)
	}
}

func TestBankFeedKeepsALinkTheBankDidNotAnswer(t *testing.T) {
	f := newBankFixture(t)
	f.api.accountsErr = errors.New("bank timed out")
	f.api.syncErr = errors.New("bank timed out")
	conn := f.link()
	if conn.EnrollmentID != "item_1" || conn.Status != bankStatusActive || len(conn.Accounts) != 0 {
		t.Fatalf("connection = %+v", conn)
	}
	if token, err := f.store.bankToken(context.Background(), "item_1", []byte(f.svc.cfg.MasterKey)); err != nil || token != "access-1" {
		t.Fatalf("token kept = %q, %v", token, err)
	}
	f.api.accountsErr, f.api.syncErr = nil, nil
	f.pollLater()
	if items := f.inbox(); len(items) != 1 || len(items[0].Accounts) != 1 || !items[0].Full {
		t.Fatalf("the next fetch did not pick the login up: %+v", items)
	}
	st, _ := f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if len(st.Connections[0].Accounts) != 1 {
		t.Fatalf("accounts after the fetch = %+v", st.Connections[0])
	}
}

func TestBankFeedGuardsPlaidsItemLimit(t *testing.T) {
	f := newBankFixture(t)
	insert := func(prefix string, n int) {
		for i := 0; i < n; i++ {
			if _, err := f.store.db.Exec(`INSERT INTO bank_enrollments(enrollment_id, owner_user_id, workspace_id, status, created_by, created_at)
VALUES(?, 'someone', 'w', 'removed', 'someone', '')`, fmt.Sprintf("%s_%d", prefix, i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.setKey()
	insert("old", plaidDefaultItemLimit-bankLowConnections)
	start := func(req backendrpc.StartBankLinkRequest) error {
		req.BankWorkspace, req.PublicKey = f.ws, f.keys.Public
		_, err := f.svc.StartLink(f.ctx(), req)
		return err
	}
	if err := start(backendrpc.StartBankLinkRequest{}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("near the limit without confirming: %v", err)
	}
	if err := start(backendrpc.StartBankLinkRequest{UseLastConnections: true}); err != nil {
		t.Fatalf("near the limit, confirmed: %v", err)
	}
	insert("last", bankLowConnections)
	if err := start(backendrpc.StartBankLinkRequest{UseLastConnections: true}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("at the limit: %v", err)
	}
	if err := start(backendrpc.StartBankLinkRequest{RepairEnrollmentID: "missing"}); status.Code(err) != codes.NotFound {
		t.Fatalf("repairing an unknown login: %v", err)
	}
	f.svc.cfg.Plaid.ItemLimit = 0
	if err := start(backendrpc.StartBankLinkRequest{}); err != nil {
		t.Fatalf("no limit: %v", err)
	}
}

func TestBankFeedNewInboxKeyRefetchesTheWholeHistory(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	f.api.queued = plaid.SyncResult{Added: []bankfeed.PlaidTransaction{plaidRow("txn_2", "3.00", "2026-12-14")}}
	f.pollLater()
	if len(f.inbox()) != 2 {
		t.Fatal("setup: want two waiting items")
	}

	// The operator replaces the key right after a fetch: what waited is dropped
	// and the next check, not a poll interval later, seals the whole history
	// again for the new key.
	f.now = f.now.Add(time.Second)
	f.api.history = append(f.api.history, plaidRow("txn_2", "3.00", "2026-12-14"))
	f.keys, _ = bankfeed.GenerateInboxKeyPair()
	if res, err := f.store.resetBankInboxKey(context.Background(), f.owner, f.ws.Workspace, f.keys.Public, f.now); err != nil ||
		res != (bankResetResult{Changed: true, Dropped: 2, Logins: 1}) {
		t.Fatalf("reset = %+v, %v", res, err)
	}
	if len(f.inbox()) != 0 {
		t.Fatal("items sealed to the old key are still waiting")
	}
	f.svc.pollDue(context.Background())
	items := f.inbox()
	if len(items) != 1 || !items[0].Full || items[0].Seq != 3 || len(items[0].Added) != 2 {
		t.Fatalf("after a new key = %+v, want one full item for the new key", items)
	}
	st, _ := f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if string(st.InboxPublicKey) != string(f.keys.Public) {
		t.Fatal("Status does not report the key the server seals to")
	}
	// The same key again changes nothing.
	syncs := len(f.api.cursors())
	f.setKey()
	if len(f.api.cursors()) != syncs || len(f.inbox()) != 1 {
		t.Fatal("registering the same key again refetched")
	}

	// A newly linked account asks for the whole history: one full item
	// replaces everything waiting.
	f.api.queued = plaid.SyncResult{Added: []bankfeed.PlaidTransaction{plaidRow("txn_3", "1.00", "2026-12-15")}}
	f.pollLater()
	if resp, err := f.svc.RefreshNow(f.ctx(), backendrpc.RefreshBankNowRequest{BankWorkspace: f.ws, FullHistory: true}); err != nil || resp.Fetched != 1 {
		t.Fatalf("full-history refresh = %+v, %v", resp, err)
	}
	if items := f.inbox(); len(items) != 1 || !items[0].Full || items[0].Seq != 5 {
		t.Fatalf("full-history item = %+v", items)
	}
	if cur := f.api.cursors(); cur[len(cur)-1] != "" {
		t.Fatalf("full history synced from %q", cur[len(cur)-1])
	}
}

func TestBankFeedFirstInboxKeyFetchesWhatWasLinkedBefore(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	// A login linked before linking required a key.
	for _, q := range []string{`DELETE FROM bank_inbox_keys`, `DELETE FROM bank_inbox`, `UPDATE bank_enrollments SET sync_cursor = ''`} {
		if _, err := f.store.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	f.api.syncCursors = nil
	f.pollLater()
	if items := f.inbox(); len(items) != 0 {
		t.Fatalf("sealed with no inbox key: %+v", items)
	}
	if len(f.api.cursors()) != 0 {
		t.Fatal("Plaid was asked for changes nobody could receive")
	}
	f.setKey()
	if items := f.inbox(); len(items) != 1 || !items[0].Full {
		t.Fatalf("after the first key = %+v, want the full history", items)
	}
}

func TestBankFeedDropsAFetchTheInboxMovedPast(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	// The key changes while a fetch is in flight: its item, sealed to the old
	// key, must not be stored, and its cursor must not be kept.
	f.api.queued = plaid.SyncResult{Added: []bankfeed.PlaidTransaction{plaidRow("txn_2", "3.00", "2026-12-14")}}
	newKeys, _ := bankfeed.GenerateInboxKeyPair()
	f.api.onSync = func() {
		f.api.onSync = nil
		if _, err := f.store.resetBankInboxKey(context.Background(), f.owner, f.ws.Workspace, newKeys.Public, f.now); err != nil {
			t.Error(err)
		}
	}
	f.now = f.now.Add(5 * time.Hour)
	if f.svc.poll(context.Background(), "item_1", false) {
		t.Fatal("a fetch sealed to a replaced key was stored")
	}
	if e := f.enrollment(); e.SyncCursor != "" || e.InboxSeq != 1 {
		t.Fatalf("enrollment after the dropped fetch = %+v, want the cursor reset by the key change", e)
	}
	var waiting int
	_ = f.store.db.QueryRow(`SELECT COUNT(*) FROM bank_inbox`).Scan(&waiting)
	if waiting != 0 {
		t.Fatalf("%d items waiting, want none", waiting)
	}
}

func TestBankFeedLongBacklogBecomesOneFullItem(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	// Nobody has imported for over 60 days.
	f.now = f.now.Add(bankInboxMaxAge + time.Hour)
	f.api.queued = plaid.SyncResult{Added: []bankfeed.PlaidTransaction{plaidRow("txn_2", "3.00", "2026-12-14")}}
	f.svc.pollDue(context.Background())
	items := f.inbox()
	if len(items) != 1 || !items[0].Full || items[0].Seq != 2 {
		t.Fatalf("after a long backlog = %+v, want one full item", items)
	}
	if cur := f.api.cursors(); cur[len(cur)-1] != "" {
		t.Fatalf("backlog refetch synced from %q", cur[len(cur)-1])
	}
}

func TestPlaidConfigValidation(t *testing.T) {
	ok := PlaidConfig{ClientID: "id", Secret: "s", Env: plaid.EnvSandbox, PollInterval: 4 * time.Hour, ItemLimit: 10}
	key := strings.Repeat("k", 32)
	if err := ok.validate(key); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	if err := (PlaidConfig{}).validate(""); err != nil {
		t.Fatalf("switched off: %v", err)
	}
	for name, mutate := range map[string]func(*PlaidConfig) (masterKey string){
		"secret without id":   func(c *PlaidConfig) string { c.ClientID = ""; return key },
		"id without secret":   func(c *PlaidConfig) string { c.Secret = ""; return key },
		"unknown env":         func(c *PlaidConfig) string { c.Env = "development"; return key },
		"no master key":       func(c *PlaidConfig) string { return "" },
		"poll too often":      func(c *PlaidConfig) string { c.PollInterval = time.Minute; return key },
		"bad item limit":      func(c *PlaidConfig) string { c.ItemLimit = -1; return key },
		"http webhook":        func(c *PlaidConfig) string { c.WebhookURL = "http://cash.example/hook"; return key },
		"relative base url":   func(c *PlaidConfig) string { c.BaseURL = "/plaid"; return key },
		"unreadable interval": func(c *PlaidConfig) string { c.PollInterval = 0; return key },
	} {
		c := ok
		mk := mutate(&c)
		if err := c.validate(mk); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	t.Setenv("CASHFLUX_SERVER_PLAID_CLIENT_ID", "id")
	t.Setenv("CASHFLUX_SERVER_PLAID_SECRET", "s")
	t.Setenv("CASHFLUX_SERVER_PLAID_ITEM_LIMIT", "lots")
	if c := plaidConfigFromEnv(); c.Env != plaid.EnvSandbox || c.PollInterval != 4*time.Hour || c.ItemLimit != -1 || c.apiBaseURL() != plaid.SandboxURL {
		t.Fatalf("from env = %+v", c)
	}
}

// TestBankFeedSendsEveryAccountsBalance covers what Plaid's sandbox showed: a
// sync lists only the accounts that had transactions, so a loan's balance must
// come from /accounts/get. When that read fails, the sync's list is used.
func TestBankFeedSendsEveryAccountsBalance(t *testing.T) {
	f := newBankFixture(t)
	loan := bankfeed.BankAccountSnapshot{AccountID: "acc_loan", Name: "Mortgage", Mask: "9999", Type: "loan", Subtype: "mortgage",
		Balances: balance("56302.06")}
	f.api.accounts = append(f.api.accounts, loan)
	f.api.syncAccounts = f.api.accounts[:1]
	f.link()
	items := f.inbox()
	if len(items) != 1 || len(items[0].Accounts) != 2 || items[0].Accounts[1].AccountID != "acc_loan" ||
		items[0].Accounts[1].Balances.Current == nil || items[0].Accounts[1].Balances.Current.String() != "56302.06" {
		t.Fatalf("first item accounts = %+v, want the loan with its balance", items)
	}

	f.ackAll()
	f.api.accountsErr = errors.New("bank timed out")
	f.api.queued = plaid.SyncResult{Added: []bankfeed.PlaidTransaction{plaidRow("txn_9", "4.00", "2026-12-14")}}
	f.pollLater()
	items = f.inbox()
	if len(items) != 1 || len(items[0].Added) != 1 || len(items[0].Accounts) != 1 {
		t.Fatalf("with /accounts/get failing = %+v, want the change with the sync's accounts", items)
	}
}
