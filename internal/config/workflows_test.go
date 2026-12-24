package config

import (
	"slices"
	"strings"
	"testing"
)

func TestWorkflowsBackwardsCompatibleWithoutSection(t *testing.T) {
	cfg := Default()
	cfg.LLM = LLM{
		Provider:              "anthropic",
		Model:                 "claude-opus-5-5",
		TriageModel:           "claude-sonnet-5-5",
		InputNanoUSDPerToken:  4000,
		OutputNanoUSDPerToken: 20000,
	}
	cfg.Decide = Decide{
		Provider:         DecisionOpenRouter,
		OpenRouterModel:  "liquid/d1.2-ultra",
		OpenRouterKeyEnv: "OPENROUTER_API_KEY",
		DailyUSD:         DailyUSD{OpenRouter: 5, LLM: 10},
	}
	cfg.Autofill = Autofill{Provider: "claude-code"}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("default config without workflows failed validation: %v", err)
	}

	// All 13 canonical workflows must resolve deterministically.
	specs := WorkflowSpecs()
	if len(specs) != 13 {
		t.Fatalf("WorkflowSpecs() len = %d, want 13", len(specs))
	}

	// triage and fieldtriage inherit decide.provider; autofill_decision defaults to off (empty) when lappi_enabled is false.
	for _, name := range []string{WorkflowTriage, WorkflowFieldTriage} {
		r := cfg.ResolveWorkflow(name)
		if r.Overridden || r.Provider != DecisionOpenRouter || r.Model != "liquid/d1.2-ultra" {
			t.Errorf("%s resolved to %+v, want inherited openrouter", name, r)
		}
		d := cfg.ResolveDecisionWorkflow(name)
		dp, ok := cfg.DecisionProviderFor(d)
		if d.Provider != DecisionOpenRouter || d.Model != "liquid/d1.2-ultra" || !ok || dp.Host != "openrouter.ai" {
			t.Errorf("%s decision resolved to %+v (dp=%+v, ok=%v)", name, d, dp, ok)
		}
	}
	if d := cfg.ResolveDecisionWorkflow(WorkflowAutofillDecision); d.Overridden || d.Configured() {
		t.Errorf("autofill_decision without override or lappi_enabled = %+v, want disabled", d)
	}

	// Triage-tier LLM workflows inherit llm.triage_model.
	for _, name := range []string{WorkflowEscalate, WorkflowContacts, WorkflowKBMatch, WorkflowTeacher, WorkflowAuditor} {
		if r := cfg.ResolveLLMWorkflow(name); r.Provider != "anthropic" || r.Model != "claude-sonnet-5-5" || r.Overridden {
			t.Errorf("%s resolved to %+v, want inherited claude-sonnet-5-5", name, r)
		}
	}

	// Primary LLM workflows inherit llm.provider + llm.model.
	for _, name := range []string{WorkflowDraft, WorkflowCover, WorkflowResume, WorkflowDoctor} {
		r := cfg.ResolveLLMWorkflow(name)
		want := "claude-opus-5-5"
		if name == WorkflowResume {
			want = ResumeModel
		}
		if r.Overridden || r.Provider != "anthropic" || r.Model != want {
			t.Errorf("%s resolved to %+v, want inherited anthropic/%s", name, r, want)
		}
	}

	// Autofill review inherits autofill.provider.
	if r := cfg.ResolveWorkflow(WorkflowAutofillReview); r.Overridden || r.Provider != "claude-code" {
		t.Errorf("autofill_review resolved to %+v, want inherited claude-code", r)
	}
}

