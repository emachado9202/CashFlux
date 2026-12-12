// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"bytes"
	"strconv"
	"testing"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/uistate"
	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
	"github.com/monstercameron/GoWebComponents/v8/ui"
)

func TestQuickAddCategoryPickerCreatesAndSelectsSubcategoryCAT1(t *testing.T) {
	app, err := appstate.New(&bytes.Buffer{}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, category := range []domain.Category{
		{ID: "cat-add-home", Name: "Home", Kind: domain.KindExpense},
		{ID: "cat-add-income", Name: "Pay", Kind: domain.KindIncome},
	} {
		if err := app.PutCategory(category); err != nil {
			t.Fatal(err)
		}
	}
	previous := appstate.Default
	appstate.Default = app
	t.Cleanup(func() { appstate.Default = previous; uistate.SetQuickAdd(false) })

	f := render.New(t)
	defer f.Cleanup()
	f.Render(Body(ID("cat1-body"), ui.CreateElement(QuickAddHost)))
	uistate.SetQuickAdd(true)
	f.Render(Body(ID("cat1-body"), ui.CreateElement(QuickAddHost)))
	findAppTestID(f, "button", "txn-add-newcat-toggle").Click()
	f.Stabilize()
	if findAppTestID(f, "div", "catpick") == nil {
		t.Fatal("Add + did not open CategoryPicker")
	}
	findAppTestID(f, "input", "catpick-search").Input("Repairs")
	f.Stabilize()
	f.ByID("catpick-parent").Dispatch("onkeydown", render.Event{Key: "ArrowDown"})
	f.Stabilize()
	for n := 0; ; n++ {
		option := f.ByID("catpick-parent-option-" + strconv.Itoa(n))
		if !option.Exists() {
			t.Fatal("the parent picker does not offer Home")
		}
		if option.Attr("data-value") == "cat-add-home" {
			option.Dispatch("onclick", render.Event{})
			break
		}
	}
	f.Stabilize()
	findAppTestID(f, "button", "catpick-create").Click()
	f.Stabilize()
	var created domain.Category
	for _, category := range app.Categories() {
		if category.Name == "Repairs" {
			created = category
		}
	}
	if created.ID == "" || created.ParentID != "cat-add-home" || created.Kind != domain.KindExpense {
		t.Fatalf("created category = %#v, want an expense child of cat-add-home", created)
	}
	selected := f.ByID("txn-add-category").Text() == "Home > Repairs"
	if !selected {
		t.Fatalf("new category %q is not selected in Add", created.ID)
	}
}

func findAppTestID(f *render.Fixture, tag, id string) *render.QueryNode {
	for _, node := range f.AllByTag(tag) {
		if node.Attr("data-testid") == id {
			return node
		}
	}
	return nil
}

// TestQuickAddCategoryCreateRowOpensPrefilledPanel covers the picker's create row: it opens the
// create panel with the typed name, and the "+" button still opens it, empty, afterwards.
func TestQuickAddCategoryCreateRowOpensPrefilledPanel(t *testing.T) {
	app, err := appstate.New(&bytes.Buffer{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.PutCategory(domain.Category{ID: "cat-row-home", Name: "Home", Kind: domain.KindExpense}); err != nil {
		t.Fatal(err)
	}
	previous := appstate.Default
	appstate.Default = app
	t.Cleanup(func() { appstate.Default = previous; uistate.SetQuickAdd(false) })

	f := render.New(t)
	defer f.Cleanup()
	f.Render(Body(ID("catrow-body"), ui.CreateElement(QuickAddHost)))
	uistate.SetQuickAdd(true)
	f.Render(Body(ID("catrow-body"), ui.CreateElement(QuickAddHost)))
	f.ByID("txn-add-category").Click()
	f.Stabilize()
	f.ByID("txn-add-category-search").Input("Garden")
	f.Stabilize()
	f.ByID("txn-add-category-create").Click()
	f.Stabilize()
	search := findAppTestID(f, "input", "catpick-search")
	if search == nil {
		t.Fatal("the create row did not open the create panel")
	}
	if got := search.Attr("data-cf-value"); got != "Garden" {
		t.Fatalf("create panel search = %q, want the typed name %q", got, "Garden")
	}
	findAppTestID(f, "button", "catpick-close").Click()
	f.Stabilize()
	if findAppTestID(f, "div", "catpick") != nil {
		t.Fatal("closing did not close the create panel")
	}
	findAppTestID(f, "button", "txn-add-newcat-toggle").Click()
	f.Stabilize()
	search = findAppTestID(f, "input", "catpick-search")
	if search == nil {
		t.Fatal("+ did not reopen the create panel after a create-row visit")
	}
	if got := search.Attr("data-cf-value"); got != "" {
		t.Fatalf("+ opened the panel with %q, want it empty", got)
	}
}
