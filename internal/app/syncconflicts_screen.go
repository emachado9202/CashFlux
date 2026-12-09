// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"github.com/monstercameron/CashFlux/internal/syncconflict"
	"github.com/monstercameron/CashFlux/internal/syncconflictview"
	uiw "github.com/monstercameron/CashFlux/internal/ui"
	"github.com/monstercameron/CashFlux/internal/uistate"
	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/state"
	uic "github.com/monstercameron/GoWebComponents/v8/ui"
)

// syncConflictPicks holds per-field choices, keyed by record key, so the picks
// made for one record never leak into another.
type syncConflictPicks map[string]map[string]syncconflict.Side

// SyncConflictsScreen is the routed /sync/conflicts page: every record changed
// differently on this device and elsewhere, grouped by type, with a merge-editor
// style detail pane to choose what to keep (docs/GIT_LIKE_SYNC.md §UI). It is a
// thin shell over internal/syncconflictview; the engine applies the decisions.
func SyncConflictsScreen() uic.Node {
	_ = state.UseAtom(syncConflictsRevAtomID, 0).Get()
	status := state.UseAtom(syncConflictsUIAtomID, syncConflictsUIState{}).Get()
	selected := uic.UseState("")
	picks := uic.UseState(syncConflictPicks{})
	confirm := uic.UseState(syncconflict.Choice(""))

	_, items := loadSyncConflicts()
	o := syncConflictsOptions()

	var notice uic.Node
	if status.Saved > 0 {
		msg := uistate.T("syncConflicts.savedMany", status.Saved)
		if status.Saved == 1 {
			msg = uistate.T("syncConflicts.savedOne")
		}
		notice = uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutOK, Body: Span(msg), Live: uiw.CalloutLiveStatus, Compact: true, TestID: "sync-conflicts-saved"})
	}
	var errNode uic.Node
	if status.Err != "" {
		errNode = uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutDanger, Body: Span(status.Err), Live: uiw.CalloutLiveAlert, Compact: true, TestID: "sync-conflicts-error"})
	}

	if len(items) == 0 {
		return Section(ClassStr("sync-conflicts"), Attr("data-testid", "sync-conflicts-screen"),
			notice, errNode,
			uiw.EmptyState(uiw.EmptyStateProps{
				Title:  uistate.T("syncConflicts.emptyTitle"),
				Body:   uistate.T("syncConflicts.emptyBody"),
				TestID: "sync-conflicts-empty",
			}),
		)
	}

	groups := syncconflictview.Groups(items, o)
	current, ok := findSyncConflict(items, selected.Get())
	if !ok {
		current, _ = findSyncConflict(items, groups[0].Rows[0].Key)
	}
	currentKey := syncconflictview.RecordKey(current.Table, current.ID)
	allPicks := picks.Get()

	onSelect := func(key string) {
		selected.Set(key)
		syncConflictsUI.Update(func(s syncConflictsUIState) syncConflictsUIState {
			return syncConflictsUIState{Busy: s.Busy} // keep a running save visible
		})
	}
	onPick := func(key, field string, side syncconflict.Side) {
		next := make(syncConflictPicks, len(allPicks)+1)
		for k, v := range allPicks {
			next[k] = v
		}
		fields := make(map[string]syncconflict.Side, len(allPicks[key])+1)
		for f, s := range allPicks[key] {
			fields[f] = s
		}
		fields[field] = side
		next[key] = fields
		picks.Set(next)
	}
	onDecide := func(r syncconflict.Resolution) {
		submitSyncConflictResolutions([]syncconflict.Resolution{r})
	}
	onBulk := func(choice syncconflict.Choice) { confirm.Set(choice) }
	onConfirmBulk := func() {
		choice := confirm.Get()
		confirm.Set("")
		rs, err := syncconflictview.Bulk(items, choice)
		if err != nil {
			syncConflictsUI.Set(syncConflictsUIState{Err: syncconflictview.ErrorMessage(err, uistate.T)})
			return
		}
		submitSyncConflictResolutions(rs)
	}

	count := uistate.T("syncConflicts.countMany", len(items))
	if len(items) == 1 {
		count = uistate.T("syncConflicts.countOne")
	}

	return Section(ClassStr("sync-conflicts"), Attr("data-testid", "sync-conflicts-screen"),
		Div(ClassStr("sync-conflicts-head"),
			Div(ClassStr("sync-conflicts-headtext"),
				H2(ClassStr("sync-conflicts-count"), Attr("data-testid", "sync-conflicts-count"), count),
				P(ClassStr("sync-conflicts-intro"), uistate.T("syncConflicts.intro")),
			),
			Div(ClassStr("sync-conflicts-bulk"),
				uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("syncConflicts.bulkOurs"), TestID: "sync-conflicts-keep-all-ours", Disabled: status.Busy,
					OnClick: func() { onBulk(syncconflict.ChoiceOurs) }}),
				uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("syncConflicts.bulkTheirs"), TestID: "sync-conflicts-keep-all-theirs", Disabled: status.Busy,
					OnClick: func() { onBulk(syncconflict.ChoiceTheirs) }}),
			),
		),
		If(confirm.Get() != "", uic.CreateElement(syncConflictsBulkConfirm, syncConflictsBulkConfirmProps{
			Choice: confirm.Get(), Count: len(items), OnConfirm: onConfirmBulk, OnCancel: func() { confirm.Set("") },
		})),
		notice, errNode,
		If(status.Busy, P(ClassStr("sync-conflicts-working"), Attr("role", "status"), Attr("data-testid", "sync-conflicts-working"), uistate.T("syncConflicts.working"))),
		Div(ClassStr("sync-conflicts-body"),
			Nav(ClassStr("sync-conflicts-list"), Attr("aria-label", uistate.T("syncConflicts.listLabel")),
				MapKeyed(groups, func(g syncconflictview.Group) any { return g.Table }, func(g syncconflictview.Group) uic.Node {
					return uic.CreateElement(syncConflictGroup, syncConflictGroupProps{Group: g, Selected: currentKey, OnSelect: onSelect})
				}),
			),
			uic.CreateElement(syncConflictDetail, syncConflictDetailProps{
				Item:     current,
				Detail:   syncconflictview.BuildDetail(current, o),
				Picks:    syncconflictview.CurrentPicks(current, allPicks[currentKey]),
				Busy:     status.Busy,
				OnPick:   onPick,
				OnDecide: onDecide,
			}),
		),
	)
}

