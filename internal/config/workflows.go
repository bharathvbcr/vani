package config

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// Canonical workflow names for Config.Workflows.
const (
	WorkflowTriage           = "triage"
	WorkflowEscalate         = "escalate"
	WorkflowAutofillDecision = "autofill_decision"
	WorkflowFieldTriage      = "fieldtriage"
	WorkflowAutofillReview   = "autofill_review"
	WorkflowContacts         = "contacts"
	WorkflowDraft            = "draft"
	WorkflowCover            = "cover"
	WorkflowResume           = "resume"
	WorkflowKBMatch          = "kbmatch"
	WorkflowDoctor           = "doctor"
	WorkflowTeacher          = "teacher"
	WorkflowAuditor          = "auditor"
)

// WorkflowClass describes which provider families a workflow accepts.
type WorkflowClass string

const (
	// WorkflowClassDecision accepts decision providers, built-in or custom
	// (autofill_decision also accepts lappi).
	WorkflowClassDecision WorkflowClass = "decision"
	// WorkflowClassLLM accepts every LLM provider in the registry.
	WorkflowClassLLM WorkflowClass = "llm"
	// WorkflowClassHybrid accepts both decision providers (openrouter, subq,
	// gemini-decision), Manvi LLM providers (anthropic, gemini) and custom ones
	// of either kind.
	WorkflowClassHybrid WorkflowClass = "hybrid"
	// WorkflowClassAutofillReview accepts CLI providers (claude-code, antigravity),
	// Manvi providers (manvi, anthropic, gemini), and dedicated decision providers
	// (openrouter, subq, gemini-decision), and custom ones of either kind.
	WorkflowClassAutofillReview WorkflowClass = "autofill_review"
)

// WorkflowBackendKind classifies what kind of backend a resolved workflow uses.
const (
	BackendKindDecision = "decision"
	BackendKindLLM      = "llm"
	BackendKindCLI      = "cli"
	BackendKindLappi    = "lappi"
)

// DecisionGeminiAlias names Google's Decisions API unambiguously on hybrid and
// autofill_review workflows where bare "gemini" selects the Manvi LLM provider.
const DecisionGeminiAlias = "gemini-decision"

// WorkflowLappi selects the local Lappi backend for autofill_decision.
const WorkflowLappi = "lappi"

// WorkflowSpec describes one canonical workflow in display order.
type WorkflowSpec struct {
	Name        string        `json:"workflow"`
	Label       string        `json:"label"`
	Class       WorkflowClass `json:"class"`
	Primary     bool          `json:"primary,omitempty"`
	Description string        `json:"description,omitempty"`
}

var workflowSpecs = []WorkflowSpec{
	{Name: WorkflowAutofillDecision, Label: "Autofill decisions", Class: WorkflowClassDecision, Primary: true,
		Description: "Form-field option and saved-answer decisions (fielddecide)"},
	{Name: WorkflowFieldTriage, Label: "Form field triage", Class: WorkflowClassHybrid, Primary: true,
		Description: "Classifies form fields in vani suggest"},
	{Name: WorkflowAutofillReview, Label: "Autofill review", Class: WorkflowClassAutofillReview, Primary: true,
		Description: "Full-form AI review in vani autofill"},
	{Name: WorkflowTriage, Label: "Posting triage", Class: WorkflowClassDecision,
		Description: "Primary decision model for job posting triage"},
	{Name: WorkflowEscalate, Label: "Triage escalation", Class: WorkflowClassLLM,
		Description: "Re-reads low-confidence triage slots"},
	{Name: WorkflowContacts, Label: "Contacts classification", Class: WorkflowClassHybrid,
		Description: "Classifies contact records in vani contacts"},
	{Name: WorkflowDraft, Label: "Drafts", Class: WorkflowClassLLM,
		Description: "Drafts application answers in vani draft and vani suggest"},
	{Name: WorkflowCover, Label: "Cover letters", Class: WorkflowClassLLM,
		Description: "Writes cover letters in vani cover"},
	{Name: WorkflowResume, Label: "Resume tailoring", Class: WorkflowClassLLM,
		Description: "Tailors resumes in vani resume"},
	{Name: WorkflowKBMatch, Label: "Knowledge base match", Class: WorkflowClassHybrid,
		Description: "Matches postings against the knowledge base in vani kbmatch"},
	{Name: WorkflowDoctor, Label: "Doctor diagnostics", Class: WorkflowClassLLM,
		Description: "Analyzes run history and drop samples in vani doctor"},
	{Name: WorkflowTeacher, Label: "Teacher labeling", Class: WorkflowClassLLM,
		Description: "Generates teacher readings in vani teacher"},
	{Name: WorkflowAuditor, Label: "Auditor calibration", Class: WorkflowClassLLM,
		Description: "Audits would-apply judgments in vani auditor"},
}

