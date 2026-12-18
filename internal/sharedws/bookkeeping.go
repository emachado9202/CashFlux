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
		// Each device stamps these when the app opens, to tell a new visit
		// from a reload for the "since your last visit" card.
		"cashflux:visit:baseline": true,
		"cashflux:visit:lastOpen": true,
		// Set once a bank import has searched the stored bank rows for card
		// payments imported as two rows; every device writes the same value.
		"cashflux:bankfeed:payments-linked": true,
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

// appBookkeepingFields are, for rows that hold a person's choices beside
// values the app writes by itself, the top-level fields that are pure
// bookkeeping. The SMART settings keep which features someone turned on next
// to when each feature last ran and its cached result: every device that runs
// a feature rewrites those two, so they settle by taking the incoming value
// while a clash over the person's own choices still waits for them.
var appBookkeepingFields = map[string]map[string][]string{
	"settingskv": {
		"cashflux:smart-settings": {"lastRun", "results"},
	},
}

// AppBookkeepingFields returns the pure-bookkeeping fields of a synced row
// that mixes them with a person's choices, or nil.
func AppBookkeepingFields(table, id string) []string {
	return appBookkeepingFields[table][id]
}
