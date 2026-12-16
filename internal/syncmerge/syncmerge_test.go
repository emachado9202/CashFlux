// SPDX-License-Identifier: MIT

package syncmerge

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/monstercameron/CashFlux/internal/syncconflict"
)

func raw(s string) json.RawMessage {
	if s == "" {
		return nil
	}
	return json.RawMessage(s)
}

func TestMerge(t *testing.T) {
	tests := []struct {
		name               string
		base, ours, theirs string
		want               string
		conflicting        []string
		kind               syncconflict.Kind
		ok                 bool
	}{
		{name: "nothing changed", base: `{"id":"a","n":1}`, ours: `{"id":"a","n":1}`, theirs: `{"id":"a","n":1}`, want: `{"id":"a","n":1}`, ok: true},
		{name: "only theirs changed", base: `{"id":"a","n":1}`, ours: `{"id":"a","n":1}`, theirs: `{"id":"a","n":2}`, want: `{"id":"a","n":2}`, ok: true},
		{name: "only ours changed", base: `{"id":"a","n":1}`, ours: `{"id":"a","n":3}`, theirs: `{"id":"a","n":1}`, want: `{"id":"a","n":3}`, ok: true},
		{name: "disjoint fields", base: `{"id":"a","name":"Rent","limit":100}`, ours: `{"id":"a","name":"Housing","limit":100}`, theirs: `{"id":"a","name":"Rent","limit":250}`, want: `{"id":"a","name":"Housing","limit":250}`, ok: true},
		{name: "same field same value", base: `{"id":"a","n":1,"m":1}`, ours: `{"id":"a","n":5,"m":1}`, theirs: `{"id":"a","n":5,"m":2}`, want: `{"id":"a","n":5,"m":2}`, ok: true},
		{name: "same field different values", base: `{"id":"a","n":1,"m":1}`, ours: `{"id":"a","n":5,"m":1}`, theirs: `{"id":"a","n":6,"m":2}`, want: `{"id":"a","n":1,"m":2}`, conflicting: []string{"n"}, kind: syncconflict.KindEditEdit},
		{name: "field added on one side", base: `{"id":"a"}`, ours: `{"id":"a","note":"x"}`, theirs: `{"id":"a","n":2}`, want: `{"id":"a","note":"x","n":2}`, ok: true},
		{name: "field removed on one side, edited on the other", base: `{"id":"a","note":"x"}`, ours: `{"id":"a"}`, theirs: `{"id":"a","note":"y"}`, want: `{"id":"a","note":"x"}`, conflicting: []string{"note"}, kind: syncconflict.KindEditEdit},
		{name: "field removed on one side only", base: `{"id":"a","note":"x","n":1}`, ours: `{"id":"a","n":1}`, theirs: `{"id":"a","note":"x","n":2}`, want: `{"id":"a","n":2}`, ok: true},
		{name: "delete vs edit", base: `{"id":"a","n":1}`, ours: ``, theirs: `{"id":"a","n":2}`, want: `{"id":"a","n":1}`, kind: syncconflict.KindDeleteEdit},
		{name: "edit vs delete", base: `{"id":"a","n":1}`, ours: `{"id":"a","n":2}`, theirs: ``, want: `{"id":"a","n":1}`, kind: syncconflict.KindEditDelete},
		{name: "delete vs untouched", base: `{"id":"a","n":1}`, ours: ``, theirs: `{"id":"a","n":1}`, want: ``, ok: true},
		{name: "untouched vs delete", base: `{"id":"a","n":1}`, ours: `{"id":"a","n":1}`, theirs: `null`, want: ``, ok: true},
		{name: "both deleted", base: `{"id":"a"}`, ours: ``, theirs: ``, want: ``, ok: true},
		{name: "create vs create same content", base: ``, ours: `{"id":"a","n":1}`, theirs: `{"n":1,"id":"a"}`, want: `{"n":1,"id":"a"}`, ok: true},
		{name: "create vs create different content", base: ``, ours: `{"id":"a","n":1,"x":true}`, theirs: `{"id":"a","n":2,"x":true}`, want: `{"id":"a","x":true}`, conflicting: []string{"n"}, kind: syncconflict.KindCreateCreate},
		{name: "create vs create field on one side only", base: ``, ours: `{"id":"a","note":"x"}`, theirs: `{"id":"a"}`, want: `{"id":"a"}`, conflicting: []string{"note"}, kind: syncconflict.KindCreateCreate},
		{name: "created only here", base: ``, ours: `{"id":"a"}`, theirs: ``, want: `{"id":"a"}`, ok: true},
		{name: "nested object is one value", base: `{"id":"a","o":{"x":1,"y":1}}`, ours: `{"id":"a","o":{"x":2,"y":1}}`, theirs: `{"id":"a","o":{"x":1,"y":2}}`, want: `{"id":"a","o":{"x":1,"y":1}}`, conflicting: []string{"o"}, kind: syncconflict.KindEditEdit},
		{name: "nested object key order ignored", base: `{"id":"a","o":{"x":1,"y":1}}`, ours: `{"id":"a","o":{"y":1,"x":1},"n":2}`, theirs: `{"id":"a","o":{"x":1,"y":1}}`, want: `{"id":"a","o":{"y":1,"x":1},"n":2}`, ok: true},
		{name: "array is one value", base: `{"id":"a","tags":["a"]}`, ours: `{"id":"a","tags":["a","b"]}`, theirs: `{"id":"a","tags":["a","c"]}`, want: `{"id":"a","tags":["a"]}`, conflicting: []string{"tags"}, kind: syncconflict.KindEditEdit},
		{name: "array same change", base: `{"id":"a","tags":["a"]}`, ours: `{"id":"a","tags":["a","b"]}`, theirs: `{"id":"a", "tags": ["a", "b"]}`, want: `{"id":"a", "tags": ["a", "b"]}`, ok: true},
		{name: "numbers keep their text", base: `{"n":1}`, ours: `{"n":1,"big":12345678901234567890}`, theirs: `{"n":2}`, want: `{"n":2,"big":12345678901234567890}`, ok: true},
		{name: "several conflicts are sorted", base: `{"z":0,"a":0}`, ours: `{"z":1,"a":1}`, theirs: `{"z":2,"a":2}`, want: `{"z":0,"a":0}`, conflicting: []string{"a", "z"}, kind: syncconflict.KindEditEdit},
		{name: "string-wrapped objects merge by field", base: `"{\"theme\":\"light\",\"week\":0}"`, ours: `"{\"theme\":\"dark\",\"week\":0}"`, theirs: `"{\"theme\":\"light\",\"week\":1}"`, want: `"{\"theme\":\"dark\",\"week\":1}"`, ok: true},
		{name: "plain strings conflict as a whole", base: `"light"`, ours: `"dark"`, theirs: `"blue"`, want: `"light"`, kind: syncconflict.KindEditEdit},
		{name: "object against string conflicts as a whole", base: `{"a":1}`, ours: `{"a":2}`, theirs: `"x"`, want: `{"a":1}`, kind: syncconflict.KindEditEdit},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Merge(raw(tc.base), raw(tc.ours), raw(tc.theirs))
			if got.OK != tc.ok || got.Kind != tc.kind || !reflect.DeepEqual(got.Conflicting, tc.conflicting) {
				t.Fatalf("Merge = ok %v kind %q fields %v, want ok %v kind %q fields %v", got.OK, got.Kind, got.Conflicting, tc.ok, tc.kind, tc.conflicting)
			}
			if !Equal(got.Merged, raw(tc.want)) {
				t.Fatalf("merged = %s, want %s", got.Merged, tc.want)
			}
		})
	}
}

