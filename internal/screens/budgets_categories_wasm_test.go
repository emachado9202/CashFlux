// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"bytes"
	"strings"
	"testing"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/uistate"
	"github.com/monstercameron/GoWebComponents/v8/state"
	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
	"github.com/monstercameron/GoWebComponents/v8/ui"
)

// The tracked-categories picker is the screen behind Cam's "What this budget
// tracks might not show all categories" report. Three separate things made a
// complete list read as incomplete, and these mount the real component to prove
// each is fixed:
//
//	C544 — rows arrived in store (insertion) order, so scanning for a category
//	       felt like it was missing.
//	C550 — rows were labelled by bare name, so "Auto > Gas" and a top-level
//	       "Gas" were two identical rows.
//	C519 — non-expense categories are withheld from a spending budget, which is
//	       correct but must be stated (already shipped; pinned here so the
//	       C544/C550 changes can't silently drop the note).

// pickerTestApp installs an appstate seeded with a deliberately awkward category
// set: reverse-alphabetical insertion, mixed case, a numeric pair a byte compare
// gets backwards, a duplicated leaf name under two parents, and one income
// category the spending picker must withhold.
func pickerTestApp(t *testing.T) *appstate.App {
	t.Helper()
	app, err := appstate.New(&bytes.Buffer{}, false)
	if err != nil {
		t.Fatalf("appstate.New: %v", err)
	}
	for _, c := range []domain.Category{
		{ID: "c-zoo", Name: "Zoo", Kind: domain.KindExpense},
		{ID: "c-auto", Name: "Auto", Kind: domain.KindExpense},
		{ID: "c-home", Name: "Home", Kind: domain.KindExpense},
		{ID: "c-item10", Name: "Item 10", Kind: domain.KindExpense},
		{ID: "c-item9", Name: "Item 9", Kind: domain.KindExpense},
		{ID: "c-apple", Name: "apple", Kind: domain.KindExpense},
		// The duplicate-leaf case: same name, two different parents.
		{ID: "c-auto-gas", Name: "Gas", Kind: domain.KindExpense, ParentID: "c-auto"},
		{ID: "c-home-gas", Name: "Gas", Kind: domain.KindExpense, ParentID: "c-home"},
		// Withheld from a spending budget (C519).
		{ID: "c-salary", Name: "Salary", Kind: domain.KindIncome},
	} {
		if err := app.PutCategory(c); err != nil {
			t.Fatalf("PutCategory(%q): %v", c.Name, err)
		}
	}
	prev := appstate.Default
	appstate.Default = app
	t.Cleanup(func() { appstate.Default = prev })
	return app
}

func TestBudgetCategoriesBodyKeepsHookOrderWhenBudgetIsRemoved(t *testing.T) {
	app := pickerTestApp(t)
	b := quickFillFixtureBudget()
	b.ID = "budget-hook-order"
	if err := app.PutBudget(b); err != nil {
		t.Fatalf("PutBudget: %v", err)
	}
	state.NewGlobalAtom("budgets:catsEdit", "").Set(b.ID)
	f := render.New(t)
	f.Render(ui.CreateElement(BudgetCategoriesBody, struct{}{}))
	if f.Text() == "" {
		t.Fatal("tracking modal rendered no content for the existing budget")
	}
	if err := app.DeleteBudget(b.ID); err != nil {
		t.Fatalf("DeleteBudget: %v", err)
	}
	uistate.BumpDataRevision()
	// Re-rendering the still-open modal after the backing budget disappears used
	// to skip the period hooks and violate the component's positional hook order.
	f.Render(ui.CreateElement(BudgetCategoriesBody, struct{}{}))
	if !strings.Contains(f.Text(), "Close") {
		t.Errorf("removed-budget fallback did not render its close action: %q", f.Text())
	}
}

// pickerRowLabels returns each rendered picker row's own category name (without
// its parents' path), in render order.
func pickerRowLabels(f *render.Fixture) []string {
	var out []string
	for _, n := range f.AllByTag("span") {
		if strings.Contains(n.Attr("class"), "budgetcat-leaf") {
			out = append(out, n.Text())
		}
	}
	return out
}

