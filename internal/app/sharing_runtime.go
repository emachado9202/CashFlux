// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/browserstore"
	"github.com/monstercameron/CashFlux/internal/sharedws"
	"github.com/monstercameron/CashFlux/internal/sharing"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// Shared-workspace runtime: the in-memory account keys and key chains, and
// the device-local sharing state, which holds invite secrets, pinned keys
// and a copy of the account private keys. That state lives in one
// browserstore record that the at-rest catalogue encrypts.

// sharingStateKey is the encrypted browserstore record for sharing state.
const sharingStateKey = "cashflux:sharing:state"

var sharingRT = struct {
	mu       sync.Mutex
	identity sharedws.Identity
	account  *sharedws.Account
	chains   map[string]*sharedws.KeyChain
	// authors maps user ids to usernames for attribution.
	authors map[string]string
	// lastAuthor is the author of the newest change seen per local workspace.
	lastAuthor map[string]string
}{chains: map[string]*sharedws.KeyChain{}, authors: map[string]string{}, lastAuthor: map[string]string{}}

// sharingDiscovery remembers whether this account's own workspaces are
// shared by another of its devices. "Not shared" is asked again after a
// short while so this device notices a share made elsewhere before it writes
// much; a failed check keeps sync waiting (never writing cf1) and backs off.
var sharingDiscovery = &sharedws.DiscoveryCache{UnsharedFor: 30 * time.Second, MaxBackoff: 2 * time.Minute}

// sharingLog is the structured logger for sharing. It never logs secrets,
// tokens, links or key material.
func sharingLog() *slog.Logger { return slog.Default().With("area", "sharing") }

// loadSharingState reads the device's sharing state from the decrypted cache.
func loadSharingState() sharedws.LocalState {
	s, err := sharedws.DecodeLocalState(lsGet(sharingStateKey))
	if err != nil {
		sharingLog().Warn("sharing state unreadable; starting empty", "err", err)
		return sharedws.LocalState{}
	}
	return s
}

// updateSharingState applies fn to the stored state and durably saves it.
// It blocks on the IndexedDB commit, so it must run on a goroutine.
func updateSharingState(fn func(*sharedws.LocalState) error) error {
	sharingStateMu.Lock()
	defer sharingStateMu.Unlock()
	if browserstore.Locked() {
		return errors.New("sharing: unlock CashFlux first")
	}
	s := loadSharingState()
	if err := fn(&s); err != nil {
		return err
	}
	raw, err := s.Encode()
	if err != nil {
		return err
	}
	return awaitV2Write(sharingStateKey, raw)
}

var sharingStateMu sync.Mutex

// sharingMark returns the sharing mark for a local workspace id.
func sharingMark(localID string) (sharedws.WorkspaceMark, bool) {
	return loadSharingState().Mark(localID)
}

// memberBindingFor reports the member binding for a local workspace, when
// the workspace belongs to someone else.
func memberBindingFor(localID string) (sharedws.Binding, bool) {
	m, ok := sharingMark(localID)
	if !ok || m.Binding.IsOwner() {
		return sharedws.Binding{}, false
	}
	return m.Binding, true
}

// activeWorkspaceIsMemberShared reports whether the active workspace is one
// shared with this account by someone else. Such a workspace is v2-only:
// the v1 snapshot path must never touch it, because it would upload the
// household into this account's own storage.
func activeWorkspaceIsMemberShared() bool {
	_, ok := memberBindingFor(activeWorkspaceID())
	return ok
}

// sharingServerID returns the server's stable identity. Unlike
// currentDatasetServerID it never falls back to the URL: wraps and payloads
// bind this value, so it must be byte-identical on every device.
func sharingServerID() (string, error) {
	pr := uistate.LoadPrefs().Normalize()
	endpoint := normalizedDatasetServerURL(pr.ServerURL)
	if endpoint == "" {
		return "", errors.New("connect to your server first")
	}
	id := strings.TrimSpace(datasetServerIDForURL(pr.ServerURL))
	if id == "" || id == endpoint {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		stable, err := stableSessionServerID(ctx, endpoint)
		if err != nil {
			return "", fmt.Errorf("sharing needs the server's identity: %w", err)
		}
		id = stable
	}
	return id, nil
}

// sharingIdentity is the signed-in account on the configured server.
func sharingIdentity() (sharedws.Identity, error) {
	user := signedInUserID()
	if user == "" || !backendConnectionActive(uistate.LoadPrefs().Normalize()) {
		return sharedws.Identity{}, errors.New("sign in to your server first")
	}
	serverID, err := sharingServerID()
	if err != nil {
		return sharedws.Identity{}, err
	}
	return sharedws.Identity{ServerID: serverID, UserID: user}, nil
}

