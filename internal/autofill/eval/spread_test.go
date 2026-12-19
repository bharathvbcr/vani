package eval_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

func TestComputeSpread(t *testing.T) {
	if got := eval.ComputeSpread(nil); got != (eval.MetricSpread{}) {
		t.Fatalf("ComputeSpread(nil) = %+v, want zero", got)
	}
	same := eval.ComputeSpread([]float64{0.9, 0.9, 0.9})
	if same.Min != 0.9 || same.Max != 0.9 || same.Range != 0 || same.StdDev != 0 {
		t.Fatalf("ComputeSpread(constant) = %+v, want min=max=0.9 range=stddev=0", same)
	}
	// Values [0.80, 0.90, 1.00]: mean=0.90, variance=(0.01+0+0.01)/3=0.006666..., stddev=0.0816
	sp := eval.ComputeSpread([]float64{0.80, 0.90, 1.00})
	if sp.Min != 0.80 || sp.Max != 1.00 || sp.Range != 0.20 || sp.StdDev != 0.0816 {
		t.Fatalf("ComputeSpread([0.80, 0.90, 1.00]) = %+v, want min=0.80 max=1.00 range=0.20 stddev=0.0816", sp)
	}
}

func TestAggregateRunsSpreadAndGate(t *testing.T) {
	mkRun := func(detR, embR, rewR float64, gateErr string) eval.Scorecard {
		p := eval.PortalScorecard{
			Portal:        "workday",
			Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Fillable: 10, Recall: detR, Precision: 1},
			Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Fillable: 10, Recall: embR, Precision: 1},
			Rework:        eval.StageMetrics{Stage: eval.StageRework, Fillable: 10, Recall: rewR, Precision: 1},
		}
		sc := eval.Scorecard{
			Version: 1,
			Mode:    eval.ModeLive,
			Portals: []eval.PortalScorecard{p},
			Aggregate: eval.AggregateScorecard{
				Deterministic: p.Deterministic,
				Embedding:     p.Embedding,
				Rework:        p.Rework,
			},
			Gate: eval.GateResult{Passed: gateErr == ""},
		}
		if gateErr != "" {
			sc.Gate.Failures = []string{gateErr}
		}
		return sc
	}

	runs := []eval.Scorecard{
		mkRun(0.80, 0.90, 0.90, ""),
		mkRun(0.80, 0.90, 0.95, ""),
		mkRun(0.80, 0.90, 1.00, ""),
	}

	// Range is 0.10 > 0.05 -> fails spread gate.
	sc, err := eval.AggregateRuns(runs, 0.05, true)
	if err != nil {
		t.Fatalf("AggregateRuns: %v", err)
	}
	if sc.Runs != 3 || sc.MaxRecallSpread != 0.10 {
		t.Fatalf("Runs=%d MaxRecallSpread=%.4f, want 3 and 0.10", sc.Runs, sc.MaxRecallSpread)
	}
	if sp := sc.Portals[0].Rework.RecallSpread; sp == nil || sp.Min != 0.90 || sp.Max != 1.00 || sp.Range != 0.10 || sp.StdDev != 0.0408 {
		t.Fatalf("portal rework spread = %+v, want min=0.90 max=1.00 range=0.10 stddev=0.0408", sp)
	}
	if sp := sc.Aggregate.Rework.RecallSpread; sp == nil || sp.Range != 0.10 {
		t.Fatalf("aggregate rework spread = %+v, want range=0.10", sp)
	}
	if sc.Gate.Passed {
		t.Fatalf("expected spread gate to fail when range=0.10 > max=0.05")
	}
	joined := strings.Join(sc.Gate.Failures, "\n")
	if !strings.Contains(joined, "recall spread portal=workday stage=rework range=0.1000") || !strings.Contains(joined, "recall spread aggregate stage=rework range=0.1000") {
		t.Fatalf("unexpected spread failures:\n%s", joined)
	}

	// Within threshold (0.10) -> passes.
	okSC, err := eval.AggregateRuns(runs, 0.10, true)
	if err != nil {
		t.Fatalf("AggregateRuns(0.10): %v", err)
	}
	if !okSC.Gate.Passed {
		t.Fatalf("expected gate to pass within threshold, got %v", okSC.Gate.Failures)
	}

	// Individual run failure is preserved even when spread passes.
	runs[1] = mkRun(0.80, 0.90, 0.95, "portal=workday invariant=no_guessing")
	failSC, err := eval.AggregateRuns(runs, 0.20, true)
	if err != nil {
		t.Fatalf("AggregateRuns(with run failure): %v", err)
	}
	if failSC.Gate.Passed || !strings.Contains(strings.Join(failSC.Gate.Failures, "\n"), "run 2: portal=workday invariant=no_guessing") {
		t.Fatalf("expected run 2 failure preserved, got %+v", failSC.Gate)
	}
}

func TestLoadBaselineCompatibilityWithVersion1SpreadFields(t *testing.T) {
	dir := t.TempDir()
	sc := eval.Scorecard{
		Version:         1,
		Mode:            eval.ModeReplay,
		Runs:            3,
		MaxRecallSpread: 0.02,
		Portals: []eval.PortalScorecard{
			{
				Portal: "workday",
				Rework: eval.StageMetrics{
					Stage:        eval.StageRework,
					Fillable:     10,
					Correct:      10,
					Verified:     10,
					Recall:       1.0,
					Precision:    1.0,
					RecallSpread: &eval.MetricSpread{Min: 0.98, Max: 1.0, Range: 0.02, StdDev: 0.01},
				},
			},
		},
	}
	raw, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "baseline-v1.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := eval.LoadBaseline(path)
	if err != nil {
		t.Fatalf("LoadBaseline failed on v1 scorecard with spread: %v", err)
	}
	if loaded.Runs != 3 || loaded.Portals[0].Rework.RecallSpread == nil || loaded.Portals[0].Rework.RecallSpread.Range != 0.02 {
		t.Fatalf("unexpected loaded baseline: %+v", loaded)
	}
}
