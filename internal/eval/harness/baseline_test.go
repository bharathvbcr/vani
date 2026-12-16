package harness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sampleScorecard() Scorecard {
	sc := Scorecard{
		SuiteName: "synthetic-test-suite",
		Wire: WireStats{
			ListenAddr:         "127.0.0.1:12345",
			DoerRequests:       10,
			OpenRouterRequests: 6,
			ManviLLMRequests:   4,
			ExternalRequests:   0,
		},
		Stages: []StageResult{
			{
				Name: "triage_replay",
				Metrics: []MetricResult{
					NewFloorMetric("triage_replay", "slot_accuracy_role_fit", 1.0, 0.85, ""),
				},
			},
			{
				Name: "calibration_relevance",
				Metrics: []MetricResult{
					NewCeilingMetric("calibration_relevance", "role_fit_brier", 0.0984, 0.20, ""),
					NewFloorMetric("calibration_relevance", "base_precision_at_10", 1.0, 0.80, ""),
					NewFloorMetric("calibration_relevance", "base_ndcg_at_10", 1.0, 0.85, ""),
				},
			},
		},
	}
	sc.Finalize()
	return sc
}

func TestCompareBaselineDetectsRegressionsAboveStaticFloors(t *testing.T) {
	baseSC := sampleScorecard()
	base := BaselineFromScorecard(baseSC, OfflineEvalTolerances{})

	// Identical scorecard passes.
	if diff := CompareBaseline(base, baseSC); !diff.Passed || len(diff.Regressions) != 0 {
		t.Fatalf("identical scorecard should pass baseline diff, got %+v", diff)
	}

	cases := []struct {
		name      string
		mutate    func(*Scorecard)
		wantMatch string
		allowTol  func(*OfflineEvalTolerances)
	}{
		{
			name: "slot_accuracy_drop_above_static_floor",
			mutate: func(sc *Scorecard) {
				// 0.92 is well above the 0.85 static floor, yet regresses from 1.00 baseline.
				sc.Stages[0].Metrics[0] = NewFloorMetric("triage_replay", "slot_accuracy_role_fit", 0.92, 0.85, "")
			},
			wantMatch: "triage_replay.slot_accuracy_role_fit",
			allowTol: func(tol *OfflineEvalTolerances) {
				tol.SlotAccuracyDrop = 0.08
			},
		},
		{
			name: "role_fit_brier_increase_below_static_ceiling",
			mutate: func(sc *Scorecard) {
				// 0.14 is well below the 0.20 static ceiling, yet regresses from 0.0984 baseline.
				sc.Stages[1].Metrics[0] = NewCeilingMetric("calibration_relevance", "role_fit_brier", 0.14, 0.20, "")
			},
			wantMatch: "calibration_relevance.role_fit_brier",
			allowTol: func(tol *OfflineEvalTolerances) {
				tol.BrierIncrease = 0.05
			},
		},
		{
			name: "precision_at_10_drop_above_static_floor",
			mutate: func(sc *Scorecard) {
				// 0.90 is above the 0.80 static floor, yet regresses from 1.00 baseline.
				sc.Stages[1].Metrics[1] = NewFloorMetric("calibration_relevance", "base_precision_at_10", 0.90, 0.80, "")
			},
			wantMatch: "calibration_relevance.base_precision_at_10",
			allowTol: func(tol *OfflineEvalTolerances) {
				tol.PrecisionDrop = 0.10
			},
		},
		{
			name: "ndcg_at_10_drop_above_static_floor",
			mutate: func(sc *Scorecard) {
				// 0.92 is above the 0.85 static floor, yet regresses from 1.00 baseline.
				sc.Stages[1].Metrics[2] = NewFloorMetric("calibration_relevance", "base_ndcg_at_10", 0.92, 0.85, "")
			},
			wantMatch: "calibration_relevance.base_ndcg_at_10",
			allowTol: func(tol *OfflineEvalTolerances) {
				tol.NDCGDrop = 0.08
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			degraded := sampleScorecard()
			tc.mutate(&degraded)
			degraded.Finalize()
			if !degraded.Passed {
				t.Fatalf("degraded scorecard should still pass static floors, got breaches=%+v", degraded.Breached())
			}

			diff := CompareBaseline(base, degraded)
			if diff.Passed {
				t.Fatalf("expected baseline delta gate to fail for %s", tc.wantMatch)
			}
			md := FormatMarkdownWithBaseline(degraded, diff)
			if !strings.Contains(md, tc.wantMatch) || !strings.Contains(md, "REGRESSED") {
				t.Errorf("markdown should report regression for %s:\n%s", tc.wantMatch, md)
			}

			relaxed := base
			tc.allowTol(&relaxed.Tolerances)
			if relaxedDiff := CompareBaseline(relaxed, degraded); !relaxedDiff.Passed {
				t.Fatalf("expected relaxed tolerance to pass for %s, got regressions=%v", tc.wantMatch, relaxedDiff.Regressions)
			}
		})
	}
}

