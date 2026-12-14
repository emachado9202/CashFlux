// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"strings"
	"testing"

	"github.com/monstercameron/CashFlux/internal/aiprovider"
	"github.com/monstercameron/CashFlux/internal/prefs"
	"github.com/monstercameron/CashFlux/internal/uistate"
	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
	uic "github.com/monstercameron/GoWebComponents/v8/ui"
)

func TestAISettingsWithClaudeShowTheClaudeKeyAndSkipTheServer(t *testing.T) {
	pr := prefs.Default()
	pr.ServerURL, pr.ServerToken, pr.BackendDisabled = "https://ai-settings.test", "test-session", false
	var picked []string
	fixture := render.New(t)
	defer fixture.Cleanup()
	fixture.Render(Body(uic.CreateElement(func() uic.Node {
		return settingsAIPane(settingsRightProps{
			Pr: pr, AiKey: "", Provider: aiprovider.ProviderAnthropic,
			DefaultModel: aiprovider.AnthropicMainModelID, DefaultFastModel: aiprovider.AnthropicFastModelID,
			OnProvider: func(v string) { picked = append(picked, v) },
		})
	})))
	fixture.Stabilize()
	if findAppTestID(fixture, "input", "settings-ai-anthropic-key") == nil {
		t.Fatal("the Claude key field is missing")
	}
	if findAppTestID(fixture, "input", "settings-ai-device-key") != nil || findAppTestID(fixture, "input", "settings-ai-base-url") != nil {
		t.Fatal("Claude settings showed the OpenAI key or the OpenAI-compatible address")
	}
	link := findAppTestID(fixture, "a", "settings-ai-anthropic-key-link")
	if link == nil || link.Attr("href") != "https://console.anthropic.com/settings/keys" {
		t.Fatal("the Get a key link must point at the Anthropic Console")
	}
	text := fixture.Text()
	for _, want := range []string{uistate.T("settings.aiAnthropicKeyNote"), "Claude Opus 5.5", "Claude Sonnet 5.5", uistate.T("ai1.pipelineAnthropic")} {
		if !strings.Contains(text, want) {
			t.Fatalf("Claude settings omitted %q: %q", want, text)
		}
	}
	// A connected server must not take Claude requests: the pane shows the
	// direct route and Server mode cannot be chosen.
	if strings.Contains(text, uistate.T("settings.aiServerTitle")) {
		t.Fatal("Claude settings described the server route")
	}
	if srv := findAppTestID(fixture, "button", "settings-ai-mode-server"); srv == nil || srv.Attr("disabled") == "" && srv.Attr("aria-disabled") != "true" {
		t.Fatal("Server mode must be unavailable while Claude is selected")
	}
	openai := findAppTestID(fixture, "button", "settings-ai-provider-openai")
	if openai == nil || findAppTestID(fixture, "button", "settings-ai-provider-claude").Attr("aria-checked") != "true" {
		t.Fatal("provider choice is missing or does not show Claude selected")
	}
	openai.Click()
	if len(picked) != 1 || picked[0] != aiprovider.ProviderOpenAI {
		t.Fatalf("picked providers = %v", picked)
	}
}

// TestAISettingsKeyFieldFollowsTheProvider flips the provider under a mounted
// pane: the key field is the same input element, so it must show the newly
// selected provider's (empty) key rather than keep the other provider's.
func TestAISettingsKeyFieldFollowsTheProvider(t *testing.T) {
	var flip func()
	fixture := render.New(t)
	defer fixture.Cleanup()
	fixture.Render(Body(uic.CreateElement(func() uic.Node {
		provider := uic.UseState(aiprovider.ProviderOpenAI)
		flip = func() { provider.Set(aiprovider.ProviderAnthropic) }
		key := "sk-openai-device-key"
		if provider.Get() == aiprovider.ProviderAnthropic {
			key = ""
		}
		return settingsAIPane(settingsRightProps{Pr: prefs.Default(), AiKey: key, Provider: provider.Get(),
			DefaultModel: "gpt-6.2-sol", DefaultFastModel: "gpt-5.4-mini"})
	})))
	fixture.Stabilize()
	if in := findAppTestID(fixture, "input", "settings-ai-device-key"); in == nil || in.Attr("data-cf-value") != "sk-openai-device-key" {
		t.Fatal("the OpenAI key field should show the OpenAI key")
	}
	flip()
	fixture.Stabilize()
	in := findAppTestID(fixture, "input", "settings-ai-anthropic-key")
	if in == nil {
		t.Fatal("the Claude key field is missing after switching")
	}
	if got := in.Attr("data-cf-value"); got != "" {
		t.Fatalf("after switching to Claude the key field still shows %q", got)
	}
}