// WorkflowSpecs returns a copy of the canonical workflow specifications in display order.
func WorkflowSpecs() []WorkflowSpec {
	return slices.Clone(workflowSpecs)
}

// LookupWorkflowSpec returns the specification for a canonical workflow name.
func LookupWorkflowSpec(name string) (WorkflowSpec, bool) {
	for _, s := range workflowSpecs {
		if s.Name == name {
			return s, true
		}
	}
	return WorkflowSpec{}, false
}

// WorkflowModel configures a per-workflow model routing override in Config.Workflows.
// Any omitted field falls back to the workflow's global default (decide, llm,
// kbmatch, or autofill).
type WorkflowModel struct {
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	KeyEnv          string `json:"key_env,omitempty"`
	KeychainService string `json:"keychain_service,omitempty"`
}

// IsZero reports whether w sets no fields.
func (w WorkflowModel) IsZero() bool {
	return w.Provider == "" && w.Model == "" && w.KeyEnv == "" && w.KeychainService == ""
}

// ResolvedWorkflow is the effective routing for one workflow after applying
// Config.Workflows and deterministic fallbacks.
type ResolvedWorkflow struct {
	Workflow        string
	Provider        string
	Model           string
	KeyEnv          string
	KeychainService string
	BackendKind     string
	Source          string
	Overridden      bool
}

// ResolvedDecision is the effective decision backend settings for a decision-capable workflow.
type ResolvedDecision struct {
	Workflow        string
	Provider        string // openrouter, subq, gemini, or lappi
	Model           string
	KeyEnv          string
	KeychainService string
	Source          string
	Overridden      bool
}

// Configured reports whether a cloud decision model (openrouter, subq, gemini) is active.
func (r ResolvedDecision) Configured() bool {
	return r.Provider != "" && r.Provider != WorkflowLappi && r.Model != ""
}

// DecisionName returns the routing/ledger backend name for r.Model.
func (r ResolvedDecision) DecisionName() string {
	return BackendName(r.Model)
}

// ResolvedLLM is the effective Manvi LLM provider and model for an LLM-capable workflow.
type ResolvedLLM struct {
	Workflow        string
	Provider        string // anthropic or gemini
	Model           string
	KeyEnv          string
	KeychainService string
	InputNanoUSD    int64
	OutputNanoUSD   int64
	Source          string
	Overridden      bool
}

// Configured reports whether an LLM provider and model are active.
func (r ResolvedLLM) Configured() bool {
	return r.Provider != "" && r.Model != ""
}

// Prices returns the conservative per-token prices for r.
func (r ResolvedLLM) Prices() (int64, int64, error) {
	if r.InputNanoUSD > 0 && r.OutputNanoUSD > 0 {
		if r.InputNanoUSD > MaxNanoUSDPerToken || r.OutputNanoUSD > MaxNanoUSDPerToken {
			return 0, 0, fmt.Errorf("workflows.%s: per-token price above %d nano-USD", r.Workflow, MaxNanoUSDPerToken)
		}
		return r.InputNanoUSD, r.OutputNanoUSD, nil
	}
	return 0, 0, fmt.Errorf("workflows.%s: %s/%s has no configured per-token prices", r.Workflow, r.Provider, r.Model)
}

// isDecisionModelName reports whether model unambiguously names a Decisions API model.
func isDecisionModelName(model string) bool {
	return strings.HasPrefix(model, "gemini-decision") || strings.HasPrefix(model, "subq-") || strings.HasPrefix(model, "liquid/")
}

