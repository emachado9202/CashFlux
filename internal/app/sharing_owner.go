// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/id"
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
	"github.com/monstercameron/CashFlux/internal/sharedws"
	"github.com/monstercameron/CashFlux/internal/sharing"
	"github.com/monstercameron/CashFlux/internal/syncengine"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// Owner-side sharing operations. Each runs on a goroutine and is safe to
// retry: every step checks what the server already holds before acting.

// errSharingSyncFirst is returned when the active workspace cannot sync.
var errSharingSyncFirst = errors.New("this workspace needs to finish syncing before it can be shared")

// activeOwnerBinding returns the binding for the active workspace when this
// account owns it.
func activeOwnerBinding(ident sharedws.Identity) (sharedws.Binding, error) {
	localID := activeWorkspaceID()
	if localID == "" {
		return sharedws.Binding{}, errors.New("no workspace is open")
	}
	if _, member := memberBindingFor(localID); member {
		return sharedws.Binding{}, errors.New("only the owner can do this")
	}
	return ownerBinding(ident, localID), nil
}

// publishSharedSnapshot appends a full snapshot of the active workspace and
// publishes a compacted snapshot at the new head, both sealed with the
// workspace key, so a member can start from it without any older history.
func publishSharedSnapshot(ctx context.Context) error {
	eng, ok := ensureV2Engine()
	if !ok {
		return errSharingSyncFirst
	}
	app := appstate.Default
	if app == nil {
		return errors.New("app state unavailable")
	}
	full, err := app.ExportJSONRedacted()
	if err != nil {
		return fmt.Errorf("export workspace: %w", err)
	}
	if err := eng.EnqueueSnapshot(id.New(), full); err != nil {
		return fmt.Errorf("queue workspace snapshot: %w", err)
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		lastErr = eng.PublishSnapshot(ctx)
		if lastErr == nil {
			return nil
		}
		if !errors.Is(lastErr, syncengine.ErrSnapshotNotCurrent) {
			break
		}
	}
	return fmt.Errorf("publish workspace snapshot: %w", lastErr)
}

// shareActiveWorkspace turns sharing on for the active workspace (spec §5):
//  1. sync so the server holds the current copy (this also creates the
//     workspace's sync head, which the server requires before sharing);
//  2. create workspace key version 1 and its self-wrap, or reuse the one
//     already on the server (never a second key);
//  3. remember locally that the workspace is shared, before anything is
//     sealed with the key;
//  4. republish the whole workspace, attachments included, under the key.
//
// The person is reminded to download a backup first; that export is the
// rollback. Running it again after a failure resumes where it stopped.
func shareActiveWorkspace(ctx context.Context, progress func(string)) error {
	account, ident, err := ensureSharingAccount(ctx)
	if err != nil {
		return err
	}
	b, err := activeOwnerBinding(ident)
	if err != nil {
		return err
	}
	if m, ok := sharingMark(b.LocalID); ok && m.Migrated {
		return nil
	}
	eng, ok := ensureV2Engine()
	if !ok {
		return errSharingSyncFirst
	}
	progress(uistate.T("share.progressSync"))
	if err := eng.SyncOnce(ctx); err != nil {
		return fmt.Errorf("%w: %v", errSharingSyncFirst, err)
	}
	if activeV2Conflict() != nil {
		return errors.New("resolve the sync conflict first, then share")
	}
	progress(uistate.T("share.progressKey"))
	chain, created, err := sharedws.EnsureOwnerKey(ctx, sharingRPC{}, account.Keys, b)
	if err != nil && rpcprotocol.IsCode(err, "NotFound") {
		// No sync head yet: publish the workspace once, then retry.
		if err := publishSharedSnapshot(ctx); err != nil {
			return err
		}
		chain, created, err = sharedws.EnsureOwnerKey(ctx, sharingRPC{}, account.Keys, b)
	}
	if err != nil {
		return err
	}
	sharingLog().Info("workspace key ready", "workspace", b.LocalID, "created", created, "version", chain.CurrentVersion())
	if err := updateSharingState(func(s *sharedws.LocalState) error {
		m, _ := s.Mark(b.LocalID)
		m.Binding = b
		m.LegacyGrace = false
		s.SetMark(m)
		return nil
	}); err != nil {
		return fmt.Errorf("remember shared workspace: %w", err)
	}
	storeChain(b.LocalID, chain)
	progress(uistate.T("share.progressPublish"))
	if err := publishSharedSnapshot(ctx); err != nil {
		return err
	}
	if err := updateSharingState(func(s *sharedws.LocalState) error {
		m, _ := s.Mark(b.LocalID)
		m.Migrated = true
		s.SetMark(m)
		return nil
	}); err != nil {
		return err
	}
	sharingLog().Info("workspace is now shared", "workspace", b.LocalID)
	return nil
}

