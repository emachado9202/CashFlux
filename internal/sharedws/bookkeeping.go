// SPDX-License-Identifier: MIT

package sharedws

// appBookkeepingKeys are the rows, by table then key, that the app writes by
// itself to remember what it has already shown, done or counted. Nobody
// chose their values, so a clash between two devices is settled by taking
// the incoming one. Anything a person set (a preference, a saved report, a
// plan, a dismissal they made) is deliberately absent: a clash there waits
// for the person.
var appBookkeepingKeys = map[string]map[string]bool{
	"appkv": {
		"cashflux:sampleActive":     true,
		"app:explainSeed":           true,
		"cashflux:notify:lastSeen":  true,
		"cashflux:notify:delivered": true,
		"cashflux:notifhistory":     true,
		"cashflux:wins-seen":        true,
	},
	"settingskv": {
		// Counts the app keeps of how payees were recategorized; the
		// threshold beside it is a person's choice and is not listed.
		"cashflux:learn-tally": true,
	},
}

// AppBookkeeping reports whether a synced row is pure app bookkeeping.
func AppBookkeeping(table, id string) bool {
	return appBookkeepingKeys[table][id]
}
