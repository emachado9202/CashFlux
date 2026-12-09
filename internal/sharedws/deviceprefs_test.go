// SPDX-License-Identifier: MIT

package sharedws

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncengine"
)

func TestLocalizeDevicePrefs(t *testing.T) {
	cases := []struct {
		name, remote, local string
		want                map[string]any
	}{
		{
			name:   "device fields come from this device, others stay remote",
			remote: `{"theme":"dark","weekStart":"monday","serverMode":"hosted","connectionSegment":"a","aiDisabled":true}`,
			local:  `{"theme":"light","serverMode":"self","serverUrl":"https://mine","backendDisabled":false}`,
			want:   map[string]any{"theme": "dark", "weekStart": "monday", "serverMode": "self", "serverUrl": "https://mine", "backendDisabled": false},
		},
		{
			name:   "fields this device does not set are removed",
			remote: `{"theme":"dark","aiProxyDisabled":true,"serverToken":"theirs"}`,
			local:  `{}`,
			want:   map[string]any{"theme": "dark"},
		},
		{
			name:   "empty local preferences",
			remote: `{"theme":"dark","connectionSegment":"b"}`,
			local:  "",
			want:   map[string]any{"theme": "dark"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LocalizeDevicePrefs(tc.remote, tc.local)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal([]byte(got), &fields); err != nil {
				t.Fatal(err)
			}
			if len(fields) != len(tc.want) {
				t.Fatalf("got %v, want %v", fields, tc.want)
			}
			for k, v := range tc.want {
				if fields[k] != v {
					t.Fatalf("%s = %v, want %v (all: %v)", k, fields[k], v, fields)
				}
			}
		})
	}
	if got, err := LocalizeDevicePrefs("", `{"serverUrl":"x"}`); err != nil || got != "" {
		t.Fatalf("empty remote = %q, %v", got, err)
	}
	// An unreadable record in someone else's copy is replaced by this
	// device's own preferences, never applied as sent.
	mine := `{"serverUrl":"https://mine.example","theme":"dark"}`
	for _, remote := range []string{"not json", "null", `"a string"`} {
		if got, err := LocalizeDevicePrefs(remote, mine); err != nil || got != mine {
			t.Fatalf("unreadable remote %q = %q, %v; want this device's own", remote, got, err)
		}
	}
	if _, err := LocalizeDevicePrefs(`{"serverUrl":"https://theirs.example"}`, "not json"); err == nil {
		t.Fatal("unreadable local preferences were accepted")
	}
}

// Two people's copies that differ only in device preferences compare equal
// once localized, which is what stops their devices republishing.
func TestLocalizedCopiesConverge(t *testing.T) {
	ds := store.EmptyDataset()
	ds.SettingsKV = map[string]string{PrefsSettingKey: `{"theme":"dark","serverMode":"hosted","connectionSegment":"owner"}`}
	owner, err := store.Export(ds)
	if err != nil {
		t.Fatal(err)
	}
	guestPrefs := `{"theme":"dark","serverMode":"self","connectionSegment":"guest"}`
	ds.SettingsKV[PrefsSettingKey] = guestPrefs
	guest, err := store.Export(ds)
	if err != nil {
		t.Fatal(err)
	}
	localized, err := LocalizeDatasetDevicePrefs(owner, guestPrefs)
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.Import(localized)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.Import(guest)
	if err != nil {
		t.Fatal(err)
	}
	var pa, pb map[string]any
	_ = json.Unmarshal([]byte(a.SettingsKV[PrefsSettingKey]), &pa)
	_ = json.Unmarshal([]byte(b.SettingsKV[PrefsSettingKey]), &pb)
	ja, _ := json.Marshal(pa)
	jb, _ := json.Marshal(pb)
	if string(ja) != string(jb) {
		t.Fatalf("localized owner copy %s, guest copy %s", ja, jb)
	}
	if unchanged, err := LocalizeDatasetDevicePrefs(guest, guestPrefs); err != nil || len(unchanged) == 0 {
		t.Fatalf("already-local copy: %v", err)
	}
}

func TestLocalizeBatchDevicePrefs(t *testing.T) {
	local := `{"theme":"light","serverMode":"self"}`
	remotePrefs, _ := json.Marshal(`{"theme":"dark","serverMode":"hosted","aiDisabled":true}`)
	batch := syncengine.ChangeBatch{
		Version: syncengine.BatchFormatVersion, ChangeID: "c1", WorkspaceID: "ws", DeviceID: "d",
		Kind: syncengine.BatchKindRecords, CreatedAt: time.Unix(1, 0).UTC(),
		Changes: []store.RecordChange{
			{Table: "settingskv", ID: PrefsSettingKey, After: remotePrefs},
			{Table: "settingskv", ID: "cashflux:other", After: json.RawMessage(`"x"`)},
		},
	}
	plain, err := batch.Encode()
	if err != nil {
		t.Fatal(err)
	}
	out, err := LocalizeBatchDevicePrefs(plain, local)
	if err != nil {
		t.Fatal(err)
	}
	got, err := syncengine.DecodeChangeBatch(out)
	if err != nil {
		t.Fatal(err)
	}
	var after string
	if err := json.Unmarshal(got.Changes[0].After, &after); err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	_ = json.Unmarshal([]byte(after), &fields)
	if fields["theme"] != "dark" || fields["serverMode"] != "self" || fields["aiDisabled"] != nil {
		t.Fatalf("localized preferences change = %v", fields)
	}
	if string(got.Changes[1].After) != `"x"` {
		t.Fatalf("other setting changed: %s", got.Changes[1].After)
	}

	other := batch
	other.Changes = []store.RecordChange{{Table: "accounts", ID: "a", After: json.RawMessage(`{"id":"a"}`)}}
	plainOther, _ := other.Encode()
	same, err := LocalizeBatchDevicePrefs(plainOther, local)
	if err != nil || string(same) != string(plainOther) {
		t.Fatalf("batch without preferences changed: %v", err)
	}
}
