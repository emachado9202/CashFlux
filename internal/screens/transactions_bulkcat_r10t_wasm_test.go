// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"strings"
	"testing"

	"github.com/monstercameron/CashFlux/internal/domain"
	sh "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
)

func TestTxnBulkCategoryPickerOffersCreateForAnUnmatchedName(t *testing.T) {
	var created []string
	f := render.New(t)
	defer f.Cleanup()
	f.Render(sh.Body(txnBulkCategoryField([]domain.Category{{ID: "cat-food", Name: "Food", Kind: domain.KindExpense}},
		func(string) {}, func(name string) { created = append(created, name) })))
	sharedPickerCreate(t, f, "bulk-category-picker", "Fresh category")
	if len(created) != 1 || created[0] != "Fresh category" {
		t.Fatalf("create callback = %v, want exactly [Fresh category]", created)
	}
}

func TestTxnBulkCreateOpensPrefilledPickerAndPicksCreatedCategoryOnce(t *testing.T) {
	app := newR3EEditApp(t)

	picked := make([]string, 0, 1)
	f := render.New(t)
	pickerFixtureTarget(t, f)
	defer f.Cleanup()
	f.Render(txnBulkCategoryPicker("Fresh category", domain.KindExpense,
		func(id string) { picked = append(picked, id) }, func() {}))
	search := findByTestID(f, "input", "catpick-search")
	create := findByTestID(f, "button", "catpick-create")
	if search == nil || !strings.Contains(f.Text(), "Fresh category") || create == nil {
		t.Fatalf("picker did not render its prefilled category name and create action: %q", f.Text())
	}
	create.Click()
	if len(picked) != 1 {
		t.Fatalf("picker selected %v, want exactly one created category", picked)
	}
	found := false
	for _, category := range app.Categories() {
		if category.ID == picked[0] && category.Name == "Fresh category" && category.Kind == domain.KindExpense {
			found = true
		}
	}
	if !found {
		t.Fatalf("picked id %q does not identify the created expense category", picked[0])
	}
}
