// SPDX-License-Identifier: MIT

package appstate

import (
	"encoding/json"
	"testing"

	"github.com/monstercameron/CashFlux/internal/store"
)

// aiKeyKinds lists the device-scoped AI keys. Every export and import rule is
// checked for each, so the Claude key can never be handled differently from the
// OpenAI key.
var aiKeyKinds = []struct {
	name string
	set  func(*store.Settings, string)
	get  func(store.Settings) string
}{
	{"OpenAI", func(s *store.Settings, k string) { s.OpenAIKey = k }, func(s store.Settings) string { return s.OpenAIKey }},
	{"Anthropic", func(s *store.Settings, k string) { s.AnthropicKey = k }, func(s store.Settings) string { return s.AnthropicKey }},
}

func TestAIKeysRoundTripTheSameWay(t *testing.T) {
	for _, kind := range aiKeyKinds {
		t.Run(kind.name, func(t *testing.T) {
			a, err := New(nil, false)
			if err != nil {
				t.Fatal(err)
			}
			ds := store.EmptyDataset()
			ds.Settings.AIProvider = "anthropic"
			ds.Settings.AnthropicModel = "claude-opus-5-5"
			kind.set(&ds.Settings, "device-secret")
			if err := a.Store().Load(ds); err != nil {
				t.Fatal(err)
			}

			exports := map[string]func() ([]byte, error){
				"manual":              a.ExportJSON,
				"redacted":            a.ExportJSONRedacted,
				"with blobs":          a.ExportJSONWithBlobs,
				"redacted with blobs": a.ExportJSONRedactedWithBlobs,
			}
			for name, export := range exports {
				data, err := export()
				if err != nil {
					t.Fatalf("%s export: %v", name, err)
				}
				var got struct {
					Settings store.Settings `json:"settings"`
				}
				if err := json.Unmarshal(data, &got); err != nil {
					t.Fatal(err)
				}
				if k := kind.get(got.Settings); k != "" {
					t.Errorf("%s export carries the %s key %q", name, kind.name, k)
				}
				if got.Settings.AIProvider != "anthropic" || got.Settings.AnthropicModel != "claude-opus-5-5" {
					t.Errorf("%s export lost the household's provider choice: %+v", name, got.Settings)
				}
			}
			sqliteData, err := a.ExportSQLite()
			if err != nil {
				t.Fatal(err)
			}
			if exported, err := store.ImportSQLiteFile(sqliteData); err != nil || kind.get(exported.Settings) != "" {
				t.Errorf("SQLite export carries the %s key (err %v)", kind.name, err)
			}

			// A legacy snapshot that still holds the key is cleaned before it leaves.
			legacy := store.EmptyDataset()
			kind.set(&legacy.Settings, "legacy-secret")
			committed, err := store.Export(legacy)
			if err != nil {
				t.Fatal(err)
			}
			complete, err := a.CompleteArtifactSnapshot(committed)
			if err != nil {
				t.Fatal(err)
			}
			if cleaned, err := store.Import(complete); err != nil || kind.get(cleaned.Settings) != "" {
				t.Errorf("completed snapshot carries the %s key (err %v)", kind.name, err)
			}

			// Imports always keep this device's key and never adopt an incoming one.
			incoming := store.EmptyDataset()
			kind.set(&incoming.Settings, "imported-attacker-key")
			jsonData, err := store.Export(incoming)
			if err != nil {
				t.Fatal(err)
			}
			for name, importDataset := range map[string]func(*App, []byte) error{
				"JSON":            (*App).ImportJSON,
				"JSON with blobs": (*App).ImportJSONWithBlobs,
			} {
				if err := importDataset(a, jsonData); err != nil {
					t.Fatalf("%s import: %v", name, err)
				}
				if got := kind.get(a.Settings()); got != "device-secret" {
					t.Errorf("%s import: %s key = %q, want this device's", name, kind.name, got)
				}
			}
			empty, err := New(nil, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := empty.ImportJSON(jsonData); err != nil {
				t.Fatal(err)
			}
			if got := kind.get(empty.Settings()); got != "" {
				t.Errorf("a device with no %s key adopted the imported one: %q", kind.name, got)
			}
		})
	}
}

func TestReadOnlyMembersMayChangeOnlyTheirOwnAISettings(t *testing.T) {
	base := store.Settings{BaseCurrency: "USD"}
	personal := base
	personal.AIProvider = "anthropic"
	personal.AnthropicKey = "k"
	personal.AnthropicModel = "claude-opus-5-5"
	personal.AnthropicFastModel = "claude-sonnet-5-5"
	personal.OpenAIFastModel = "gpt-5.4-mini"
	a, _ := json.Marshal(householdSettings(base))
	b, _ := json.Marshal(householdSettings(personal))
	if string(a) != string(b) {
		t.Fatalf("per-person AI settings counted as a household change:\n%s\n%s", a, b)
	}
}

// TestAIProviderSettingsSurviveExportAndImport proves the household's provider
// and model choices (which, unlike keys, belong to the data) round-trip through
// JSON and SQLite.
func TestAIProviderSettingsSurviveExportAndImport(t *testing.T) {
	want := store.Settings{
		AIProvider: "anthropic", AnthropicModel: "claude-next", AnthropicFastModel: "claude-quick",
		OpenAIModel: "gpt-6.2-sol", OpenAIFastModel: "gpt-6-luna",
	}
	check := func(path string, got store.Settings) {
		t.Helper()
		if got.AIProvider != want.AIProvider || got.AnthropicModel != want.AnthropicModel ||
			got.AnthropicFastModel != want.AnthropicFastModel || got.OpenAIModel != want.OpenAIModel ||
			got.OpenAIFastModel != want.OpenAIFastModel {
			t.Errorf("%s lost a provider setting: %+v", path, got)
		}
	}
	ds := store.EmptyDataset()
	ds.Settings.AIProvider, ds.Settings.AnthropicModel, ds.Settings.AnthropicFastModel = want.AIProvider, want.AnthropicModel, want.AnthropicFastModel
	ds.Settings.OpenAIModel, ds.Settings.OpenAIFastModel = want.OpenAIModel, want.OpenAIFastModel

	data, err := store.Export(ds)
	if err != nil {
		t.Fatal(err)
	}
	back, err := store.Import(data)
	if err != nil {
		t.Fatal(err)
	}
	check("JSON", back.Settings)

	a, err := New(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Store().Load(ds); err != nil {
		t.Fatal(err)
	}
	sqliteData, err := a.ExportSQLite()
	if err != nil {
		t.Fatal(err)
	}
	fromSQLite, err := store.ImportSQLiteFile(sqliteData)
	if err != nil {
		t.Fatal(err)
	}
	check("SQLite", fromSQLite.Settings)
}
