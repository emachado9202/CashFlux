//go:build !js

// This test reads install.go, so it runs natively only.

package styles

import (
	"os"
	"regexp"
	"testing"
)

// The zoom guard must be the last rule registered, so no later, more specific
// field size can bring back iOS focus zoom on touch screens.
func TestNativeFeelRegistersLast(t *testing.T) {
	src, err := os.ReadFile("install.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := regexp.MustCompile(`(?m)^\s*(register\w+)\(\)`).FindAllSubmatch(src, -1)
	if len(calls) == 0 {
		t.Fatal("no register calls found in install.go")
	}
	if last := string(calls[len(calls)-1][1]); last != "registerRulesNativeFeel" {
		t.Fatalf("last registrar in install.go is %s, want registerRulesNativeFeel", last)
	}
}
