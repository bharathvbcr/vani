package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobcategory"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/jev"
)

func TestTriageModelIDAndWiringIsolateDomainFit(t *testing.T) {
	base := config.Default()
	base.TargetSummary = "ML systems / inference"
	idOff := triageModelID(base)

	on := base
	on.Decide.DomainFit = true
	idOn := triageModelID(on)
	if idOff == idOn {
		t.Fatalf("triageModelID did not change when Decide.DomainFit enabled: %s", idOn)
	}

	if slots := triageExtraSlots(base.Decide); len(slots) != 1 || slots[0].Name != "category" {
		t.Fatalf("DomainFit=false ExtraSlots = %+v", slots)
	}
	if slots := triageExtraSlots(on.Decide); len(slots) != 2 || slots[1].Name != jdtriage.SlotDomainFit {
		t.Fatalf("DomainFit=true ExtraSlots = %+v", slots)
	}

	descOff := triageDescriptions(base.Decide)
	if _, ok := descOff[jdtriage.SlotDomainFit]; ok {
		t.Fatal("DomainFit=false should not include domain_fit in descriptions")
	}
	descOn := triageDescriptions(on.Decide)
	if len(descOn[jdtriage.SlotDomainFit]) != 4 {
		t.Fatalf("DomainFit=true descriptions[domain_fit] = %v", descOn[jdtriage.SlotDomainFit])
	}

	if instr := triageInstructions(config.Decide{Provider: config.DecisionGemini, DomainFit: true}); instr[jdtriage.SlotDomainFit] != jdtriage.DomainFitPrompt {
		t.Fatalf("Gemini triageInstructions missing domain_fit prompt: %v", instr)
	}
	if instr := triageInstructions(config.Decide{OpenRouterModel: "liquid/d1.3-ultra", DomainFit: false}); instr != nil {
		t.Fatalf("OpenRouter triageInstructions with DomainFit=false should stay nil, got %v", instr)
	}
	orInstr := triageInstructions(config.Decide{OpenRouterModel: "liquid/d1.3-ultra", DomainFit: true})
	if len(orInstr) != 1 || orInstr[jdtriage.SlotDomainFit] != jdtriage.DomainFitPrompt {
		t.Fatalf("OpenRouter triageInstructions with DomainFit=true = %v, want single-entry domain_fit prompt", orInstr)
	}

	// End-to-end OpenRouter wire check: domain_fit sends DomainFitPrompt while v2 slots and category keep q.Prompt.
	q := jobcategory.UnifiedQuestion(posting.Posting{Title: "Staff ML Engineer", Description: "Build inference runtimes."}, base.TargetSummary)
	q.Slots = append(q.Slots, jdtriage.DomainFitSlot())
	d := &recordingDoer{body: `{"answers":{},"usage":{"total_input_tokens":1}}`}
	jb, err := jev.New(jev.Config{
		Model:        "liquid/d1.3-ultra",
		Endpoint:     "https://openrouter.ai/api/v1/decisions",
		Key:          "test-key",
		Descriptions: triageDescriptions(on.Decide),
		Instructions: triageInstructions(on.Decide),
	}, d)
	if err != nil {
		t.Fatalf("jev.New: %v", err)
	}
	if _, err := jb.Decide(context.Background(), q); err != nil {
		t.Fatalf("jb.Decide: %v", err)
	}
	var sent struct {
		Questions map[string]struct {
			Instructions string `json:"instructions"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(d.bodies[0], &sent); err != nil {
		t.Fatalf("unmarshal OpenRouter request: %v", err)
	}
	if len(sent.Questions) != len(q.Slots) {
		t.Fatalf("sent %d questions, want %d", len(sent.Questions), len(q.Slots))
	}
	for _, sl := range q.Slots {
		gotInstr := sent.Questions[sl.Name].Instructions
		if sl.Name == jdtriage.SlotDomainFit {
			if gotInstr != jdtriage.DomainFitPrompt {
				t.Errorf("OpenRouter slot %s instructions = %q, want DomainFitPrompt", sl.Name, gotInstr)
			}
		} else if gotInstr != q.Prompt {
			t.Errorf("OpenRouter slot %s instructions = %q, want q.Prompt (%q)", sl.Name, gotInstr, q.Prompt)
		}
	}

	scope := reopenScope(on)
	if len(scope.Options[jdtriage.SlotDomainFit]) != 4 {
		t.Fatalf("reopenScope missing domain_fit options: %v", scope.Options)
	}

	// Default rankWeights keeps UseDomainFit off; Decide.UseDomainFit enables it.
	if w, used, warn := rankWeights(base); w != nil || used != rankWeightsHand || warn != "" {
		t.Fatalf("default rankWeights = (%v, %q, %q)", w, used, warn)
	}
	useDF := base
	useDF.Decide.UseDomainFit = true
	if w, _, warn := rankWeights(useDF); w == nil || !w.UseDomainFit || warn != "" {
		t.Fatalf("Decide.UseDomainFit rankWeights = (%+v, %q)", w, warn)
	}
}

func TestBuildDomainFitShadowMeasuresSensitivityAndEngFitAUCLift(t *testing.T) {
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	makeRec := func(key, title, rf, df, sen string) ledger.Record {
		return ledger.Record{
			Key:       posting.Key(key),
			Status:    posting.Scored,
			FirstSeen: now,
			Posting:   posting.Posting{Key: posting.Key(key), Title: title, Company: "Acme"},
			Annotations: map[string]string{
				"triage.role_fit":           rf,
				"triage.role_fit.reading":   "answered",
				"triage.role_fit.backend":   "d1.3-ultra",
				"triage.role_fit.p":         "0.90",
				"triage.domain_fit":         df,
				"triage.domain_fit.reading": "answered",
				"triage.domain_fit.backend": "d1.3-ultra",
				"triage.domain_fit.p":       "0.90",
				"triage.seniority":          sen,
				"triage.seniority.reading":  "answered",
				"triage.seniority.p":        "0.90",
			},
		}
	}

	// 4 wanted senior engineering roles (role_fit=mismatch_seniority, domain_fit=strong_fit)
	// and 4 unwanted engineering roles in unrelated domains (role_fit=adjacent, domain_fit=mismatch_domain).
	recs := []ledger.Record{
		makeRec("gh:a:1", "Senior ML Systems Engineer", "mismatch_seniority", "strong_fit", "senior"),
		makeRec("gh:a:2", "Staff Inference Engineer", "mismatch_seniority", "strong_fit", "staff_plus"),
		makeRec("gh:a:3", "Senior AI Platform Engineer", "mismatch_seniority", "partial_fit", "senior"),
		makeRec("gh:a:4", "Staff LLM Systems Engineer", "mismatch_seniority", "strong_fit", "staff_plus"),
		makeRec("gh:a:5", "Junior Frontend Engineer", "adjacent", "mismatch_domain", "intern_or_new_grad"),
		makeRec("gh:a:6", "Software Engineer, Mobile UI", "adjacent", "mismatch_domain", "mid"),
		makeRec("gh:a:7", "Junior QA Automation Engineer", "adjacent", "mismatch_domain", "intern_or_new_grad"),
		makeRec("gh:a:8", "Software Engineer, Billing UI", "adjacent", "mismatch_domain", "mid"),
	}
	done := map[posting.Key]eval.Entry{
		"gh:a:1": {Source: "decile:9", Labels: map[string]string{eval.WouldApply: "yes"}},
		"gh:a:2": {Source: "decile:8", Labels: map[string]string{eval.WouldApply: "yes"}},
		"gh:a:3": {Source: "decile:7", Labels: map[string]string{eval.WouldApply: "yes"}},
		"gh:a:4": {Source: "decile:6", Labels: map[string]string{eval.WouldApply: "yes"}},
		"gh:a:5": {Source: "decile:5", Labels: map[string]string{eval.WouldApply: "no"}},
		"gh:a:6": {Source: "decile:4", Labels: map[string]string{eval.WouldApply: "no"}},
		"gh:a:7": {Source: "decile:3", Labels: map[string]string{eval.WouldApply: "no"}},
		"gh:a:8": {Source: "decile:2", Labels: map[string]string{eval.WouldApply: "no"}},
	}

	rc := jobinsight.NewRankContext(recs, nil, now)
	inputs := make([]jobinsight.Inputs, len(recs))
	for i, r := range recs {
		inputs[i] = jobinsight.InputsFor(r, rc)
	}
	setup := shadowSetup{
		recs:   recs,
		inputs: inputs,
		base:   jobinsight.DefaultWeights(),
		used:   rankWeightsHand,
		eng:    func(k posting.Key) bool { return true },
	}

	// Also populate a teacher store with Claude readings showing the same lift.
	ts, err := eval.OpenTeacherStore(filepath.Join(t.TempDir(), eval.TeacherFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if err := ts.Append(eval.TeacherRow{
			V: eval.TeacherSchema, Key: r.Key, TextSHA256: "t", Model: "claude-sonnet",
			FixtureSHA: eval.FixtureSHA(), PromptHash: "p",
			Slots: map[string]eval.TeacherSlot{
				"role_fit":   {Reading: string(decide.Answered), Value: r.Annotations["triage.role_fit"]},
				"domain_fit": {Reading: string(decide.Answered), Value: r.Annotations["triage.domain_fit"]},
			},
			At: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	rep := buildDomainFitShadow(done, setup, nil, ts, eval.Names{})
	if !rep.Promotable {
		t.Fatalf("expected shadow to be promotable, got hold (%s): %+v", rep.GateReason, rep)
	}
	if !rep.EngFitAUC.OK || rep.EngFitAUC.DomainFit <= 0.50 || rep.EngFitAUC.DomainFit <= rep.EngFitAUC.RoleFit {
		t.Fatalf("expected engineering fit AUC lift > 0.50: %+v", rep.EngFitAUC)
	}
	if len(rep.Readers) != 2 {
		t.Fatalf("expected 2 readers (engine + teacher), got %+v", rep.Readers)
	}
	for _, rr := range rep.Readers {
		if rr.RoleFitSensitivity.Wanted != 0 || rr.DomainFitSensitivity.Wanted != 4 {
			t.Errorf("reader %s sensitivity unexpected: rf=%+v df=%+v", rr.Reader, rr.RoleFitSensitivity, rr.DomainFitSensitivity)
		}
	}
	md := rep.Markdown()
	if !strings.Contains(md, "## Domain-fit shadow") || !strings.Contains(md, "**promotable**") {
		t.Errorf("unexpected markdown:\n%s", md)
	}

	// Adversarial: without any domain_fit readings, shadow must hold (not promote).
	noDFRecs := make([]ledger.Record, len(recs))
	noDFInputs := make([]jobinsight.Inputs, len(recs))
	for i, r := range recs {
		cp := r
		cp.Annotations = map[string]string{
			"triage.role_fit":         r.Annotations["triage.role_fit"],
			"triage.role_fit.reading": "answered",
			"triage.role_fit.backend": "d1.3-ultra",
			"triage.role_fit.p":       "0.90",
		}
		noDFRecs[i] = cp
		noDFInputs[i] = jobinsight.InputsFor(cp, rc)
	}
	noDFSetup := setup
	noDFSetup.recs = noDFRecs
	noDFSetup.inputs = noDFInputs
	hold := buildDomainFitShadow(done, noDFSetup, nil, nil, eval.Names{})
	if hold.Promotable {
		t.Fatalf("shadow with no domain_fit readings must not be promotable: %+v", hold)
	}
}
