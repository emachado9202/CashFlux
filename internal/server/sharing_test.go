// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const sharingTestWorkspace = "home"

// sharingFixture is a store with three local accounts: an owner with a live
// v2 workspace, an editor who accepted the owner's invite, and a stranger.
type sharingFixture struct {
	t                       *testing.T
	store                   *Store
	sync                    *BlobSyncService
	sharing                 *SharingService
	owner, editor, stranger string
	token                   string
	editorSign, editorKEM   []byte
	ownerSign               []byte
}

func sharingKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func authCtx(userID string) context.Context {
	return ContextWithAuthUser(context.Background(), AuthUser{ID: userID})
}

func mustLocalUser(t *testing.T, store *Store, name string) string {
	t.Helper()
	u, err := store.CreateLocalUser(name, "test-password-hash", "", time.Now().UTC())
	if err != nil {
		t.Fatalf("CreateLocalUser(%s): %v", name, err)
	}
	return u.ID
}

func mustPublishKeys(t *testing.T, svc *SharingService, userID string, sign, kem []byte) {
	t.Helper()
	resp, err := svc.PutAccountKeys(authCtx(userID), backendrpc.PutAccountKeysRequest{SignPublic: sign, KEMPublic: kem, PrivateBundle: []byte("bundle-" + userID)})
	if err != nil || !resp.Updated || resp.Version != 1 {
		t.Fatalf("PutAccountKeys(%s) = %+v, %v", userID, resp, err)
	}
}

// newSharingFixture builds the fixture. With accept=false the invite is
// created but not yet accepted.
func newSharingFixture(t *testing.T, cfg Config, accept bool) *sharingFixture {
	t.Helper()
	store := openTestStore(t)
	f := &sharingFixture{
		t: t, store: store,
		sync:       NewBlobSyncService(store, cfg),
		sharing:    NewSharingService(store, cfg),
		owner:      mustLocalUser(t, store, "ana"),
		editor:     mustLocalUser(t, store, "ben"),
		stranger:   mustLocalUser(t, store, "eve"),
		token:      "invite-token-0123456789abcdef",
		editorSign: sharingKey(3), editorKEM: sharingKey(4), ownerSign: sharingKey(1),
	}
	if _, err := f.sync.AppendChanges(authCtx(f.owner), backendrpc.AppendChangesRequest{Workspace: sharingTestWorkspace, Changes: []backendrpc.BlobChange{{ChangeID: "c0", DeviceID: "owner-device", Blob: []byte("owner-0")}}}); err != nil {
		t.Fatalf("owner first append: %v", err)
	}
	mustPublishKeys(t, f.sharing, f.owner, f.ownerSign, sharingKey(2))
	mustPublishKeys(t, f.sharing, f.editor, f.editorSign, f.editorKEM)
	if _, err := f.sharing.CreateInvite(authCtx(f.owner), backendrpc.CreateInviteRequest{Workspace: sharingTestWorkspace, Token: f.token, OwnerProof: []byte("owner-proof")}); err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	if accept {
		f.accept(f.editor)
	}
	return f
}

func (f *sharingFixture) accept(userID string) {
	f.t.Helper()
	resp, err := f.sharing.AcceptInvite(authCtx(userID), backendrpc.AcceptInviteRequest{Token: f.token, InviteeSignPublic: f.editorSign, InviteeKEMPublic: f.editorKEM, InviteeProof: []byte("invitee-proof")})
	if err != nil {
		f.t.Fatalf("AcceptInvite(%s): %v", userID, err)
	}
	if resp.OwnerUserID != f.owner || resp.Workspace != sharingTestWorkspace {
		f.t.Fatalf("AcceptInvite response = %+v", resp)
	}
}

func wantCode(t *testing.T, label string, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Fatalf("%s: error = %v, want %s", label, err, want)
	}
}

