// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/plaid"
	"github.com/monstercameron/CashFlux/internal/pushnotice"
	"github.com/monstercameron/CashFlux/internal/webpush/webpushtest"
	"google.golang.org/grpc/codes"
)

const pushTestContact = "mailto:ops@example.com"

// delivered is one notification a fake push service accepted.
type delivered struct {
	endpoint string
	notice   pushnotice.Notice
	topic    string
}

// fakePushService stands in for the browsers' push services: it checks each
// request the way a real one does, opens it with the browser's keys, and
// answers with the status set for the endpoint (201 by default).
type fakePushService struct {
	t        *testing.T
	now      func() time.Time
	mu       sync.Mutex
	browsers map[string]*webpushtest.Browser
	status   map[string]int
	got      []delivered
	key      string
}

func (f *fakePushService) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	endpoint := r.URL.String()
	claims, key, err := webpushtest.Verify(r, f.now())
	if err != nil {
		f.t.Errorf("push service would refuse the request: %v", err)
	}
	if claims.Sub != pushTestContact {
		f.t.Errorf("contact = %q, want %q", claims.Sub, pushTestContact)
	}
	f.key = key
	browser := f.browsers[endpoint]
	if browser == nil {
		f.t.Errorf("notification sent to an endpoint nobody subscribed: %s", endpoint)
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	}
	code := f.status[endpoint]
	if code == 0 {
		code = http.StatusCreated
	}
	if code == http.StatusCreated {
		body, _ := io.ReadAll(r.Body)
		plain, err := browser.Open(body)
		if err != nil {
			f.t.Errorf("browser could not open the notification: %v", err)
		}
		var n pushnotice.Notice
		if err := json.Unmarshal(plain, &n); err != nil {
			f.t.Errorf("notification is not what the service worker reads: %v", err)
		}
		f.got = append(f.got, delivered{endpoint: endpoint, notice: n, topic: r.Header.Get("Topic")})
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(nil))}, nil
}

// take returns what was delivered since the last call.
func (f *fakePushService) take() []delivered {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.got
	f.got = nil
	return out
}

type pushFixture struct {
	*bankFixture
	push    *PushService
	service *fakePushService
}

