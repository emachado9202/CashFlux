// SPDX-License-Identifier: MIT

package appstate

import (
	"reflect"
	"testing"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

func TestBankStreamPositionStartsUnknownAndKeepsTheLargest(t *testing.T) {
	cases := []struct {
		name   string
		writes []int64
		want   bankfeed.StreamPosition
		keys   []string
	}{
		{name: "nothing recorded", want: bankfeed.StreamPosition{}},
		{name: "one position", writes: []int64{1}, want: bankfeed.StreamPosition{Seq: 1, Known: true},
			keys: []string{BankSeqPrefix + "enr_1:1"}},
		{name: "moving on removes the older record", writes: []int64{1, 2, 5}, want: bankfeed.StreamPosition{Seq: 5, Known: true},
			keys: []string{BankSeqPrefix + "enr_1:5"}},
		{name: "a smaller position never moves it back", writes: []int64{5, 3}, want: bankfeed.StreamPosition{Seq: 5, Known: true},
			keys: []string{BankSeqPrefix + "enr_1:5"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := bankApp(t)
			for _, seq := range c.writes {
				if err := a.RecordBankStreamPosition("enr_1", seq); err != nil {
					t.Fatal(err)
				}
			}
			got, err := a.BankStreamPosition("enr_1")
			if err != nil || got != c.want {
				t.Fatalf("position = %+v, %v; want %+v", got, err, c.want)
			}
			var keys []string
			for k := range records(t, a, "appkv") {
				keys = append(keys, k)
			}
			if !reflect.DeepEqual(keys, c.keys) {
				t.Fatalf("records = %v, want %v", keys, c.keys)
			}
		})
	}
}

func TestBankStreamPositionsOfOtherLoginsAreSeparate(t *testing.T) {
	a := bankApp(t)
	if err := a.RecordBankStreamPosition("enr_1", 4); err != nil {
		t.Fatal(err)
	}
	if err := a.RecordBankStreamPosition("enr_10", 9); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.BankStreamPosition("enr_1"); got.Seq != 4 {
		t.Fatalf("enr_1 = %+v", got)
	}
	if got, _ := a.BankStreamPosition("enr_10"); got.Seq != 9 {
		t.Fatalf("enr_10 = %+v", got)
	}
}

func TestDevicesRecordingPositionsWriteRecordsThatMergeWithoutAClash(t *testing.T) {
	devA, devB := bankApp(t), bankApp(t)
	for _, d := range []*App{devA, devB} {
		if err := d.RecordBankStreamPosition("enr_1", 2); err != nil {
			t.Fatal(err)
		}
	}
	if a, b := records(t, devA, "appkv"), records(t, devB, "appkv"); !reflect.DeepEqual(a, b) {
		t.Fatalf("the same position differs between devices:\n%v\n%v", a, b)
	}
	// B then records 3 while A still holds 2: two records, never two values of
	// one, and after the merge both read 3.
	if err := devB.RecordBankStreamPosition("enr_1", 3); err != nil {
		t.Fatal(err)
	}
	value, ok, err := devB.Store().GetKV(bankSeqKey("enr_1", 3))
	if err != nil || !ok {
		t.Fatal("record missing")
	}
	if err := devA.Store().SetKV(bankSeqKey("enr_1", 3), value); err != nil {
		t.Fatal(err)
	}
	if got, _ := devA.BankStreamPosition("enr_1"); got.Seq != 3 {
		t.Fatalf("merged position = %+v", got)
	}
}

func TestRecordBankStreamPositionRefusesAnUnreadableLogin(t *testing.T) {
	a := bankApp(t)
	for _, id := range []string{"", "  ", "a:b"} {
		if err := a.RecordBankStreamPosition(id, 1); err == nil {
			t.Fatalf("login %q accepted", id)
		}
	}
}
