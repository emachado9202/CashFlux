// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/backendrpc/grpccodec"
	"github.com/monstercameron/CashFlux/internal/sharing"
	"github.com/monstercameron/CashFlux/internal/syncbridge"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
)

// ipCtx is a pre-auth context whose rate-limit client address is ip.
func ipCtx(ip string) context.Context {
	return context.WithValue(context.Background(), rpcClientIPKey{}, ip)
}

// testToken returns a distinct, valid (22+ URL-safe characters) invite token.
func testToken(label string, i int) string {
	return fmt.Sprintf("%s-token-%04d-0123456789", label, i)
}

func TestRegisterWithInviteAdmitsOneAccountPerInvite(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)
	cfg := withSessionKey(t, Config{RegistrationOpen: false, Token: "invite-register-token"}, f.store)
	auth := authServiceForRegistrationPolicy(f.store, cfg)

	if _, err := auth.RegisterWithInvite(ipCtx("198.51.100.1"), backendrpc.RegisterWithInviteRequest{Token: f.token, Username: "first", Password: "correct-horse-battery", DeviceLabel: "label-0"}); err != nil {
		t.Fatalf("first RegisterWithInvite: %v", err)
	}
	// Rotating device labels, names and addresses changes nothing: the token
	// is spent.
	for i := 1; i <= 3; i++ {
		_, err := auth.RegisterWithInvite(ipCtx(fmt.Sprintf("198.51.100.%d", 10+i)), backendrpc.RegisterWithInviteRequest{Token: f.token, Username: fmt.Sprintf("extra-%d", i), Password: "correct-horse-battery", DeviceLabel: fmt.Sprintf("label-%d", i)})
		wantCode(t, fmt.Sprintf("registration %d with a spent token", i), err, codes.FailedPrecondition)
	}
	var created int
	if err := f.store.db.QueryRow(`SELECT COUNT(*) FROM users WHERE username LIKE 'extra-%'`).Scan(&created); err != nil || created != 0 {
		t.Fatalf("extra accounts created = %d, %v", created, err)
	}
	var bound string
	if err := f.store.db.QueryRow(`SELECT COALESCE(registered_user_id,'') FROM workspace_invites WHERE token_hash=?`, inviteTokenHash(f.token)).Scan(&bound); err != nil || bound != localUserID("first") {
		t.Fatalf("invite bound to %q, %v; want %q", bound, err, localUserID("first"))
	}
}

func TestRegisterWithInviteIsRateLimitedByAddressAndToken(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)
	cfg := withSessionKey(t, Config{RegistrationOpen: false, Token: "invite-register-token"}, f.store)

	auth := newAuthService(f.store, cfg)
	var err error
	for i := 0; i <= inviteRegisterIPLimitPerMinute; i++ {
		_, err = auth.RegisterWithInvite(ipCtx("203.0.113.1"), backendrpc.RegisterWithInviteRequest{Token: testToken("unknown", i), Username: fmt.Sprintf("u%d", i), Password: "correct-horse-battery", DeviceLabel: fmt.Sprintf("rotating-%d", i)})
	}
	wantCode(t, "one address past its limit despite rotating labels", err, codes.ResourceExhausted)
	_, err = auth.RegisterWithInvite(ipCtx("203.0.113.2"), backendrpc.RegisterWithInviteRequest{Token: testToken("unknown", 99), Username: "other", Password: "correct-horse-battery"})
	wantCode(t, "another address", err, codes.FailedPrecondition)

	auth = newAuthService(f.store, cfg)
	for i := 0; i <= inviteRegisterTokenLimitPerMinute; i++ {
		_, err = auth.RegisterWithInvite(ipCtx(fmt.Sprintf("203.0.113.%d", 10+i)), backendrpc.RegisterWithInviteRequest{Token: testToken("guessed", 0), Username: fmt.Sprintf("t%d", i), Password: "correct-horse-battery"})
	}
	wantCode(t, "one token past its limit from many addresses", err, codes.ResourceExhausted)
}

