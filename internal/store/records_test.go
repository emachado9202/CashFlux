// SPDX-License-Identifier: MIT

package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/monstercameron/CashFlux/internal/domain"
)

func recordsFixture(t *testing.T) *SQLiteStore {
	t.Helper()
	db, err := NewMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.PutAccount(domain.Account{ID: "acc-1", Name: "Checking", Class: domain.ClassAsset, Type: domain.AccountType("checking"), Currency: "USD"}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutCategory(domain.Category{ID: "cat-1", Name: "Groceries", Kind: domain.CategoryKind("expense")}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSettingKV("cashflux:prefs", `{"theme":"dark"}`); err != nil {
		t.Fatal(err)
	}
	if err := db.PutSettings(Settings{BaseCurrency: "USD", OpenAIKey: "sk-secret"}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestRecordsMatchCapturedImagesAndRedactTheKey(t *testing.T) {
	db := recordsFixture(t)
	rows, err := db.Records()
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]json.RawMessage{}
	for _, r := range rows {
		byKey[r.Table+"/"+r.ID] = r.Value
	}
	if _, ok := byKey["accounts/acc-1"]; !ok {
		t.Fatalf("account row missing: %v", rows)
	}
	if string(byKey["settingskv/cashflux:prefs"]) != `"{\"theme\":\"dark\"}"` {
		t.Fatalf("kv row = %s", byKey["settingskv/cashflux:prefs"])
	}
	for k, v := range byKey {
		if k[:9] == "settings/" && json.Valid(v) && string(v) != "" && containsKey(v) {
			t.Fatalf("settings row leaks the OpenAI key: %s", v)
		}
	}
	before, _ := db.ChangeCursor()
	if err := db.PutAccount(domain.Account{ID: "acc-2", Name: "Savings", Class: domain.ClassAsset, Type: domain.AccountType("savings"), Currency: "USD"}); err != nil {
		t.Fatal(err)
	}
	after, _ := db.ChangeCursor()
	page, err := db.CaptureChanges(before, after, 10)
	if err != nil || len(page.Changes) != 1 {
		t.Fatalf("capture = %+v %v", page, err)
	}
	rows, _ = db.Records()
	for _, r := range rows {
		if r.Table == "accounts" && r.ID == "acc-2" && string(r.Value) != string(page.Changes[0].After) {
			t.Fatalf("record %s differs from captured %s", r.Value, page.Changes[0].After)
		}
	}
}

func containsKey(v json.RawMessage) bool {
	var s Settings
	return json.Unmarshal(v, &s) == nil && s.OpenAIKey != ""
}

func TestRecordsDatasetRoundTrip(t *testing.T) {
	db := recordsFixture(t)
	rows, err := db.Records()
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := RecordsDataset(rows)
	if err != nil {
		t.Fatal(err)
	}
	again, err := DatasetRecords(dataset)
	if err != nil {
		t.Fatal(err)
	}
	if diff := DiffRecords(rows, again); len(diff) != 0 {
		t.Fatalf("round trip changed records: %+v", diff)
	}
}

func TestDiffRecords(t *testing.T) {
	row := func(table, id, v string) RecordRow { return RecordRow{Table: table, ID: id, Value: json.RawMessage(v)} }
	tests := []struct {
		name          string
		before, after []RecordRow
		want          []RecordChange
	}{
		{name: "identical", before: []RecordRow{row("a", "1", `{"x":1}`)}, after: []RecordRow{row("a", "1", `{"x":1}`)}},
		{name: "re-encoded equal", before: []RecordRow{row("a", "1", `{"x":1,"y":2}`)}, after: []RecordRow{row("a", "1", `{"y":2, "x":1}`)}},
		{name: "edit", before: []RecordRow{row("a", "1", `{"x":1}`)}, after: []RecordRow{row("a", "1", `{"x":2}`)},
			want: []RecordChange{{Table: "a", ID: "1", Before: json.RawMessage(`{"x":1}`), After: json.RawMessage(`{"x":2}`)}}},
		{name: "create and delete in key order", before: []RecordRow{row("b", "2", `{}`)}, after: []RecordRow{row("a", "1", `{}`)},
			want: []RecordChange{{Table: "a", ID: "1", After: json.RawMessage(`{}`)}, {Table: "b", ID: "2", Before: json.RawMessage(`{}`)}}},
		{name: "big numbers are not rounded", before: []RecordRow{row("a", "1", `{"n":100000000000000000001}`)}, after: []RecordRow{row("a", "1", `{"n":100000000000000000000}`)},
			want: []RecordChange{{Table: "a", ID: "1", Before: json.RawMessage(`{"n":100000000000000000001}`), After: json.RawMessage(`{"n":100000000000000000000}`)}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := DiffRecords(tc.before, tc.after)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("DiffRecords = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestReplayChangesIfCurrent(t *testing.T) {
	v := func(s string) json.RawMessage { return json.RawMessage(s) }
	tests := []struct {
		name    string
		change  RecordChange
		wantErr bool
		want    string
	}{
		{name: "before matches", change: RecordChange{Table: "settingskv", ID: "k", Before: v(`"one"`), After: v(`"two"`)}, want: "two"},
		{name: "already applied", change: RecordChange{Table: "settingskv", ID: "k", Before: v(`"zero"`), After: v(`"one"`)}, want: "one"},
		{name: "changed here", change: RecordChange{Table: "settingskv", ID: "k", Before: v(`"zero"`), After: v(`"two"`)}, wantErr: true, want: "one"},
		{name: "expected absent", change: RecordChange{Table: "settingskv", ID: "k", After: v(`"two"`)}, wantErr: true, want: "one"},
		{name: "delete when current", change: RecordChange{Table: "settingskv", ID: "k", Before: v(`"one"`)}, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, err := NewMemory()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if err := db.SetSettingKV("k", "one"); err != nil {
				t.Fatal(err)
			}
			err = db.ReplayChangesIfCurrent([]RecordChange{tc.change})
			if tc.wantErr != (err != nil) || (tc.wantErr && !errors.Is(err, ErrRecordChanged)) {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			got, _, _ := db.GetSettingKV("k")
			if got != tc.want {
				t.Fatalf("value = %q, want %q", got, tc.want)
			}
		})
	}
}
