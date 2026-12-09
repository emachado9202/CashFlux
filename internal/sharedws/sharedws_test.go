// SPDX-License-Identifier: MIT

package sharedws

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/keyring"
	"github.com/monstercameron/CashFlux/internal/sharing"
)

const testServer = "srv-uuid"

func mustAccount(t *testing.T, rpc RPC, user, pass string) *Account {
	t.Helper()
	a, err := LoadOrCreateAccount(context.Background(), rpc, Identity{ServerID: testServer, UserID: user}, xorSealer{pass}, CachedAccount{})
	if err != nil {
		t.Fatalf("account for %s: %v", user, err)
	}
	return a
}

func TestLoadOrCreateAccountLifecycle(t *testing.T) {
	ctx := context.Background()
	id := Identity{ServerID: testServer, UserID: "alice"}
	tests := []struct {
		name    string
		setup   func(s *fakeServer) []byte // returns cached private bytes
		box     Sealer
		wantErr error
		check   func(t *testing.T, s *fakeServer, a *Account, first *Account)
	}{
		{
			name:  "creates and publishes when none exist",
			setup: func(*fakeServer) []byte { return nil },
			box:   xorSealer{"one"},
			check: func(t *testing.T, s *fakeServer, a, _ *Account) {
				if a.Version != 1 || !s.accounts["alice"].Found {
					t.Fatalf("not published: %+v", a)
				}
			},
		},
		{
			name: "reuses the published keys on a second device",
			setup: func(s *fakeServer) []byte {
				return nil
			},
			box: xorSealer{"one"},
			check: func(t *testing.T, s *fakeServer, a, first *Account) {
				if !bytes.Equal(a.Keys.Public().SignPublic, first.Keys.Public().SignPublic) {
					t.Fatal("second load generated new keys")
				}
			},
		},
		{
			name:    "wrong passcode without a local copy never regenerates",
			setup:   func(*fakeServer) []byte { return nil },
			box:     xorSealer{"two"},
			wantErr: ErrBundleUnreadable,
		},
		{
			name:    "no passcode and no local copy",
			setup:   func(*fakeServer) []byte { return nil },
			box:     nil,
			wantErr: ErrNoPasscode,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newFakeServer("alice")
			first := mustAccount(t, s.as("alice"), "alice", "one")
			if tc.name == "creates and publishes when none exist" {
				s = newFakeServer("alice")
			}
			cached := tc.setup(s)
			var box Sealer
			if tc.box != nil {
				box = tc.box
			}
			a, err := LoadOrCreateAccount(ctx, s.as("alice"), id, box, CachedAccount{Owner: id, Private: cached})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if got := s.accounts["alice"].Version; got != 1 {
					t.Fatalf("server row changed to version %d", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, s, a, first)
		})
	}
}

func TestLoadOrCreateAccountRecoversFromLocalCopyAndReseals(t *testing.T) {
	ctx := context.Background()
	s := newFakeServer("alice")
	first := mustAccount(t, s.as("alice"), "alice", "old")
	cached := first.Keys.MarshalPrivate()
	id := Identity{ServerID: testServer, UserID: "alice"}
	// The passcode changed to "new" but the re-seal never reached the server.
	a, err := LoadOrCreateAccount(ctx, s.as("alice"), id, xorSealer{"new"}, CachedAccount{Owner: id, Private: cached})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Keys.Public().KEMPublic, first.Keys.Public().KEMPublic) || a.Version != 2 {
		t.Fatalf("recovered account wrong: version %d", a.Version)
	}
	if _, err := LoadOrCreateAccount(ctx, s.as("alice"), id, xorSealer{"new"}, CachedAccount{}); err != nil {
		t.Fatalf("bundle was not re-sealed under the new passcode: %v", err)
	}
	// A recovery-code unlock has no passcode: the local copy alone works.
	if _, err := LoadOrCreateAccount(ctx, s.as("alice"), id, nil, CachedAccount{Owner: id, Private: cached}); err != nil {
		t.Fatalf("local copy without passcode: %v", err)
	}
}

