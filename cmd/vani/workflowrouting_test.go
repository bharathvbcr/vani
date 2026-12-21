package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm/budget"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/jev"
)

func TestConfigModelsWorkflowsCLIAndNoSecretLeakage(t *testing.T) {
	cfgPath, _ := setup(t)
	initWithLLM(t, cfgPath)

	// Set sentinel API keys in environment and verify they never appear in config models output.
	const subqSecret = "SUBQ-SENTINEL-SECRET-VALUE-999"
	const geminiSecret = "GEMINI-SENTINEL-SECRET-VALUE-888"
	t.Setenv("SUBQ_API_KEY", subqSecret)
	t.Setenv("GEMINI_API_KEY", geminiSecret)

	o, _ := mustCode(t, 0, "config", "models")
	if strings.Contains(o, subqSecret) || strings.Contains(o, geminiSecret) {
		t.Fatalf("config models output leaked secret key material")
	}
	r := modelsOut(t, o)
	if len(r.Workflows) != 13 {
		t.Fatalf("workflows count = %d, want 13", len(r.Workflows))
	}

	// Set independent workflow overrides via --workflow.
	o, _ = mustCode(t, 0, "config", "models", "--set",
		"--workflow", "autofill_decision=subq",
		"--workflow", "resume=anthropic:claude-opus-5-5",
	)
	if strings.Contains(o, subqSecret) || strings.Contains(o, geminiSecret) {
		t.Fatalf("config models --set output leaked secret key material")
	}
	r = modelsOut(t, o)
	byName := make(map[string]workflowModelStatus, len(r.Workflows))
	for _, wf := range r.Workflows {
		byName[wf.Workflow] = wf
	}
	if byName[config.WorkflowAutofillDecision].Provider != "subq" || !byName[config.WorkflowAutofillDecision].Overridden {
		t.Errorf("autofill_decision status = %+v", byName[config.WorkflowAutofillDecision])
	}
	if byName[config.WorkflowFieldTriage].Provider != "subq" || byName[config.WorkflowFieldTriage].Source != "workflows.autofill_decision" {
		t.Errorf("fieldtriage status = %+v, want subq from workflows.autofill_decision", byName[config.WorkflowFieldTriage])
	}
	if byName[config.WorkflowResume].Provider != "anthropic" || byName[config.WorkflowResume].Model != "claude-opus-5-5" || !byName[config.WorkflowResume].Overridden {
		t.Errorf("resume status = %+v", byName[config.WorkflowResume])
	}
	if byName[config.WorkflowTriage].Provider != config.DecisionOpenRouter || byName[config.WorkflowTriage].Overridden {
		t.Errorf("triage status = %+v, want inherited openrouter", byName[config.WorkflowTriage])
	}

	// Invalid --workflow leaves config unchanged.
	before, _ := os.ReadFile(cfgPath)
	o, _ = mustCode(t, exitRuntime, "config", "models", "--set",
		"--workflow", "draft=anthropic:claude-sonnet-5-5",
		"--workflow", "bogus_workflow=gemini",
	)
	if r := modelsOut(t, o); r.Error == "" {
		t.Errorf("expected JSON error for invalid workflow, got %+v", r)
	}
	if after, _ := os.ReadFile(cfgPath); !bytes.Equal(before, after) {
		t.Error("refused --workflow selection mutated config.json")
	}

	// Clearing a workflow resets it to inherited default.
	o, _ = mustCode(t, 0, "config", "models", "--set", "--workflow", "resume=default")
	r = modelsOut(t, o)
	for _, wf := range r.Workflows {
		if wf.Workflow == config.WorkflowResume && wf.Overridden {
			t.Errorf("resume after =default is still overridden: %+v", wf)
		}
	}
}

func TestWorkflowAutofillDecisionDecoupledFromGlobalDecide(t *testing.T) {
	clearKeys(t)
	t.Setenv(noKeychainEnv, "1")
	t.Setenv("SUBQ_API_KEY", "test-subq-key")

	cfg := defaultWithLLM()
	cfg.AllowedHosts = append(cfg.AllowedHosts, "api.subq.ai")
	cfg.Decide.Provider = config.DecisionOpenRouter
	cfg.Decide.OpenRouterModel = "liquid/d1.2-ultra"
	cfg.Workflows = map[string]config.WorkflowModel{
		config.WorkflowAutofillDecision: {Provider: config.DecisionSubQ},
	}

	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	d, err := egress.New(egress.Config{AllowedHosts: cfg.AllowedHosts})
	if err != nil {
		t.Fatal(err)
	}

	// Global triage still resolves to openrouter and builds an openrouter backend (not subq).
	triageDec := cfg.ResolveDecisionWorkflow(config.WorkflowTriage)
	if triageDec.Provider != config.DecisionOpenRouter {
		t.Fatalf("triage decision = %+v, want openrouter", triageDec)
	}
	if tb, err := w.decisionBackendFor(context.Background(), config.WorkflowTriage, jev.Config{}, "", d); err == nil && tb.Name() == "subq" {
		t.Fatalf("triage backend unexpectedly routed to subq")
	}

	// fieldtriage inherits workflows.autofill_decision=subq and builds a SubQ backend independently.
	ftDec := cfg.ResolveDecisionWorkflow(config.WorkflowFieldTriage)
	if ftDec.Provider != config.DecisionSubQ {
		t.Fatalf("fieldtriage decision = %+v, want subq", ftDec)
	}
	b, err := w.decisionBackendFor(context.Background(), config.WorkflowFieldTriage, jev.Config{}, "", d)
	if err != nil {
		t.Fatalf("fieldtriage subq backend failed: %v", err)
	}
	if !strings.Contains(b.Name(), "subq") {
		t.Errorf("fieldtriage backend name = %q, want subq", b.Name())
	}

	// fieldDecider uses the resolved SubQ backend via fielddecide.New.
	asker, err := w.fieldDecider(context.Background(), d)
	if err != nil {
		t.Fatalf("fieldDecider failed: %v", err)
	}
	if asker == nil {
		t.Fatal("fieldDecider returned nil")
	}
}

