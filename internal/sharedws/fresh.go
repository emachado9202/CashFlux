// SPDX-License-Identifier: MIT

package sharedws

import "github.com/monstercameron/CashFlux/internal/store"

// deviceTables hold this device's own state (settings, preferences, the
// activity log and app bookkeeping), which the app writes by itself when a
// workspace opens. Every other table holds household records.
var deviceTables = map[string]bool{
	"settings":   true,
	"settingskv": true,
	"appkv":      true,
	"audit_log":  true,
}

// HouseholdEdit reports whether changes touch household records (accounts,
// transactions, budgets and the like), as opposed to only device state.
// A member workspace that has not received its first copy yet ("fresh")
// ignores device-state writes, but a household edit made in that window is
// the person's work: it must be queued, and the workspace no longer counts as
// fresh, so the first sync keeps it instead of replacing it.
func HouseholdEdit(changes []store.RecordChange) bool {
	for _, c := range changes {
		if !deviceTables[c.Table] {
			return true
		}
	}
	return false
}