// newPushFixture is a bank fixture whose feed sends notifications to a fake
// push service, inline.
func newPushFixture(t *testing.T) *pushFixture {
	t.Helper()
	b := newBankFixture(t)
	cfg := b.svc.cfg
	cfg.PushContact = pushTestContact
	push, err := NewPushService(b.store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	service := &fakePushService{t: t, now: func() time.Time { return b.now }, browsers: map[string]*webpushtest.Browser{}, status: map[string]int{}}
	push.now = func() time.Time { return b.now }
	push.async = func(run func()) { run() }
	push.client = &http.Client{Transport: service}
	b.svc.push = push
	return &pushFixture{bankFixture: b, push: push, service: service}
}

// subscribe registers a new browser of user for the fixture's workspace,
// addressed through owner ("" for the user's own).
func (f *pushFixture) subscribe(user, owner, device string) string {
	f.t.Helper()
	endpoint := "https://web.push.apple.com/" + device
	browser, err := webpushtest.NewBrowser(endpoint)
	if err != nil {
		f.t.Fatal(err)
	}
	f.service.mu.Lock()
	f.service.browsers[endpoint] = browser
	f.service.mu.Unlock()
	if _, err := f.push.Subscribe(authCtx(user), backendrpc.PushSubscribeRequest{BankWorkspace: backendrpc.BankWorkspace{Owner: owner, Workspace: f.ws.Workspace},
		Endpoint: endpoint, P256DH: browser.Subscription.P256DH, Auth: browser.Subscription.Auth, Label: device}); err != nil {
		f.t.Fatalf("Subscribe(%s): %v", device, err)
	}
	return endpoint
}

// share makes a new user a member of the owner's workspace and returns it.
func (f *pushFixture) share(name string) string {
	f.t.Helper()
	member := mustLocalUser(f.t, f.store, name)
	sharing := NewSharingService(f.store, f.svc.cfg)
	if _, err := NewBlobSyncService(f.store, f.svc.cfg).AppendChanges(authCtx(f.owner), backendrpc.AppendChangesRequest{Workspace: f.ws.Workspace,
		Changes: []backendrpc.BlobChange{{ChangeID: "c0-" + name, DeviceID: "owner-device", Blob: []byte("owner-0")}}}); err != nil {
		f.t.Fatalf("owner first append: %v", err)
	}
	if _, err := sharing.PutAccountKeys(authCtx(f.owner), backendrpc.PutAccountKeysRequest{SignPublic: sharingKey(1), KEMPublic: sharingKey(2), PrivateBundle: []byte("o")}); err != nil {
		f.t.Fatal(err)
	}
	if _, err := sharing.PutAccountKeys(authCtx(member), backendrpc.PutAccountKeysRequest{SignPublic: sharingKey(3), KEMPublic: sharingKey(4), PrivateBundle: []byte("m")}); err != nil {
		f.t.Fatal(err)
	}
	token := "invite-token-0123456789-" + name
	if _, err := sharing.CreateInvite(authCtx(f.owner), backendrpc.CreateInviteRequest{Workspace: f.ws.Workspace, Token: token, OwnerProof: []byte("p")}); err != nil {
		f.t.Fatalf("CreateInvite: %v", err)
	}
	if _, err := sharing.AcceptInvite(authCtx(member), backendrpc.AcceptInviteRequest{Token: token, InviteeSignPublic: sharingKey(3), InviteeKEMPublic: sharingKey(4), InviteeProof: []byte("p")}); err != nil {
		f.t.Fatalf("AcceptInvite: %v", err)
	}
	return member
}

func (f *pushFixture) newRows(rows ...bankfeed.PlaidTransaction) {
	f.api.queued = plaid.SyncResult{Added: rows}
	f.pollLater()
}

func TestPushIsOffWithoutAContact(t *testing.T) {
	b := newBankFixture(t)
	push, err := NewPushService(b.store, b.svc.cfg)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := push.Config(b.ctx(), backendrpc.PushConfigRequest{BankWorkspace: b.ws})
	if err != nil || resp.Enabled || resp.PublicKey != "" {
		t.Fatalf("Config = %+v, %v; want switched off", resp, err)
	}
	_, err = push.Subscribe(b.ctx(), backendrpc.PushSubscribeRequest{BankWorkspace: b.ws, Endpoint: "https://web.push.apple.com/x"})
	wantCode(t, "Subscribe while off", err, codes.FailedPrecondition)
	_, err = push.Config(context.Background(), backendrpc.PushConfigRequest{BankWorkspace: b.ws})
	wantCode(t, "Config signed out", err, codes.Unauthenticated)
	// Sending while off is a no-op, and so is a bank feed with no push at all.
	push.Notify(b.owner, b.ws.Workspace, pushnotice.Test())
	var none *PushService
	none.Notify(b.owner, b.ws.Workspace, pushnotice.Test())
	var n int
	if err := b.store.db.QueryRow(`SELECT COUNT(*) FROM server_secrets WHERE name = ?`, pushKeysSecretName).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a server with push off made push keys: %d, %v", n, err)
	}
}

