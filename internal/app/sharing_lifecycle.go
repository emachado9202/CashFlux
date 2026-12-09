// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"sync"
	"syscall/js"
	"time"

	"github.com/monstercameron/CashFlux/internal/browserstore"
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// sharingPollInterval is how often an open owner device checks for accepted
// invites. Well under the server's per-account sharing rate limit.
const sharingPollInterval = 20 * time.Second

// sharingSettleDelay lets unlocking, an App Lock change and the first sync
// finish before sharing work starts writing encrypted state.
const sharingSettleDelay = 8 * time.Second

var sharingPoller sync.Once

// sharingAfterUnlock runs the sharing chores that need the unlocked keys:
// load (or create and publish) this account's keys, finish an interrupted
// key rotation, and send the workspace key to anyone who accepted an invite
// while this device was closed. It then keeps doing the last one while the
// page is open.
func sharingAfterUnlock() {
	go func() {
		time.Sleep(sharingSettleDelay)
		sharingChores()
		sharingPoller.Do(func() {
			go func() {
				for range time.Tick(sharingPollInterval) {
					if !pageVisible() {
						continue
					}
					sharingChores()
				}
			}()
		})
	}()
}

// pageVisible reports whether the page is in front of the user. Where there
// is no document (tests), it reports false so the poller stays idle.
func pageVisible() bool {
	doc := js.Global().Get("document")
	if !doc.Truthy() {
		return false
	}
	state := doc.Get("visibilityState")
	return state.Type() == js.TypeString && state.String() == "visible"
}

// sharingChores performs one round of background sharing work.
func sharingChores() {
	if browserstore.Locked() || !datasetEncryptionActive() || signedInUserID() == "" || !backendConnectionActive(uistate.LoadPrefs().Normalize()) {
		return
	}
	if pending, _, err := browserstore.GetSecure(secureLockTransitionKey); err != nil || pending != "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if _, _, err := ensureSharingAccount(ctx); err != nil {
		if !rpcprotocol.IsCode(err, "Unimplemented") {
			sharingLog().Warn("sharing keys are not available", "err", err)
		}
		return
	}
	m, ok := sharingMark(activeWorkspaceID())
	if !ok || !m.Binding.IsOwner() {
		return
	}
	if m.RotationFrom != 0 {
		if err := resumeSharingRotation(ctx); err != nil {
			sharingLog().Warn("key rotation not finished; will retry", "err", err)
		}
	}
	state := loadSharingState()
	if len(state.InvitesFor(m.Binding.WorkspaceID, time.Now())) == 0 {
		return
	}
	approved, err := approveActiveWorkspace(ctx)
	if err != nil {
		sharingLog().Warn("accepted invites not processed; will retry", "err", err)
		return
	}
	for _, a := range approved {
		switch {
		case a.Rejected:
			uistate.PostNotice(uistate.T("share.rejected", a.Username), true)
		case !a.Unknown:
			uistate.PostNotice(uistate.T("share.approvedNotice", a.Username), false)
		}
	}
}