// classifyWorkflowProvider determines the BackendKind and canonical provider ID
// for (class, workflow, provider, model).
func (c Config) classifyWorkflowProvider(spec WorkflowSpec, provider, model string) (kind, canonical string, ok bool) {
	switch spec.Class {
	case WorkflowClassDecision:
		if spec.Name == WorkflowAutofillDecision && provider == WorkflowLappi {
			return BackendKindLappi, WorkflowLappi, true
		}
		if provider == DecisionGeminiAlias {
			return BackendKindDecision, DecisionGemini, true
		}
		if provider != "" {
			if p, found := c.LookupDecisionProvider(provider); found {
				return BackendKindDecision, p.ID, true
			}
		}
		return "", "", false

	case WorkflowClassLLM:
		if _, found := c.LookupLLMProvider(provider); found {
			return BackendKindLLM, provider, true
		}
		return "", "", false

	case WorkflowClassHybrid:
		switch provider {
		case DecisionOpenRouter, DecisionSubQ:
			return BackendKindDecision, provider, true
		case DecisionGeminiAlias:
			return BackendKindDecision, DecisionGemini, true
		case "anthropic":
			return BackendKindLLM, "anthropic", true
		case "gemini":
			if isDecisionModelName(model) {
				return BackendKindDecision, DecisionGemini, true
			}
			return BackendKindLLM, "gemini", true
		}
		return c.classifyCustomProvider(provider)

	case WorkflowClassAutofillReview:
		switch provider {
		case AutofillClaudeCode, AutofillAntigravity:
			return BackendKindCLI, provider, true
		case AutofillManvi:
			return BackendKindLLM, AutofillManvi, true
		case "anthropic":
			return BackendKindLLM, "anthropic", true
		case "gemini":
			if isDecisionModelName(model) {
				return BackendKindDecision, DecisionGemini, true
			}
			return BackendKindLLM, "gemini", true
		case DecisionOpenRouter, DecisionSubQ:
			return BackendKindDecision, provider, true
		case DecisionGeminiAlias:
			return BackendKindDecision, DecisionGemini, true
		}
		return c.classifyCustomProvider(provider)
	}
	return "", "", false
}

// classifyCustomProvider is the backend kind of a providers.<id> entry the
// config defines itself: its type says which.
func (c Config) classifyCustomProvider(id string) (kind, canonical string, ok bool) {
	p, found := c.Providers[id]
	if !found || IsBuiltinProvider(id) {
		return "", "", false
	}
	if p.Type == ProviderTypeDecisions {
		return BackendKindDecision, id, true
	}
	return BackendKindLLM, id, true
}

// defaultDecisionModel returns the model for a decision provider when a workflow
// entry omits Model, falling back to Decide's configured model for that provider
// and then the provider's built-in DefaultModel.
func (c Config) defaultDecisionModel(providerID string) string {
	if m := c.DecisionModelOf(providerID); m != "" {
		return m
	}
	if p, ok := c.LookupDecisionProvider(providerID); ok {
		return p.DefaultModel
	}
	return ""
}

// defaultLLMModel returns the model for an LLM provider when a workflow entry
// omits Model, preferring c.LLM when it uses the same provider, else the
// provider's default, else its first offered model.
func (c Config) defaultLLMModel(providerID string, preferTriage bool) string {
	if c.LLM.Provider == providerID {
		if preferTriage && c.LLM.EffectiveTriageModel() != "" {
			return c.LLM.EffectiveTriageModel()
		}
		if c.LLM.Model != "" {
			return c.LLM.Model
		}
	}
	p, ok := c.LookupLLMProvider(providerID)
	switch {
	case !ok:
		return ""
	case p.DefaultModel != "":
		return p.DefaultModel
	case len(p.Models) > 0:
		return p.Models[0].ID
	}
	return ""
}

// DefaultLLMModel is the model provider id serves when nothing names one: the
// configured llm.model on the configured provider, else the provider's default.
func (c Config) DefaultLLMModel(id string) string { return c.defaultLLMModel(id, false) }

// workflowEntry returns the configured WorkflowModel for name, if any.
func (c Config) workflowEntry(name string) (WorkflowModel, bool) {
	if c.Workflows == nil {
		return WorkflowModel{}, false
	}
	w, ok := c.Workflows[name]
	if !ok || w.IsZero() {
		return WorkflowModel{}, false
	}
	return w, true
}

