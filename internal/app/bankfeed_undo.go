// SPDX-License-Identifier: MIT

package app

import (
	"strings"

	"github.com/monstercameron/CashFlux/internal/appstate"
)

// derivedKVKey reports the derived keys known by prefix rather than by name,
// which the bank feed makes and tidies by itself: the household's bank inbox
// keys, where undoing one would only make the feed register a new key, and
// how far each bank login's stream was applied, where undoing one would only
// make the feed fetch the login's whole history again.
func derivedKVKey(collection, key string) bool {
	return collection == "_meta:appState" &&
		(strings.HasPrefix(key, appstate.BankInboxKeyPrefix) || strings.HasPrefix(key, appstate.BankSeqPrefix))
}