// TestRegisterWithInviteRateLimitSeesClientAddressThroughBridge proves the
// client address recorded on the WebSocket upgrade reaches the gRPC handler:
// two connections from different forwarded addresses get separate budgets.
func TestRegisterWithInviteRateLimitSeesClientAddressThroughBridge(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)
	_, loopback, _ := net.ParseCIDR("127.0.0.0/8")
	_, loopback6, _ := net.ParseCIDR("::1/128")
	cfg := Config{AuthMode: "token", Token: "bridge-operator-token", AppOrigin: "*", RegistrationOpen: false, TrustedProxies: []*net.IPNet{loopback, loopback6}}
	bridge := NewGRPCBridgeHandler(cfg, f.store)
	var forwardedFor atomic.Value
	forwardedFor.Store("203.0.113.50")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Forwarded-For", forwardedFor.Load().(string))
		bridge.ServeHTTP(w, r)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	register := func(conn *grpc.ClientConn, i int) error {
		var pair backendrpc.TokenPairResponse
		return conn.Invoke(ctx, backendrpc.MethodAuthRegisterWithInvite, backendrpc.RegisterWithInviteRequest{Token: testToken("bridge", i), Username: fmt.Sprintf("b%d", i), Password: "correct-horse-battery", DeviceLabel: fmt.Sprintf("label-%d", i)}, &pair, grpccodec.CallOptions()...)
	}

	first, err := syncbridge.Dial(ctx, syncbridge.Config{ServerURL: srv.URL, Token: "not-a-session-token"})
	if err != nil {
		t.Fatalf("dial bridge: %v", err)
	}
	defer first.Close()
	for i := 0; i < inviteRegisterIPLimitPerMinute; i++ {
		wantCode(t, fmt.Sprintf("attempt %d from the first address", i), register(first, i), codes.FailedPrecondition)
	}
	wantCode(t, "first address past its limit", register(first, 100), codes.ResourceExhausted)

	forwardedFor.Store("203.0.113.51")
	second, err := syncbridge.Dial(ctx, syncbridge.Config{ServerURL: srv.URL, Token: "not-a-session-token"})
	if err != nil {
		t.Fatalf("dial bridge again: %v", err)
	}
	defer second.Close()
	wantCode(t, "second address has its own budget", register(second, 200), codes.FailedPrecondition)
}

func TestCreateInviteRequiresStrongTokenAndCapsPendingInvites(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)
	ctx := authCtx(f.owner)
	create := func(token string) error {
		_, err := f.sharing.CreateInvite(ctx, backendrpc.CreateInviteRequest{Workspace: sharingTestWorkspace, Token: token, OwnerProof: []byte("p")})
		return err
	}
	wantCode(t, "21-character token", create(strings.Repeat("a", 21)), codes.InvalidArgument)
	wantCode(t, "token outside the URL-safe alphabet", create("not.url-safe+token/0123456789"), codes.InvalidArgument)
	real, _ := sharing.NewInviteSecret()
	if err := create(real); err != nil {
		t.Fatalf("sharing.NewInviteSecret token rejected: %v", err)
	}

	// The fixture's invite and the one above are pending: fill up to the cap.
	for i := 2; i < maxPendingInvitesPerOwner; i++ {
		if err := create(testToken("cap", i)); err != nil {
			t.Fatalf("invite %d under the cap: %v", i, err)
		}
	}
	wantCode(t, "invite past the cap", create(testToken("cap", 999)), codes.ResourceExhausted)
	if _, err := f.sharing.RevokeInvite(ctx, backendrpc.RevokeInviteRequest{Workspace: sharingTestWorkspace, TokenHash: inviteTokenHash(testToken("cap", 2))}); err != nil {
		t.Fatal(err)
	}
	if err := create(testToken("cap", 999)); err != nil {
		t.Fatalf("invite after revoking one: %v", err)
	}
	wantCode(t, "duplicate token", create(testToken("cap", 999)), codes.AlreadyExists)
}

func TestGetInviteIsRateLimitedPerAddress(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)
	var err error
	for i := 0; i <= getInvitePerIPPerMin; i++ {
		_, err = f.sharing.GetInvite(ipCtx("203.0.113.7"), backendrpc.GetInviteRequest{Token: testToken("probe", i)})
	}
	wantCode(t, "one address past its limit", err, codes.ResourceExhausted)
	_, err = f.sharing.GetInvite(ipCtx("203.0.113.8"), backendrpc.GetInviteRequest{Token: f.token})
	if err != nil {
		t.Fatalf("GetInvite from another address: %v", err)
	}
}

// billedFixture is a sharing fixture whose services run with billing on.
// The owner has an active plan; the editor and the stranger have none.
type billedFixture struct {
	*sharingFixture
	cfg     Config
	sync    *BlobSyncService
	sharing *SharingService
}