// ResolveDecisionWorkflow resolves the decision backend for a decision-capable
// workflow (triage, autofill_decision, fieldtriage, contacts, kbmatch, autofill_review).
func (c Config) ResolveDecisionWorkflow(name string) ResolvedDecision {
	spec, ok := LookupWorkflowSpec(name)
	if !ok {
		return ResolvedDecision{Workflow: name}
	}
	resolveEntry := func(entry WorkflowModel, src string) (ResolvedDecision, bool) {
		prov := entry.Provider
		if prov == "" {
			prov = c.Decide.ProviderID()
		}
		kind, canon, valid := c.classifyWorkflowProvider(spec, prov, entry.Model)
		if !valid {
			return ResolvedDecision{}, false
		}
		if kind == BackendKindLappi {
			return ResolvedDecision{
				Workflow:   name,
				Provider:   WorkflowLappi,
				Model:      entry.Model,
				Source:     src,
				Overridden: true,
			}, true
		}
		if kind != BackendKindDecision {
			return ResolvedDecision{}, false
		}
		model := strings.TrimSpace(entry.Model)
		if model == "" {
			model = c.defaultDecisionModel(canon)
		}
		keyEnv := strings.TrimSpace(entry.KeyEnv)
		kc := strings.TrimSpace(entry.KeychainService)
		if p, ok := c.LookupDecisionProvider(canon); ok {
			if kc == "" {
				kc = p.KeychainService
			}
			if keyEnv == "" && canon == DecisionOpenRouter {
				keyEnv = c.Decide.OpenRouterKeyEnv
			}
		}
		return ResolvedDecision{
			Workflow:        name,
			Provider:        canon,
			Model:           model,
			KeyEnv:          keyEnv,
			KeychainService: kc,
			Source:          src,
			Overridden:      true,
		}, true
	}

	if entry, has := c.workflowEntry(name); has {
		if rd, ok := resolveEntry(entry, "workflows."+name); ok {
			return rd
		}
		// If a hybrid workflow explicitly binds an LLM provider, do not fall back
		// to global decide for its decision slot unless fieldtriage inherits autofill_decision.
		if spec.Class == WorkflowClassHybrid && entry.Provider != "" {
			return ResolvedDecision{Workflow: name, Source: "workflows." + name, Overridden: true}
		}
	}

	// fieldtriage inherits workflows.autofill_decision when configured to a cloud decision backend.
	if name == WorkflowFieldTriage {
		if ad, has := c.workflowEntry(WorkflowAutofillDecision); has {
			adSpec, _ := LookupWorkflowSpec(WorkflowAutofillDecision)
			prov := ad.Provider
			if prov == "" {
				prov = c.Decide.ProviderID()
			}
			if kind, canon, valid := c.classifyWorkflowProvider(adSpec, prov, ad.Model); valid && kind == BackendKindDecision {
				model := strings.TrimSpace(ad.Model)
				if model == "" {
					model = c.defaultDecisionModel(canon)
				}
				keyEnv := strings.TrimSpace(ad.KeyEnv)
				kc := strings.TrimSpace(ad.KeychainService)
				if p, ok := c.LookupDecisionProvider(canon); ok {
					if kc == "" {
						kc = p.KeychainService
					}
					if keyEnv == "" && canon == DecisionOpenRouter {
						keyEnv = c.Decide.OpenRouterKeyEnv
					}
				}
				return ResolvedDecision{
					Workflow:        name,
					Provider:        canon,
					Model:           model,
					KeyEnv:          keyEnv,
					KeychainService: kc,
					Source:          "workflows." + WorkflowAutofillDecision,
					Overridden:      true,
				}
			}
		}
	}

	// Fallback to global decide.
	if name == WorkflowAutofillDecision {
		// autofill_decision without an explicit override defaults to lappi when
		// decide.field_decisions is on, or unconfigured otherwise.
		if c.Decide.FieldDecisions && c.Decide.Lappi != nil {
			return ResolvedDecision{
				Workflow: name,
				Provider: WorkflowLappi,
				Source:   "decide.lappi",
			}
		}
		return ResolvedDecision{Workflow: name, Source: "decide"}
	}
	if name == WorkflowAutofillReview {
		return ResolvedDecision{Workflow: name, Source: "autofill"}
	}

	p, ok := c.LookupDecisionProvider(c.Decide.Provider)
	if !ok {
		return ResolvedDecision{Workflow: name, Source: "decide"}
	}
	keyEnv := ""
	if p.ID == DecisionOpenRouter {
		keyEnv = c.Decide.OpenRouterKeyEnv
	}
	return ResolvedDecision{
		Workflow:        name,
		Provider:        p.ID,
		Model:           c.DecisionModel(),
		KeyEnv:          keyEnv,
		KeychainService: p.KeychainService,
		Source:          "decide",
	}
}

// workflowPrefersTriageModel reports whether a workflow's global LLM fallback
// is llm.triage_model (as opposed to llm.model).
func workflowPrefersTriageModel(name string) bool {
	switch name {
	case WorkflowTriage, WorkflowEscalate, WorkflowFieldTriage, WorkflowContacts, WorkflowKBMatch, WorkflowTeacher, WorkflowAuditor:
		return true
	}
	return false
}

// ResumeModel writes resumes unless workflows.resume says otherwise: the owner's
// "Opus only" rule (docs/RUNTIME.md). llm.model never changes it, and an
// llm.provider other than anthropic leaves the workflow unconfigured, so
// resume content is not sent to a provider nobody chose for it.
const ResumeModel = "claude-opus-5-5"

