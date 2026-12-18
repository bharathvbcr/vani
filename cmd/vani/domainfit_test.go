package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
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

	if instr := triageInstructions(config.Decide{Provider: config.DecisionGemini, DomainFit: true}); instr[jdtriage.SlotDomainFit] != jdtriage.DomainFitPrompt {
		t.Fatalf("Gemini triageInstructions missing domain_fit prompt: %v", instr)
	}
	if instr := triageInstructions(config.Decide{OpenRouterModel: "liquid/d1.3-ultra", DomainFit: true}); instr != nil {
		t.Fatalf("OpenRouter triageInstructions should stay nil, got %v", instr)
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

func TestLocalBackendNamedIncludesDomainFitDescriptionsAndPerSlotPrompt(t *testing.T) {
	for _, mode := range []string{"combined", "per_slot"} {
		t.Run(mode, func(t *testing.T) {
			var gotBody map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
					t.Errorf("decode request: %v", err)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"decisions":{"role_fit":{"choice":"strong_fit","confidence":0.9},"domain_fit":{"choice":"strong_fit","confidence":0.9}}}`))
			}))
			defer srv.Close()

			lb, err := localBackendNamed(&config.Local{Model: "test-model", Questions: mode, TimeoutMS: 5000}, srv.URL, "local-test")
			if err != nil {
				t.Fatal(err)
			}
			q := decide.Question{
				Task:    jdtriage.Task,
				Prompt:  jdtriage.Prompt,
				Context: []byte("Staff ML Engineer"),
				Slots: []decide.Slot{
					{Name: "role_fit", Options: []string{"strong_fit", "partial_fit"}},
					jdtriage.DomainFitSlot(),
				},
			}
			if _, err := lb.Decide(context.Background(), q); err != nil {
				t.Fatal(err)
			}
			qs, _ := gotBody["questions"].(map[string]any)
			dfQ, _ := qs[jdtriage.SlotDomainFit].(map[string]any)
			if dfQ == nil {
				t.Fatalf("missing domain_fit question in request: %v", gotBody)
			}
			crit, _ := dfQ["criteria"].(map[string]any)
			for _, o := range jdtriage.DomainFitOptions {
				if crit[o.Value] != o.Description {
					t.Errorf("mode=%s criteria[%q] = %q, want %q", mode, o.Value, crit[o.Value], o.Description)
				}
			}
			instr, _ := dfQ["instructions"].(string)
			if mode == "per_slot" && instr != jdtriage.DomainFitPrompt {
				t.Errorf("per_slot domain_fit instructions = %q, want %q", instr, jdtriage.DomainFitPrompt)
			}
		})
	}
}

func TestEvalAndAuditorRecognizeDomainFitTeacherRows(t *testing.T) {
	// 1. openTeacherReadings (evalcmd.go) recognizes 5-slot rows when Decide.DomainFit is true.
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.TargetSummary = "ML systems roles"
	cfg.LLM.Provider = "anthropic"
	cfg.LLM.Model = "claude-haiku-test"
	cfg.LLM.InputNanoUSDPerToken = 1000
	cfg.LLM.OutputNanoUSDPerToken = 5000
	cfg.Decide.DomainFit = true
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	summary, err := jdtriage.NormalizeSummary(cfg.TargetSummary)
	if err != nil {
		t.Fatal(err)
	}
	ts, err := eval.OpenTeacherStore(filepath.Join(stateDir, eval.TeacherFile))
	if err != nil {
		t.Fatal(err)
	}
	// A 4-slot row alone is non-current when DomainFit is enabled.
	if err := ts.Append(eval.TeacherRow{
		V: eval.TeacherSchema, Key: "gh:a:1", TextSHA256: "t", Model: "claude-haiku-test",
		FixtureSHA: eval.FixtureSHA(), PromptHash: eval.PromptHash(summary), At: time.Now().UTC(),
		Slots: map[string]eval.TeacherSlot{"role_fit": {Reading: string(decide.Answered), Value: "strong_fit"}},
	}); err != nil {
		t.Fatal(err)
	}
	e := &env{configPath: cfgPath, stateDir: stateDir}
	if src := e.openTeacherReadings(); src.Status != eval.TeacherProxyNoCurrent {
		t.Fatalf("openTeacherReadings with only 4-slot row = %q, want %q", src.Status, eval.TeacherProxyNoCurrent)
	}
	// Adding a 5-slot domain_fit row makes openTeacherReadings available and returns it.
	dfTask := eval.JDTriageTaskWithExtraSlots(summary, jdtriage.DomainFitSlot())
	if err := ts.Append(eval.TeacherRow{
		V: eval.TeacherSchema, Key: "gh:a:2", TextSHA256: "t", Model: "claude-haiku-test",
		FixtureSHA: dfTask.Fixture, PromptHash: dfTask.Prompt, At: time.Now().UTC(),
		Slots: map[string]eval.TeacherSlot{
			"role_fit":   {Reading: string(decide.Answered), Value: "mismatch_seniority"},
			"domain_fit": {Reading: string(decide.Answered), Value: "strong_fit"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	src := e.openTeacherReadings()
	if src.Status != eval.TeacherProxyAvailable || src.Readings == nil {
		t.Fatalf("openTeacherReadings with 5-slot row = (%q, %v), want available", src.Status, src.Readings)
	}
	if rd, ok := src.Readings.Reading("gh:a:2"); !ok || rd[jdtriage.SlotDomainFit] != "strong_fit" {
		t.Fatalf("openTeacherReadings Reading(gh:a:2) = (%v, %v), want domain_fit=strong_fit", rd, ok)
	}

	// 2. auditor report recognizes 5-slot teacher rows when Decide.DomainFit is true.
	ae := auSetup(t)
	tcNoModel(t)
	acfg, err := config.Load(ae.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	acfg.Decide.DomainFit = true
	if err := config.Save(ae.cfgPath, acfg); err != nil {
		t.Fatal(err)
	}
	_, aSummary := tkDigest(t, ae)
	ats, err := eval.OpenTeacherStore(filepath.Join(ae.state, eval.TeacherFile))
	if err != nil {
		t.Fatal(err)
	}
	dfPrompt := eval.PromptHashWithExtraSlots(aSummary, jdtriage.DomainFitSlot())
	for k, prompt := range map[string]string{"gh:a:1": dfPrompt, "gh:a:2": eval.PromptHash(aSummary)} {
		if err := ats.Append(eval.TeacherRow{
			Key: posting.Key(k), TextSHA256: "t", Model: tcHaiku,
			FixtureSHA: eval.FixtureSHA(), PromptHash: prompt,
			Slots: map[string]eval.TeacherSlot{
				"role_fit":   {Reading: "answered", Value: "partial_fit"},
				"domain_fit": {Reading: "answered", Value: "strong_fit"},
			},
			At: jobsT0,
		}); err != nil {
			t.Fatal(err)
		}
	}
	readReport := func(args ...string) map[string]any {
		o, _ := mustCode(t, 0, append([]string{"auditor", "report", "--json"}, args...)...)
		var r map[string]any
		if err := json.Unmarshal([]byte(o), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	// gh:a:1 has 5-slot prompt (2 scored items: labelled + saved); gh:a:2 has 4-slot prompt (1 scored item, non-current).
	rep := readReport()
	base, _ := rep["teacher_baseline"].(map[string]any)
	if base["scored"] != float64(3) || base["scored_current_prompt"] != float64(2) || base["current_only"] != false {
		t.Errorf("auditor report with DomainFit=true baseline = %v, want scored=3 scored_current_prompt=2", base)
	}
	repCur := readReport("--teacher-current-only")
	baseCur, _ := repCur["teacher_baseline"].(map[string]any)
	if baseCur["scored"] != float64(2) || baseCur["scored_current_prompt"] != float64(2) || baseCur["current_only"] != true {
		t.Errorf("auditor report --teacher-current-only with DomainFit=true baseline = %v, want scored=2 scored_current_prompt=2", baseCur)
	}
}