func TestCompareBaselineMissingAndNewMetrics(t *testing.T) {
	baseSC := sampleScorecard()
	base := BaselineFromScorecard(baseSC, OfflineEvalTolerances{})

	// Missing metric fails.
	missingSC := sampleScorecard()
	missingSC.Stages[0].Metrics = nil
	missingSC.Finalize()
	diff := CompareBaseline(base, missingSC)
	if diff.Passed {
		t.Fatal("missing baseline metric must fail CompareBaseline")
	}
	if len(diff.Regressions) != 1 || !strings.Contains(diff.Regressions[0], "slot_accuracy_role_fit") {
		t.Fatalf("expected missing metric regression, got %v", diff.Regressions)
	}

	// Newly added metric passes and is marked new.
	newSC := sampleScorecard()
	newSC.Stages[0].Metrics = append(newSC.Stages[0].Metrics, NewFloorMetric("triage_replay", "brand_new_metric", 0.99, 0.80, ""))
	newSC.Finalize()
	newDiff := CompareBaseline(base, newSC)
	if !newDiff.Passed {
		t.Fatalf("new metric should not fail CompareBaseline, got %v", newDiff.Regressions)
	}
	foundNew := false
	for _, r := range newDiff.Rows {
		if r.Name == "brand_new_metric" && r.New {
			foundNew = true
		}
	}
	if !foundNew {
		t.Fatalf("expected brand_new_metric row to be marked New, got %+v", newDiff.Rows)
	}
}

func TestSaveBaselinePreservesTolerancesDeterministically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "baseline.json")
	sc := sampleScorecard()

	// Seed with custom tolerances.
	initial := BaselineFromScorecard(sc, OfflineEvalTolerances{
		BrierIncrease:    0.005,
		PrecisionDrop:    0.01,
		NDCGDrop:         0.02,
		SlotAccuracyDrop: 0.03,
		ByMetric:         map[string]float64{"calibration_relevance.role_fit_brier": 0.002},
	})
	rawInit, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	rawInit.Close()
	if _, err := SaveBaseline(path, sc); err != nil {
		t.Fatalf("initial SaveBaseline: %v", err)
	}
	// Write custom tolerances to disk then re-save via SaveBaseline.
	bJSON, err := json.MarshalIndent(initial, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(bJSON, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	saved1, err := SaveBaseline(path, sc)
	if err != nil {
		t.Fatalf("SaveBaseline(1): %v", err)
	}
	bytes1, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if saved1.Tolerances.BrierIncrease != 0.005 || saved1.Tolerances.SlotAccuracyDrop != 0.03 || saved1.Tolerances.ByMetric["calibration_relevance.role_fit_brier"] != 0.002 {
		t.Fatalf("SaveBaseline did not preserve tolerances: %+v", saved1.Tolerances)
	}

	if _, err := SaveBaseline(path, sc); err != nil {
		t.Fatalf("SaveBaseline(2): %v", err)
	}
	bytes2, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(bytes1) != string(bytes2) {
		t.Fatal("SaveBaseline output is not byte-for-byte deterministic")
	}
}
