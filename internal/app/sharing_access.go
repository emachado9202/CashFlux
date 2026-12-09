// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"errors"

	"github.com/monstercameron/CashFlux/internal/sharedws"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// A member whose access ended (the owner removed them) keeps what is on the
// device but can no longer sync. The device records that on the workspace's
// mark, stops asking the server about it, and says so in plain English until
// the person joins again from a new invite (advanceJoin clears the mark).

// memberRemoteError classifies a failed request for a member workspace and,
// when the server says access ended, records it.
func memberRemoteError(localID string, err error) error {
	if err == nil {
		return nil
	}
	b, ok := memberBindingFor(localID)
	if !ok {
		return err
	}
	err = sharedws.MemberAccessError(b, err)
	if errors.Is(err, sharedws.ErrAccessEnded) {
		noteSharedAccessEnded(localID)
	}
	return err
}

// sharedAccessEnded reports whether a member workspace's access has ended.
func sharedAccessEnded(localID string) bool {
	m, ok := sharingMark(localID)
	return ok && !m.Binding.IsOwner() && m.AccessEnded
}

// noteSharedAccessEnded durably marks a member workspace as no longer
// reachable and stops its sync. It runs on sync goroutines (the durable
// write blocks).
func noteSharedAccessEnded(localID string) {
	if sharedAccessEnded(localID) {
		return
	}
	if err := updateSharingState(func(s *sharedws.LocalState) error {
		m, ok := s.Mark(localID)
		if !ok || m.Binding.IsOwner() || m.AccessEnded {
			return nil
		}
		m.AccessEnded = true
		s.SetMark(m)
		return nil
	}); err != nil {
		sharingLog().Warn("could not record that this shared household is no longer reachable; sync will check again", "err", err)
		return
	}
	forgetSharingCodec(localID)
	sharingLog().Info("this account no longer has access to a shared household; its sync has stopped", "workspace", localID)
	if localID == activeWorkspaceID() {
		cancelV2Retry()
		stopV2Watch()
		if st, ok := sharedAccessEndedStatus(); ok {
			setSyncStatus(st)
		}
	}
}

// sharedAccessEndedStatus is the sync status shown while the active
// workspace is a member workspace whose access ended.
func sharedAccessEndedStatus() (syncStatus, bool) {
	localID := activeWorkspaceID()
	m, ok := sharingMark(localID)
	if !ok || m.Binding.IsOwner() || !m.AccessEnded {
		return syncStatus{}, false
	}
	owner := ownerDisplayName(m.Binding.OwnerUsername, m.Binding.OwnerUserID)
	household := uistate.T("join.workspaceName", owner)
	if w, found := loadRegistry().Get(localID); found && w.Name != "" {
		household = w.Name
	}
	return syncStatus{State: syncStateAccessEnded, Message: uistate.T("sync.accessEnded", household, owner)}, true
}
