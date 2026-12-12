// SPDX-License-Identifier: MIT

package styles

// The canonical font values, shared by the native source guard
// (font_tokens_test.go) and the stylesheet checks that also run on wasm.

import "strings"

var (
	allowedFontSizeTokens = map[string]bool{
		"var(--font-size-xs)":    true,
		"var(--font-size-sm)":    true,
		"var(--font-size-md)":    true,
		"var(--font-size-lg)":    true,
		"var(--font-size-xl)":    true,
		"var(--font-size-2xl)":   true,
		"var(--font-size-hero)":  true,
		"var(--font-size-input)": true,
		"inherit":                true,
		"100%":                   true,
	}
	allowedFontFamilyTokens = map[string]bool{
		"var(--font-sans)":  true,
		"var(--font-serif)": true,
		"var(--font-mono)":  true,
		"inherit":           true,
	}
	allowedFontWeightTokens = map[string]bool{
		"var(--font-weight-regular)":  true,
		"var(--font-weight-medium)":   true,
		"var(--font-weight-semibold)": true,
		"inherit":                     true,
	}
	allowedFontIdents = map[string]bool{
		"fontSans": true, "fontSerif": true, "fontMono": true,
		"fontSizeXS": true, "fontSizeSM": true, "fontSizeMD": true,
		"fontSizeLG": true, "fontSizeXL": true, "fontSize2XL": true, "fontSizeHero": true,
		"fontSizeInput":     true,
		"fontWeightRegular": true, "fontWeightMedium": true, "fontWeightSemibold": true,
		// Local aliases that themselves resolve to fontSans/fontSerif/fontMono.
		"sans": true, "serif": true, "mono": true,
	}
)

func stripImportant(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimSpace(strings.TrimSuffix(v, "!important"))
	return v
}
