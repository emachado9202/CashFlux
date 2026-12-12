// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"strconv"
	"testing"

	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
)

// pickerValues opens the shared picker whose trigger id is id, returns the
// value of every option it lists (the clear choice as ""), and closes it. The
// picker portals its list to <body>, so the tree must sit inside a Body.
func pickerValues(t *testing.T, f *render.Fixture, id string) []string {
	t.Helper()
	if !f.ByID(id).Exists() {
		t.Fatalf("picker %s is not rendered", id)
	}
	f.ByID(id).Dispatch("onkeydown", render.Event{Key: "ArrowDown"})
	f.Stabilize()
	var values []string
	for n := 0; ; n++ {
		option := f.ByID(id + "-option-" + strconv.Itoa(n))
		if !option.Exists() {
			break
		}
		values = append(values, option.Attr("data-value"))
	}
	f.ByID(id+"-search").Dispatch("onkeydown", render.Event{Key: "Escape"})
	f.Stabilize()
	return values
}

// choosePickerValue opens the shared picker id and clicks the option whose
// value is value.
func choosePickerValue(t *testing.T, f *render.Fixture, id, value string) {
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

func hasValue(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
