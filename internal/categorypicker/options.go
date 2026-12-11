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
	byID := make(map[string]domain.Category, len(all))
	for _, c := range all {
		byID[c.ID] = c
	}
	want := make(map[string]bool, len(all))
	shown := make(map[string]bool, len(all))
	if offered == nil {
		offered = all
	}
	for _, c := range offered {
		if _, ok := byID[c.ID]; !ok {
			// Not in the household set: list it as a root of its own.
			byID[c.ID] = c
			all = append(all, c)
		}
		want[c.ID] = true
		shown[c.ID] = true
		// Mark its parents so the sub-category sits under them. seen stops a
		// cycle in bad data from looping.
		seen := map[string]bool{c.ID: true}
		for id := c.ParentID; id != "" && !seen[id]; {
			seen[id] = true
			p, ok := byID[id]
			if !ok {
				break
			}
			shown[id] = true
			id = p.ParentID
		}
	}

	flat := categorytree.Flatten(all)
	kinds := map[domain.CategoryKind]bool{}
	out := make([]ui.PickerOption, 0, len(shown))
	optionKind := make([]domain.CategoryKind, 0, len(shown))
	for _, f := range flat {
		c := f.Category
		if !shown[c.ID] {
			continue
		}
		option := ui.PickerOption{
			Value:    c.ID,
			Label:    catname.Normalize(c.Name),
			Depth:    f.Depth,
			Disabled: !want[c.ID],
		}
		if f.Depth > 0 {
			if p, ok := byID[c.ParentID]; ok {
				option.Secondary = catname.Path(all, p)
			}
		}
		if want[c.ID] {
			kinds[c.Kind] = true
		}
		out = append(out, option)
		optionKind = append(optionKind, c.Kind)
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
