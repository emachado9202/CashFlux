// SPDX-License-Identifier: MIT

package syncengine

import (
	"fmt"
	"testing"
)

func TestRecordKeyList(t *testing.T) {
	many := make([]RecordKey, 10)
	for i := range many {
		many[i] = RecordKey{Table: "transactions", ID: fmt.Sprintf("t%d", i)}
	}
	tests := []struct {
		name string
		keys []RecordKey
		want string
	}{
		{name: "none", keys: nil, want: ""},
		{name: "one", keys: []RecordKey{{Table: "appkv", ID: "cashflux:notify:feed"}}, want: "appkv/cashflux:notify:feed"},
		{name: "two", keys: []RecordKey{{Table: "appkv", ID: "a"}, {Table: "settingskv", ID: "b"}}, want: "appkv/a, settingskv/b"},
		{name: "past the limit", keys: many, want: "transactions/t0, transactions/t1, transactions/t2, transactions/t3, transactions/t4, transactions/t5, transactions/t6, transactions/t7 and 2 more"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := recordKeyList(tt.keys); got != tt.want {
				t.Fatalf("recordKeyList() = %q, want %q", got, tt.want)
			}
		})
	}
}