func TestMergeKeepsOursFieldOrder(t *testing.T) {
	got := Merge(raw(`{"id":"a","b":1,"c":1}`), raw(`{"id":"a","b":2,"c":1}`), raw(`{"id":"a","b":1,"c":3,"d":4}`))
	if !got.OK || string(got.Merged) != `{"id":"a","b":2,"c":3,"d":4}` {
		t.Fatalf("merged = %s ok %v", got.Merged, got.OK)
	}
}

func TestMergeIsDeterministic(t *testing.T) {
	base, ours, theirs := raw(`{"a":1,"b":1,"c":1}`), raw(`{"a":2,"b":2,"c":1}`), raw(`{"a":3,"b":1,"c":4}`)
	first := Merge(base, ours, theirs)
	for i := 0; i < 50; i++ {
		next := Merge(base, ours, theirs)
		if string(next.Merged) != string(first.Merged) || !reflect.DeepEqual(next.Conflicting, first.Conflicting) {
			t.Fatalf("run %d differs: %s %v vs %s %v", i, next.Merged, next.Conflicting, first.Merged, first.Conflicting)
		}
	}
}

func TestResolveFields(t *testing.T) {
	ours, theirs := raw(`{"id":"a","n":5,"note":"mine","m":1}`), raw(`{"id":"a","n":6,"m":2}`)
	res := Merge(raw(`{"id":"a","n":1,"note":"old","m":1}`), ours, theirs)
	if res.OK || !reflect.DeepEqual(res.Conflicting, []string{"n", "note"}) {
		t.Fatalf("setup merge = %+v", res)
	}
	tests := []struct {
		name    string
		choices map[string]Side
		want    string
		err     bool
	}{
		{name: "mixed", choices: map[string]Side{"n": syncconflict.SideTheirs, "note": syncconflict.SideOurs}, want: `{"id":"a","n":6,"note":"mine","m":2}`},
		{name: "field absent on chosen side is removed", choices: map[string]Side{"n": syncconflict.SideOurs, "note": syncconflict.SideTheirs}, want: `{"id":"a","n":5,"m":2}`},
		{name: "missing choice", choices: map[string]Side{"n": syncconflict.SideOurs}, err: true},
		{name: "unknown side", choices: map[string]Side{"n": "mine", "note": syncconflict.SideOurs}, err: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveFields(res.Merged, ours, theirs, res.Conflicting, tc.choices)
			if tc.err {
				if !errors.Is(err, ErrIncompleteChoice) {
					t.Fatalf("err = %v, want ErrIncompleteChoice", err)
				}
				return
			}
			if err != nil || !Equal(got, raw(tc.want)) {
				t.Fatalf("ResolveFields = %s, %v; want %s", got, err, tc.want)
			}
		})
	}
}