// ResolveLLMWorkflow resolves the Manvi LLM provider, model, key settings, and
// per-token prices for an LLM-capable workflow.
func (c Config) ResolveLLMWorkflow(name string) ResolvedLLM {
	spec, ok := LookupWorkflowSpec(name)
	if !ok {
		return ResolvedLLM{Workflow: name}
	}
	preferTriage := workflowPrefersTriageModel(name)

	fillPrices := func(r *ResolvedLLM) {
		if r.Provider == "" {
			return
		}
		if r.Provider == c.LLM.Provider && (r.Model == c.LLM.Model || r.Model == c.LLM.EffectiveTriageModel()) {
			if in, out, err := c.LLM.Prices(); err == nil {
				r.InputNanoUSD, r.OutputNanoUSD = in, out
				return
			}
		}
		if in, out, ok := c.ModelPrices(r.Provider, r.Model); ok {
			r.InputNanoUSD, r.OutputNanoUSD = in, out
			return
		}
		if r.Provider == c.LLM.Provider {
			if in, out, err := c.LLM.Prices(); err == nil {
				r.InputNanoUSD, r.OutputNanoUSD = in, out
				return
			}
		}
	}

	fillKeychain := func(r *ResolvedLLM) {
		if r.KeychainService == "" {
			if p, ok := c.LookupLLMProvider(r.Provider); ok {
				r.KeychainService = p.KeychainService
			}
		}
	}

	if entry, has := c.workflowEntry(name); has {
		prov := entry.Provider
		if prov == "" || prov == AutofillManvi {
			prov = c.LLM.Provider
		}
		if prov != "" {
			kind, canon, valid := c.classifyWorkflowProvider(spec, prov, entry.Model)
			if valid && kind == BackendKindLLM {
				if canon == AutofillManvi {
					canon = c.LLM.Provider
				}
				model := strings.TrimSpace(entry.Model)
				if model == "" {
					if name == WorkflowKBMatch && canon == c.LLM.Provider && c.KBMatch.Model != "" {
						model = c.KBMatch.Model
					} else {
						model = c.defaultLLMModel(canon, preferTriage)
					}
				}
				r := ResolvedLLM{
					Workflow:        name,
					Provider:        canon,
					Model:           model,
					KeyEnv:          strings.TrimSpace(entry.KeyEnv),
					KeychainService: strings.TrimSpace(entry.KeychainService),
					Source:          "workflows." + name,
					Overridden:      true,
				}
				fillPrices(&r)
				fillKeychain(&r)
				return r
			}
		}
	}

	// Fallback to global llm / kbmatch.
	if c.LLM.Provider == "" {
		return ResolvedLLM{Workflow: name, Source: "llm"}
	}
	model := c.LLM.Model
	src := "llm"
	if name == WorkflowResume {
		if c.LLM.Provider != "anthropic" {
			return ResolvedLLM{Workflow: name, Source: "resume default"}
		}
		model, src = ResumeModel, "resume default"
	} else if name == WorkflowKBMatch {
		if c.KBMatch.Model != "" {
			model = c.KBMatch.Model
			src = "kbmatch"
		} else {
			model = c.LLM.EffectiveTriageModel()
			if c.LLM.TriageModel != "" {
				src = "llm.triage_model"
			}
		}
	} else if preferTriage {
		model = c.LLM.EffectiveTriageModel()
		if c.LLM.TriageModel != "" {
			src = "llm.triage_model"
		}
	}
	r := ResolvedLLM{
		Workflow: name,
		Provider: c.LLM.Provider,
		Model:    model,
		Source:   src,
	}
	fillPrices(&r)
	fillKeychain(&r)
	return r
}

