// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"bytes"
	"testing"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/uistate"
	sh "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
	"github.com/monstercameron/GoWebComponents/v8/ui"
)

func TestSplitNewCategoryDismissalRestoresSelectionAndCanReopenSplit(t *testing.T) {
	app, err := appstate.New(&bytes.Buffer{}, false)
	if err != nil {
		t.Fatalf("appstate.New: %v", err)
	}
	if err := app.PutCategory(domain.Category{ID: "food", Name: "Food", Kind: domain.KindExpense}); err != nil {
		t.Fatal(err)
	}
	previous := appstate.Default
	appstate.Default = app
	t.Cleanup(func() { appstate.Default = previous })

	f := render.New(t)
	pickerFixtureTarget(t, f)
	defer f.Cleanup()
	f.Render(sh.Body(ui.CreateElement(SplitEditor, splitEditorProps{
		Txn: domain.Transaction{
			ID: "split-picker", Amount: money.New(-5000, "USD"),
			Splits: []domain.CategorySplit{{CategoryID: "food", Amount: money.New(-5000, "USD")}},
		},
		Categories: []domain.Category{{ID: "food", Name: "Food", Kind: domain.KindExpense}},
	})))

	if !f.ByID("split-cat-0").Exists() {
		t.Fatal("split category picker did not render")
	}
	sharedPickerCreate(t, f, "split-cat-0", "Snacks")
	if byTestID(f, "div", "catpick") == nil {
		t.Fatal("creating a category did not open the category panel")
	}
	byTestID(f, "button", "catpick-close").Click()
	f.Stabilize()

	if got := f.ByID("split-cat-0").Text(); got != "Food" {
		t.Fatalf("split category after dismissal shows %q, want %q", got, "Food")
	}
	sharedPickerCreate(t, f, "split-cat-0", "Snacks")
	if byTestID(f, "div", "catpick") == nil {
		t.Fatal("creating a category after dismissing the panel once did not reopen it")
	}
}

func TestSplitNewCategoryDismissalRestoresEmptySelection(t *testing.T) {
	app, err := appstate.New(&bytes.Buffer{}, false)
	if err != nil {
		t.Fatalf("appstate.New: %v", err)
	}
	if err := app.PutCategory(domain.Category{ID: "food", Name: "Food", Kind: domain.KindExpense}); err != nil {
		t.Fatal(err)
	}
	previous := appstate.Default
	appstate.Default = app
	t.Cleanup(func() { appstate.Default = previous })

	f := render.New(t)
	pickerFixtureTarget(t, f)
	defer f.Cleanup()
	f.Render(sh.Body(ui.CreateElement(SplitEditor, splitEditorProps{
		Txn: domain.Transaction{
			ID: "split-picker-empty", Amount: money.New(-5000, "USD"),
			Splits: []domain.CategorySplit{{Amount: money.New(-5000, "USD")}},
		},
		Categories: []domain.Category{{ID: "food", Name: "Food", Kind: domain.KindExpense}},
	})))

	if !f.ByID("split-cat-0").Exists() {
		t.Fatal("split category picker did not render")
	}
	sharedPickerCreate(t, f, "split-cat-0", "Snacks")
	if byTestID(f, "div", "catpick") == nil {
		t.Fatal("creating a category did not open the category panel")
	}
	byTestID(f, "button", "catpick-close").Click()
	f.Stabilize()

	if got := f.ByID("split-cat-0").Text(); got != uistate.T("transactions.noCategory") {
		t.Fatalf("split category after dismissal shows %q, want %q", got, uistate.T("transactions.noCategory"))
	}
	sharedPickerCreate(t, f, "split-cat-0", "Snacks")
	if byTestID(f, "div", "catpick") == nil {
		t.Fatal("creating a category after dismissing the panel once did not reopen it")
	}
}