func TestPushKeysAreMadeOnceAndKept(t *testing.T) {
	f := newPushFixture(t)
	again, err := NewPushService(f.store, f.push.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if again.keys.Public() != f.push.keys.Public() || f.push.keys.Public() == "" {
		t.Fatal("the server's push key changed between starts; every device would have to subscribe again")
	}
	endpoint := f.subscribe(f.owner, "", "iphone")
	resp, err := f.push.Config(f.ctx(), backendrpc.PushConfigRequest{BankWorkspace: f.ws, Endpoint: endpoint})
	if err != nil || !resp.Enabled || resp.PublicKey != f.push.keys.Public() || !resp.Subscribed {
		t.Fatalf("Config = %+v, %v", resp, err)
	}
	resp, _ = f.push.Config(authCtx(f.stranger), backendrpc.PushConfigRequest{BankWorkspace: f.ws, Endpoint: endpoint})
	if resp.Subscribed {
		t.Fatal("another person's device reads as subscribed for a stranger")
	}
}

func TestPushSubscribeRefusesWhatItCannotDeliver(t *testing.T) {
	f := newPushFixture(t)
	browser, err := webpushtest.NewBrowser("https://web.push.apple.com/ok")
	if err != nil {
		t.Fatal(err)
	}
	good := browser.Subscription
	tests := []struct {
		name string
		req  backendrpc.PushSubscribeRequest
		ctx  context.Context
		want codes.Code
	}{
		{"an address that is not a push service", backendrpc.PushSubscribeRequest{BankWorkspace: f.ws, Endpoint: "https://internal.example/hook", P256DH: good.P256DH, Auth: good.Auth}, f.ctx(), codes.InvalidArgument},
		{"a local address", backendrpc.PushSubscribeRequest{BankWorkspace: f.ws, Endpoint: "https://127.0.0.1/x", P256DH: good.P256DH, Auth: good.Auth}, f.ctx(), codes.InvalidArgument},
		{"keys that are not keys", backendrpc.PushSubscribeRequest{BankWorkspace: f.ws, Endpoint: good.Endpoint, P256DH: "nope", Auth: good.Auth}, f.ctx(), codes.InvalidArgument},
		{"no workspace", backendrpc.PushSubscribeRequest{Endpoint: good.Endpoint, P256DH: good.P256DH, Auth: good.Auth}, f.ctx(), codes.InvalidArgument},
		{"signed out", backendrpc.PushSubscribeRequest{BankWorkspace: f.ws, Endpoint: good.Endpoint, P256DH: good.P256DH, Auth: good.Auth}, context.Background(), codes.Unauthenticated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := f.push.Subscribe(tt.ctx, tt.req)
			wantCode(t, tt.name, err, tt.want)
		})
	}
	// A stranger cannot register for someone else's workspace.
	_, err = f.push.Subscribe(authCtx(f.stranger), backendrpc.PushSubscribeRequest{BankWorkspace: backendrpc.BankWorkspace{Owner: f.owner, Workspace: f.ws.Workspace},
		Endpoint: good.Endpoint, P256DH: good.P256DH, Auth: good.Auth})
	if err == nil {
		t.Fatal("a stranger subscribed to another household's notifications")
	}
	if subs, _ := f.store.pushSubscriptions(context.Background(), f.owner, f.ws.Workspace); len(subs) != 0 {
		t.Fatalf("refused subscriptions were stored: %+v", subs)
	}
}

func TestBankFeedNotifiesEveryDeviceOfNewTransactions(t *testing.T) {
	f := newPushFixture(t)
	phone := f.subscribe(f.owner, "", "iphone")
	member := f.share("ben")
	laptop := f.subscribe(member, f.owner, "laptop")
	f.link()
	if got := f.service.take(); len(got) != 0 {
		t.Fatalf("connecting a bank (its whole history) sent %d notifications", len(got))
	}

	// A fetch with nothing new, then one that only changes a row.
	f.pollLater()
	f.api.queued = plaid.SyncResult{Modified: []bankfeed.PlaidTransaction{plaidRow("txn_1", "12.50", "2026-12-10")}}
	f.pollLater()
	if got := f.service.take(); len(got) != 0 {
		t.Fatalf("fetches with no new rows sent %+v", got)
	}

	// Three new rows, one of them a pending row that posted.
	posted := plaidRow("txn_4", "9.00", "2026-12-15")
	posted.PendingTransactionID = "txn_pending"
	f.newRows(plaidRow("txn_2", "3.00", "2026-12-14"), plaidRow("txn_3", "4.00", "2026-12-14"), posted)
	got := f.service.take()
	if len(got) != 2 {
		t.Fatalf("one sync sent %d notifications, want one per device: %+v", len(got), got)
	}
	want := pushnotice.Notice{Title: "Chase", Body: "2 new transactions", URL: "/transactions"}
	seen := map[string]bool{}
	for _, d := range got {
		seen[d.endpoint] = true
		if d.notice != want {
			t.Errorf("notice = %+v, want %+v", d.notice, want)
		}
		if text := d.notice.Title + d.notice.Body; strings.ContainsAny(text, "$.") || strings.Contains(text, "COFFEE") {
			t.Errorf("notice carries an amount or a merchant: %q", text)
		}
	}
	if !seen[phone] || !seen[laptop] {
		t.Fatalf("devices notified = %v", seen)
	}
	if f.service.key != f.push.keys.Public() {
		t.Fatal("the request was signed with a key other than the one devices subscribe with")
	}

	// A fetch whose only new row is a pending one that posted says nothing.
	posted2 := plaidRow("txn_5", "9.00", "2026-12-16")
	posted2.PendingTransactionID = "txn_pending_2"
	f.newRows(posted2)
	if got := f.service.take(); len(got) != 0 {
		t.Fatalf("a posted pending row was announced again: %+v", got)
	}

	// One new row reads as singular.
	f.newRows(plaidRow("txn_6", "1.00", "2026-12-17"))
	if got := f.service.take(); len(got) != 2 || got[0].notice.Body != "1 new transaction" {
		t.Fatalf("single row = %+v", got)
	}
}

