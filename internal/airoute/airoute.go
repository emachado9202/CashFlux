// SPDX-License-Identifier: MIT

// Package airoute resolves the household's AI settings into the one route every
// AI call uses: which provider answers, with which key, at which address, on
// which models. It is the single place that knows how the provider choice maps
// onto settings fields, so screens never branch on the provider — they pass the
// route's key, base URL and model to internal/ai, which dispatches on the base
// URL.
//
// Pure Go, no platform dependencies; unit-tested on native Go.
package airoute

import (
	"strings"

	"github.com/monstercameron/CashFlux/internal/aiprovider"
	"github.com/monstercameron/CashFlux/internal/store"
)

// Route is the resolved AI configuration for this device and person.
type Route struct {
	// Provider is aiprovider.ProviderOpenAI or aiprovider.ProviderAnthropic.
	Provider string
	// Key is the selected provider's API key ("" when none is set).
	Key string
	// BaseURL is where requests go. For OpenAI it honours the person's
	// OpenAI-compatible override; for Claude it is Anthropic's API.
	BaseURL string
	// Model is the main-tier model. It may be blank for OpenAI, in which case each
	// caller keeps its own default (see ModelOr); it is never blank for Claude.
	Model string
	// FastModel is the cheap, fast tier the smart features start on.
	FastModel string
	// EscalationModel is the stronger model a smart call escalates to when the
	// fast answer is not good enough.
	EscalationModel string
	// Effort is the person's thinking level for main-tier calls ("" = default).
	Effort string
}

// openAIBaseURL is OpenAI's built-in endpoint.
func openAIBaseURL() string {
	p, _ := aiprovider.Get(aiprovider.ProviderOpenAI)
	return p.BaseURL
}

// claudeBaseURL is Anthropic's endpoint.
func claudeBaseURL() string {
	p, _ := aiprovider.Get(aiprovider.ProviderAnthropic)
	return p.BaseURL
}

// Resolve builds the route from settings. A blank or unknown provider means
// OpenAI with exactly the fields it always used, so households that never choose
// Claude see no change.
func Resolve(s store.Settings) Route {
	effort := strings.TrimSpace(s.OpenAIReasoningEffort)
	if aiprovider.NormalizeProvider(s.AIProvider) == aiprovider.ProviderAnthropic {
		main := firstNonBlank(s.AnthropicModel, aiprovider.DefaultMainModelID(aiprovider.ProviderAnthropic))
		return Route{
			Provider:        aiprovider.ProviderAnthropic,
			Key:             strings.TrimSpace(s.AnthropicKey),
			BaseURL:         claudeBaseURL(),
			Model:           main,
			FastModel:       firstNonBlank(s.AnthropicFastModel, aiprovider.DefaultFastModelID(aiprovider.ProviderAnthropic)),
			EscalationModel: main,
			Effort:          effort,
		}
	}
	return Route{
		Provider:        aiprovider.ProviderOpenAI,
		Key:             strings.TrimSpace(s.OpenAIKey),
		BaseURL:         aiprovider.ResolveBaseURL(s.OpenAIBaseURL, openAIBaseURL()),
		Model:           strings.TrimSpace(s.OpenAIModel),
		FastModel:       firstNonBlank(s.OpenAIFastModel, aiprovider.DefaultFastModelID(aiprovider.ProviderOpenAI)),
		EscalationModel: aiprovider.SmartEscalationModelID,
		Effort:          effort,
	}
}

// Claude reports whether Claude is the selected provider.
func (r Route) Claude() bool { return r.Provider == aiprovider.ProviderAnthropic }

// Accepts reports whether model plausibly belongs to the selected provider, so a
// model remembered from before a provider switch (a conversation's pick, say) is
// not sent to the wrong service: Claude takes only claude- ids, and OpenAI (or an
// OpenAI-compatible endpoint) takes anything else. A blank model is accepted —
// each caller substitutes its default.
func (r Route) Accepts(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return true
	}
	isClaude := strings.HasPrefix(model, "claude-")
	return isClaude == r.Claude()
}

// HasKey reports whether the selected provider has a key on this device.
func (r Route) HasKey() bool { return r.Key != "" }

// ProxyAllowed reports whether the server's AI proxy may answer for this route.
// The proxy speaks only OpenAI, so it never answers when Claude is selected.
func (r Route) ProxyAllowed() bool { return !r.Claude() }

// DefaultBaseURL is the provider's built-in address, ignoring the OpenAI
// override. It is for the call sites that have always used OpenAI's own endpoint
// regardless of the override; for Claude it is Anthropic's API.
func (r Route) DefaultBaseURL() string {
	if r.Claude() {
		return claudeBaseURL()
	}
	return openAIBaseURL()
}

// FallbackModels is the model list to offer while the live list is loading or
// unavailable: Claude's built-in pair, or nil for OpenAI (whose callers keep
// their own built-in list).
func (r Route) FallbackModels() []string {
	if r.Claude() {
		return []string{aiprovider.AnthropicMainModelID, aiprovider.AnthropicFastModelID}
	}
	return nil
}

// ModelOr returns the main-tier model, or fallback when none is configured (only
// possible for OpenAI).
func (r Route) ModelOr(fallback string) string {
	return firstNonBlank(r.Model, fallback)
}

// FastEffort is the thinking level for fast-tier calls: low for Claude (Sonnet
// 5.5's API default is high, which is not "fast"), and blank for OpenAI so its
// requests stay exactly as they were.
func (r Route) FastEffort() string {
	if r.Claude() {
		return string(aiprovider.EffortLow)
	}
	return ""
}

// EscalationEffort is the thinking level for an escalated smart call: the
// product policy holds escalation to low effort (capability, not effort). OpenAI
// requests stay as they were.
func (r Route) EscalationEffort() string {
	if r.Claude() {
		return string(aiprovider.EffortLow)
	}
	return ""
}

// ModelSetting returns the configured main model for the selected provider, as
// typed (possibly blank).
func ModelSetting(s store.Settings) string {
	if aiprovider.NormalizeProvider(s.AIProvider) == aiprovider.ProviderAnthropic {
		return s.AnthropicModel
	}
	return s.OpenAIModel
}

// SetModel stores a main-model choice on the selected provider's field, so a
// pick made while Claude is selected never lands in the OpenAI setting.
func SetModel(s *store.Settings, model string) {
	model = strings.TrimSpace(model)
	if aiprovider.NormalizeProvider(s.AIProvider) == aiprovider.ProviderAnthropic {
		s.AnthropicModel = model
		return
	}
	s.OpenAIModel = model
}

// FastModelSetting returns the configured fast model for the selected provider,
// as typed (possibly blank).
func FastModelSetting(s store.Settings) string {
	if aiprovider.NormalizeProvider(s.AIProvider) == aiprovider.ProviderAnthropic {
		return s.AnthropicFastModel
	}
	return s.OpenAIFastModel
}

// SetFastModel stores a fast-model choice on the selected provider's field.
func SetFastModel(s *store.Settings, model string) {
	model = strings.TrimSpace(model)
	if aiprovider.NormalizeProvider(s.AIProvider) == aiprovider.ProviderAnthropic {
		s.AnthropicFastModel = model
		return
	}
	s.OpenAIFastModel = model
}

// SetKey stores an API key on the selected provider's field.
func SetKey(s *store.Settings, key string) {
	key = strings.TrimSpace(key)
	if aiprovider.NormalizeProvider(s.AIProvider) == aiprovider.ProviderAnthropic {
		s.AnthropicKey = key
		return
	}
	s.OpenAIKey = key
}

func firstNonBlank(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
