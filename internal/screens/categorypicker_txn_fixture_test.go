// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"strconv"
	"testing"

	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
)

// sharedPickerValues opens the shared picker whose trigger id is id, returns
// the value of every option it lists (the clear choice included, as ""), and
// closes it again. The rendered tree must sit inside a Body element.
func sharedPickerValues(t *testing.T, f *render.Fixture, id string) []string {
	t.Helper()
	trigger := f.ByID(id)
	if !trigger.Exists() {
		t.Fatalf("picker %s is not rendered", id)
	}
	trigger.Dispatch("onkeydown", render.Event{Key: "ArrowDown"})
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

// sharedPickerCreate opens the shared picker id, types name into its search and
// chooses the row that offers to create it.
func sharedPickerCreate(t *testing.T, f *render.Fixture, id, name string) {
	t.Helper()
	f.ByID(id).Dispatch("onkeydown", render.Event{Key: "ArrowDown"})
	f.Stabilize()
	f.ByID(id + "-search").Input(name)
	f.Stabilize()
	create := f.ByID(id + "-create")
	if !create.Exists() {
		t.Fatalf("picker %s does not offer to create %q", id, name)
	}
	create.Click()
	f.Stabilize()
}

func containsValue(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