func newBilledFixture(t *testing.T) *billedFixture {
	t.Helper()
	f := newSharingFixture(t, Config{}, true)
	cfg := Config{Billing: true, DataDir: t.TempDir(), StorageMaxBytes: 1 << 20}
	b := &billedFixture{sharingFixture: f, cfg: cfg, sync: NewBlobSyncService(f.store, cfg), sharing: NewSharingService(f.store, cfg)}
	b.setOwnerPlan("active")
	return b
}

func (b *billedFixture) setOwnerPlan(status string) {
	b.t.Helper()
	if err := b.store.PutSubscription(Subscription{UserID: b.owner, ProviderCustomer: "cus", ProviderSubscription: "sub", Status: status, Plan: "cloud"}); err != nil {
		b.t.Fatal(err)
	}
}

// unary runs call behind the real entitlement interceptor.
func unary[T, R any](b *billedFixture, userID, method string, req T, call func(context.Context, T) (R, error)) (R, error) {
	out, err := CloudEntitlementUnaryInterceptor(b.cfg, b.store)(authCtx(userID), req, &grpc.UnaryServerInfo{FullMethod: method}, func(ctx context.Context, in any) (any, error) {
		return call(ctx, in.(T))
	})
	if err != nil {
		var zero R
		return zero, err
	}
	return out.(R), nil
}

// watchRecvStream feeds one WatchRequest to a server stream and forwards
// every WatchEvent.
type watchRecvStream struct {
	fakeWatchStream
	req  backendrpc.WatchRequest
	sent bool
}

func (s *watchRecvStream) RecvMsg(m any) error {
	if s.sent {
		return fmt.Errorf("no more messages")
	}
	s.sent = true
	*(m.(*backendrpc.WatchRequest)) = s.req
	return nil
}

// watchThroughInterceptor runs Watch behind the stream entitlement
// interceptor until the first event (returned) or an error.
func (b *billedFixture) watchThroughInterceptor(userID string, req backendrpc.WatchRequest) (backendrpc.WatchEvent, error) {
	ctx, cancel := context.WithCancel(authCtx(userID))
	defer cancel()
	stream := &watchRecvStream{fakeWatchStream: fakeWatchStream{ctx: ctx, events: make(chan backendrpc.WatchEvent, 4)}, req: req}
	done := make(chan error, 1)
	go func() {
		done <- CloudEntitlementStreamInterceptor(b.cfg, b.store)(b.sync, stream, &grpc.StreamServerInfo{FullMethod: backendrpc.MethodBlobSyncWatch}, blobSyncWatchHandler)
	}()
	select {
	case ev := <-stream.events:
		return ev, nil
	case err := <-done:
		return backendrpc.WatchEvent{}, err
	case <-time.After(5 * time.Second):
		b.t.Fatal("Watch neither emitted nor failed")
		return backendrpc.WatchEvent{}, nil
	}
}

