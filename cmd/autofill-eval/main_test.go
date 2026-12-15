package main

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

func TestRenderMarkdownIncludesBaselineDelta(t *testing.T) {
	base := eval.Scorecard{
		Version: 1,
		Mode:    eval.ModeReplay,
		Portals: []eval.PortalScorecard{
			{
				Portal:        "workday",
				Deterministic: eval.StageMetrics{Precision: 1, Recall: 0.75, F1: 0.86},
				Embedding:     eval.StageMetrics{Precision: 1, Recall: 0.94, F1: 0.97},
				Rework:        eval.StageMetrics{Precision: 1, Recall: 1.00, F1: 1.00, HeldOutRecall: 1.00},
			},
		},
		Aggregate: eval.AggregateScorecard{
			Deterministic: eval.StageMetrics{Precision: 1, Recall: 0.75, F1: 0.86},
			Embedding:     eval.StageMetrics{Precision: 1, Recall: 0.94, F1: 0.97},
			Rework:        eval.StageMetrics{Precision: 1, Recall: 1.00, F1: 1.00, HeldOutRecall: 1.00},
		},
	}
	cur := base
	cur.Mode = eval.ModeLive
	cur.Gate = eval.GateResult{Passed: true}
	diff := eval.DiffScorecards(base, cur)
	cur.BaselineDiff = &diff

	md := renderMarkdown(cur)
	for _, want := range []string{
		"## Vani Autofill Evaluation Scorecard (mode: `live`)",
		"### Baseline Delta (baseline: `replay` -> current: `live`)",
		"| workday | compared | +0.00 / +0 | +0.00 / +0 | +0.00 / +0.00 / +0 | +0.00 |",
		"**Gate:** PASS",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("expected markdown to contain %q, got:\n%s", want, md)
		}
	}
}

func TestRunRejectsLiveReworkInReplayMode(t *testing.T) {
	err := run([]string{"--mode", "replay", "--live-rework"})
	if err == nil || !strings.Contains(err.Error(), "--live-rework requires --mode live") {
		t.Fatalf("expected --live-rework mode error, got %v", err)
	}
}
