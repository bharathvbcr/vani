package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

// The decision model's providers (decide.provider). Each speaks a Decisions
// API that decide/jev drives; the model's other settings stay in the config
// when another provider is chosen, so switching back loses nothing.
const (
	// DecisionOpenRouter asks decide.openrouter_model through
	// OpenRouter's Decisions API. The default ("" reads as it).
	DecisionOpenRouter = "openrouter"
	// DecisionSubQ asks decide.subq_model on SubQ's /v1/systemone.
	DecisionSubQ = "subq"
	// DecisionGemini asks decide.gemini_model on Google's Decisions API with
	// the AI Studio key, the one llm.provider "gemini" uses.
	DecisionGemini = "gemini"
)

// DecisionProvider is one row of the provider table: everything vani needs to
// reach a provider's decision model, and nothing a config may change.
type DecisionProvider struct {
	ID    string
	Label string
	// Endpoint is the Decisions URL; "" for OpenRouter, which decide/jev
	// defaults (and to whose host alone it sends an environment key).
	Endpoint string
	Host     string
	// DefaultModel answers when the config names none.
	DefaultModel string
	// KeyEnvs are read in order before the Keychain. OpenRouter's is the
	// configurable decide.openrouter_key_env instead.
	KeyEnvs []string
	// KeychainService is the login Keychain item the Mac app keeps the key in
	// (vault.ModelKey's table and Keychain in macos/.../Drafting.swift).
	KeychainService string
	// InputUSDPerMTok prices a reply that reports input tokens but no cost.
	InputUSDPerMTok float64
	// Gemini is true for Google's dialect (decide/jev WireGemini).
	Gemini bool
	// CombinedTriagePrompt is true when the provider answers the unified triage
	// question from a single combined prompt (no per-slot instructions map).
	// Providers with CombinedTriagePrompt false receive per-slot instructions.
	CombinedTriagePrompt bool
}

// Keychain services for the model keys. vault.ModelKey reads only these.
const (
	KeychainOpenRouter = "openrouter-api-key"
	KeychainSubQ       = "subq-api-key"
	KeychainGemini     = "gemini-api-key"
)

// GeminiKeyEnvs are the variables Manvi's credential resolver reads for the
// gemini provider, in its order; the decision model reads the same key.
var GeminiKeyEnvs = []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}

const (
	hostSubQ   = "api.subq.ai"
	hostGemini = "generativelanguage.googleapis.com"
)

var decisionProviders = []DecisionProvider{
	{ID: DecisionOpenRouter, Label: "OpenRouter", Host: hostOpenRouter,
		DefaultModel: "google/gemini-decision-2", KeychainService: KeychainOpenRouter, CombinedTriagePrompt: true},
	// docs.subq.ai (read 2026-11-17): subq-snap-1.2 is the decision model,
	// $0.04 per 1M input tokens, output free; usage reports input_tokens only.
	{ID: DecisionSubQ, Label: "SubQ Snap", Endpoint: "https://" + hostSubQ + "/v1/systemone", Host: hostSubQ,
		DefaultModel: "subq-snap-1.2", KeyEnvs: []string{"SUBQ_API_KEY"}, KeychainService: KeychainSubQ,
		InputUSDPerMTok: 0.04},
	// aistudio.google.com/docs/decisions-api and /pricing (read 2026-11-17):
	// gemini-decision-1, $0.10 per 1M input tokens on the paid tier (free on
	// the free tier; metering at the paid rate only overstates).
	{ID: DecisionGemini, Label: "Gemini Decision (AI Studio)", Endpoint: "https://" + hostGemini + "/v1beta/decisions", Host: hostGemini,
		DefaultModel: "gemini-decision-1", KeyEnvs: GeminiKeyEnvs, KeychainService: KeychainGemini,
		InputUSDPerMTok: 0.10, Gemini: true},
}

// DecisionProviders is a copy of the provider table, in the order the app
// offers them.
func DecisionProviders() []DecisionProvider {
	out := slices.Clone(decisionProviders)
	for i := range out {
		out[i].KeyEnvs = slices.Clone(out[i].KeyEnvs)
	}
	return out
}

