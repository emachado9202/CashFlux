// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/airoute"
	"github.com/monstercameron/CashFlux/internal/store"
)

func TestClaudeModelsTakeTheThinkingLevel(t *testing.T) {
	for _, m := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "gpt-5.5", "o4-mini"} {
		if !reasoningModel(m) {
			t.Errorf("reasoningModel(%q) = false; the thinking level would be dropped", m)
		}
	}
	if reasoningModel("gpt-4o-mini") {
		t.Error("gpt-4o-mini is not a reasoning model")
	}
}

func TestKeyExplainerQuotesTheSelectedProvider(t *testing.T) {
	claude := store.Settings{AIProvider: "anthropic", OpenAIBaseURL: "http://localhost:11434/v1"}
	if got := keyExplainerBaseURL(airoute.Resolve(claude), claude); got != "https://api.anthropic.com" {
		t.Errorf("Claude explainer base = %q", got)
	}
	openai := store.Settings{OpenAIBaseURL: "http://localhost:11434/v1"}
	if got := keyExplainerBaseURL(airoute.Resolve(openai), openai); got != "http://localhost:11434/v1" {
		t.Errorf("OpenAI explainer base = %q", got)
	}
}
