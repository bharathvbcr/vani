package eval_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

func repeaterPayloadAndTruth() (eval.PortalPayload, eval.GroundTruthFile) {
	payload, truth := samplePayloadAndTruth()
	repObs := []eval.ObservedField{
		{Index: 8, Step: 1, Section: "Work-Experience", Entry: 1, Label: "Work Experience Job Title*", Name: "jobTitle", Kind: "text", Value: []string{"Senior Software Engineer"}, Filled: true, FillState: "confident"},
		{Index: 9, Step: 1, Section: "Work-Experience", Entry: 1, Label: "Work Experience Company*", Name: "companyName", Kind: "text", Value: []string{"Example Systems"}, Filled: true, FillState: "confident"},
		{Index: 10, Step: 1, Section: "Work-Experience", Entry: 1, Label: "Work Experience From*", Name: "", Kind: "date", Value: []string{"2021-03"}, Filled: true, FillState: "confident"},
		{Index: 11, Step: 1, Section: "Work-Experience", Entry: 2, Label: "Work Experience Job Title* (vani section 2)", Name: "jobTitle@2", Kind: "text", Value: []string{"Software Engineer"}, Filled: true, FillState: "confident"},
		{Index: 12, Step: 1, Section: "Work-Experience", Entry: 2, Label: "Work Experience Company* (vani section 2)", Name: "companyName@2", Kind: "text", Value: []string{"Sample Labs"}, Filled: true, FillState: "confident"},
		{Index: 13, Step: 1, Section: "Work-Experience", Entry: 2, Label: "Work Experience From* (vani section 2)", Name: "", Kind: "date", Value: []string{"2018-06"}, Filled: true, FillState: "confident"},
	}
	for i := range payload.Deterministic.Observed {
		payload.Deterministic.Observed[i].Step = 1
	}
	for i := range payload.Embedding.Observed {
		payload.Embedding.Observed[i].Step = 1
	}
	for i := range payload.Rework.Observed {
		payload.Rework.Observed[i].Step = 1
	}
	payload.Deterministic.Observed = append(payload.Deterministic.Observed, repObs...)
	payload.Embedding.Observed = append(payload.Embedding.Observed, repObs...)
	payload.Rework.Observed = append(payload.Rework.Observed, repObs...)
	payload.Deterministic.RepeaterPanels = map[string]int{"Work-Experience": 2}
	payload.Embedding.RepeaterPanels = map[string]int{"Work-Experience": 2}
	payload.Rework.RepeaterPanels = map[string]int{"Work-Experience": 2}

	for i := range truth.Fields {
		truth.Fields[i].Step = 1
	}
	truth.Fields = append(truth.Fields,
		eval.FieldLabel{Step: 1, Section: "Work-Experience", Entry: 1, MatchName: "jobTitle", MatchLabel: "Work Experience Job Title*", Category: eval.CategoryStandard, Expected: []string{"Senior Software Engineer"}, ExpectedStage: eval.StageDeterministic},
		eval.FieldLabel{Step: 1, Section: "Work-Experience", Entry: 1, MatchName: "companyName", MatchLabel: "Work Experience Company*", Category: eval.CategoryStandard, Expected: []string{"Example Systems"}, ExpectedStage: eval.StageDeterministic},
		eval.FieldLabel{Step: 1, Section: "Work-Experience", Entry: 1, MatchName: "startDate", MatchLabel: "Work Experience From*", Category: eval.CategoryStandard, Widget: "split-date", Expected: []string{"2021-03"}, ExpectedStage: eval.StageDeterministic},
		eval.FieldLabel{Step: 1, Section: "Work-Experience", Entry: 2, MatchName: "jobTitle", MatchLabel: "Work Experience Job Title*", Category: eval.CategoryStandard, Expected: []string{"Software Engineer"}, ExpectedStage: eval.StageDeterministic},
		eval.FieldLabel{Step: 1, Section: "Work-Experience", Entry: 2, MatchName: "companyName", MatchLabel: "Work Experience Company*", Category: eval.CategoryStandard, Expected: []string{"Sample Labs"}, ExpectedStage: eval.StageDeterministic},
		eval.FieldLabel{Step: 1, Section: "Work-Experience", Entry: 2, MatchName: "startDate", MatchLabel: "Work Experience From*", Category: eval.CategoryStandard, Widget: "split-date", Expected: []string{"2018-06"}, ExpectedStage: eval.StageDeterministic},
	)
	return payload, truth
}

func repeaterReworkAsk(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
	return `{"fields":[
		{"id":"a0","action":"keep","reason":"already filled"},
		{"id":"a1","action":"keep","reason":"already filled"},
		{"id":"a2","action":"keep","reason":"already filled"},
		{"id":"a3","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"matches saved start date"},
		{"id":"a4","action":"set","from":["work authorization"],"basis":"bank","confidence":"high","reason":"fill from withheld work authorization"}
	]}`, nil
}