// ResolveWorkflow returns the primary effective routing summary for any canonical
// workflow, used by `vani config models` and Settings UIs.
func (c Config) ResolveWorkflow(name string) ResolvedWorkflow {
	spec, ok := LookupWorkflowSpec(name)
	if !ok {
		return ResolvedWorkflow{Workflow: name}
	}

	switch spec.Class {
	case WorkflowClassDecision:
		rd := c.ResolveDecisionWorkflow(name)
		kind := BackendKindDecision
		if rd.Provider == WorkflowLappi {
			kind = BackendKindLappi
		} else if rd.Provider == "" {
			kind = ""
		}
		return ResolvedWorkflow{
			Workflow:        name,
			Provider:        rd.Provider,
			Model:           rd.Model,
			KeyEnv:          rd.KeyEnv,
			KeychainService: rd.KeychainService,
			BackendKind:     kind,
			Source:          rd.Source,
			Overridden:      rd.Overridden,
		}

	case WorkflowClassLLM:
		rl := c.ResolveLLMWorkflow(name)
		kind := BackendKindLLM
		if rl.Provider == "" {
			kind = ""
		}
		return ResolvedWorkflow{
			Workflow:        name,
			Provider:        rl.Provider,
			Model:           rl.Model,
			KeyEnv:          rl.KeyEnv,
			KeychainService: rl.KeychainService,
			BackendKind:     kind,
			Source:          rl.Source,
			Overridden:      rl.Overridden,
		}

	case WorkflowClassHybrid:
		if entry, has := c.workflowEntry(name); has {
			prov := entry.Provider
			if prov == "" {
				if name == WorkflowKBMatch && c.KBMatch.EffectiveBackend() == KBMatchLLM {
					prov = c.LLM.Provider
				} else {
					prov = c.Decide.ProviderID()
				}
			}
			if kind, _, valid := c.classifyWorkflowProvider(spec, prov, entry.Model); valid {
				if kind == BackendKindDecision {
					rd := c.ResolveDecisionWorkflow(name)
					return ResolvedWorkflow{
						Workflow:        name,
						Provider:        rd.Provider,
						Model:           rd.Model,
						KeyEnv:          rd.KeyEnv,
						KeychainService: rd.KeychainService,
						BackendKind:     BackendKindDecision,
						Source:          rd.Source,
						Overridden:      true,
					}
				}
				if kind == BackendKindLLM {
					rl := c.ResolveLLMWorkflow(name)
					return ResolvedWorkflow{
						Workflow:        name,
						Provider:        rl.Provider,
						Model:           rl.Model,
						KeyEnv:          rl.KeyEnv,
						KeychainService: rl.KeychainService,
						BackendKind:     BackendKindLLM,
						Source:          rl.Source,
						Overridden:      true,
					}
				}
			}
		}
		if name == WorkflowKBMatch {
			if c.KBMatch.EffectiveBackend() == KBMatchOpenRouter {
				rd := c.ResolveDecisionWorkflow(name)
				return ResolvedWorkflow{
					Workflow:        name,
					Provider:        rd.Provider,
					Model:           rd.Model,
					KeyEnv:          rd.KeyEnv,
					KeychainService: rd.KeychainService,
					BackendKind:     BackendKindDecision,
					Source:          "kbmatch",
				}
			}
			rl := c.ResolveLLMWorkflow(name)
			return ResolvedWorkflow{
				Workflow:        name,
				Provider:        rl.Provider,
				Model:           rl.Model,
				KeyEnv:          rl.KeyEnv,
				KeychainService: rl.KeychainService,
				BackendKind:     BackendKindLLM,
				Source:          rl.Source,
			}
		}
		// fieldtriage and contacts default to their decision backend when configured, else LLM.
		rd := c.ResolveDecisionWorkflow(name)
		if rd.Configured() {
			return ResolvedWorkflow{
				Workflow:        name,
				Provider:        rd.Provider,
				Model:           rd.Model,
				KeyEnv:          rd.KeyEnv,
				KeychainService: rd.KeychainService,
				BackendKind:     BackendKindDecision,
				Source:          rd.Source,
				Overridden:      rd.Overridden,
			}
		}
		rl := c.ResolveLLMWorkflow(name)
		return ResolvedWorkflow{
			Workflow:        name,
			Provider:        rl.Provider,
			Model:           rl.Model,
			KeyEnv:          rl.KeyEnv,
			KeychainService: rl.KeychainService,
			BackendKind:     BackendKindLLM,
			Source:          rl.Source,
			Overridden:      rl.Overridden,
		}

	case WorkflowClassAutofillReview:
		if entry, has := c.workflowEntry(name); has {
			prov := entry.Provider
			if prov == "" {
				prov = c.Autofill.EffectiveProvider()
			}
			kind, canon, valid := c.classifyWorkflowProvider(spec, prov, entry.Model)
			if valid {
				switch kind {
				case BackendKindCLI:
					model := strings.TrimSpace(entry.Model)
					if model == "" {
						if canon == AutofillClaudeCode {
							model = c.Autofill.EffectiveClaudeModel()
						} else {
							model = c.Autofill.AntigravityModel
						}
					}
					return ResolvedWorkflow{
						Workflow:    name,
						Provider:    canon,
						Model:       model,
						BackendKind: BackendKindCLI,
						Source:      "workflows." + name,
						Overridden:  true,
					}
				case BackendKindLLM:
					rl := c.ResolveLLMWorkflow(name)
					return ResolvedWorkflow{
						Workflow:        name,
						Provider:        rl.Provider,
						Model:           rl.Model,
						KeyEnv:          rl.KeyEnv,
						KeychainService: rl.KeychainService,
						BackendKind:     BackendKindLLM,
						Source:          "workflows." + name,
						Overridden:      true,
					}
				case BackendKindDecision:
					rd := c.ResolveDecisionWorkflow(name)
					return ResolvedWorkflow{
						Workflow:        name,
						Provider:        rd.Provider,
						Model:           rd.Model,
						KeyEnv:          rd.KeyEnv,
						KeychainService: rd.KeychainService,
						BackendKind:     BackendKindDecision,
						Source:          "workflows." + name,
						Overridden:      true,
					}
				}
			}
		}
		// Fallback to cfg.Autofill.
		prov := c.Autofill.EffectiveProvider()
		kind, canon, _ := c.classifyWorkflowProvider(spec, prov, "")
		switch kind {
		case BackendKindCLI:
			model := c.Autofill.AntigravityModel
			if canon == AutofillClaudeCode {
				model = c.Autofill.EffectiveClaudeModel()
			}
			return ResolvedWorkflow{
				Workflow:    name,
				Provider:    canon,
				Model:       model,
				BackendKind: BackendKindCLI,
				Source:      "autofill",
			}
		case BackendKindLLM:
			rl := c.ResolveLLMWorkflow(name)
			if canon != AutofillManvi && canon != "" {
				rl.Provider = canon
				rl.Model = c.defaultLLMModel(canon, false)
			}
			return ResolvedWorkflow{
				Workflow:        name,
				Provider:        rl.Provider,
				Model:           rl.Model,
				KeyEnv:          rl.KeyEnv,
				KeychainService: rl.KeychainService,
				BackendKind:     BackendKindLLM,
				Source:          "autofill",
			}
		case BackendKindDecision:
			model := c.defaultDecisionModel(canon)
			kc := ""
			keyEnv := ""
			if p, ok := c.LookupDecisionProvider(canon); ok {
				kc = p.KeychainService
				if canon == DecisionOpenRouter {
					keyEnv = c.Decide.OpenRouterKeyEnv
				}
			}
			return ResolvedWorkflow{
				Workflow:        name,
				Provider:        canon,
				Model:           model,
				KeyEnv:          keyEnv,
				KeychainService: kc,
				BackendKind:     BackendKindDecision,
				Source:          "autofill",
			}
		}
	}
	return ResolvedWorkflow{Workflow: name}
}