func TestBankFeedNotifiesOnceWhenALoginNeedsSigningIn(t *testing.T) {
	t.Run("the poller finds out", func(t *testing.T) {
		f := newPushFixture(t)
		f.subscribe(f.owner, "", "iphone")
		f.link()
		f.api.syncErr = &plaid.APIError{Status: 400, Type: "ITEM_ERROR", Code: plaid.CodeItemLoginRequired}
		f.pollLater()
		got := f.service.take()
		if len(got) != 1 || got[0].notice != pushnotice.SignInNeeded("Chase") || got[0].topic == "" || len(got[0].topic) > 32 {
			t.Fatalf("sign-in notice = %+v", got)
		}
		// Told again by the bank, it does not repeat itself.
		webhook(t, f.bankFixture, `{"webhook_type":"ITEM","webhook_code":"ERROR","item_id":"item_1","error":{"error_type":"ITEM_ERROR","error_code":"ITEM_LOGIN_REQUIRED"}}`)
		f.pollLater()
		if got := f.service.take(); len(got) != 0 {
			t.Fatalf("the sign-in notice repeated: %+v", got)
		}
	})
	t.Run("the bank says so", func(t *testing.T) {
		f := newPushFixture(t)
		f.subscribe(f.owner, "", "iphone")
		f.link()
		webhook(t, f.bankFixture, `{"webhook_type":"ITEM","webhook_code":"ERROR","item_id":"item_1","error":{"error_type":"ITEM_ERROR","error_code":"ITEM_LOGIN_REQUIRED"}}`)
		if got := f.service.take(); len(got) != 1 || got[0].notice.Body != pushnotice.SignInNeeded("Chase").Body {
			t.Fatalf("sign-in notice = %+v", got)
		}
	})
	t.Run("a passing bank error says nothing", func(t *testing.T) {
		f := newPushFixture(t)
		f.subscribe(f.owner, "", "iphone")
		f.link()
		f.api.syncErr = &plaid.APIError{Status: 500, Type: "API_ERROR", Code: "INTERNAL_SERVER_ERROR"}
		f.pollLater()
		if got := f.service.take(); len(got) != 0 {
			t.Fatalf("a bank outage was announced: %+v", got)
		}
	})
}

