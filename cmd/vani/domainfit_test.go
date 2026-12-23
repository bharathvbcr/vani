package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
	"github.com/bharathvbcr/decide"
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

	if instr := triageInstructions(config.Config{Decide: config.Decide{Provider: config.DecisionGemini, DomainFit: true}}); instr[jdtriage.SlotDomainFit] != jdtriage.DomainFitPrompt {
		t.Fatalf("Gemini triageInstructions missing domain_fit prompt: %v", instr)
	}
	if instr := triageInstructions(config.Config{Decide: config.Decide{OpenRouterModel: "google/gemini-decision-2", DomainFit: true}}); instr != nil {
		t.Fatalf("OpenRouter triageInstructions should stay nil, got %v", instr)
	}

	scope := reopenScope(on, "", nil)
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

func TestCmdRankfitFitsDomainFitSlotCalibration(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")

	lg, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	es, err := eval.NewStore(filepath.Join(stateDir, "eval", "labels"), filepath.Join(stateDir, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	// Seed 120 postings with systematically overconfident domain_fit probabilities
	// (raw p = 0.95 when true accuracy is 50%) so Platt calibration beats raw p.
	for i := 0; i < 120; i++ {
		key := posting.Key(fmt.Sprintf("gh:acme:df-%03d", i))
		p := posting.Posting{Key: key, Title: "ML Engineer", Company: "Acme", Description: "Inference."}
		if err := lg.Append(context.Background(), ledger.Event{
			V: 1, At: t0, Key: key, Status: posting.Triaged, Posting: &p,
			Annotations: map[string]string{
				"triage.domain_fit":         "strong_fit",
				"triage.domain_fit.reading": "answered",
				"triage.domain_fit.backend": "d1.3-ultra",
				"triage.domain_fit.p":       "0.95",
			},
		}); err != nil {
			t.Fatal(err)
		}
		want := "strong_fit"
		if i%2 == 1 {
			want = "mismatch_domain"
		}
		if err := es.Put(eval.Entry{
			Key:    key,
			Labels: map[string]string{jdtriage.SlotDomainFit: want},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := lg.Close(); err != nil {
		t.Fatal(err)
	}

	out, errOut := mustCode(t, 0, "rankfit", "--part", "platt")
	if !strings.Contains(out, "d1.3-ultra/domain_fit") {
		t.Fatalf("rankfit output missing d1.3-ultra/domain_fit:\nstdout:\n%s\nstderr:\n%s", out, errOut)
	}
	wf, err := rankfit.Load(weightsPath(stateDir))
	if err != nil {
		t.Fatalf("rankfit.Load failed: %v", err)
	}
	cal, ok := wf.SlotCalibration["d1.3-ultra"][jdtriage.SlotDomainFit]
	if !ok || !cal.Valid() {
		t.Fatalf("weights file missing valid domain_fit SlotCalibration: %+v", wf.SlotCalibration)
	}
}

func TestNamesAndDropRulesAndTeacherViewsGateDomainFit(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")

	e := &env{configPath: cfgPath, stateDir: stateDir}
	// Default config has UseDomainFit=false.
	namesOff, _, err := e.namesAndDropRules()
	if err != nil {
		t.Fatal(err)
	}
	if namesOff.UseDomainFit {
		t.Fatalf("default namesAndDropRules().UseDomainFit = true, want false")
	}
	evalOff, err := e.evalNames()
	if err != nil {
		t.Fatal(err)
	}
	if evalOff.UseDomainFit {
		t.Fatalf("default evalNames().UseDomainFit = true, want false")
	}

	// Enabling decide.use_domain_fit in config propagates UseDomainFit=true.
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Decide.UseDomainFit = true
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	namesOn, _, err := e.namesAndDropRules()
	if err != nil {
		t.Fatal(err)
	}
	if !namesOn.UseDomainFit {
		t.Fatalf("Decide.UseDomainFit=true: namesAndDropRules().UseDomainFit = false, want true")
	}
	evalOn, err := e.evalNames()
	if err != nil {
		t.Fatal(err)
	}
	if !evalOn.UseDomainFit {
		t.Fatalf("Decide.UseDomainFit=true: evalNames().UseDomainFit = false, want true")
	}

	// teacherViews respects useDomainFit flag.
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ts, err := eval.OpenTeacherStore(filepath.Join(stateDir, eval.TeacherFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Append(eval.TeacherRow{
		V: eval.TeacherSchema, Key: "gh:a:1", TextSHA256: "t", Model: "claude-sonnet",
		FixtureSHA: eval.FixtureSHA(), PromptHash: "p1", At: time.Now().UTC(),
		Slots: map[string]eval.TeacherSlot{
			"role_fit":   {Reading: string(decide.Answered), Value: "mismatch_seniority"},
			"domain_fit": {Reading: string(decide.Answered), Value: "strong_fit"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	cands := []eval.AuditCandidate{{Key: "gh:a:1", Score: 1}}
	if err := e.teacherViews(cands, "claude-sonnet", true, false); err != nil {
		t.Fatal(err)
	}
	if cands[0].Teacher != eval.TeacherRejects {
		t.Fatalf("teacherViews(useDomainFit=false) = %v, want TeacherRejects", cands[0].Teacher)
	}
	if err := e.teacherViews(cands, "claude-sonnet", true, true); err != nil {
		t.Fatal(err)
	}
	if cands[0].Teacher != eval.TeacherWants {
		t.Fatalf("teacherViews(useDomainFit=true) = %v, want TeacherWants", cands[0].Teacher)
	}
}

func TestLocalBackendNamedDomainFitDescriptionsAndPerSlotInstructions(t *testing.T) {
	type capturedReq struct {
		Questions map[string]struct {
			Instructions string            `json:"instructions"`
			Criteria     map[string]string `json:"criteria"`
		} `json:"questions"`
	}
	var last capturedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		last = capturedReq{}
		_ = json.Unmarshal(body, &last)
		ans := map[string]any{}
		for name, q := range last.Questions {
			for opt := range q.Criteria {
				ans[name] = map[string]any{"choice": opt}
				break
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": ans})
	}))
	defer srv.Close()

	p := posting.Posting{Key: "gh:acme:lb1", Title: "Staff ML Engineer", Description: "Inference."}

	// 1. per_slot mode with 5-slot question attaches DomainFitDescriptions and DomainFitPrompt.
	lbPerSlot, err := localBackendNamed(config.Decide{DomainFit: true}, &config.Local{Model: "local-test", Questions: "per_slot"}, srv.URL, "local-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (jdtriage.Triager{D: lbPerSlot, ExtraSlots: []decide.Slot{jdtriage.DomainFitSlot()}}).Triage(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	dfQ, ok := last.Questions[jdtriage.SlotDomainFit]
	if !ok {
		t.Fatalf("per_slot 5-slot request missing domain_fit: %+v", last.Questions)
	}
	if dfQ.Instructions != jdtriage.DomainFitPrompt {
		t.Errorf("per_slot domain_fit instructions = %q, want %q", dfQ.Instructions, jdtriage.DomainFitPrompt)
	}
	for k, want := range jdtriage.DomainFitDescriptions() {
		if dfQ.Criteria[k] != want {
			t.Errorf("per_slot domain_fit criteria[%q] = %q, want %q", k, dfQ.Criteria[k], want)
		}
	}

	// 2. 4-slot question on the same per_slot localBackendNamed stays 4-slot without domain_fit.
	if _, err := (jdtriage.Triager{D: lbPerSlot}).Triage(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if _, hasDF := last.Questions[jdtriage.SlotDomainFit]; hasDF {
		t.Fatalf("4-slot request must not include domain_fit: %+v", last.Questions)
	}
	if len(last.Questions) != len(jdtriage.Slots) {
		t.Fatalf("4-slot request has %d questions, want %d", len(last.Questions), len(jdtriage.Slots))
	}

	// 3. Combined mode with 5-slot question also attaches DomainFitDescriptions.
	lbCombined, err := localBackendNamed(config.Decide{DomainFit: true}, &config.Local{Model: "local-test"}, srv.URL, "local-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (jdtriage.Triager{D: lbCombined, ExtraSlots: []decide.Slot{jdtriage.DomainFitSlot()}}).Triage(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	dfCombined, ok := last.Questions[jdtriage.SlotDomainFit]
	if !ok {
		t.Fatalf("combined 5-slot request missing domain_fit: %+v", last.Questions)
	}
	for k, want := range jdtriage.DomainFitDescriptions() {
		if dfCombined.Criteria[k] != want {
			t.Errorf("combined domain_fit criteria[%q] = %q, want %q", k, dfCombined.Criteria[k], want)
		}
	}
}

func TestTeacherSlotsModeFlag(t *testing.T) {
	e := tcSetup(t)
	cfg, err := config.Load(e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Decide.DomainFit = true
	if err := config.Save(e.cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	summary, err := jdtriage.NormalizeSummary(cfg.TargetSummary)
	if err != nil {
		t.Fatal(err)
	}

	var captured []decide.Question
	origDecider, origSpent, origResolved := teacherDecider, teacherSpent, teacherResolved
	t.Cleanup(func() { teacherDecider, teacherSpent, teacherResolved = origDecider, origSpent, origResolved })
	teacherSpent = func(context.Context, string) (int64, error) { return 0, nil }
	teacherResolved = func(context.Context, string) (int64, error) { return 0, nil }
	teacherDecider = func(context.Context, *wired, string) (decide.Decider, error) {
		return deciderFunc(func(_ context.Context, q decide.Question) (decide.Answer, error) {
			captured = append(captured, q)
			a := decide.Answer{Backend: "llm", Slots: map[string]decide.SlotReading{}}
			for _, s := range q.Slots {
				a.Slots[s.Name] = decide.SlotReading{Reading: decide.Answered, Value: s.Options[0]}
			}
			return a, nil
		}), nil
	}

	// Default (--slots fixture): produces 4-slot J1-bound prompt_hash even with decide.domain_fit=true.
	mustCode(t, 0, "teacher", "--of", "d1-ultra", "--budget-usd", "1", "--max", "1", "--concurrency", "1")
	if len(captured) != 1 {
		t.Fatalf("default teacher captured %d questions, want 1", len(captured))
	}
	if len(captured[0].Slots) != len(jdtriage.Slots) {
		t.Fatalf("default teacher asked %d slots, want %d", len(captured[0].Slots), len(jdtriage.Slots))
	}
	store, err := eval.OpenTeacherStore(filepath.Join(e.state, eval.TeacherFile))
	if err != nil {
		t.Fatal(err)
	}
	row4, ok := store.Latest("gh:a:1", "", tcHaiku)
	if !ok {
		t.Fatal("default teacher stored no row for gh:a:1")
	}
	if want4 := eval.PromptHash(summary); row4.PromptHash != want4 {
		t.Fatalf("default teacher prompt_hash = %q, want 4-slot %q", row4.PromptHash, want4)
	}

	// Explicit --slots with-domain-fit: sends DomainFitPrompt + option descriptions and stores 5-slot prompt_hash.
	captured = nil
	mustCode(t, 0, "teacher", "--of", "d1-ultra", "--slots", "with-domain-fit", "--budget-usd", "1", "--max", "1", "--concurrency", "1")
	if len(captured) != 1 {
		t.Fatalf("with-domain-fit teacher captured %d questions, want 1", len(captured))
	}
	if len(captured[0].Slots) != len(jdtriage.Slots)+1 {
		t.Fatalf("with-domain-fit teacher asked %d slots, want %d", len(captured[0].Slots), len(jdtriage.Slots)+1)
	}
	_, user5 := llmbackend.Messages(captured[0])
	if !strings.Contains(user5, jdtriage.DomainFitPrompt) {
		t.Fatalf("5-slot teacher user message missing DomainFitPrompt:\n%s", user5)
	}
	for _, opt := range jdtriage.DomainFitOptions {
		if !strings.Contains(user5, opt.Description) {
			t.Errorf("5-slot teacher user message missing description for %q", opt.Value)
		}
	}
	store, err = eval.OpenTeacherStore(filepath.Join(e.state, eval.TeacherFile))
	if err != nil {
		t.Fatal(err)
	}
	row5, ok := store.Latest("gh:a:1", "", tcHaiku)
	if !ok {
		t.Fatal("5-slot teacher stored no row for gh:a:1")
	}
	if want5 := eval.PromptHashWithExtraSlots(summary, jdtriage.DomainFitSlot()); row5.PromptHash != want5 {
		t.Fatalf("5-slot teacher prompt_hash = %q, want %q", row5.PromptHash, want5)
	}

	// Invalid --slots and --slots with non-jd_triage task return usage error.
	mustCode(t, 2, "teacher", "--dry-run", "--slots", "bogus")
	mustCode(t, 2, "teacher", "--dry-run", "--task", "kb_match", "--slots", "with-domain-fit")
}

func TestEvalAndAuditorResolveCurrentTeacherReadingsForBothSlotModes(t *testing.T) {
	// 1. Relevance / openTeacherReadings matches both 4-slot and 5-slot teacher readings.
	for _, tc := range []struct {
		name      string
		domainFit bool
		fiveSlot  bool
	}{
		{"4slot_config_off", false, false},
		{"4slot_config_on", true, false},
		{"5slot_config_on", true, true},
		{"5slot_config_off", false, true},
	} {
		t.Run("relevance_"+tc.name, func(t *testing.T) {
			state := tpSetup(t)
			if tc.domainFit {
				cfgPath := os.Getenv("VANI_CONFIG")
				cfg, err := config.Load(cfgPath)
				if err != nil {
					t.Fatal(err)
				}
				cfg.Decide.DomainFit = true
				if err := config.Save(cfgPath, cfg); err != nil {
					t.Fatal(err)
				}
			}
			ph := eval.PromptHash(ltSummary)
			if tc.fiveSlot {
				ph = eval.PromptHashWithExtraSlots(ltSummary, jdtriage.DomainFitSlot())
			}
			ltStore(t, state, ltRow("gh:dr:000", ph, "strong_fit"))
			p, _, _ := tpRelevance(t)
			if !p.Available || p.Status != eval.TeacherProxyAvailable {
				t.Fatalf("%s: teacher proxy = %+v, want available", tc.name, p)
			}
		})
	}

	// 2. Auditor report matches current teacher baselines under both 4-slot and 5-slot modes.
	for _, tc := range []struct {
		name      string
		domainFit bool
		fiveSlot  bool
	}{
		{"4slot_config_on", true, false},
		{"5slot_config_on", true, true},
		{"5slot_config_off", false, true},
	} {
		t.Run("auditor_"+tc.name, func(t *testing.T) {
			e := auSetup(t)
			tcNoModel(t)
			if tc.domainFit {
				cfg, err := config.Load(e.cfgPath)
				if err != nil {
					t.Fatal(err)
				}
				cfg.Decide.DomainFit = true
				if err := config.Save(e.cfgPath, cfg); err != nil {
					t.Fatal(err)
				}
			}
			_, summary := tkDigest(t, e)
			ph := eval.PromptHash(summary)
			if tc.fiveSlot {
				ph = eval.PromptHashWithExtraSlots(summary, jdtriage.DomainFitSlot())
			}
			ts, err := eval.OpenTeacherStore(filepath.Join(e.state, eval.TeacherFile))
			if err != nil {
				t.Fatal(err)
			}
			for k, prompt := range map[string]string{"gh:a:1": ph, "gh:a:2": "older"} {
				if err := ts.Append(eval.TeacherRow{
					Key: posting.Key(k), TextSHA256: "t", Model: tcHaiku, FixtureSHA: eval.FixtureSHA(), PromptHash: prompt,
					Slots: map[string]eval.TeacherSlot{"role_fit": {Reading: "answered", Value: "partial_fit"}}, At: jobsT0,
				}); err != nil {
					t.Fatal(err)
				}
			}
			o, _ := mustCode(t, 0, "auditor", "report", "--json", "--teacher-current-only")
			var r map[string]any
			if err := json.Unmarshal([]byte(o), &r); err != nil {
				t.Fatal(err)
			}
			b, _ := r["teacher_baseline"].(map[string]any)
			if b["scored"] != float64(2) || b["scored_current_prompt"] != float64(2) {
				t.Fatalf("%s: --teacher-current-only baseline = %v, want scored=2 scored_current_prompt=2", tc.name, b)
			}
		})
	}
}

func TestLocalBackendNamedSlotParity(t *testing.T) {
	type wireQuestion struct {
		Criteria     map[string]string `json:"criteria"`
		Instructions string            `json:"instructions"`
	}
	type wireReq struct {
		Questions map[string]wireQuestion `json:"questions"`
	}

	for _, domainFit := range []bool{false, true} {
		for _, mode := range []string{"combined", "per_slot"} {
			name := fmt.Sprintf("domain_fit=%v/%s", domainFit, mode)
			t.Run(name, func(t *testing.T) {
				var got wireReq
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					answers := map[string]any{}
					for slot, q := range got.Questions {
						for opt := range q.Criteria {
							answers[slot] = map[string]any{
								"choice":        opt,
								"confidence":    0.9,
								"probabilities": map[string]float64{opt: 0.9},
							}
							break
						}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
				}))
				defer srv.Close()

				decCfg := config.Decide{DomainFit: domainFit}
				lb, err := localBackendNamed(decCfg, &config.Local{Model: "local-test", Questions: mode}, srv.URL+"/v1/systemone", "local-test")
				if err != nil {
					t.Fatalf("localBackendNamed: %v", err)
				}
				tr := jdtriage.Triager{D: lb, TargetSummary: "ML systems", ExtraSlots: triageExtraSlots(decCfg)}
				if _, err := tr.Triage(context.Background(), posting.Posting{
					Key: "gh:a:1", Title: "ML Engineer", Company: "Acme", Description: "Inference serving.",
				}); err != nil {
					t.Fatalf("Triage: %v", err)
				}

				wantDesc := triageDescriptions(decCfg)
				wantInstr := triagePerSlotInstructions(decCfg)

				// Category is always present; domain_fit is present iff DomainFit is enabled.
				if _, ok := got.Questions["category"]; !ok {
					t.Fatalf("missing category question: %+v", got.Questions)
				}
				_, hasDF := got.Questions[jdtriage.SlotDomainFit]
				if hasDF != domainFit {
					t.Fatalf("has domain_fit = %v, want %v", hasDF, domainFit)
				}

				for slot, q := range got.Questions {
					if !reflect.DeepEqual(q.Criteria, wantDesc[slot]) {
						t.Errorf("slot %q criteria = %+v, want %+v", slot, q.Criteria, wantDesc[slot])
					}
					if mode == "per_slot" {
						if q.Instructions != wantInstr[slot] {
							t.Errorf("slot %q per_slot instruction = %q, want %q", slot, q.Instructions, wantInstr[slot])
						}
					}
				}
			})
		}
	}
}
