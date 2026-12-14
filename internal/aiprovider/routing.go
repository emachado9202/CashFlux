// SPDX-License-Identifier: MIT

package aiprovider

import "strings"

// The two providers a person can choose between in Settings → AI. Every other
// registry entry is reachable only through an OpenAI-compatible base URL override.
const (
	// ProviderOpenAI is the default provider, kept for every existing household.
	ProviderOpenAI = "openai"
	// ProviderAnthropic is Claude, called through Anthropic's own Messages API.
	ProviderAnthropic = "anthropic"
)

// Claude defaults. Both are only starting points: the main and fast model ids are
// free-text settings, so a newer model can be picked without a release.
const (
	// AnthropicMainModelID is the default Claude model for the main tier
	// (assistant, insights, imports).
	AnthropicMainModelID = "claude-opus-5-5"
	// AnthropicFastModelID is the default Claude model for the fast, cheap tier —
	// the role SmartModelID plays for OpenAI.
	AnthropicFastModelID = "claude-sonnet-5-5"
)

// NormalizeProvider maps a stored provider choice to a known provider id. Blank
// and unrecognised values mean OpenAI, so a dataset saved before the choice
// existed behaves exactly as it did.
func NormalizeProvider(id string) string {
	if strings.EqualFold(strings.TrimSpace(id), ProviderAnthropic) {
		return ProviderAnthropic
	}
	return ProviderOpenAI
}

// DefaultMainModelID is the main-tier model used when the person has not picked
// one. For OpenAI it is blank: each OpenAI call site keeps the default it already
// had, so choosing nothing changes nothing for existing households.
func DefaultMainModelID(provider string) string {
	if NormalizeProvider(provider) == ProviderAnthropic {
		return AnthropicMainModelID
	}
	return ""
}

// DefaultFastModelID is the fast-tier model used when the person has not picked
// one: gpt-5.4-mini for OpenAI (unchanged) and Claude Sonnet 5.5 for Anthropic.
func DefaultFastModelID(provider string) string {
	if NormalizeProvider(provider) == ProviderAnthropic {
		return AnthropicFastModelID
	}
	return SmartModelID
}

// SupportsRefusalFallback reports whether a model is known to accept the
// server-side refusal fallback opt-in. Only curated models carry the capability;
// a free-text id the registry does not know returns false.
func SupportsRefusalFallback(provider, model string) bool {
	p, ok := Get(NormalizeProvider(provider))
	if !ok {
		return false
	}
	m, ok := p.Model(strings.TrimSpace(model))
	return ok && m.Caps.RefusalFallback
}

// MostExpensiveModel returns the curated model with the highest output price (and
// then the highest input price), ignoring unpriced models. ok is false when the
// provider has no priced model.
func (p Provider) MostExpensiveModel() (Model, bool) {
	var best Model
	found := false
	for _, m := range p.Models {
		if m.InputCentsPerMTok <= 0 && m.OutputCentsPerMTok <= 0 {
			continue
		}
		if !found || m.OutputCentsPerMTok > best.OutputCentsPerMTok ||
			(m.OutputCentsPerMTok == best.OutputCentsPerMTok && m.InputCentsPerMTok > best.InputCentsPerMTok) {
			best, found = m, true
		}
	}
	return best, found
}

// PricedModel returns the pricing to use for a model id on a provider. A curated
// model is priced as listed (exact=true). Any other id on a provider that accepts
// free-text models is priced at that provider's most expensive curated model
// (exact=false): over-estimating keeps the monthly spend cap protective, where
// under-estimating would let an unknown model spend past it. ok is false when the
// provider is unknown, does not accept free-text ids, or has no priced model.
func PricedModel(provider, model string) (m Model, exact, ok bool) {
	p, found := Get(provider)
	if !found {
		return Model{}, false, false
	}
	if m, found := p.Model(strings.TrimSpace(model)); found {
		return m, true, true
	}
	if !p.FreeText {
		return Model{}, false, false
	}
	m, ok = p.MostExpensiveModel()
	return m, false, ok
}