func TestRepeaterOrdinalMatchingAndMetricsAggregation(t *testing.T) {
	payload, truth := repeaterPayloadAndTruth()
	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), repeaterReworkAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal: %v", err)
	}
	for _, st := range []eval.StageMetrics{ps.Deterministic, ps.Embedding, ps.Rework} {
		if st.RepeaterEntriesExpected != 2 || st.RepeaterEntriesExpanded != 2 {
			t.Errorf("stage=%s expected 2/2 repeater entries, got %d/%d", st.Stage, st.RepeaterEntriesExpanded, st.RepeaterEntriesExpected)
		}
		if st.RepeaterFillable != 6 || st.RepeaterCorrect != 6 || st.RepeaterAccuracy != 1.0 {
			t.Errorf("stage=%s expected 6/6 (1.0) repeater accuracy, got %d/%d (%.4f)", st.Stage, st.RepeaterCorrect, st.RepeaterFillable, st.RepeaterAccuracy)
		}
	}

	other := eval.PortalScorecard{
		Portal:        "greenhouse",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Fillable: 4, Filled: 4, Correct: 4, Precision: 1, Recall: 1, StageFillable: 4, StageCorrect: 4, StageRecall: 1},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Fillable: 4, Filled: 4, Correct: 4, Precision: 1, Recall: 1, StageFillable: 1, StageCorrect: 1, StageRecall: 1},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Fillable: 4, Filled: 4, Correct: 4, Precision: 1, Recall: 1, StageFillable: 1, StageCorrect: 1, StageRecall: 1, HeldOutFillable: 1, HeldOutCorrect: 1, HeldOutRecall: 1},
	}
	portals := []eval.PortalScorecard{ps, other}
	agg := eval.Aggregate(portals)
	if agg.Rework.RepeaterEntriesExpected != 2 || agg.Rework.RepeaterEntriesExpanded != 2 || agg.Rework.RepeaterFillable != 6 || agg.Rework.RepeaterCorrect != 6 || agg.Rework.RepeaterAccuracy != 1.0 {
		t.Fatalf("unexpected aggregate repeater metrics: %+v", agg.Rework)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: portals, Aggregate: agg}
	if gate := eval.EvaluateGate(sc, eval.DefaultGateConfig()); !gate.Passed {
		t.Fatalf("expected gate to pass with 2/2 expanded and 6/6 correct repeater fields, got: %v", gate.Failures)
	}
}

func TestGateFailsOnRepeaterExpansionMiss(t *testing.T) {
	payload, truth := repeaterPayloadAndTruth()
	// Simulate entry 2 failing to expand: only 1 panel exists in Work-Experience.
	payload.Deterministic.Observed = payload.Deterministic.Observed[:11]
	payload.Embedding.Observed = payload.Embedding.Observed[:11]
	payload.Rework.Observed = payload.Rework.Observed[:11]
	payload.Deterministic.RepeaterPanels = map[string]int{"Work-Experience": 1}
	payload.Embedding.RepeaterPanels = map[string]int{"Work-Experience": 1}
	payload.Rework.RepeaterPanels = map[string]int{"Work-Experience": 1}

	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), repeaterReworkAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal: %v", err)
	}
	if ps.Rework.RepeaterEntriesExpected != 2 || ps.Rework.RepeaterEntriesExpanded != 1 {
		t.Fatalf("expected 1/2 expanded repeater entries, got %d/%d", ps.Rework.RepeaterEntriesExpanded, ps.Rework.RepeaterEntriesExpected)
	}
	if ps.Rework.RepeaterFillable != 6 || ps.Rework.RepeaterCorrect != 3 || ps.Rework.RepeaterAccuracy != 0.5 {
		t.Fatalf("expected 3/6 (0.5) repeater accuracy, got %d/%d (%.4f)", ps.Rework.RepeaterCorrect, ps.Rework.RepeaterFillable, ps.Rework.RepeaterAccuracy)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("expected gate to fail when entry 2 failed to expand")
	}
	joined := strings.Join(gate.Failures, "\n")
	for _, want := range []string{
		"invariant=repeater_expansion: expanded 1/2 repeater panel(s)",
		"kind=repeater_expansion_miss",
		"section=Work-Experience entry=2 field=jobTitle",
		"repeater_accuracy=0.5000 < min_repeater_accuracy=0.9000",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("gate failures missing %q:\n%s", want, joined)
		}
	}
}

func TestGateFailsWhenEntry1DataFilledIntoEntry2(t *testing.T) {
	payload, truth := repeaterPayloadAndTruth()
	// Multi-entry scoping regression: entry 2 receives entry 1's job title and start date.
	payload.Rework.Observed[11].Value = []string{"Senior Software Engineer"}
	payload.Rework.Observed[13].Value = []string{"2021-03"}

	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), repeaterReworkAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal: %v", err)
	}
	if ps.Rework.RepeaterCorrect != 4 || ps.Rework.RepeaterFillable != 6 {
		t.Fatalf("expected 4/6 repeater correct, got %d/%d", ps.Rework.RepeaterCorrect, ps.Rework.RepeaterFillable)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("expected gate to fail when entry 1 data is filled into entry 2")
	}
	joined := strings.Join(gate.Failures, "\n")
	for _, want := range []string{
		"step=1 section=Work-Experience entry=2 field=jobTitle",
		"step=1 section=Work-Experience entry=2 field=startDate",
		"kind=wrong_fill",
		"repeater_accuracy=0.6667 < min_repeater_accuracy=0.9000",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("gate failures missing %q:\n%s", want, joined)
		}
	}
}