// findSyncConflict returns the conflicted record with the given key.
func findSyncConflict(items []syncconflict.Item, key string) (syncconflict.Item, bool) {
	for _, it := range items {
		if syncconflictview.RecordKey(it.Table, it.ID) == key {
			return it, true
		}
	}
	return syncconflict.Item{}, false
}

type syncConflictsBulkConfirmProps struct {
	Choice    syncconflict.Choice
	Count     int
	OnConfirm func()
	OnCancel  func()
}

// syncConflictsBulkConfirm asks once before a bulk decision replaces changes.
func syncConflictsBulkConfirm(p syncConflictsBulkConfirmProps) uic.Node {
	msg := uistate.T("syncConflicts.bulkConfirmTheirs", p.Count)
	if p.Choice == syncconflict.ChoiceOurs {
		msg = uistate.T("syncConflicts.bulkConfirmOurs", p.Count)
	}
	return uiw.Callout(uiw.CalloutProps{
		Tone:   uiw.CalloutWarn,
		Body:   Span(msg),
		Live:   uiw.CalloutLiveStatus,
		TestID: "sync-conflicts-bulk-confirm",
		Action: Div(ClassStr("sync-conflicts-actions"),
			uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("syncConflicts.confirmYes"), Kind: uiw.ActionPrimary, TestID: "sync-conflicts-bulk-yes", OnClick: p.OnConfirm}),
			uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("syncConflicts.confirmCancel"), Kind: uiw.ActionQuiet, TestID: "sync-conflicts-bulk-cancel", OnClick: p.OnCancel}),
		),
	})
}

type syncConflictGroupProps struct {
	Group    syncconflictview.Group
	Selected string
	OnSelect func(key string)
}

// syncConflictGroup renders one record type's heading and its rows.
func syncConflictGroup(p syncConflictGroupProps) uic.Node {
	return Div(ClassStr("sync-conflicts-group"), Attr("data-testid", "sync-conflicts-group-"+p.Group.Table),
		H3(ClassStr("sync-conflicts-grouptitle"), p.Group.Title),
		Ul(ClassStr("sync-conflicts-rows"),
			MapKeyed(p.Group.Rows, func(r syncconflictview.Row) any { return r.Key }, func(r syncconflictview.Row) uic.Node {
				return uic.CreateElement(syncConflictRow, syncConflictRowProps{Row: r, Selected: r.Key == p.Selected, OnSelect: p.OnSelect})
			}),
		),
	)
}

type syncConflictRowProps struct {
	Row      syncconflictview.Row
	Selected bool
	OnSelect func(key string)
}

// syncConflictRow is its own component so its click hook sits at a stable
// position per row (framework rule: no On* inside variable-length loops).
func syncConflictRow(p syncConflictRowProps) uic.Node {
	key, onSelect := p.Row.Key, p.OnSelect
	onClick := uic.UseEvent(func() {
		if onSelect != nil {
			onSelect(key)
		}
	})
	cls := "sync-conflicts-row"
	current := "false"
	if p.Selected {
		cls += " is-selected"
		current = "true"
	}
	return Li(
		Button(ClassStr(cls), Type("button"), Attr("data-testid", p.Row.TestID), Attr("aria-current", current),
			OnClick(onClick),
			Span(ClassStr("sync-conflicts-rowtitle"), p.Row.Title),
			Span(ClassStr("sync-conflicts-rowkind"), p.Row.Summary),
			Span(ClassStr("sync-conflicts-rowwhen"),
				uistate.T("syncConflicts.oursWhen", p.Row.OursWhen)+" · "+uistate.T("syncConflicts.theirsWhen", p.Row.TheirsWhen)),
		),
	)
}
