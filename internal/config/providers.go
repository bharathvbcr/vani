package config

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/vault"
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

const (
	// MaxModelTokens bounds a saved context_window or max_output_tokens.
	MaxModelTokens = 100_000_000
	// MaxProviderModels bounds one provider's saved models.
	MaxProviderModels = 200
)

// modelEffortLevels are the effort levels Manvi's adapters name.
var modelEffortLevels = []string{"low", "medium", "high", "xhigh", "max"}

var (
	providerIDRE       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	envVarNameRE       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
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
//   - Claude: Anthropic's model table (claude-api skill, cached 2026-12-10).
//     The 5.6 models state their limits and effort levels because the pinned
//     Manvi does not list them: declareModels passes these on, and without
//     them the models would run at assumed limits and their default effort.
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
			DefaultModel:       "claude-opus-5-6",
			DefaultTriageModel: "claude-sonnet-5-6",
			Models: []LLMModelChoice{
				{ID: "claude-opus-5-6", Label: "Claude Opus 5.6", InputNanoUSD: 4000, OutputNanoUSD: 20000,
					ContextWindow: 1_000_000, MaxOutputTokens: 128_000, EffortLevels: slices.Clone(modelEffortLevels)},
				{ID: "claude-sonnet-5-6", Label: "Claude Sonnet 5.6", InputNanoUSD: 2000, OutputNanoUSD: 10000,
					ContextWindow: 1_000_000, MaxOutputTokens: 128_000, EffortLevels: slices.Clone(modelEffortLevels)},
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

// withDefaultKeyNames completes a custom provider's key route. An entry that
// names only a Keychain item gets a variable derived from its id, because the
// Mac app hands a key to the vani it starts in a variable, never by letting
// vani read the Keychain: without one the pasted key could not arrive. An entry
// that names neither takes no key (a local server).
func withDefaultKeyNames(id string, p ProviderConfig) ProviderConfig {
	if p.KeychainService != "" && len(p.KeyEnvs) == 0 {
		p.KeyEnvs = []string{DefaultKeyEnv(id)}
	}
	return p
}

// DefaultKeyEnv is the key variable a custom provider id reads when its entry
// names none: "my-gw" reads MY_GW_API_KEY.
func DefaultKeyEnv(id string) string {
	name := strings.ToUpper(strings.Map(func(r rune) rune {
		if r == '-' || r == '.' {
			return '_'
		}
		return r
	}, id)) + "_API_KEY"
	if name[0] >= '0' && name[0] <= '9' {
		name = "_" + name
	}
	return name
}

// mergeModels overlays the config's model entries on the built-in presets by
// id: a saved model id joins the list, an entry for a preset replaces it, and
// zero prices or an empty label keep the preset's.
func mergeModels(presets, user []LLMModelChoice) []LLMModelChoice {
	out := slices.Clone(presets)
	for _, m := range user {
		i := slices.IndexFunc(out, func(p LLMModelChoice) bool { return p.ID == m.ID })
		if i < 0 {
			out = append(out, m)
			continue
		}
		if m.Label != "" {
			out[i].Label = m.Label
		}
		if m.InputNanoUSD > 0 {
			out[i].InputNanoUSD = m.InputNanoUSD
		}
		if m.OutputNanoUSD > 0 {
			out[i].OutputNanoUSD = m.OutputNanoUSD
		}
		if m.ContextWindow > 0 {
			out[i].ContextWindow = m.ContextWindow
		}
		if m.MaxOutputTokens > 0 {
			out[i].MaxOutputTokens = m.MaxOutputTokens
		}
		if len(m.EffortLevels) > 0 {
			out[i].EffortLevels = slices.Clone(m.EffortLevels)
		}
	}
	return out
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
			p := withDefaultKeyNames(id, cloneProviderConfig(user))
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
			base.Models = mergeModels(base.Models, user.Models)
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
	if service == vault.AnthropicService {
		return errors.New("anthropic-api-key is reserved for anthropic-account")
	}
	if !vault.ValidProviderKeychainService(service) {
		return fmt.Errorf("must be <lowercase-slug>-api-key, at most %d bytes", vault.MaxModelServiceBytes)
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

// modelPrices are the per-token prices (nano-USD) model is metered at on p: its
// own entry's, else the provider's defaults. 0 means neither states one.
func (p ProviderConfig) modelPrices(model string) (in, out int64) {
	for _, m := range p.Models {
		if m.ID == model {
			in, out = m.InputNanoUSD, m.OutputNanoUSD
			break
		}
	}
	if in == 0 {
		in = p.InputNanoUSDPerToken
	}
	if out == 0 {
		out = p.OutputNanoUSDPerToken
	}
	return in, out
}

// assumedPrices are what choosing a model with no known price saves for it, so
// the daily cap meters it from the first call: a Claude id at the dearest Claude
// list price, and a server on this Mac, which bills nothing, at the least a
// price can be. Overstating is safe: the ledger only refuses early. 0 means
// nothing can be assumed and the price must be given.
func (p ProviderConfig) assumedPrices() (in, out int64) {
	if p.BaseURL != "" {
		if _, loopback, err := CheckProviderBaseURL(p.BaseURL); err == nil && loopback {
			return 1, 1
		}
	}
	if p.Type == ProviderTypeAnthropic {
		return AnthropicInputNanoUSD, AnthropicOutputNanoUSD
	}
	return 0, 0
}

// rememberModel saves a chosen model id the registry does not list, with the
// prices given, so the pickers offer it from now on without a rebuild. A model
// left with no price of any kind gets the assumed one.
func (c *Config) rememberModel(id, model string, in, out int64) error {
	p, ok := c.LookupProvider(id)
	if !ok || model == "" {
		return nil
	}
	known := slices.ContainsFunc(p.Models, func(m LLMModelChoice) bool { return m.ID == model })
	if known && in == 0 && out == 0 {
		return nil
	}
	mi, mo := p.modelPrices(model)
	ai, ao := p.assumedPrices()
	if in == 0 && mi == 0 {
		in = ai
	}
	if out == 0 && mo == 0 {
		out = ao
	}
	return c.UpsertModel(id, LLMModelChoice{ID: model, InputNanoUSD: in, OutputNanoUSD: out})
}

// ModelPrices are the prices model is metered at on provider id; ok is false
// unless both are known.
func (c Config) ModelPrices(id, model string) (in, out int64, ok bool) {
	p, found := c.LookupProvider(id)
	if !found {
		return 0, 0, false
	}
	in, out = p.modelPrices(model)
	return in, out, in > 0 && out > 0
}

// LLMPrices returns the conservative per-token prices (nano-USD) to meter
// c.LLM with, falling back to preset or provider defaults from the unified
// registry when c.LLM omits them.
func (c Config) LLMPrices() (input, output int64, err error) {
	in, out := c.LLM.InputNanoUSDPerToken, c.LLM.OutputNanoUSDPerToken
	if p, ok := c.LookupProvider(c.LLM.Provider); ok {
		if in == 0 || out == 0 {
			mi, mo := p.modelPrices(c.LLM.Model)
			if in == 0 {
				in = mi
			}
			if out == 0 {
				out = mo
			}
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
		if len(p.Models) > MaxProviderModels {
			add("providers.%s.models lists %d models, at most %d", id, len(p.Models), MaxProviderModels)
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
			if m.ContextWindow < 0 || m.ContextWindow > MaxModelTokens || m.MaxOutputTokens < 0 || m.MaxOutputTokens > MaxModelTokens {
				add("providers.%s.models[%d]: context_window and max_output_tokens must be within 0..%d", id, i, MaxModelTokens)
			}
			for _, level := range m.EffortLevels {
				if !slices.Contains(modelEffortLevels, level) {
					add("providers.%s.models[%d].effort_levels %q is not one of %v", id, i, level, modelEffortLevels)
				}
			}
		}
	}
}

// UpsertModel saves one model id in providers.<id>.models, so every picker
// offers it and it is metered at its own price. Zero prices and an empty label
// keep what the entry already says.
func (c *Config) UpsertModel(id string, m LLMModelChoice) error {
	if _, ok := c.LookupProvider(id); !ok {
		return fmt.Errorf("config models: provider %q is not configured", id)
	}
	if m.ID == "" {
		return errors.New("config models: a model needs an id")
	}
	if err := checkModelID(m.ID); err != nil {
		return fmt.Errorf("config models: model %q: %w", m.ID, err)
	}
	p := cloneProviderConfig(c.Providers[id])
	p.Models = mergeModels(p.Models, []LLMModelChoice{m})
	c.Providers = maps.Clone(c.Providers)
	if c.Providers == nil {
		c.Providers = map[string]ProviderConfig{}
	}
	c.Providers[id] = p
	return nil
}

// RemoveModel forgets a model id saved in providers.<id>.models. A built-in
// preset is not in the config, so it is refused rather than silently kept.
func (c *Config) RemoveModel(id, model string) error {
	p := cloneProviderConfig(c.Providers[id])
	n := len(p.Models)
	p.Models = slices.DeleteFunc(p.Models, func(m LLMModelChoice) bool { return m.ID == model })
	if len(p.Models) == n {
		return fmt.Errorf("config models: %q is not a saved model of provider %q", model, id)
	}
	c.Providers = maps.Clone(c.Providers)
	if reflect.DeepEqual(p, ProviderConfig{Models: []LLMModelChoice{}}) {
		delete(c.Providers, id) // only the model list was overridden
	} else {
		c.Providers[id] = p
	}
	if len(c.Providers) == 0 {
		c.Providers = nil
	}
	return nil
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
	if err := c.ownKeyNames(id, p); err != nil {
		return err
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

// ownKeyNames refuses a provider of the owner's own that would read a built-in
// provider's key: its variable and Keychain item are where that key lives, so
// sharing them sends the key to this provider's host. A name can do it by
// accident ("Google" derives GOOGLE_API_KEY, which Gemini reads). It guards what
// is saved from here on; a config already written this way still loads.
func (c *Config) ownKeyNames(id string, p ProviderConfig) error {
	if IsBuiltinProvider(id) {
		return nil
	}
	p = withDefaultKeyNames(id, cloneProviderConfig(p))
	taken := map[string]string{"ANTHROPIC_API_KEY": "Claude"}
	for _, b := range builtinProviders() {
		for _, env := range b.KeyEnvs {
			taken[env] = b.Label
		}
		if b.KeychainService != "" {
			taken[b.KeychainService] = b.Label
		}
	}
	if env := c.Decide.OpenRouterKeyEnv; env != "" {
		taken[env] = "OpenRouter"
	}
	for _, name := range append(slices.Clone(p.KeyEnvs), p.KeychainService) {
		if owner := taken[name]; owner != "" {
			return fmt.Errorf("config models: %s holds the %s key, which provider %q must not be sent; give it its own name (Key variable and Keychain item, or --key-env and --keychain-service)", name, owner, id)
		}
	}
	return nil
}

// RemoveProvider deletes a provider entry from c.Providers. Built-in providers
// cannot be removed (though an override in c.Providers is cleared back to the
// built-in default). Refuses removing a custom provider currently referenced
// by llm.provider, decide.provider or a workflow.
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
		for _, s := range workflowSpecs {
			if c.Workflows[s.Name].Provider == id {
				return fmt.Errorf("config models: provider %q is still used by the workflow %s", id, s.Name)
			}
		}
	}
	delete(c.Providers, id)
	if len(c.Providers) == 0 {
		c.Providers = nil
	}
	return nil
}
