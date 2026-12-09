// SPDX-License-Identifier: MIT

package sharedws

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
	"github.com/monstercameron/CashFlux/internal/sharing"
	"github.com/monstercameron/CashFlux/internal/store"
)

func testKeys(t *testing.T) sharing.PublicKeys {
	t.Helper()
	k, err := sharing.GenerateAccountKeys()
	if err != nil {
		t.Fatal(err)
	}
	return k.Public()
}

// Pins live in the sealed bundle and survive a round trip; a bundle written
// before pins existed (format v1) still opens, with no pins.
func TestBundlePinsRoundTripAndLegacyBundle(t *testing.T) {
	id := Identity{ServerID: testServer, UserID: "alice"}
	keys, _ := sharing.GenerateAccountKeys()
	private := keys.MarshalPrivate()
	member, owner := testKeys(t), testKeys(t)
	var pins AccountPins
	pins.PinMember("ws", "bob", member)
	pins.PinOwner("carol", owner)
	pins.RecordMigration("ws", 7)

	tests := []struct {
		name     string
		plain    func() []byte
		wantPins bool
		wantErr  error
	}{
		{name: "v2 with pins", plain: func() []byte { b, _ := BindBundle(id, private, pins); return b }, wantPins: true},
		{name: "v1 without pins", plain: func() []byte { return joinLP([]byte(bundleLabelV1), []byte(id.ServerID), []byte(id.UserID), private) }},
		{name: "unknown label", plain: func() []byte { return joinLP([]byte("cfshare/other"), []byte(id.ServerID), []byte(id.UserID), private) }, wantErr: ErrBundleMismatch},
		{name: "v2 bound to another user", plain: func() []byte {
			b, _ := BindBundle(Identity{ServerID: testServer, UserID: "mallory"}, private, pins)
			return b
		}, wantErr: ErrBundleMismatch},
		{name: "corrupted pins", plain: func() []byte {
			return joinLP([]byte(bundleLabelV2), []byte(id.ServerID), []byte(id.UserID), private, []byte("{not json"))
		}, wantErr: ErrBundleMismatch},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotPrivate, gotPins, err := UnbindBundle(id, tc.plain())
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil || !bytes.Equal(gotPrivate, private) {
				t.Fatalf("unbind: %v", err)
			}
			if tc.wantPins != !gotPins.Empty() {
				t.Fatalf("pins = %+v, want present=%v", gotPins, tc.wantPins)
			}
			if tc.wantPins {
				if k, ok := gotPins.Member("ws", "bob"); !ok || !samePublic(k, member) {
					t.Fatal("member pin lost")
				}
				if seq, ok := gotPins.Migration("ws"); !ok || seq != 7 {
					t.Fatal("migration lost")
				}
			}
		})
	}
}

