// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"syscall/js"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/browserstore"
	"github.com/monstercameron/CashFlux/internal/id"
	"github.com/monstercameron/CashFlux/internal/sharedws"
	"github.com/monstercameron/CashFlux/internal/sharing"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/uistate"
	"github.com/monstercameron/CashFlux/internal/workspace"
)

// Invitee side of an invitation. The pending join (token, secret, pinned
// owner keys) is kept encrypted in browserstore so it survives the reloads
// that signing in and setting a passcode cause. The secret is never sent to
// a server, never logged, and is removed from the address bar on arrival.

// sharingJoinKey is the encrypted record for the invitation in progress.
const sharingJoinKey = "cashflux:sharing:join"

// heldJoin keeps an invitation taken from the address bar whose encrypted
// save failed: the link is already gone from the address bar, so it stays in
// memory for this page and is saved again on the next try.
var heldJoin struct {
	sync.Mutex
	join *sharedws.PendingJoin
}

// loadPendingJoin returns the invitation in progress, if any.
func loadPendingJoin() (sharedws.PendingJoin, bool) {
	heldJoin.Lock()
	if heldJoin.join != nil {
		p := *heldJoin.join
		heldJoin.Unlock()
		return p, true
	}
	heldJoin.Unlock()
	raw := lsGet(sharingJoinKey)
	if strings.TrimSpace(raw) == "" {
		return sharedws.PendingJoin{}, false
	}
	var p sharedws.PendingJoin
	if err := json.Unmarshal([]byte(raw), &p); err != nil || p.Token == "" || p.Secret == "" {
		return sharedws.PendingJoin{}, false
	}
	return p, true
}

// savePendingJoin durably stores the invitation (goroutine only). When the
// save fails the invitation is held in memory so it is not lost.
func savePendingJoin(p sharedws.PendingJoin) error {
	raw, err := json.Marshal(p)
	if err == nil {
		err = awaitV2Write(sharingJoinKey, string(raw))
	}
	heldJoin.Lock()
	defer heldJoin.Unlock()
	if err != nil {
		held := p
		heldJoin.join = &held
		return err
	}
	heldJoin.join = nil
	return nil
}

// clearPendingJoin forgets the invitation (goroutine only).
func clearPendingJoin() error {
	heldJoin.Lock()
	heldJoin.join = nil
	heldJoin.Unlock()
	return awaitV2Remove(sharingJoinKey)
}

// captureJoinFragment reads an invite from the address bar, stores it and
// strips it from the URL. It reports whether a new invite was captured.
// It must run on a goroutine (it waits for the encrypted write).
func captureJoinFragment() (bool, error) {
	loc := js.Global().Get("location")
	hash := loc.Get("hash").String()
	if strings.TrimPrefix(hash, "#") == "" {
		return false, nil
	}
	search := loc.Get("search").String()
	// Remove the secret from the address bar and history before anything
	// else, whatever happens next.
	js.Global().Get("history").Call("replaceState", nil, "", loc.Get("pathname").String())
	token, secret, err := sharing.ParseInviteFragment(hash)
	if err != nil {
		return false, errors.New(uistate.T("join.linkBroken"))
	}
	server := sharedws.JoinServer(search)
	if server == "" {
		server = normalizedBackendEndpoint(uistate.LoadPrefs().Normalize().ServerURL)
	}
	if server == "" {
		server = appOrigin()
	}
	if err := savePendingJoin(sharedws.PendingJoin{Token: token, Secret: secret, ServerURL: server, CreatedAt: time.Now().UTC()}); err != nil {
		sharingLog().Warn("invite could not be saved on this device yet; keeping it for this page", "err", err)
		return false, errors.New(uistate.T("join.saveFailed"))
	}
	return true, nil
}

// joinPhase is what the join page shows.
type joinPhase string

const (
	joinNone      joinPhase = "none"
	joinChecking  joinPhase = "checking"
	joinBad       joinPhase = "bad"
	joinGone      joinPhase = "gone"
	joinAccount   joinPhase = "account"
	joinPasscode  joinPhase = "passcode"
	joinConnect   joinPhase = "connect"
	joinAccepting joinPhase = "accepting"
	joinWaiting   joinPhase = "waiting"
	joinOwnInvite joinPhase = "own"
	// joinOtherServer asks before switching a connected browser to the
	// invite's server.
	joinOtherServer joinPhase = "otherServer"
	joinDone        joinPhase = "done"
	joinFailed      joinPhase = "failed"
)

// joinState is the outcome of one step of the join flow.
type joinState struct {
	Phase   joinPhase
	Pending sharedws.PendingJoin
	Message string
}

