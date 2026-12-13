// SPDX-License-Identifier: MIT

package app

import (
	"strings"

	"github.com/monstercameron/CashFlux/internal/appstate"
)

// derivedKVKey reports the derived keys known by prefix rather than by name:
// the household's bank inbox keys, which the bank feed makes and tidies by
// itself. Undoing one would only make the feed register a new key.
func derivedKVKey(collection, key string) bool {
	return collection == "_meta:appState" && strings.HasPrefix(key, appstate.BankInboxKeyPrefix)
}