// LookupDecisionProvider returns the table row for id ("" is OpenRouter).
func LookupDecisionProvider(id string) (DecisionProvider, bool) {
	if id == "" {
		id = DecisionOpenRouter
	}
	for _, p := range decisionProviders {
		if p.ID == id {
			p.KeyEnvs = slices.Clone(p.KeyEnvs)
			return p, true
		}
	}
	return DecisionProvider{}, false
}

// ProviderID is decide.provider with "" read as DecisionOpenRouter.
func (d Decide) ProviderID() string {
	if d.Provider == "" {
		return DecisionOpenRouter
	}
	return d.Provider
}

// DecisionConfigured reports whether a decision model is set up.
func (c Config) DecisionConfigured() bool { return c.DecisionModel() != "" }

// ownsDecisionSettings reports whether the providers.<id> entry ov describes the
// decision side of a built-in id. "openrouter" and "gemini" name an LLM provider
// too: their base_url, label, default model and price are the LLM's unless the
// entry says type "decisions". The key is the same for both, so it always applies.
func ownsDecisionSettings(id string, ov ProviderConfig) bool {
	return id == DecisionSubQ || ov.Type == ProviderTypeDecisions
}

// LookupDecisionProvider resolves id ("" is OpenRouter) against built-in
// decision providers overlaid with c.Providers, plus any custom providers of
// type "decisions".
func (c Config) LookupDecisionProvider(id string) (DecisionProvider, bool) {
	if id == "" {
		id = DecisionOpenRouter
	}
	if p, ok := LookupDecisionProvider(id); ok {
		if ov, hasOv := c.Providers[id]; hasOv {
			if ownsDecisionSettings(id, ov) {
				if ov.Label != "" {
					p.Label = ov.Label
				}
				if ov.BaseURL != "" {
					p.Endpoint, p.Host = ov.BaseURL, ProviderHost(ov)
				}
				if ov.DefaultModel != "" {
					p.DefaultModel = ov.DefaultModel
				}
				if ov.InputNanoUSDPerToken > 0 {
					p.InputUSDPerMTok = float64(ov.InputNanoUSDPerToken) / 1000.0
				}
			}
			if len(ov.KeyEnvs) > 0 {
				p.KeyEnvs = slices.Clone(ov.KeyEnvs)
			}
			if ov.KeychainService != "" {
				p.KeychainService = ov.KeychainService
			}
		}
		return p, true
	}
	if ov, ok := c.Providers[id]; ok && ov.Type == ProviderTypeDecisions {
		ov = withDefaultKeyNames(id, ov)
		label := ov.Label
		if label == "" {
			label = id
		}
		return DecisionProvider{
			ID:              id,
			Label:           label,
			Endpoint:        ov.BaseURL,
			Host:            ProviderHost(ov),
			DefaultModel:    ov.DefaultModel,
			KeyEnvs:         slices.Clone(ov.KeyEnvs),
			KeychainService: ov.KeychainService,
			InputUSDPerMTok: float64(ov.InputNanoUSDPerToken) / 1000.0,
		}, true
	}
	return DecisionProvider{}, false
}

// DecisionProviders returns all built-in decision providers (with c.Providers
// overrides applied) followed by any custom providers of type "decisions" in
// sorted ID order.
func (c Config) DecisionProviders() []DecisionProvider {
	out := make([]DecisionProvider, 0, len(decisionProviders)+len(c.Providers))
	for _, bp := range decisionProviders {
		if p, ok := c.LookupDecisionProvider(bp.ID); ok {
			out = append(out, p)
		}
	}
	var customIDs []string
	for id, p := range c.Providers {
		if p.Type == ProviderTypeDecisions {
			if _, builtin := LookupDecisionProvider(id); !builtin {
				customIDs = append(customIDs, id)
			}
		}
	}
	slices.Sort(customIDs)
	for _, id := range customIDs {
		if p, ok := c.LookupDecisionProvider(id); ok {
			out = append(out, p)
		}
	}
	return out
}

// DecisionModel is the model the configured decision provider is asked.
// OpenRouter has no default: an empty decide.openrouter_model turns the
// decision model off, as it always has.
func (c Config) DecisionModel() string { return c.DecisionModelOf(c.Decide.Provider) }