// anyWorkflowDecision reports whether any entry in c.Workflows configures a cloud decision provider.
func (c Config) anyWorkflowDecision() bool {
	for name, entry := range c.Workflows {
		if entry.IsZero() {
			continue
		}
		spec, ok := LookupWorkflowSpec(name)
		if !ok {
			continue
		}
		prov := entry.Provider
		if prov == "" && spec.Class == WorkflowClassDecision {
			prov = c.Decide.ProviderID()
		}
		if kind, _, valid := c.classifyWorkflowProvider(spec, prov, entry.Model); valid && kind == BackendKindDecision {
			return true
		}
	}
	return false
}

// anyWorkflowLLM reports whether any entry in c.Workflows configures a Manvi LLM provider.
func (c Config) anyWorkflowLLM() bool {
	for name, entry := range c.Workflows {
		if entry.IsZero() {
			continue
		}
		spec, ok := LookupWorkflowSpec(name)
		if !ok {
			continue
		}
		prov := entry.Provider
		if prov == "" && spec.Class == WorkflowClassLLM {
			prov = c.LLM.Provider
		}
		if kind, _, valid := c.classifyWorkflowProvider(spec, prov, entry.Model); valid && kind == BackendKindLLM {
			return true
		}
	}
	return false
}

func checkEnvVarName(s string) error {
	if s == "" {
		return nil
	}
	if len(s) > MaxModelName {
		return fmt.Errorf("is longer than %d bytes", MaxModelName)
	}
	for i, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '=' {
			return fmt.Errorf("must be a valid environment variable name")
		}
		if i == 0 && !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '_') {
			return fmt.Errorf("must start with a letter or underscore")
		}
		if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_') {
			return fmt.Errorf("must contain only ASCII letters, digits, or underscore")
		}
	}
	return nil
}

