// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"github.com/monstercameron/CashFlux/internal/syncconflict"
	"github.com/monstercameron/CashFlux/internal/syncconflictview"
	uiw "github.com/monstercameron/CashFlux/internal/ui"
	"github.com/monstercameron/CashFlux/internal/uistate"
	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	uic "github.com/monstercameron/GoWebComponents/v8/ui"
)

type syncConflictDetailProps struct {
	Item   syncconflict.Item
	Detail syncconflictview.Detail
	// Picks are this record's per-field choices so far.
	Picks    map[string]syncconflict.Side
	Busy     bool
	OnPick   func(key, field string, side syncconflict.Side)
	OnDecide func(syncconflict.Resolution)
}

// syncConflictDetail is the merge-editor pane for one record: This device and
// Incoming side by side, differing details highlighted, the rest collapsed into
// a count, a Result preview, and the decision buttons.
func syncConflictDetail(p syncConflictDetailProps) uic.Node {
	d, it := p.Detail, p.Item
	key := d.Key
	decide := func(choice syncconflict.Choice) func() {
		return func() {
			r, err := syncconflictview.Decide(it, choice)
			if err != nil {
				syncConflictsUI.Set(syncConflictsUIState{Err: syncconflictview.ErrorMessage(err, uistate.T)})
				return
			}
			p.OnDecide(r)
		}
	}
	missing := syncconflictview.MissingPicks(it, p.Picks)
	applyFields := func() {
		r, err := syncconflictview.DecideFields(it, p.Picks)
		if err != nil {
			syncConflictsUI.Set(syncConflictsUIState{Err: syncconflictview.ErrorMessage(err, uistate.T)})
			return
		}
		p.OnDecide(r)
	}

	result := d.Result(p.Picks)
	resultByKey := make(map[string]syncconflictview.ResultField, len(result))
	for _, r := range result {
		resultByKey[r.Key] = r
	}

	var same uic.Node
	switch {
	case d.SameCount == 1:
		same = P(ClassStr("sync-conflicts-same"), Attr("data-testid", "sync-conflict-same"), uistate.T("syncConflicts.sameOne"))
	case d.SameCount > 1:
		same = P(ClassStr("sync-conflicts-same"), Attr("data-testid", "sync-conflict-same"), uistate.T("syncConflicts.sameMany", d.SameCount))
	}

	var outcome uic.Node
	if !d.CanChooseFields {
		outcome = uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutInfo, Compact: true, TestID: "sync-conflict-outcomes",
			Body: Ul(ClassStr("sync-conflicts-outcomes"),
				Li(Strong(uistate.T("syncConflicts.keepOurs")+": "), syncConflictOutcome(d.OursExists, syncconflict.ChoiceOurs)),
				Li(Strong(uistate.T("syncConflicts.keepTheirs")+": "), syncConflictOutcome(d.TheirsExists, syncconflict.ChoiceTheirs)),
				If(d.CanKeepBoth, Li(Strong(uistate.T("syncConflicts.keepBoth")+": "), uistate.T("syncConflicts.resultBoth"))),
			),
		})
	}

	var table uic.Node
	if len(d.Fields) == 0 {
		table = P(ClassStr("sync-conflicts-same"), uistate.T("syncConflicts.noDifferences"))
	} else {
		table = Table(ClassStr("sync-conflicts-table"), Attr("data-testid", "sync-conflict-fields"),
			Thead(Tr(
				Th(Attr("scope", "col"), uistate.T("syncConflicts.fieldColumn")),
				Th(Attr("scope", "col"), uistate.T("syncConflicts.oursColumn")),
				Th(Attr("scope", "col"), d.IncomingLabel),
				If(d.CanChooseFields, Th(Attr("scope", "col"), uistate.T("syncConflicts.resultColumn"))),
			)),
			Tbody(MapKeyed(d.Fields, func(f syncconflictview.Field) any { return f.Key }, func(f syncconflictview.Field) uic.Node {
				return uic.CreateElement(syncConflictFieldRow, syncConflictFieldRowProps{
					RecordKey: key, Field: f, Result: resultByKey[f.Key], ShowResult: d.CanChooseFields,
					Choosable: d.CanChooseFields && f.Conflicting, Pick: p.Picks[f.Key], OnPick: p.OnPick,
				})
			})),
		)
	}

	return Section(ClassStr("sync-conflicts-detail"), Attr("data-testid", "sync-conflict-detail"), Attr("aria-labelledby", "sync-conflict-detail-title"),
		H3(ID("sync-conflict-detail-title"), ClassStr("sync-conflicts-detailtitle"), d.Title),
		P(ClassStr("sync-conflicts-detailkind"), d.Summary),
		P(ClassStr("sync-conflicts-rowwhen"),
			uistate.T("syncConflicts.oursWhen", d.OursWhen)+" · "+uistate.T("syncConflicts.theirsWhen", d.TheirsWhen)),
		table,
		same,
		outcome,
		Div(ClassStr("sync-conflicts-actions"),
			uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("syncConflicts.keepOurs"), TestID: "sync-conflict-keep-ours", Disabled: p.Busy, OnClick: decide(syncconflict.ChoiceOurs)}),
			uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("syncConflicts.keepTheirs"), TestID: "sync-conflict-keep-theirs", Disabled: p.Busy, OnClick: decide(syncconflict.ChoiceTheirs)}),
			If(d.CanKeepBoth, uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("syncConflicts.keepBoth"), TestID: "sync-conflict-keep-both", Disabled: p.Busy, OnClick: decide(syncconflict.ChoiceBoth)})),
			If(d.CanChooseFields, uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("syncConflicts.applyFields"), Kind: uiw.ActionPrimary, TestID: "sync-conflict-apply-fields",
				Disabled: p.Busy || len(missing) > 0, OnClick: applyFields})),
		),
		If(d.CanChooseFields && len(missing) > 0, P(ClassStr("sync-conflicts-hint"), Attr("data-testid", "sync-conflict-apply-hint"), uistate.T("syncConflicts.applyFieldsHint"))),
	)
}

