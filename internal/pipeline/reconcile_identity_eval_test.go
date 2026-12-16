package pipeline

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestReconcileIdentityEval replays the committed hand-written synthetic
// ingest-reconciliation corpus through NewReconciler (Reconcile and
// ReconcilePartial) with production-equivalent survivor policy callbacks,
// emits structured RECONCILE_IDENTITY_EVAL_METRICS JSON, compares results
// against its independent baseline JSON, writes a Markdown delta summary when
// VANI_RECONCILE_EVAL_SUMMARY is set, and fails on any metric regression or
// multi-hop duplicate_of chain.
//
// Refresh the baseline independently of dedup_replay and dedup_semantic:
//
//	VANI_UPDATE_RECONCILE_BASELINE=1 go test -count=1 -run '^TestReconcileIdentityEval$' ./internal/pipeline/
func TestReconcileIdentityEval(t *testing.T) {
	corpusPath := filepath.Join("testdata", "reconcile_identity", "corpus.json")
	baselinePath := filepath.Join("testdata", "reconcile_identity", "baseline.json")

	corpus, err := LoadReconcileIdentityCorpus(corpusPath)
	if err != nil {
		t.Fatalf("load reconcile identity corpus: %v", err)
	}

	res, err := ReplayReconcileIdentityCorpus(context.Background(), corpus)
	if err != nil {
		t.Fatalf("replay reconcile identity corpus: %v", err)
	}

	raw, err := json.Marshal(res.Metrics)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("RECONCILE_IDENTITY_EVAL_METRICS %s", raw)

	if os.Getenv("VANI_UPDATE_RECONCILE_BASELINE") == "1" {
		updated := ReconcileIdentityEvalBaseline{
			Schema: ReconcileIdentityBaselineSchema,
			Tolerances: ReconcileIdentityEvalTolerances{
				PrecisionDrop:          0.0,
				RecallDrop:             0.0,
				F1Drop:                 0.0,
				FalseMergeRateIncrease: 0.0,
				SurvivorAccuracyDrop:   0.0,
				StatusAccuracyDrop:     0.0,
			},
			Metrics: res.Metrics,
		}
		if existing, loadErr := LoadReconcileIdentityBaseline(baselinePath); loadErr == nil {
			updated.Tolerances = existing.Tolerances
		}
		out, mErr := json.MarshalIndent(updated, "", "  ")
		if mErr != nil {
			t.Fatal(mErr)
		}
		out = append(out, '\n')
		if wErr := os.WriteFile(baselinePath, out, 0o644); wErr != nil {
			t.Fatalf("write reconcile baseline %s: %v", baselinePath, wErr)
		}
		t.Logf("updated reconcile identity eval baseline at %s", baselinePath)
	}

	baseline, err := LoadReconcileIdentityBaseline(baselinePath)
	if err != nil {
		t.Fatalf("load reconcile baseline: %v", err)
	}

	diff := CompareReconcileIdentityBaseline(baseline, res.Metrics)
	md := FormatReconcileIdentityDiffMarkdown(diff)
	t.Logf("\n%s", md)

	if summaryPath := os.Getenv("VANI_RECONCILE_EVAL_SUMMARY"); summaryPath != "" {
		if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
			t.Fatalf("mkdir reconcile summary dir: %v", err)
		}
		if err := os.WriteFile(summaryPath, []byte(md), 0o644); err != nil {
			t.Fatalf("write reconcile summary %s: %v", summaryPath, err)
		}
	}

	if !diff.Passed {
		for _, mm := range res.Mismatches {
			t.Logf("pair mismatch (%s): %s vs %s [category=%s]", mm.Kind, mm.KeyA, mm.KeyB, mm.Category)
		}
		for _, sm := range res.SurvivorMismatches {
			t.Logf("survivor mismatch: key=%s expected=%s actual=%s [category=%s]", sm.Key, sm.Expected, sm.Actual, sm.Category)
		}
		for _, st := range res.StatusMismatches {
			t.Logf("status mismatch: key=%s expected=%q actual=%q [category=%s]", st.Key, st.Expected, st.Actual, st.Category)
		}
		for _, ch := range res.MultiHopChains {
			t.Logf("multi-hop chain: key=%s -> target=%s -> target_of=%s", ch.Key, ch.Target, ch.TargetOf)
		}
		t.Fatalf("reconcile identity eval metrics regressed against %s:\n%v", baselinePath, diff.Regressions)
	}
}