func TestWorkflowsIndependentRoutingAndFieldTriageInheritance(t *testing.T) {
	cfg := Default()
	cfg.AllowedHosts = append(cfg.AllowedHosts, "api.subq.ai", "generativelanguage.googleapis.com")
	cfg.LLM = LLM{
		Provider:              "gemini",
		Model:                 "gemini-4-hydrogen",
		InputNanoUSDPerToken:  1500,
		OutputNanoUSDPerToken: 7500,
	}
	cfg.Decide = Decide{
		Provider:         DecisionOpenRouter,
		OpenRouterModel:  "liquid/d1.2-ultra",
		OpenRouterKeyEnv: "OPENROUTER_API_KEY",
		DailyUSD:         DailyUSD{OpenRouter: 5, LLM: 10},
	}
	cfg.Workflows = map[string]WorkflowModel{
		WorkflowAutofillDecision: {Provider: DecisionSubQ},
		WorkflowResume:           {Provider: "anthropic", Model: "claude-opus-5-5"},
		WorkflowAutofillReview:   {Provider: DecisionGeminiAlias},
	}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid workflows config refused: %v", err)
	}

	// triage stays on global openrouter.
	if d := cfg.ResolveDecisionWorkflow(WorkflowTriage); d.Provider != DecisionOpenRouter || d.Overridden {
		t.Errorf("triage = %+v, want inherited openrouter", d)
	}
	// autofill_decision uses subq.
	if d := cfg.ResolveDecisionWorkflow(WorkflowAutofillDecision); d.Provider != DecisionSubQ || !d.Overridden || d.Model != "subq-snap-1.2" {
		t.Errorf("autofill_decision = %+v, want explicit subq", d)
	}
	// fieldtriage inherits from workflows.autofill_decision when not explicitly overridden.
	if d := cfg.ResolveDecisionWorkflow(WorkflowFieldTriage); d.Provider != DecisionSubQ || d.Source != "workflows.autofill_decision" {
		t.Errorf("fieldtriage = %+v, want subq from workflows.autofill_decision", d)
	}
	// resume uses anthropic while draft stays on global gemini.
	if r := cfg.ResolveLLMWorkflow(WorkflowResume); r.Provider != "anthropic" || r.Model != "claude-opus-5-5" || !r.Overridden {
		t.Errorf("resume = %+v, want explicit anthropic/claude-opus-5-5", r)
	}
	if r := cfg.ResolveLLMWorkflow(WorkflowDraft); r.Provider != "gemini" || r.Model != "gemini-4-hydrogen" || r.Overridden {
		t.Errorf("draft = %+v, want inherited gemini/gemini-4-hydrogen", r)
	}
	// autofill_review canonicalizes gemini-decision to decision backend gemini/gemini-decision-1.
	if r := cfg.ResolveWorkflow(WorkflowAutofillReview); r.Provider != DecisionGemini || r.Model != "gemini-decision-1" || r.BackendKind != BackendKindDecision || !r.Overridden {
		t.Errorf("autofill_review = %+v, want explicit decision gemini/gemini-decision-1", r)
	}
}

