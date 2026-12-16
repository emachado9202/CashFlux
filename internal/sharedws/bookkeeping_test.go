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
		{"appkv", "cashflux:visit:baseline", true},
		{"appkv", "cashflux:visit:lastOpen", true},
		{"settingskv", "cashflux:visit:baseline", false},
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

func TestAppBookkeepingFieldsLeaveThePersonsChoices(t *testing.T) {
	got := AppBookkeepingFields("settingskv", "cashflux:smart-settings")
	want := map[string]bool{"lastRun": true, "results": true}
	if len(got) != len(want) {
		t.Fatalf("AppBookkeepingFields = %v, want %v", got, want)
	}
	for _, f := range got {
		if !want[f] {
			t.Errorf("field %q is listed as bookkeeping", f)
		}
	}
	for _, tc := range []struct{ table, id string }{
		{"appkv", "cashflux:smart-settings"},
		{"settingskv", "cashflux:prefs"},
		{"settingskv", "cashflux:learn-tally"},
	} {
		if got := AppBookkeepingFields(tc.table, tc.id); got != nil {
			t.Errorf("AppBookkeepingFields(%q, %q) = %v, want nil", tc.table, tc.id, got)
		}
	}
}