func TestCompareReconcileIdentityBaselineDetectsRegressionsAndMultiHopChains(t *testing.T) {
	perfect := ReconcileIdentityCategoryMetrics{
		Pairs: 20, TP: 6, FP: 0, TN: 14, FN: 0,
		Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0,
		SurvivorAccuracy: 1.0, StatusAccuracy: 1.0,
	}
	base := ReconcileIdentityEvalBaseline{
		Schema: ReconcileIdentityBaselineSchema,
		Tolerances: ReconcileIdentityEvalTolerances{
			PrecisionDrop:          0.0,
			RecallDrop:             0.0,
			F1Drop:                 0.0,
			FalseMergeRateIncrease: 0.0,
			SurvivorAccuracyDrop:   0.0,
			StatusAccuracyDrop:     0.0,
		},
		Metrics: ReconcileIdentityEvalMetrics{
			Schema:           ReconcileIdentityMetricsSchema,
			CorpusVersion:    ReconcileIdentityCorpusVersion,
			Steps:            10,
			Postings:         12,
			Overall:          perfect,
			Categories:       map[string]ReconcileIdentityCategoryMetrics{"url_normalization": perfect, "workday_identity": perfect},
			SurvivorAccuracy: 1.0,
			StatusAccuracy:   1.0,
			MultiHopChains:   0,
		},
	}

	cloneMetrics := func() ReconcileIdentityEvalMetrics {
		m := base.Metrics
		m.Categories = make(map[string]ReconcileIdentityCategoryMetrics, len(base.Metrics.Categories))
		for k, v := range base.Metrics.Categories {
			m.Categories[k] = v
		}
		return m
	}

	// Identical metrics pass.
	okDiff := CompareReconcileIdentityBaseline(base, base.Metrics)
	if !okDiff.Passed || len(okDiff.Regressions) != 0 {
		t.Fatalf("identical metrics should pass, got %+v", okDiff)
	}
	if md := FormatReconcileIdentityDiffMarkdown(okDiff); !strings.Contains(md, "PASS") || !strings.Contains(md, "`url_normalization`") {
		t.Errorf("unexpected markdown summary:\n%s", md)
	}

	// Precision drop fails.
	precDrop := cloneMetrics()
	precDrop.Overall.Precision = 0.9
	if diff := CompareReconcileIdentityBaseline(base, precDrop); diff.Passed {
		t.Fatal("precision drop must fail CompareReconcileIdentityBaseline")
	}

	// Recall drop fails.
	recDrop := cloneMetrics()
	recDrop.Overall.Recall = 0.85
	if diff := CompareReconcileIdentityBaseline(base, recDrop); diff.Passed {
		t.Fatal("recall drop must fail CompareReconcileIdentityBaseline")
	}

	// F1 drop fails.
	f1Drop := cloneMetrics()
	f1Drop.Overall.F1 = 0.92
	if diff := CompareReconcileIdentityBaseline(base, f1Drop); diff.Passed {
		t.Fatal("F1 drop must fail CompareReconcileIdentityBaseline")
	}

	// False merge rate increase fails.
	fmrInc := cloneMetrics()
	fmrInc.Overall.FalseMergeRate = 0.05
	if diff := CompareReconcileIdentityBaseline(base, fmrInc); diff.Passed {
		t.Fatal("false_merge_rate increase must fail CompareReconcileIdentityBaseline")
	}

	// Directional survivor accuracy drop fails even when pairwise metrics are 1.0.
	survDrop := cloneMetrics()
	survDrop.SurvivorAccuracy = 0.75
	survDrop.Overall.SurvivorAccuracy = 0.75
	cat := survDrop.Categories["url_normalization"]
	cat.SurvivorAccuracy = 0.5
	survDrop.Categories["url_normalization"] = cat
	if diff := CompareReconcileIdentityBaseline(base, survDrop); diff.Passed {
		t.Fatal("survivor_accuracy drop must fail CompareReconcileIdentityBaseline")
	}

	// Status accuracy drop fails.
	statDrop := cloneMetrics()
	statDrop.StatusAccuracy = 0.9
	statDrop.Overall.StatusAccuracy = 0.9
	if diff := CompareReconcileIdentityBaseline(base, statDrop); diff.Passed {
		t.Fatal("status_accuracy drop must fail CompareReconcileIdentityBaseline")
	}

	// Missing category fails.
	missingCat := cloneMetrics()
	delete(missingCat.Categories, "workday_identity")
	if diff := CompareReconcileIdentityBaseline(base, missingCat); diff.Passed {
		t.Fatal("missing category must fail CompareReconcileIdentityBaseline")
	}

	// Multi-hop duplicate_of chain ALWAYS fails even with generous metric tolerances.
	chainBroken := cloneMetrics()
	chainBroken.MultiHopChains = 1
	looseBase := base
	looseBase.Tolerances = ReconcileIdentityEvalTolerances{
		PrecisionDrop:          1.0,
		RecallDrop:             1.0,
		F1Drop:                 1.0,
		FalseMergeRateIncrease: 1.0,
		SurvivorAccuracyDrop:   1.0,
		StatusAccuracyDrop:     1.0,
	}
	chainDiff := CompareReconcileIdentityBaseline(looseBase, chainBroken)
	if chainDiff.Passed {
		t.Fatal("multi-hop duplicate_of chain must always fail CompareReconcileIdentityBaseline")
	}
	if md := FormatReconcileIdentityDiffMarkdown(chainDiff); !strings.Contains(md, "multi-hop") {
		t.Errorf("expected multi-hop violation in markdown:\n%s", md)
	}
}