// A second device of the owner gets the pins from the server bundle; a pin
// update merges what another device published meanwhile and skips no-ops.
func TestUpdateAccountPinsSharesAcrossDevicesAndSkipsNoOps(t *testing.T) {
	ctx := context.Background()
	s := newFakeServer("alice")
	id := Identity{ServerID: testServer, UserID: "alice"}
	box := xorSealer{"pa"}
	deviceA := mustAccount(t, s.as("alice"), "alice", "pa")
	deviceB, err := LoadOrCreateAccount(ctx, s.as("alice"), id, box, CachedAccount{})
	if err != nil {
		t.Fatal(err)
	}
	bob, carol := testKeys(t), testKeys(t)
	if err := UpdateAccountPins(ctx, s.as("alice"), id, deviceA, box, func(p *AccountPins) bool { return p.PinMember("ws", "bob", bob) }); err != nil {
		t.Fatal(err)
	}
	// Device B still holds an older row version and no pins; its update must
	// keep bob.
	if err := UpdateAccountPins(ctx, s.as("alice"), id, deviceB, box, func(p *AccountPins) bool { return p.PinMember("ws", "carol", carol) }); err != nil {
		t.Fatal(err)
	}
	fresh, err := LoadOrCreateAccount(ctx, s.as("alice"), id, box, CachedAccount{})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]sharing.PublicKeys{"bob": bob, "carol": carol} {
		if got, ok := fresh.Pins.Member("ws", name); !ok || !samePublic(got, want) {
			t.Fatalf("third device lacks %s's pin", name)
		}
	}
	before := s.accounts["alice"].Version
	if err := UpdateAccountPins(ctx, s.as("alice"), id, fresh, box, func(p *AccountPins) bool { return p.PinMember("ws", "bob", bob) }); err != nil {
		t.Fatal(err)
	}
	if s.accounts["alice"].Version != before {
		t.Fatal("a no-op pin update wrote a new bundle version")
	}
	// A passcode change keeps the pins.
	if err := ResealAccount(ctx, s.as("alice"), id, fresh, xorSealer{"new"}); err != nil {
		t.Fatal(err)
	}
	again, err := LoadOrCreateAccount(ctx, s.as("alice"), id, xorSealer{"new"}, CachedAccount{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := again.Pins.Member("ws", "carol"); !ok {
		t.Fatal("re-sealing dropped the pins")
	}
	if err := UpdateAccountPins(ctx, s.as("alice"), id, again, nil, nil); !errors.Is(err, ErrNoPasscode) {
		t.Fatalf("update without passcode err = %v", err)
	}
}

// Pins recorded on a device before they were kept in the bundle are
// published the first time that device loads the account.
func TestLegacyLocalPinsArePublishedOnLoad(t *testing.T) {
	ctx := context.Background()
	s := newFakeServer("alice")
	id := Identity{ServerID: testServer, UserID: "alice"}
	first := mustAccount(t, s.as("alice"), "alice", "pa")
	bob, owner := testKeys(t), testKeys(t)
	legacy := LocalState{AccountPrivate: first.Keys.MarshalPrivate(), AccountOwner: id}
	_ = legacy.PinsFor("ws").PinMembers(ctx, map[string]sharing.PublicKeys{"bob": bob})
	legacy.SetMark(WorkspaceMark{Binding: Binding{ServerID: testServer, OwnerUserID: "dave", WorkspaceID: "w", SelfUserID: "alice", LocalID: "sh-1", OwnerSign: owner.SignPublic}})
	if _, err := LoadOrCreateAccount(ctx, s.as("alice"), id, xorSealer{"pa"}, legacy.CachedAccount(id)); err != nil {
		t.Fatal(err)
	}
	other, err := LoadOrCreateAccount(ctx, s.as("alice"), id, xorSealer{"pa"}, CachedAccount{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := other.Pins.Member("ws", "bob"); !ok {
		t.Fatal("legacy member pin was not published")
	}
	if pin, ok := other.Pins.Owner("dave"); !ok || !bytes.Equal(pin.SignPublic, owner.SignPublic) {
		t.Fatal("legacy owner pin was not published")
	}
}

// M4 and the passcode cases: keys are generated only when the server has no
// row and this device holds no copy of this account's keys.
func TestLoadOrCreateAccountNeverRegeneratesOverKnownKeys(t *testing.T) {
	ctx := context.Background()
	id := Identity{ServerID: testServer, UserID: "alice"}
	tests := []struct {
		name      string
		prepare   func(s *fakeServer, first *Account) CachedAccount
		box       Sealer
		wantErr   error
		wantSame  bool // the published keys are the first device's
		wantFresh bool // new keys were generated
	}{
		{
			name: "row lost, local copy of this account is published again",
			prepare: func(s *fakeServer, first *Account) CachedAccount {
				delete(s.accounts, "alice")
				var pins AccountPins
				pins.PinMember("ws", "bob", testKeys(t))
				return CachedAccount{Owner: id, Private: first.Keys.MarshalPrivate(), Pins: pins}
			},
			box: xorSealer{"pa"}, wantSame: true,
		},
		{
			name: "row lost, local copy of another account is not published",
			prepare: func(s *fakeServer, first *Account) CachedAccount {
				delete(s.accounts, "alice")
				return CachedAccount{Owner: Identity{ServerID: testServer, UserID: "zed"}, Private: first.Keys.MarshalPrivate()}
			},
			box: xorSealer{"pa"}, wantFresh: true,
		},
		{
			name: "row lost, unreadable local copy fails",
			prepare: func(s *fakeServer, _ *Account) CachedAccount {
				delete(s.accounts, "alice")
				return CachedAccount{Owner: id, Private: []byte("garbage")}
			},
			box: xorSealer{"pa"}, wantErr: ErrBundleMismatch,
		},
		{
			name:    "wrong passcode, no local copy",
			prepare: func(*fakeServer, *Account) CachedAccount { return CachedAccount{} },
			box:     xorSealer{"wrong"}, wantErr: ErrBundleUnreadable,
		},
		{
			name: "corrupted bundle",
			prepare: func(s *fakeServer, _ *Account) CachedAccount {
				row := s.accounts["alice"]
				row.PrivateBundle = []byte("box:pa:garbage")
				s.accounts["alice"] = row
				return CachedAccount{}
			},
			box: xorSealer{"pa"}, wantErr: ErrBundleMismatch,
		},
		{
			name: "corrupted bundle with a mismatching local copy",
			prepare: func(s *fakeServer, _ *Account) CachedAccount {
				row := s.accounts["alice"]
				row.PrivateBundle = []byte("not even sealed")
				s.accounts["alice"] = row
				other, _ := sharing.GenerateAccountKeys()
				return CachedAccount{Owner: id, Private: other.MarshalPrivate()}
			},
			box: xorSealer{"pa"}, wantErr: ErrBundleMismatch,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newFakeServer("alice")
			first := mustAccount(t, s.as("alice"), "alice", "pa")
			cache := tc.prepare(s, first)
			rowBefore, hadRow := s.accounts["alice"]
			a, err := LoadOrCreateAccount(ctx, s.as("alice"), id, tc.box, cache)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if row, ok := s.accounts["alice"]; ok != hadRow || row.Version != rowBefore.Version {
					t.Fatal("a failed load changed the server row")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			same := samePublic(a.Keys.Public(), first.Keys.Public())
			if tc.wantSame && !same {
				t.Fatal("new keys were generated although this device holds the account's keys")
			}
			if tc.wantFresh && same {
				t.Fatal("another account's keys were published")
			}
			if tc.wantSame {
				if _, ok := a.Pins.Member("ws", "bob"); !ok {
					t.Fatal("republished account lost the local pins")
				}
			}
		})
	}
}

type failingPins struct{ err error }

func (f failingPins) PinMembers(context.Context, map[string]sharing.PublicKeys) error { return f.err }

// H2: a member is pinned before any key is sent; when pinning fails nothing
// is sent and the invite stays open for a retry.
func TestApprovePinsBeforeSendingKeys(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	chain, _, _ := EnsureOwnerKey(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB)
	inv := w.invite(t)
	w.join(t, "bob", w.guest, inv)
	putsBefore := w.s.putWraps
	if _, err := ApprovePending(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, chain, w.state, failingPins{errors.New("offline")}); err == nil {
		t.Fatal("approval succeeded without pinning")
	}
	if w.s.putWraps != putsBefore || len(w.s.wraps[wrapKey("alice", "default", "bob")]) != 0 {
		t.Fatal("a key was sent to an unpinned member")
	}
	if _, ok := w.state.Invite(inv.TokenHash); !ok {
		t.Fatal("the invite was forgotten although the member was not added")
	}
	if _, err := ApprovePending(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, chain, w.state, nil); err == nil {
		t.Fatal("approval without a pin store succeeded")
	}
	// The retry pins, then sends.
	approvals, err := ApprovePending(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, chain, w.state, w.state.PinsFor("default"))
	if err != nil || len(approvals) != 1 {
		t.Fatalf("retry: %v %+v", err, approvals)
	}
	if _, ok := w.state.PinnedMember("default", "bob"); !ok || len(w.s.wraps[wrapKey("alice", "default", "bob")]) == 0 {
		t.Fatal("retry did not pin and send")
	}
}

// H3: a second removal while the first rotation is unfinished, or after it
// stored the new key but before the device recorded that, still rotates
// past every removed member.
func TestSecondRemovalAlwaysRotates(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		// firstRotationStored runs the first rotation's key upload before the
		// second removal (the crash came after it).
		firstRotationStored bool
		wantVersion         uint32
	}{
		{name: "first rotation never ran", wantVersion: 2},
		{name: "first rotation stored, not recorded", firstRotationStored: true, wantVersion: 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.s.users["dave"] = "name-dave"
			carol := mustAccount(t, w.s.as("carol"), "carol", "pc")
			dave := mustAccount(t, w.s.as("dave"), "dave", "pd")
			chain, _, _ := EnsureOwnerKey(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB)
			w.join(t, "bob", w.guest, w.invite(t))
			carolB := w.join(t, "carol", carol, w.invite(t))
			daveB := w.join(t, "dave", dave, w.invite(t))
			if _, err := ApprovePending(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, chain, w.state, w.state.PinsFor("default")); err != nil {
				t.Fatal(err)
			}
			pins := func(_ context.Context, id string) (sharing.PublicKeys, bool, error) {
				k, ok := w.state.PinnedMember("default", id)
				return k, ok, nil
			}
			current := func() uint32 {
				c, err := LoadKeyChain(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB)
				if err != nil {
					t.Fatal(err)
				}
				return c.CurrentVersion()
			}
			var mark WorkspaceMark
			mark.Binding = w.ownerB
			mark.NoteRemoval("bob", current())
			if _, err := w.s.as("alice").RemoveMember(ctx, removeReq("bob")); err != nil {
				t.Fatal(err)
			}
			if tc.firstRotationStored {
				r, _ := mark.Rotation()
				if _, _, err := Rotate(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, r, pins); err != nil {
					t.Fatal(err)
				}
				// Crash: the mark still says rotation pending from 1.
			}
			mark.NoteRemoval("dave", current())
			if _, err := w.s.as("alice").RemoveMember(ctx, removeReq("dave")); err != nil {
				t.Fatal(err)
			}
			r, ok := mark.Rotation()
			if !ok {
				t.Fatal("no rotation pending")
			}
			_, res, err := Rotate(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, r, pins)
			if err != nil || res.AlreadyRotated || res.Version != tc.wantVersion {
				t.Fatalf("rotate = %+v, %v; want a new version %d", res, err, tc.wantVersion)
			}
			mark.FinishRotation(res.Version)
			if _, pending := mark.Rotation(); pending {
				t.Fatal("rotation still pending after it finished")
			}
			if c, err := OpenMemberKeys(ctx, w.s.as("carol"), carol.Keys, carolB); err != nil || c.CurrentVersion() != tc.wantVersion {
				t.Fatalf("remaining member did not get the new key: %v", err)
			}
			if _, err := OpenMemberKeys(ctx, w.s.as("dave"), dave.Keys, daveB); err == nil {
				t.Fatal("second removed member still reads keys")
			}
		})
	}
}

// Rotation never wraps to keys this account has not verified; once the
// member is confirmed, the catch-up sends them every key.
func TestRotationSkipsUnverifiedMembersUntilConfirmed(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	carol := mustAccount(t, w.s.as("carol"), "carol", "pc")
	chain, _, _ := EnsureOwnerKey(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB)
	w.join(t, "bob", w.guest, w.invite(t))
	carolB := w.join(t, "carol", carol, w.invite(t))
	if _, err := ApprovePending(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, chain, w.state, w.state.PinsFor("default")); err != nil {
		t.Fatal(err)
	}
	// This device knows only bob (carol was approved elsewhere).
	verified := map[string]bool{"bob": true}
	pins := func(_ context.Context, id string) (sharing.PublicKeys, bool, error) {
		if !verified[id] {
			return sharing.PublicKeys{}, false, nil
		}
		k, ok := w.state.PinnedMember("default", id)
		return k, ok, nil
	}
	next, res, err := Rotate(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, Rotation{From: 1}, pins)
	if err != nil || len(res.Unpinned) != 1 || res.Unpinned[0] != "carol" || len(res.Rewrapped) != 1 {
		t.Fatalf("rotate = %+v %v", res, err)
	}
	if _, ok := w.s.wraps[wrapKey("alice", "default", "carol")][2]; ok {
		t.Fatal("an unverified member received the new key")
	}
	sent, unverified, err := CatchUpWraps(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, next, pins)
	if err != nil || len(sent) != 0 || len(unverified) != 1 {
		t.Fatalf("catch-up before confirming = %v %v %v", sent, unverified, err)
	}
	verified["carol"] = true
	if sent, _, err = CatchUpWraps(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, next, pins); err != nil || len(sent) != 1 {
		t.Fatalf("catch-up after confirming = %v %v", sent, err)
	}
	if c, err := OpenMemberKeys(ctx, w.s.as("carol"), carol.Keys, carolB); err != nil || c.CurrentVersion() != 2 {
		t.Fatalf("confirmed member chain: %v", err)
	}
}

// H1, M3, M5: discovery fails closed, backs off, verifies before reporting
// shared, and skips only older unreadable versions.
func TestDiscoveryFailsClosedAndVerifies(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	t.Run("unshared needs no account keys", func(t *testing.T) {
		w := newWorld(t)
		locked := func(context.Context) (*sharing.AccountKeys, Binding, error) {
			t.Fatal("account keys requested for an unshared workspace")
			return nil, Binding{}, nil
		}
		if d, err := DiscoverOwner(ctx, w.s.as("alice"), "default", locked); err != nil || d.Shared {
			t.Fatalf("unshared = %+v %v", d, err)
		}
	})
	t.Run("errors", func(t *testing.T) {
		tests := []struct {
			name       string
			err        error
			wantShared bool
			wantErr    bool
		}{
			{name: "network error is unknown", err: errors.New("connection refused"), wantErr: true},
			{name: "rate limit is unknown", err: &rpcprotocol.Error{Code: "ResourceExhausted"}, wantErr: true},
			{name: "permission denied is unknown", err: &rpcprotocol.Error{Code: "PermissionDenied"}, wantErr: true},
			{name: "unimplemented is unshared", err: &rpcprotocol.Error{Code: "Unimplemented"}},
			{name: "not found is unshared", err: &rpcprotocol.Error{Code: "NotFound"}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				w := newWorld(t)
				w.s.failGetWraps = tc.err
				d, err := DiscoverOwner(ctx, w.s.as("alice"), "default", w.ownerKeys)
				if tc.wantErr != errors.Is(err, ErrSharingUnknown) {
					t.Fatalf("err = %v, want unknown=%v", err, tc.wantErr)
				}
				if d.Shared != tc.wantShared {
					t.Fatalf("shared = %v", d.Shared)
				}
			})
		}
	})
	t.Run("cache", func(t *testing.T) {
		calls := 0
		var result error
		discover := func(context.Context) (OwnerDiscovery, error) { calls++; return OwnerDiscovery{}, result }
		cache := &DiscoveryCache{Now: clock, UnsharedFor: 30 * time.Second, MaxBackoff: time.Minute}
		result = errors.New("offline")
		if _, err := cache.Resolve(ctx, "ws", discover); !errors.Is(err, ErrSharingUnknown) {
			t.Fatalf("first failure err = %v", err)
		}
		if _, err := cache.Resolve(ctx, "ws", discover); !errors.Is(err, ErrSharingUnknown) || calls != 1 {
			t.Fatalf("cached failure: err = %v calls = %d (must fail closed without asking again)", err, calls)
		}
		result = nil
		now = now.Add(3 * time.Second)
		if d, err := cache.Resolve(ctx, "ws", discover); err != nil || d.Shared || calls != 2 {
			t.Fatalf("after backoff: %v %v calls=%d", d, err, calls)
		}
		if _, err := cache.Resolve(ctx, "ws", discover); err != nil || calls != 2 {
			t.Fatalf("unshared verdict not reused: calls=%d", calls)
		}
		now = now.Add(31 * time.Second)
		if _, err := cache.Resolve(ctx, "ws", discover); err != nil || calls != 3 {
			t.Fatalf("unshared verdict not rechecked after it expired: calls=%d", calls)
		}
		cache.RecordServerWithoutSharing("old")
		now = now.Add(24 * time.Hour)
		if _, err := cache.Resolve(ctx, "old", discover); err != nil || calls != 3 {
			t.Fatalf("server without sharing asked again: calls=%d", calls)
		}
	})
	t.Run("verify", func(t *testing.T) {
		w := newWorld(t)
		chain, _, _ := EnsureOwnerKey(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB)
		if _, _, err := Rotate(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB, Rotation{From: chain.CurrentVersion()}, nil); err != nil {
			t.Fatal(err)
		}
		d, err := DiscoverOwner(ctx, w.s.as("alice"), "default", w.ownerKeys)
		if err != nil || !d.Shared || d.Chain.CurrentVersion() != 2 {
			t.Fatalf("discover shared = %+v %v", d, err)
		}
		// An older wrap that does not open is skipped.
		w.s.wraps[wrapKey("alice", "default", "alice")][1] = []byte("tampered")
		d, err = DiscoverOwner(ctx, w.s.as("alice"), "default", w.ownerKeys)
		if err != nil || !d.Shared || len(d.Skipped) != 1 || d.Skipped[0] != 1 {
			t.Fatalf("skip old = %+v %v", d, err)
		}
		// The newest one must open: otherwise nothing is reported shared and
		// nothing is recorded.
		w.s.wraps[wrapKey("alice", "default", "alice")][2] = []byte("tampered")
		locked := func(context.Context) (*sharing.AccountKeys, Binding, error) { return nil, Binding{}, ErrNoPasscode }
		if d, err = DiscoverOwner(ctx, w.s.as("alice"), "default", locked); !errors.Is(err, ErrSharingUnknown) || d.Shared {
			t.Fatalf("shared but keys unavailable = %+v %v", d, err)
		}
		if d, err = DiscoverOwner(ctx, w.s.as("alice"), "default", w.ownerKeys); !errors.Is(err, ErrSharingUnknown) || d.Shared {
			t.Fatalf("tampered newest = %+v %v", d, err)
		}
	})
}

