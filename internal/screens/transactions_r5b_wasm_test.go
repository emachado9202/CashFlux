// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/domain"
	sh "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
)

var bulkTestCategories = []domain.Category{
	{ID: "food", Name: "Food", Kind: domain.KindExpense},
	{ID: "rent", Name: "Rent", Kind: domain.KindExpense},
}

func TestTxnBulkPickerArrowKeysDoNotApplyAndEnterAppliesOnce(t *testing.T) {
	var applied []string
	f := render.New(t)
	defer f.Cleanup()
	f.Render(sh.Body(txnBulkCategoryField(bulkTestCategories, func(value string) { applied = append(applied, value) }, nil)))

	trigger := f.ByID("bulk-category-picker")
	if !trigger.Exists() {
		t.Fatal("category picker trigger not rendered")
	}
	trigger.Dispatch("onkeydown", render.Event{Key: "ArrowDown"})
	search := f.ByID("bulk-category-picker-search")
	if !search.Exists() {
		t.Fatal("opening the picker did not show its search input")
	}
	if got := search.Attr("aria-controls"); got != "bulk-category-picker-listbox" {
		t.Fatalf("search controls %q, want the category listbox", got)
	}
	if got := f.ByID("bulk-category-picker-option-0").Attr("data-value"); got != "food" {
		t.Fatalf("first option is %q, want Food (no placeholder option)", got)
	}
	search.Dispatch("onkeydown", render.Event{Key: "ArrowDown"})
	if got := f.ByID("bulk-category-picker-option-1").Attr("aria-selected"); got != "true" {
		t.Fatalf("ArrowDown did not activate the second category: aria-selected=%q", got)
	}
	if len(applied) != 0 {
		t.Fatalf("arrow navigation applied %v; want no changes before confirmation", applied)
	}
	search.Dispatch("onkeydown", render.Event{Key: "Enter"})
	if len(applied) != 1 || applied[0] != "rent" {
		t.Fatalf("Enter applied %v, want exactly [rent]", applied)
	}
	if f.ByID("bulk-category-picker-search").Exists() {
		t.Fatal("picker remained open after applying a choice")
	}
}

func TestTxnBulkPickerEscapeClosesWithoutApplying(t *testing.T) {
	called := 0
	f := render.New(t)
	defer f.Cleanup()
	f.Render(sh.Body(txnBulkCategoryField(bulkTestCategories, func(string) { called++ }, nil)))
	f.ByID("bulk-category-picker").Click()
	search := f.ByID("bulk-category-picker-search")
	search.Dispatch("onkeydown", render.Event{Key: "ArrowDown"})
	search.Dispatch("onkeydown", render.Event{Key: "Escape"})
	if called != 0 {
		t.Fatalf("Escape applied a value %d times", called)
	}
	if f.ByID("bulk-category-picker-search").Exists() {
		t.Fatal("Escape did not close the picker")
	}
}

func TestTxnBulkPickerClickAppliesTheChosenOptionOnce(t *testing.T) {
	var applied []string
	f := render.New(t)
	defer f.Cleanup()
	f.Render(sh.Body(txnBulkCategoryField(bulkTestCategories, func(value string) { applied = append(applied, value) }, nil)))
	chooseSharedPickerOption(t, f, "bulk-category-picker", "food")
	if len(applied) != 1 || applied[0] != "food" {
		t.Fatalf("click applied %v, want exactly [food]", applied)
	}
}

func TestTxnBulkPickerGroupsByKindWithParents(t *testing.T) {
	f := render.New(t)
	defer f.Cleanup()
	categories := append([]domain.Category{
		{ID: "auto", Name: "Auto", Kind: domain.KindExpense},
		{ID: "gas", Name: "Gas", ParentID: "auto", Kind: domain.KindExpense},
		{ID: "pay", Name: "Pay", Kind: domain.KindIncome},
	}, bulkTestCategories...)
	f.Render(sh.Body(txnBulkCategoryField(categories, func(string) {}, nil)))
	values := sharedPickerValues(t, f, "bulk-category-picker")
	want := []string{"auto", "gas", "food", "rent", "pay"}
	if len(values) != len(want) {
		t.Fatalf("bulk options = %v, want %v", values, want)
	}
	for i := range want {
		if values[i] != want[i] {
			t.Fatalf("bulk options = %v, want %v (tree order, spending before income)", values, want)
		}
	}
}
