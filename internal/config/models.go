package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// LLMModelChoice is one model the Mac app's switch offers for an llm
// provider, with the per-token prices (nano-USD) vani meters it at.
type LLMModelChoice struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	InputNanoUSD  int64  `json:"input_nano_usd_per_token"`
	OutputNanoUSD int64  `json:"output_nano_usd_per_token"`
}

// LLMProviderChoice is one llm.provider the switch offers.
type LLMProviderChoice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Type is the provider protocol ("anthropic", "gemini", "openai_compat").
	Type string `json:"type,omitempty"`
	// BaseURL is the configured API root when non-default or openai_compat.
	BaseURL string `json:"base_url,omitempty"`
	// KeychainService is the login Keychain item the app passes the key from;
	// empty for anthropic, whose key anthropic-account supplies.
	KeychainService    string           `json:"keychain_service,omitempty"`
	KeyEnvs            []string         `json:"key_envs,omitempty"`
	DefaultModel       string           `json:"default_model,omitempty"`
	DefaultTriageModel string           `json:"default_triage_model,omitempty"`
	InputNanoUSD       int64            `json:"input_nano_usd_per_token,omitempty"`
	OutputNanoUSD      int64            `json:"output_nano_usd_per_token,omitempty"`
	Custom             bool             `json:"custom,omitempty"`
	Models             []LLMModelChoice `json:"models"`
}

// llmProviders is the built-in LLM switch table, derived from builtinProviders.
// Prices are list prices, in nano-USD per token ($1 per million tokens = 1000):
//   - Claude: Anthropic's model table (claude-api skill, cached 2026-11-03).
//     Haiku 5.5 is $0.10/$0.50 up to 100K-token prompts and $0.50/$2.50
//     beyond; the higher rate is used, since over-stating only refuses early.
//   - Gemini 4 Hydrogen: $1.50/$7.50 paid tier, thinking included
//     (aistudio.google.com/docs/pricing, read 2026-11-17), which are also the
//     conservative Gemini defaults (GeminiInputNanoUSD).
//   - Gemini 3.8 Flash: distinct cheaper triage tier for Google AI Studio so
//     decide.escalate and drop_candidates LLM shadow do not collide with
//     llm.model.
var llmProviders = func() []LLMProviderChoice {
	return (Config{}).LLMProviders()
}()

func providerChoiceFromConfig(id string, p ProviderConfig, custom bool) LLMProviderChoice {
	label := p.Label
	if label == "" {
		label = id
	}
	models := slices.Clone(p.Models)
	if models == nil {
		models = []LLMModelChoice{}
	}
	return LLMProviderChoice{
		ID:                 id,
		Label:              label,
		Type:               p.Type,
		BaseURL:            p.BaseURL,
		KeychainService:    p.KeychainService,
		KeyEnvs:            slices.Clone(p.KeyEnvs),
		DefaultModel:       p.DefaultModel,
		DefaultTriageModel: p.DefaultTriageModel,
		InputNanoUSD:       p.InputNanoUSDPerToken,
		OutputNanoUSD:      p.OutputNanoUSDPerToken,
		Custom:             custom,
		Models:             models,
	}
}

// LLMProviders is a copy of the built-in LLM provider table.
func LLMProviders() []LLMProviderChoice {
	return (Config{}).LLMProviders()
}

// LLMProviders returns all LLM-capable providers from the unified registry
// (built-in anthropic, gemini, openrouter in canonical order, followed by any
// custom providers sorted by ID).
func (c Config) LLMProviders() []LLMProviderChoice {
	eff := c.EffectiveProviders()
	var out []LLMProviderChoice
	for _, id := range builtinProviderIDs {
		p, ok := eff[id]
		if !ok || p.Type == ProviderTypeDecisions {
			continue
		}
		out = append(out, providerChoiceFromConfig(id, p, false))
	}
	var customIDs []string
	for id, p := range eff {
		if IsBuiltinProvider(id) || p.Type == ProviderTypeDecisions {
			continue
		}
		customIDs = append(customIDs, id)
	}
	slices.Sort(customIDs)
	for _, id := range customIDs {
		out = append(out, providerChoiceFromConfig(id, eff[id], true))
	}
	return out
}

