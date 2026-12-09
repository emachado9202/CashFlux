// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	uiw "github.com/monstercameron/CashFlux/internal/ui"
	"github.com/monstercameron/CashFlux/internal/uistate"
	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/state"
	uic "github.com/monstercameron/GoWebComponents/v8/ui"
)

// syncConflictsPath is the route of the conflicts screen.
const syncConflictsPath = "/sync/conflicts"

// syncConflictsBadgeLabel returns "N items need your decision".
func syncConflictsBadgeLabel(n int) string {
	if n == 1 {
		return uistate.T("syncConflicts.badgeOne")
	}
	return uistate.T("syncConflicts.badgeMany", n)
}

// SyncConflictsBadge is the calm amber top-bar link to the conflicts screen. It
// renders nothing while no record needs a decision, and never blocks the app.
func SyncConflictsBadge() uic.Node {
	_ = state.UseAtom(syncConflictsRevAtomID, 0).Get()
	_, items := loadSyncConflicts()
	if len(items) == 0 {
		return Fragment()
	}
	label := syncConflictsBadgeLabel(len(items))
	return A(ClassStr("sync-conflicts-badge"), Href(uistate.RoutePath(syncConflictsPath)),
		Attr("data-testid", "sync-conflicts-badge"), Attr("data-count", itoa(len(items))), Title(label), Attr("aria-label", label),
		Span(ClassStr("sync-conflicts-badge-dot"), Attr("aria-hidden", "true")),
		Span(ClassStr("sync-conflicts-badge-label"), label),
	)
}

// syncConflictsSettingsCard is the Settings → Data entry for sync decisions:
// it says whether anything needs a decision and links to the screen. Mount it
// with uic.CreateElement; it subscribes to the conflict revision.
func syncConflictsSettingsCard() uic.Node {
	_ = state.UseAtom(syncConflictsRevAtomID, 0).Get()
	_, items := loadSyncConflicts()
	desc := uistate.T("syncConflicts.settingsNone")
	var action uic.Node
	if len(items) > 0 {
		desc = uistate.T("syncConflicts.settingsSome")
		action = uiw.ActionButton(uiw.ActionButtonProps{
			Label:  uistate.T("syncConflicts.settingsOpen"),
			Badge:  itoa(len(items)),
			Href:   uistate.RoutePath(syncConflictsPath),
			TestID: "settings-sync-conflicts-open",
		})
	}
	return uiw.Card(uiw.CardProps{
		TestID: "settings-sync-conflicts",
		Body: uiw.SettingList(uiw.SettingRow(uiw.SettingRowProps{
			Title:       uistate.T("syncConflicts.settingsTitle"),
			Description: desc,
			Action:      action,
		})),
	})
}
