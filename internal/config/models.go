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
	// KeychainService is the login Keychain item the app passes the key from;
	// empty for anthropic, whose key anthropic-account supplies.
	KeychainService string           `json:"keychain_service,omitempty"`
	KeyEnvs         []string         `json:"key_envs,omitempty"`
	Models          []LLMModelChoice `json:"models"`
}

// llmProviders is the switch's table. Prices are list prices, in nano-USD
// per token ($1 per million tokens = 1000):
//   - Claude: Anthropic's model table (claude-api skill, cached 2026-11-03).
//     Haiku 5.5 is $0.10/$0.50 up to 100K-token prompts and $0.50/$2.50
//     beyond; the higher rate is used, since over-stating only refuses early.
//   - Gemini 4 Hydrogen: $1.50/$7.50 paid tier, thinking included
//     (aistudio.google.com/docs/pricing, read 2026-11-17), which are also the
//     conservative Gemini defaults (GeminiInputNanoUSD).
var llmProviders = []LLMProviderChoice{
	{ID: "anthropic", Label: "Claude (Manvi)", Models: []LLMModelChoice{
		{ID: "claude-opus-5-5", Label: "Claude Opus 5.5", InputNanoUSD: 4000, OutputNanoUSD: 20000},
		{ID: "claude-sonnet-5-5", Label: "Claude Sonnet 5.5", InputNanoUSD: 2000, OutputNanoUSD: 10000},
		{ID: "claude-haiku-5-5", Label: "Claude Haiku 5.5", InputNanoUSD: 500, OutputNanoUSD: 2500},
	}},
	{ID: "gemini", Label: "Google AI Studio", KeychainService: KeychainGemini, KeyEnvs: GeminiKeyEnvs, Models: []LLMModelChoice{
		{ID: "gemini-4-hydrogen", Label: "Gemini 4 Hydrogen", InputNanoUSD: 1500, OutputNanoUSD: 7500},
	}},
}

// LLMProviders is a copy of the switch's table.
func LLMProviders() []LLMProviderChoice {
	out := slices.Clone(llmProviders)
	for i := range out {
		out[i].KeyEnvs = slices.Clone(out[i].KeyEnvs)
		out[i].Models = slices.Clone(out[i].Models)
	}
	return out
}

func lookupLLMProvider(id string) (LLMProviderChoice, bool) {
	for _, p := range llmProviders {
		if p.ID == id {
			return p, true
		}
	}
	return LLMProviderChoice{}, false
}

func (p LLMProviderChoice) model(id string) (LLMModelChoice, bool) {
	for _, m := range p.Models {
		if m.ID == id {
			return m, true
		}
	}
	return LLMModelChoice{}, false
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
	// LLMProvider is an LLMProviders id; Model and TriageModel are models of
	// that provider (TriageModel empty means Model). Setting a provider sets
	// all three and both prices together, so no model is left metered at
	// another provider's prices or named under the wrong provider.
	LLMProvider string
	Model       string
	TriageModel string
	// Workflows updates individual entries in Config.Workflows atomically.
	Workflows []WorkflowSelection
}

// ErrNoSelection is a ModelSelection that names nothing to change.
var ErrNoSelection = errors.New("config models: nothing to set")

// ApplyModelSelection applies s to c. The caller validates the result
// (Update does). A decision provider's host is added to allowed_hosts, so
// choosing it is one step; its other settings, and the other providers',
// are kept.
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
		p, ok := LookupDecisionProvider(s.DecisionProvider)
		if !ok {
			return fmt.Errorf("config models: decision provider %q is not one of %s", s.DecisionProvider, decisionIDs())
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
		if !slices.Contains(next.AllowedHosts, p.Host) {
			next.AllowedHosts = append(next.AllowedHosts, p.Host)
		}
	}
	if s.LLMProvider == "" {
		if s.Model != "" || s.TriageModel != "" {
			return errors.New("config models: a model needs its llm provider")
		}
	} else {
		p, ok := lookupLLMProvider(s.LLMProvider)
		if !ok {
			return fmt.Errorf("config models: llm provider %q is not one of %s", s.LLMProvider, llmIDs())
		}
		m, ok := p.model(s.Model)
		if !ok {
			return fmt.Errorf("config models: %q is not a %s model this switch offers (%s)", s.Model, p.ID, modelIDs(p))
		}
		t := m
		if s.TriageModel != "" {
			if t, ok = p.model(s.TriageModel); !ok {
				return fmt.Errorf("config models: triage model %q is not a %s model this switch offers (%s)", s.TriageModel, p.ID, modelIDs(p))
			}
		}
		next.LLM.Provider, next.LLM.Model = p.ID, m.ID
		next.LLM.TriageModel = ""
		if t.ID != m.ID {
			next.LLM.TriageModel = t.ID
		}
		// The configured prices meter llm.model, and any model the provider's own
		// table does not price (Gemini publishes none to Manvi): the higher of the
		// two models' rates, so the triage tier is never under-metered.
		next.LLM.InputNanoUSDPerToken = max(m.InputNanoUSD, t.InputNanoUSD)
		next.LLM.OutputNanoUSDPerToken = max(m.OutputNanoUSD, t.OutputNanoUSD)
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

func decisionIDs() string {
	var ids []string
	for _, p := range decisionProviders {
		ids = append(ids, p.ID)
	}
	return fmt.Sprint(ids)
}

func llmIDs() string {
	var ids []string
	for _, p := range llmProviders {
		ids = append(ids, p.ID)
	}
	return fmt.Sprint(ids)
}

func modelIDs(p LLMProviderChoice) string {
	var ids []string
	for _, m := range p.Models {
		ids = append(ids, m.ID)
	}
	return fmt.Sprint(ids)
}
