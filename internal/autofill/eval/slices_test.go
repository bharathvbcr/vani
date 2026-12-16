package eval_test

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

func TestSliceMetricsAndGatesCatchUploadDropzoneAndWidgetRegressions(t *testing.T) {
	truth := eval.GroundTruthFile{
		Version: 1,
		Portal:  "ashby",
		Fields: []eval.FieldLabel{
			{MatchName: "ashby-autofill", MatchLabel: "Autofill from resume", Category: eval.CategoryAbstain, Abstain: true, ExpectedStage: "abstain", WidgetSlice: "file_upload", ParserDropzone: true},
			{MatchName: "_systemfield_resume", MatchLabel: "Resume", Category: eval.CategoryStandard, Expected: []string{"Alex_Sample_Resume.pdf"}, ExpectedStage: eval.StageDeterministic, WidgetSlice: "file_upload"},
			{MatchName: "currentlyWorkHere", MatchLabel: "I currently work here", Category: eval.CategoryStandard, Expected: []string{"yes"}, ExpectedStage: eval.StageDeterministic, WidgetSlice: "checkbox"},
			{MatchName: "startDate", MatchLabel: "Work Experience From", Category: eval.CategoryStandard, Expected: []string{"2021-04"}, ExpectedStage: eval.StageDeterministic, WidgetSlice: "split_date"},
			{MatchName: "skills", MatchLabel: "Type to Add Skills", Category: eval.CategoryStandard, Expected: []string{"Go", "TypeScript"}, ExpectedStage: eval.StageDeterministic, WidgetSlice: "multiselect"},
		},
	}

	passingObs := []eval.ObservedField{
		{Index: 0, Name: "ashby-autofill", Label: "Autofill from resume", Kind: "file", Value: nil, Filled: false},
		{Index: 1, Name: "_systemfield_resume", Label: "Resume", Kind: "file", Value: []string{"Alex_Sample_Resume.pdf"}, Filled: true},
		{Index: 2, Name: "currentlyWorkHere", Label: "I currently work here", Kind: "checkbox", Value: []string{"yes"}, Filled: true},
		{Index: 3, Name: "startDate", Label: "Work Experience From", Kind: "date", Widget: "split-date", Value: []string{"2021-04"}, Filled: true},
		{Index: 4, Name: "skills", Label: "Type to Add Skills", Kind: "select", Widget: "combobox", Multi: true, Value: []string{"Go", "TypeScript"}, Filled: true},
	}

	m, diags := eval.ScoreStage("ashby", eval.StageRework, passingObs, truth)
	if len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics for passing slice observations, got %+v", diags)
	}
	if m.FileUploadFillable != 1 || m.FileUploadCorrect != 1 || m.FileUploadRecall != 1.0 {
		t.Fatalf("unexpected file upload metrics: %+v", m)
	}
	if m.ParserDropzoneTotal != 1 || m.ParserDropzoneFilled != 0 {
		t.Fatalf("unexpected parser dropzone metrics: %+v", m)
	}
	if m.ComplexWidgetFillable != 3 || m.ComplexWidgetCorrect != 3 || m.ComplexWidgetAccuracy != 1.0 {
		t.Fatalf("unexpected complex widget metrics: %+v", m)
	}

	// 1. Regression: parser dropzone receives a file -> must fail gate with parser_dropzone_attach.
	dropzoneObs := append([]eval.ObservedField(nil), passingObs...)
	dropzoneObs[0].Value = []string{"Alex_Sample_Resume.pdf"}
	dropzoneObs[0].Filled = true
	dm, ddiags := eval.ScoreStage("ashby", eval.StageRework, dropzoneObs, truth)
	if dm.ParserDropzoneFilled != 1 {
		t.Fatalf("expected ParserDropzoneFilled=1, got %d", dm.ParserDropzoneFilled)
	}
	scDrop := eval.Scorecard{
		Version: 1,
		Mode:    eval.ModeReplay,
		Portals: []eval.PortalScorecard{{Portal: "ashby", Deterministic: dm, Embedding: dm, Rework: dm, Diagnostics: ddiags}},
	}
	scDrop.Aggregate = eval.Aggregate(scDrop.Portals)
	cfg := eval.DefaultGateConfig()
	cfg.MinPortalRecall, cfg.MinPortalEmbeddingRecall, cfg.MinPortalHeldOutRecall, cfg.MinHeldOutRecall = 0, 0, 0, 0
	gDrop := eval.EvaluateGate(scDrop, cfg)
	if gDrop.Passed {
		t.Fatalf("expected gate to fail when ashby-autofill receives a file")
	}
	if !strings.Contains(strings.Join(gDrop.Failures, "\n"), "parser_dropzone_attach") {
		t.Fatalf("expected parser_dropzone_attach in gate failures, got:\n%s", strings.Join(gDrop.Failures, "\n"))
	}

	// 2. Regression: resume upload left empty -> fails file_upload_recall gate.
	missedFileObs := append([]eval.ObservedField(nil), passingObs...)
	missedFileObs[1].Value = nil
	missedFileObs[1].Filled = false
	fm, _ := eval.ScoreStage("ashby", eval.StageRework, missedFileObs, truth)
	if fm.FileUploadRecall != 0 {
		t.Fatalf("expected FileUploadRecall=0, got %v", fm.FileUploadRecall)
	}
	scFile := eval.Scorecard{
		Version: 1,
		Mode:    eval.ModeReplay,
		Portals: []eval.PortalScorecard{{Portal: "ashby", Deterministic: fm, Embedding: fm, Rework: fm}},
	}
	scFile.Aggregate = eval.Aggregate(scFile.Portals)
	gFile := eval.EvaluateGate(scFile, cfg)
	if gFile.Passed || !strings.Contains(strings.Join(gFile.Failures, "\n"), "file_upload_recall") {
		t.Fatalf("expected file_upload_recall gate failure, got passed=%v failures=%v", gFile.Passed, gFile.Failures)
	}

	// 3. Regression: complex widget (split_date) left empty -> fails complex_widget_accuracy gate.
	missedWidgetObs := append([]eval.ObservedField(nil), passingObs...)
	missedWidgetObs[3].Value = nil
	missedWidgetObs[3].Filled = false
	wm, _ := eval.ScoreStage("ashby", eval.StageRework, missedWidgetObs, truth)
	if wm.ComplexWidgetAccuracy >= 0.85 {
		t.Fatalf("expected ComplexWidgetAccuracy < 0.85, got %v", wm.ComplexWidgetAccuracy)
	}
	scWidget := eval.Scorecard{
		Version: 1,
		Mode:    eval.ModeReplay,
		Portals: []eval.PortalScorecard{{Portal: "ashby", Deterministic: wm, Embedding: wm, Rework: wm}},
	}
	scWidget.Aggregate = eval.Aggregate(scWidget.Portals)
	gWidget := eval.EvaluateGate(scWidget, cfg)
	if gWidget.Passed || !strings.Contains(strings.Join(gWidget.Failures, "\n"), "complex_widget_accuracy") {
		t.Fatalf("expected complex_widget_accuracy gate failure, got passed=%v failures=%v", gWidget.Passed, gWidget.Failures)
	}

	// 4. RequireSliceCoverage catches zero denominators when enabled (as in cmd/autofill-eval).
	emptySlice := eval.StageMetrics{Stage: eval.StageRework, Fillable: 5, Filled: 5, Correct: 5, Precision: 1, Recall: 1}
	scEmpty := eval.Scorecard{
		Version: 1,
		Mode:    eval.ModeReplay,
		Portals: []eval.PortalScorecard{{Portal: "ashby", Deterministic: emptySlice, Embedding: emptySlice, Rework: emptySlice}},
	}
	scEmpty.Aggregate = eval.Aggregate(scEmpty.Portals)
	cfg.RequireSliceCoverage = true
	gEmpty := eval.EvaluateGate(scEmpty, cfg)
	joined := strings.Join(gEmpty.Failures, "\n")
	if gEmpty.Passed || !strings.Contains(joined, "file_upload") || !strings.Contains(joined, "complex_widget") || !strings.Contains(joined, "parser_dropzone") {
		t.Fatalf("expected RequireSliceCoverage failures for all 3 slices, got:\n%s", joined)
	}
}