// TestBudgetCategoryPickerOrdersNaturally is the C544 guard at the component
// level: the rows are laid out as the category tree with siblings in natural
// A to Z order, whatever order the categories were stored in.
func TestBudgetCategoryPickerOrdersNaturally(t *testing.T) {
	pickerTestApp(t)
	f := render.New(t)
	f.Render(ui.CreateElement(budgetCategoryPicker, budgetCategoryPickerProps{Picked: map[string]bool{}}))

	got := pickerRowLabels(f)
	if len(got) == 0 {
		t.Fatalf("picker rendered no rows")
	}
	if got[0] != "apple" {
		t.Errorf("first row = %q, want %q — a case-sensitive order has crept back in (got %v)", got[0], "apple", got)
	}
	// Natural ordering: Item 9 before Item 10.
	var nine, ten = -1, -1
	for i, label := range got {
		switch label {
		case "Item 9":
			nine = i
		case "Item 10":
			ten = i
		}
	}
	if nine < 0 || ten < 0 {
		t.Fatalf("Item 9 / Item 10 missing from the picker rows: %v", got)
	}
	if nine > ten {
		t.Errorf("Item 9 rendered after Item 10 (%d > %d) — lexicographic, not natural (got %v)", nine, ten, got)
	}
}

// TestBudgetCategoryPickerLabelsRowsByPath is the C550 guard: two categories
// named "Gas" under different parents must be distinguishable, or the list reads
// as a duplicate and as missing the one you actually wanted.
func TestBudgetCategoryPickerLabelsRowsByPath(t *testing.T) {
	pickerTestApp(t)
	f := render.New(t)
	f.Render(ui.CreateElement(budgetCategoryPicker, budgetCategoryPickerProps{Picked: map[string]bool{}}))

	// Each "Gas" row names its parent beside it, indented one level under it.
	for id, parent := range map[string]string{"c-auto-gas": "Auto", "c-home-gas": "Home"} {
		parents := byTestID(f, "span", "budgetcat-parents-"+id)
		if parents == nil || parents.Text() != parent {
			t.Errorf("row %s does not name its parent %q beside it (got %v)", id, parent, parents)
		}
		box := byTestID(f, "input", "budgetcat-pick-"+id)
		if box == nil {
			t.Fatalf("row %s missing", id)
		}
		if want := parent + " > Gas"; !strings.HasPrefix(box.Attr("aria-label"), want) {
			t.Errorf("row %s accessible name = %q, want it to start with the full path %q", id, box.Attr("aria-label"), want)
		}
	}
	// The sub-category sits right under its parent, not in a flat A to Z list.
	got := pickerRowLabels(f)
	for i, label := range got {
		if label == "Auto" && (i+1 >= len(got) || got[i+1] != "Gas") {
			t.Errorf("Auto's sub-category Gas does not follow it (got %v)", got)
		}
	}
	// Searching for a parent finds its sub-categories too.
	search := byTestID(f, "input", "budgetcats-search")
	search.Dispatch("oninput", render.Event{Value: "home"})
	f.Stabilize()
	if box := byTestID(f, "input", "budgetcat-pick-c-home-gas"); box == nil {
		t.Errorf("searching %q did not find its sub-category Gas (rows %v)", "home", pickerRowLabels(f))
	}
}

// TestBudgetCategoryPickerWithholdsIncomeAndSaysSo pins C519 so the C544/C550
// rework cannot silently drop the explanation of what was filtered out.
func TestBudgetCategoryPickerWithholdsIncomeAndSaysSo(t *testing.T) {
	pickerTestApp(t)
	f := render.New(t)
	f.Render(ui.CreateElement(budgetCategoryPicker, budgetCategoryPickerProps{Picked: map[string]bool{}}))

	for _, label := range pickerRowLabels(f) {
		if label == "Salary" {
			t.Errorf("a spending budget offered the income category %q", label)
		}
	}
	note := f.Container().Text()
	if !strings.Contains(note, "income categories are not shown") &&
		!strings.Contains(note, "income category is not shown") {
		t.Errorf("the picker withheld an income category without saying so; rendered text: %q", note)
	}
}

// TestBudgetCategoryPickerSavingOffersEverything is the other half of C519: a
// SAVING budget is the case that needs income categories, so it offers them and
// the withheld-count note stands down.
func TestBudgetCategoryPickerSavingOffersEverything(t *testing.T) {
	pickerTestApp(t)
	f := render.New(t)
	f.Render(ui.CreateElement(budgetCategoryPicker, budgetCategoryPickerProps{Picked: map[string]bool{}, Saving: true}))

	found := false
	for _, label := range pickerRowLabels(f) {
		if label == "Salary" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("a saving budget did not offer the income category %q (got %v)", "Salary", pickerRowLabels(f))
	}
}