// LookupLLMProvider returns the LLMProviderChoice for id from c's registry.
func (c Config) LookupLLMProvider(id string) (LLMProviderChoice, bool) {
	if id == "" {
		return LLMProviderChoice{}, false
	}
	p, ok := c.LookupProvider(id)
	if !ok || p.Type == ProviderTypeDecisions {
		return LLMProviderChoice{}, false
	}
	return providerChoiceFromConfig(id, p, !IsBuiltinProvider(id)), true
}

func (p LLMProviderChoice) model(id string) (LLMModelChoice, bool) {
	for _, m := range p.Models {
		if m.ID == id {
			return m, true
		}
	}
	return LLMModelChoice{}, false
}

// distinctTriagePreset returns a preset model ID on p that differs from model,
// preferring p.DefaultTriageModel, or "" when no distinct preset exists.
func (p LLMProviderChoice) distinctTriagePreset(model string) string {
	if p.DefaultTriageModel != "" && p.DefaultTriageModel != model {
		return p.DefaultTriageModel
	}
	for _, m := range p.Models {
		if m.ID != "" && m.ID != model {
			return m.ID
		}
	}
	return ""
}

// ModelSelection is what the Mac app's model switch sets (`vani config models
// --set`). An empty field leaves that part of the config as it is.
type ModelSelection struct {
	// DecisionProvider is a DecisionProviders id.
	DecisionProvider string
	// LLMProvider is an LLMProviders id; Model and TriageModel are any valid
	// model IDs served by that provider (TriageModel empty means Model, or a
	// distinct triage preset when decide.escalate / drop_candidates llm shadow
	// is enabled).
	LLMProvider string
	Model       string
	TriageModel string
	// InputNanoUSD and OutputNanoUSD optionally set explicit per-token prices
	// (nano-USD) for custom model IDs not listed in the provider's preset table.
	InputNanoUSD  int64
	OutputNanoUSD int64
}

// ErrNoSelection is a ModelSelection that names nothing to change.
var ErrNoSelection = errors.New("config models: nothing to set")

