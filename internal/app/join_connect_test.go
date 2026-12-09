// SPDX-License-Identifier: MIT

package app

import "testing"

func TestNextJoinConnect(t *testing.T) {
	tests := []struct {
		name  string
		facts joinConnectFacts
		want  joinConnectPlan
	}{
		{"first check turns sync on", joinConnectFacts{}, joinConnectPlan{Action: joinConnectEnable}},
		{"a failed attempt is retried", joinConnectFacts{Checks: 3}, joinConnectPlan{Action: joinConnectEnable}},
		{"sync on waits for the connection", joinConnectFacts{SyncOn: true, Checks: 2}, joinConnectPlan{Action: joinConnectWait}},
		{"a stale page reloads", joinConnectFacts{Stale: true}, joinConnectPlan{Action: joinConnectReload}},
		{"a stale page reloads again", joinConnectFacts{Stale: true, Reloads: 1, Checks: 1}, joinConnectPlan{Action: joinConnectReload}},
		{"reloads are bounded", joinConnectFacts{Stale: true, Reloads: joinConnectMaxReloads}, joinConnectPlan{Action: joinConnectWait, Message: "join.connectOtherTab"}},
		{"a long wait is explained and still retried", joinConnectFacts{Checks: joinConnectSlowAfter}, joinConnectPlan{Action: joinConnectEnable, Message: "join.connectSlow"}},
		{"a long wait for the connection is explained", joinConnectFacts{SyncOn: true, Checks: joinConnectSlowAfter + 5}, joinConnectPlan{Action: joinConnectWait, Message: "join.connectSlow"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextJoinConnect(tc.facts); got != tc.want {
				t.Fatalf("nextJoinConnect(%+v) = %+v, want %+v", tc.facts, got, tc.want)
			}
		})
	}
}