// advanceJoin runs every join step that can run now and reports where the
// flow stands. It is idempotent and called repeatedly by the join page.
func advanceJoin(ctx context.Context) joinState {
	if _, err := captureJoinFragment(); err != nil {
		if held, ok := loadPendingJoin(); ok {
			return joinState{Phase: joinFailed, Pending: held, Message: err.Error()}
		}
		return joinState{Phase: joinBad, Message: err.Error()}
	}
	p, ok := loadPendingJoin()
	if !ok {
		return joinState{Phase: joinNone}
	}
	heldJoin.Lock()
	held := heldJoin.join != nil
	heldJoin.Unlock()
	if held {
		if err := savePendingJoin(p); err != nil {
			return joinState{Phase: joinFailed, Pending: p, Message: uistate.T("join.saveFailed")}
		}
	}
	st := joinState{Pending: p}
	if !p.Verified {
		preview, err := sharedws.PreviewInvite(ctx, sharingRPC{serverURL: p.ServerURL}, p.Token, p.Secret)
		switch {
		case errors.Is(err, sharedws.ErrOwnerProofInvalid):
			sharingLog().Warn("invite failed verification; it may have been altered")
			_ = clearPendingJoin()
			return joinState{Phase: joinBad, Message: uistate.T("join.tampered")}
		case errors.Is(err, sharedws.ErrInviteUnavailable):
			_ = clearPendingJoin()
			return joinState{Phase: joinGone, Message: uistate.T("join.expired")}
		case err != nil:
			return joinState{Phase: joinFailed, Pending: p, Message: customSyncErrorMessage(err, uistate.T("join.lookupFailed"))}
		}
		p.ApplyPreview(preview)
		if err := savePendingJoin(p); err != nil {
			return joinState{Phase: joinFailed, Pending: p, Message: err.Error()}
		}
		st.Pending = p
	}
	pr := uistate.LoadPrefs().Normalize()
	sameServer := normalizedBackendEndpoint(pr.ServerURL) == normalizedBackendEndpoint(p.ServerURL)
	if !sameServer && uistate.Session(pr.ServerURL, pr.ServerToken).Present() && !p.ServerConfirmed {
		// This browser is signed in to another server. Joining would point
		// the whole app at the invite's server, so ask first.
		st.Phase = joinOtherServer
		return st
	}
	if !sameServer || !uistate.Session(pr.ServerURL, pr.ServerToken).Present() {
		st.Phase = joinAccount
		return st
	}
	if !datasetEncryptionActive() {
		st.Phase = joinPasscode
		return st
	}
	if !backendConnectionActive(pr) || signedInUserID() == "" {
		st.Phase = joinConnect
		return st
	}
	self := signedInUserID()
	if self == p.OwnerUserID {
		st.Phase = joinOwnInvite
		return st
	}
	account, ident, err := ensureSharingAccount(ctx)
	if err != nil {
		return joinState{Phase: joinFailed, Pending: p, Message: customSyncErrorMessage(err, uistate.T("join.keysFailed"))}
	}
	if !p.Accepted || p.AcceptedBy != self {
		if err := sharedws.AcceptOrResume(ctx, sharingRPC{}, account.Keys, self, &p); err != nil {
			return joinState{Phase: joinFailed, Pending: p, Message: customSyncErrorMessage(err, uistate.T("join.acceptFailed"))}
		}
		if err := savePendingJoin(p); err != nil {
			return joinState{Phase: joinFailed, Pending: p, Message: err.Error()}
		}
		st.Pending = p
	}
	pinJoinedOwner(ctx, p)
	state := loadSharingState()
	localID, bound := state.MemberLocalID(p.OwnerUserID, p.WorkspaceID)
	if !bound {
		localID = newSharedLocalID()
	}
	b := p.Binding(ident.ServerID, self, localID)
	chain, err := sharedws.OpenMemberKeys(ctx, sharingRPC{}, account.Keys, b)
	if sharedws.IsAwaiting(err) {
		st.Phase = joinWaiting
		return st
	}
	if err != nil {
		return joinState{Phase: joinFailed, Pending: p, Message: customSyncErrorMessage(err, uistate.T("join.keysFailed"))}
	}
	storeChain(localID, chain)
	if err := updateSharingState(func(s *sharedws.LocalState) error {
		m, ok := s.Mark(localID)
		if !ok {
			m = sharedws.WorkspaceMark{Fresh: true}
		}
		m.Binding = b
		// Joining again from a new invite restores access a removal ended.
		m.AccessEnded = false
		s.SetMark(m)
		return nil
	}); err != nil {
		return joinState{Phase: joinFailed, Pending: p, Message: err.Error()}
	}
	if err := clearPendingJoin(); err != nil {
		sharingLog().Warn("finished invite could not be cleared", "err", err)
	}
	sharingLog().Info("joined shared workspace", "workspace", localID)
	st.Phase = joinDone
	st.Pending = p
	openSharedLocalWorkspace(localID, uistate.T("join.workspaceName", ownerDisplayName(p.OwnerUsername, p.OwnerUserID)))
	return st
}

// confirmJoinServer records that the person agreed to switch this browser
// to the invite's server.
func confirmJoinServer() error {
	p, ok := loadPendingJoin()
	if !ok {
		return nil
	}
	p.ServerConfirmed = true
	return savePendingJoin(p)
}

// cancelJoin forgets the invitation in progress.
func cancelJoin() error { return clearPendingJoin() }

