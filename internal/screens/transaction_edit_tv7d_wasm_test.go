// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"strings"
	"testing"

	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
	"github.com/monstercameron/GoWebComponents/v8/ui"
)

func TestEditTV7DShowsAmountOnlyInItsField(t *testing.T) {
	app, txn := reviewTestApp(t)
	f := render.New(t)
	pickerFixtureTarget(t, f)
	defer f.Cleanup()
	f.Render(Body(ui.CreateElement(TransactionEditForm, TransactionEditFormProps{App: app, TxnID: txn.ID})))

	if findByTestID(f, "input", "txn-edit-amount") == nil {
		t.Fatal("Edit amount field is missing")
	}
	for _, span := range f.AllByTag("span") {
		if strings.Contains(span.Attr("class"), "txn-form-record-amount") {
			t.Fatalf("the transaction amount is duplicated in the header: %q", span.Text())
		}
	}
	if findByTestID(f, "button", "txn-edit-category") == nil {
		t.Fatal("Edit category picker is missing")
	}
	sharedPickerCreate(t, f, "txn-edit-category", "Garden")
	if findByTestID(f, "div", "catpick") == nil {
		t.Fatal("creating a category from the picker should open the category panel")
	}
	if findByTestID(f, "button", "txn-edit-newcat-toggle") != nil {
		t.Fatal("Edit should not render a separate bare plus button")
	}
}
