// SPDX-License-Identifier: MIT

package sharedws

import "testing"

func TestAppBookkeepingIsOnlyWhatNoPersonChose(t *testing.T) {
	cases := []struct {
		table, id string
		want      bool
	}{
		{"appkv", "cashflux:sampleActive", true},
		{"appkv", "cashflux:notify:lastSeen", true},
		{"appkv", "cashflux:wins-seen", true},
		{"appkv", "cashflux:subs:confirmed", false},
		{"appkv", "cashflux:wb-graph", false},
		{"appkv", "txn:colwidths", false},
		{"settingskv", "cashflux:prefs", false},
		{"settingskv", "cashflux:learn-tally", true},
		{"appkv", "cashflux:learn-tally", false},
		{"settingskv", "cashflux:notify:lastSeen", false},
		{"settings", "app", false},
		{"accounts", "cashflux:wins-seen", false},
	}
	for _, tc := range cases {
		if got := AppBookkeeping(tc.table, tc.id); got != tc.want {
			t.Errorf("AppBookkeeping(%q, %q) = %v, want %v", tc.table, tc.id, got, tc.want)
		}
	}
}
