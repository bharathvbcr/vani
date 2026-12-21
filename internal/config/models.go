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

// LLMModelPrices returns the conservative per-token prices (nano-USD) for a
// known provider/model pair from the switch's table.
func LLMModelPrices(providerID, modelID string) (inputNanoUSD, outputNanoUSD int64, ok bool) {
	p, found := lookupLLMProvider(providerID)
	if !found {
		return 0, 0, false
	}
	if modelID == "" && len(p.Models) > 0 {
		return p.Models[0].InputNanoUSD, p.Models[0].OutputNanoUSD, true
	}
	if m, found := p.model(modelID); found {
		return m.InputNanoUSD, m.OutputNanoUSD, true
	}
	return 0, 0, false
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
	if s.DecisionProvider == "" && s.LLMProvider == "" && len(s.Workflows) == 0 {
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
			case next.LLM.InputNanoUSDPerToken > 0:
				inPrice = next.LLM.InputNanoUSDPerToken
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
			case next.LLM.OutputNanoUSDPerToken > 0:
				outPrice = next.LLM.OutputNanoUSDPerToken
			}
		}
	
		next.LLM.Provider, next.LLM.Model = p.ID, s.Model
		next.LLM.TriageModel = ""
		if triageModel != "" && triageModel != s.Model {
			next.LLM.TriageModel = triageModel
		}
		next.LLM.InputNanoUSDPerToken = inPrice
		next.LLM.OutputNanoUSDPerToken = outPrice
	
		if raw, ok := next.LookupProvider(p.ID); ok {
			if host := ProviderHost(raw); host != "" && !slices.Contains(next.AllowedHosts, host) {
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
	kind, canon, valid := classifyWorkflowProvider(spec, prov, model)
	if !valid {
		return fmt.Errorf("config models: provider %q is not valid for workflow %s (%s)", prov, ws.Workflow, spec.Class)
	}
	if err := checkModelID(model); err != nil {
		return fmt.Errorf("config models: workflow %s model %q: %v", ws.Workflow, model, err)
	}
	if err := checkEnvVarName(ws.KeyEnv); err != nil {
		return fmt.Errorf("config models: workflow %s key_env %q: %v", ws.Workflow, ws.KeyEnv, err)
	}
	if !validKeychainService(ws.KeychainService) {
		return fmt.Errorf("config models: workflow %s keychain_service %q is not supported", ws.Workflow, ws.KeychainService)
	}
	switch kind {
	case BackendKindDecision:
		dp, ok := LookupDecisionProvider(canon)
		if !ok {
			return fmt.Errorf("config models: workflow %s decision provider %q is unknown", ws.Workflow, prov)
		}
		if model == "" {
			model = dp.DefaultModel
		}
		if owner := modelFamilyProvider(model); owner == "anthropic" {
			return fmt.Errorf("config models: workflow %s model %q belongs to anthropic, not %s", ws.Workflow, model, dp.ID)
		}
		if !slices.Contains(c.AllowedHosts, dp.Host) {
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
		p, ok := lookupLLMProvider(actual)
		if !ok {
			return fmt.Errorf("config models: workflow %s llm provider %q is not one of %s", ws.Workflow, actual, llmIDs())
		}
		if model == "" {
			if len(p.Models) > 0 {
				model = p.Models[0].ID
			}
		} else if _, ok := p.model(model); !ok {
			return fmt.Errorf("config models: workflow %s model %q is not a %s model this switch offers (%s)", ws.Workflow, model, p.ID, modelIDs(p))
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
