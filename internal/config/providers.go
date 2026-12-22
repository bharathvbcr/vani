package config

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/egress"
)

// Provider protocol types supported by the unified providers registry.
const (
	ProviderTypeGemini       = "gemini"
	ProviderTypeAnthropic    = "anthropic"
	ProviderTypeOpenAICompat = "openai_compat"
	ProviderTypeDecisions    = "decisions"
)

// DefaultOpenRouterLLMBaseURL is OpenRouter's OpenAI-compatible chat-completions API root.
const DefaultOpenRouterLLMBaseURL = "https://openrouter.ai/api/v1"

// MaxProviderIDBytes bounds a provider registry key (providers.<id>).
const MaxProviderIDBytes = 64

var (
	providerIDRE       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	envVarNameRE       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	customKeychainRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,119}-api-key$`)
	builtinProviderIDs = []string{"anthropic", "gemini", "openrouter", "subq"}
)

// ProviderConfig defines one entry in the top-level providers registry
// (providers.<id>). Built-in providers ("anthropic", "gemini", "openrouter",
// "subq") are seeded in memory; config.json may override their fields or
// define custom provider IDs.
type ProviderConfig struct {
	Type                  string           `json:"type,omitempty"`
	Label                 string           `json:"label,omitempty"`
	BaseURL               string           `json:"base_url,omitempty"`
	KeyEnvs               []string         `json:"key_envs,omitempty"`
	KeychainService       string           `json:"keychain_service,omitempty"`
	DefaultModel          string           `json:"default_model,omitempty"`
	DefaultTriageModel    string           `json:"default_triage_model,omitempty"`
	Models                []LLMModelChoice `json:"models,omitempty"`
	InputNanoUSDPerToken  int64            `json:"input_nano_usd_per_token,omitempty"`
	OutputNanoUSDPerToken int64            `json:"output_nano_usd_per_token,omitempty"`
}

// builtinProviders returns a fresh map of Vani's built-in provider definitions.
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
func builtinProviders() map[string]ProviderConfig {
	return map[string]ProviderConfig{
		"anthropic": {
			Type:               ProviderTypeAnthropic,
			Label:              "Claude (Manvi)",
			DefaultModel:       "claude-opus-5-5",
			DefaultTriageModel: "claude-sonnet-5-5",
			Models: []LLMModelChoice{
				{ID: "claude-opus-5-5", Label: "Claude Opus 5.5", InputNanoUSD: 4000, OutputNanoUSD: 20000},
				{ID: "claude-sonnet-5-5", Label: "Claude Sonnet 5.5", InputNanoUSD: 2000, OutputNanoUSD: 10000},
				{ID: "claude-haiku-5-5", Label: "Claude Haiku 5.5", InputNanoUSD: 500, OutputNanoUSD: 2500},
			},
		},
		"gemini": {
			Type:                  ProviderTypeGemini,
			Label:                 "Google AI Studio",
			KeyEnvs:               slices.Clone(GeminiKeyEnvs),
			KeychainService:       KeychainGemini,
			DefaultModel:          "gemini-4-hydrogen",
			DefaultTriageModel:    "gemini-3.8-flash",
			InputNanoUSDPerToken:  GeminiInputNanoUSD,
			OutputNanoUSDPerToken: GeminiOutputNanoUSD,
			Models: []LLMModelChoice{
				{ID: "gemini-4-hydrogen", Label: "Gemini 4 Hydrogen", InputNanoUSD: GeminiInputNanoUSD, OutputNanoUSD: GeminiOutputNanoUSD},
				{ID: "gemini-3.8-flash", Label: "Gemini 3.8 Flash", InputNanoUSD: GeminiInputNanoUSD, OutputNanoUSD: GeminiOutputNanoUSD},
			},
		},
		"openrouter": {
			Type:                  ProviderTypeOpenAICompat,
			Label:                 "OpenRouter",
			BaseURL:               DefaultOpenRouterLLMBaseURL,
			KeyEnvs:               []string{"OPENROUTER_API_KEY"},
			KeychainService:       KeychainOpenRouter,
			DefaultModel:          "anthropic/claude-sonnet-4",
			DefaultTriageModel:    "google/gemini-2.5-flash",
			InputNanoUSDPerToken:  3000,
			OutputNanoUSDPerToken: 15000,
			Models: []LLMModelChoice{
				{ID: "anthropic/claude-sonnet-4", Label: "Claude Sonnet 4 (OpenRouter)", InputNanoUSD: 3000, OutputNanoUSD: 15000},
				{ID: "google/gemini-2.5-flash", Label: "Gemini 2.5 Flash (OpenRouter)", InputNanoUSD: 300, OutputNanoUSD: 2500},
			},
		},
		"subq": {
			Type:            ProviderTypeDecisions,
			Label:           "SubQ Snap",
			BaseURL:         "https://" + hostSubQ + "/v1/systemone",
			KeyEnvs:         []string{"SUBQ_API_KEY"},
			KeychainService: KeychainSubQ,
			DefaultModel:    "subq-snap-1.2",
		},
	}
}

func cloneProviderConfig(p ProviderConfig) ProviderConfig {
	p.KeyEnvs = slices.Clone(p.KeyEnvs)
	p.Models = slices.Clone(p.Models)
	return p
}

// IsBuiltinProvider reports whether id is one of Vani's seeded built-in providers.
func IsBuiltinProvider(id string) bool {
	return slices.Contains(builtinProviderIDs, id)
}

// EffectiveProviders returns the merged provider registry: built-in defaults
// overlaid with any user overrides and custom entries from c.Providers.
// Legacy configs without a providers block synthesize virtual entries in memory.
func (c Config) EffectiveProviders() map[string]ProviderConfig {
	out := builtinProviders()
	// Reflect legacy decide.openrouter_key_env onto the virtual openrouter entry
	// when no explicit providers.openrouter override replaces key_envs.
	if c.Decide.OpenRouterKeyEnv != "" {
		or := out["openrouter"]
		or.KeyEnvs = []string{c.Decide.OpenRouterKeyEnv}
		out["openrouter"] = or
	}
	for id, user := range c.Providers {
		base, exists := out[id]
		if !exists {
			p := cloneProviderConfig(user)
			if p.Label == "" {
				p.Label = id
			}
			out[id] = p
			continue
		}
		if user.Type != "" {
			base.Type = user.Type
		}
		if user.Label != "" {
			base.Label = user.Label
		}
		if user.BaseURL != "" {
			base.BaseURL = user.BaseURL
		}
		if len(user.KeyEnvs) > 0 {
			base.KeyEnvs = slices.Clone(user.KeyEnvs)
		}
		if user.KeychainService != "" {
			base.KeychainService = user.KeychainService
		}
		if user.DefaultModel != "" {
			base.DefaultModel = user.DefaultModel
		}
		if user.DefaultTriageModel != "" {
			base.DefaultTriageModel = user.DefaultTriageModel
		}
		if len(user.Models) > 0 {
			base.Models = slices.Clone(user.Models)
		}
		if user.InputNanoUSDPerToken > 0 {
			base.InputNanoUSDPerToken = user.InputNanoUSDPerToken
		}
		if user.OutputNanoUSDPerToken > 0 {
			base.OutputNanoUSDPerToken = user.OutputNanoUSDPerToken
		}
		out[id] = base
	}
	return out
}

// LookupProvider returns the effective ProviderConfig for id.
func (c Config) LookupProvider(id string) (ProviderConfig, bool) {
	if id == "" {
		return ProviderConfig{}, false
	}
	p, ok := c.EffectiveProviders()[id]
	return p, ok
}

// IsDirectFirstPartyProvider reports whether id is a direct first-party
// anthropic or gemini provider with no custom gateway base_url.
// modelFamilyProvider prefix checks apply only to these providers.
func (c Config) IsDirectFirstPartyProvider(id string) (string, bool) {
	p, ok := c.LookupProvider(id)
	if !ok {
		return "", false
	}
	if p.BaseURL != "" {
		return "", false
	}
	if p.Type == ProviderTypeAnthropic {
		return "anthropic", true
	}
	if p.Type == ProviderTypeGemini {
		return "gemini", true
	}
	return "", false
}

// ValidProviderType reports whether t is a known provider protocol type.
func ValidProviderType(t string) bool {
	switch t {
	case ProviderTypeGemini, ProviderTypeAnthropic, ProviderTypeOpenAICompat, ProviderTypeDecisions:
		return true
	}
	return false
}

// ValidProviderID checks whether id is a valid providers.<id> registry key.
func ValidProviderID(id string) error {
	if id == "" || len(id) > MaxProviderIDBytes || !providerIDRE.MatchString(id) {
		return fmt.Errorf("must be 1..%d lowercase letters, digits, '.', '_' or '-' starting with a letter or digit", MaxProviderIDBytes)
	}
	return nil
}

// ValidKeychainService checks whether service is an allowed Keychain service
// name for a model provider. Anthropic's key stays with anthropic-account and
// is explicitly refused.
func ValidKeychainService(service string) error {
	if service == "" {
		return nil
	}
	if service == "anthropic-api-key" {
		return errors.New("anthropic-api-key is reserved for anthropic-account")
	}
	switch service {
	case KeychainOpenRouter, KeychainSubQ, KeychainGemini:
		return nil
	}
	if !customKeychainRE.MatchString(service) {
		return fmt.Errorf("must match <lowercase-slug>-api-key (1..128 bytes)")
	}
	return nil
}

// CheckProviderBaseURL validates a provider's base_url and returns its parsed
// hostname and whether that host is loopback.
func CheckProviderBaseURL(raw string) (host string, loopback bool, err error) {
	u, err := url.Parse(raw)
	if err != nil || raw == "" || u.Hostname() == "" {
		return "", false, fmt.Errorf("must be an absolute URL")
	}
	if u.User != nil {
		return "", false, fmt.Errorf("must not carry credentials")
	}
	host = strings.ToLower(u.Hostname())
	loopback = egress.IsLoopbackHost(host)
	switch u.Scheme {
	case "https":
		return host, loopback, nil
	case "http":
		if loopback {
			return host, true, nil
		}
		return "", false, fmt.Errorf("must use https (http is allowed only for loopback hosts)")
	default:
		return "", false, fmt.Errorf("must use https (got scheme %q)", u.Scheme)
	}
}

// ProviderHost returns the remote hostname for p if its endpoint requires an
// allowed_hosts entry (non-empty, valid URL, and not loopback). A first-party
// provider at its default API needs none, so configs without it stay valid.
func ProviderHost(p ProviderConfig) string {
	if p.BaseURL == "" {
		return ""
	}
	host, loopback, err := CheckProviderBaseURL(p.BaseURL)
	if err != nil || loopback {
		return ""
	}
	return host
}

// selectedProviderHost is the host choosing p adds to allowed_hosts: its
// ProviderHost, or the default API host of a first-party provider.
func selectedProviderHost(p ProviderConfig) string {
	if p.BaseURL == "" {
		switch p.Type {
		case ProviderTypeAnthropic:
			return "api.anthropic.com"
		case ProviderTypeGemini:
			return hostGemini
		}
	}
	return ProviderHost(p)
}

// LLMPrices returns the conservative per-token prices (nano-USD) to meter
// c.LLM with, falling back to preset or provider defaults from the unified
// registry when c.LLM omits them.
func (c Config) LLMPrices() (input, output int64, err error) {
	in, out := c.LLM.InputNanoUSDPerToken, c.LLM.OutputNanoUSDPerToken
	if p, ok := c.LookupProvider(c.LLM.Provider); ok {
		if in == 0 || out == 0 {
			for _, m := range p.Models {
				if m.ID == c.LLM.Model {
					if in == 0 && m.InputNanoUSD > 0 {
						in = m.InputNanoUSD
					}
					if out == 0 && m.OutputNanoUSD > 0 {
						out = m.OutputNanoUSD
					}
					break
				}
			}
		}
		if in == 0 && p.InputNanoUSDPerToken > 0 {
			in = p.InputNanoUSDPerToken
		}
		if out == 0 && p.OutputNanoUSDPerToken > 0 {
			out = p.OutputNanoUSDPerToken
		}
	}
	if c.LLM.Provider == "gemini" {
		if in == 0 {
			in = GeminiInputNanoUSD
		}
		if out == 0 {
			out = GeminiOutputNanoUSD
		}
	}
	if in <= 0 || out <= 0 {
		return 0, 0, fmt.Errorf("llm: %s needs input_nano_usd_per_token and output_nano_usd_per_token", c.LLM.Provider)
	}
	if in > MaxNanoUSDPerToken || out > MaxNanoUSDPerToken {
		return 0, 0, fmt.Errorf("llm: per-token price above %d nano-USD", MaxNanoUSDPerToken)
	}
	return in, out, nil
}

// validateProviders checks every entry in c.Providers.
func (c Config) validateProviders(add func(string, ...any)) {
	if len(c.Providers) == 0 {
		return
	}
	ids := make([]string, 0, len(c.Providers))
	for id := range c.Providers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	builtins := builtinProviders()
	for _, id := range ids {
		p := c.Providers[id]
		if err := ValidProviderID(id); err != nil {
			add("providers.%s: %v", id, err)
			continue
		}
		base, isBuiltin := builtins[id]
		effectiveType := p.Type
		if effectiveType == "" && isBuiltin {
			effectiveType = base.Type
		}
		if !ValidProviderType(effectiveType) {
			add("providers.%s.type %q must be one of %s, %s, %s, %s", id, p.Type,
				ProviderTypeGemini, ProviderTypeAnthropic, ProviderTypeOpenAICompat, ProviderTypeDecisions)
		}
		effectiveBaseURL := p.BaseURL
		if effectiveBaseURL == "" && isBuiltin {
			effectiveBaseURL = base.BaseURL
		}
		if p.BaseURL != "" {
			if _, _, err := CheckProviderBaseURL(p.BaseURL); err != nil {
				add("providers.%s.base_url %q: %v", id, p.BaseURL, err)
			}
		} else if !isBuiltin && (effectiveType == ProviderTypeOpenAICompat || effectiveType == ProviderTypeDecisions) {
			add("providers.%s.base_url is required for type %q", id, effectiveType)
		} else if effectiveBaseURL != "" {
			if _, _, err := CheckProviderBaseURL(effectiveBaseURL); err != nil {
				add("providers.%s.base_url %q: %v", id, effectiveBaseURL, err)
			}
		}
		for i, env := range p.KeyEnvs {
			if !envVarNameRE.MatchString(env) {
				add("providers.%s.key_envs[%d] %q is not a valid environment variable name", id, i, env)
			}
		}
		if p.KeychainService != "" {
			if err := ValidKeychainService(p.KeychainService); err != nil {
				add("providers.%s.keychain_service %q: %v", id, p.KeychainService, err)
			}
		}
		if err := checkModelID(p.DefaultModel); err != nil {
			add("providers.%s.default_model %q: %v", id, p.DefaultModel, err)
		}
		if err := checkModelID(p.DefaultTriageModel); err != nil {
			add("providers.%s.default_triage_model %q: %v", id, p.DefaultTriageModel, err)
		}
		if p.InputNanoUSDPerToken < 0 || p.InputNanoUSDPerToken > MaxNanoUSDPerToken {
			add("providers.%s.input_nano_usd_per_token %d must be within 0..%d", id, p.InputNanoUSDPerToken, MaxNanoUSDPerToken)
		}
		if p.OutputNanoUSDPerToken < 0 || p.OutputNanoUSDPerToken > MaxNanoUSDPerToken {
			add("providers.%s.output_nano_usd_per_token %d must be within 0..%d", id, p.OutputNanoUSDPerToken, MaxNanoUSDPerToken)
		}
		for i, m := range p.Models {
			if m.ID == "" {
				add("providers.%s.models[%d].id is required", id, i)
			} else if err := checkModelID(m.ID); err != nil {
				add("providers.%s.models[%d].id %q: %v", id, i, m.ID, err)
			}
			if m.InputNanoUSD < 0 || m.InputNanoUSD > MaxNanoUSDPerToken {
				add("providers.%s.models[%d].input_nano_usd_per_token %d must be within 0..%d", id, i, m.InputNanoUSD, MaxNanoUSDPerToken)
			}
			if m.OutputNanoUSD < 0 || m.OutputNanoUSD > MaxNanoUSDPerToken {
				add("providers.%s.models[%d].output_nano_usd_per_token %d must be within 0..%d", id, i, m.OutputNanoUSD, MaxNanoUSDPerToken)
			}
		}
	}
}

// UpsertProvider adds or updates a provider entry in c.Providers and
// auto-adds its remote host (if any) to c.AllowedHosts.
func (c *Config) UpsertProvider(id string, p ProviderConfig) error {
	if err := ValidProviderID(id); err != nil {
		return fmt.Errorf("config models: provider id %q: %w", id, err)
	}
	if p.Type == "" && !IsBuiltinProvider(id) {
		p.Type = ProviderTypeOpenAICompat
	}
	if p.Type != "" && !ValidProviderType(p.Type) {
		return fmt.Errorf("config models: provider %q type %q is not supported", id, p.Type)
	}
	if c.Providers == nil {
		c.Providers = map[string]ProviderConfig{}
	}
	c.Providers[id] = cloneProviderConfig(p)
	if host := ProviderHost(p); host != "" && !slices.Contains(c.AllowedHosts, host) {
		c.AllowedHosts = append(c.AllowedHosts, host)
	}
	return nil
}

// RemoveProvider deletes a provider entry from c.Providers. Built-in providers
// cannot be removed (though an override in c.Providers is cleared back to the
// built-in default). Refuses removing a custom provider currently referenced
// by llm.provider or decide.provider.
func (c *Config) RemoveProvider(id string) error {
	if _, ok := c.Providers[id]; !ok {
		return fmt.Errorf("config models: provider %q is not defined in providers", id)
	}
	if !IsBuiltinProvider(id) {
		if c.LLM.Provider == id {
			return fmt.Errorf("config models: provider %q is currently selected as llm.provider", id)
		}
		if c.Decide.Provider == id {
			return fmt.Errorf("config models: provider %q is currently selected as decide.provider", id)
		}
	}
	delete(c.Providers, id)
	if len(c.Providers) == 0 {
		c.Providers = nil
	}
	return nil
}
