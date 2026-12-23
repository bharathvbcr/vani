package config

import (
	"cmp"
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
	// ContextWindow, MaxOutputTokens and EffortLevels are what the provider's
	// own model list states, saved with a model this build does not know. Zero
	// or empty means not stated.
	ContextWindow   int      `json:"context_window,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	EffortLevels    []string `json:"effort_levels,omitempty"`
}

// LLMProviderChoice is one llm.provider the switch offers.
type LLMProviderChoice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Host is the provider's default API hostname, added to allowed_hosts when
	// the provider is selected through ApplyModelSelection.
	Host string `json:"host,omitempty"`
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

// WorkflowSelection sets or clears one per-workflow routing entry in
// Config.Workflows during ApplyModelSelection.
type WorkflowSelection struct {
	Workflow        string
	Provider        string
	Model           string
	KeyEnv          string
	KeychainService string
	// Clear removes workflows.<Workflow> so it falls back to global defaults.
	Clear bool
}

// SavedModel is one model entry to keep under a provider.
type SavedModel struct {
	Provider string `json:"provider"`
	LLMModelChoice
}

// ModelSelection is what the Mac app's model switch sets (`vani config models
// --set`). An empty field leaves that part of the config as it is.
type ModelSelection struct {
	// DecisionProvider is a DecisionProviders id.
	DecisionProvider string
	// DecisionModel is the model id DecisionProvider (or, when that is empty,
	// the configured decision provider) is asked.
	DecisionModel string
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
	// SaveModels are model entries to save first (from the provider's live
	// list), so the selection finds their prices and limits.
	SaveModels []SavedModel
	// Workflows updates individual entries in Config.Workflows atomically.
	Workflows []WorkflowSelection
}

// ErrNoSelection is a ModelSelection that names nothing to change.
var ErrNoSelection = errors.New("config models: nothing to set")

// ApplyModelSelection applies s to c. The caller validates the result
// (Update does). Any configured provider's non-loopback host is added to
// allowed_hosts, so choosing it is one step; its other settings, and the other
// providers', are kept.
func (c *Config) ApplyModelSelection(s ModelSelection) error {
	if s.DecisionProvider == "" && s.DecisionModel == "" && s.LLMProvider == "" && len(s.Workflows) == 0 && len(s.SaveModels) == 0 {
		return ErrNoSelection
	}
	next := *c
	next.AllowedHosts = slices.Clone(c.AllowedHosts)
	if c.Workflows != nil {
		next.Workflows = make(map[string]WorkflowModel, len(c.Workflows))
		for k, v := range c.Workflows {
			next.Workflows[k] = v
		}
	}
	for _, m := range s.SaveModels {
		if err := next.UpsertModel(m.Provider, m.LLMModelChoice); err != nil {
			return err
		}
	}
	if s.DecisionProvider != "" {
		p, ok := c.LookupDecisionProvider(s.DecisionProvider)
		if !ok {
			return fmt.Errorf("config models: decision provider %q is not one of %s", s.DecisionProvider, c.decisionIDs())
		}
		next.Decide.Provider = p.ID
		if p.ID == DecisionOpenRouter {
			// The default writes no key, so the file stays readable by an
			// older vani.
			next.Decide.Provider = ""
			if next.Decide.OpenRouterModel == "" {
				next.Decide.OpenRouterModel = p.DefaultModel
			}
			if next.Decide.OpenRouterKeyEnv == "" {
				next.Decide.OpenRouterKeyEnv = "OPENROUTER_API_KEY"
			}
		}
		if p.Host != "" && !slices.Contains(next.AllowedHosts, p.Host) {
			next.AllowedHosts = append(next.AllowedHosts, p.Host)
		}
	}
	if s.DecisionModel != "" {
		if err := next.setDecisionModel(next.Decide.ProviderID(), s.DecisionModel); err != nil {
			return err
		}
	}
	if s.LLMProvider == "" {
		if s.Model != "" || s.TriageModel != "" {
			return errors.New("config models: a model needs its llm provider")
		}
	}
	if s.LLMProvider != "" {
		p, ok := next.LookupLLMProvider(s.LLMProvider)
		if !ok {
			return fmt.Errorf("config models: llm provider %q is not one of %s", s.LLMProvider, next.llmIDs())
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
		if directProvider, direct := next.IsDirectFirstPartyProvider(p.ID); direct {
			if owner := modelFamilyProvider(s.Model); owner != "" && owner != directProvider {
				return fmt.Errorf("config models: model %q belongs to the %s provider, not %s", s.Model, owner, p.ID)
			}
			if owner := modelFamilyProvider(s.TriageModel); owner != "" && owner != directProvider {
				return fmt.Errorf("config models: triage model %q belongs to the %s provider, not %s", s.TriageModel, owner, p.ID)
			}
		}

		triageModel := s.TriageModel
		needsDistinctTriage := next.Decide.EscalateEnabled() || (next.Decide.Shadow == "llm" && next.Decide.ShadowOnDropCandidates())
		if triageModel == "" && needsDistinctTriage {
			triageModel = p.distinctTriagePreset(s.Model)
		}

		// llm.input/output_nano_usd_per_token meter both llm models, so they are
		// the higher of the two: the selection's own prices, else each model's
		// (ModelPrices). What the config already says is kept only for the very
		// models it was said of: another model's price would misstate the spend
		// the daily cap measures. A model left without one is refused.
		inPrice, outPrice := s.InputNanoUSD, s.OutputNanoUSD
		if inPrice < 0 || outPrice < 0 || inPrice > MaxNanoUSDPerToken || outPrice > MaxNanoUSDPerToken {
			return fmt.Errorf("config models: per-token prices must be within 0..%d nano-USD", MaxNanoUSDPerToken)
		}
		if err := next.rememberModel(p.ID, s.Model, inPrice, outPrice); err != nil {
			return err
		}
		if triageModel != s.Model {
			if err := next.rememberModel(p.ID, triageModel, 0, 0); err != nil {
				return err
			}
		}
		reg, _ := next.LookupProvider(p.ID)
		mi, mo := reg.modelPrices(s.Model)
		if triageModel != "" {
			ti, to := reg.modelPrices(triageModel)
			mi, mo = bothPrices(mi, ti), bothPrices(mo, to)
		}
		if priced := func(id string) bool { return id == "" || id == next.LLM.Model || id == next.LLM.TriageModel }; p.ID == next.LLM.Provider && priced(s.Model) && priced(triageModel) {
			mi, mo = cmp.Or(mi, next.LLM.InputNanoUSDPerToken), cmp.Or(mo, next.LLM.OutputNanoUSDPerToken)
		}
		if inPrice == 0 {
			inPrice = mi
		}
		if outPrice == 0 {
			outPrice = mo
		}
		if inPrice == 0 || outPrice == 0 {
			return fmt.Errorf("config models: no price is known for %s; give its input and output price", strings.Join(slices.Compact(slices.DeleteFunc([]string{s.Model, triageModel}, func(id string) bool {
				mi, mo := reg.modelPrices(id)
				return id == "" || mi > 0 && mo > 0
			})), " and "))
		}
		next.LLM.Provider, next.LLM.Model = p.ID, s.Model
		next.LLM.TriageModel = ""
		if triageModel != "" && triageModel != s.Model {
			next.LLM.TriageModel = triageModel
		}
		next.LLM.InputNanoUSDPerToken = inPrice
		next.LLM.OutputNanoUSDPerToken = outPrice

		if raw, ok := next.LookupProvider(p.ID); ok {
			if host := selectedProviderHost(raw); host != "" && !slices.Contains(next.AllowedHosts, host) {
				next.AllowedHosts = append(next.AllowedHosts, host)
			}
		}
	}
	for _, ws := range s.Workflows {
		if err := next.applyWorkflowSelection(ws); err != nil {
			return err
		}
	}
	*c = next
	return nil
}

// bothPrices is the higher of two models' prices, or 0 (unknown) when either is.
func bothPrices(a, b int64) int64 {
	if a == 0 || b == 0 {
		return 0
	}
	return max(a, b)
}

func (c *Config) applyWorkflowSelection(ws WorkflowSelection) error {
	spec, ok := LookupWorkflowSpec(ws.Workflow)
	if !ok {
		return fmt.Errorf("config models: unknown workflow %q", ws.Workflow)
	}
	if ws.Clear {
		if c.Workflows != nil {
			delete(c.Workflows, ws.Workflow)
			if len(c.Workflows) == 0 {
				c.Workflows = nil
			}
		}
		return nil
	}
	prov := strings.TrimSpace(ws.Provider)
	model := strings.TrimSpace(ws.Model)
	if prov == "" {
		return fmt.Errorf("config models: workflow %q needs a provider", ws.Workflow)
	}
	kind, canon, valid := c.classifyWorkflowProvider(spec, prov, model)
	if !valid {
		return fmt.Errorf("config models: provider %q is not valid for workflow %s (%s)", prov, ws.Workflow, spec.Class)
	}
	if err := checkModelID(model); err != nil {
		return fmt.Errorf("config models: workflow %s model %q: %v", ws.Workflow, model, err)
	}
	if err := checkEnvVarName(ws.KeyEnv); err != nil {
		return fmt.Errorf("config models: workflow %s key_env %q: %v", ws.Workflow, ws.KeyEnv, err)
	}
	if err := ValidKeychainService(ws.KeychainService); err != nil {
		return fmt.Errorf("config models: workflow %s keychain_service %q: %w", ws.Workflow, ws.KeychainService, err)
	}
	switch kind {
	case BackendKindDecision:
		dp, ok := c.LookupDecisionProvider(canon)
		if !ok {
			return fmt.Errorf("config models: workflow %s decision provider %q is unknown", ws.Workflow, prov)
		}
		if model == "" {
			model = c.defaultDecisionModel(canon)
		}
		if owner := modelFamilyProvider(model); owner == "anthropic" {
			return fmt.Errorf("config models: workflow %s model %q belongs to anthropic, not %s", ws.Workflow, model, dp.ID)
		}
		if dp.Host != "" && !slices.Contains(c.AllowedHosts, dp.Host) {
			c.AllowedHosts = append(c.AllowedHosts, dp.Host)
		}
	case BackendKindLLM:
		actual := canon
		if actual == AutofillManvi {
			actual = c.LLM.Provider
		}
		if actual == "" {
			return fmt.Errorf("config models: workflow %s provider %q needs llm.provider in config", ws.Workflow, prov)
		}
		p, ok := c.LookupLLMProvider(actual)
		if !ok {
			return fmt.Errorf("config models: workflow %s llm provider %q is not one of %s", ws.Workflow, actual, c.llmIDs())
		}
		if model == "" {
			model = c.defaultLLMModel(p.ID, workflowPrefersTriageModel(ws.Workflow))
		}
		if direct, ok := c.IsDirectFirstPartyProvider(p.ID); ok {
			if owner := modelFamilyProvider(model); owner != "" && owner != direct {
				return fmt.Errorf("config models: workflow %s model %q belongs to the %s provider, not %s", ws.Workflow, model, owner, p.ID)
			}
		}
		if err := c.rememberModel(p.ID, model, 0, 0); err != nil {
			return err
		}
		if raw, ok := c.LookupProvider(p.ID); ok {
			if host := selectedProviderHost(raw); host != "" && !slices.Contains(c.AllowedHosts, host) {
				c.AllowedHosts = append(c.AllowedHosts, host)
			}
		}
	case BackendKindCLI:
		if model != "" && !autofillModelRE.MatchString(model) {
			return fmt.Errorf("config models: workflow %s model %q is not a valid CLI model id", ws.Workflow, model)
		}
	}
	if c.Workflows == nil {
		c.Workflows = map[string]WorkflowModel{}
	}
	c.Workflows[ws.Workflow] = WorkflowModel{
		Provider:        prov,
		Model:           model,
		KeyEnv:          strings.TrimSpace(ws.KeyEnv),
		KeychainService: strings.TrimSpace(ws.KeychainService),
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
