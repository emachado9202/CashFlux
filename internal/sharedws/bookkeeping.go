// SPDX-License-Identifier: MIT

package sharedws

// appBookkeepingKeys are the app key-value rows the app writes by itself to
// remember what it has already shown or done. Nobody chose their values, so a
// clash between two devices is settled by taking the incoming one. Anything a
// person set (a preference, a saved report, a plan, a dismissal they made) is
// deliberately absent: a clash there waits for the person.
var appBookkeepingKeys = map[string]bool{
	"cashflux:sampleActive":     true,
	"app:explainSeed":           true,
	"cashflux:notify:lastSeen":  true,
	"cashflux:notify:delivered": true,
	"cashflux:notifhistory":     true,
	"cashflux:wins-seen":        true,
}

// AppBookkeeping reports whether a synced row is pure app bookkeeping. Only
// the app key-value table holds such rows; stored preferences (settingskv)
// never count, since each one is something a person chose.
func AppBookkeeping(table, id string) bool {
	return table == "appkv" && appBookkeepingKeys[id]
}