// syncConflictOutcome says what a whole-record choice leads to when the sides
// cannot be combined field by field.
func syncConflictOutcome(sideExists bool, choice syncconflict.Choice) string {
	switch {
	case !sideExists:
		return uistate.T("syncConflicts.resultDeleted")
	case choice == syncconflict.ChoiceOurs:
		return uistate.T("syncConflicts.resultKeptOurs")
	default:
		return uistate.T("syncConflicts.resultKeptTheirs")
	}
}

type syncConflictFieldRowProps struct {
	RecordKey  string
	Field      syncconflictview.Field
	Result     syncconflictview.ResultField
	ShowResult bool
	Choosable  bool
	Pick       syncconflict.Side
	OnPick     func(key, field string, side syncconflict.Side)
}

// syncConflictFieldRow is one detail of the comparison: highlighted when it
// needs a decision, with a This device / Incoming choice in that case.
func syncConflictFieldRow(p syncConflictFieldRowProps) uic.Node {
	f := p.Field
	cls := "sync-conflicts-field"
	if f.Conflicting {
		cls += " is-conflicting"
	}
	label := Th(Attr("scope", "row"), Span(f.Label),
		If(f.Conflicting, Span(ClassStr("sync-conflicts-needs"), uistate.T("syncConflicts.needsChoice"))))

	var choice uic.Node
	if p.Choosable {
		recordKey, field, onPick := p.RecordKey, f.Key, p.OnPick
		choice = uiw.RadioGroup(uiw.RadioGroupProps{
			Label: uistate.T("syncConflicts.pickFor", f.Label),
			Value: string(p.Pick),
			Class: "sync-conflicts-pick",
			Options: []uiw.RadioOption{
				{Value: string(syncconflict.SideOurs), Label: uistate.T("syncConflicts.pickOurs"), TestID: "sync-conflict-pick-" + f.Key + "-ours"},
				{Value: string(syncconflict.SideTheirs), Label: uistate.T("syncConflicts.pickTheirs"), TestID: "sync-conflict-pick-" + f.Key + "-theirs"},
			},
			OnChange: func(v string) {
				if onPick != nil {
					onPick(recordKey, field, syncconflict.Side(v))
				}
			},
		})
	}

	var result uic.Node
	if p.ShowResult {
		text := p.Result.Value
		resCls := "sync-conflicts-result"
		if p.Result.Pending {
			text = uistate.T("syncConflicts.pending")
			resCls += " is-pending"
		}
		result = Td(ClassStr(resCls), Attr("data-testid", "sync-conflict-result-"+f.Key), Span(text), choice)
	}

	return Tr(ClassStr(cls), Attr("data-testid", "sync-conflict-field-"+f.Key),
		label,
		Td(ClassStr("sync-conflicts-ours"), f.Ours),
		Td(ClassStr("sync-conflicts-theirs"), f.Theirs),
		result,
	)
}
