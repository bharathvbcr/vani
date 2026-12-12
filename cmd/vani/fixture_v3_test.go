package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestTriageModelIDIsolatesFixtureVersions(t *testing.T) {
	cfg0 := config.Default()
	cfg0.TargetSummary = "Senior systems and ML infrastructure roles"
	cfg2 := cfg0
	cfg2.TriageFixtureVersion = jdtriage.FixtureVersionV2
	cfg3 := cfg0
	cfg3.TriageFixtureVersion = jdtriage.FixtureVersionV3

	id0 := triageModelID(cfg0)
	id2 := triageModelID(cfg2)
	id3 := triageModelID(cfg3)
	if id0 != id2 {
		t.Errorf("default (0) and explicit v2 triageModelID differ:\n0: %s\n2: %s", id0, id2)
	}
	if id2 == id3 {
		t.Errorf("v2 and v3 triageModelID must differ, both %s", id2)
	}
}

func TestRunnerWiresFixtureV3WhileKeepingLappiOnV2(t *testing.T) {
	stateDir := t.TempDir()
	led, err := ledger.Open(filepath.Join(stateDir, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close()

	cfg := config.Default()
	cfg.TargetSummary = "Senior distributed systems roles"
	cfg.TriageFixtureVersion = jdtriage.FixtureVersionV3
	cfg.Decide.OpenRouterModel = "" // allow list-only / non-advancing check without keys
	cfg.Decide.Lappi = &config.Lappi{Socket: filepath.Join(stateDir, "lappi.sock"), Primary: true}

	var warn bytes.Buffer
	w := &wired{cfg: cfg, stateDir: stateDir, led: led, warn: &warn}
	r, err := w.runnerFor(context.Background(), nil, false)
	if err != nil {
		t.Fatalf("runnerFor v3: %v", err)
	}
	tr, ok := r.Triager.(*jdtriage.Triager)
	if !ok {
		t.Fatalf("Triager = %T, want *jdtriage.Triager", r.Triager)
	}
	if tr.FixtureVersion != jdtriage.FixtureVersionV3 {
		t.Errorf("Triager.FixtureVersion = %d, want %d", tr.FixtureVersion, jdtriage.FixtureVersionV3)
	}
	// Lappi routes stay pinned to v2 jdtriage.Families; verify v2 and v3 role_fit questions differ.
	famsV3, err := jdtriage.FamiliesFor(jdtriage.FixtureVersionV3)
	if err != nil {
		t.Fatal(err)
	}
	if jdtriage.Families[0].Question == famsV3[0].Question {
		t.Error("expected v2 and v3 career.jd_role_fit family questions to differ")
	}
}

func TestTeacherFixtureVersionFlag(t *testing.T) {
	cfgPath, stateDir := setup(t)
	cfg := config.Default()
	cfg.TargetSummary = "Senior backend systems roles"
	cfg.LLM = config.LLM{
		Provider:              "anthropic",
		Model:                 "claude-sonnet-4-6",
		TriageModel:           "claude-haiku-4-5",
		InputNanoUSDPerToken:  1000,
		OutputNanoUSDPerToken: 5000,
	}
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	p := posting.Posting{Key: "gh:acme:1", Title: "Senior Systems Engineer", Location: "Remote", Description: "Build distributed services in Go."}
	if err := led.Append(ctx, ledger.Event{
		V:       1,
		Status:  posting.Live,
		Key:     p.Key,
		At:      time.Now().UTC(),
		Posting: &p,
	}); err != nil {
		t.Fatal(err)
	}
	if err := led.Append(ctx, ledger.Event{
		V:      1,
		Status: posting.Triaged,
		Key:    p.Key,
		At:     time.Now().UTC(),
		Annotations: map[string]string{
			ledger.AnnTriagePrefix + "role_fit":                                 "mismatch_seniority",
			ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixReading: "answered",
			ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixBackend: cfg.Decide.DecisionName(),
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = led.Close()

	// Invalid --fixture-version is rejected.
	mustCode(t, 2, "teacher", "--dry-run", "--fixture-version", "4", "--allow-missing-identifying-words")
	// --fixture-version with --task kb_match is rejected.
	mustCode(t, 2, "teacher", "--dry-run", "--task", "kb_match", "--fixture-version", "3", "--allow-missing-identifying-words")

	// Valid --fixture-version 3 dry run reports v3 fixture metadata.
	o, _ := mustCode(t, 0, "teacher", "--dry-run", "--fixture-version", "3", "--allow-missing-identifying-words", "--json")
	var reply teacherReply
	if err := json.Unmarshal([]byte(o), &reply); err != nil {
		t.Fatalf("decode teacher reply: %v\n%s", err, o)
	}
	v3SHA, err := eval.FixtureSHAFor(jdtriage.FixtureVersionV3)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Plan == nil || reply.Plan.FixtureVersion != jdtriage.FixtureVersionV3 || reply.Plan.FixtureSHA != v3SHA {
		t.Fatalf("plan = %+v, want fixture_version=3 fixture_sha=%s", reply.Plan, v3SHA)
	}
}

func TestRelevanceReportsSeparateV2AndV3FixtureShadowMetrics(t *testing.T) {
	cfgPath, stateDir := setup(t)
	cfg := config.Default()
	cfg.TargetSummary = "Senior backend and ML infrastructure engineering roles"
	cfg.LLM = config.LLM{
		Provider:              "anthropic",
		Model:                 "claude-sonnet-4-6",
		TriageModel:           "claude-haiku-4-5",
		InputNanoUSDPerToken:  1000,
		OutputNanoUSDPerToken: 5000,
	}
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	// Build 6 engineering postings (3 wanted, 3 unwanted) + 2 unlabelled dropped postings
	// to test sensitivity, engineering-title fit AUC, mismatch share, and CellTeacherWants pool.
	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	type spec struct {
		key     posting.Key
		title   string
		verdict string // "" means unlabelled dropped
		v2Fit   string
		v3Fit   string
	}
	specs := []spec{
		{"gh:acme:1", "Senior Software Engineer", "yes", "mismatch_seniority", "strong_fit"},
		{"gh:acme:2", "Staff ML Systems Engineer", "yes", "mismatch_seniority", "strong_fit"},
		{"gh:acme:3", "Senior Distributed Systems Engineer", "maybe", "mismatch_seniority", "partial_fit"},
		{"gh:acme:4", "Junior Frontend Engineer", "no", "adjacent", "adjacent"},
		{"gh:acme:5", "New Grad Mobile Engineer", "no", "adjacent", "mismatch_seniority"},
		{"gh:acme:6", "Junior QA Engineer", "no", "adjacent", "mismatch_domain"},
		{"gh:acme:d1", "Senior Backend Engineer", "", "mismatch_seniority", "strong_fit"},
		{"gh:acme:d2", "Staff Infrastructure Engineer", "", "mismatch_seniority", "partial_fit"},
	}

	evStore, err := eval.NewStore(filepath.Join(stateDir, "eval", "labels"), filepath.Join(stateDir, "eval", "texts"))
	if err != nil {
		t.Fatal(err)
	}
	tStore, err := eval.OpenTeacherStore(filepath.Join(stateDir, eval.TeacherFile))
	if err != nil {
		t.Fatal(err)
	}

	fx2, _ := eval.FixtureSHAFor(jdtriage.FixtureVersionV2)
	ph2, _ := eval.PromptHashFor(jdtriage.FixtureVersionV2, cfg.TargetSummary)
	fx3, _ := eval.FixtureSHAFor(jdtriage.FixtureVersionV3)
	ph3, _ := eval.PromptHashFor(jdtriage.FixtureVersionV3, cfg.TargetSummary)

	for _, sp := range specs {
		p := posting.Posting{Key: sp.key, Title: sp.title, Location: "Remote", Description: "Build systems."}
		if err := led.Append(ctx, ledger.Event{V: 1, Status: posting.Live, Key: sp.key, At: now, Posting: &p}); err != nil {
			t.Fatal(err)
		}
		if sp.verdict == "" {
			if err := led.Append(ctx, ledger.Event{
				V:      1,
				Status: posting.Dropped,
				Key:    sp.key,
				At:     now,
				Reason: "role_fit=mismatch_seniority",
			}); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := led.Append(ctx, ledger.Event{
				V:      1,
				Status: posting.Triaged,
				Key:    sp.key,
				At:     now,
				Annotations: map[string]string{
					ledger.AnnTriagePrefix + "role_fit":                                 sp.v2Fit,
					ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixReading: "answered",
					ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixBackend: "openrouter:liquid/d1.3-ultra",
					ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixP:       "0.91",
				},
			}); err != nil {
				t.Fatal(err)
			}
			if err := evStore.Put(eval.Entry{
				Key:     sp.key,
				Source:  "decile:9",
				PSelect: 0.5,
				Labels:  map[string]string{eval.WouldApply: sp.verdict},
			}); err != nil {
				t.Fatal(err)
			}
		}

		// Append v2 and v3 teacher readings for the same model.
		if err := tStore.Append(eval.TeacherRow{
			V:          eval.TeacherSchema,
			Key:        sp.key,
			TextSHA256: eval.HashText(p.Description),
			Model:      "claude-haiku-4-5",
			FixtureSHA: fx2,
			PromptHash: ph2,
			Slots:      map[string]eval.TeacherSlot{"role_fit": {Reading: string(decide.Answered), Value: sp.v2Fit}},
			At:         now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := tStore.Append(eval.TeacherRow{
			V:          eval.TeacherSchema,
			Key:        sp.key,
			TextSHA256: eval.HashText(p.Description),
			Model:      "claude-haiku-4-5",
			FixtureSHA: fx3,
			PromptHash: ph3,
			Slots:      map[string]eval.TeacherSlot{"role_fit": {Reading: string(decide.Answered), Value: sp.v3Fit}},
			At:         now.Add(time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	_ = led.Close()

	// Run `vani relevance --json` and verify separate v2 and v3 cohorts.
	o, _ := mustCode(t, 0, "relevance", "--json")
	var rep relevanceReply
	if err := json.Unmarshal([]byte(o), &rep); err != nil {
		t.Fatalf("decode relevance reply: %v\n%s", err, o)
	}
	if rep.FixtureShadow == nil || len(rep.FixtureShadow.Cohorts) != 2 {
		t.Fatalf("fixture_shadow = %+v, want 2 cohorts (v2 and v3)", rep.FixtureShadow)
	}
	c2, c3 := rep.FixtureShadow.Cohorts[0], rep.FixtureShadow.Cohorts[1]
	if c2.FixtureVersion != 2 || c3.FixtureVersion != 3 {
		t.Fatalf("cohort versions = (%d, %d), want (2, 3)", c2.FixtureVersion, c3.FixtureVersion)
	}
	if c2.PromptHash == c3.PromptHash {
		t.Fatal("v2 and v3 cohorts must have distinct prompt hashes")
	}
	// v2: 0/3 sensitivity, inverted engineering fit AUC (< 0.50), 0 CellTeacherWants pool.
	if c2.Sensitivity.Wanted != 0 || c2.Sensitivity.N != 3 {
		t.Errorf("v2 sensitivity = %+v, want 0/3", c2.Sensitivity)
	}
	if c2.EngFitAUC == nil || !c2.EngFitAUC.OK || c2.EngFitAUC.AUC >= 0.50 {
		t.Errorf("v2 eng fit AUC = %+v, want < 0.50", c2.EngFitAUC)
	}
	if c2.CellTeacherWantsPool != 0 {
		t.Errorf("v2 CellTeacherWants pool = %d, want 0", c2.CellTeacherWantsPool)
	}
	// v3: 3/3 sensitivity (> 0%), engineering fit AUC > 0.50, lower mismatch share, recovered CellTeacherWants pool (2).
	if c3.Sensitivity.Wanted != 3 || c3.Sensitivity.N != 3 {
		t.Errorf("v3 sensitivity = %+v, want 3/3", c3.Sensitivity)
	}
	if c3.EngFitAUC == nil || !c3.EngFitAUC.OK || c3.EngFitAUC.AUC <= 0.50 {
		t.Errorf("v3 eng fit AUC = %+v, want > 0.50", c3.EngFitAUC)
	}
	if c3.PoolMismatch >= c2.PoolMismatch {
		t.Errorf("v3 pool mismatch (%d) should be below v2 (%d)", c3.PoolMismatch, c2.PoolMismatch)
	}
	if c3.CellTeacherWantsPool != 2 {
		t.Errorf("v3 CellTeacherWants pool = %d, want 2", c3.CellTeacherWantsPool)
	}

	// Also check Markdown output contains the Fixture prompt-hash shadow comparison table.
	md, _ := mustCode(t, 0, "relevance")
	if !strings.Contains(md, "## Fixture prompt-hash shadow comparison") || !strings.Contains(md, "| v2 |") || !strings.Contains(md, "| v3 |") {
		t.Errorf("markdown missing fixture shadow table:\n%s", md)
	}
}