// passcodeSealer seals with the App Lock passcode cryptobox (cf1). It blocks
// on SubtleCrypto, so it runs on goroutines only.
type passcodeSealer struct{ passcode string }

func (p passcodeSealer) Seal(plain []byte) ([]byte, error) {
	return encryptDatasetSync(plain, p.passcode)
}

func (p passcodeSealer) Open(sealed []byte) ([]byte, error) {
	return decryptEnvelopeSync(sealed, p.passcode)
}

// currentPasscodeSealer returns the sealer for the session passcode, or nil
// when the passcode is unknown (for example after a recovery-code unlock).
func currentPasscodeSealer() sharedws.Sealer {
	if activePasscode == "" {
		return nil
	}
	return passcodeSealer{passcode: activePasscode}
}

// ensureSharingAccount loads (or creates and publishes) this account's
// sharing keys and keeps them in memory for the session.
// sharingAccountMu serialises loading or creating this account's keys.
var sharingAccountMu sync.Mutex

func ensureSharingAccount(ctx context.Context) (*sharedws.Account, sharedws.Identity, error) {
	id, err := sharingIdentity()
	if err != nil {
		return nil, sharedws.Identity{}, err
	}
	sharingRT.mu.Lock()
	if sharingRT.account != nil && sharingRT.identity == id && !sharingRT.account.Keys.Destroyed() {
		a := sharingRT.account
		sharingRT.mu.Unlock()
		return a, id, nil
	}
	sharingRT.mu.Unlock()

	// One load-or-create at a time: concurrent callers (the card and the
	// background chores) wait and reuse the first result.
	sharingAccountMu.Lock()
	defer sharingAccountMu.Unlock()
	sharingRT.mu.Lock()
	if sharingRT.account != nil && sharingRT.identity == id && !sharingRT.account.Keys.Destroyed() {
		a := sharingRT.account
		sharingRT.mu.Unlock()
		return a, id, nil
	}
	sharingRT.mu.Unlock()
	cached := loadSharingState().CachedAccount(id)
	account, err := sharedws.LoadOrCreateAccount(ctx, sharingRPC{}, id, currentPasscodeSealer(), cached)
	if err != nil && account == nil {
		return nil, id, err
	}
	if err != nil {
		sharingLog().Warn("account keys loaded but not fully saved on the server", "err", err)
	}
	rememberSharingAccount(id, account)
	sharingRT.mu.Lock()
	if sharingRT.account != nil && sharingRT.account != account {
		sharingRT.account.Keys.Destroy()
	}
	sharingRT.account, sharingRT.identity = account, id
	sharingRT.mu.Unlock()
	return account, id, nil
}

// rememberSharingAccount keeps this device's encrypted copy of the account
// (keys and pins) in step with what was loaded or published.
func rememberSharingAccount(id sharedws.Identity, account *sharedws.Account) {
	if err := updateSharingState(func(s *sharedws.LocalState) error {
		s.RememberAccount(id, account)
		return nil
	}); err != nil {
		sharingLog().Warn("account keys could not be kept on this device", "err", err)
	}
}

// updateSharingPins changes the account's pins and publishes them in the
// passcode-sealed account bundle, so every device of the account trusts the
// same keys. It needs the passcode: without it nothing is pinned, and the
// caller must not act as if it were.
func updateSharingPins(ctx context.Context, change func(*sharedws.AccountPins) bool) error {
	account, id, err := ensureSharingAccount(ctx)
	if err != nil {
		return err
	}
	box := currentPasscodeSealer()
	if box == nil {
		return errors.New(uistate.T("share.needsPasscode"))
	}
	sharingAccountMu.Lock()
	err = sharedws.UpdateAccountPins(ctx, sharingRPC{}, id, account, box, change)
	sharingAccountMu.Unlock()
	if err != nil {
		return err
	}
	rememberSharingAccount(id, account)
	return nil
}

// reloadSharingPins takes the pins another device of the account published
// since this one loaded them. It never writes to the server.
func reloadSharingPins(ctx context.Context) {
	account, id, err := ensureSharingAccount(ctx)
	if err != nil {
		return
	}
	sharingAccountMu.Lock()
	err = sharedws.ReloadAccountPins(ctx, sharingRPC{}, id, account, currentPasscodeSealer())
	sharingAccountMu.Unlock()
	if err != nil {
		sharingLog().Warn("could not refresh pinned keys", "err", err)
		return
	}
	rememberSharingAccount(id, account)
}