func TestMigrateV22ToV23AddsSharingSchemaAndKeepsChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v22.db")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	// Rewind to an exact v22 shape: no sharing tables, no author column.
	for _, stmt := range []string{
		`DROP TABLE account_keys`, `DROP TABLE workspace_members`, `DROP TABLE workspace_invites`, `DROP TABLE workspace_key_wraps`,
		`ALTER TABLE change_log DROP COLUMN author_user_id`,
		`INSERT INTO ws_head(user_id,workspace_id,next_seq) VALUES('u','w',2)`,
		`INSERT INTO change_log(user_id,workspace_id,seq,change_id,device_id,size,created_at,blob) VALUES('u','w',1,'c1','d1',3,'2026-01-01T00:00:00.000000000Z',x'616263')`,
		`UPDATE schema_meta SET version = 22`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatalf("rewind %q: %v", stmt, err)
		}
	}
	_ = s.Close()

	s, err = OpenStore(path)
	if err != nil {
		t.Fatalf("reopen v22 store: %v", err)
	}
	defer s.Close()
	var version int
	if err := s.db.QueryRow(`SELECT version FROM schema_meta WHERE id=1`).Scan(&version); err != nil || version != CurrentServerSchemaVersion {
		t.Fatalf("schema version = %d, %v; want %d", version, err, CurrentServerSchemaVersion)
	}
	for _, table := range []string{"account_keys", "workspace_members", "workspace_invites", "workspace_key_wraps"} {
		var name string
		if err := s.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err != nil {
			t.Fatalf("table %s missing after migration: %v", table, err)
		}
	}
	var index string
	if err := s.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name='workspace_members_member'`).Scan(&index); err != nil {
		t.Fatalf("member index missing: %v", err)
	}
	changes, head, err := s.listBlobChanges(context.Background(), "u", "w", 0, 10)
	if err != nil || head != 1 || len(changes) != 1 || string(changes[0].Blob) != "abc" || changes[0].AuthorUserID != "" {
		t.Fatalf("pre-migration change = %+v head=%d err=%v", changes, head, err)
	}
	// A v23 store reopens as a no-op.
	_ = s.Close()
	s, err = OpenStore(path)
	if err != nil {
		t.Fatalf("reopen v23 store: %v", err)
	}
}

func TestResolveWorkspaceAccessMatrix(t *testing.T) {
	f := newSharingFixture(t, Config{}, true)
	ctx := context.Background()
	for _, tc := range []struct {
		name, caller, owner string
		write               bool
		wantOwner, wantRole string
		wantErr             error
	}{
		{name: "own workspace, empty owner", caller: f.editor, owner: "", wantOwner: f.editor, wantRole: "owner"},
		{name: "owner addressing self", caller: f.owner, owner: f.owner, write: true, wantOwner: f.owner, wantRole: "owner"},
		{name: "editor reads", caller: f.editor, owner: f.owner, wantOwner: f.owner, wantRole: "editor"},
		{name: "editor writes", caller: f.editor, owner: f.owner, write: true, wantOwner: f.owner, wantRole: "editor"},
		{name: "stranger denied", caller: f.stranger, owner: f.owner, wantErr: ErrWorkspaceAccessDenied},
		{name: "unknown owner denied", caller: f.editor, owner: "nobody", wantErr: ErrWorkspaceAccessDenied},
		{name: "owner reversed denied", caller: f.owner, owner: f.editor, wantErr: ErrWorkspaceAccessDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, role, err := f.store.ResolveWorkspaceAccess(ctx, tc.caller, tc.owner, sharingTestWorkspace, tc.write)
			if err != tc.wantErr || owner != tc.wantOwner || role != tc.wantRole {
				t.Fatalf("got (%q,%q,%v), want (%q,%q,%v)", owner, role, err, tc.wantOwner, tc.wantRole, tc.wantErr)
			}
		})
	}
	if _, _, err := f.store.ResolveWorkspaceAccess(ctx, f.editor, f.owner, "other", false); err != ErrWorkspaceAccessDenied {
		t.Fatalf("editor on a different workspace of the owner: %v", err)
	}
}

func TestSharingInviteLifecycle(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)

	got, err := f.sharing.GetInvite(context.Background(), backendrpc.GetInviteRequest{Token: f.token})
	if err != nil {
		t.Fatalf("GetInvite without a session: %v", err)
	}
	if got.Status != backendrpc.InviteStatusPending || got.OwnerUserID != f.owner || got.OwnerUsername != "ana" || got.Workspace != sharingTestWorkspace || !bytes.Equal(got.OwnerSignPublic, f.ownerSign) || string(got.OwnerProof) != "owner-proof" {
		t.Fatalf("GetInvite = %+v", got)
	}
	var stored string
	if err := f.store.db.QueryRow(`SELECT token_hash FROM workspace_invites`).Scan(&stored); err != nil || stored != inviteTokenHash(f.token) || stored == f.token {
		t.Fatalf("stored token hash = %q, %v", stored, err)
	}
	_, err = f.sharing.GetInvite(context.Background(), backendrpc.GetInviteRequest{Token: "unknown-token-0123456789"})
	wantCode(t, "unknown invite", err, codes.NotFound)

	_, err = f.sharing.AcceptInvite(authCtx(f.owner), backendrpc.AcceptInviteRequest{Token: f.token, InviteeSignPublic: f.ownerSign, InviteeKEMPublic: sharingKey(2), InviteeProof: []byte("p")})
	wantCode(t, "owner accepts own invite", err, codes.InvalidArgument)
	_, err = f.sharing.AcceptInvite(authCtx(f.stranger), backendrpc.AcceptInviteRequest{Token: f.token, InviteeSignPublic: sharingKey(9), InviteeKEMPublic: sharingKey(9), InviteeProof: []byte("p")})
	wantCode(t, "accept without published keys", err, codes.FailedPrecondition)
	_, err = f.sharing.AcceptInvite(authCtx(f.editor), backendrpc.AcceptInviteRequest{Token: f.token, InviteeSignPublic: sharingKey(9), InviteeKEMPublic: f.editorKEM, InviteeProof: []byte("p")})
	wantCode(t, "accept with mismatched keys", err, codes.FailedPrecondition)

	f.accept(f.editor)
	f.accept(f.editor) // a retry by the same account succeeds

	mustPublishKeys(t, f.sharing, f.stranger, sharingKey(7), sharingKey(8))
	_, err = f.sharing.AcceptInvite(authCtx(f.stranger), backendrpc.AcceptInviteRequest{Token: f.token, InviteeSignPublic: sharingKey(7), InviteeKEMPublic: sharingKey(8), InviteeProof: []byte("p")})
	wantCode(t, "second account uses a single-use invite", err, codes.FailedPrecondition)

	if got, _ := f.sharing.GetInvite(context.Background(), backendrpc.GetInviteRequest{Token: f.token}); got.Status != backendrpc.InviteStatusAccepted {
		t.Fatalf("status after accept = %q", got.Status)
	}

	pending, err := f.sharing.ListPendingAcceptances(authCtx(f.owner), backendrpc.ListPendingAcceptancesRequest{Workspace: sharingTestWorkspace})
	if err != nil || len(pending.Items) != 1 || pending.Items[0].MemberUserID != f.editor || pending.Items[0].MemberUsername != "ben" || !bytes.Equal(pending.Items[0].InviteeKEMPublic, f.editorKEM) || string(pending.Items[0].InviteeProof) != "invitee-proof" || pending.Items[0].TokenHash != inviteTokenHash(f.token) {
		t.Fatalf("ListPendingAcceptances = %+v, %v", pending, err)
	}
	if other, err := f.sharing.ListPendingAcceptances(authCtx(f.editor), backendrpc.ListPendingAcceptancesRequest{Workspace: sharingTestWorkspace}); err != nil || len(other.Items) != 0 {
		t.Fatalf("editor sees owner's pending acceptances: %+v, %v", other, err)
	}

	_, err = f.sharing.PutKeyWraps(authCtx(f.owner), backendrpc.PutKeyWrapsRequest{Workspace: sharingTestWorkspace, Wraps: []backendrpc.KeyWrap{{MemberUserID: f.stranger, KeyVersion: 1, Wrapped: []byte("w")}}})
	wantCode(t, "wrap for a non-member", err, codes.FailedPrecondition)
	_, err = f.sharing.PutKeyWraps(authCtx(f.editor), backendrpc.PutKeyWrapsRequest{Workspace: sharingTestWorkspace, Wraps: []backendrpc.KeyWrap{{MemberUserID: f.editor, KeyVersion: 1, Wrapped: []byte("w")}}})
	wantCode(t, "editor puts wraps on a workspace it does not own", err, codes.NotFound)
	if _, err := f.sharing.PutKeyWraps(authCtx(f.owner), backendrpc.PutKeyWrapsRequest{
		Workspace:         sharingTestWorkspace,
		Wraps:             []backendrpc.KeyWrap{{MemberUserID: f.owner, KeyVersion: 1, Wrapped: []byte("owner-wrap")}, {MemberUserID: f.editor, KeyVersion: 1, Wrapped: []byte("editor-wrap")}},
		CompleteTokenHash: inviteTokenHash(f.token),
	}); err != nil {
		t.Fatalf("PutKeyWraps: %v", err)
	}
	if got, _ := f.sharing.GetInvite(context.Background(), backendrpc.GetInviteRequest{Token: f.token}); got.Status != backendrpc.InviteStatusCompleted {
		t.Fatalf("status after wraps = %q", got.Status)
	}
	if pending, _ := f.sharing.ListPendingAcceptances(authCtx(f.owner), backendrpc.ListPendingAcceptancesRequest{Workspace: sharingTestWorkspace}); len(pending.Items) != 0 {
		t.Fatalf("completed invite still pending: %+v", pending)
	}

	mine, err := f.sharing.GetMyKeyWraps(authCtx(f.editor), backendrpc.GetMyKeyWrapsRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
	if err != nil || len(mine.Wraps) != 1 || string(mine.Wraps[0].Wrapped) != "editor-wrap" || mine.Wraps[0].WrappedBy != f.owner || !bytes.Equal(mine.OwnerSignPublic, f.ownerSign) {
		t.Fatalf("GetMyKeyWraps(editor) = %+v, %v", mine, err)
	}
	if own, err := f.sharing.GetMyKeyWraps(authCtx(f.owner), backendrpc.GetMyKeyWrapsRequest{Workspace: sharingTestWorkspace}); err != nil || len(own.Wraps) != 1 || string(own.Wraps[0].Wrapped) != "owner-wrap" {
		t.Fatalf("GetMyKeyWraps(owner) = %+v, %v", own, err)
	}
	_, err = f.sharing.GetMyKeyWraps(authCtx(f.stranger), backendrpc.GetMyKeyWrapsRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
	wantCode(t, "stranger reads wraps", err, codes.NotFound)

	// Rotate to version 2 for the owner only: the editor no longer holds the
	// current wrap.
	if _, err := f.sharing.PutKeyWraps(authCtx(f.owner), backendrpc.PutKeyWrapsRequest{Workspace: sharingTestWorkspace, Wraps: []backendrpc.KeyWrap{{MemberUserID: f.owner, KeyVersion: 2, Wrapped: []byte("owner-wrap-2")}}}); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	members, err := f.sharing.ListMembers(authCtx(f.editor), backendrpc.ListMembersRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
	if err != nil || len(members.Members) != 2 {
		t.Fatalf("ListMembers = %+v, %v", members, err)
	}
	if m := members.Members[0]; m.UserID != f.owner || m.Role != "owner" || m.Username != "ana" || !m.HasCurrentWrap {
		t.Fatalf("owner entry = %+v", m)
	}
	if m := members.Members[1]; m.UserID != f.editor || m.Role != "editor" || m.Username != "ben" || m.HasCurrentWrap {
		t.Fatalf("editor entry = %+v", m)
	}
	_, err = f.sharing.ListMembers(authCtx(f.stranger), backendrpc.ListMembersRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
	wantCode(t, "stranger lists members", err, codes.NotFound)

	shared, err := f.sharing.ListSharedWorkspaces(authCtx(f.editor), backendrpc.ListSharedWorkspacesRequest{})
	if err != nil || len(shared.Items) != 1 || shared.Items[0] != (backendrpc.SharedWorkspace{OwnerUserID: f.owner, OwnerUsername: "ana", Workspace: sharingTestWorkspace, Role: "editor"}) {
		t.Fatalf("ListSharedWorkspaces(editor) = %+v, %v", shared, err)
	}
	if own, _ := f.sharing.ListSharedWorkspaces(authCtx(f.owner), backendrpc.ListSharedWorkspacesRequest{}); len(own.Items) != 0 {
		t.Fatalf("owner's own workspace listed as shared: %+v", own)
	}

	_, err = f.sharing.RemoveMember(authCtx(f.editor), backendrpc.RemoveMemberRequest{Workspace: sharingTestWorkspace, MemberUserID: f.owner})
	wantCode(t, "editor removes the owner from a workspace it does not own", err, codes.NotFound)
	_, err = f.sharing.RemoveMember(authCtx(f.owner), backendrpc.RemoveMemberRequest{Workspace: sharingTestWorkspace, MemberUserID: f.owner})
	wantCode(t, "owner removes self", err, codes.InvalidArgument)
	if _, err := f.sharing.RemoveMember(authCtx(f.owner), backendrpc.RemoveMemberRequest{Workspace: sharingTestWorkspace, MemberUserID: f.editor}); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	_, err = f.sync.ListChanges(authCtx(f.editor), backendrpc.ListChangesRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
	wantCode(t, "removed member lists changes", err, codes.NotFound)
	if mine, err := f.sharing.GetMyKeyWraps(authCtx(f.editor), backendrpc.GetMyKeyWrapsRequest{Owner: f.owner, Workspace: sharingTestWorkspace}); status.Code(err) != codes.NotFound {
		t.Fatalf("removed member wraps = %+v, %v", mine, err)
	}
	var wraps int
	_ = f.store.db.QueryRow(`SELECT COUNT(*) FROM workspace_key_wraps WHERE member_user_id=?`, f.editor).Scan(&wraps)
	if wraps != 0 {
		t.Fatalf("removed member still has %d wraps", wraps)
	}
	// The used token cannot readmit the removed member.
	_, err = f.sharing.AcceptInvite(authCtx(f.editor), backendrpc.AcceptInviteRequest{Token: f.token, InviteeSignPublic: f.editorSign, InviteeKEMPublic: f.editorKEM, InviteeProof: []byte("p")})
	wantCode(t, "removed member re-accepts the used invite", err, codes.FailedPrecondition)
	if _, _, rerr := f.store.ResolveWorkspaceAccess(context.Background(), f.editor, f.owner, sharingTestWorkspace, false); rerr != ErrWorkspaceAccessDenied {
		t.Fatalf("removed member regained access: %v", rerr)
	}
}

func TestSharingInviteExpiryRevocationAndOwnership(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)
	ctx := authCtx(f.owner)

	_, err := f.sharing.CreateInvite(authCtx(f.editor), backendrpc.CreateInviteRequest{Workspace: sharingTestWorkspace, Token: "editor-token-0123456789", OwnerProof: []byte("p")})
	wantCode(t, "invite to a workspace the caller does not own", err, codes.NotFound)
	_, err = f.sharing.CreateInvite(ctx, backendrpc.CreateInviteRequest{Workspace: sharingTestWorkspace, Token: "   ", OwnerProof: []byte("p")})
	wantCode(t, "blank token", err, codes.InvalidArgument)
	_, err = f.sharing.CreateInvite(ctx, backendrpc.CreateInviteRequest{Workspace: sharingTestWorkspace, Token: f.token, OwnerProof: []byte("p")})
	wantCode(t, "reused token", err, codes.AlreadyExists)

	// TTL is capped at 7 days.
	before := time.Now().UTC()
	long, err := f.sharing.CreateInvite(ctx, backendrpc.CreateInviteRequest{Workspace: sharingTestWorkspace, Token: "long-token-0123456789ab", OwnerProof: []byte("p"), TTLSeconds: 30 * 24 * 3600})
	if err != nil {
		t.Fatal(err)
	}
	if expires, _ := time.Parse(blobSyncTimeFormat, long.ExpiresAt); expires.After(before.Add(maxInviteTTL + time.Minute)) {
		t.Fatalf("invite expires %s, beyond the 7-day cap", long.ExpiresAt)
	}

	// Expired invite.
	if _, err := f.sharing.CreateInvite(ctx, backendrpc.CreateInviteRequest{Workspace: sharingTestWorkspace, Token: "expiring-token-0123456789", OwnerProof: []byte("p"), TTLSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	f.sharing.now = func() time.Time { return time.Now().UTC().Add(2 * time.Minute) }
	if got, _ := f.sharing.GetInvite(context.Background(), backendrpc.GetInviteRequest{Token: "expiring-token-0123456789"}); got.Status != backendrpc.InviteStatusExpired {
		t.Fatalf("expired status = %q", got.Status)
	}
	_, err = f.sharing.AcceptInvite(authCtx(f.editor), backendrpc.AcceptInviteRequest{Token: "expiring-token-0123456789", InviteeSignPublic: f.editorSign, InviteeKEMPublic: f.editorKEM, InviteeProof: []byte("p")})
	wantCode(t, "accept expired invite", err, codes.FailedPrecondition)
	f.sharing.now = func() time.Time { return time.Now().UTC() }

	// Revoked invite.
	_, err = f.sharing.RevokeInvite(authCtx(f.editor), backendrpc.RevokeInviteRequest{Workspace: sharingTestWorkspace, TokenHash: inviteTokenHash(f.token)})
	wantCode(t, "editor revokes owner's invite", err, codes.NotFound)
	if _, err := f.sharing.RevokeInvite(ctx, backendrpc.RevokeInviteRequest{Workspace: sharingTestWorkspace, TokenHash: inviteTokenHash(f.token)}); err != nil {
		t.Fatalf("RevokeInvite: %v", err)
	}
	if got, _ := f.sharing.GetInvite(context.Background(), backendrpc.GetInviteRequest{Token: f.token}); got.Status != backendrpc.InviteStatusRevoked {
		t.Fatalf("revoked status = %q", got.Status)
	}
	_, err = f.sharing.AcceptInvite(authCtx(f.editor), backendrpc.AcceptInviteRequest{Token: f.token, InviteeSignPublic: f.editorSign, InviteeKEMPublic: f.editorKEM, InviteeProof: []byte("p")})
	wantCode(t, "accept revoked invite", err, codes.FailedPrecondition)
	if _, _, err := f.store.ResolveWorkspaceAccess(context.Background(), f.editor, f.owner, sharingTestWorkspace, false); err != ErrWorkspaceAccessDenied {
		t.Fatalf("revoked invite granted access: %v", err)
	}

	// An accepted invite cannot be revoked; the member must be removed.
	if _, err := f.sharing.AcceptInvite(authCtx(f.editor), backendrpc.AcceptInviteRequest{Token: "long-token-0123456789ab", InviteeSignPublic: f.editorSign, InviteeKEMPublic: f.editorKEM, InviteeProof: []byte("p")}); err != nil {
		t.Fatal(err)
	}
	_, err = f.sharing.RevokeInvite(ctx, backendrpc.RevokeInviteRequest{Workspace: sharingTestWorkspace, TokenHash: inviteTokenHash("long-token-0123456789ab")})
	wantCode(t, "revoke accepted invite", err, codes.FailedPrecondition)
}

func TestSharingGetInviteIsRateLimited(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)
	var err error
	for i := 0; i <= getInvitePerTokenPerMin; i++ {
		_, err = f.sharing.GetInvite(context.Background(), backendrpc.GetInviteRequest{Token: f.token})
	}
	wantCode(t, "GetInvite past the per-token limit", err, codes.ResourceExhausted)
}

func TestSharingAccountKeysVisibility(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)

	self, err := f.sharing.GetAccountKeys(authCtx(f.editor), backendrpc.GetAccountKeysRequest{})
	if err != nil || !self.Found || string(self.PrivateBundle) != "bundle-"+f.editor || self.Username != "ben" || self.Version != 1 {
		t.Fatalf("self keys = %+v, %v", self, err)
	}
	// CAS: a stale version does not overwrite.
	stale, err := f.sharing.PutAccountKeys(authCtx(f.editor), backendrpc.PutAccountKeysRequest{SignPublic: sharingKey(5), KEMPublic: sharingKey(5), PrivateBundle: []byte("x"), ExpectedVersion: 0})
	if err != nil || stale.Updated || stale.Version != 1 {
		t.Fatalf("stale PutAccountKeys = %+v, %v", stale, err)
	}

	// Before any relation the owner cannot see the editor's keys.
	if got, err := f.sharing.GetAccountKeys(authCtx(f.owner), backendrpc.GetAccountKeysRequest{UserID: f.editor}); err != nil || got.Found {
		t.Fatalf("unrelated keys = %+v, %v", got, err)
	}
	f.accept(f.editor)
	for _, tc := range []struct{ caller, target string }{{f.owner, f.editor}, {f.editor, f.owner}} {
		got, err := f.sharing.GetAccountKeys(authCtx(tc.caller), backendrpc.GetAccountKeysRequest{UserID: tc.target})
		if err != nil || !got.Found || got.UserID != tc.target || len(got.SignPublic) == 0 || got.PrivateBundle != nil {
			t.Fatalf("GetAccountKeys(%s→%s) = %+v, %v", tc.caller, tc.target, got, err)
		}
	}
	mustPublishKeys(t, f.sharing, f.stranger, sharingKey(7), sharingKey(8))
	for _, tc := range []struct{ caller, target string }{{f.stranger, f.owner}, {f.owner, f.stranger}, {f.stranger, f.editor}} {
		if got, err := f.sharing.GetAccountKeys(authCtx(tc.caller), backendrpc.GetAccountKeysRequest{UserID: tc.target}); err != nil || got.Found {
			t.Fatalf("GetAccountKeys(%s→%s) leaked %+v, %v", tc.caller, tc.target, got, err)
		}
	}
}

// fakeWatchStream is an in-memory server stream that forwards WatchEvents.
type fakeWatchStream struct {
	grpc.ServerStream
	ctx    context.Context
	events chan backendrpc.WatchEvent
}

func (s *fakeWatchStream) Context() context.Context { return s.ctx }
func (s *fakeWatchStream) SendMsg(m any) error {
	s.events <- *(m.(*backendrpc.WatchEvent))
	return nil
}

func TestBlobSyncSharedWorkspaceEditorAndStranger(t *testing.T) {
	f := newSharingFixture(t, Config{}, true)
	editor, stranger, owner := authCtx(f.editor), authCtx(f.stranger), authCtx(f.owner)

	// The editor watches the shared workspace and wakes on the owner's append.
	watchCtx, cancel := context.WithCancel(editor)
	stream := &fakeWatchStream{ctx: watchCtx, events: make(chan backendrpc.WatchEvent, 4)}
	done := make(chan error, 1)
	go func() {
		done <- f.sync.Watch(backendrpc.WatchRequest{Owner: f.owner, Workspace: sharingTestWorkspace, Since: 1}, stream)
	}()

	// Editor appends; the client-sent author is ignored.
	app, err := f.sync.AppendChanges(editor, backendrpc.AppendChangesRequest{Owner: f.owner, Workspace: sharingTestWorkspace, Changes: []backendrpc.BlobChange{{ChangeID: "e1", DeviceID: "editor-device", Blob: []byte("editor-1"), AuthorUserID: f.stranger}}})
	if err != nil || len(app.Seqs) != 1 || app.Seqs[0] != 2 {
		t.Fatalf("editor append = %+v, %v", app, err)
	}
	select {
	case ev := <-stream.events:
		if ev.Head != 2 {
			t.Fatalf("watch event = %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("editor's watch did not wake on the shared workspace append")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Watch ended with %v", err)
	}

	for _, ctx := range []context.Context{owner, editor} {
		owned := ""
		if ctx == editor {
			owned = f.owner
		}
		list, err := f.sync.ListChanges(ctx, backendrpc.ListChangesRequest{Owner: owned, Workspace: sharingTestWorkspace})
		if err != nil || list.Head != 2 || len(list.Changes) != 2 {
			t.Fatalf("ListChanges = %+v, %v", list, err)
		}
		if list.Changes[0].AuthorUserID != f.owner || list.Changes[1].AuthorUserID != f.editor {
			t.Fatalf("authors = %q, %q; want owner then editor", list.Changes[0].AuthorUserID, list.Changes[1].AuthorUserID)
		}
	}
	// Data stays keyed by the owner.
	var rows int
	_ = f.store.db.QueryRow(`SELECT COUNT(*) FROM change_log WHERE user_id=?`, f.editor).Scan(&rows)
	if rows != 0 {
		t.Fatalf("editor's append stored under the editor (%d rows)", rows)
	}

	if snap, err := f.sync.PutSnapshot(editor, backendrpc.PutSnapshotRequest{Owner: f.owner, Workspace: sharingTestWorkspace, CoversSeq: 2, Blob: []byte("snap")}); err != nil || !snap.Accepted {
		t.Fatalf("editor PutSnapshot = %+v, %v", snap, err)
	}
	if snap, err := f.sync.GetSnapshot(editor, backendrpc.GetSnapshotRequest{Owner: f.owner, Workspace: sharingTestWorkspace}); err != nil || !snap.Found || string(snap.Blob) != "snap" {
		t.Fatalf("editor GetSnapshot = %+v, %v", snap, err)
	}
	if snap, err := f.sync.GetSnapshot(owner, backendrpc.GetSnapshotRequest{Workspace: sharingTestWorkspace}); err != nil || string(snap.Blob) != "snap" {
		t.Fatalf("owner GetSnapshot = %+v, %v", snap, err)
	}
	if _, err := f.sync.PutKeyring(owner, backendrpc.PutKeyringRequest{Workspace: sharingTestWorkspace, Blob: []byte("ring")}); err != nil {
		t.Fatal(err)
	}
	if ring, err := f.sync.GetKeyring(owner, backendrpc.GetKeyringRequest{Workspace: sharingTestWorkspace}); err != nil || string(ring.Blob) != "ring" {
		t.Fatalf("owner GetKeyring = %+v, %v", ring, err)
	}
	// Members get the workspace key through their wraps, never the owner's keyring.
	_, err = f.sync.GetKeyring(editor, backendrpc.GetKeyringRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
	wantCode(t, "editor GetKeyring", err, codes.PermissionDenied)

	_, err = f.sync.PutKeyring(editor, backendrpc.PutKeyringRequest{Owner: f.owner, Workspace: sharingTestWorkspace, ExpectedVersion: 1, Blob: []byte("x")})
	wantCode(t, "editor PutKeyring", err, codes.PermissionDenied)
	_, err = f.sync.DeleteWorkspace(editor, backendrpc.BlobSyncDeleteWorkspaceRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
	wantCode(t, "editor DeleteWorkspace", err, codes.PermissionDenied)

	strangerCalls := map[string]func() error{
		"append": func() error {
			_, err := f.sync.AppendChanges(stranger, backendrpc.AppendChangesRequest{Owner: f.owner, Workspace: sharingTestWorkspace, Changes: []backendrpc.BlobChange{{ChangeID: "s1", DeviceID: "d", Blob: []byte("x")}}})
			return err
		},
		"list": func() error {
			_, err := f.sync.ListChanges(stranger, backendrpc.ListChangesRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
			return err
		},
		"put snapshot": func() error {
			_, err := f.sync.PutSnapshot(stranger, backendrpc.PutSnapshotRequest{Owner: f.owner, Workspace: sharingTestWorkspace, CoversSeq: 2, Blob: []byte("x")})
			return err
		},
		"get snapshot": func() error {
			_, err := f.sync.GetSnapshot(stranger, backendrpc.GetSnapshotRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
			return err
		},
		"get keyring": func() error {
			_, err := f.sync.GetKeyring(stranger, backendrpc.GetKeyringRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
			return err
		},
		"put keyring": func() error {
			_, err := f.sync.PutKeyring(stranger, backendrpc.PutKeyringRequest{Owner: f.owner, Workspace: sharingTestWorkspace, ExpectedVersion: 1, Blob: []byte("x")})
			return err
		},
		"delete": func() error {
			_, err := f.sync.DeleteWorkspace(stranger, backendrpc.BlobSyncDeleteWorkspaceRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
			return err
		},
		"watch": func() error {
			return f.sync.Watch(backendrpc.WatchRequest{Owner: f.owner, Workspace: sharingTestWorkspace}, &fakeWatchStream{ctx: stranger, events: make(chan backendrpc.WatchEvent, 1)})
		},
		"editor on an unshared workspace": func() error {
			_, err := f.sync.ListChanges(editor, backendrpc.ListChangesRequest{Owner: f.owner, Workspace: "private"})
			return err
		},
	}
	for name, call := range strangerCalls {
		wantCode(t, "stranger "+name, call(), codes.NotFound)
	}

	if del, err := f.sync.DeleteWorkspace(owner, backendrpc.BlobSyncDeleteWorkspaceRequest{Workspace: sharingTestWorkspace}); err != nil || !del.Deleted {
		t.Fatalf("owner DeleteWorkspace = %+v, %v", del, err)
	}
	// Deleting the workspace also ends its memberships.
	_, err = f.sync.ListChanges(editor, backendrpc.ListChangesRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
	wantCode(t, "editor after owner deletes", err, codes.NotFound)
}

func TestBlobSyncSharedWorkspaceFollowsOwnerEntitlement(t *testing.T) {
	f := newSharingFixture(t, Config{}, true)
	if err := f.store.SetUserSuspended(f.owner, true, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	_, err := f.sync.ListChanges(authCtx(f.editor), backendrpc.ListChangesRequest{Owner: f.owner, Workspace: sharingTestWorkspace})
	wantCode(t, "editor while owner is suspended", err, codes.PermissionDenied)
	// The editor's own workspaces are unaffected.
	if _, err := f.sync.ListChanges(authCtx(f.editor), backendrpc.ListChangesRequest{Workspace: "mine"}); err != nil {
		t.Fatalf("editor own workspace: %v", err)
	}
}

func TestBlobServiceSharedWorkspaceChargesOwner(t *testing.T) {
	f := newSharingFixture(t, Config{}, true)
	data, next := sealTestBlob(strings.Repeat("a", 60)), sealTestBlob(strings.Repeat("b", 60))
	size := int64(len(data))
	cfg := Config{DataDir: t.TempDir(), StorageMaxBytes: size + 40} // room for one of them
	blobs := newBlobService(f.store, cfg)
	if err := f.store.PutWorkspace(Workspace{ID: sharingTestWorkspace, UserID: f.owner, Name: "Home", UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	upload := func(user, owner string, data []byte) error {
		msgs := chunkedUpload(hashOf(data), sharingTestWorkspace, int64(len(data)), "application/octet-stream", data, 16)
		msgs[0].Header.Owner = owner
		return blobs.UploadBlob(&fakeUploadStream{ctx: uploadCtx(user), in: msgs})
	}
	if err := upload(f.editor, f.owner, data); err != nil {
		t.Fatalf("editor upload: %v", err)
	}
	if got, _ := f.store.UserBlobBytes(f.owner); got != size {
		t.Fatalf("owner usage = %d, want %d", got, size)
	}
	if got, _ := f.store.UserBlobBytes(f.editor); got != 0 {
		t.Fatalf("editor usage = %d, want 0", got)
	}
	// The owner's quota applies to the editor.
	wantCode(t, "editor exceeds the owner's quota", upload(f.editor, f.owner, next), codes.ResourceExhausted)
	wantCode(t, "stranger upload", upload(f.stranger, f.owner, []byte("zzz")), codes.NotFound)

	for _, tc := range []struct {
		user string
		want codes.Code
	}{{f.owner, codes.OK}, {f.editor, codes.OK}, {f.stranger, codes.NotFound}} {
		owner := f.owner
		if tc.user == f.owner {
			owner = ""
		}
		down := &fakeDownloadStream{ctx: uploadCtx(tc.user)}
		err := blobs.DownloadBlob(backendrpc.DownloadBlobRequest{Hash: hashOf(data), WorkspaceID: sharingTestWorkspace, Owner: owner}, down)
		wantCode(t, "download by "+tc.user, err, tc.want)
		if tc.want == codes.OK && !bytes.Equal(down.data, data) {
			t.Fatalf("download by %s returned %d bytes", tc.user, len(down.data))
		}
	}
}

func TestRegisterWithInviteWhileRegistrationClosed(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)
	cfg := withSessionKey(t, Config{RegistrationOpen: false, Token: "invite-register-token"}, f.store)
	auth := authServiceForRegistrationPolicy(f.store, cfg)

	_, err := auth.Register(context.Background(), backendrpc.RegisterRequest{Username: "newbie", Password: "correct-horse-battery"})
	wantCode(t, "plain Register while closed", err, codes.Unimplemented)

	for _, tc := range []struct {
		name, token, password string
		want                  codes.Code
	}{
		{name: "missing token", token: "", password: "correct-horse-battery", want: codes.InvalidArgument},
		{name: "unknown token", token: "unknown-token-0123456789", password: "correct-horse-battery", want: codes.FailedPrecondition},
		{name: "weak password", token: f.token, password: "short", want: codes.InvalidArgument},
	} {
		_, err := auth.RegisterWithInvite(context.Background(), backendrpc.RegisterWithInviteRequest{Token: tc.token, Username: "newbie-" + tc.name, Password: tc.password, DeviceLabel: "dev-" + tc.name})
		wantCode(t, tc.name, err, tc.want)
	}

	resp, err := auth.RegisterWithInvite(context.Background(), backendrpc.RegisterWithInviteRequest{Token: f.token, Username: "carla", Password: "correct-horse-battery", DeviceLabel: "carla-phone"})
	if err != nil {
		t.Fatalf("RegisterWithInvite: %v", err)
	}
	if resp.AccessToken == "" || resp.RefreshToken == "" || resp.RecoveryCode == "" || resp.DeviceID == "" || resp.ExpiresInSeconds <= 0 {
		t.Fatalf("RegisterWithInvite response = %+v, want Register's full token pair", resp)
	}
	user, _, ok, err := f.store.GetLocalUserByUsername("carla")
	if err != nil || !ok {
		t.Fatalf("created user = %+v ok=%v err=%v", user, ok, err)
	}
	if role, err := f.store.UserRole(user.ID); err != nil || role != RoleMember {
		t.Fatalf("created user role = %q, %v; want %q", role, err, RoleMember)
	}
	// Registration binds the invite to the new account but leaves it pending
	// until that account accepts it.
	if got, _ := f.sharing.GetInvite(context.Background(), backendrpc.GetInviteRequest{Token: f.token}); got.Status != backendrpc.InviteStatusPending {
		t.Fatalf("invite status after registration = %q", got.Status)
	}
	_, err = auth.RegisterWithInvite(context.Background(), backendrpc.RegisterWithInviteRequest{Token: f.token, Username: "carla", Password: "correct-horse-battery", DeviceLabel: "carla-tablet"})
	wantCode(t, "second registration with the token (same name)", err, codes.FailedPrecondition)

	// Only carla can accept the invite she registered with.
	_, err = f.sharing.AcceptInvite(authCtx(f.editor), backendrpc.AcceptInviteRequest{Token: f.token, InviteeSignPublic: f.editorSign, InviteeKEMPublic: f.editorKEM, InviteeProof: []byte("invitee-proof")})
	wantCode(t, "accept by an account other than the registered one", err, codes.FailedPrecondition)
	mustPublishKeys(t, f.sharing, user.ID, sharingKey(9), sharingKey(10))
	if _, err := f.sharing.AcceptInvite(authCtx(user.ID), backendrpc.AcceptInviteRequest{Token: f.token, InviteeSignPublic: sharingKey(9), InviteeKEMPublic: sharingKey(10), InviteeProof: []byte("invitee-proof")}); err != nil {
		t.Fatalf("AcceptInvite by the registered account: %v", err)
	}
	_, err = auth.RegisterWithInvite(context.Background(), backendrpc.RegisterWithInviteRequest{Token: f.token, Username: "dora", Password: "correct-horse-battery", DeviceLabel: "dora-phone"})
	wantCode(t, "accepted invite", err, codes.FailedPrecondition)
}

func TestDeleteAccountRemovesSharingRows(t *testing.T) {
	f := newSharingFixture(t, Config{}, true)
	if _, err := f.sharing.PutKeyWraps(authCtx(f.owner), backendrpc.PutKeyWrapsRequest{Workspace: sharingTestWorkspace, Wraps: []backendrpc.KeyWrap{{MemberUserID: f.editor, KeyVersion: 1, Wrapped: []byte("w")}}}); err != nil {
		t.Fatal(err)
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := f.store.db.QueryRow(query, args...).Scan(&n); err != nil && err != sql.ErrNoRows {
			t.Fatal(err)
		}
		return n
	}

	// Deleting the member removes their keys, membership, wraps and acceptance.
	if ok, err := f.store.DeleteAccount(f.editor); err != nil || !ok {
		t.Fatalf("DeleteAccount(editor) = %v, %v", ok, err)
	}
	for label, n := range map[string]int{
		"keys":        count(`SELECT COUNT(*) FROM account_keys WHERE user_id=?`, f.editor),
		"memberships": count(`SELECT COUNT(*) FROM workspace_members WHERE member_user_id=?`, f.editor),
		"wraps":       count(`SELECT COUNT(*) FROM workspace_key_wraps WHERE member_user_id=?`, f.editor),
		"acceptances": count(`SELECT COUNT(*) FROM workspace_invites WHERE accepted_user_id=?`, f.editor),
	} {
		if n != 0 {
			t.Fatalf("deleted member still has %d %s", n, label)
		}
	}
	// Re-registering the same name yields the same id but no inherited access.
	again := mustLocalUser(t, f.store, "ben")
	if again != f.editor {
		t.Fatalf("re-registered id %q differs from %q; test premise changed", again, f.editor)
	}
	if _, _, err := f.store.ResolveWorkspaceAccess(context.Background(), again, f.owner, sharingTestWorkspace, false); err != ErrWorkspaceAccessDenied {
		t.Fatalf("re-registered account inherited access: %v", err)
	}

	// Deleting the owner removes everything keyed by them.
	f2 := newSharingFixture(t, Config{}, true)
	if ok, err := f2.store.DeleteAccount(f2.owner); err != nil || !ok {
		t.Fatalf("DeleteAccount(owner) = %v, %v", ok, err)
	}
	for _, table := range []string{"workspace_members", "workspace_invites", "workspace_key_wraps"} {
		var n int
		_ = f2.store.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE owner_user_id=?`, f2.owner).Scan(&n)
		if n != 0 {
			t.Fatalf("deleted owner still has %d rows in %s", n, table)
		}
	}
	if shared, err := f2.sharing.ListSharedWorkspaces(authCtx(f2.editor), backendrpc.ListSharedWorkspacesRequest{}); err != nil || len(shared.Items) != 0 {
		t.Fatalf("member still sees deleted owner's workspace: %+v, %v", shared, err)
	}
}

