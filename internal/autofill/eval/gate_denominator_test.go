package eval_test

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

// A recall floor that has nothing to measure must not read as met: a portal
// whose labels no longer leave a single fillable field (every label missing or
// abstain), or a corpus with no held-out field, is a check that could not run.
func TestGateFloorsFailWhenTheyHaveNothingToMeasure(t *testing.T) {
	healthy := eval.PortalScorecard{
		Portal:        "greenhouse",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Fillable: 10, Filled: 10, Correct: 10, Precision: 1, Recall: 1},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Fillable: 10, Filled: 10, Correct: 10, Precision: 1, Recall: 1},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Fillable: 10, Filled: 10, Correct: 10, Precision: 1, Recall: 1},
	}
	empty := eval.PortalScorecard{
		Portal:        "taleo",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Precision: 1},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Precision: 1},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Precision: 1, AbstainTotal: 3},
	}
	portals := []eval.PortalScorecard{healthy, empty}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: portals, Aggregate: eval.Aggregate(portals)}
	cfg := eval.DefaultGateConfig()
	gate := eval.EvaluateGate(sc, cfg)
	if gate.Passed {
		t.Fatalf("gate passed with a portal that has no fillable field and no held-out field anywhere")
	}
	joined := strings.Join(gate.Failures, "\n")
	for _, want := range []string{"portal=taleo", "min_portal_det_recall", "held_out"} {
		if !strings.Contains(joined, want) {
			t.Errorf("failures do not mention %q:\n%s", want, joined)
		}
	}

	// Turning the floors off (0) still turns the checks off.
	cfg.MinPortalDeterministicRecall, cfg.MinPortalRecall, cfg.MinPortalEmbeddingRecall, cfg.MinPortalHeldOutRecall, cfg.MinHeldOutRecall = 0, 0, 0, 0, 0
	cfg.MinFileAttachRecall, cfg.MinComplexWidgetAccuracy, cfg.MinRepeaterAccuracy = 0, 0, 0
	if g := eval.EvaluateGate(sc, cfg); !g.Passed {
		t.Fatalf("floors set to 0 still failed: %v", g.Failures)
	}
}

// A portal with zero embedding, rework, or held-out labels must fail positive per-portal
// floors even when Stage 1 deterministic recall is 100%.
func TestPerPortalZeroDenominatorFailsEmbeddingReworkAndHeldOutFloors(t *testing.T) {
	detOnly := eval.PortalScorecard{
		Portal:        "lever",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Fillable: 10, Filled: 10, Correct: 10, Precision: 1, Recall: 1, StageFillable: 10, StageCorrect: 10, StageRecall: 1},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Fillable: 10, Filled: 10, Correct: 10, Precision: 1, Recall: 1},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Fillable: 10, Filled: 10, Correct: 10, Precision: 1, Recall: 1},
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{detOnly}, Aggregate: eval.Aggregate([]eval.PortalScorecard{detOnly})}
	cfg := eval.DefaultGateConfig()
	cfg.MinHeldOutRecall = 0 // isolate per-portal zero-denominator failures
	gate := eval.EvaluateGate(sc, cfg)
	if gate.Passed {
		t.Fatalf("gate passed for portal with zero embedding, rework, and held-out labels")
	}
	joined := strings.Join(gate.Failures, "\n")
	for _, want := range []string{
		"portal=lever stage=embedding has no stage-specific labelled field: min_portal_emb_recall=0.6000 cannot be checked",
		"portal=lever stage=rework has no stage-specific labelled field: min_portal_recall=0.8500 cannot be checked",
		"portal=lever stage=rework has no held-out labelled field: min_portal_held_out_recall=0.8500 cannot be checked",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("failures do not mention %q:\n%s", want, joined)
		}
	}
}

// The Stage 1 and Stage 2 floors are checks like the others: with every final-stage
// floor turned off and no fillable field anywhere, a positive deterministic or
// embedding floor has nothing to measure and must fail, not pass.
func TestStageFloorsFailWhenTheyHaveNothingToMeasure(t *testing.T) {
	empty := eval.PortalScorecard{
		Portal:        "taleo",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Precision: 1, AbstainTotal: 1},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Precision: 1, AbstainTotal: 1},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Precision: 1, AbstainTotal: 1},
	}
	portals := []eval.PortalScorecard{empty}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: portals, Aggregate: eval.Aggregate(portals)}
	cfg := eval.DefaultGateConfig()
	cfg.MinRecall, cfg.MinPortalDeterministicRecall, cfg.MinPortalRecall, cfg.MinPortalEmbeddingRecall, cfg.MinPortalHeldOutRecall, cfg.MinHeldOutRecall = 0, 0, 0, 0, 0, 0
	cfg.MinFileAttachRecall, cfg.MinComplexWidgetAccuracy, cfg.MinRepeaterAccuracy = 0, 0, 0
	cfg.MinDeterministicRecall, cfg.MinEmbeddingRecall = 0.4, 0.6
	gate := eval.EvaluateGate(sc, cfg)
	if gate.Passed {
		t.Fatalf("gate passed with positive stage floors and no fillable field to measure them on")
	}
	joined := strings.Join(gate.Failures, "\n")
	for _, want := range []string{"stage=deterministic", "min_det_recall=0.4000 cannot be checked", "stage=embedding", "min_emb_recall=0.6000 cannot be checked"} {
		if !strings.Contains(joined, want) {
			t.Errorf("failures do not mention %q:\n%s", want, joined)
		}
	}

	// Zero still disables each stage floor.
	cfg.MinDeterministicRecall, cfg.MinEmbeddingRecall = 0, 0
	if g := eval.EvaluateGate(sc, cfg); !g.Passed {
		t.Fatalf("stage floors set to 0 still failed: %v", g.Failures)
	}
}

func TestSliceFloorsFailWhenTheyHaveNothingToMeasure(t *testing.T) {
	noSlices := eval.PortalScorecard{
		Portal:        "greenhouse",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Fillable: 5, Filled: 5, Correct: 5, Precision: 1, Recall: 1, StageFillable: 5, StageCorrect: 5, StageRecall: 1},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Fillable: 5, Filled: 5, Correct: 5, Precision: 1, Recall: 1, StageFillable: 1, StageCorrect: 1, StageRecall: 1},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Fillable: 5, Filled: 5, Correct: 5, Precision: 1, Recall: 1, StageFillable: 1, StageCorrect: 1, StageRecall: 1, HeldOutFillable: 1, HeldOutCorrect: 1, HeldOutRecall: 1},
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{noSlices}, Aggregate: eval.Aggregate([]eval.PortalScorecard{noSlices})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("gate passed with zero file_upload and complex_widget denominators")
	}
	joined := strings.Join(gate.Failures, "\n")
	for _, want := range []string{
		"has no file_upload labelled field: min_file_attach_recall=0.9000 cannot be checked",
		"has no complex_widget labelled field: min_complex_widget_accuracy=0.8500 cannot be checked",
		"has no repeater labelled field: min_repeater_accuracy=0.9000 cannot be checked",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("failures do not mention %q:\n%s", want, joined)
		}
	}
}
