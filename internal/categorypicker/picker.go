// SPDX-License-Identifier: MIT

//go:build js && wasm

package categorypicker

import (
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/ui"
	"github.com/monstercameron/CashFlux/internal/uistate"
	uic "github.com/monstercameron/GoWebComponents/v8/ui"
)

// Props configures a category Picker.
type Props struct {
	// ID names the trigger; the list and search field derive their ids from it.
	// On a screen with one picker per row, make it unique per row.
	ID string
	// Label is the accessible name of the trigger and the list.
	Label string
	// Categories is every category in the household. It supplies the parents a
	// sub-category is listed under.
	Categories []domain.Category
	// Offered is what the person may choose, for example one kind only. nil
	// offers all of Categories.
	Offered []domain.Category
	// Selected is the chosen category id, or "" for none.
	Selected string
	// OnChange receives the id the person picks, or "" for ClearLabel.
	OnChange func(id string)
	// OnCreate, when set, offers to create a category named by the search text.
	OnCreate func(name string)
	// ClearLabel, when set, leads the list with a choice that picks no
	// category, such as "No category" or "All categories".
	ClearLabel string
	// Placeholder is shown while nothing is chosen. Empty means "Choose a category".
	Placeholder string
	// Unavailable lists offered categories that are shown greyed out and cannot
	// be chosen, each with the reason shown beside it.
	Unavailable map[string]string
	// GroupByKind splits a list holding both spending and income categories
	// into a section for each.
	GroupByKind bool
	// Disabled greys out the picker.
	Disabled bool
	// DescribedBy is the id of a hint or error describing the picker.
	DescribedBy string
	// TestID is the data-testid of the trigger.
	TestID string
	// Required and Invalid set aria-required and aria-invalid on the trigger.
	Required, Invalid bool
	// Class adds classes to the trigger, for a screen that styles the field.
	Class string
}

// Picker is the searchable category picker every screen uses. It lists the
// category tree A to Z, indents each sub-category under its parent and names
// the parents beside it; the closed trigger shows the full path.
func Picker(p Props) uic.Node {
	var heading HeadingFunc
	if p.GroupByKind {
		heading = KindHeading
	}
	options := MarkUnavailable(Options(p.Categories, p.Offered, heading), p.Unavailable)
	class := "field cf-category-picker"
	if p.Class != "" {
		class = p.Class + " cf-category-picker"
	}
	placeholder := p.Placeholder
	if placeholder == "" {
		placeholder = uistate.T("catPicker.placeholder")
	}
	return ui.Picker(ui.PickerProps{
		ID:            p.ID,
		Label:         p.Label,
		Placeholder:   placeholder,
		SelectedLabel: SelectedLabel(p.Categories, p.Selected, p.ClearLabel),
		Options:       options,
		Searchable:    true,
		OnCommit:      p.OnChange,
		OnCreate:      p.OnCreate,
		ClearLabel:    p.ClearLabel,
		Disabled:      p.Disabled,
		DescribedBy:   p.DescribedBy,
		TestID:        p.TestID,
		Required:      p.Required,
		Invalid:       p.Invalid,
		Class:         class,
		Selected:      p.Selected,
	})
}

// KindHeading is the section heading for a kind of category.
func KindHeading(kind domain.CategoryKind) string {
	switch kind {
	case domain.KindExpense:
		return uistate.T("catPicker.groupExpense")
	case domain.KindIncome:
		return uistate.T("catPicker.groupIncome")
	}
	return uistate.T("catPicker.groupOther")
}
