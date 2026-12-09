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
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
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
	// checked remembers owner workspaces already asked whether they are
	// shared this session, so an unshared workspace costs one call.
	checked map[string]bool
	// authors maps user ids to usernames for attribution.
	authors map[string]string
	// lastAuthor is the author of the newest change seen per local workspace.
	lastAuthor map[string]string
}{chains: map[string]*sharedws.KeyChain{}, checked: map[string]bool{}, authors: map[string]string{}, lastAuthor: map[string]string{}}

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
	cached := loadSharingState().AccountPrivate
	account, err := sharedws.LoadOrCreateAccount(ctx, sharingRPC{}, id, currentPasscodeSealer(), cached)
	if err != nil && account == nil {
		return nil, id, err
	}
	if err != nil {
		sharingLog().Warn("account keys loaded but not re-sealed", "err", err)
	}
	private := account.Keys.MarshalPrivate()
	if saveErr := updateSharingState(func(s *sharedws.LocalState) error {
		s.AccountPrivate = private
		return nil
	}); saveErr != nil {
		sharingLog().Warn("account keys could not be kept on this device", "err", saveErr)
	}
	sharingRT.mu.Lock()
	if sharingRT.account != nil && sharingRT.account != account {
		sharingRT.account.Keys.Destroy()
	}
	sharingRT.account, sharingRT.identity = account, id
	sharingRT.mu.Unlock()
	return account, id, nil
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
	sharingRT.checked = map[string]bool{}
}

// cachedChain returns the in-memory key chain for a local workspace.
func cachedChain(localID string) *sharedws.KeyChain {
	sharingRT.mu.Lock()
	defer sharingRT.mu.Unlock()
	return sharingRT.chains[localID]
}

func storeChain(localID string, chain *sharedws.KeyChain) {
	sharingRT.mu.Lock()
	defer sharingRT.mu.Unlock()
	if old := sharingRT.chains[localID]; old != nil && old != chain {
		old.Destroy()
	}
	sharingRT.chains[localID] = chain
}

// loadChain (re)loads the key chain for a shared workspace from its wraps.
func loadChain(ctx context.Context, mark sharedws.WorkspaceMark) (*sharedws.KeyChain, error) {
	account, _, err := ensureSharingAccount(ctx)
	if err != nil {
		return nil, err
	}
	chain, err := sharedws.LoadKeyChain(ctx, sharingRPC{}, account.Keys, mark.Binding)
	if err != nil {
		return nil, err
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

// discoverOwnerSharing asks, once per session, whether another device of
// this account has shared one of its workspaces. A newly discovered shared
// workspace gets a mark with LegacyGrace so this device can still read the
// passcode-sealed history it has not caught up on.
func discoverOwnerSharing(ctx context.Context, localID string) (sharedws.WorkspaceMark, bool, error) {
	if m, ok := sharingMark(localID); ok {
		return m, true, nil
	}
	sharingRT.mu.Lock()
	done := sharingRT.checked[localID]
	sharingRT.mu.Unlock()
	if done {
		return sharedws.WorkspaceMark{}, false, nil
	}
	resp, err := sharingRPC{}.GetMyKeyWraps(ctx, backendrpc.GetMyKeyWrapsRequest{Workspace: localID})
	if err != nil {
		if rpcprotocol.IsCode(err, "Unimplemented") || rpcprotocol.IsCode(err, "NotFound") {
			markChecked(localID)
			return sharedws.WorkspaceMark{}, false, nil
		}
		return sharedws.WorkspaceMark{}, false, err
	}
	if len(resp.Wraps) == 0 {
		markChecked(localID)
		return sharedws.WorkspaceMark{}, false, nil
	}
	id, err := sharingIdentity()
	if err != nil {
		return sharedws.WorkspaceMark{}, false, err
	}
	mark := sharedws.WorkspaceMark{Binding: ownerBinding(id, localID), LegacyGrace: true}
	if err := updateSharingState(func(s *sharedws.LocalState) error {
		if existing, ok := s.Mark(localID); ok {
			mark = existing
			return nil
		}
		s.SetMark(mark)
		return nil
	}); err != nil {
		return sharedws.WorkspaceMark{}, false, err
	}
	sharingLog().Info("workspace is shared by another device of this account", "workspace", localID)
	return mark, true, nil
}

func markChecked(localID string) {
	sharingRT.mu.Lock()
	sharingRT.checked[localID] = true
	sharingRT.mu.Unlock()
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

func (p persistentSharingStore) PinMember(memberID string, keys sharing.PublicKeys) error {
	return updateSharingState(func(s *sharedws.LocalState) error { return s.PinsFor(p.workspaceID).PinMember(memberID, keys) })
}
