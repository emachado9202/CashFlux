// SPDX-License-Identifier: MIT

package i18n

// Claude (Anthropic) as a second AI provider: the provider choice, the Claude
// key field and the fast-model setting on Settings → AI.
func init() {
	for key, value := range map[string]string{
		"ai1.providerRowTitle":               "AI provider",
		"ai1.providerRowHint":                "Choose which service answers. Each keeps its own key on this device, so switching never loses the other.",
		"ai1.providerAria":                   "AI provider",
		"ai1.providerOpenAI":                 "OpenAI",
		"ai1.providerClaude":                 "Claude",
		"ai1.providerSharedNote":             "This choice is shared with everyone in your household. Each device needs its own key for the provider you pick.",
		"ai1.modeServerOpenAIOnly":           "Your server's AI works only with OpenAI. With Claude selected, requests use your own Claude key.",
		"ai1.pipelineAnthropic":              "api.anthropic.com",
		"ai1.pipelineAnthropicSub":           "Anthropic API (Claude)",
		"settings.aiAnthropicKeyPlaceholder": "Claude API key (sk-ant-…)",
		"settings.aiAnthropicGetKey":         "Get a key",
		"settings.aiAnthropicKeyNote":        "A Claude API key comes from the Anthropic Console. A claude.ai subscription (Pro or Max) does not include API access, so it can't be used here.",
		"settings.aiKeyExplainerClaude":      "Powers assistant chat, insights, and receipt reading. Bring your own Anthropic API key — you pay Anthropic directly per use; CashFlux never charges for AI.",
		"settings.aiFastModel":               "Fast model",
		"settings.aiFastModelHint":           "Used first for quick smart suggestions; the main model steps in when a quick answer isn't good enough. Default: %s.",
		"settings.aiFastModelSearch":         "Search or type a model ID…",
	} {
		english[key] = value
	}
}
