// SPDX-License-Identifier: MIT

package app

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/appstate"
)

func TestDerivedKVKeyCoversOnlyTheBankFeedBookkeeping(t *testing.T) {
	cases := []struct {
		collection, key string
		want            bool
	}{
		{"_meta:appState", appstate.BankInboxKeyPrefix + "0123456789abcdef", true},
		{"_meta:appState", appstate.BankSeqPrefix + "item_1:7", true},
		{"_meta:appState", "cashflux:tx-filter", false},
		{"_meta:settingsState", appstate.BankInboxKeyPrefix + "0123456789abcdef", false},
	}
	for _, c := range cases {
		if got := derivedKVKey(c.collection, c.key); got != c.want {
			t.Errorf("derivedKVKey(%q, %q) = %v, want %v", c.collection, c.key, got, c.want)
		}
	}
}
