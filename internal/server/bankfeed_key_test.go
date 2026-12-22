// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newInboxKeys(t *testing.T) bankfeed.InboxKeyPair {
	t.Helper()
	keys, err := bankfeed.GenerateInboxKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// wantReason checks a refusal's code and structured reason.
func wantReason(t *testing.T, what string, err error, code codes.Code, reason string) {
	t.Helper()
	st := status.Convert(err)
	got := ""
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			got = info.Reason
		}
	}
	if st.Code() != code || got != reason {
		t.Fatalf("%s: %v (reason %q), want %v %q", what, err, got, code, reason)
	}
}

// addMember shares the fixture's workspace with a new account.
func (f *bankFixture) addMember(name, role string) context.Context {
	f.t.Helper()
	id := mustLocalUser(f.t, f.store, name)
	if _, err := f.store.db.Exec(`INSERT INTO workspace_members(owner_user_id, workspace_id, member_user_id, role) VALUES(?, ?, ?, ?)`,
		f.owner, f.ws.Workspace, id, role); err != nil {
		f.t.Fatal(err)
	}
	return authCtx(id)
}

// feedState is everything a refused key replacement must leave alone.
func (f *bankFixture) feedState() string {
	f.t.Helper()
	var out string
	if err := f.store.db.QueryRow(`SELECT
  (SELECT COALESCE(group_concat(hex(public_key)), '') FROM bank_inbox_keys) || '|' ||
  (SELECT COALESCE(group_concat(enrollment_id || status || sync_cursor || inbox_seq || accounts_digest || last_polled_at), '') FROM bank_enrollments) || '|' ||
  (SELECT COALESCE(group_concat(id || hex(ciphertext)), '') FROM bank_inbox)`).Scan(&out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *bankFixture) audited(action string) int {
	f.t.Helper()
	var n int
	if err := f.store.db.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = ? AND target_id = ?`, action,
		bankAuditTarget(f.owner, f.ws.Workspace)).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *bankFixture) registeredKey() []byte {
	f.t.Helper()
	key, _, err := f.store.getBankInboxKey(context.Background(), f.owner, f.ws.Workspace)
	if err != nil {
		f.t.Fatal(err)
	}
	return key
}

// TestBankFeedKeyIsWriteOnceWhileABankIsConnected is the stolen session: no
// role can point a connected bank's history at another key.
func TestBankFeedKeyIsWriteOnceWhileABankIsConnected(t *testing.T) {
	for _, loginStatus := range []string{bankStatusActive, bankStatusNeedsSignin} {
		t.Run(loginStatus, func(t *testing.T) {
			f := newBankFixture(t)
			f.link()
			if err := f.store.setBankEnrollmentStatus(context.Background(), "item_1", loginStatus, ""); err != nil {
				t.Fatal(err)
			}
			editor, stranger := f.addMember("editor", "editor"), authCtx(f.stranger)
			shared := backendrpc.BankWorkspace{Owner: f.owner, Workspace: f.ws.Workspace}
			before, syncs := f.feedState(), len(f.api.cursors())
			set := func(ctx context.Context, ws backendrpc.BankWorkspace, key []byte) error {
				_, err := f.svc.SetInboxKey(ctx, backendrpc.SetBankInboxKeyRequest{BankWorkspace: ws, PublicKey: key})
				return err
			}
			attacker := newInboxKeys(t).Public
			wantReason(t, "owner session", set(f.ctx(), f.ws, attacker), codes.FailedPrecondition, backendrpc.BankErrKeyMismatch)
			wantReason(t, "editor session", set(editor, shared, attacker), codes.FailedPrecondition, backendrpc.BankErrKeyMismatch)
			if err := set(stranger, shared, attacker); status.Code(err) != codes.NotFound {
				t.Fatalf("another account's session: %v", err)
			}
			if _, err := f.store.db.Exec(`UPDATE users SET role = ? WHERE id = ?`, RoleViewer, f.stranger); err != nil {
				t.Fatal(err)
			}
			if err := set(stranger, f.ws, attacker); status.Code(err) != codes.PermissionDenied {
				t.Fatalf("a read-only account's session: %v", err)
			}
			if err := set(f.ctx(), f.ws, f.keys.Public); err != nil {
				t.Fatalf("the registered key again: %v", err)
			}
			if after := f.feedState(); after != before || len(f.api.cursors()) != syncs {
				t.Fatalf("a refused or repeated key changed the feed:\n%s\n%s", before, after)
			}
			if n := f.audited("bankfeed.inbox_key.replace_refused"); n != 2 {
				t.Fatalf("%d refusals audited, want 2", n)
			}
		})
	}
}

func TestBankFeedKeyIsReplaceableWithNoBankConnected(t *testing.T) {
	f := newBankFixture(t)
	f.setKey()
	f.keys = newInboxKeys(t)
	f.setKey()
	if !bytes.Equal(f.registeredKey(), f.keys.Public) {
		t.Fatal("the key was not replaced before any bank was connected")
	}
	f.connect("public-1")
	if _, err := f.svc.Disconnect(f.ctx(), backendrpc.DisconnectBankRequest{BankWorkspace: f.ws, EnrollmentID: "item_1"}); err != nil {
		t.Fatal(err)
	}
	syncs := len(f.api.cursors())
	f.keys = newInboxKeys(t)
	f.setKey()
	if !bytes.Equal(f.registeredKey(), f.keys.Public) || len(f.api.cursors()) != syncs || len(f.pull().Items) != 0 {
		t.Fatal("after the last bank was disconnected, want the key replaced and nothing fetched")
	}
	// Deleting the workspace takes the logins with it, so a new key in a
	// recreated one has no history to receive.
	f.connect("public-2")
	if _, err := f.store.deleteBlobWorkspace(context.Background(), f.owner, f.ws.Workspace, f.now); err != nil {
		t.Fatal(err)
	}
	syncs = len(f.api.cursors())
	f.keys = newInboxKeys(t)
	f.setKey()
	f.pollLater()
	if len(f.api.cursors()) != syncs || len(f.pull().Items) != 0 {
		t.Fatal("a recreated workspace received a deleted one's history")
	}
}

// TestBankFeedKeyChangesAreSerialized runs competing callers through two
// stores on one file, as the server and an operator's command would be.
func TestBankFeedKeyChangesAreSerialized(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "cashflux-server.db")
	var stores [2]*Store
	for i := range stores {
		s, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		stores[i] = s
	}
	master := []byte(strings.Repeat("k", 32))
	now := time.Now()
	link := func(s *Store, ws, item string, key []byte) error {
		if err := s.putBankLinkSession(ctx, "session-"+item, "o", ws, "o", "", now.Add(time.Hour)); err != nil {
			return err
		}
		return s.putBankEnrollment(ctx, bankEnrollment{EnrollmentID: item, OwnerID: "o", WorkspaceID: ws, CreatedAt: now}, "token", master,
			"session-"+item, key, now)
	}

	t.Run("first key with a bank connected", func(t *testing.T) {
		seed := newInboxKeys(t).Public
		if _, err := stores[0].setBankInboxKey(ctx, "o", "first", seed, now); err != nil {
			t.Fatal(err)
		}
		if err := link(stores[0], "first", "item_first", seed); err != nil {
			t.Fatal(err)
		}
		if _, err := stores[0].db.Exec(`DELETE FROM bank_inbox_keys WHERE workspace_id = 'first'`); err != nil {
			t.Fatal(err)
		}
		const callers = 16
		errs := make([]error, callers)
		var wg sync.WaitGroup
		for i := range callers {
			key := newInboxKeys(t).Public
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = stores[i%2].setBankInboxKey(ctx, "o", "first", key, now)
			}()
		}
		wg.Wait()
		won := 0
		for _, err := range errs {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, errBankInboxKeyLocked):
				t.Errorf("unexpected error: %v", err)
			}
		}
		if won != 1 {
			t.Fatalf("%d callers registered a key, want 1", won)
		}
	})

	t.Run("replacement against a link", func(t *testing.T) {
		for i := range 25 {
			ws, item := fmt.Sprintf("race-%d", i), fmt.Sprintf("item_race_%d", i)
			mine, theirs := newInboxKeys(t).Public, newInboxKeys(t).Public
			if _, err := stores[0].setBankInboxKey(ctx, "o", ws, mine, now); err != nil {
				t.Fatal(err)
			}
			var linkErr, setErr error
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); linkErr = link(stores[0], ws, item, mine) }()
			go func() { defer wg.Done(); _, setErr = stores[1].setBankInboxKey(ctx, "o", ws, theirs, now) }()
			wg.Wait()
			key, _, err := stores[0].getBankInboxKey(ctx, "o", ws)
			if err != nil {
				t.Fatal(err)
			}
			live, err := stores[0].listBankEnrollments(ctx, "o", ws)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case linkErr == nil && errors.Is(setErr, errBankInboxKeyLocked) && len(live) == 1 && bytes.Equal(key, mine):
			case errors.Is(linkErr, errBankLinkRefusedNewLogin) && setErr == nil && len(live) == 0 && bytes.Equal(key, theirs):
			default:
				t.Fatalf("round %d: link %v, set %v, %d live logins, key mine %t", i, linkErr, setErr, len(live), bytes.Equal(key, mine))
			}
		}
	})
}

// TestBankFeedLinkNeedsTheRegisteredKey plants a key before the household's
// first link: nothing is attached and Plaid is not even asked.
func TestBankFeedLinkNeedsTheRegisteredKey(t *testing.T) {
	f := newBankFixture(t)
	other := newInboxKeys(t).Public
	start := func(key []byte) (backendrpc.StartBankLinkResponse, error) {
		return f.svc.StartLink(f.ctx(), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws, PublicKey: key})
	}
	_, err := start(f.keys.Public)
	wantReason(t, "start with no key registered", err, codes.FailedPrecondition, backendrpc.BankErrKeyMismatch)
	f.setKey()
	_, err = start(other)
	wantReason(t, "start with another key", err, codes.FailedPrecondition, backendrpc.BankErrKeyMismatch)
	_, err = start(nil)
	wantReason(t, "start from an older app", err, codes.InvalidArgument, backendrpc.BankErrClientOutdated)
	if len(f.api.linkReqs) != 0 {
		t.Fatal("Plaid was asked for a link the server refuses")
	}

	s, err := start(f.keys.Public)
	if err != nil {
		t.Fatal(err)
	}
	complete := func(key []byte) (backendrpc.CompleteBankLinkResponse, error) {
		return f.svc.CompleteLink(f.ctx(), backendrpc.CompleteBankLinkRequest{BankWorkspace: f.ws, SessionID: s.SessionID, PublicToken: "public-1", PublicKey: key})
	}
	_, err = complete(other)
	wantReason(t, "complete with another key", err, codes.FailedPrecondition, backendrpc.BankErrKeyMismatch)
	_, err = complete(nil)
	wantReason(t, "complete from an older app", err, codes.InvalidArgument, backendrpc.BankErrClientOutdated)
	if f.api.exchanges != 0 {
		t.Fatal("the public token was exchanged for a refused link")
	}
	if n := f.audited("bankfeed.link.key_refused"); n != 3 {
		t.Fatalf("%d refused links audited, want 3", n)
	}
	// The session and its public token are still good for the right key.
	if resp, err := complete(f.keys.Public); err != nil || resp.Connection.EnrollmentID != "item_1" {
		t.Fatalf("complete with the registered key = %+v, %v", resp, err)
	}

	// A repair is held to the same key, before and after the bank's sign-in.
	repair, err := f.svc.StartLink(f.ctx(), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws, RepairEnrollmentID: "item_1", PublicKey: f.keys.Public})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.setBankEnrollmentStatus(context.Background(), "item_1", bankStatusNeedsSignin, ""); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.CompleteLink(f.ctx(), backendrpc.CompleteBankLinkRequest{BankWorkspace: f.ws, SessionID: repair.SessionID, PublicKey: other})
	wantReason(t, "repair with another key", err, codes.FailedPrecondition, backendrpc.BankErrKeyMismatch)
	if err := f.store.completeBankRepair(context.Background(), repair.SessionID, "item_1", other, f.now); !errors.Is(err, errBankInboxKeyMismatch) {
		t.Fatalf("store repair with another key: %v", err)
	}
	if e := f.enrollment(); e.Status != bankStatusNeedsSignin {
		t.Fatalf("a refused repair resumed the login: %+v", e)
	}
}

// TestBankFeedLinkRefusedAfterTheExchange replaces the key while Plaid is
// exchanging the public token.
func TestBankFeedLinkRefusedAfterTheExchange(t *testing.T) {
	f := newBankFixture(t)
	f.setKey()
	attacker := newInboxKeys(t).Public
	start, err := f.svc.StartLink(f.ctx(), backendrpc.StartBankLinkRequest{BankWorkspace: f.ws, PublicKey: f.keys.Public})
	if err != nil {
		t.Fatal(err)
	}
	f.api.onExchange = func() {
		if _, err := f.svc.SetInboxKey(f.ctx(), backendrpc.SetBankInboxKeyRequest{BankWorkspace: f.ws, PublicKey: attacker}); err != nil {
			t.Error(err)
		}
	}
	_, err = f.svc.CompleteLink(f.ctx(), backendrpc.CompleteBankLinkRequest{BankWorkspace: f.ws, SessionID: start.SessionID, PublicToken: "public-1", PublicKey: f.keys.Public})
	wantReason(t, "complete after the key changed", err, codes.FailedPrecondition, backendrpc.BankErrKeyMismatch)
	if len(f.api.removed) != 1 || f.api.removed[0] != "access-1" {
		t.Fatalf("removed at Plaid: %v, want the new login", f.api.removed)
	}
	st, err := f.svc.Status(f.ctx(), backendrpc.BankFeedStatusRequest{BankWorkspace: f.ws})
	if err != nil || len(st.Connections) != 0 || st.EnrollmentsUsed != 1 {
		t.Fatalf("Status = %+v, %v; want no connection and the login still counted", st, err)
	}
	var tokens int
	_ = f.store.db.QueryRow(`SELECT COUNT(*) FROM bank_enrollments WHERE token_ciphertext IS NOT NULL`).Scan(&tokens)
	f.pollLater()
	if tokens != 0 || len(f.api.cursors()) != 0 || len(f.pull().Items) != 0 {
		t.Fatal("the refused login kept a token or was fetched")
	}
}

// TestBankFeedLateRefusalLeavesAStoredLoginAlone links again a login the
// workspace already has: a mismatch must not end the working connection.
func TestBankFeedLateRefusalLeavesAStoredLoginAlone(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	before := f.feedState()
	err := f.store.putBankEnrollment(context.Background(), bankEnrollment{EnrollmentID: "item_1", OwnerID: f.owner, WorkspaceID: f.ws.Workspace, CreatedAt: f.now},
		"access-new", []byte(f.svc.cfg.MasterKey), "no-session", newInboxKeys(t).Public, f.now)
	if !errors.Is(err, errBankInboxKeyMismatch) || errors.Is(err, errBankLinkRefusedNewLogin) {
		t.Fatalf("err = %v, want a mismatch that keeps the login", err)
	}
	if token, err := f.store.bankToken(context.Background(), "item_1", []byte(f.svc.cfg.MasterKey)); err != nil || token != "access-1" || f.feedState() != before {
		t.Fatalf("the stored login changed: token %q, %v", token, err)
	}
}

// TestResetBankInboxKeyCommand runs the operator's command on its own
// connection while the server has the database open.
func TestResetBankInboxKeyCommand(t *testing.T) {
	f := newBankFixture(t)
	f.link()
	var path string
	if err := f.store.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	operator, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer operator.Close()
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := RunResetBankInboxKey(context.Background(), operator, args, &out)
		return out.String(), err
	}
	fresh := newInboxKeys(t)
	code := bankfeed.KeyCode(fresh.Public)
	before := f.feedState()

	out, err := run()
	if !errors.Is(err, ErrBankResetIncomplete) || !strings.Contains(out, fmt.Sprintf("-owner %q -workspace %q", f.owner, "home")) {
		t.Fatalf("no arguments: %v\n%s", err, out)
	}
	if out, err = run("-owner", f.stranger); !errors.Is(err, ErrBankResetIncomplete) || !strings.Contains(out, "No matching workspace") {
		t.Fatalf("an owner with no bank feed: %v\n%s", err, out)
	}
	if out, err = run("-owner", f.owner, "-workspace", "typo", "-code", code); !errors.Is(err, errBankResetNoWorkspace) || !strings.Contains(out, `"home"`) {
		t.Fatalf("unknown workspace: %v\n%s", err, out)
	}
	if _, err = run("-owner", f.owner, "-workspace", "home", "-code", code[:len(code)-2]); !errors.Is(err, bankfeed.ErrKeyCode) {
		t.Fatalf("cut code: %v", err)
	}
	if out, err = run("-owner", f.owner, "-workspace", "home", "-code", bankfeed.KeyCode(f.keys.Public)); err != nil || !strings.Contains(out, "nothing was changed") {
		t.Fatalf("the registered key: %v\n%s", err, out)
	}
	if f.feedState() != before {
		t.Fatal("a refused or repeated reset changed the feed")
	}

	if out, err = run("-owner", f.owner, "-workspace", "home", "-code", code); err != nil || !strings.Contains(out, "bank_inbox_key_reset=1 banks=1 dropped_items=1") {
		t.Fatalf("reset: %v\n%s", err, out)
	}
	if n := f.audited("bankfeed.inbox_key.reset"); n != 1 {
		t.Fatalf("%d resets audited, want 1", n)
	}
	// There was no moment without a key, so a stolen session cannot get in.
	_, err = f.svc.SetInboxKey(f.ctx(), backendrpc.SetBankInboxKeyRequest{BankWorkspace: f.ws, PublicKey: newInboxKeys(t).Public})
	wantReason(t, "a replacement right after the reset", err, codes.FailedPrecondition, backendrpc.BankErrKeyMismatch)
	// The running server's next tick brings the whole history for the new key.
	f.keys = fresh
	f.svc.pollDue(context.Background())
	if items := f.inbox(); len(items) != 1 || !items[0].Full || len(items[0].Added) != 1 {
		t.Fatalf("after the reset = %+v, want the whole history", items)
	}
}
