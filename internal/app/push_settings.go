// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"time"

	"github.com/monstercameron/CashFlux/internal/pushview"
	"github.com/monstercameron/CashFlux/internal/ui"
	"github.com/monstercameron/CashFlux/internal/ui/tw"
	"github.com/monstercameron/CashFlux/internal/uistate"
	"github.com/monstercameron/GoWebComponents/v8/css"
	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	uic "github.com/monstercameron/GoWebComponents/v8/ui"
)

// pushWaitRecheck is how often a row that is waiting for a sign-in or for
// sync to be turned on looks again.
const pushWaitRecheck = 4 * time.Second

// bankPushRowState is what the bank-notifications row shows.
type bankPushRowState struct {
	Snapshot pushSnapshot
	// Loaded is false until the browser and the server have answered once.
	Loaded bool
	// Busy is true while a tap is being carried out.
	Busy bool
	// Note is the i18n key of the outcome of the last tap; empty for none.
	Note string
}

// bankPushRow is the Settings row that turns bank notifications on or off
// for this device, and sends a test. It owns its hooks, so it is safe beside
// the other delivery rows.
func bankPushRow(_ struct{}) uic.Node {
	state := uic.UseState(bankPushRowState{})
	uic.UseEffect(func() func() {
		stop := make(chan struct{})
		go func() {
			var shown *pushSnapshot
			for {
				ctx, cancel := context.WithTimeout(context.Background(), pushCallLimit)
				snap := loadPushSnapshot(ctx)
				cancel()
				select {
				case <-stop:
					return
				default:
				}
				if shown == nil || *shown != snap {
					state.Set(bankPushRowState{Snapshot: snap, Loaded: true})
					shown = &snap
				}
				// Signing in and turning sync on happen elsewhere, so a row
				// waiting on either looks again until it can offer the switch.
				if !snap.State().Waiting() {
					return
				}
				select {
				case <-stop:
					return
				case <-time.After(pushWaitRecheck):
				}
			}
		}()
		return func() { close(stop) }
	}, "mount")

	cur := state.Get()
	view := cur.Snapshot.State()
	settled := func(note string) func(pushSnapshot, bool) {
		return func(snap pushSnapshot, ok bool) {
			next := bankPushRowState{Snapshot: snap, Loaded: true}
			if !ok {
				next.Note = note
			}
			state.Set(next)
		}
	}
	onToggle := func(on bool) {
		if cur.Busy || !cur.Loaded {
			return
		}
		state.Set(bankPushRowState{Snapshot: cur.Snapshot, Loaded: true, Busy: true})
		if on {
			turnPushOn(cur.Snapshot.Server.PublicKey, settled("push.failed"))
			return
		}
		turnPushOff(settled("push.failed"))
	}
	onTest := func() {
		if cur.Busy {
			return
		}
		state.Set(bankPushRowState{Snapshot: cur.Snapshot, Loaded: true, Busy: true})
		sendPushTest(cur.Snapshot.Device.Endpoint, func(sent bool) {
			note := "push.testSent"
			if !sent {
				note = "push.testFailed"
			}
			state.Set(bankPushRowState{Snapshot: cur.Snapshot, Loaded: true, Note: note})
		})
	}

	message := uistate.T(view.MessageKey())
	switch {
	case !cur.Loaded:
		message = uistate.T("push.checking")
	case cur.Busy:
		message = uistate.T("push.working")
	case cur.Note != "":
		message = uistate.T(cur.Note)
	case cur.Snapshot.Failed:
		message = uistate.T("push.failed")
	}
	var action uic.Node
	if cur.Loaded && view.CanTurnOn() && !cur.Snapshot.Failed {
		action = Div(css.Class(tw.Flex, tw.ItemsCenter, tw.FlexWrap, tw.JustifyEnd, tw.Gap3),
			If(view == pushview.StateOn, ui.ActionButton(ui.ActionButtonProps{Label: uistate.T("push.test"), TestID: "settings-push-test",
				Disabled: cur.Busy, OnClick: onTest})),
			ui.Toggle(ui.ToggleProps{Label: uistate.T("push.title"), On: view == pushview.StateOn, OnChange: onToggle, TestID: "settings-push-toggle"}),
		)
	}
	return ui.SettingRow(ui.SettingRowProps{
		Title:       uistate.T("push.title"),
		Description: uistate.T("push.desc"),
		Meta:        Span(Attr("data-testid", "settings-push-status"), Attr("role", "status"), message),
		Action:      action,
		TestID:      "settings-push",
	})
}