// M6: cf1 is read only by an owner device in grace, and only up to the
// migration snapshot (or before the first cf2 payload seen).
func TestLegacyGraceIsBoundedBySequence(t *testing.T) {
	owner := Binding{ServerID: testServer, OwnerUserID: "alice", SelfUserID: "alice", WorkspaceID: "w", LocalID: "w"}
	member := Binding{ServerID: testServer, OwnerUserID: "alice", SelfUserID: "bob", WorkspaceID: "w", LocalID: "sh"}
	tests := []struct {
		name string
		mark WorkspaceMark
		seq  int64
		want bool
	}{
		{name: "discovered with migration seq, before it", mark: DiscoveredMark(owner, 10), seq: 9, want: true},
		{name: "discovered with migration seq, at it", mark: DiscoveredMark(owner, 10), seq: 10, want: true},
		{name: "replayed after migration", mark: DiscoveredMark(owner, 10), seq: 11, want: false},
		{name: "no grace", mark: WorkspaceMark{Binding: owner}, seq: 1, want: false},
		{name: "member never", mark: WorkspaceMark{Binding: member, LegacyGrace: true}, seq: 1, want: false},
		{name: "unbounded until a cf2 payload is seen", mark: DiscoveredMark(owner, 0), seq: 50, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.mark.LegacyAllowed(tc.seq); got != tc.want {
				t.Fatalf("LegacyAllowed(%d) = %v, want %v", tc.seq, got, tc.want)
			}
		})
	}
	m := DiscoveredMark(owner, 0)
	if m.Migrated {
		t.Fatal("a discovered workspace without a migration record counts as migrated")
	}
	if !m.NoteSharedSeq(20) || !m.LegacyAllowed(19) || m.LegacyAllowed(20) {
		t.Fatalf("first cf2 at 20 should bound grace to 19: %+v", m)
	}
	if !m.Migrated {
		t.Fatal("an owner device that saw a shared payload does not count as migrated")
	}
	if m.NoteSharedSeq(30) || m.LegacyMaxSeq != 19 {
		t.Fatal("a later cf2 payload loosened the bound")
	}
	if !DiscoveredMark(owner, 10).Migrated {
		t.Fatal("a recorded migration did not count as migrated")
	}
	early := DiscoveredMark(owner, 0)
	early.NoteSharedSeq(1)
	if early.LegacyGrace {
		t.Fatal("grace kept although the first payload is already shared")
	}
}

