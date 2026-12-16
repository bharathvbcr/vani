package eval_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

func makeScorecard(detR, embR, rewR, prec float64) eval.Scorecard {
	p := eval.PortalScorecard{
		Portal:        "greenhouse",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Fillable: 10, Correct: int(detR * 10), Precision: 1, Recall: detR},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Fillable: 10, Correct: int(embR * 10), Precision: 1, Recall: embR},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Fillable: 10, Correct: int(rewR * 10), Precision: prec, Recall: rewR, HeldOutRecall: rewR},
	}
	sc := eval.Scorecard{
		Version: 1,
		Mode:    eval.ModeReplay,
		Portals: []eval.PortalScorecard{p},
		Aggregate: eval.AggregateScorecard{
			Deterministic: p.Deterministic,
			Embedding:     p.Embedding,
			Rework:        p.Rework,
		},
	}
	return sc
}

func TestCompareBaselinePassesWithinToleranceAndReportsDeltas(t *testing.T) {
	base := makeScorecard(0.80, 0.90, 1.00, 1.00)
	cur := makeScorecard(0.79, 0.90, 1.00, 1.00)

	diff, failures := eval.CompareBaseline(cur, base, 0.02)
	if len(failures) != 0 {
		t.Fatalf("expected no failures within max_recall_drop=0.02, got %v", failures)
	}
	if diff.Aggregate.DeterministicRecallDelta != -0.01 {
		t.Fatalf("det recall delta=%v, want -0.01", diff.Aggregate.DeterministicRecallDelta)
	}
	if pd, ok := diff.Portals["greenhouse"]; !ok || pd.DeterministicRecallDelta != -0.01 || pd.IsNew {
		t.Fatalf("unexpected portal delta: %+v", pd)
	}
}

func TestCompareBaselineFailsOnRecallOrPrecisionRegression(t *testing.T) {
	base := makeScorecard(0.85, 0.95, 1.00, 1.00)
	cur := makeScorecard(0.75, 0.90, 0.92, 0.95)

	_, failures := eval.CompareBaseline(cur, base, 0.02)
	if len(failures) == 0 {
		t.Fatalf("expected baseline regression failures")
	}
	joined := strings.Join(failures, "\n")
	for _, want := range []string{
		"aggregate stage=deterministic",
		"aggregate stage=embedding",
		"aggregate stage=rework",
		"precision=0.9500",
		"portal=greenhouse stage=deterministic",
		"portal=greenhouse stage=embedding",
		"portal=greenhouse stage=rework",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("failures missing %q:\n%s", want, joined)
		}
	}
}

func TestCompareBaselineMarksNewPortalWithoutFailing(t *testing.T) {
	base := makeScorecard(0.80, 0.90, 1.00, 1.00)
	cur := makeScorecard(0.80, 0.90, 1.00, 1.00)
	cur.Portals = append(cur.Portals, eval.PortalScorecard{
		Portal:        "newportal",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Recall: 0.50},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Recall: 0.70},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Recall: 0.90, Precision: 1.0},
	})

	diff, failures := eval.CompareBaseline(cur, base, 0.02)
	if len(failures) != 0 {
		t.Fatalf("new portal should not fail baseline diff: %v", failures)
	}
	if pd := diff.Portals["newportal"]; !pd.IsNew {
		t.Fatalf("expected newportal to be marked IsNew, got %+v", pd)
	}
}

func TestLoadScorecardReadsValidFileAndRejectsEmpty(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "valid.json")
	raw, err := json.Marshal(makeScorecard(0.80, 0.90, 1.00, 1.00))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(validPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	sc, err := eval.LoadScorecard(validPath)
	if err != nil || len(sc.Portals) != 1 {
		t.Fatalf("LoadScorecard(valid): sc=%+v err=%v", sc, err)
	}

	emptyPath := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(emptyPath, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := eval.LoadScorecard(emptyPath); err == nil {
		t.Fatalf("expected error for empty scorecard json")
	}
}
