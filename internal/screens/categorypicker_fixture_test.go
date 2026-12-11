// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"strconv"
	"testing"

	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
	"github.com/monstercameron/GoWebComponents/v8/ui"
)

// pickerFixtureTarget portals the category picker's panel into the test fixture for the rest of
// the test. The renderer cannot see the page body, so without it the picker is open but unseen.
func pickerFixtureTarget(t *testing.T, f *render.Fixture) {
	t.Helper()
	previous := categoryPickerPortal
	categoryPickerPortal = ui.PortalTarget{Node: f.Target()}
	t.Cleanup(func() { categoryPickerPortal = previous })
}

// chooseSharedPickerOption opens the shared picker whose trigger id is id and
// clicks the option whose value is value. The picker portals its list to
// <body>, so the rendered tree must sit inside a Body element.
func chooseSharedPickerOption(t *testing.T, f *render.Fixture, id, value string) {
	t.Helper()
	f.ByID(id).Dispatch("onkeydown", render.Event{Key: "ArrowDown"})
	f.Stabilize()
	for n := 0; ; n++ {
		option := f.ByID(id + "-option-" + strconv.Itoa(n))
		if !option.Exists() {
			t.Fatalf("picker %s has no option with value %q", id, value)
		}
		if option.Attr("data-value") == value {
			option.Dispatch("onclick", render.Event{})
			f.Stabilize()
			return
		}
	}
}
