// SPDX-License-Identifier: MIT

package airoute

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/store"
)

func TestResolve(t *testing.T) {
	cases := []struct {
		name string
		in   store.Settings
		want Route
	}{
		{
			name: "existing household stays on OpenAI unchanged",
			in:   store.Settings{OpenAIKey: " sk-o ", OpenAIModel: "gpt-6.2-sol", OpenAIReasoningEffort: "high", AnthropicKey: "sk-ant"},
			want: Route{Provider: "openai", Key: "sk-o", BaseURL: "https://api.openai.com/v1", Model: "gpt-6.2-sol",
				FastModel: "gpt-5.4-mini", EscalationModel: "gpt-5.5", Effort: "high"},
		},
		{
			name: "OpenAI override and custom fast model",
			in:   store.Settings{AIProvider: "openai", OpenAIBaseURL: "http://localhost:11434/v1/", OpenAIFastModel: "gpt-6-luna"},
			want: Route{Provider: "openai", BaseURL: "http://localhost:11434/v1", FastModel: "gpt-6-luna", EscalationModel: "gpt-5.5"},
		},
		{
			name: "Claude with defaults",
			in:   store.Settings{AIProvider: "anthropic", AnthropicKey: "sk-ant", OpenAIKey: "sk-o", OpenAIModel: "gpt-6.2-sol"},
			want: Route{Provider: "anthropic", Key: "sk-ant", BaseURL: "https://api.anthropic.com", Model: "claude-opus-5-5",
				FastModel: "claude-sonnet-5-5", EscalationModel: "claude-opus-5-5"},
		},
		{
			name: "Claude with typed models",
			in:   store.Settings{AIProvider: "anthropic", AnthropicModel: " claude-next ", AnthropicFastModel: "claude-haiku-5-5", OpenAIReasoningEffort: "low"},
			want: Route{Provider: "anthropic", BaseURL: "https://api.anthropic.com", Model: "claude-next",
				FastModel: "claude-haiku-5-5", EscalationModel: "claude-next", Effort: "low"},
		},
		{
			name: "unknown provider is OpenAI",
			in:   store.Settings{AIProvider: "mystery", OpenAIKey: "k"},
			want: Route{Provider: "openai", Key: "k", BaseURL: "https://api.openai.com/v1", FastModel: "gpt-5.4-mini", EscalationModel: "gpt-5.5"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Resolve(c.in); got != c.want {
				t.Errorf("Resolve =\n %+v\nwant\n %+v", got, c.want)
			}
		})
	}
}

func TestRouteHelpers(t *testing.T) {
	openai := Resolve(store.Settings{OpenAIKey: "k", OpenAIBaseURL: "http://localhost:1234/v1"})
	claude := Resolve(store.Settings{AIProvider: "anthropic"})
	if !openai.ProxyAllowed() || claude.ProxyAllowed() {
		t.Error("only OpenAI routes may use the server proxy")
	}
	if !openai.HasKey() || claude.HasKey() {
		t.Error("HasKey must reflect the selected provider's key")
	}
	if openai.DefaultBaseURL() != "https://api.openai.com/v1" || claude.DefaultBaseURL() != "https://api.anthropic.com" {
		t.Errorf("DefaultBaseURL = %q / %q", openai.DefaultBaseURL(), claude.DefaultBaseURL())
	}
	if openai.FastEffort() != "" || openai.EscalationEffort() != "" {
		t.Error("OpenAI requests must keep sending no effort")
	}
	if claude.FastEffort() != "low" || claude.EscalationEffort() != "low" {
		t.Error("Claude's fast and escalated calls run at low effort")
	}
	if !openai.Accepts("gpt-6.2-sol") || openai.Accepts("claude-opus-5-5") || !openai.Accepts("") {
		t.Error("OpenAI route must refuse Claude ids and accept the rest")
	}
	if !claude.Accepts("Claude-Sonnet-5-5") || claude.Accepts("gpt-5.5") || !claude.Accepts("") {
		t.Error("Claude route must accept only claude- ids")
	}
	if openai.FallbackModels() != nil || len(claude.FallbackModels()) != 2 || claude.FallbackModels()[0] != "claude-opus-5-5" {
		t.Error("only Claude supplies its own fallback model list")
	}
	if openai.ModelOr("gpt-6.2-sol") != "gpt-6.2-sol" || claude.ModelOr("x") != "claude-opus-5-5" {
		t.Error("ModelOr fallback wrong")
	}
}

func TestSettersWriteTheSelectedProvider(t *testing.T) {
	s := store.Settings{OpenAIModel: "gpt-6.2-sol", OpenAIKey: "sk-o"}
	s.AIProvider = "anthropic"
	SetModel(&s, " claude-opus-5-5 ")
	SetFastModel(&s, "claude-sonnet-5-5")
	SetKey(&s, " sk-ant ")
	if s.OpenAIModel != "gpt-6.2-sol" || s.OpenAIKey != "sk-o" || s.OpenAIFastModel != "" {
		t.Errorf("a Claude pick leaked into the OpenAI settings: %+v", s)
	}
	if s.AnthropicModel != "claude-opus-5-5" || s.AnthropicFastModel != "claude-sonnet-5-5" || s.AnthropicKey != "sk-ant" {
		t.Errorf("Claude settings = %+v", s)
	}
	if ModelSetting(s) != "claude-opus-5-5" || FastModelSetting(s) != "claude-sonnet-5-5" {
		t.Error("getters must read the selected provider")
	}
	s.AIProvider = ""
	SetModel(&s, "gpt-6.1-terra")
	SetFastModel(&s, "gpt-6-luna")
	SetKey(&s, "sk-o2")
	if s.OpenAIModel != "gpt-6.1-terra" || s.OpenAIFastModel != "gpt-6-luna" || s.OpenAIKey != "sk-o2" || s.AnthropicKey != "sk-ant" {
		t.Errorf("switching back lost or crossed keys: %+v", s)
	}
	if ModelSetting(s) != "gpt-6.1-terra" || FastModelSetting(s) != "gpt-6-luna" {
		t.Error("getters must read the selected provider")
	}
}