func TestBlobHTTPSharedWorkspaceUsesOwner(t *testing.T) {
	store := openTestStore(t)
	editor := authUserFromToken("editor-token")
	now := time.Now().UTC()
	seedSyncUser(t, store, editor.ID, now)
	seedSyncUser(t, store, "owner-1", now)
	seedSyncUser(t, store, "owner-2", now)
	for _, owner := range []string{"owner-1", "owner-2"} {
		if err := store.PutWorkspace(Workspace{ID: "w1", UserID: owner, Name: "Home", UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.Exec(`INSERT INTO workspace_members(owner_user_id,workspace_id,member_user_id,role,added_by,created_at) VALUES('owner-1','w1',?,'editor','owner-1','')`, editor.ID); err != nil {
		t.Fatal(err)
	}
	h := NewMux(Config{AuthMode: "token", Token: "editor-token", DataDir: t.TempDir(), BlobMaxBytes: 1024}, store)
	data := sealTestBlob("shared receipt")
	hash := blobHash(data)
	do := func(method, query string, body []byte) int {
		t.Helper()
		req := httptest.NewRequest(method, "/v1/blobs/"+hash+"?workspaceId=w1"+query, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer editor-token")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code
	}
	if code := do(http.MethodPut, "&owner=owner-1", data); code != http.StatusOK {
		t.Fatalf("editor PUT to shared workspace = %d", code)
	}
	if got, _ := store.UserBlobBytes("owner-1"); got != int64(len(data)) {
		t.Fatalf("owner usage = %d, want %d", got, len(data))
	}
	if got, _ := store.UserBlobBytes(editor.ID); got != 0 {
		t.Fatalf("editor usage = %d, want 0", got)
	}
	if code := do(http.MethodGet, "&owner=owner-1", nil); code != http.StatusOK {
		t.Fatalf("editor GET from shared workspace = %d", code)
	}
	if code := do(http.MethodGet, "&owner=owner-2", nil); code != http.StatusNotFound {
		t.Fatalf("GET from a workspace the caller is not a member of = %d, want 404", code)
	}
	if code := do(http.MethodPut, "&owner=owner-2", data); code != http.StatusNotFound {
		t.Fatalf("PUT to a workspace the caller is not a member of = %d, want 404", code)
	}
}

func TestSharingServiceDescriptorMatchesMethodConstants(t *testing.T) {
	srv := grpc.NewServer()
	RegisterSharingServiceServer(srv, NewSharingService(openTestStore(t), Config{}))
	info, ok := srv.GetServiceInfo()["cashflux.v2.Sharing"]
	if !ok {
		t.Fatal("cashflux.v2.Sharing is not registered")
	}
	got := map[string]bool{}
	for _, m := range info.Methods {
		got["/cashflux.v2.Sharing/"+m.Name] = true
	}
	for _, want := range []string{
		backendrpc.MethodSharingPutAccountKeys, backendrpc.MethodSharingGetAccountKeys, backendrpc.MethodSharingCreateInvite,
		backendrpc.MethodSharingGetInvite, backendrpc.MethodSharingAcceptInvite, backendrpc.MethodSharingListPendingAcceptances,
		backendrpc.MethodSharingPutKeyWraps, backendrpc.MethodSharingGetMyKeyWraps, backendrpc.MethodSharingListMembers,
		backendrpc.MethodSharingRemoveMember, backendrpc.MethodSharingRevokeInvite, backendrpc.MethodSharingListSharedWorkspaces,
	} {
		if !got[want] {
			t.Fatalf("Sharing descriptor is missing %s", want)
		}
	}
	if len(got) != 12 {
		t.Fatalf("Sharing descriptor has %d methods, want 12", len(got))
	}
}
