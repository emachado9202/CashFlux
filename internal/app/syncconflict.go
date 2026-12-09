// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"github.com/monstercameron/CashFlux/internal/uistate"
	"github.com/monstercameron/GoWebComponents/v8/state"
	uic "github.com/monstercameron/GoWebComponents/v8/ui"
)

var syncConflictHandle interface {
	Get() bool
	Set(bool)
}

// openSyncConflict opens review without choosing or replacing either copy.
func openSyncConflict() {
	// Sync waits for one answer, not a record-by-record review.
	if historyLostPending.Load() {
		askAboutLostHistory(true)
		return
	}
	if syncConflictHandle != nil {
		syncConflictHandle.Set(true)
	}
}

// SyncConflictHost adapts the older whole-copy sync's conflict (Keep Mine,
// Use Server) to the shared overlay. It serves only servers without
// record sync; record conflicts are settled one record at a time on the
// conflicts screen (syncConflictResolver).
func SyncConflictHost() uic.Node {
	open := state.UseAtom("sync:conflict:open", false)
	_ = state.UseAtom(syncRevAtomID, 0).Get()
	syncConflictHandle = open
	return uic.CreateElement(cloudConflictReview, cloudConflictReviewProps{
		Open:    open.Get(),
		OnClose: func() { open.Set(false) },
		OnKeepLocal: func() {
			resolveConflictKeepLocal()
			open.Set(false)
		},
		OnUseServer: func() {
			uistate.ConfirmModalLabeled(uistate.T("cloud1.useServerConfirm"), uistate.T("cloud1.useServer"), true, func(ok bool) {
				if ok {
					resolveConflictUseServer()
					open.Set(false)
				}
			})
		},
	})
}
