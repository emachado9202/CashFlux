// SPDX-License-Identifier: MIT

// Package categorypicker is the one control every screen uses to pick a
// category: a searchable list that shows the category tree. Categories are
// sorted A to Z among their siblings, each sub-category is indented under its
// parent and names its parents beside it, so "Gas" under "Auto" can be told
// apart from "Gas" under "Utilities" even in search results. The option
// building here is pure, so it is tested on native Go; the component lives in
// the wasm-only file beside it.
package categorypicker

import (
	"sort"

	"github.com/monstercameron/CashFlux/internal/categorytree"
	"github.com/monstercameron/CashFlux/internal/catname"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/ui"
)

// HeadingFunc names the section a kind of category is listed under, such as
// "Spending" or "Income".
type HeadingFunc func(domain.CategoryKind) string

// Options returns the picker options for offered, laid out as the tree of all.
//
// all is every category in the household: it supplies the parents, so a
// sub-category keeps its place and its parent names even when the screen
// offers only some categories. offered is what the person may choose; nil
// offers all. A parent that is not offered but has offered sub-categories is
// listed disabled, so the sub-categories still sit under it.
//
// Siblings are in natural A to Z order (catname.Less). Depth indents each
// sub-category, and Secondary carries its parents' path ("Auto > Car"), which
// the search also matches, so typing a parent's name finds its children.
//
// When heading is set and the options span more than one kind, they are split
// into sections by kind, spending first.
func Options(all, offered []domain.Category, heading HeadingFunc) []ui.PickerOption {
	rows := categorytree.Layout(all, offered)
	kinds := map[domain.CategoryKind]bool{}
	out := make([]ui.PickerOption, 0, len(rows))
	optionKind := make([]domain.CategoryKind, 0, len(rows))
	for _, r := range rows {
		out = append(out, ui.PickerOption{
			Value:     r.Category.ID,
			Label:     catname.Normalize(r.Category.Name),
			Secondary: r.Parents,
			Depth:     r.Depth,
			Disabled:  r.Context,
		})
		optionKind = append(optionKind, r.Category.Kind)
		if !r.Context {
			kinds[r.Category.Kind] = true
		}
	}
	if heading == nil || len(kinds) < 2 {
		return out
	}
	// Split by kind, keeping tree order inside each section. A section is
	// listed only when it has something to choose.
	grouped := make([]ui.PickerOption, 0, len(out))
	for _, kind := range kindOrder(kinds) {
		label := heading(kind)
		for i, o := range out {
			if optionKind[i] == kind {
				o.Group = label
				grouped = append(grouped, o)
			}
		}
	}
	return grouped
}

// kindOrder lists the kinds present: spending first, then income, then any
// other kind alphabetically.
func kindOrder(kinds map[domain.CategoryKind]bool) []domain.CategoryKind {
	rank := func(k domain.CategoryKind) int {
		switch k {
		case domain.KindExpense:
			return 0
		case domain.KindIncome:
			return 1
		}
		return 2
	}
	out := make([]domain.CategoryKind, 0, len(kinds))
	for k := range kinds {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if rank(out[i]) != rank(out[j]) {
			return rank(out[i]) < rank(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

// MarkUnavailable greys out the options whose id is in reasons and adds the
// reason after the parents' path ("Auto · Already budgeted for this period"),
// so a person sees the category is there and why it cannot be chosen.
func MarkUnavailable(options []ui.PickerOption, reasons map[string]string) []ui.PickerOption {
	if len(reasons) == 0 {
		return options
	}
	out := make([]ui.PickerOption, len(options))
	copy(out, options)
	for i, o := range out {
		reason, ok := reasons[o.Value]
		if !ok {
			continue
		}
		out[i].Disabled = true
		if reason == "" {
			continue
		}
		if o.Secondary == "" {
			out[i].Secondary = reason
		} else {
			out[i].Secondary = o.Secondary + " · " + reason
		}
	}
	return out
}

// SelectedLabel is the trigger text for selected: its full path ("Auto > Gas"),
// so a closed picker always says where the chosen category lives. It returns
// clearLabel when nothing is selected, and "" for an unknown id so the picker
// shows its placeholder.
func SelectedLabel(all []domain.Category, selected, clearLabel string) string {
	if selected == "" {
		return clearLabel
	}
	for _, c := range all {
		if c.ID == selected {
			return catname.Path(all, c)
		}
	}
	return ""
}

// OfKind returns the categories of kind, for a screen that offers one kind.
func OfKind(all []domain.Category, kind domain.CategoryKind) []domain.Category {
	out := make([]domain.Category, 0, len(all))
	for _, c := range all {
		if c.Kind == kind {
			out = append(out, c)
		}
	}
	return out
}
