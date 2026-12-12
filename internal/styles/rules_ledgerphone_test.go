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