// DecisionModelOf is the model decision provider id is asked when it is the
// one configured: its own setting, else its default.
func (c Config) DecisionModelOf(id string) string {
	p, ok := c.LookupDecisionProvider(id)
	if !ok {
		return ""
	}
	switch p.ID {
	case DecisionOpenRouter:
		return strings.TrimSpace(c.Decide.OpenRouterModel)
	case DecisionSubQ:
		if m := strings.TrimSpace(c.Decide.SubQModel); m != "" {
			return m
		}
		return p.DefaultModel
	case DecisionGemini:
		if m := strings.TrimSpace(c.Decide.GeminiModel); m != "" {
			return m
		}
		return p.DefaultModel
	default:
		return strings.TrimSpace(p.DefaultModel)
	}
}

// DecisionProviderFor is the registry row of the provider r resolved to; ok is
// false for lappi and for a workflow with no decision provider.
func (c Config) DecisionProviderFor(r ResolvedDecision) (DecisionProvider, bool) {
	if r.Provider == "" || r.Provider == WorkflowLappi {
		return DecisionProvider{}, false
	}
	return c.LookupDecisionProvider(r.Provider)
}

// setDecisionModel makes model the one decision provider id is asked. A
// built-in keeps its own decide.* field; a custom provider's is its entry's
// default_model.
func (c *Config) setDecisionModel(id, model string) error {
	if err := checkModelID(model); err != nil {
		return fmt.Errorf("config models: decision model %q: %w", model, err)
	}
	if modelFamilyProvider(model) == "anthropic" {
		return fmt.Errorf("config models: %q is a language model, not a decision model", model)
	}
	switch id {
	case DecisionOpenRouter:
		c.Decide.OpenRouterModel = model
	case DecisionSubQ:
		c.Decide.SubQModel = model
	case DecisionGemini:
		c.Decide.GeminiModel = model
	default:
		p, ok := c.Providers[id]
		if !ok {
			return fmt.Errorf("config models: decision provider %q is not configured", id)
		}
		p = cloneProviderConfig(p)
		p.DefaultModel = model
		c.Providers = maps.Clone(c.Providers)
		c.Providers[id] = p
	}
	return nil
}

// DecisionKeyEnvs returns the key environment variables for the configured
// decision provider.
func (c Config) DecisionKeyEnvs() []string {
	p, ok := c.LookupDecisionProvider(c.Decide.Provider)
	if !ok {
		return nil
	}
	if p.ID == DecisionOpenRouter {
		if len(p.KeyEnvs) > 0 {
			return p.KeyEnvs
		}
		if c.Decide.OpenRouterKeyEnv == "" {
			return nil
		}
		return []string{c.Decide.OpenRouterKeyEnv}
	}
	return p.KeyEnvs
}

// DecisionName is the backend name for the configured decision model.
func (c Config) DecisionName() string { return BackendName(c.DecisionModel()) }

// validateDecision checks decide.provider and the provider model settings
// against the unified provider registry.
func (c Config) validateDecision(add func(string, ...any)) {
	if _, ok := c.LookupDecisionProvider(c.Decide.Provider); !ok {
		add("decide.provider %q is not %s, %s, %s or a configured decisions provider", c.Decide.Provider, DecisionOpenRouter, DecisionSubQ, DecisionGemini)
		return
	}
	for _, f := range []struct{ key, v string }{{"decide.subq_model", c.Decide.SubQModel}, {"decide.gemini_model", c.Decide.GeminiModel}} {
		if err := checkModelID(f.v); err != nil {
			add("%s %q: %v", f.key, f.v, err)
		}
	}
}

// CheckModelID reports why m cannot be a model id, or nil ("" included).
func CheckModelID(m string) error { return checkModelID(m) }

// checkModelID accepts "" (the provider's default) or a model id that fits a
// request: at most MaxModelName bytes with no space or control character.
func checkModelID(m string) error {
	switch {
	case m == "":
		return nil
	case len(m) > MaxModelName:
		return fmt.Errorf("is longer than %d bytes", MaxModelName)
	case strings.IndexFunc(m, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return fmt.Errorf("must not contain spaces or control characters")
	}
	return nil
}
