// SPDX-License-Identifier: MIT

package aiprovider

import "testing"

func TestNormalizeProvider(t *testing.T) {
	cases := map[string]string{
		"":            ProviderOpenAI,
		"openai":      ProviderOpenAI,
		"anthropic":   ProviderAnthropic,
		" Anthropic ": ProviderAnthropic,
		"cerebras":    ProviderOpenAI,
		"nonsense":    ProviderOpenAI,
	}
	for in, want := range cases {
		if got := NormalizeProvider(in); got != want {
			t.Errorf("NormalizeProvider(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAnthropicRegistryEntry(t *testing.T) {
	p, ok := Get(ProviderAnthropic)
	if !ok {
		t.Fatal("anthropic provider missing")
	}
	if p.BaseURL != "https://api.anthropic.com" {
		t.Errorf("base URL = %q, want the SDK base without /v1", p.BaseURL)
	}
	if !p.FreeText {
		t.Error("anthropic must accept free-text model ids")
	}
	want := map[string][2]int64{
		"claude-opus-5-5":   {400, 2000},
		"claude-sonnet-5-5": {200, 1000},
	}
	if len(p.Models) != len(want) {
		t.Fatalf("got %d curated models, want %d", len(p.Models), len(want))
	}
	for id, price := range want {
		m, ok := p.Model(id)
		if !ok {
			t.Errorf("model %s missing", id)
			continue
		}
		if m.InputCentsPerMTok != price[0] || m.OutputCentsPerMTok != price[1] {
			t.Errorf("%s priced %d/%d, want %d/%d", id, m.InputCentsPerMTok, m.OutputCentsPerMTok, price[0], price[1])
		}
		if !m.Caps.Vision || !m.Caps.ToolUse || !m.Caps.Streaming || m.Caps.Structured != StructuredJSONSchema {
			t.Errorf("%s capabilities incomplete: %+v", id, m.Caps)
		}
	}
	if got, ok := ForBaseURL("https://api.anthropic.com/"); !ok || got.ID != ProviderAnthropic {
		t.Errorf("ForBaseURL(anthropic) = %q, %v", got.ID, ok)
	}
}

func TestDefaultModelsPerProvider(t *testing.T) {
	cases := []struct {
		provider, main, fast string
	}{
		{"", "", SmartModelID},
		{ProviderOpenAI, "", "gpt-5.4-mini"},
		{ProviderAnthropic, "claude-opus-5-5", "claude-sonnet-5-5"},
	}
	for _, c := range cases {
		if got := DefaultMainModelID(c.provider); got != c.main {
			t.Errorf("DefaultMainModelID(%q) = %q, want %q", c.provider, got, c.main)
		}
		if got := DefaultFastModelID(c.provider); got != c.fast {
			t.Errorf("DefaultFastModelID(%q) = %q, want %q", c.provider, got, c.fast)
		}
	}
}

func TestSupportsRefusalFallback(t *testing.T) {
	cases := []struct {
		provider, model string
		want            bool
	}{
		{ProviderAnthropic, "claude-opus-5-5", true},
		{ProviderAnthropic, "claude-sonnet-5-5", true},
		{ProviderAnthropic, "claude-some-future-model", false},
		{ProviderAnthropic, "", false},
		{ProviderOpenAI, "gpt-5.5", false},
	}
	for _, c := range cases {
		if got := SupportsRefusalFallback(c.provider, c.model); got != c.want {
			t.Errorf("SupportsRefusalFallback(%q, %q) = %v, want %v", c.provider, c.model, got, c.want)
		}
	}
}

func TestPricedModel(t *testing.T) {
	cases := []struct {
		name, provider, model string
		wantID                string
		exact, ok             bool
	}{
		{"known claude", ProviderAnthropic, "claude-sonnet-5-5", "claude-sonnet-5-5", true, true},
		{"free-text claude priced at the most expensive", ProviderAnthropic, "claude-next", "claude-opus-5-5", false, true},
		{"known openai", ProviderOpenAI, "gpt-5.5", "gpt-5.5", true, true},
		{"unknown openai id is not guessed", ProviderOpenAI, "gpt-unknown", "", false, false},
		{"unknown provider", "nope", "x", "", false, false},
	}
	for _, c := range cases {
		m, exact, ok := PricedModel(c.provider, c.model)
		if ok != c.ok || exact != c.exact || m.ID != c.wantID {
			t.Errorf("%s: got (%q, exact=%v, ok=%v), want (%q, %v, %v)", c.name, m.ID, exact, ok, c.wantID, c.exact, c.ok)
		}
	}
}

func TestMostExpensiveModelSkipsUnpriced(t *testing.T) {
	p := Provider{Models: []Model{
		{ID: "unpriced"},
		{ID: "mid", InputCentsPerMTok: 300, OutputCentsPerMTok: 1000},
		{ID: "top", InputCentsPerMTok: 400, OutputCentsPerMTok: 1000},
		{ID: "cheap", InputCentsPerMTok: 10, OutputCentsPerMTok: 20},
	}}
	m, ok := p.MostExpensiveModel()
	if !ok || m.ID != "top" {
		t.Errorf("MostExpensiveModel = %q, %v; want top (tie on output broken by input)", m.ID, ok)
	}
	if _, ok := (Provider{Models: []Model{{ID: "free"}}}).MostExpensiveModel(); ok {
		t.Error("a provider with no priced model reported one")
	}
}
