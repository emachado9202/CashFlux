// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"strconv"
	"testing"

	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
	"github.com/monstercameron/GoWebComponents/v8/ui"

	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
)

// sharedPickerValues opens the picker whose trigger has id and returns the
// values of the options that can be chosen, then closes it again.
func sharedPickerValueSet(t *testing.T, f *render.Fixture, id string) map[string]bool {
	t.Helper()
	trigger := f.ByID(id)
	if !trigger.Exists() {
		t.Fatalf("picker %s is missing: %s", id, f.Text())
	}
	trigger.Dispatch("onkeydown", render.Event{Key: "ArrowDown"})
	f.Stabilize()
	out := map[string]bool{}
	for n := 0; ; n++ {
		option := f.ByID(id + "-option-" + strconv.Itoa(n))
		if !option.Exists() {
			break
		}
		if option.Attr("aria-disabled") != "true" {
			out[option.Attr("data-value")] = true
		}
	}
	f.ByID(id + "-search").Dispatch("onkeydown", render.Event{Key: "Escape"})
	f.Stabilize()
	return out
}

// The add form's parent picker offers only categories of the chosen kind, and
// the parent picked there is saved with the new category.
func TestCategoryAddFormParentPicker(t *testing.T) {
	app := pickerTestApp(t)
	f := render.New(t)
	defer f.Cleanup()
	f.Render(Body(ui.CreateElement(CategoryAddForm, CategoryAddFormProps{})))
	f.Stabilize()

	offered := sharedPickerValueSet(t, f, "cat-add-parent")
	if !offered["c-auto"] || !offered["c-auto-gas"] || offered["c-salary"] {
		t.Fatalf("spending parent picker offers %v, want spending categories only", offered)
	}
	chooseSharedPickerOption(t, f, "cat-add-parent", "c-auto-gas")
	f.ByID("cat-add").Input("Premium")
	f.Stabilize()
	byTestID(f, "form", "category-add-form").Submit()
	f.Stabilize()
	for _, c := range app.Categories() {
		if c.Name == "Premium" {
			if c.ParentID != "c-auto-gas" {
				t.Fatalf("new category parent = %q, want c-auto-gas", c.ParentID)
			}
			return
		}
	}
	t.Fatal("the new category was not saved")
}

// Opened from the page, the merge panel picks the source with the shared
// picker, never offers the source (or another kind) as the target, and can
// still merge into a category that does not exist yet.
func TestCategoryMergePanelPickers(t *testing.T) {
	app := pickerTestApp(t)
	f := render.New(t)
	defer f.Cleanup()
	f.Render(Body(ui.CreateElement(Categories)))
	f.Stabilize()

	byTestID(f, "button", "categories-merge").Click()
	f.Stabilize()
	chooseSharedPickerOption(t, f, "cats-merge-source", "c-zoo")
	if got := f.ByID("cats-merge-source").Text(); got != "Zoo" {
		t.Fatalf("source trigger = %q, want Zoo", got)
	}
	targets := sharedPickerValueSet(t, f, "cats-move-target")
	if targets["c-zoo"] || targets["c-salary"] || !targets["c-auto"] {
		t.Fatalf("merge targets = %v, want spending categories other than Zoo", targets)
	}

	byTestID(f, "button", "cats-merge-new").Click()
	f.Stabilize()
	byTestID(f, "input", "cats-merge-newname").Input("Animals")
	f.Stabilize()
	byTestID(f, "form", "cats-move-form").Submit()
	f.Stabilize()

	var merged bool
	for _, c := range app.Categories() {
		if c.ID == "c-zoo" {
			t.Fatal("the merged source category still exists")
		}
		merged = merged || c.Name == "Animals"
	}
	if !merged {
		t.Fatal("merging into a new category did not create it")
	}
}
