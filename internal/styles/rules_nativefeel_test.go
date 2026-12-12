// SPDX-License-Identifier: MIT

package styles

import (
	"strings"
	"testing"
)

func TestNativeFeelStopsTouchZoom(t *testing.T) {
	resetSheet()
	registerRulesNativeFeel()
	css := Build()
	for _, want := range []string{
		"@media (pointer: coarse){" + nativeFieldSelector + "{font-size:var(--font-size-input) !important;}}",
		"*{touch-action:manipulation;}",
		"html{-webkit-text-size-adjust:100%;text-size-adjust:100%;}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("stylesheet missing %q", want)
		}
	}
}
