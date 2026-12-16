package pipeline

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNearDupSemanticReplayEval replays the dedicated synthetic semantic corpus
// offline through semantic.NewSimilarity, semantic.NewTitledSimilarity,
// semantic.TitleIndex, semantic.NewCachedDupVectorLookup, and the similarity
// circuit breaker, comparing metrics against its independent baseline JSON.
//
// Refresh the semantic baseline independently of VANI_UPDATE_DEDUP_BASELINE:
//
//	VANI_UPDATE_SEMANTIC_DEDUP_BASELINE=1 go test -count=1 -run '^TestNearDupSemanticReplayEval$' ./internal/pipeline/
func TestNearDupSemanticReplayEval(t *testing.T) {
	corpusPath := filepath.Join("testdata", "dedup_semantic", "corpus.json")
	baselinePath := filepath.Join("testdata", "dedup_semantic", "baseline.json")

	corpus, err := LoadSemanticReplayCorpus(corpusPath)
	if err != nil {
		t.Fatalf("load semantic corpus: %v", err)
	}

	res, err := ReplaySemanticCorpus(context.Background(), corpus)
	if err != nil {
		t.Fatalf("replay semantic corpus: %v", err)
	}

	raw, err := json.Marshal(res.Metrics)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("SEMANTIC_DEDUP_EVAL_METRICS %s", raw)

	if os.Getenv("VANI_UPDATE_SEMANTIC_DEDUP_BASELINE") == "1" {
		updated := SemanticEvalBaseline{
			Schema: SemanticEvalBaselineSchema,
			Tolerances: SemanticEvalTolerances{
				CandidatePrecisionDrop: 0.0,
				CandidateRecallDrop:    0.0,
				VetoAccuracyDrop:       0.0,
			},
			Metrics: res.Metrics,
		}
		if existing, loadErr := LoadSemanticEvalBaseline(baselinePath); loadErr == nil {
			updated.Tolerances = existing.Tolerances
		}
		out, mErr := json.MarshalIndent(updated, "", "  ")
		if mErr != nil {
			t.Fatal(mErr)
		}
		out = append(out, '\n')
		if wErr := os.WriteFile(baselinePath, out, 0o644); wErr != nil {
			t.Fatalf("write semantic baseline %s: %v", baselinePath, wErr)
		}
		t.Logf("updated semantic dedup eval baseline at %s", baselinePath)
	}

	baseline, err := LoadSemanticEvalBaseline(baselinePath)
	if err != nil {
		t.Fatalf("load semantic baseline: %v", err)
	}

	diff := CompareSemanticBaseline(baseline, res.Metrics)
	md := FormatSemanticDiffMarkdown(diff)
	t.Logf("\n%s", md)

	if summaryPath := os.Getenv("VANI_SEMANTIC_DEDUP_EVAL_SUMMARY"); summaryPath != "" {
		if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
			t.Fatalf("mkdir semantic summary dir: %v", err)
		}
		if err := os.WriteFile(summaryPath, []byte(md), 0o644); err != nil {
			t.Fatalf("write semantic summary %s: %v", summaryPath, err)
		}
	}
	if jsonPath := os.Getenv("VANI_SEMANTIC_DEDUP_EVAL_JSON"); jsonPath != "" {
		outJSON, mErr := json.MarshalIndent(diff, "", "  ")
		if mErr != nil {
			t.Fatalf("marshal semantic dedup diff json: %v", mErr)
		}
		outJSON = append(outJSON, '\n')
		if err := os.MkdirAll(filepath.Dir(jsonPath), 0o755); err != nil {
			t.Fatalf("mkdir semantic dedup scorecard dir: %v", err)
		}
		if err := os.WriteFile(jsonPath, outJSON, 0o644); err != nil {
			t.Fatalf("write semantic dedup scorecard %s: %v", jsonPath, err)
		}
	}

	if !diff.Passed {
		for _, mm := range res.Mismatches {
			t.Logf("semantic mismatch [%s/%s] key=%s: %s", mm.Mode, mm.CaseName, mm.Key, mm.Detail)
		}
		t.Fatalf("semantic dedup replay metrics regressed against %s:\n%v", baselinePath, diff.Regressions)
	}
}

func TestCompareSemanticBaselineDetectsRegressionsAndRule7Violations(t *testing.T) {
	perfect := SemanticModeMetrics{
		Cases: 4, TP: 2, FP: 0, TN: 2, FN: 0,
		Precision: 1.0, Recall: 1.0, F1: 1.0,
		VetoChecked: 2, VetoCorrect: 2, VetoAccuracy: 1.0,
	}
	base := SemanticEvalBaseline{
		Schema: SemanticEvalBaselineSchema,
		Tolerances: SemanticEvalTolerances{
			CandidatePrecisionDrop: 0.0,
			CandidateRecallDrop:    0.0,
			VetoAccuracyDrop:       0.0,
		},
		Metrics: SemanticEvalMetrics{
			Schema:                  SemanticEvalMetricsSchema,
			CorpusVersion:           SemanticReplayCorpusVersion,
			Overall:                 perfect,
			OpenSimilarity:          perfect,
			OpenTitledSimilarity:    perfect,
			DigestedCachedLookup:    perfect,
			TitleIndexDisambiguated: true,
			TitleIndexAmbiguitySafe: true,
			CircuitBreakerTripped:   true,
			CircuitBreakerErrors:    NearDupSimilarityBreaker,
			CircuitBreakerSkipped:   2,
			Rule7Violations:         0,
		},
	}

	// Identical metrics pass.
	if diff := CompareSemanticBaseline(base, base.Metrics); !diff.Passed {
		t.Fatalf("identical semantic metrics should pass: %+v", diff)
	}

	// Rule 7 violation ALWAYS fails even with generous metric tolerances.
	rule7Broken := base.Metrics
	rule7Broken.Rule7Violations = 1
	looseBase := base
	looseBase.Tolerances = SemanticEvalTolerances{
		CandidatePrecisionDrop: 1.0,
		CandidateRecallDrop:    1.0,
		VetoAccuracyDrop:       1.0,
	}
	rule7Diff := CompareSemanticBaseline(looseBase, rule7Broken)
	if rule7Diff.Passed {
		t.Fatal("Rule 7 violation must always fail CompareSemanticBaseline")
	}
	if !strings.Contains(FormatSemanticDiffMarkdown(rule7Diff), "Rule 7 violation") {
		t.Errorf("expected Rule 7 violation in markdown:\n%s", FormatSemanticDiffMarkdown(rule7Diff))
	}

	// Contrast veto accuracy drop fails.
	vetoDropped := base.Metrics
	vetoDropped.DigestedCachedLookup.VetoAccuracy = 0.5
	vetoDropped.Overall.VetoAccuracy = 0.75
	if diff := CompareSemanticBaseline(base, vetoDropped); diff.Passed {
		t.Fatal("veto_accuracy drop must fail CompareSemanticBaseline")
	}

	// TitleIndex ambiguity regression fails.
	ambBroken := base.Metrics
	ambBroken.TitleIndexAmbiguitySafe = false
	if diff := CompareSemanticBaseline(base, ambBroken); diff.Passed {
		t.Fatal("TitleIndex ambiguity regression must fail CompareSemanticBaseline")
	}

	// Circuit-breaker failure fails.
	cbBroken := base.Metrics
	cbBroken.CircuitBreakerTripped = false
	if diff := CompareSemanticBaseline(base, cbBroken); diff.Passed {
		t.Fatal("untriggered circuit breaker must fail CompareSemanticBaseline")
	}
}
