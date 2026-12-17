package eval_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

func TestLoadBaselineRejectsMalformedOrInvalidJSON(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		body string
		want string
	}{
		{"malformed json", `{not-json`, "parse"},
		{"wrong version", `{"version":2,"portals":[{"portal":"ashby"}]}`, "unsupported version"},
		{"empty portals", `{"version":1,"portals":[]}`, "lists no portals"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".json")
			if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := eval.LoadBaseline(p); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("LoadBaseline(%s): want error containing %q, got %v", tc.name, tc.want, err)
			}
		})
	}
	if _, err := eval.LoadBaseline(filepath.Join(dir, "missing.json")); err == nil || !strings.Contains(err.Error(), "read") {
		t.Errorf("LoadBaseline(missing): want read error, got %v", err)
	}
}

func TestCompareBaselineDeltasAndRegressions(t *testing.T) {
	basePortal := eval.PortalScorecard{
		Portal:        "workday",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Fillable: 10, Filled: 8, Correct: 8, Precision: 1, Recall: 0.80},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Fillable: 10, Filled: 9, Correct: 9, Precision: 1, Recall: 0.90},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Fillable: 10, Filled: 10, Correct: 10, Precision: 1, Recall: 1.00},
	}
	base := eval.Scorecard{
		Version:   1,
		Mode:      eval.ModeReplay,
		Portals:   []eval.PortalScorecard{basePortal},
		Aggregate: eval.Aggregate([]eval.PortalScorecard{basePortal}),
	}

	// Regression: Stage 1 drops from 0.80 to 0.70 (-0.10), Stage 2 adds 1 wrong fill.
	currPortal := basePortal
	currPortal.Deterministic = eval.StageMetrics{Stage: eval.StageDeterministic, Fillable: 10, Filled: 7, Correct: 7, Precision: 1, Recall: 0.70}
	currPortal.Embedding = eval.StageMetrics{Stage: eval.StageEmbedding, Fillable: 10, Filled: 10, Correct: 9, Wrong: 1, Precision: 0.90, Recall: 0.90}
	curr := eval.Scorecard{
		Version:   1,
		Mode:      eval.ModeReplay,
		Portals:   []eval.PortalScorecard{currPortal},
		Aggregate: eval.Aggregate([]eval.PortalScorecard{currPortal}),
	}

	diff := eval.CompareBaseline(curr, base, 0.05)
	if pd := diff.Portals["workday"]; !pd.InBaseline || pd.Deterministic.RecallDelta != -0.10 || pd.Embedding.WrongDelta != 1 {
		t.Fatalf("unexpected portal delta: %+v", pd)
	}
	if diff.Aggregate.Deterministic.RecallDelta != -0.10 || diff.Aggregate.Embedding.WrongDelta != 1 {
		t.Fatalf("unexpected aggregate delta: %+v", diff.Aggregate)
	}
	joined := strings.Join(diff.Regressions, "\n")
	for _, want := range []string{
		"portal=workday stage=deterministic recall=0.7000 vs baseline=0.8000",
		"portal=workday stage=embedding wrong_fills=1 vs baseline=0",
		"aggregate stage=deterministic recall=0.7000 vs baseline=0.8000",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected regression containing %q, got:\n%s", want, joined)
		}
	}

	// Within maxRecallDrop (0.10) and 0 wrong fills -> 0 regressions.
	currPortal.Embedding = basePortal.Embedding
	curr.Portals[0] = currPortal
	curr.Aggregate = eval.Aggregate(curr.Portals)
	okDiff := eval.CompareBaseline(curr, base, 0.10)
	if len(okDiff.Regressions) != 0 {
		t.Fatalf("expected 0 regressions within maxRecallDrop=0.10, got %v", okDiff.Regressions)
	}
}