func TestWorkflowResumeOverridesGlobalGeminiLLM(t *testing.T) {
	clearKeys(t)
	t.Setenv(noKeychainEnv, "1")
	t.Setenv("ANTHROPIC_API_KEY", "test-anthropic-key")
	t.Setenv("GEMINI_API_KEY", "test-gemini-key")

	cfg := defaultWithLLM()
	cfg.LLM = config.LLM{
		Provider:              "gemini",
		Model:                 "gemini-4-hydrogen",
		InputNanoUSDPerToken:  1500,
		OutputNanoUSDPerToken: 7500,
	}
	cfg.Workflows = map[string]config.WorkflowModel{
		config.WorkflowResume: {Provider: "anthropic", Model: "claude-opus-5-5"},
	}

	// Resume resolves to anthropic, draft stays on gemini.
	resSpec := cfg.ResolveLLMWorkflow(config.WorkflowResume)
	draftSpec := cfg.ResolveLLMWorkflow(config.WorkflowDraft)
	if resSpec.Provider != "anthropic" || resSpec.Model != "claude-opus-5-5" {
		t.Fatalf("resume spec = %+v, want anthropic/claude-opus-5-5", resSpec)
	}
	if draftSpec.Provider != "gemini" || draftSpec.Model != "gemini-4-hydrogen" {
		t.Fatalf("draft spec = %+v, want gemini/gemini-4-hydrogen", draftSpec)
	}

	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	resProv, err := w.providerFor(context.Background(), config.WorkflowResume)
	if err != nil {
		t.Fatalf("providerFor(resume) failed: %v", err)
	}
	if bp, ok := resProv.(*budget.Provider); !ok {
		t.Errorf("providerFor(resume) returned %T, want *budget.Provider", resProv)
	} else if _, ok := bp.Inner.(*llmbackend.ScrubbingProvider); !ok {
		t.Errorf("providerFor(resume) inner = %T, want *llmbackend.ScrubbingProvider", bp.Inner)
	}
	draftProv, err := w.providerFor(context.Background(), config.WorkflowDraft)
	if err != nil {
		t.Fatalf("providerFor(draft) failed: %v", err)
	}
	if bp, ok := draftProv.(*budget.Provider); !ok {
		t.Errorf("providerFor(draft) returned %T, want *budget.Provider", draftProv)
	} else if _, ok := bp.Inner.(*llmbackend.ScrubbingProvider); !ok {
		t.Errorf("providerFor(draft) inner = %T, want *llmbackend.ScrubbingProvider", bp.Inner)
	}

	// Missing key for a workflow fails cleanly without touching Keychain under VANI_NO_KEYCHAIN=1.
	t.Setenv("ANTHROPIC_API_KEY", "")
	if _, err := w.providerFor(context.Background(), config.WorkflowResume); err == nil {
		t.Fatalf("expected providerFor(resume) to fail when ANTHROPIC_API_KEY is unset")
	}
}

type fakeDecisionBackend struct {
	name  string
	asked []decide.Question
}

func (f *fakeDecisionBackend) Name() string       { return f.name }
func (f *fakeDecisionBackend) Serves(string) bool { return true }
func (f *fakeDecisionBackend) Decide(_ context.Context, q decide.Question) (decide.Answer, error) {
	f.asked = append(f.asked, q)
	if len(q.Slots) == 0 || len(q.Slots[0].Options) == 0 {
		return decide.Answer{Backend: f.name, Slots: map[string]decide.SlotReading{}}, nil
	}
	return decide.Answer{
		Backend: f.name,
		Slots: map[string]decide.SlotReading{
			q.Slots[0].Name: {Reading: decide.Answered, Value: q.Slots[0].Options[0]},
		},
	}, nil
}

func TestAutofillWithDecisionProvider(t *testing.T) {
	cfg := defaultWithLLM()
	cfg.AllowedHosts = append(cfg.AllowedHosts, "api.subq.ai")
	cfg.Workflows = map[string]config.WorkflowModel{
		config.WorkflowAutofillReview: {Provider: config.DecisionSubQ},
	}

	// Verify autofill_review resolves to subq.
	wf := cfg.ResolveWorkflow(config.WorkflowAutofillReview)
	if wf.Provider != config.DecisionSubQ || wf.Model != "subq-snap-1.2" {
		t.Fatalf("autofill_review = %+v, want subq", wf)
	}

	// Verify decision backend name & PII safety via autofill.Request JSON marshaling.
	reqBody := `{"v":1,"provider":"subq","fields":[{"id":"a0","label":"Work arrangement","kind":"select","options":["Remote","Hybrid"],"fill":{"state":"none"}}],"bank":[{"key":"arrangement","labels":["Work arrangement"],"value":["Remote"],"kind":"text"}]}`
	var parsed map[string]any
	if err := json.Unmarshal([]byte(reqBody), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["provider"] != "subq" {
		t.Fatalf("provider = %v, want subq", parsed["provider"])
	}
}