// sharingPins returns a copy of the account's pins as loaded this session.
func sharingPins() sharedws.AccountPins {
	sharingAccountMu.Lock()
	defer sharingAccountMu.Unlock()
	sharingRT.mu.Lock()
	defer sharingRT.mu.Unlock()
	if sharingRT.account == nil {
		return sharedws.AccountPins{}
	}
	return sharingRT.account.Pins.Clone()
}

// resealSharingAccount re-encrypts the published bundle under a new
// passcode. The device keeps its own copy, so a failure here is retried on
// the next unlock by LoadOrCreateAccount's local-copy recovery.
func resealSharingAccount(passcode string) {
	if passcode == "" {
		return
	}
	go func() {
		sharingRT.mu.Lock()
		account, id := sharingRT.account, sharingRT.identity
		sharingRT.mu.Unlock()
		if account == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := sharedws.ResealAccount(ctx, sharingRPC{}, id, account, passcodeSealer{passcode: passcode}); err != nil {
			sharingLog().Warn("account keys were not re-sealed after the passcode change; will retry", "err", err)
		}
	}()
}

// forgetSharingSession drops in-memory keys (on lock or sign-out).
func forgetSharingSession() {
	sharingRT.mu.Lock()
	defer sharingRT.mu.Unlock()
	if sharingRT.account != nil {
		sharingRT.account.Keys.Destroy()
	}
	sharingRT.account = nil
	for k, c := range sharingRT.chains {
		c.Destroy()
		delete(sharingRT.chains, k)
	}
	sharingDiscovery.Reset()
	forgetSharingCodecs()
	sharingCatchUpDone.Store(false)
}

// cachedChain returns the in-memory key chain for a local workspace.
func cachedChain(localID string) *sharedws.KeyChain {
	sharingRT.mu.Lock()
	defer sharingRT.mu.Unlock()
	return sharingRT.chains[localID]
}

func storeChain(localID string, chain *sharedws.KeyChain) {
	sharingRT.mu.Lock()
	if old := sharingRT.chains[localID]; old != nil && old != chain {
		old.Destroy()
	}
	sharingRT.chains[localID] = chain
	sharingRT.mu.Unlock()
	forgetSharingCodec(localID)
}

// loadChain (re)loads the key chain for a shared workspace from its wraps.
func loadChain(ctx context.Context, mark sharedws.WorkspaceMark) (*sharedws.KeyChain, error) {
	account, _, err := ensureSharingAccount(ctx)
	if err != nil {
		return nil, err
	}
	chain, skipped, err := sharedws.LoadKeyChainSkippingOld(ctx, sharingRPC{}, account.Keys, mark.Binding)
	if err != nil {
		return nil, err
	}
	if len(skipped) > 0 {
		sharingLog().Warn("older workspace key versions could not be opened; older data sealed with them stays unreadable here", "workspace", mark.Binding.LocalID, "versions", len(skipped))
	}
	if chain.Len() == 0 {
		chain.Destroy()
		if mark.Binding.IsOwner() {
			return nil, sharedws.ErrNotShared
		}
		return nil, sharedws.ErrAwaitingApproval
	}
	storeChain(mark.Binding.LocalID, chain)
	return chain, nil
}

// ownerBinding returns the owner binding for one of this account's own
// workspaces.
func ownerBinding(id sharedws.Identity, workspaceID string) sharedws.Binding {
	return sharedws.Binding{ServerID: id.ServerID, OwnerUserID: id.UserID, WorkspaceID: workspaceID, SelfUserID: id.UserID, LocalID: workspaceID}
}