// pinJoinedOwner records the owner keys verified from the invite link in
// the account's sealed bundle, so this account's other devices trust the
// same owner without asking. Without the passcode it is recorded later: the
// workspace mark on this device carries the owner's signing key, and the
// next account load publishes it.
func pinJoinedOwner(ctx context.Context, p sharedws.PendingJoin) {
	keys := sharing.PublicKeys{SignPublic: p.OwnerSign, KEMPublic: p.OwnerKEM}
	if !p.Verified || len(p.OwnerSign) == 0 {
		return
	}
	if err := updateSharingPins(ctx, func(pins *sharedws.AccountPins) bool { return pins.PinOwner(p.OwnerUserID, keys) }); err != nil {
		sharingLog().Warn("owner keys not yet saved for this account's other devices; will retry", "err", err)
	}
}

func ownerDisplayName(username, userID string) string {
	if strings.TrimSpace(username) != "" {
		return username
	}
	return userID
}

// openSharedLocalWorkspace adds the local workspace for a shared workspace
// (empty, waiting for its first sync) when missing, and switches to it.
func openSharedLocalWorkspace(localID, name string) {
	r := loadRegistry()
	if r.Has(localID) {
		if r.ActiveID != localID {
			switchWorkspace(localID)
			return
		}
		// Already open: this is someone joining again after a removal ended
		// their access. Forget the "no longer shared" status and reload on the
		// household, so sync and live updates start again from boot.
		setSyncStatus(syncStatus{State: "syncing"})
		js.Global().Get("history").Call("replaceState", nil, "", uistate.RoutePath("/"))
		reloadPage()
		return
	}
	current := bundleCurrent()
	if current == nil {
		return
	}
	next := r.Add(localID, name).SetActive(localID).SetColor(localID, paletteColor(len(r.Workspaces)))
	data, err := sharedWorkspaceDataset()
	if err != nil {
		sharingLog().Warn("shared workspace could not be prepared", "err", err)
		return
	}
	suspendAutosave = true
	dataset := string(data)
	saveBlobThen(r.ActiveID, current, func() {
		saveRegistryThen(next, func() {
			applyBundleThen(map[string]string{}, func() {
				lsSetThen(datasetStoreKey, dataset, func() {
					js.Global().Get("history").Call("replaceState", nil, "", uistate.RoutePath("/"))
					reloadWorkspaceAfterWrites()
				})
			}, r.ActiveID, localID)
		})
	})
}

// sharedWorkspaceDataset is the starting dataset of a newly opened shared
// workspace: empty until its first sync, but carrying this device's
// preferences. Preferences live inside the dataset and hold the server
// address and the sync switch, so without them the new workspace would point
// at the default server and could never sync.
func sharedWorkspaceDataset() ([]byte, error) {
	ds := store.EmptyDataset()
	encoded, err := json.Marshal(uistate.LoadPrefs().Normalize())
	if err != nil {
		return nil, err
	}
	ds.SettingsKV = map[string]string{sharedPrefsSettingKey: string(encoded)}
	return store.Export(ds)
}

// sharedPrefsSettingKey is the dataset setting that stores preferences.
const sharedPrefsSettingKey = "cashflux:prefs"

// sharedWorkspaceLabel returns "Shared by <owner>" for a member workspace.
func sharedWorkspaceLabel(w workspace.Workspace) string {
	b, ok := memberBindingFor(w.ID)
	if !ok {
		return ""
	}
	return uistate.T("share.sharedBy", ownerDisplayName(b.OwnerUsername, b.OwnerUserID))
}

// registerWithInvite creates the invitee's account, admitted by the invite.
func registerWithInvite(ctx context.Context, p sharedws.PendingJoin, username, password string) (backendrpc.TokenPairResponse, error) {
	var out backendrpc.TokenPairResponse
	err := invokeWorkerRPC(ctx, p.ServerURL, "refresh", backendrpc.MethodAuthRegisterWithInvite, backendrpc.RegisterWithInviteRequest{
		Token:       p.Token,
		Username:    username,
		Password:    password,
		DeviceLabel: customSyncDeviceLabel(),
	}, &out)
	return out, err
}

// loginForJoin signs an existing account in on the invite's server.
func loginForJoin(ctx context.Context, p sharedws.PendingJoin, username, password string) (backendrpc.TokenPairResponse, error) {
	var out backendrpc.TokenPairResponse
	err := invokeWorkerRPC(ctx, p.ServerURL, "refresh", backendrpc.MethodAuthLogin, backendrpc.LoginRequest{
		Username:       username,
		Password:       password,
		DeviceLabel:    customSyncDeviceLabel(),
		IdempotencyKey: newIdempotencyKey(),
	}, &out)
	return out, err
}

// newSharedLocalID returns a fresh device-local id for a workspace shared
// with this account (server workspace ids are unique only per owner).
func newSharedLocalID() string { return id.NewWithPrefix("sh") }

// joinStorageReady reports whether browserstore is usable for joining.
func joinStorageReady() bool { return !browserstore.Locked() }