// validateWorkflows validates Config.Workflows entries against canonical names,
// provider classes, model IDs, pricing tables, credentials, and allowed_hosts.
func (c Config) validateWorkflows(add func(string, ...any)) {
	if len(c.Workflows) == 0 {
		return
	}
	allowed := make(map[string]bool, len(c.AllowedHosts))
	for _, h := range c.AllowedHosts {
		allowed[strings.ToLower(strings.TrimSpace(h))] = true
	}

	keys := make([]string, 0, len(c.Workflows))
	for k := range c.Workflows {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	for _, name := range keys {
		w := c.Workflows[name]
		prefix := "workflows." + name
		spec, ok := LookupWorkflowSpec(name)
		if !ok {
			add("%s: unknown workflow name", prefix)
			continue
		}
		if w.IsZero() {
			continue
		}
		if err := checkModelID(w.Model); err != nil {
			add("%s.model %q: %v", prefix, w.Model, err)
		}
		if err := checkEnvVarName(w.KeyEnv); err != nil {
			add("%s.key_env %q: %v", prefix, w.KeyEnv, err)
		}
		if err := ValidKeychainService(w.KeychainService); err != nil {
			add("%s.keychain_service %q: %v", prefix, w.KeychainService, err)
		}

		prov := w.Provider
		if prov == "" {
			switch spec.Class {
			case WorkflowClassDecision:
				prov = c.Decide.ProviderID()
			case WorkflowClassLLM:
				prov = c.LLM.Provider
			case WorkflowClassHybrid:
				if name == WorkflowKBMatch && c.KBMatch.EffectiveBackend() == KBMatchLLM {
					prov = c.LLM.Provider
				} else {
					prov = c.Decide.ProviderID()
				}
			case WorkflowClassAutofillReview:
				prov = c.Autofill.EffectiveProvider()
			}
		}
		if prov == "" {
			add("%s: provider is required when no global default provider is configured", prefix)
			continue
		}

		kind, canon, valid := c.classifyWorkflowProvider(spec, prov, w.Model)
		if !valid {
			add("%s.provider %q is not valid for workflow %s (%s)", prefix, w.Provider, name, spec.Class)
			continue
		}

		switch kind {
		case BackendKindDecision:
			dp, ok := c.LookupDecisionProvider(canon)
			if !ok {
				add("%s.provider %q is not a known decision provider", prefix, w.Provider)
				continue
			}
			if w.Model != "" {
				if owner := modelFamilyProvider(w.Model); owner == "anthropic" {
					add("%s.model %q belongs to anthropic, not decision provider %s", prefix, w.Model, canon)
				} else if IsBuiltinProvider(canon) && canon != DecisionGemini && strings.HasPrefix(w.Model, "gemini-") {
					add("%s.model %q belongs to gemini, not decision provider %s", prefix, w.Model, canon)
				} else if canon == DecisionGemini && strings.HasPrefix(w.Model, "subq-") {
					add("%s.model %q belongs to subq, not decision provider %s", prefix, w.Model, canon)
				}
			}
			if dp.Host != "" && !allowed[strings.ToLower(dp.Host)] {
				add("%s: decision provider %s requires %q in allowed_hosts", prefix, dp.ID, dp.Host)
			}

		case BackendKindLLM:
			actualProv := canon
			if actualProv == AutofillManvi {
				actualProv = c.LLM.Provider
			}
			if actualProv == "" {
				add("%s: provider %q needs llm.provider in config", prefix, w.Provider)
				continue
			}
			if w.Model != "" {
				direct, isDirect := c.IsDirectFirstPartyProvider(actualProv)
				if owner := modelFamilyProvider(w.Model); isDirect && owner != "" && owner != direct {
					add("%s.model %q belongs to the %s provider, but %s.provider is %s", prefix, w.Model, owner, prefix, actualProv)
				}
				if isDirect && isDecisionModelName(w.Model) {
					add("%s.model %q is a decision model, not an llm model for %s", prefix, w.Model, actualProv)
				}
			}
			rl := c.ResolveLLMWorkflow(name)
			if _, _, err := rl.Prices(); err != nil {
				add("%v", err)
			}

		case BackendKindCLI:
			if w.Model != "" && !autofillModelRE.MatchString(w.Model) {
				add("%s.model %q is not a valid CLI model id", prefix, w.Model)
			}
			if w.KeyEnv != "" || w.KeychainService != "" {
				add("%s: CLI provider %s uses your own CLI login and does not accept key_env or keychain_service", prefix, canon)
			}

		case BackendKindLappi:
			if w.KeyEnv != "" || w.KeychainService != "" {
				add("%s: local provider lappi does not accept key_env or keychain_service", prefix)
			}
		}
	}
}