func TestAccountBundleIsBoundToServerAndUser(t *testing.T) {
	ctx := context.Background()
	s := newFakeServer("alice", "bob")
	mustAccount(t, s.as("alice"), "alice", "same")
	// A malicious server hands bob alice's row.
	s.accounts["bob"] = s.accounts["alice"]
	_, err := LoadOrCreateAccount(ctx, s.as("bob"), Identity{ServerID: testServer, UserID: "bob"}, xorSealer{"same"}, CachedAccount{})
	if !errors.Is(err, ErrBundleMismatch) {
		t.Fatalf("err = %v, want ErrBundleMismatch", err)
	}
	_, err = LoadOrCreateAccount(ctx, s.as("alice"), Identity{ServerID: "other-server", UserID: "alice"}, xorSealer{"same"}, CachedAccount{})
	if !errors.Is(err, ErrBundleMismatch) {
		t.Fatalf("other server: err = %v, want ErrBundleMismatch", err)
	}
}

func TestResealAccountAfterPasscodeChange(t *testing.T) {
	ctx := context.Background()
	s := newFakeServer("alice")
	id := Identity{ServerID: testServer, UserID: "alice"}
	a := mustAccount(t, s.as("alice"), "alice", "old")
	// Another device bumped the version meanwhile with the same keys.
	if err := ResealAccount(ctx, s.as("alice"), id, &Account{Keys: a.Keys, Version: a.Version}, xorSealer{"mid"}); err != nil {
		t.Fatal(err)
	}
	if err := ResealAccount(ctx, s.as("alice"), id, a, xorSealer{"new"}); err != nil {
		t.Fatalf("reseal after lost race: %v", err)
	}
	if _, err := LoadOrCreateAccount(ctx, s.as("alice"), id, xorSealer{"new"}, CachedAccount{}); err != nil {
		t.Fatal(err)
	}
}

type world struct {
	s            *fakeServer
	owner, guest *Account
	ownerB       Binding
	state        *LocalState
}

func newWorld(t *testing.T) *world {
	s := newFakeServer("alice", "bob", "carol")
	w := &world{s: s, state: &LocalState{}}
	w.owner = mustAccount(t, s.as("alice"), "alice", "pa")
	w.guest = mustAccount(t, s.as("bob"), "bob", "pb")
	w.ownerB = Binding{ServerID: testServer, OwnerUserID: "alice", WorkspaceID: "default", SelfUserID: "alice", LocalID: "default"}
	return w
}