func TestAccountPinsMerge(t *testing.T) {
	a, b := testKeys(t), testKeys(t)
	tests := []struct {
		name        string
		base, other AccountPins
		wantChanged bool
		check       func(t *testing.T, p AccountPins)
	}{
		{name: "adds missing", other: pinsWith(func(p *AccountPins) { p.PinMember("w", "bob", a) }), wantChanged: true,
			check: func(t *testing.T, p AccountPins) {
				if _, ok := p.Member("w", "bob"); !ok {
					t.Fatal("missing pin")
				}
			}},
		{name: "keeps own on conflict", base: pinsWith(func(p *AccountPins) { p.PinMember("w", "bob", a) }), other: pinsWith(func(p *AccountPins) { p.PinMember("w", "bob", b) }),
			check: func(t *testing.T, p AccountPins) {
				if k, _ := p.Member("w", "bob"); !samePublic(k, a) {
					t.Fatal("merge replaced an existing pin")
				}
			}},
		{name: "completes a sign-only owner pin", base: pinsWith(func(p *AccountPins) { p.PinOwner("o", sharing.PublicKeys{SignPublic: a.SignPublic}) }),
			other: pinsWith(func(p *AccountPins) { p.PinOwner("o", a) }), wantChanged: true,
			check: func(t *testing.T, p AccountPins) {
				if pin, _ := p.Owner("o"); pin.Fingerprint() != a.Fingerprint() {
					t.Fatal("owner pin not completed")
				}
			}},
		{name: "first migration wins", base: pinsWith(func(p *AccountPins) { p.RecordMigration("w", 5) }), other: pinsWith(func(p *AccountPins) { p.RecordMigration("w", 9) }),
			check: func(t *testing.T, p AccountPins) {
				if seq, _ := p.Migration("w"); seq != 5 {
					t.Fatal("migration moved")
				}
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.base.Clone()
			if got := p.Merge(tc.other); got != tc.wantChanged {
				t.Fatalf("changed = %v", got)
			}
			tc.check(t, p)
		})
	}
}