func TestEvaluateGateEnforcesMinPortalDeterministicRecall(t *testing.T) {
	strong := eval.PortalScorecard{
		Portal:        "greenhouse",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Fillable: 10, Filled: 9, Correct: 9, Precision: 1, Recall: 0.90},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Fillable: 10, Filled: 9, Correct: 9, Precision: 1, Recall: 0.90, StageFillable: 1, StageCorrect: 1, StageRecall: 1.0},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Fillable: 10, Filled: 10, Correct: 10, Precision: 1, Recall: 1.0, StageFillable: 1, StageCorrect: 1, StageRecall: 1.0, HeldOutFillable: 2, HeldOutCorrect: 2, HeldOutRecall: 1.0},
	}
	weak := eval.PortalScorecard{
		Portal:        "workday",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Fillable: 10, Filled: 3, Correct: 3, Precision: 1, Recall: 0.30},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Fillable: 10, Filled: 9, Correct: 9, Precision: 1, Recall: 0.90, StageFillable: 1, StageCorrect: 1, StageRecall: 1.0},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Fillable: 10, Filled: 10, Correct: 10, Precision: 1, Recall: 1.0, StageFillable: 1, StageCorrect: 1, StageRecall: 1.0, HeldOutFillable: 2, HeldOutCorrect: 2, HeldOutRecall: 1.0},
	}
	// Aggregate deterministic recall is 12/20 = 0.60 (> 0.40), so only the per-portal floor catches workday's 0.30.
	portals := []eval.PortalScorecard{strong, weak}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: portals, Aggregate: eval.Aggregate(portals)}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("expected gate to fail when workday Stage 1 recall=0.30 < MinPortalDeterministicRecall=0.40")
	}
	joined := strings.Join(gate.Failures, "\n")
	want := "portal=workday stage=deterministic recall=0.3000 < min_portal_det_recall=0.4000"
	if !strings.Contains(joined, want) {
		t.Fatalf("expected failure containing %q, got:\n%s", want, joined)
	}
}

// A portal the baseline scored that the current run did not is lost coverage, a regression even
// when every remaining portal and the aggregate are unchanged. A new portal is allowed.
func TestCompareBaselineReportsMissingBaselinePortals(t *testing.T) {
	stage := eval.StageMetrics{Recall: 1, Precision: 1}
	portal := func(name string) eval.PortalScorecard {
		return eval.PortalScorecard{Portal: name, Deterministic: stage, Embedding: stage, Rework: stage}
	}
	agg := eval.AggregateScorecard{Deterministic: stage, Embedding: stage, Rework: stage}
	base := eval.Scorecard{Version: 1, Portals: []eval.PortalScorecard{portal("workday"), portal("taleo")}, Aggregate: agg}
	cur := eval.Scorecard{Version: 1, Portals: []eval.PortalScorecard{portal("workday"), portal("lever")}, Aggregate: agg}
	d := eval.CompareBaseline(cur, base, 0)
	var missing, newPortal bool
	for _, r := range d.Regressions {
		missing = missing || strings.Contains(r, "taleo")
		newPortal = newPortal || strings.Contains(r, "lever")
	}
	if !missing {
		t.Fatalf("regressions = %v, want one naming the missing baseline portal taleo", d.Regressions)
	}
	if newPortal {
		t.Fatalf("regressions = %v, a portal new to the run must not be a regression", d.Regressions)
	}
}

func TestCommittedBaselineScorecardLoadsAllPortals(t *testing.T) {
	path := filepath.Join("..", "..", "..", "extension", "test", "fixtures", "eval-baseline-scorecard.json")
	sc, err := eval.LoadBaseline(path)
	if err != nil {
		t.Fatalf("LoadBaseline(%s): %v", path, err)
	}
	if sc.Mode != eval.ModeReplay {
		t.Fatalf("baseline mode=%q, want %q", sc.Mode, eval.ModeReplay)
	}
	if len(sc.Portals) != 12 {
		t.Fatalf("baseline portals=%d, want 12", len(sc.Portals))
	}
	if !sc.Gate.Passed {
		t.Fatalf("committed baseline gate did not pass: %v", sc.Gate.Failures)
	}
}