func TestResolveFieldsStringWrapped(t *testing.T) {
	base, ours, theirs := raw(`"{\"theme\":\"light\"}"`), raw(`"{\"theme\":\"dark\"}"`), raw(`"{\"theme\":\"blue\"}"`)
	res := Merge(base, ours, theirs)
	if res.OK || !reflect.DeepEqual(res.Conflicting, []string{"theme"}) {
		t.Fatalf("merge = %+v", res)
	}
	got, err := ResolveFields(res.Merged, ours, theirs, res.Conflicting, map[string]Side{"theme": syncconflict.SideTheirs})
	if err != nil || !Equal(got, theirs) {
		t.Fatalf("ResolveFields = %s, %v", got, err)
	}
}

func TestResolveFieldsRejectsWholeRecordConflicts(t *testing.T) {
	if _, err := ResolveFields(nil, raw(`"a"`), raw(`"b"`), nil, map[string]Side{}); !errors.Is(err, ErrIncompleteChoice) {
		t.Fatalf("err = %v", err)
	}
}

func TestEqual(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{``, `null`, true},
		{`{"a":1,"b":2}`, `{"b":2, "a":1}`, true},
		{`[1,2]`, `[2,1]`, false},
		{`1.0`, `1`, false},
		{`{"a":1}`, ``, false},
		{`not json`, `not json`, true},
		{`not json`, `{"a":1}`, false},
	}
	for _, tc := range tests {
		if got := Equal(raw(tc.a), raw(tc.b)); got != tc.want {
			t.Errorf("Equal(%s, %s) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func FuzzMerge(f *testing.F) {
	seeds := [][3]string{
		{`{"a":1}`, `{"a":2}`, `{"a":3}`},
		{``, `{"a":1}`, `{"a":2}`},
		{`"{\"a\":1}"`, `"{\"a\":2}"`, `"{\"b\":1}"`},
		{`{"a":[1,{"b":2}]}`, `null`, `{"a":[]}`},
		{`{`, `}`, `"`},
	}
	for _, s := range seeds {
		f.Add(s[0], s[1], s[2])
	}
	f.Fuzz(func(t *testing.T, base, ours, theirs string) {
		res := Merge(raw(base), raw(ours), raw(theirs))
		again := Merge(raw(base), raw(ours), raw(theirs))
		if string(res.Merged) != string(again.Merged) || !reflect.DeepEqual(res.Conflicting, again.Conflicting) || res.Kind != again.Kind || res.OK != again.OK {
			t.Fatalf("merge is not deterministic")
		}
		if res.OK && (res.Kind != "" || len(res.Conflicting) > 0) {
			t.Fatalf("clean merge reported a conflict: %+v", res)
		}
		if !res.OK && res.Kind == "" {
			t.Fatalf("conflict without a kind: %+v", res)
		}
		if len(res.Conflicting) > 0 {
			choices := map[string]Side{}
			for _, f := range res.Conflicting {
				choices[f] = syncconflict.SideOurs
			}
			_, _ = ResolveFields(res.Merged, raw(ours), raw(theirs), res.Conflicting, choices)
		}
	})
}

func TestWithFieldAndField(t *testing.T) {
	got, err := WithField(raw(`{"id":"a","n":1}`), "id", raw(`"b"`))
	if err != nil || string(got) != `{"id":"b","n":1}` {
		t.Fatalf("WithField = %s, %v", got, err)
	}
	if v, ok := Field(got, "n"); !ok || string(v) != "1" {
		t.Fatalf("Field = %s, %v", v, ok)
	}
	if _, err := WithField(raw(`"x"`), "id", raw(`"b"`)); err == nil {
		t.Fatal("non-object accepted")
	}
	if _, ok := Field(raw(`{"a":1}`), "b"); ok {
		t.Fatal("missing field reported present")
	}
}

func TestKeepMissingFields(t *testing.T) {
	tests := []struct {
		name, record, from, want string
		fields                   []string
	}{
		{"adds a named missing field", `{"id":"a","name":"x"}`, `{"id":"a","name":"y","bankLink":{"p":1}}`, `{"id":"a","name":"x","bankLink":{"p":1}}`, []string{"bankLink"}},
		{"leaves an unnamed missing field out", `{"id":"a"}`, `{"id":"a","notes":"n"}`, `{"id":"a"}`, []string{"bankLink"}},
		{"keeps the record's own value", `{"id":"a","bankLink":{"p":2}}`, `{"id":"a","bankLink":{"p":1}}`, `{"id":"a","bankLink":{"p":2}}`, []string{"bankLink"}},
		{"no fields named", `{"id":"a"}`, `{"id":"a","bankLink":{"p":1}}`, `{"id":"a"}`, nil},
		{"string-wrapped records", `"{\"k\":1}"`, `"{\"k\":2,\"j\":3}"`, `"{\"k\":1,\"j\":3}"`, []string{"j"}},
		{"not an object", `[1]`, `{"a":1}`, `[1]`, []string{"a"}},
		{"different shapes", `{"a":1}`, `"{\"b\":2}"`, `{"a":1}`, []string{"b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := KeepMissingFields(json.RawMessage(tt.record), json.RawMessage(tt.from), tt.fields)
			if string(got) != tt.want && !Equal(got, json.RawMessage(tt.want)) {
				t.Fatalf("got %s, want %s", got, tt.want)
			}
		})
	}
}