// ApplyModelSelection applies s to c. The caller validates the result
// (Update does). Any configured provider's non-loopback host is added to
// allowed_hosts, so choosing it is one step; its other settings, and the other
// providers', are kept.
func (c *Config) ApplyModelSelection(s ModelSelection) error {
	if s.DecisionProvider == "" && s.LLMProvider == "" {
		return ErrNoSelection
	}
	if s.DecisionProvider != "" {
		p, ok := c.LookupDecisionProvider(s.DecisionProvider)
		if !ok {
			return fmt.Errorf("config models: decision provider %q is not one of %s", s.DecisionProvider, c.decisionIDs())
		}
		c.Decide.Provider = p.ID
		if p.ID == DecisionOpenRouter {
			// The default writes no key, so the file stays readable by an
			// older vani.
			c.Decide.Provider = ""
			if c.Decide.OpenRouterModel == "" {
				c.Decide.OpenRouterModel = p.DefaultModel
			}
			if c.Decide.OpenRouterKeyEnv == "" {
				c.Decide.OpenRouterKeyEnv = "OPENROUTER_API_KEY"
			}
		}
		if p.Host != "" && !slices.Contains(c.AllowedHosts, p.Host) {
			c.AllowedHosts = append(c.AllowedHosts, p.Host)
		}
	}
	if s.LLMProvider == "" {
		if s.Model != "" || s.TriageModel != "" {
			return errors.New("config models: a model needs its llm provider")
		}
		return nil
	}
	p, ok := c.LookupLLMProvider(s.LLMProvider)
	if !ok {
		return fmt.Errorf("config models: llm provider %q is not one of %s", s.LLMProvider, c.llmIDs())
	}
	if s.Model == "" {
		return fmt.Errorf("config models: llm provider %q requires a non-empty model id", p.ID)
	}
	if err := checkModelID(s.Model); err != nil {
		return fmt.Errorf("config models: model %q: %w", s.Model, err)
	}
	if err := checkModelID(s.TriageModel); err != nil {
		return fmt.Errorf("config models: triage model %q: %w", s.TriageModel, err)
	}
	if directProvider, direct := c.IsDirectFirstPartyProvider(p.ID); direct {
		if owner := modelFamilyProvider(s.Model); owner != "" && owner != directProvider {
			return fmt.Errorf("config models: model %q belongs to the %s provider, not %s", s.Model, owner, p.ID)
		}
		if owner := modelFamilyProvider(s.TriageModel); owner != "" && owner != directProvider {
			return fmt.Errorf("config models: triage model %q belongs to the %s provider, not %s", s.TriageModel, owner, p.ID)
		}
	}

	triageModel := s.TriageModel
	needsDistinctTriage := c.Decide.EscalateEnabled() || (c.Decide.Shadow == "llm" && c.Decide.ShadowOnDropCandidates())
	if triageModel == "" && needsDistinctTriage {
		triageModel = p.distinctTriagePreset(s.Model)
	}

	// Resolve conservative per-token pricing: explicit selection prices win;
	// otherwise preset table (higher of draft & triage tiers); otherwise
	// provider defaults; otherwise preserve existing positive config prices.
	inPrice, outPrice := s.InputNanoUSD, s.OutputNanoUSD
	if inPrice < 0 || outPrice < 0 || inPrice > MaxNanoUSDPerToken || outPrice > MaxNanoUSDPerToken {
		return fmt.Errorf("config models: per-token prices must be within 0..%d nano-USD", MaxNanoUSDPerToken)
	}
	mPreset, hasM := p.model(s.Model)
	tPreset, hasT := p.model(triageModel)
	if inPrice == 0 {
		switch {
		case hasM && hasT:
			inPrice = max(mPreset.InputNanoUSD, tPreset.InputNanoUSD)
		case hasM:
			inPrice = mPreset.InputNanoUSD
		case hasT:
			inPrice = tPreset.InputNanoUSD
		case p.InputNanoUSD > 0:
			inPrice = p.InputNanoUSD
		case c.LLM.InputNanoUSDPerToken > 0:
			inPrice = c.LLM.InputNanoUSDPerToken
		}
	}
	if outPrice == 0 {
		switch {
		case hasM && hasT:
			outPrice = max(mPreset.OutputNanoUSD, tPreset.OutputNanoUSD)
		case hasM:
			outPrice = mPreset.OutputNanoUSD
		case hasT:
			outPrice = tPreset.OutputNanoUSD
		case p.OutputNanoUSD > 0:
			outPrice = p.OutputNanoUSD
		case c.LLM.OutputNanoUSDPerToken > 0:
			outPrice = c.LLM.OutputNanoUSDPerToken
		}
	}

	c.LLM.Provider, c.LLM.Model = p.ID, s.Model
	c.LLM.TriageModel = ""
	if triageModel != "" && triageModel != s.Model {
		c.LLM.TriageModel = triageModel
	}
	c.LLM.InputNanoUSDPerToken = inPrice
	c.LLM.OutputNanoUSDPerToken = outPrice

	if raw, ok := c.LookupProvider(p.ID); ok {
		if host := ProviderHost(raw); host != "" && !slices.Contains(c.AllowedHosts, host) {
			c.AllowedHosts = append(c.AllowedHosts, host)
		}
	}
	return nil
}

// modelFamilyProvider names the llm provider a model id unmistakably belongs
// to ("claude-" is anthropic's, "gemini-" Google's), or "" when the id does not
// say.
func modelFamilyProvider(model string) string {
	switch {
	case strings.HasPrefix(model, "claude-"):
		return "anthropic"
	case strings.HasPrefix(model, "gemini-"):
		return "gemini"
	}
	return ""
}

func (c Config) decisionIDs() string {
	var ids []string
	for _, p := range c.DecisionProviders() {
		ids = append(ids, p.ID)
	}
	return fmt.Sprint(ids)
}

func (c Config) llmIDs() string {
	var ids []string
	for _, p := range c.LLMProviders() {
		ids = append(ids, p.ID)
	}
	return fmt.Sprint(ids)
}