func TestPushSkipsPeopleWhoLostAccess(t *testing.T) {
	f := newPushFixture(t)
	phone := f.subscribe(f.owner, "", "iphone")
	member := f.share("ben")
	gone := f.share("cat")
	f.subscribe(member, f.owner, "laptop")
	f.subscribe(gone, f.owner, "tablet")
	f.link()

	if _, err := f.store.removeWorkspaceMember(context.Background(), f.owner, f.ws.Workspace, gone, f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetUserSuspended(member, true, f.now); err != nil {
		t.Fatal(err)
	}
	f.newRows(plaidRow("txn_2", "3.00", "2026-12-14"))
	got := f.service.take()
	if len(got) != 1 || got[0].endpoint != phone {
		t.Fatalf("notified = %+v, want only the owner's phone", got)
	}
}

func TestPushForgetsADeviceItsPushServiceForgot(t *testing.T) {
	f := newPushFixture(t)
	phone := f.subscribe(f.owner, "", "iphone")
	old := f.subscribe(f.owner, "", "old-phone")
	busy := f.subscribe(f.owner, "", "busy")
	f.service.status[old] = http.StatusGone
	f.service.status[busy] = http.StatusTooManyRequests
	f.link()
	f.newRows(plaidRow("txn_2", "3.00", "2026-12-14"))
	if got := f.service.take(); len(got) != 1 || got[0].endpoint != phone {
		t.Fatalf("delivered = %+v", got)
	}
	subs, err := f.store.pushSubscriptions(context.Background(), f.owner, f.ws.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	left := map[string]bool{}
	for _, s := range subs {
		left[s.Endpoint] = true
	}
	if left[old] || !left[phone] || !left[busy] {
		t.Fatalf("subscriptions left = %v; only the gone one is removed, a busy push service is retried next time", left)
	}
}

func TestPushTestAndUnsubscribe(t *testing.T) {
	f := newPushFixture(t)
	phone := f.subscribe(f.owner, "", "iphone")
	other := f.subscribe(f.owner, "", "ipad")
	resp, err := f.push.Test(f.ctx(), backendrpc.PushTestRequest{BankWorkspace: f.ws, Endpoint: phone})
	if err != nil || !resp.Sent {
		t.Fatalf("Test = %+v, %v", resp, err)
	}
	if got := f.service.take(); len(got) != 1 || got[0].endpoint != phone || got[0].notice != pushnotice.Test() {
		t.Fatalf("test notice = %+v; it goes to the asking device only", got)
	}
	_, err = f.push.Test(authCtx(f.stranger), backendrpc.PushTestRequest{BankWorkspace: f.ws, Endpoint: phone})
	wantCode(t, "a stranger testing someone's device", err, codes.NotFound)

	// A stranger cannot remove someone else's device; its owner can, twice.
	if _, err := f.push.Unsubscribe(authCtx(f.stranger), backendrpc.PushUnsubscribeRequest{Endpoint: phone}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := f.store.pushSubscription(context.Background(), phone); !ok {
		t.Fatal("a stranger removed another person's device")
	}
	for range 2 {
		if _, err := f.push.Unsubscribe(f.ctx(), backendrpc.PushUnsubscribeRequest{Endpoint: phone}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = f.push.Test(f.ctx(), backendrpc.PushTestRequest{BankWorkspace: f.ws, Endpoint: phone})
	wantCode(t, "testing an unsubscribed device", err, codes.NotFound)
	f.link()
	f.newRows(plaidRow("txn_2", "3.00", "2026-12-14"))
	if got := f.service.take(); len(got) != 1 || got[0].endpoint != other {
		t.Fatalf("after unsubscribing = %+v", got)
	}

	// The same browser signing in as someone else moves to them.
	browser := f.service.browsers[other].Subscription
	if _, err := f.push.Subscribe(authCtx(f.stranger), backendrpc.PushSubscribeRequest{BankWorkspace: f.ws, Endpoint: other, P256DH: browser.P256DH, Auth: browser.Auth}); err != nil {
		t.Fatal(err)
	}
	if subs, _ := f.store.pushSubscriptions(context.Background(), f.owner, f.ws.Workspace); len(subs) != 0 {
		t.Fatalf("the first person still has the browser: %+v", subs)
	}
}

func TestDeleteAccountRemovesPushSubscriptions(t *testing.T) {
	f := newPushFixture(t)
	member := f.share("ben")
	f.subscribe(f.owner, "", "iphone")
	f.subscribe(member, f.owner, "laptop")
	if ok, err := f.store.DeleteAccount(f.owner); err != nil || !ok {
		t.Fatalf("DeleteAccount = %v, %v", ok, err)
	}
	var n int
	if err := f.store.db.QueryRow(`SELECT COUNT(*) FROM push_subscriptions`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("subscriptions left after the owner's account was deleted: %d, %v", n, err)
	}
}
