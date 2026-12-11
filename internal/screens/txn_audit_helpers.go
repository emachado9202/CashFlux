// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"strings"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// txnShortLabel is how a transaction names itself inside a sentence — a
// confirmation, a toast, or an accessible label. Description first (it is what the
// ledger row shows), then the payee, and finally a neutral phrase, so a sentence
// like `Exclude "…" from reports?` never renders an empty pair of quotes.
func txnShortLabel(t domain.Transaction) string {
	if d := strings.TrimSpace(t.Desc); d != "" {
		return d
	}
	if p := strings.TrimSpace(t.Payee); p != "" {
		return p
	}
	return uistate.T("transactions.thisTransaction")
}
