//go:build !js

// This test reads install.go, so it runs natively only.

package styles

import (
	"os"
	"strings"
	"testing"
)

// The phone ledger overrides rules_uxt3.go and the later ledger polish with
// the same selectors, so it registers after all of them.
func TestLedgerPhoneRegistersAfterTheTableRules(t *testing.T) {
	raw, err := os.ReadFile("install.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	phone := strings.Index(src, "registerRulesLedgerPhone()")
	for _, earlier := range []string{"registerRulesUXT3()", "registerBR3Row()", "registerBR3Head()", "registerTxnPolish()"} {
		at := strings.Index(src, earlier)
		if at < 0 || phone < at {
			t.Errorf("registerRulesLedgerPhone (at %d) must come after %s (at %d)", phone, earlier, at)
		}
	}
}
