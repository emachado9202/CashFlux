// SPDX-License-Identifier: MIT

package styles

import (
	"strings"
	"testing"
)

func TestLedgerPhoneTurnsRowsIntoCards(t *testing.T) {
	resetSheet()
	registerRulesLedgerPhone()
	css := Build()
	for _, want := range []string{
		"@media (max-width: 640px){" + ledgerTable + "{display:block;width:100%;min-width:0;}}",
		ledgerTable + " thead{display:block !important;}",
		ledgerTable + " thead tr{display:flex;",
		ledgerTable + " thead th.td-cat, " + ledgerTable + " thead th.td-actions, " + ledgerTable + " thead .dt-col-resizer{display:none !important;}",
		ledgerTable + " tbody tr.row{display:flex;flex-wrap:wrap;",
		ledgerTable + " tbody tr.row::after{content:\"\";order:2;flex-basis:100%;height:0;}",
		ledgerTable + " tbody tr.row > td{display:block;width:auto;min-width:0;padding:0;}",
		ledgerTable + " tbody tr.row > td.td-actions{display:flex;}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("stylesheet missing %q", want)
		}
	}
}

func TestLedgerPhoneHasNoEntranceAnimation(t *testing.T) {
	resetSheet()
	registerGenerated()
	registerRulesLedgerPhone()
	css := Build()
	for _, want := range []string{
		"@media (max-width: 640px){.bento-ledger > .w{animation:none;}}",
		"@media (max-width: 640px){#cf-page-view.page-enter:has(.bento-ledger){animation:none;}}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("stylesheet missing %q", want)
		}
	}
	// The phone rules must come after the animations they switch off.
	tile, phone := strings.Index(css, ".bento .w{opacity:1;animation:wonder-bento-enter"), strings.Index(css, ".bento-ledger > .w{animation:none;}")
	if tile < 0 || phone < tile {
		t.Errorf("tile entrance at %d, phone override at %d: the override must follow it", tile, phone)
	}
}
