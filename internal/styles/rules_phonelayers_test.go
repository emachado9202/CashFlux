// SPDX-License-Identifier: MIT

package styles

import (
	"strings"
	"testing"
)

func TestPhoneHoldsNoPageTallLayers(t *testing.T) {
	resetSheet()
	registerGenerated()
	registerRulesPhoneLayers()
	css := Build()
	overrides := []struct{ base, phone string }{
		{".bento .w{opacity:1;animation:wonder-bento-enter", "@media (max-width: 640px){.bento .w{animation:none;}}"},
		{"#cf-page-view.page-enter{animation:wonder-page-enter", "@media (max-width: 640px){#cf-page-view.page-enter{animation:none;}}"},
		{"#cf-page-view{view-transition-name:cf-page;}", "@media (max-width: 640px){#cf-page-view{view-transition-name:none;}}"},
		{".wonder-reveal{opacity:0;", "@media (max-width: 640px){.wonder-reveal, .wonder-reveal.in-view{opacity:1 !important;transform:none !important;transition:none !important;will-change:auto !important;}}"},
	}
	for _, o := range overrides {
		base, phone := strings.Index(css, o.base), strings.Index(css, o.phone)
		if base < 0 {
			t.Errorf("the rule being overridden is gone: %q", o.base)
			continue
		}
		if phone < base {
			t.Errorf("phone override %q at %d must follow %q at %d", o.phone, phone, o.base, base)
		}
	}
}