func TestReconcileIdentityCorpusValidationAndCrossCategoryPenalty(t *testing.T) {
	if err := (*ReconcileIdentityCorpus)(nil).Validate(); err == nil {
		t.Fatal("expected nil corpus error")
	}
	if err := (&ReconcileIdentityCorpus{Version: "wrong"}).Validate(); err == nil {
		t.Fatal("expected unsupported version error")
	}
	if err := (&ReconcileIdentityCorpus{Version: ReconcileIdentityCorpusVersion}).Validate(); err == nil {
		t.Fatal("expected empty steps error")
	}

	// Unknown JSON fields are rejected fail-closed.
	badPath := filepath.Join(t.TempDir(), "unknown.json")
	if err := os.WriteFile(badPath, []byte(`{"version":"reconcile-identity-eval.v1","extra_field":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadReconcileIdentityCorpus(badPath); err == nil {
		t.Fatal("expected unknown field decode error")
	}

	// Cross-category false merge must penalize BOTH involved categories.
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	sharedURL := "https://boards.greenhouse.io/crossco/jobs/900101"
	corpus := &ReconcileIdentityCorpus{
		Version: ReconcileIdentityCorpusVersion,
		Steps: []ReconcileEvalStep{
			{
				Step: 1, Now: now, Kind: "reconcile",
				Board: &ReconcileEvalBoard{ATS: posting.Greenhouse, Token: "crossco", Company: "CrossCo"},
				Postings: []ReconcileEvalPosting{
					{Key: "gh:crossco:900101", ATS: posting.Greenhouse, Company: "CrossCo", Title: "Systems Engineer", Location: "Remote", URL: sharedURL},
				},
			},
			{
				Step: 2, Now: now.Add(time.Hour), Kind: "reconcile",
				Board: &ReconcileEvalBoard{ATS: posting.Lever, Token: "crosscolv", Company: "CrossCo"},
				Postings: []ReconcileEvalPosting{
					{Key: "lv:crosscolv:a1", ATS: posting.Lever, Company: "CrossCo", Title: "Systems Engineer", Location: "Remote", URL: sharedURL},
				},
			},
		},
		GroundTruth: []ReconcileEvalLabel{
			{Key: "gh:crossco:900101", ClusterID: "c1", SurvivorKey: "gh:crossco:900101", Category: "cat_a", ExpectedStatus: posting.Live},
			{Key: "lv:crosscolv:a1", ClusterID: "c2", SurvivorKey: "lv:crosscolv:a1", Category: "cat_b", ExpectedStatus: posting.Live},
		},
	}

	res, err := ReplayReconcileIdentityCorpus(context.Background(), corpus)
	if err != nil {
		t.Fatalf("replay cross-category test: %v", err)
	}
	if res.Metrics.Overall.FP != 1 {
		t.Fatalf("expected overall FP=1, got %+v", res.Metrics.Overall)
	}
	for _, catName := range []string{"cat_a", "cat_b"} {
		cm := res.Metrics.Categories[catName]
		if cm.FP != 1 || cm.FalseMergeRate != 1.0 {
			t.Errorf("category %s should be penalized for cross-category false merge, got %+v", catName, cm)
		}
	}
}
