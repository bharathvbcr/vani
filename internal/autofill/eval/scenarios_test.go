package eval_test

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

func TestWidgetBreakdownPerKindAndMerge(t *testing.T) {
	observed := []eval.ObservedField{
		{Index: 0, Name: "jobTitle", Label: "Work Experience Job Title*", Kind: "text", Value: []string{"Senior Software Engineer"}, Filled: true},
		{Index: 1, Name: "companyName", Label: "Work Experience Company*", Kind: "text", Value: []string{"Example Systems"}, Filled: true},
		{Index: 2, Name: "", Label: "Work Experience From*", Kind: "date", Value: []string{"2021-03"}, Filled: true},
		{Index: 3, Name: "country", Label: "Country", Kind: "select", Value: []string{"Canada"}, Filled: true},
	}
	truth := eval.GroundTruthFile{
		Version: 1,
		Portal:  "workday",
		Fields: []eval.FieldLabel{
			{MatchName: "jobTitle", MatchLabel: "Work Experience Job Title*", Category: eval.CategoryStandard, Widget: "repeater", Expected: []string{"Senior Software Engineer"}, ExpectedStage: eval.StageDeterministic},
			{MatchName: "companyName", MatchLabel: "Work Experience Company*", Category: eval.CategoryStandard, Widget: "repeater", Expected: []string{"Example Systems"}, ExpectedStage: eval.StageDeterministic},
			{MatchName: "", MatchLabel: "Work Experience From*", Category: eval.CategoryStandard, Widget: "split-date", Expected: []string{"2021-03"}, ExpectedStage: eval.StageDeterministic},
			{MatchName: "country", MatchLabel: "Country", Category: eval.CategoryPersonal, Widget: "listbox", Expected: []string{"United States"}, ExpectedStage: eval.StageDeterministic},
		},
	}

	m, _ := eval.ScoreStage("workday", eval.StageDeterministic, observed, truth)
	if got := m.WidgetBreakdown["repeater"]; got.Fillable != 2 || got.Correct != 2 || got.Accuracy != 1.0 {
		t.Fatalf("repeater breakdown = %+v, want {2 2 1}", got)
	}
	if got := m.WidgetBreakdown["split-date"]; got.Fillable != 1 || got.Correct != 1 || got.Accuracy != 1.0 {
		t.Fatalf("split-date breakdown = %+v, want {1 1 1}", got)
	}
	if got := m.WidgetBreakdown["listbox"]; got.Fillable != 1 || got.Correct != 0 || got.Accuracy != 0 {
		t.Fatalf("listbox breakdown = %+v, want {1 0 0}", got)
	}

	merged := eval.MergeWidgetBreakdowns(m.WidgetBreakdown, map[string]eval.WidgetMetrics{
		"combobox": {Fillable: 1, Correct: 1, Accuracy: 1.0},
		"listbox":  {Fillable: 1, Correct: 1, Accuracy: 1.0},
	})
	if got := merged["listbox"]; got.Fillable != 2 || got.Correct != 1 || got.Accuracy != 0.5 {
		t.Fatalf("merged listbox = %+v, want {2 1 0.5}", got)
	}
	if got := merged["combobox"]; got.Fillable != 1 || got.Correct != 1 || got.Accuracy != 1.0 {
		t.Fatalf("merged combobox = %+v, want {1 1 1}", got)
	}
}

func TestEvaluateGateScenarioInvariants(t *testing.T) {
	basePortal := eval.PortalScorecard{
		Portal:        "workday",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Fillable: 2, Filled: 2, Correct: 2, Precision: 1, Recall: 1},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Fillable: 2, Filled: 2, Correct: 2, Precision: 1, Recall: 1, StageFillable: 1, StageCorrect: 1, StageRecall: 1},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Fillable: 2, Filled: 2, Correct: 2, Precision: 1, Recall: 1, StageFillable: 1, StageCorrect: 1, StageRecall: 1, HeldOutFillable: 1, HeldOutCorrect: 1, HeldOutRecall: 1, FileUploadFillable: 1, FileUploadCorrect: 1, FileUploadRecall: 1, ComplexWidgetFillable: 1, ComplexWidgetCorrect: 1, ComplexWidgetAccuracy: 1},
	}

	cfg := eval.DefaultGateConfig()
	cfg.RequireScenarios = true

	// 1. Missing required scenarios fails the gate.
	scMissing := eval.Scorecard{
		Version:   1,
		Mode:      eval.ModeReplay,
		Portals:   []eval.PortalScorecard{basePortal},
		Aggregate: eval.Aggregate([]eval.PortalScorecard{basePortal}),
	}
	gate := eval.EvaluateGate(scMissing, cfg)
	if gate.Passed || !strings.Contains(strings.Join(gate.Failures, "\n"), "scenarios required") {
		t.Fatalf("expected missing scenario failure, got %+v", gate)
	}

	// 2. Scenario auto-submit fails the gate even if Passed was mistakenly true.
	scSubmit := scMissing
	scSubmit.Scenarios = &eval.ScenarioReport{
		Version: 1,
		Total:   1,
		Passed:  1,
		Scenarios: []eval.ScenarioResult{
			{ID: "signin-multistep", Host: "apply.acme-careers.invalid", Passed: true, SubmitAttempted: true},
		},
	}
	gate = eval.EvaluateGate(scSubmit, cfg)
	if gate.Passed || !strings.Contains(strings.Join(gate.Failures, "\n"), "invariant=no_auto_submit") {
		t.Fatalf("expected no_auto_submit scenario failure, got %+v", gate)
	}

	// 3. All scenarios passing with submit_attempted=false passes the gate.
	scPass := scMissing
	scPass.Scenarios = &eval.ScenarioReport{
		Version:   1,
		Total:     1,
		Passed:    1,
		AllPassed: true,
		Scenarios: []eval.ScenarioResult{
			{ID: "shadow-dom", Host: "shadow.acme-careers.invalid", Passed: true, SubmitAttempted: false},
		},
	}
	gate = eval.EvaluateGate(scPass, cfg)
	if !gate.Passed {
		t.Fatalf("expected gate to pass, got failures: %v", gate.Failures)
	}
}
