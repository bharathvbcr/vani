package config

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// The decision model's providers (decide.provider). Each speaks a Decisions
// API that decide/jev drives; the model's other settings stay in the config
// when another provider is chosen, so switching back loses nothing.
const (
	// DecisionOpenRouter asks decide.openrouter_model (gemini-decision-2) through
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

// DecisionProvider is the configured provider's table row; ok is false for
// a provider Validate refuses.
func (d Decide) DecisionProvider() (DecisionProvider, bool) {
	return LookupDecisionProvider(d.Provider)
}

// DecisionModel is the model the configured provider is asked: its own
// setting, else the provider's default. OpenRouter has no default here: an
// empty decide.openrouter_model turns the decision model off, as it always has.
func (d Decide) DecisionModel() string {
	p, _ := d.DecisionProvider()
	var m string
	switch p.ID {
	case DecisionOpenRouter:
		return strings.TrimSpace(d.OpenRouterModel)
	case DecisionSubQ:
		m = d.SubQModel
	case DecisionGemini:
		m = d.GeminiModel
	default:
		return ""
	}
	if m = strings.TrimSpace(m); m == "" {
		return p.DefaultModel
	}
	return m
}

// DecisionKeyEnvs are the variables the configured provider's key is read
// from before the Keychain.
func (d Decide) DecisionKeyEnvs() []string {
	p, _ := d.DecisionProvider()
	if p.ID == DecisionOpenRouter {
		if d.OpenRouterKeyEnv == "" {
			return nil
		}
		return []string{d.OpenRouterKeyEnv}
	}
	return p.KeyEnvs
}

// DecisionName is the name the decision model answers under in routing,
// ledger annotations, drop reasons and the eval: see BackendName.
func (d Decide) DecisionName() string { return BackendName(d.DecisionModel()) }

// DecisionConfigured reports whether a decision model is set up.
func (c Config) DecisionConfigured() bool { return c.DecisionModel() != "" }

// LookupDecisionProvider resolves id ("" is OpenRouter) against built-in
// decision providers overlaid with c.Providers, plus any custom providers of
// type "decisions".
func (c Config) LookupDecisionProvider(id string) (DecisionProvider, bool) {
	if id == "" {
		id = DecisionOpenRouter
	}
	if p, ok := LookupDecisionProvider(id); ok {
		if ov, hasOv := c.Providers[id]; hasOv {
			if ov.Label != "" {
				p.Label = ov.Label
			}
			if ov.BaseURL != "" {
				// For openrouter, providers.openrouter.base_url configures the
				// OpenAI-compatible LLM root unless type is explicitly decisions.
				if id != DecisionOpenRouter || ov.Type == ProviderTypeDecisions {
					p.Endpoint = ov.BaseURL
					if h := ProviderHost(ov); h != "" {
						p.Host = h
					}
				}
			}
			if len(ov.KeyEnvs) > 0 {
				p.KeyEnvs = slices.Clone(ov.KeyEnvs)
			}
			if ov.KeychainService != "" {
				p.KeychainService = ov.KeychainService
			}
			if ov.DefaultModel != "" && id != DecisionOpenRouter {
				p.DefaultModel = ov.DefaultModel
			}
			if ov.InputNanoUSDPerToken > 0 {
				p.InputUSDPerMTok = float64(ov.InputNanoUSDPerToken) / 1000.0
			}
		}
		return p, true
	}
	if ov, ok := c.Providers[id]; ok && ov.Type == ProviderTypeDecisions {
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

// DecisionModel resolves the configured decision model using the unified
// provider registry.
func (c Config) DecisionModel() string {
	p, ok := c.LookupDecisionProvider(c.Decide.Provider)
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

// validateDecision checks decide.provider and the provider model settings.
func (d Decide) validateDecision(add func(string, ...any)) {
	if _, ok := d.DecisionProvider(); !ok {
		add("decide.provider %q is not %s, %s or %s", d.Provider, DecisionOpenRouter, DecisionSubQ, DecisionGemini)
		return
	}
	for _, f := range []struct{ key, v string }{{"decide.subq_model", d.SubQModel}, {"decide.gemini_model", d.GeminiModel}} {
		if err := checkModelID(f.v); err != nil {
			add("%s %q: %v", f.key, f.v, err)
		}
	}
}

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