// sharingJoinBase is the address invitees open: this app's origin, plus the
// server address when the app is not served by the server itself.
func sharingJoinBase() (origin, server string) {
	pr := uistate.LoadPrefs().Normalize()
	return appOrigin(), normalizedBackendEndpoint(pr.ServerURL)
}

// createSharingInvite makes a new invite link for the active workspace.
func createSharingInvite(ctx context.Context) (sharedws.PendingInvite, error) {
	account, ident, err := ensureSharingAccount(ctx)
	if err != nil {
		return sharedws.PendingInvite{}, err
	}
	b, err := activeOwnerBinding(ident)
	if err != nil {
		return sharedws.PendingInvite{}, err
	}
	if m, ok := sharingMark(b.LocalID); !ok || !m.Migrated {
		return sharedws.PendingInvite{}, errors.New("share this workspace first")
	}
	origin, server := sharingJoinBase()
	link := func(token, secret string) string { return sharedws.JoinLink(origin, server, token, secret) }
	return sharedws.CreateInvite(ctx, sharingRPC{}, account.Keys, b, link, persistentSharingStore{workspaceID: b.WorkspaceID}, time.Now())
}

// approveActiveWorkspace sends the workspace key to everyone who accepted an
// invite this device created. It returns what it did for display.
func approveActiveWorkspace(ctx context.Context) ([]sharedws.Approval, error) {
	account, ident, err := ensureSharingAccount(ctx)
	if err != nil {
		return nil, err
	}
	b, err := activeOwnerBinding(ident)
	if err != nil {
		return nil, err
	}
	mark, ok := sharingMark(b.LocalID)
	if !ok || !mark.Migrated {
		return nil, nil
	}
	chain := cachedChain(b.LocalID)
	if chain.Len() == 0 {
		if chain, err = loadChain(ctx, mark); err != nil {
			return nil, err
		}
	}
	store := persistentSharingStore{workspaceID: b.WorkspaceID}
	out, err := sharedws.ApprovePending(ctx, sharingRPC{}, account.Keys, b, chain, store, store)
	for _, a := range out {
		switch {
		case a.Rejected:
			sharingLog().Warn("an accepted invite failed verification; no key was sent", "member", a.MemberID)
		case !a.Unknown:
			sharingLog().Info("member approved", "member", a.MemberID)
		}
	}
	return out, err
}

// revokeSharingInvite revokes one pending invite of the active workspace.
func revokeSharingInvite(ctx context.Context, tokenHash string) error {
	_, ident, err := ensureSharingAccount(ctx)
	if err != nil {
		return err
	}
	b, err := activeOwnerBinding(ident)
	if err != nil {
		return err
	}
	store := persistentSharingStore{workspaceID: b.WorkspaceID}
	err = sharedws.RevokeInvite(ctx, sharingRPC{}, b, tokenHash, store)
	if err != nil && rpcprotocol.IsCode(err, "NotFound") {
		return store.DeleteInvite(tokenHash)
	}
	return err
}