func TestWorkflowsValidationRejectsInvalidConfigs(t *testing.T) {
	base := func() Config {
		c := Default()
		c.AllowedHosts = append(c.AllowedHosts, "api.subq.ai", "generativelanguage.googleapis.com")
		c.LLM = LLM{Provider: "anthropic", Model: "claude-opus-5-5", InputNanoUSDPerToken: 4000, OutputNanoUSDPerToken: 20000}
		return c
	}

	cases := []struct {
		name string
		edit func(*Config)
		want string
	}{
		{
			name: "unknown workflow name",
			edit: func(c *Config) { c.Workflows = map[string]WorkflowModel{"not_a_workflow": {Provider: "gemini"}} },
			want: "unknown workflow",
		},
		{
			name: "decision provider on llm-only workflow",
			edit: func(c *Config) { c.Workflows = map[string]WorkflowModel{WorkflowDraft: {Provider: DecisionSubQ}} },
			want: "workflows.draft.provider",
		},
		{
			name: "llm provider on decision-only workflow",
			edit: func(c *Config) {
				c.Workflows = map[string]WorkflowModel{WorkflowAutofillDecision: {Provider: "anthropic"}}
			},
			want: "workflows.autofill_decision.provider",
		},
		{
			name: "mismatched provider and model",
			edit: func(c *Config) {
				c.Workflows = map[string]WorkflowModel{WorkflowResume: {Provider: "anthropic", Model: "gemini-4-hydrogen"}}
			},
			want: "workflows.resume.model",
		},
		{
			name: "invalid key_env name",
			edit: func(c *Config) {
				c.Workflows = map[string]WorkflowModel{WorkflowDraft: {Provider: "gemini", Model: "gemini-4-hydrogen", KeyEnv: "bad-env-name!"}}
			},
			want: "workflows.draft.key_env",
		},
		{
			name: "invalid keychain_service with spaces",
			edit: func(c *Config) {
				c.Workflows = map[string]WorkflowModel{WorkflowDraft: {Provider: "gemini", Model: "gemini-4-hydrogen", KeychainService: "bad service"}}
			},
			want: "workflows.draft.keychain_service",
		},
		{
			name: "missing allowed_hosts for decision workflow",
			edit: func(c *Config) {
				c.AllowedHosts = []string{"openrouter.ai"}
				c.Workflows = map[string]WorkflowModel{WorkflowAutofillDecision: {Provider: DecisionSubQ}}
			},
			want: "api.subq.ai",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base()
			tc.edit(&cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}

func TestApplyModelSelectionWorkflowsAtomicAndAllowedHosts(t *testing.T) {
	cfg := Default()
	cfg.LLM = LLM{Provider: "gemini", Model: "gemini-4-hydrogen", InputNanoUSDPerToken: 1500, OutputNanoUSDPerToken: 7500}
	cfg.AllowedHosts = []string{"openrouter.ai"}

	// Valid multi-workflow selection appends required decision host and validates cleanly.
	err := cfg.ApplyModelSelection(ModelSelection{
		Workflows: []WorkflowSelection{
			{Workflow: WorkflowAutofillDecision, Provider: DecisionSubQ},
			{Workflow: WorkflowResume, Provider: "anthropic", Model: "claude-opus-5-5"},
		},
	})
	if err != nil {
		t.Fatalf("ApplyModelSelection failed: %v", err)
	}
	if cfg.Workflows[WorkflowAutofillDecision].Provider != DecisionSubQ {
		t.Errorf("autofill_decision = %+v", cfg.Workflows[WorkflowAutofillDecision])
	}
	if cfg.Workflows[WorkflowResume].Provider != "anthropic" || cfg.Workflows[WorkflowResume].Model != "claude-opus-5-5" {
		t.Errorf("resume = %+v", cfg.Workflows[WorkflowResume])
	}
	if !slices.Contains(cfg.AllowedHosts, "api.subq.ai") {
		t.Errorf("AllowedHosts = %v, want api.subq.ai appended", cfg.AllowedHosts)
	}

	// Clearing a workflow removes it from cfg.Workflows.
	if err := cfg.ApplyModelSelection(ModelSelection{
		Workflows: []WorkflowSelection{{Workflow: WorkflowResume, Clear: true}},
	}); err != nil {
		t.Fatalf("clear resume failed: %v", err)
	}
	if _, exists := cfg.Workflows[WorkflowResume]; exists {
		t.Errorf("resume was not cleared: %+v", cfg.Workflows)
	}

	// Refused selection must leave cfg untouched (atomic).
	err = cfg.ApplyModelSelection(ModelSelection{
		Workflows: []WorkflowSelection{
			{Workflow: WorkflowDraft, Provider: "anthropic", Model: "claude-sonnet-5-5"},
			{Workflow: "unknown_wf", Provider: "gemini"},
		},
	})
	if err == nil {
		t.Fatal("expected refusal for unknown workflow")
	}
	if _, exists := cfg.Workflows[WorkflowDraft]; exists {
		t.Errorf("refused selection mutated cfg.Workflows: %+v", cfg.Workflows)
	}
}

// Resumes are written by Opus whatever llm.model says (the owner's rule, docs/RUNTIME.md), and another
// llm.provider never receives them unless workflows.resume names it.
func TestResumeStaysOnOpusUnlessTheOwnerSetsItsWorkflow(t *testing.T) {
	cfg := Default()
	cfg.LLM = LLM{Provider: "anthropic", Model: "claude-sonnet-5-5"}
	if r := cfg.ResolveLLMWorkflow(WorkflowResume); r.Provider != "anthropic" || r.Model != ResumeModel || r.Overridden || !r.Configured() {
		t.Errorf("llm.model sonnet: resume resolved to %+v, want %s", r, ResumeModel)
	}
	if _, _, err := cfg.ResolveLLMWorkflow(WorkflowResume).Prices(); err != nil {
		t.Errorf("the pinned model has no price: %v", err)
	}
	cfg.LLM = LLM{Provider: "gemini", Model: "gemini-4-hydrogen"}
	if r := cfg.ResolveLLMWorkflow(WorkflowResume); r.Configured() {
		t.Errorf("llm.provider gemini: resume resolved to %+v, want none", r)
	}
	cfg.Workflows = map[string]WorkflowModel{WorkflowResume: {Provider: "gemini", Model: "gemini-4-hydrogen"}}
	if r := cfg.ResolveLLMWorkflow(WorkflowResume); r.Provider != "gemini" || !r.Overridden {
		t.Errorf("an explicit workflows.resume resolved to %+v", r)
	}
}