// discoverOwnerSharing asks whether another device of this account has
// shared one of its workspaces. It verifies the key wraps before recording
// anything, and it fails closed: when the answer is unknown it returns an
// error wrapping sharedws.ErrSharingUnknown, never "not shared", so sync
// waits instead of writing a passcode envelope into a shared workspace.
// Answers are cached (see sharingDiscovery). A newly discovered workspace
// gets a mark with LegacyGrace, bounded by the migration snapshot that the
// account's sealed bundle records, so this device can still read the
// passcode-sealed history it has not caught up on.
func discoverOwnerSharing(ctx context.Context, localID string) (sharedws.WorkspaceMark, bool, error) {
	if m, ok := sharingMark(localID); ok {
		return m, true, nil
	}
	var b sharedws.Binding
	owner := func(ctx context.Context) (*sharing.AccountKeys, sharedws.Binding, error) {
		account, id, err := ensureSharingAccount(ctx)
		if err != nil {
			return nil, sharedws.Binding{}, err
		}
		b = ownerBinding(id, localID)
		return account.Keys, b, nil
	}
	d, err := sharingDiscovery.Resolve(ctx, localID, func(ctx context.Context) (sharedws.OwnerDiscovery, error) {
		return sharedws.DiscoverOwner(ctx, sharingRPC{}, localID, owner)
	})
	if err != nil {
		return sharedws.WorkspaceMark{}, false, err
	}
	if !d.Shared {
		return sharedws.WorkspaceMark{}, false, nil
	}
	if len(d.Skipped) > 0 {
		sharingLog().Warn("older workspace key versions could not be opened", "workspace", localID, "versions", len(d.Skipped))
	}
	reloadSharingPins(ctx)
	seq, _ := sharingPins().Migration(localID)
	mark := sharedws.DiscoveredMark(b, seq)
	if err := updateSharingState(func(s *sharedws.LocalState) error {
		if existing, ok := s.Mark(localID); ok {
			mark = existing
			return nil
		}
		s.SetMark(mark)
		return nil
	}); err != nil {
		d.Chain.Destroy()
		return sharedws.WorkspaceMark{}, false, err
	}
	storeChain(localID, d.Chain)
	sharingLog().Info("workspace is shared by another device of this account", "workspace", localID, "migrated", mark.Migrated)
	return mark, true, nil
}

// noteChangeAuthors records who wrote the newest changes in a workspace and
// remembers usernames for attribution.
func noteChangeAuthors(localID string, changes []backendrpc.BlobChange) {
	if len(changes) == 0 {
		return
	}
	last := changes[len(changes)-1].AuthorUserID
	if last == "" {
		return
	}
	sharingRT.mu.Lock()
	sharingRT.lastAuthor[localID] = last
	sharingRT.mu.Unlock()
}

// rememberUsernames caches member usernames for attribution.
func rememberUsernames(members []backendrpc.WorkspaceMember) {
	sharingRT.mu.Lock()
	defer sharingRT.mu.Unlock()
	for _, m := range members {
		if m.UserID != "" && m.Username != "" {
			sharingRT.authors[m.UserID] = m.Username
		}
	}
}

// lastChangeAuthor returns the username (or id) of the newest change's
// author in a local workspace, if known.
// sharingAuthorName is a member's username, or "" when it is not known.
func sharingAuthorName(userID string) string {
	sharingRT.mu.Lock()
	defer sharingRT.mu.Unlock()
	return sharingRT.authors[userID]
}

func lastChangeAuthor(localID string) string {
	sharingRT.mu.Lock()
	defer sharingRT.mu.Unlock()
	id := sharingRT.lastAuthor[localID]
	if id == "" {
		return ""
	}
	if name := sharingRT.authors[id]; name != "" {
		return name
	}
	return id
}

// publicKeysOf converts the wire keys to sharing.PublicKeys.
func publicKeysOf(sign, kem []byte) sharing.PublicKeys {
	return sharing.PublicKeys{SignPublic: sign, KEMPublic: kem}
}

// persistentSharingStore implements sharedws.InviteStore and MemberPins over
// the encrypted sharing state, committing every change durably before the
// orchestration moves on (an invite secret is saved before the server
// learns of the invite).
type persistentSharingStore struct{ workspaceID string }

func (persistentSharingStore) PutInvite(p sharedws.PendingInvite) error {
	return updateSharingState(func(s *sharedws.LocalState) error { return s.PutInvite(p) })
}

func (persistentSharingStore) Invite(tokenHash string) (sharedws.PendingInvite, bool) {
	s := loadSharingState()
	return s.Invite(tokenHash)
}

func (persistentSharingStore) DeleteInvite(tokenHash string) error {
	return updateSharingState(func(s *sharedws.LocalState) error { return s.DeleteInvite(tokenHash) })
}

// PinMembers publishes the verified member keys in the account's sealed
// bundle before any key is sent to them.
func (p persistentSharingStore) PinMembers(ctx context.Context, members map[string]sharing.PublicKeys) error {
	return updateSharingPins(ctx, func(pins *sharedws.AccountPins) bool {
		changed := false
		for id, keys := range members {
			if pins.PinMember(p.workspaceID, id, keys) {
				changed = true
			}
		}
		return changed
	})
}
