// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
	"github.com/monstercameron/GoWebComponents/v8/ui"
)

func TestEditCategoryPickerCreatesAndSelectsSubcategoryCAT1(t *testing.T) {
	app := newR3EEditApp(t)
	if err := app.PutCategory(domain.Category{ID: "cat-home", Name: "Home", Kind: domain.KindExpense}); err != nil {
		t.Fatal(err)
	}
	if err := app.PutCategory(domain.Category{ID: "cat-utilities", Name: "Utilities", Kind: domain.KindExpense, ParentID: "cat-home"}); err != nil {
		t.Fatal(err)
	}
	if err := app.PutCategory(domain.Category{ID: "cat-income", Name: "Pay", Kind: domain.KindIncome}); err != nil {
		t.Fatal(err)
	}
	txn := domain.Transaction{ID: "cat1-edit", AccountID: "acct-1", Date: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Desc: "Home repair", Amount: money.New(-1000, "USD")}
	if err := app.PutTransaction(txn); err != nil {
		t.Fatal(err)
	}

	f := render.New(t)
	pickerFixtureTarget(t, f)
	defer f.Cleanup()
	f.Render(Body(ui.CreateElement(TransactionEditForm, TransactionEditFormProps{TxnID: txn.ID})))
	values := sharedPickerValues(t, f, "txn-edit-category")
	if !containsValue(values, "cat-utilities") || containsValue(values, "cat-income") {
		t.Fatalf("expense options should be kind-filtered: %v", values)
	}
	findByTestID(f, "button", "txn-edit-direction-income").Click()
	f.Stabilize()
	values = sharedPickerValues(t, f, "txn-edit-category")
	if !containsValue(values, "cat-income") || containsValue(values, "cat-utilities") {
		t.Fatalf("income options should refresh after switching direction: %v", values)
	}
	sharedPickerCreate(t, f, "txn-edit-category", "Side work")
	if findByTestID(f, "div", "catpick") == nil {
		t.Fatal("creating from the picker did not open CategoryPicker")
	}
	if got := findByTestID(f, "input", "catpick-search").Attr("data-cf-value"); got != "Side work" {
		t.Fatalf("create panel search = %q, want the name typed in the picker", got)
	}
	chooseSharedPickerOption(t, f, "catpick-parent", "cat-income")
	findByTestID(f, "button", "catpick-create").Click()
	f.Stabilize()
	var created domain.Category
	for _, category := range app.Categories() {
		if category.Name == "Side work" {
			created = category
		}
	}
	if created.ID == "" || created.ParentID != "cat-income" || created.Kind != domain.KindIncome {
		t.Fatalf("created category = %#v, want an income child of cat-income", created)
	}
	selected := f.ByID("txn-edit-category").Text() == "Pay > Side work"
	if !selected {
		t.Fatalf("new category %q is not selected in Edit", created.ID)
	}
}
