// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/budgetform"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/uistate"
	sh "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
	"github.com/monstercameron/GoWebComponents/v8/ui"
)

func TestBudgetAddStartsBlankAndFocusesFirstRequiredField(t *testing.T) {
	guardTestApp(t)
	f := render.New(t)
	f.Render(ui.CreateElement(budgetAddForm, BudgetAddFormProps{}))

	name := f.ByID("budget-add")
	if name == nil {
		t.Fatal("the required Name field is missing")
	}
	if got := name.Attr("autofocus"); got != "autofocus" {
		t.Fatalf("blank add form autofocus = %q, want Name", got)
	}
	category := byTestID(f, "button", "budget-existing-cat")
	if category == nil || category.Text() != uistate.T("budgets.chooseCategory") {
		t.Fatalf("blank category selection = %v, want the choose-category prompt", category)
	}
	if !isDisabled(byTestID(f, "button", "budget-add-submit")) {
		t.Fatal("Add budget is enabled before a category has been chosen")
	}
	f.Cleanup()

	seeded := render.New(t)
	seeded.Render(ui.CreateElement(budgetAddForm, BudgetAddFormProps{
		Seed: uistate.BudgetAddSeed{Name: "Transportation", CategoryID: "c-transport"},
	}))
	if category := byTestID(seeded, "button", "budget-existing-cat"); category == nil || category.Text() != "Transportation" {
		t.Fatalf("seeded category = %v, want Transportation", category)
	}
	if target := byTestID(seeded, "input", "budget-add-limit"); target == nil || target.Attr("autofocus") != "autofocus" {
		t.Fatal("when the seeded name and category are present, focus must move to the empty limit")
	}
	seeded.Cleanup()

	chip := render.New(t)
	chip.Render(ui.CreateElement(budgetAddForm, BudgetAddFormProps{
		Seed: uistate.BudgetAddSeed{Name: "Transportation", CategoryID: "c-transport", LimitMajor: "74.25"},
	}))
	if category := byTestID(chip, "button", "budget-existing-cat"); category == nil || category.Text() != "Transportation" {
		t.Fatalf("Budget this category prefill = %v, want Transportation", category)
	}
	if got := byTestID(chip, "input", "budget-add-limit").Attr("data-cf-value"); got != "74.25" {
		t.Fatalf("Budget this limit prefill = %v, want 74.25", got)
	}
}

func TestBudgetAddCategoryPickerWithholdsExistingPeriodBudgets(t *testing.T) {
	app := guardTestApp(t)
	b := domain.Budget{
		ID: "b-transport", Name: "Transportation", CategoryID: "c-transport",
		Scope: domain.ScopeShared, OwnerID: domain.GroupOwnerID,
		Period: domain.PeriodMonthly, Limit: money.New(130000, "USD"),
	}
	if err := app.PutBudget(b); err != nil {
		t.Fatal(err)
	}
	draft := budgetform.Initial("", "", "", string(domain.PeriodMonthly), "USD")
	preview := budgetform.Inspect(draft, app.Categories(), app.Budgets(), nil, "", "")
	p := budgetAddMessages(budgetAddViewProps{Draft: draft, Preview: preview, Categories: app.Categories(), Budgets: app.Budgets()})
	if len(p.OfferedCategories) == 0 {
		t.Fatal("the category picker offers nothing")
	}
	for _, c := range p.OfferedCategories {
		if c.ID == "c-transport" {
			t.Fatal("Transportation is offered even though it already has a monthly budget")
		}
		if c.Kind != domain.KindExpense {
			t.Fatalf("a spending budget offers the %s category %q", c.Kind, c.Name)
		}
	}
	if got := p.TakenCategories["c-transport"]; got != "Already budgeted for this period" {
		t.Fatalf("Transportation is not listed as taken with its reason: %q", got)
	}
}

func TestBudgetAddCategorySelectionDefaultsName(t *testing.T) {
	for _, tc := range []struct{ current, previous, next, want string }{
		{"", "", "Transportation", "Transportation"},
		{"Transportation", "Transportation", "Groceries", "Groceries"},
		{"My monthly plan", "Transportation", "Groceries", "My monthly plan"},
	} {
		if got := budgetAddNameForCategory(tc.current, tc.previous, tc.next); got != tc.want {
			t.Errorf("budgetAddNameForCategory(%q, %q, %q) = %q, want %q", tc.current, tc.previous, tc.next, got, tc.want)
		}
	}
}

func TestRaiseLimitCopyUsesOneActionName(t *testing.T) {
	if got := uistate.T("budgets.topupTitle"); got != "Raise limit" {
		t.Errorf("dialog title = %q", got)
	}
	if got := uistate.T("budgets.raiseLimit"); got != "Raise limit" {
		t.Errorf("primary action = %q", got)
	}
	period := uistate.T("budgets.raisePeriodOnly", "October 2026")
	if period != "This raises the limit for October 2026 only." {
		t.Errorf("period-only explanation = %q", period)
	}
	if got := uistate.T("budgets.raisePermanently"); got != "This raises the limit permanently." {
		t.Errorf("permanent explanation = %q", got)
	}
}

// TestBudgetAddCategoryPickerChoosesSubCategoryByPath drives the shared
// category picker in the add form: choosing a sub-category shows its full path
// on the closed trigger.
func TestBudgetAddCategoryPickerChoosesSubCategoryByPath(t *testing.T) {
	guardTestApp(t)
	f := render.New(t)
	f.Render(sh.Body(ui.CreateElement(budgetAddForm, BudgetAddFormProps{})))
	chooseSharedPickerOption(t, f, "budget-add-category", "c-gas")
	if got := byTestID(f, "button", "budget-existing-cat"); got == nil || got.Text() != "Transportation > Gas" {
		t.Fatalf("trigger after choosing Gas = %v, want the full path", got)
	}
}