// join runs the invitee side for user with account acct and returns its
// binding after approval.
func (w *world) invite(t *testing.T) PendingInvite {
	t.Helper()
	inv, err := CreateInvite(context.Background(), w.s.as("alice"), w.owner.Keys, w.ownerB, func(tok, sec string) string {
		return JoinLink("https://cash.example", "https://cash.example/", tok, sec)
	}, w.state, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func (w *world) join(t *testing.T, user string, acct *Account, inv PendingInvite) Binding {
	t.Helper()
	ctx := context.Background()
	frag := inv.Link[len("https://cash.example/join"):]
	token, secret, err := sharing.ParseInviteFragment(frag)
	if err != nil {
		t.Fatal(err)
	}
	p := &PendingJoin{Token: token, Secret: secret}
	preview, err := PreviewInvite(ctx, w.s.as(user), token, secret)
	if err != nil {
		t.Fatal(err)
	}
	p.ApplyPreview(preview)
	if err := AcceptOrResume(ctx, w.s.as(user), acct.Keys, user, p); err != nil {
		t.Fatal(err)
	}
	// Accepting twice (a retry after a lost reply) still succeeds.
	p.Accepted = false
	if err := AcceptOrResume(ctx, w.s.as(user), acct.Keys, user, p); err != nil {
		t.Fatalf("resume accept: %v", err)
	}
	b := p.Binding(testServer, user, "local-"+user)
	if _, err := OpenMemberKeys(ctx, w.s.as(user), acct.Keys, b); !IsAwaiting(err) {
		t.Fatalf("before approval err = %v, want awaiting", err)
	}
	return b
}

func TestInviteJoinApproveAndExchangePayloads(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	chain, created, err := EnsureOwnerKey(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB)
	if err != nil || !created || chain.CurrentVersion() != 1 {
		t.Fatalf("ensure owner key: %v created=%v", err, created)
	}
	again, created, err := EnsureOwnerKey(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB)
	if err != nil || created {
		t.Fatalf("retry minted a second key: %v created=%v", err, created)
	}
	k1, _ := chain.Current()
	k2, _ := again.Current()
	if k1.KeyID() != k2.KeyID() {
		t.Fatal("retry returned a different key")
	}

	inv := w.invite(t)
	if _, ok := w.state.Invite(inv.TokenHash); !ok {
		t.Fatal("invite secret not kept locally")
	}
	b := w.join(t, "bob", w.guest, inv)

	approvals, err := ApprovePending(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, chain, w.state, w.state.PinsFor("default"))
	if err != nil || len(approvals) != 1 || approvals[0].Rejected || approvals[0].Fingerprint != w.guest.Keys.Fingerprint() {
		t.Fatalf("approve: %v %+v", err, approvals)
	}
	if _, ok := w.state.Invite(inv.TokenHash); ok {
		t.Fatal("completed invite secret not forgotten")
	}
	if _, ok := w.state.PinnedMember("default", "bob"); !ok {
		t.Fatal("member keys not pinned")
	}
	memberChain, err := OpenMemberKeys(ctx, w.s.as("bob"), w.guest.Keys, b)
	if err != nil {
		t.Fatal(err)
	}

	ownerCodec := &Codec{Binding: w.ownerB, Chain: chain, Shared: true, Legacy: xorSealer{"pa"}}
	memberCodec := &Codec{Binding: b, Chain: memberChain, Shared: true}
	sealed, err := ownerCodec.Seal(sharing.PurposeBatch, []byte("owner batch"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := memberCodec.Open(sealed, sharing.PurposeBatch, sharing.PurposeSnapshot)
	if err != nil || string(got) != "owner batch" {
		t.Fatalf("member open: %q %v", got, err)
	}
	snap, _ := memberCodec.Seal(sharing.PurposeSnapshot, []byte("member snapshot"))
	if got, err := ownerCodec.Open(snap, sharing.PurposeBatch, sharing.PurposeSnapshot); err != nil || string(got) != "member snapshot" {
		t.Fatalf("owner open: %q %v", got, err)
	}
}

func TestApproveRejectsSwappedInviteeKeysAndUnknownInvites(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	chain, _, _ := EnsureOwnerKey(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB)
	inv := w.invite(t)
	w.join(t, "bob", w.guest, inv)
	// The server swaps in keys it controls.
	evil, _ := sharing.GenerateAccountKeys()
	for _, i := range w.s.invites {
		i.kem = evil.Public().KEMPublic
		i.sign = evil.Public().SignPublic
	}
	approvals, err := ApprovePending(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, chain, w.state, w.state.PinsFor("default"))
	if err != nil || len(approvals) != 1 || !approvals[0].Rejected {
		t.Fatalf("approve = %+v %v, want rejected", approvals, err)
	}
	if len(w.s.wraps[wrapKey("alice", "default", "bob")]) != 0 {
		t.Fatal("a key was sent to swapped keys")
	}
	// An invite made on another owner device is reported, not completed.
	other := &LocalState{}
	approvals, err = ApprovePending(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, chain, other, other.PinsFor("default"))
	if err != nil || !approvals[0].Unknown {
		t.Fatalf("unknown invite = %+v %v", approvals, err)
	}
}

func TestPreviewRejectsTamperedOwnerKeys(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	inv := w.invite(t)
	token, secret, _ := sharing.ParseInviteFragment(inv.Link[len("https://cash.example/join"):])
	evil, _ := sharing.GenerateAccountKeys()
	acct := w.s.accounts["alice"]
	acct.SignPublic = evil.Public().SignPublic
	w.s.accounts["alice"] = acct
	if _, err := PreviewInvite(ctx, w.s.as("bob"), token, secret); !errors.Is(err, ErrOwnerProofInvalid) {
		t.Fatalf("err = %v, want ErrOwnerProofInvalid", err)
	}
	if _, err := PreviewInvite(ctx, w.s.as("bob"), token, "wrong-secret"); !errors.Is(err, ErrOwnerProofInvalid) {
		t.Fatalf("wrong secret err = %v", err)
	}
}

func TestMemberRejectsWrapsNotSignedByPinnedOwner(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	chain, _, _ := EnsureOwnerKey(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB)
	b := w.join(t, "bob", w.guest, w.invite(t))
	if _, err := ApprovePending(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, chain, w.state, w.state.PinsFor("default")); err != nil {
		t.Fatal(err)
	}
	evil, _ := sharing.GenerateAccountKeys()
	b.OwnerSign = evil.Public().SignPublic
	if _, err := OpenMemberKeys(ctx, w.s.as("bob"), w.guest.Keys, b); !errors.Is(err, sharing.ErrBadSignature) {
		t.Fatalf("err = %v, want ErrBadSignature", err)
	}
}

func TestRemoveMemberRotatesKeyForRemainingMembers(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	carol := mustAccount(t, w.s.as("carol"), "carol", "pc")
	chain, _, _ := EnsureOwnerKey(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB)
	bobB := w.join(t, "bob", w.guest, w.invite(t))
	carolB := w.join(t, "carol", carol, w.invite(t))
	if _, err := ApprovePending(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, chain, w.state, w.state.PinsFor("default")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.as("alice").RemoveMember(ctx, removeReq("bob")); err != nil {
		t.Fatal(err)
	}
	pins := func(_ context.Context, id string) (sharing.PublicKeys, bool, error) {
		k, ok := w.state.PinnedMember("default", id)
		if !ok {
			return sharing.PublicKeys{}, false, nil
		}
		return k, true, nil
	}
	next, res, err := Rotate(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, Rotation{From: 1, Removed: []string{"bob"}}, pins)
	if err != nil || res.Version != 2 || len(res.Rewrapped) != 1 || res.Rewrapped[0] != "carol" {
		t.Fatalf("rotate: %v %+v", err, res)
	}
	// Retrying the same rotation is a no-op.
	if _, res2, err := Rotate(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, Rotation{From: 1, Removed: []string{"bob"}}, pins); err != nil || !res2.AlreadyRotated {
		t.Fatalf("retry: %v %+v", err, res2)
	}
	carolChain, err := OpenMemberKeys(ctx, w.s.as("carol"), carol.Keys, carolB)
	if err != nil || carolChain.CurrentVersion() != 2 {
		t.Fatalf("carol chain: %v", err)
	}
	if _, err := OpenMemberKeys(ctx, w.s.as("bob"), w.guest.Keys, bobB); err == nil {
		t.Fatal("removed member still reads key wraps")
	}
	sealed, _ := (&Codec{Binding: w.ownerB, Chain: next, Shared: true}).Seal(sharing.PurposeBatch, []byte("v2 data"))
	// A member holding only v1 refreshes on the unknown version.
	stale := &Codec{Binding: carolB, Chain: NewKeyChain(mustLookup(t, chain, 1)), Shared: true,
		Refresh: func() (*KeyChain, error) { return OpenMemberKeys(ctx, w.s.as("carol"), carol.Keys, carolB) }}
	if got, err := stale.Open(sealed, sharing.PurposeBatch); err != nil || string(got) != "v2 data" {
		t.Fatalf("refresh open: %q %v", got, err)
	}
}

func mustLookup(t *testing.T, c *KeyChain, v uint32) *keyringKey {
	t.Helper()
	k, err := c.Lookup(v)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestCodecEnvelopeSelection(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	chain, _, _ := EnsureOwnerKey(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB)
	legacy := xorSealer{"pa"}
	cf1, _ := legacy.Seal([]byte("legacy"))
	tests := []struct {
		name    string
		codec   Codec
		input   []byte
		want    string
		wantErr error
	}{
		{name: "unshared reads cf1", codec: Codec{Binding: w.ownerB, Legacy: legacy}, input: cf1, want: "legacy"},
		{name: "shared refuses cf1", codec: Codec{Binding: w.ownerB, Chain: chain, Shared: true, Legacy: legacy}, input: cf1, wantErr: ErrDowngrade},
		{name: "owner grace reads cf1", codec: Codec{Binding: w.ownerB, Chain: chain, Shared: true, AllowLegacy: true, Legacy: legacy}, input: cf1, want: "legacy"},
		{name: "unshared without keys refuses cf2", codec: Codec{Binding: w.ownerB, Legacy: legacy}, input: mustSeal(t, chain, w.ownerB), wantErr: ErrNotShared},
		{name: "unshared discovers sharing on cf2", codec: Codec{Binding: w.ownerB, Legacy: legacy, Refresh: func() (*KeyChain, error) { return chain, nil }}, input: mustSeal(t, chain, w.ownerB), want: "shared"},
		{name: "wrong workspace scope fails", codec: Codec{Binding: withWorkspace(w.ownerB, "other"), Chain: chain, Shared: true}, input: mustSeal(t, chain, w.ownerB), wantErr: sharing.ErrAuthenticationFailed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.codec
			got, err := c.Open(tc.input, sharing.PurposeBatch, sharing.PurposeSnapshot)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil || string(got) != tc.want {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
	// A shared workspace with no key never falls back to cf1 on write.
	if _, err := (&Codec{Binding: w.ownerB, Chain: NewKeyChain(), Shared: true, Legacy: legacy}).Seal(sharing.PurposeBatch, []byte("x")); !errors.Is(err, ErrNotShared) {
		t.Fatalf("seal without key err = %v", err)
	}
}

func mustSeal(t *testing.T, c *KeyChain, b Binding) []byte {
	t.Helper()
	out, err := (&Codec{Binding: b, Chain: c, Shared: true}).Seal(sharing.PurposeBatch, []byte("shared"))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func withWorkspace(b Binding, ws string) Binding { b.WorkspaceID = ws; return b }

func TestLocalStateRoundTripAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s := &LocalState{}
	s.SetMark(WorkspaceMark{Binding: Binding{LocalID: "sh-1", OwnerUserID: "alice", SelfUserID: "bob", WorkspaceID: "default"}, Fresh: true})
	_ = s.PutInvite(PendingInvite{TokenHash: "a", WorkspaceID: "default", CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	_ = s.PutInvite(PendingInvite{TokenHash: "b", WorkspaceID: "default", CreatedAt: now, ExpiresAt: now.Add(-time.Minute)})
	_ = s.PinsFor("default").PinMembers(context.Background(), map[string]sharing.PublicKeys{"bob": {SignPublic: []byte{1}, KEMPublic: []byte{2}}})
	raw, err := s.Encode()
	if err != nil {
		t.Fatal(err)
	}
	back, err := DecodeLocalState(raw)
	if err != nil {
		t.Fatal(err)
	}
	if id, ok := back.MemberLocalID("alice", "default"); !ok || id != "sh-1" {
		t.Fatalf("member local id = %q %v", id, ok)
	}
	if got := back.InvitesFor("default", now); len(got) != 1 || got[0].TokenHash != "a" {
		t.Fatalf("invites = %+v", got)
	}
	if _, ok := back.PinnedMember("default", "bob"); !ok {
		t.Fatal("pin lost")
	}
	if _, err := DecodeLocalState("{"); err == nil {
		t.Fatal("corrupt state accepted")
	}
}

func TestTokenHashMatchesServerConvention(t *testing.T) {
	if got := TokenHash("  abc \n"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("hash = %s", got)
	}
}

func TestBindingValidation(t *testing.T) {
	member := Binding{ServerID: "s", OwnerUserID: "alice", WorkspaceID: "w", SelfUserID: "bob", LocalID: "l"}
	if !errors.Is(member.Validate(), ErrNoPinnedOwnerKey) {
		t.Fatal("member without pin accepted")
	}
	if (Binding{}).Validate() == nil {
		t.Fatal("empty binding accepted")
	}
	if member.RequestOwner() != "alice" {
		t.Fatal("member must address the owner")
	}
	owner := Binding{ServerID: "s", OwnerUserID: "alice", WorkspaceID: "w", SelfUserID: "alice", LocalID: "w"}
	if owner.Validate() != nil || owner.RequestOwner() != "" {
		t.Fatal("owner binding")
	}
}

type keyringKey = keyring.WorkspaceKey

func removeReq(member string) backendrpc.RemoveMemberRequest {
	return backendrpc.RemoveMemberRequest{Workspace: "default", MemberUserID: member}
}

func TestJoinLinkCarriesServerOnlyWhenDifferent(t *testing.T) {
	tests := []struct {
		name, origin, server, wantPrefix, wantServer string
	}{
		{"same origin", "https://cash.example", "https://cash.example/", "https://cash.example/join#", ""},
		{"separate server", "http://127.0.0.1:8099", "http://127.0.0.1:9000", "http://127.0.0.1:8099/join?server=http%3A%2F%2F127.0.0.1%3A9000#", "http://127.0.0.1:9000"},
		{"no server", "https://cash.example", "", "https://cash.example/join#", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			link := JoinLink(tc.origin, tc.server, "tok", "sec")
			if !strings.HasPrefix(link, tc.wantPrefix) || !strings.HasSuffix(link, "#tok.sec") {
				t.Fatalf("link = %s", link)
			}
			q := ""
			if i := strings.Index(link, "?"); i >= 0 {
				q = link[i+1 : strings.Index(link, "#")]
			}
			if got := JoinServer(q); got != tc.wantServer {
				t.Fatalf("server = %q, want %q", got, tc.wantServer)
			}
		})
	}
	if JoinServer("server=javascript:alert(1)") != "" {
		t.Fatal("non-http server accepted")
	}
}