func TestBillingOwnerPaysForSharedWorkspace(t *testing.T) {
	b := newBilledFixture(t)

	// The unentitled editor can use the owner's workspace and Sharing.
	if _, err := unary(b, b.editor, backendrpc.MethodBlobSyncListChanges, backendrpc.ListChangesRequest{Owner: b.owner, Workspace: sharingTestWorkspace}, b.sync.ListChanges); err != nil {
		t.Fatalf("editor ListChanges on the owner's workspace: %v", err)
	}
	if _, err := unary(b, b.editor, backendrpc.MethodBlobSyncAppendChanges, backendrpc.AppendChangesRequest{Owner: b.owner, Workspace: sharingTestWorkspace, Changes: []backendrpc.BlobChange{{ChangeID: "e1", DeviceID: "d", Blob: []byte("x")}}}, b.sync.AppendChanges); err != nil {
		t.Fatalf("editor AppendChanges on the owner's workspace: %v", err)
	}
	if ev, err := b.watchThroughInterceptor(b.editor, backendrpc.WatchRequest{Owner: b.owner, Workspace: sharingTestWorkspace}); err != nil || ev.Head < 1 {
		t.Fatalf("editor Watch on the owner's workspace = %+v, %v", ev, err)
	}
	for name, call := range map[string]func() error{
		"GetMyKeyWraps": func() error {
			_, err := unary(b, b.editor, backendrpc.MethodSharingGetMyKeyWraps, backendrpc.GetMyKeyWrapsRequest{Owner: b.owner, Workspace: sharingTestWorkspace}, b.sharing.GetMyKeyWraps)
			return err
		},
		"ListMembers": func() error {
			_, err := unary(b, b.editor, backendrpc.MethodSharingListMembers, backendrpc.ListMembersRequest{Owner: b.owner, Workspace: sharingTestWorkspace}, b.sharing.ListMembers)
			return err
		},
		"ListSharedWorkspaces": func() error {
			_, err := unary(b, b.editor, backendrpc.MethodSharingListSharedWorkspaces, backendrpc.ListSharedWorkspacesRequest{}, b.sharing.ListSharedWorkspaces)
			return err
		},
		"GetAccountKeys": func() error {
			_, err := unary(b, b.editor, backendrpc.MethodSharingGetAccountKeys, backendrpc.GetAccountKeysRequest{UserID: b.owner}, b.sharing.GetAccountKeys)
			return err
		},
	} {
		if err := call(); err != nil {
			t.Fatalf("editor %s without a plan: %v", name, err)
		}
	}

	// Blob upload and download on the owner's workspace, through the stream interceptor.
	if err := b.store.PutWorkspace(Workspace{ID: sharingTestWorkspace, UserID: b.owner, Name: "Home", UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	blobs := newBlobService(b.store, b.cfg)
	data := sealTestBlob("shared receipt")
	msgs := chunkedUpload(hashOf(data), sharingTestWorkspace, int64(len(data)), "application/octet-stream", data, 8)
	msgs[0].Header.Owner = b.owner
	upload := &fakeUploadStream{ctx: uploadCtx(b.editor), in: msgs}
	if err := CloudEntitlementStreamInterceptor(b.cfg, b.store)(blobs, upload, &grpc.StreamServerInfo{FullMethod: backendrpc.MethodBlobUploadBlob}, func(_ any, s grpc.ServerStream) error { return blobs.UploadBlob(s) }); err != nil {
		t.Fatalf("editor upload to the owner's workspace: %v", err)
	}

	// The editor's own workspace still needs the editor's own plan, however
	// the caller spells "mine".
	for _, owner := range []string{"", b.editor, "  " + b.editor + " "} {
		_, err := unary(b, b.editor, backendrpc.MethodBlobSyncListChanges, backendrpc.ListChangesRequest{Owner: owner, Workspace: "mine"}, b.sync.ListChanges)
		wantCode(t, fmt.Sprintf("editor own workspace with Owner=%q", owner), err, codes.PermissionDenied)
	}
	_, err := b.watchThroughInterceptor(b.editor, backendrpc.WatchRequest{Workspace: "mine"})
	wantCode(t, "editor Watch on own workspace", err, codes.PermissionDenied)
	_, err = unary(b, b.editor, backendrpc.MethodSharingListMembers, backendrpc.ListMembersRequest{Workspace: "mine"}, b.sharing.ListMembers)
	wantCode(t, "editor ListMembers on own workspace", err, codes.PermissionDenied)
	_, err = unary(b, b.editor, backendrpc.MethodSharingCreateInvite, backendrpc.CreateInviteRequest{Workspace: "mine", Token: testToken("editor", 1), OwnerProof: []byte("p")}, b.sharing.CreateInvite)
	wantCode(t, "editor CreateInvite without a plan", err, codes.PermissionDenied)

	// An unentitled stranger may accept an entitled owner's invite.
	if _, err := unary(b, b.owner, backendrpc.MethodSharingCreateInvite, backendrpc.CreateInviteRequest{Workspace: sharingTestWorkspace, Token: testToken("second", 1), OwnerProof: []byte("p")}, b.sharing.CreateInvite); err != nil {
		t.Fatalf("owner CreateInvite: %v", err)
	}
	if _, err := unary(b, b.owner, backendrpc.MethodSharingCreateInvite, backendrpc.CreateInviteRequest{Workspace: sharingTestWorkspace, Token: testToken("third", 1), OwnerProof: []byte("p")}, b.sharing.CreateInvite); err != nil {
		t.Fatalf("owner CreateInvite: %v", err)
	}
	mustPublishKeys(t, b.sharing, b.stranger, sharingKey(7), sharingKey(8))
	accept := func(token string) error {
		_, err := unary(b, b.stranger, backendrpc.MethodSharingAcceptInvite, backendrpc.AcceptInviteRequest{Token: token, InviteeSignPublic: sharingKey(7), InviteeKEMPublic: sharingKey(8), InviteeProof: []byte("p")}, b.sharing.AcceptInvite)
		return err
	}
	if err := accept(testToken("second", 1)); err != nil {
		t.Fatalf("unentitled stranger accepts an entitled owner's invite: %v", err)
	}

	// Once the owner's plan lapses, nobody can use the shared workspace.
	b.setOwnerPlan("canceled")
	_, err = unary(b, b.editor, backendrpc.MethodBlobSyncListChanges, backendrpc.ListChangesRequest{Owner: b.owner, Workspace: sharingTestWorkspace}, b.sync.ListChanges)
	wantCode(t, "editor after the owner's plan lapsed", err, codes.PermissionDenied)
	_, err = b.watchThroughInterceptor(b.editor, backendrpc.WatchRequest{Owner: b.owner, Workspace: sharingTestWorkspace})
	wantCode(t, "editor Watch after the owner's plan lapsed", err, codes.PermissionDenied)
	_, err = unary(b, b.editor, backendrpc.MethodSharingGetMyKeyWraps, backendrpc.GetMyKeyWrapsRequest{Owner: b.owner, Workspace: sharingTestWorkspace}, b.sharing.GetMyKeyWraps)
	wantCode(t, "editor GetMyKeyWraps after the owner's plan lapsed", err, codes.PermissionDenied)
	down := &fakeDownloadStream{ctx: uploadCtx(b.editor)}
	err = blobs.DownloadBlob(backendrpc.DownloadBlobRequest{Hash: hashOf(data), WorkspaceID: sharingTestWorkspace, Owner: b.owner}, down)
	wantCode(t, "editor download after the owner's plan lapsed", err, codes.PermissionDenied)
	wantCode(t, "accept after the owner's plan lapsed", accept(testToken("third", 1)), codes.PermissionDenied)
	// Withdrawing access still works without a plan.
	if _, err := unary(b, b.owner, backendrpc.MethodSharingRemoveMember, backendrpc.RemoveMemberRequest{Workspace: sharingTestWorkspace, MemberUserID: b.editor}, b.sharing.RemoveMember); err != nil {
		t.Fatalf("lapsed owner RemoveMember: %v", err)
	}
}

func TestDeleteWorkspaceRemovesSharingRows(t *testing.T) {
	f := newSharingFixture(t, Config{}, true)
	owner := authCtx(f.owner)
	if _, err := f.sharing.PutKeyWraps(owner, backendrpc.PutKeyWrapsRequest{Workspace: sharingTestWorkspace, Wraps: []backendrpc.KeyWrap{{MemberUserID: f.editor, KeyVersion: 1, Wrapped: []byte("w")}}}); err != nil {
		t.Fatal(err)
	}
	pending := testToken("pending", 1)
	if _, err := f.sharing.CreateInvite(owner, backendrpc.CreateInviteRequest{Workspace: sharingTestWorkspace, Token: pending, OwnerProof: []byte("p")}); err != nil {
		t.Fatal(err)
	}
	if del, err := f.sync.DeleteWorkspace(owner, backendrpc.BlobSyncDeleteWorkspaceRequest{Workspace: sharingTestWorkspace}); err != nil || !del.Deleted {
		t.Fatalf("DeleteWorkspace = %+v, %v", del, err)
	}
	for _, table := range []string{"workspace_members", "workspace_invites", "workspace_key_wraps"} {
		var n int
		if err := f.store.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE owner_user_id=? AND workspace_id=?`, f.owner, sharingTestWorkspace).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s rows after delete = %d, %v", table, n, err)
		}
	}
	_, err := f.sharing.GetInvite(context.Background(), backendrpc.GetInviteRequest{Token: pending})
	wantCode(t, "GetInvite on a deleted workspace", err, codes.NotFound)
	mustPublishKeys(t, f.sharing, f.stranger, sharingKey(7), sharingKey(8))
	_, err = f.sharing.AcceptInvite(authCtx(f.stranger), backendrpc.AcceptInviteRequest{Token: pending, InviteeSignPublic: sharingKey(7), InviteeKEMPublic: sharingKey(8), InviteeProof: []byte("p")})
	wantCode(t, "AcceptInvite on a deleted workspace", err, codes.NotFound)
	auth := newAuthService(f.store, withSessionKey(t, Config{Token: "t"}, f.store))
	_, err = auth.RegisterWithInvite(ipCtx("198.51.100.9"), backendrpc.RegisterWithInviteRequest{Token: pending, Username: "late", Password: "correct-horse-battery"})
	wantCode(t, "RegisterWithInvite on a deleted workspace", err, codes.FailedPrecondition)
	if shared, err := f.sharing.ListSharedWorkspaces(authCtx(f.editor), backendrpc.ListSharedWorkspacesRequest{}); err != nil || len(shared.Items) != 0 {
		t.Fatalf("editor still lists the deleted workspace: %+v, %v", shared, err)
	}
}

func TestRemovedMemberLosesKeyVisibilityAndWatch(t *testing.T) {
	f := newSharingFixture(t, Config{}, true)
	if got, err := f.sharing.GetAccountKeys(authCtx(f.owner), backendrpc.GetAccountKeysRequest{UserID: f.editor}); err != nil || !got.Found {
		t.Fatalf("keys before removal = %+v, %v", got, err)
	}

	ctx, cancel := context.WithCancel(authCtx(f.editor))
	defer cancel()
	stream := &fakeWatchStream{ctx: ctx, events: make(chan backendrpc.WatchEvent, 8)}
	done := make(chan error, 1)
	go func() {
		done <- f.sync.Watch(backendrpc.WatchRequest{Owner: f.owner, Workspace: sharingTestWorkspace}, stream)
	}()
	select {
	case <-stream.events:
	case <-time.After(5 * time.Second):
		t.Fatal("no initial watch event")
	}

	if _, err := f.sharing.RemoveMember(authCtx(f.owner), backendrpc.RemoveMemberRequest{Workspace: sharingTestWorkspace, MemberUserID: f.editor}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.sync.AppendChanges(authCtx(f.owner), backendrpc.AppendChangesRequest{Workspace: sharingTestWorkspace, Changes: []backendrpc.BlobChange{{ChangeID: "after-removal", DeviceID: "owner-device", Blob: []byte("secret")}}}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		wantCode(t, "removed member's watch", err, codes.NotFound)
	case <-time.After(5 * time.Second):
		t.Fatal("removed member's watch kept running")
	}
	select {
	case ev := <-stream.events:
		t.Fatalf("removed member received head %d", ev.Head)
	default:
	}

	for _, tc := range []struct{ caller, target string }{{f.owner, f.editor}, {f.editor, f.owner}} {
		if got, err := f.sharing.GetAccountKeys(authCtx(tc.caller), backendrpc.GetAccountKeysRequest{UserID: tc.target}); err != nil || got.Found {
			t.Fatalf("GetAccountKeys(%s→%s) after removal = %+v, %v", tc.caller, tc.target, got, err)
		}
	}
}

func TestConcurrentAcceptInviteHasOneWinner(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)
	mustPublishKeys(t, f.sharing, f.stranger, sharingKey(7), sharingKey(8))
	keys := map[string][2][]byte{f.editor: {f.editorSign, f.editorKEM}, f.stranger: {sharingKey(7), sharingKey(8)}}
	var wg sync.WaitGroup
	errs := make(map[string]error)
	var mu sync.Mutex
	start := make(chan struct{})
	for user, k := range keys {
		wg.Add(1)
		go func(user string, sign, kem []byte) {
			defer wg.Done()
			<-start
			_, err := f.sharing.AcceptInvite(authCtx(user), backendrpc.AcceptInviteRequest{Token: f.token, InviteeSignPublic: sign, InviteeKEMPublic: kem, InviteeProof: []byte("p")})
			mu.Lock()
			errs[user] = err
			mu.Unlock()
		}(user, k[0], k[1])
	}
	close(start)
	wg.Wait()
	winners := 0
	for user, err := range errs {
		if err == nil {
			winners++
			continue
		}
		wantCode(t, "losing acceptance by "+user, err, codes.FailedPrecondition)
	}
	var members int
	if err := f.store.db.QueryRow(`SELECT COUNT(*) FROM workspace_members WHERE owner_user_id=? AND workspace_id=?`, f.owner, sharingTestWorkspace).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if winners != 1 || members != 1 {
		t.Fatalf("winners = %d, members = %d; want 1 and 1", winners, members)
	}
}

func TestMigrateV23IsIdempotentAndAddsLaterV23Columns(t *testing.T) {
	s := openTestStore(t)
	// Rewind to the shape an earlier v23 build created, with one invite row.
	for _, stmt := range []string{
		`ALTER TABLE workspace_invites DROP COLUMN registered_user_id`,
		`DROP TABLE account_keys_history`,
		`INSERT INTO workspace_invites(token_hash,owner_user_id,workspace_id,expires_at) VALUES('h','o','w','2999-01-01')`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatalf("rewind %q: %v", stmt, err)
		}
	}
	for run := 1; run <= 2; run++ {
		if err := s.migrateTo23(); err != nil {
			t.Fatalf("migrateTo23 run %d: %v", run, err)
		}
	}
	var registered string
	if err := s.db.QueryRow(`SELECT COALESCE(registered_user_id,'') FROM workspace_invites WHERE token_hash='h'`).Scan(&registered); err != nil || registered != "" {
		t.Fatalf("existing invite after migration: %q, %v", registered, err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM account_keys_history`).Scan(&n); err != nil {
		t.Fatalf("account_keys_history missing: %v", err)
	}
}

func TestPutAccountKeysKeepsReplacedVersions(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)
	ctx := authCtx(f.editor)
	resp, err := f.sharing.PutAccountKeys(ctx, backendrpc.PutAccountKeysRequest{SignPublic: sharingKey(5), KEMPublic: sharingKey(6), PrivateBundle: []byte("replacement"), ExpectedVersion: 1})
	if err != nil || !resp.Updated || resp.Version != 2 {
		t.Fatalf("overwrite = %+v, %v", resp, err)
	}
	var bundle []byte
	if err := f.store.db.QueryRow(`SELECT private_bundle FROM account_keys_history WHERE user_id=? AND version=1`, f.editor).Scan(&bundle); err != nil || string(bundle) != "bundle-"+f.editor {
		t.Fatalf("kept version 1 bundle = %q, %v", bundle, err)
	}

	// The history is never pruned: once full, overwrites stop instead.
	version := resp.Version
	for i := 1; i < maxAccountKeysHistory; i++ {
		resp, err := f.sharing.PutAccountKeys(ctx, backendrpc.PutAccountKeysRequest{SignPublic: sharingKey(5), KEMPublic: sharingKey(6), PrivateBundle: []byte("x"), ExpectedVersion: version})
		if err != nil || !resp.Updated {
			t.Fatalf("overwrite %d = %+v, %v", i, resp, err)
		}
		version = resp.Version
	}
	_, err = f.sharing.PutAccountKeys(ctx, backendrpc.PutAccountKeysRequest{SignPublic: sharingKey(5), KEMPublic: sharingKey(6), PrivateBundle: []byte("x"), ExpectedVersion: version})
	wantCode(t, "overwrite past the history cap", err, codes.ResourceExhausted)
	if err := f.store.db.QueryRow(`SELECT private_bundle FROM account_keys_history WHERE user_id=? AND version=1`, f.editor).Scan(&bundle); err != nil || string(bundle) != "bundle-"+f.editor {
		t.Fatalf("original bundle lost: %q, %v", bundle, err)
	}

	// Deleting the account removes the history too.
	if ok, err := f.store.DeleteAccount(f.editor); err != nil || !ok {
		t.Fatalf("DeleteAccount = %v, %v", ok, err)
	}
	var n int
	if err := f.store.db.QueryRow(`SELECT COUNT(*) FROM account_keys_history WHERE user_id=?`, f.editor).Scan(&n); err != nil || n != 0 {
		t.Fatalf("history rows after account deletion = %d, %v", n, err)
	}
}

func TestBillingStreamsAndSuspensionForSharedWorkspaces(t *testing.T) {
	b := newBilledFixture(t)
	blobs := newBlobService(b.store, b.cfg)
	for _, ws := range []struct{ owner, id string }{{b.owner, sharingTestWorkspace}, {b.editor, "mine"}} {
		if err := b.store.PutWorkspace(Workspace{ID: ws.id, UserID: ws.owner, Name: ws.id, UpdatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	data := sealTestBlob("receipt")
	streamCall := func(userID, owner, workspace, method string) error {
		interceptor := CloudEntitlementStreamInterceptor(b.cfg, b.store)
		if method == backendrpc.MethodBlobUploadBlob {
			msgs := chunkedUpload(hashOf(data), workspace, int64(len(data)), "application/octet-stream", data, 8)
			msgs[0].Header.Owner = owner
			return interceptor(blobs, &fakeUploadStream{ctx: uploadCtx(userID), in: msgs}, &grpc.StreamServerInfo{FullMethod: method}, func(_ any, s grpc.ServerStream) error { return blobs.UploadBlob(s) })
		}
		stream := &downloadRecvStream{fakeDownloadStream: fakeDownloadStream{ctx: uploadCtx(userID)}, req: backendrpc.DownloadBlobRequest{Hash: hashOf(data), WorkspaceID: workspace, Owner: owner}}
		return interceptor(blobs, stream, &grpc.StreamServerInfo{FullMethod: method}, blobDownloadBlobHandler)
	}

	// An unentitled caller's own workspace keeps the rich billing rejection.
	wantCode(t, "unentitled upload to own workspace", streamCall(b.editor, "", "mine", backendrpc.MethodBlobUploadBlob), codes.PermissionDenied)
	wantCode(t, "unentitled download from own workspace", streamCall(b.editor, "", "mine", backendrpc.MethodBlobDownloadBlob), codes.PermissionDenied)
	if err := streamCall(b.editor, b.owner, sharingTestWorkspace, backendrpc.MethodBlobUploadBlob); err != nil {
		t.Fatalf("unentitled member upload to the owner's workspace: %v", err)
	}
	if err := streamCall(b.editor, b.owner, sharingTestWorkspace, backendrpc.MethodBlobDownloadBlob); err != nil {
		t.Fatalf("unentitled member download from the owner's workspace: %v", err)
	}

	// A suspended member is refused even though the owner pays.
	if err := b.store.SetUserSuspended(b.editor, true, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	_, err := unary(b, b.editor, backendrpc.MethodBlobSyncListChanges, backendrpc.ListChangesRequest{Owner: b.owner, Workspace: sharingTestWorkspace}, b.sync.ListChanges)
	wantCode(t, "suspended member ListChanges", err, codes.PermissionDenied)
	wantCode(t, "suspended member upload", streamCall(b.editor, b.owner, sharingTestWorkspace, backendrpc.MethodBlobUploadBlob), codes.PermissionDenied)
	wantCode(t, "suspended member download", streamCall(b.editor, b.owner, sharingTestWorkspace, backendrpc.MethodBlobDownloadBlob), codes.PermissionDenied)
}

// downloadRecvStream feeds one DownloadBlobRequest to a server stream.
type downloadRecvStream struct {
	fakeDownloadStream
	req  backendrpc.DownloadBlobRequest
	sent bool
}

func (s *downloadRecvStream) RecvMsg(m any) error {
	if s.sent {
		return fmt.Errorf("no more messages")
	}
	s.sent = true
	*(m.(*backendrpc.DownloadBlobRequest)) = s.req
	return nil
}

func TestBlobHTTPBillingOwnerPays(t *testing.T) {
	store := openTestStore(t)
	editor := authUserFromToken("editor-token")
	now := time.Now().UTC()
	seedSyncUser(t, store, editor.ID, now)
	seedSyncUser(t, store, "owner-1", now)
	seedSyncUser(t, store, "owner-2", now)
	for _, ws := range []struct{ owner, id string }{{"owner-1", "w1"}, {"owner-2", "w1"}, {editor.ID, "mine"}} {
		if err := store.PutWorkspace(Workspace{ID: ws.id, UserID: ws.owner, Name: ws.id, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	for _, owner := range []string{"owner-1", "owner-2"} {
		if err := store.PutSubscription(Subscription{UserID: owner, ProviderCustomer: "cus-" + owner, ProviderSubscription: "sub-" + owner, Status: "active", Plan: "cloud"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.Exec(`INSERT INTO workspace_members(owner_user_id,workspace_id,member_user_id,role,added_by,created_at) VALUES('owner-1','w1',?,'editor','owner-1','')`, editor.ID); err != nil {
		t.Fatal(err)
	}
	h := NewMux(Config{AuthMode: "token", Token: "editor-token", Billing: true, DataDir: t.TempDir(), BlobMaxBytes: 1024}, store)
	data := sealTestBlob("shared receipt")
	do := func(method, query string) int {
		t.Helper()
		var body *strings.Reader
		if method == http.MethodPut {
			body = strings.NewReader(string(data))
		} else {
			body = strings.NewReader("")
		}
		req := httptest.NewRequest(method, "/v1/blobs/"+blobHash(data)+"?"+query, body)
		req.Header.Set("Authorization", "Bearer editor-token")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code
	}
	if code := do(http.MethodPut, "workspaceId=w1&owner=owner-1"); code != http.StatusOK {
		t.Fatalf("unentitled member PUT to an entitled owner's workspace = %d, want 200", code)
	}
	if code := do(http.MethodGet, "workspaceId=w1&owner=owner-1"); code != http.StatusOK {
		t.Fatalf("unentitled member GET from an entitled owner's workspace = %d, want 200", code)
	}
	if code := do(http.MethodPut, "workspaceId=mine"); code != http.StatusForbidden {
		t.Fatalf("unentitled caller PUT to own workspace = %d, want 403", code)
	}
	if code := do(http.MethodPut, "workspaceId=w1&owner=owner-2"); code != http.StatusNotFound {
		t.Fatalf("non-member PUT with owner= = %d, want 404", code)
	}
}