// removeSharingMember removes a member and rotates the workspace key so
// nothing written from now on is readable with the key they held. The
// rotation is recorded first and resumed on the next unlock if interrupted.
func removeSharingMember(ctx context.Context, memberID string) error {
	_, ident, err := ensureSharingAccount(ctx)
	if err != nil {
		return err
	}
	b, err := activeOwnerBinding(ident)
	if err != nil {
		return err
	}
	mark, ok := sharingMark(b.LocalID)
	if !ok {
		return errors.New("this workspace is not shared")
	}
	chain := cachedChain(b.LocalID)
	if chain.Len() == 0 {
		if chain, err = loadChain(ctx, mark); err != nil {
			return err
		}
	}
	base := chain.CurrentVersion()
	if err := updateSharingState(func(s *sharedws.LocalState) error {
		m, _ := s.Mark(b.LocalID)
		if m.RotationFrom == 0 {
			m.RotationFrom = base
		}
		s.SetMark(m)
		return nil
	}); err != nil {
		return err
	}
	if _, err := (sharingRPC{}).RemoveMember(ctx, backendrpc.RemoveMemberRequest{Workspace: b.WorkspaceID, MemberUserID: memberID}); err != nil && !rpcprotocol.IsCode(err, "NotFound") {
		return fmt.Errorf("remove member: %w", err)
	}
	sharingLog().Info("member removed; rotating the workspace key", "workspace", b.LocalID, "member", memberID)
	return resumeSharingRotation(ctx)
}

// resumeSharingRotation finishes a recorded key rotation for the active
// workspace: new key version, wraps for the remaining members, and a fresh
// snapshot sealed with it.
func resumeSharingRotation(ctx context.Context) error {
	account, ident, err := ensureSharingAccount(ctx)
	if err != nil {
		return err
	}
	b, err := activeOwnerBinding(ident)
	if err != nil {
		return nil
	}
	mark, ok := sharingMark(b.LocalID)
	if !ok || mark.RotationFrom == 0 {
		return nil
	}
	state := loadSharingState()
	members := func(ctx context.Context, memberID string) (sharing.PublicKeys, bool, error) {
		if keys, ok := state.PinnedMember(b.WorkspaceID, memberID); ok {
			return keys, true, nil
		}
		resp, err := (sharingRPC{}).GetAccountKeys(ctx, backendrpc.GetAccountKeysRequest{UserID: memberID})
		if err != nil {
			return sharing.PublicKeys{}, false, err
		}
		if !resp.Found {
			return sharing.PublicKeys{}, false, errors.New("member has no published keys")
		}
		return publicKeysOf(resp.SignPublic, resp.KEMPublic), false, nil
	}
	chain, result, err := sharedws.Rotate(ctx, sharingRPC{}, account.Keys, b, mark.RotationFrom, members)
	if err != nil {
		return fmt.Errorf("rotate workspace key: %w", err)
	}
	if len(result.Unpinned) > 0 {
		sharingLog().Warn("rotated key sent to members whose keys were not verified on this device", "count", len(result.Unpinned))
	}
	storeChain(b.LocalID, chain)
	if err := publishSharedSnapshot(ctx); err != nil {
		return err
	}
	return updateSharingState(func(s *sharedws.LocalState) error {
		m, _ := s.Mark(b.LocalID)
		m.RotationFrom = 0
		s.SetMark(m)
		return nil
	})
}

// listWorkspaceMembers lists the members of the active workspace (owner or
// member view) and caches their usernames for attribution.
func listWorkspaceMembers(ctx context.Context) ([]backendrpc.WorkspaceMember, error) {
	localID := activeWorkspaceID()
	req := backendrpc.ListMembersRequest{Workspace: localID}
	if b, ok := memberBindingFor(localID); ok {
		req.Owner, req.Workspace = b.OwnerUserID, b.WorkspaceID
	}
	resp, err := (sharingRPC{}).ListMembers(ctx, req)
	if err != nil {
		return nil, err
	}
	rememberUsernames(resp.Members)
	return resp.Members, nil
}