func (w *world) ownerKeys(context.Context) (*sharing.AccountKeys, Binding, error) {
	return w.owner.Keys, w.ownerB, nil
}

func pinsWith(f func(*AccountPins)) AccountPins {
	var p AccountPins
	f(&p)
	return p
}

func TestHouseholdEdit(t *testing.T) {
	tests := []struct {
		name   string
		tables []string
		want   bool
	}{
		{name: "nothing", want: false},
		{name: "device state only", tables: []string{"settingskv", "appkv", "audit_log", "settings"}, want: false},
		{name: "a transaction", tables: []string{"appkv", "transactions"}, want: true},
		{name: "an account", tables: []string{"accounts"}, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var changes []store.RecordChange
			for _, table := range tc.tables {
				changes = append(changes, store.RecordChange{Table: table, ID: "x"})
			}
			if got := HouseholdEdit(changes); got != tc.want {
				t.Fatalf("HouseholdEdit(%v) = %v, want %v", tc.tables, got, tc.want)
			}
		})
	}
}

// M1: a join link's server must be a plain address that displays as what it
// is.
func TestJoinServerRefusesMisleadingAddresses(t *testing.T) {
	tests := []struct {
		query, want string
	}{
		{"server=https%3A%2F%2Fcash.example%2F", "https://cash.example"},
		{"server=https%3A%2F%2Fyours%40evil.example", ""},
		{"server=https%3A%2F%2Fa%3Ab%40evil.example", ""},
		{"server=ftp%3A%2F%2Fcash.example", ""},
		{"server=https%3A%2F%2F%3A443", ""},
		{"", ""},
	}
	for _, tc := range tests {
		if got := JoinServer(tc.query); got != tc.want {
			t.Errorf("JoinServer(%q) = %q, want %q", tc.query, got, tc.want)
		}
	}
}
