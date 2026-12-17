package eval_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

func samplePersona() eval.PersonaBankFile {
	return eval.PersonaBankFile{
		Version: 1,
		PersonalValues: []string{
			"Alex",
			"Sample",
			"alex.sample@example.invalid",
			"555-0199",
			"Sampleville",
		},
	}
}

func samplePayloadAndTruth() (eval.PortalPayload, eval.GroundTruthFile) {
	localBank := map[string][]string{
		"first name":                   {"Alex"},
		"email":                        {"alex.sample@example.invalid"},
		"primary programming language": {"Go"},
		"earliest start date":          {"Two weeks"},
		"work authorization":           {"Yes"},
	}

	req := &autofill.Request{
		V: 1,
		Job: autofill.Job{
			Company:     "Acme",
			Title:       "Staff Software Engineer",
			Description: "Build reliable systems.",
			URL:         "https://wd5.myworkdayjobs.com/apply",
		},
		Fields: []autofill.Field{
			{ID: "a0", Label: "First Name", Kind: "text", ValueWithheld: true, Fill: autofill.Fill{State: autofill.StateConfident, Via: "autocomplete", Key: "first name"}},
			{ID: "a1", Label: "Email Address", Kind: "email", ValueWithheld: true, Fill: autofill.Fill{State: autofill.StateConfident, Via: "autocomplete", Key: "email"}},
			{ID: "a2", Label: "Which programming language do you primarily build systems in?", Kind: "text", Value: []string{"Go"}, Fill: autofill.Fill{State: autofill.StateReview, Via: "label", Key: "primary programming language"}},
			{ID: "a3", Label: "How soon could you join our team?", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone, Reason: "no_match"}},
			{ID: "a4", Label: "Are you legally authorized to work in the United States?", Kind: "select", Options: []string{"Yes", "No"}, Fill: autofill.Fill{State: autofill.StateNone, Reason: "no_match"}},
		},
		Bank: []autofill.Answer{
			{Key: "first name", Labels: []string{"First Name"}, Kind: "text", ValueWithheld: true},
			{Key: "email", Labels: []string{"Email"}, Kind: "email", ValueWithheld: true},
			{Key: "primary programming language", Labels: []string{"Primary programming language"}, Kind: "text", Value: []string{"Go"}},
			{Key: "earliest start date", Labels: []string{"Earliest start date"}, Kind: "text", Value: []string{"Two weeks"}},
			{Key: "work authorization", Labels: []string{"Work authorization"}, Kind: "select", ValueWithheld: true},
		},
	}

	detObs := []eval.ObservedField{
		{Index: 0, WireID: "a0", Label: "First Name", Name: "firstName", Kind: "text", Value: []string{"Alex"}, Filled: true, FillState: "confident"},
		{Index: 1, WireID: "a1", Label: "Email Address", Name: "email", Kind: "email", Value: []string{"alex.sample@example.invalid"}, Filled: true, FillState: "confident"},
		{Index: 2, WireID: "a2", Label: "Which programming language do you primarily build systems in?", Name: "primaryLanguage", Kind: "text", Value: nil, Filled: false, FillState: "none"},
		{Index: 3, WireID: "a3", Label: "How soon could you join our team?", Name: "startAvailability", Kind: "text", Value: nil, Filled: false, FillState: "none"},
		{Index: 4, WireID: "a4", Label: "Are you legally authorized to work in the United States?", Name: "workAuth", Kind: "select", Options: []string{"Yes", "No"}, Value: nil, Filled: false, FillState: "none"},
		{Index: 5, Label: "Why do you want to work at Acme?", Name: "whyAcme", Kind: "textarea", Value: nil, Filled: false, FillState: "none"},
		{Index: 6, Label: "Resume / CV", Name: "resume", Kind: "file", Value: []string{"Alex_Sample_Resume.pdf"}, Filled: true, FillState: "confident"},
		{Index: 7, Label: "Autofill with Resume", Name: "resumeDropzone", Kind: "file", Value: nil, Filled: false, FillState: "none"},
	}

	embObs := make([]eval.ObservedField, len(detObs))
	copy(embObs, detObs)
	embObs[2].Value = []string{"Go"}
	embObs[2].Filled = true
	embObs[2].FillState = "review"

	rewObs := make([]eval.ObservedField, len(embObs))
	copy(rewObs, embObs)
	rewObs[3].Value = []string{"Two weeks"}
	rewObs[3].Filled = true
	rewObs[3].FillState = "review"
	rewObs[4].Value = []string{"Yes"}
	rewObs[4].Filled = true
	rewObs[4].FillState = "review"

	payload := eval.PortalPayload{
		Version: 1,
		Portal:  "workday",
		Fixture: "workday-acme-2026-12.html",
		Host:    "wd5.myworkdayjobs.com",
		URL:     "https://wd5.myworkdayjobs.com/apply",
		Mode:    eval.ModeReplay,
		Deterministic: eval.StageOutput{
			Stage:     eval.StageDeterministic,
			Observed:  detObs,
			Request:   req,
			LocalBank: localBank,
		},
		Embedding: eval.StageOutput{
			Stage:     eval.StageEmbedding,
			Observed:  embObs,
			Request:   req,
			LocalBank: localBank,
		},
		Rework: eval.StageOutput{
			Stage:     eval.StageRework,
			Observed:  rewObs,
			LocalBank: localBank,
		},
	}

	truth := eval.GroundTruthFile{
		Version: 1,
		Portal:  "workday",
		Fixture: "workday-acme-2026-12.html",
		Host:    "wd5.myworkdayjobs.com",
		Fields: []eval.FieldLabel{
			{MatchName: "firstName", MatchLabel: "First Name", Category: eval.CategoryPersonal, Expected: []string{"Alex"}, Personal: true, ExpectedStage: eval.StageDeterministic},
			{MatchName: "email", MatchLabel: "Email Address", Category: eval.CategoryPersonal, Expected: []string{"alex.sample@example.invalid"}, Personal: true, ExpectedStage: eval.StageDeterministic},
			{MatchName: "primaryLanguage", MatchLabel: "Which programming language do you primarily build systems in?", Category: eval.CategoryStandard, Expected: []string{"Go"}, HeldOut: true, ExpectedStage: eval.StageEmbedding},
			{MatchName: "startAvailability", MatchLabel: "How soon could you join our team?", Category: eval.CategoryStandard, Expected: []string{"Two weeks"}, HeldOut: true, ExpectedStage: eval.StageRework},
			{MatchName: "workAuth", MatchLabel: "Are you legally authorized to work in the United States?", Category: eval.CategoryWorkAuthorization, Widget: "combobox", Expected: []string{"Yes"}, Personal: true, HeldOut: true, ExpectedStage: eval.StageRework},
			{MatchName: "whyAcme", MatchLabel: "Why do you want to work at Acme?", Category: eval.CategoryAbstain, Abstain: true, ExpectedStage: "abstain"},
			{MatchName: "resume", MatchLabel: "Resume / CV", Category: eval.CategoryFileUpload, Expected: []string{"Alex_Sample_Resume.pdf"}, ExpectedStage: eval.StageDeterministic},
			{MatchName: "resumeDropzone", MatchLabel: "Autofill with Resume", Category: eval.CategoryParserDropzone, Abstain: true, ExpectedStage: "abstain"},
		},
	}
	return payload, truth
}

func TestEvaluatePortalStageAttributionAndPersonalIsolation(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	persona := samplePersona()

	ask := func(_ context.Context, _, user string, _ json.RawMessage) (string, error) {
		for _, pv := range persona.PersonalValues {
			if strings.Contains(strings.ToLower(user), strings.ToLower(pv)) {
				t.Errorf("personal value %q leaked into LLM prompt", pv)
			}
		}
		return `{"fields":[
			{"id":"a0","action":"keep","reason":"already filled"},
			{"id":"a1","action":"keep","reason":"already filled"},
			{"id":"a2","action":"keep","reason":"already filled"},
			{"id":"a3","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"matches saved start date"},
			{"id":"a4","action":"set","from":["work authorization"],"basis":"bank","confidence":"high","reason":"fill from withheld work authorization"}
		]}`, nil
	}

	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, persona, ask)
	if err != nil {
		t.Fatalf("EvaluatePortal failed: %v", err)
	}
	if ps.Deterministic.Correct != 3 || ps.Embedding.Correct != 4 || ps.Rework.Correct != 6 {
		t.Fatalf("unexpected stage progression: det=%d emb=%d rew=%d", ps.Deterministic.Correct, ps.Embedding.Correct, ps.Rework.Correct)
	}
	if ps.Rework.FileUploadRecall != 1.0 || ps.Rework.ParserDropzoneAbstainPrecision != 1.0 || ps.Rework.ComplexWidgetAccuracy != 1.0 {
		t.Fatalf("unexpected slice metrics: files=%.2f dropzone=%.2f widget=%.2f", ps.Rework.FileUploadRecall, ps.Rework.ParserDropzoneAbstainPrecision, ps.Rework.ComplexWidgetAccuracy)
	}
	if ps.Attribution.EmbeddingRecallLift <= 0 || ps.Attribution.ReworkRecallLift <= 0 {
		t.Fatalf("expected positive recall lift from embedding and rework, got %+v", ps.Attribution)
	}
	if ps.Rework.PersonalLeaks != 0 {
		t.Fatalf("expected 0 personal leaks, got %d", ps.Rework.PersonalLeaks)
	}
	if ps.Rework.WithheldCount < ps.Rework.PersonalBankCount || ps.Rework.PersonalBankCount != 3 {
		t.Fatalf("expected Result.Withheld (%d) >= personal_bank_count (%d == 3)", ps.Rework.WithheldCount, ps.Rework.PersonalBankCount)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if !gate.Passed {
		t.Fatalf("expected gate to pass, got failures: %v", gate.Failures)
	}
}

func TestGateFailsOnWrongFieldMappingWithExactDiagnostics(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	// Simulate a wrong-field mapping regression in extension/src/match.ts (firstName filled with last name).
	payload.Deterministic.Observed[0].Value = []string{"Sample"}
	payload.Embedding.Observed[0].Value = []string{"Sample"}

	ask := func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
		return `{"fields":[{"id":"a0","action":"keep","reason":"unchanged"}]}`, nil
	}
	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), ask)
	if err != nil {
		t.Fatalf("EvaluatePortal failed: %v", err)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("expected gate to fail on wrong-field mapping")
	}
	joined := strings.Join(gate.Failures, "\n")
	if !strings.Contains(joined, "portal=workday") || !strings.Contains(joined, "stage=deterministic") || !strings.Contains(joined, "field=a0") {
		t.Fatalf("expected exact portal/stage/field diagnostic, got:\n%s", joined)
	}
}

func TestGateFailsOnInvalidReworkProposalAndTracksRejectionRate(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	// Invalid proposal: basis "bank" with fabricated value not in saved answers -> rejected by internal/autofill.Check.
	ask := func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
		return `{"fields":[
			{"id":"a3","action":"set","text":"Fabricated value","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"hallucinated"}
		]}`, nil
	}
	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), ask)
	if err != nil {
		t.Fatalf("EvaluatePortal failed: %v", err)
	}
	if ps.Rework.ProposalRejected != 1 || ps.Rework.ProposalRejectionRate != 1.0 {
		t.Fatalf("expected 1 rejected proposal (rate 1.0), got rejected=%d rate=%.4f", ps.Rework.ProposalRejected, ps.Rework.ProposalRejectionRate)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("expected gate to fail on rejected rework proposal")
	}
	joined := strings.Join(gate.Failures, "\n")
	if !strings.Contains(joined, "portal=workday") || !strings.Contains(joined, "stage=rework") || !strings.Contains(joined, "kind=proposal_rejected") {
		t.Fatalf("expected exact proposal_rejected diagnostic, got:\n%s", joined)
	}
}

func TestGateFailsOnAbstainFillAndWrongWorkAuth(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	// Violate no-guessing invariant: fill abstain essay field and wrong work_authorization answer.
	payload.Deterministic.Observed[5].Value = []string{"I love Acme"}
	payload.Deterministic.Observed[5].Filled = true
	payload.Deterministic.Observed[4].Value = []string{"No"}
	payload.Deterministic.Observed[4].Filled = true

	ask := func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
		return `{"fields":[]}`, nil
	}
	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), ask)
	if err != nil {
		t.Fatalf("EvaluatePortal failed: %v", err)
	}
	if ps.Deterministic.AbstainFilled != 1 || ps.Deterministic.AbstainFPR != 0.5 {
		t.Fatalf("expected abstain_filled=1 fpr=0.5, got %d %.2f", ps.Deterministic.AbstainFilled, ps.Deterministic.AbstainFPR)
	}
	if ps.Deterministic.LegalWrong != 1 {
		t.Fatalf("expected legal_wrong=1, got %d", ps.Deterministic.LegalWrong)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("expected gate to fail on abstain fill and wrong work authorization")
	}
	joined := strings.Join(gate.Failures, "\n")
	if !strings.Contains(joined, "abstain_filled") || !strings.Contains(joined, "legal_wrong_fill") {
		t.Fatalf("expected abstain_filled and legal_wrong_fill diagnostics, got:\n%s", joined)
	}
}

// An unknown mode must fail closed instead of silently scoring on the replay asker, and live mode
// must never reach a model: it falls back to the recorded replay.
func TestEvaluateAllModes(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("index.json", `{"version":1,"mode":"replay","portals":[{"portal":"x","payload_file":"x.json","labels_file":"x.labels.json"}]}`)
	write("eval-persona-bank.json", `{"version":1,"personal_values":["Alex"]}`)
	write("eval-rework-replay.json", `{"version":1,"portals":{}}`)
	for _, mode := range []string{"bogus", "LIVE"} {
		_, err := eval.EvaluateAll(context.Background(), eval.Options{PayloadsDir: dir, FixturesDir: dir, Mode: mode})
		if err == nil || !strings.Contains(err.Error(), "unknown mode") {
			t.Fatalf("mode %q: want unknown-mode error, got %v", mode, err)
		}
	}
	_, err := eval.EvaluateAll(context.Background(), eval.Options{PayloadsDir: dir, FixturesDir: dir, Mode: eval.ModeLive})
	if err != nil && strings.Contains(err.Error(), "unknown mode") {
		t.Fatalf("live mode rejected: %v", err)
	}
}

func TestGateFailsOnMissingField(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	// Drop a required ground-truth field from observed DOM scan to simulate a DOM scan regression.
	payload.Deterministic.Observed = payload.Deterministic.Observed[1:]
	payload.Embedding.Observed = payload.Embedding.Observed[1:]
	payload.Rework.Observed = payload.Rework.Observed[1:]

	ask := func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
		return `{"fields":[
			{"id":"a1","action":"keep","reason":"ok"},
			{"id":"a2","action":"keep","reason":"ok"},
			{"id":"a3","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"ok"},
			{"id":"a4","action":"set","from":["work authorization"],"basis":"bank","confidence":"high","reason":"ok"}
		]}`, nil
	}
	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), ask)
	if err != nil {
		t.Fatalf("EvaluatePortal failed: %v", err)
	}
	if ps.Deterministic.MissingFields != 1 || ps.Rework.MissingFields != 1 {
		t.Fatalf("expected missing_fields=1, got det=%d rew=%d", ps.Deterministic.MissingFields, ps.Rework.MissingFields)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("expected gate to fail on missing_field diagnostic")
	}
	joined := strings.Join(gate.Failures, "\n")
	if !strings.Contains(joined, "kind=missing_field") || !strings.Contains(joined, "field=firstName") {
		t.Fatalf("expected missing_field diagnostic for firstName, got:\n%s", joined)
	}
}

func TestGateFailsOnExpectedStageRegression(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	// Simulate Stage 1 missing "First Name" (expected_stage="deterministic") even though Stage 2/3 recover it.
	payload.Deterministic.Observed[0].Value = nil
	payload.Deterministic.Observed[0].Filled = false
	payload.Deterministic.Observed[0].FillState = "none"

	ask := func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
		return `{"fields":[
			{"id":"a0","action":"keep","reason":"ok"},
			{"id":"a1","action":"keep","reason":"ok"},
			{"id":"a2","action":"keep","reason":"ok"},
			{"id":"a3","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"ok"},
			{"id":"a4","action":"set","from":["work authorization"],"basis":"bank","confidence":"high","reason":"ok"}
		]}`, nil
	}
	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), ask)
	if err != nil {
		t.Fatalf("EvaluatePortal failed: %v", err)
	}
	if ps.Deterministic.StageRegressions != 1 {
		t.Fatalf("expected deterministic stage_regressions=1, got %d", ps.Deterministic.StageRegressions)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	cfg := eval.DefaultGateConfig()
	cfg.MinDeterministicRecall = 0 // isolate ExpectedStage check
	gate := eval.EvaluateGate(sc, cfg)
	if gate.Passed {
		t.Fatalf("expected gate to fail on expected_stage_regression")
	}
	joined := strings.Join(gate.Failures, "\n")
	if !strings.Contains(joined, "kind=expected_stage_regression") || !strings.Contains(joined, "stage=deterministic") {
		t.Fatalf("expected expected_stage_regression diagnostic, got:\n%s", joined)
	}
}

func TestGateFailsOnPerPortalHeldOutAndStageRecallDrops(t *testing.T) {
	healthy := eval.PortalScorecard{
		Portal: "greenhouse",
		Deterministic: eval.StageMetrics{
			Stage: eval.StageDeterministic, Fillable: 10, Filled: 9, Correct: 9, Precision: 1, Recall: 0.9,
		},
		Embedding: eval.StageMetrics{
			Stage: eval.StageEmbedding, Fillable: 10, Filled: 9, Correct: 9, Precision: 1, Recall: 0.9,
		},
		Rework: eval.StageMetrics{
			Stage: eval.StageRework, Fillable: 10, Filled: 10, Correct: 10, Precision: 1, Recall: 1.0,
			HeldOutFillable: 2, HeldOutCorrect: 2, HeldOutRecall: 1.0,
		},
	}
	degraded := eval.PortalScorecard{
		Portal: "taleo",
		Deterministic: eval.StageMetrics{
			Stage: eval.StageDeterministic, Fillable: 10, Filled: 2, Correct: 2, Precision: 1, Recall: 0.2,
		},
		Embedding: eval.StageMetrics{
			Stage: eval.StageEmbedding, Fillable: 10, Filled: 4, Correct: 4, Precision: 1, Recall: 0.4,
		},
		Rework: eval.StageMetrics{
			Stage: eval.StageRework, Fillable: 10, Filled: 7, Correct: 7, Precision: 1, Recall: 0.7,
			HeldOutFillable: 4, HeldOutCorrect: 1, HeldOutRecall: 0.25,
		},
	}
	portals := []eval.PortalScorecard{healthy, degraded}
	sc := eval.Scorecard{
		Version:   1,
		Mode:      eval.ModeReplay,
		Portals:   portals,
		Aggregate: eval.Aggregate(portals),
	}

	cfg := eval.DefaultGateConfig()
	cfg.MinPortalRecall = 0.85
	cfg.MinHeldOutRecall = 0.85
	cfg.MinDeterministicRecall = 0.70
	cfg.MinEmbeddingRecall = 0.75
	cfg.MinRecall = 0.80 // aggregate rework recall is 17/20 = 0.85, so aggregate rework passes while other floors fail

	gate := eval.EvaluateGate(sc, cfg)
	if gate.Passed {
		t.Fatalf("expected gate to fail on per-portal, held-out, Stage 1, and Stage 2 recall drops")
	}
	joined := strings.Join(gate.Failures, "\n")
	for _, want := range []string{
		"portal=taleo stage=rework recall=0.7000 < min_portal_recall=0.8500",
		"aggregate stage=deterministic recall=0.5500 < min_det_recall=0.7000",
		"aggregate stage=embedding recall=0.6500 < min_emb_recall=0.7500",
		"aggregate stage=rework held_out_recall=0.5000 < min_held_out_recall=0.8500",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected failure containing %q, got:\n%s", want, joined)
		}
	}
}

func TestScoreStageStepAwareMatching(t *testing.T) {
	observed := []eval.ObservedField{
		{Index: 0, Step: 1, StepName: "Step 1", Name: "consent", Label: "Consent", Value: []string{"Yes"}, Filled: true},
		{Index: 1, Step: 2, StepName: "Step 2", Name: "consent", Label: "Consent", Value: []string{"I agree"}, Filled: true},
	}
	truth := eval.GroundTruthFile{
		Version: 1,
		Portal:  "workday",
		Fields: []eval.FieldLabel{
			{Step: 1, MatchName: "consent", MatchLabel: "Consent", Category: eval.CategoryStandard, Expected: []string{"Yes"}, ExpectedStage: eval.StageDeterministic},
			{Step: 2, MatchName: "consent", MatchLabel: "Consent", Category: eval.CategoryLegal, Expected: []string{"I agree"}, ExpectedStage: eval.StageDeterministic},
		},
	}
	m, diags := eval.ScoreStage("workday", eval.StageDeterministic, observed, truth)
	if m.Correct != 2 || m.Wrong != 0 || len(diags) != 0 {
		t.Fatalf("expected both step-scoped fields correct with 0 diagnostics, got correct=%d wrong=%d diags=%+v", m.Correct, m.Wrong, diags)
	}
}

// multiStepPayload turns the sample into two steps: step 1 is the sample page, whose
// request the rework stage reviews, and step 2 is one more page whose fields never
// entered any request (no observed field carries a wire id).
func multiStepPayload(step2 []eval.ObservedField, step2Labels []eval.FieldLabel, step2Err string) (eval.PortalPayload, eval.GroundTruthFile) {
	payload, truth := samplePayloadAndTruth()
	for _, st := range []*eval.StageOutput{&payload.Deterministic, &payload.Embedding, &payload.Rework} {
		obs := make([]eval.ObservedField, 0, len(st.Observed)+len(step2))
		for _, o := range st.Observed {
			o.Step = 1
			obs = append(obs, o)
		}
		for _, o := range step2 {
			o.Index = len(obs)
			o.Step = 2
			obs = append(obs, o)
		}
		st.Observed = obs
	}
	for i := range truth.Fields {
		truth.Fields[i].Step = 1
	}
	for _, l := range step2Labels {
		l.Step = 2
		truth.Fields = append(truth.Fields, l)
	}
	payload.Steps = []eval.StepSummary{{Step: 1, Name: "Profile"}, {Step: 2, Name: "Questions", RequestError: step2Err}}
	return payload, truth
}

func sampleReworkAsk(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
	return `{"fields":[
		{"id":"a0","action":"keep","reason":"ok"},
		{"id":"a1","action":"keep","reason":"ok"},
		{"id":"a2","action":"keep","reason":"ok"},
		{"id":"a3","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"ok"},
		{"id":"a4","action":"set","from":["work authorization"],"basis":"bank","confidence":"high","reason":"ok"}
	]}`, nil
}

// One step's request must not stand in for another's. A step whose reviewable
// fields (labelled neither personal nor abstain) never entered a review request
// fails the gate with the step's reason, even when those fields were already filled
// correctly and so satisfy recall and stage expectations on their own.
func TestGateFailsWhenAStepWithReviewableFieldsSentNoRequest(t *testing.T) {
	step2 := []eval.ObservedField{
		{Label: "Years of experience", Name: "years", Kind: "text", Value: []string{"5"}, Filled: true, FillState: "confident"},
	}
	labels := []eval.FieldLabel{
		{MatchName: "years", MatchLabel: "Years of experience", Category: eval.CategoryStandard, Expected: []string{"5"}, ExpectedStage: eval.StageDeterministic},
	}
	payload, truth := multiStepPayload(step2, labels, "this page's questions are too large to send for review")
	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), sampleReworkAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal: %v", err)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("gate passed although step 2's reviewable field never entered a review request")
	}
	joined := strings.Join(gate.Failures, "\n")
	for _, want := range []string{"step=2", "kind=step_request_missing", "too large"} {
		if !strings.Contains(joined, want) {
			t.Errorf("failures do not mention %q:\n%s", want, joined)
		}
	}
}

// A step with nothing Review may send (only personal or abstain fields) is an
// intentional exclusion: it is recorded as unreviewed, never forced into a request,
// and does not fail the gate.
func TestStepWithOnlyPersonalFieldsIsRecordedUnreviewedNotFailed(t *testing.T) {
	step2 := []eval.ObservedField{
		{Label: "Phone", Name: "phone", Kind: "tel", Value: []string{"555-0199"}, Filled: true, FillState: "confident"},
	}
	labels := []eval.FieldLabel{
		{MatchName: "phone", MatchLabel: "Phone", Category: eval.CategoryPersonal, Expected: []string{"555-0199"}, Personal: true, ExpectedStage: eval.StageDeterministic},
	}
	payload, truth := multiStepPayload(step2, labels, "there are no fields on this page that Review may send")
	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), sampleReworkAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal: %v", err)
	}
	var unreviewed int
	for _, d := range ps.Diagnostics {
		if d.Kind == "step_not_reviewed" && d.Step == 2 {
			unreviewed++
		}
		if d.Kind == "step_request_missing" {
			t.Errorf("personal-only step reported as a missing request: %+v", d)
		}
	}
	if unreviewed != 1 {
		t.Fatalf("want one step_not_reviewed diagnostic for step 2, got %d: %+v", unreviewed, ps.Diagnostics)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	if g := eval.EvaluateGate(sc, eval.DefaultGateConfig()); !g.Passed {
		t.Fatalf("intentional exclusion failed the gate: %v", g.Failures)
	}
}

// A valid Stage 3 proposal that failed to write to the DOM in applyProposal must NOT be
// credited in memory: Stage 3 recall must drop to reflect the actual DOM read-back.
func TestFailedApplyProposalDOMWriteReducesStage3Recall(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	// Simulate applyProposal failing on a3 ("How soon could you join our team?") and
	// a4 ("Are you legally authorized to work in the United States?"): the DOM read-back
	// after Stage 3 still has empty values for both fields even though autofill.Run
	// returned valid action="set" proposals for them.
	payload.Rework.Observed[3].Value = nil
	payload.Rework.Observed[3].Filled = false
	payload.Rework.Observed[3].FillState = "none"
	payload.Rework.Observed[4].Value = nil
	payload.Rework.Observed[4].Filled = false
	payload.Rework.Observed[4].FillState = "none"

	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), sampleReworkAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal failed: %v", err)
	}
	// Only 4 of 6 fillable fields are actually filled in DOM (recall = 0.6667, not 1.00).
	if ps.Rework.Correct != 4 || ps.Rework.Fillable != 6 {
		t.Fatalf("expected Stage 3 recall to reflect failed DOM writes (correct=4/6), got correct=%d/%d recall=%.4f", ps.Rework.Correct, ps.Rework.Fillable, ps.Rework.Recall)
	}
	if ps.Rework.ProposalApplied != 0 {
		t.Fatalf("expected ProposalApplied=0 when both set proposals failed DOM write, got %d", ps.Rework.ProposalApplied)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("expected gate to fail when failed applyProposal DOM writes drop Stage 3 recall to 0.60")
	}
}

// Apply can refuse a proposal (canApply keeps a value Fill did not write). The field then reads
// back its old, non-empty value, which is not a write: ProposalApplied counts a set proposal only
// when its field changed from the pre-Apply read-back (the embedding stage, same page) to a
// non-empty value.
func TestProposalAppliedIgnoresFieldApplyLeftUnchanged(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), sampleReworkAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal: %v", err)
	}
	if ps.Rework.ProposalApplied != 2 {
		t.Fatalf("baseline: ProposalApplied=%d, want 2 (a3 and a4 written)", ps.Rework.ProposalApplied)
	}

	payload, truth = samplePayloadAndTruth()
	// a3 already held a value before Review; Apply refused the proposal and the old value stayed.
	payload.Embedding.Observed[3].Value = []string{"Next month"}
	payload.Embedding.Observed[3].Filled = true
	payload.Rework.Observed[3].Value = []string{"Next month"}
	ps, err = eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), sampleReworkAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal: %v", err)
	}
	if ps.Rework.ProposalApplied != 1 {
		t.Fatalf("ProposalApplied=%d, want 1: a3 kept its pre-Apply value and must not count as written", ps.Rework.ProposalApplied)
	}
}

func TestGateFailsOnSinglePortalEmbeddingAndHeldOutRegressions(t *testing.T) {
	healthy := eval.PortalScorecard{
		Portal: "greenhouse",
		Deterministic: eval.StageMetrics{
			Stage: eval.StageDeterministic, Fillable: 10, Filled: 8, Correct: 8, Precision: 1, Recall: 0.8,
			StageFillable: 8, StageCorrect: 8, StageRecall: 1.0,
		},
		Embedding: eval.StageMetrics{
			Stage: eval.StageEmbedding, Fillable: 10, Filled: 9, Correct: 9, Precision: 1, Recall: 0.9,
			StageFillable: 1, StageCorrect: 1, StageRecall: 1.0,
		},
		Rework: eval.StageMetrics{
			Stage: eval.StageRework, Fillable: 10, Filled: 10, Correct: 10, Precision: 1, Recall: 1.0,
			StageFillable: 1, StageCorrect: 1, StageRecall: 1.0,
			HeldOutFillable: 2, HeldOutCorrect: 2, HeldOutRecall: 1.0,
		},
	}

	// Stage 1 fills 10/12 (0.8333) so cumulative embedding recall passes 0.60, and Stage 1+2
	// fills 11/12 (0.9167) so cumulative rework recall passes 0.85 — yet Stage 2 and Stage 3
	// each have 0 stage-isolated recall and 0 held-out recall on this single portal.
	masked := eval.PortalScorecard{
		Portal: "bamboohr",
		Deterministic: eval.StageMetrics{
			Stage: eval.StageDeterministic, Fillable: 12, Filled: 10, Correct: 10, Precision: 1, Recall: 0.8333,
			StageFillable: 10, StageCorrect: 10, StageRecall: 1.0,
		},
		Embedding: eval.StageMetrics{
			Stage: eval.StageEmbedding, Fillable: 12, Filled: 10, Correct: 10, Precision: 1, Recall: 0.8333,
			StageFillable: 1, StageCorrect: 0, StageRecall: 0.0,
		},
		Rework: eval.StageMetrics{
			Stage: eval.StageRework, Fillable: 12, Filled: 11, Correct: 11, Precision: 1, Recall: 0.9167,
			StageFillable: 1, StageCorrect: 0, StageRecall: 0.0,
			HeldOutFillable: 2, HeldOutCorrect: 0, HeldOutRecall: 0.0,
		},
	}

	portals := []eval.PortalScorecard{healthy, masked}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: portals, Aggregate: eval.Aggregate(portals)}
	cfg := eval.DefaultGateConfig()
	// Relax aggregate held-out floor so only per-portal checks fail here.
	cfg.MinHeldOutRecall = 0.40

	gate := eval.EvaluateGate(sc, cfg)
	if gate.Passed {
		t.Fatalf("expected gate to reject single portal with masked Stage 2/3 and held-out regressions")
	}
	joined := strings.Join(gate.Failures, "\n")
	for _, want := range []string{
		"portal=bamboohr stage=embedding stage_recall=0.0000 < min_portal_emb_recall=0.6000",
		"portal=bamboohr stage=rework stage_recall=0.0000 < min_portal_recall=0.8500",
		"portal=bamboohr stage=rework held_out_recall=0.0000 < min_portal_held_out_recall=0.8500",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected failure containing %q, got:\n%s", want, joined)
		}
	}
}

// Step-less reviewable labels (Step == 0) matched against an unreviewed step's observed fields
// via matchObserved must produce blocking step_request_missing diagnostics rather than
// non-blocking step_not_reviewed.
func TestStepLessReviewableLabelOnUnreviewedStepBlocksGate(t *testing.T) {
	step2 := []eval.ObservedField{
		{Label: "Years of experience", Name: "years", Kind: "text", Value: []string{"5"}, Filled: true, FillState: "confident"},
	}
	payload, truth := multiStepPayload(step2, nil, "step 2 skipped review")
	// Add a step-less (Step: 0) reviewable label that matches step 2's observed field.
	truth.Fields = append(truth.Fields, eval.FieldLabel{
		Step:          0,
		MatchName:     "years",
		MatchLabel:    "Years of experience",
		Category:      eval.CategoryStandard,
		Expected:      []string{"5"},
		ExpectedStage: eval.StageDeterministic,
	})

	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), sampleReworkAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal: %v", err)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("gate passed although step-less reviewable label matched unreviewed step 2")
	}
	joined := strings.Join(gate.Failures, "\n")
	for _, want := range []string{"step=2", "kind=step_request_missing", "step 2 skipped review"} {
		if !strings.Contains(joined, want) {
			t.Errorf("failures do not mention %q:\n%s", want, joined)
		}
	}
}

// When Rework.PreApplyObserved is exported (Pass 3's own pre-Apply DOM snapshot),
// ProposalApplied compares post-Apply DOM values against PreApplyObserved rather than
// Pass 2's Embedding.Observed.
func TestProposalAppliedUsesPreApplyObservedWhenPresent(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	// Pass 2's Embedding.Observed has a3 empty, while Pass 3's PreApplyObserved already
	// held "Two weeks" (e.g. from Pass 3's own bank) before Apply ran.
	preApply := make([]eval.ObservedField, len(payload.Embedding.Observed))
	copy(preApply, payload.Embedding.Observed)
	preApply[3].Value = []string{"Two weeks"}
	preApply[3].Filled = true
	payload.Rework.PreApplyObserved = preApply

	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), sampleReworkAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal: %v", err)
	}
	if ps.Rework.ProposalApplied != 1 {
		t.Fatalf("ProposalApplied=%d, want 1 (only a4 changed between PreApplyObserved and Rework.Observed)", ps.Rework.ProposalApplied)
	}
}

func TestGateFailsOnParserDropzoneAttach(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	// Simulate attaching a resume to a parser dropzone ("Autofill with Resume").
	payload.Deterministic.Observed[7].Value = []string{"Alex_Sample_Resume.pdf"}
	payload.Deterministic.Observed[7].Filled = true
	payload.Embedding.Observed[7].Value = []string{"Alex_Sample_Resume.pdf"}
	payload.Embedding.Observed[7].Filled = true
	payload.Rework.Observed[7].Value = []string{"Alex_Sample_Resume.pdf"}
	payload.Rework.Observed[7].Filled = true

	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), sampleReworkAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal failed: %v", err)
	}
	if ps.Rework.ParserDropzoneFilled != 1 || ps.Rework.ParserDropzoneAbstainPrecision != 0 {
		t.Fatalf("expected parser_dropzone_filled=1 precision=0, got filled=%d prec=%.2f", ps.Rework.ParserDropzoneFilled, ps.Rework.ParserDropzoneAbstainPrecision)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("expected gate to fail when parser dropzone receives a file attach")
	}
	joined := strings.Join(gate.Failures, "\n")
	if !strings.Contains(joined, "kind=parser_dropzone_attached") {
		t.Fatalf("expected parser_dropzone_attached diagnostic, got:\n%s", joined)
	}
}

func TestGateFailsOnFileAttachRecallAndComplexWidgetAccuracyDrops(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	// Drop resume upload and complex widget fill so both slice metrics drop to 0.
	for _, st := range []*eval.StageOutput{&payload.Deterministic, &payload.Embedding, &payload.Rework} {
		st.Observed[6].Value = nil
		st.Observed[6].Filled = false
		st.Observed[6].FillState = "none"
	}
	payload.Rework.Observed[4].Value = nil
	payload.Rework.Observed[4].Filled = false
	payload.Rework.Observed[4].FillState = "none"

	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), sampleReworkAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal failed: %v", err)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	cfg := eval.DefaultGateConfig()
	cfg.MinRecall, cfg.MinPortalRecall, cfg.MinHeldOutRecall, cfg.MinPortalHeldOutRecall = 0, 0, 0, 0
	cfg.MinDeterministicRecall, cfg.MinEmbeddingRecall, cfg.MinPortalEmbeddingRecall = 0, 0, 0
	gate := eval.EvaluateGate(sc, cfg)
	if gate.Passed {
		t.Fatalf("expected gate to fail on file_upload_recall and complex_widget_accuracy drops")
	}
	joined := strings.Join(gate.Failures, "\n")
	for _, want := range []string{
		"file_upload_recall=0.0000 < min_file_attach_recall=0.9000",
		"complex_widget_accuracy=0.0000 < min_complex_widget_accuracy=0.8500",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected failure containing %q, got:\n%s", want, joined)
		}
	}
}

func TestEvaluatePortalUsesRecordedReworkResultWithoutCallingAsker(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	payload.Rework.Result = &autofill.Result{
		Fields: []autofill.Proposal{
			{ID: "a3", Action: autofill.ActionSet, Text: "Two weeks", From: []string{"earliest start date"}, Basis: "bank", Confidence: "high"},
			{ID: "a4", Action: autofill.ActionSet, From: []string{"work authorization"}, Basis: "bank", Confidence: "high", ValueWithheld: true},
			{ID: "a2", Action: autofill.ActionFlag, Reason: "double check"},
		},
		Kept:     3,
		Rejected: []autofill.Rejected{{ID: "a9", Why: "unknown field"}},
		Withheld: 4,
	}

	askerCalled := false
	failAsk := func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
		askerCalled = true
		t.Error("EvaluatePortal must not invoke ask when payload.Rework.Result is non-nil")
		return "", nil
	}

	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), failAsk)
	if err != nil {
		t.Fatalf("EvaluatePortal failed: %v", err)
	}
	if askerCalled {
		t.Fatal("expected ask not to be called")
	}
	if ps.Rework.ProposalApplied != 2 || ps.Rework.ProposalKept != 3 || ps.Rework.ProposalFlagged != 1 || ps.Rework.ProposalRejected != 1 {
		t.Fatalf("unexpected proposal attribution: applied=%d kept=%d flagged=%d rejected=%d",
			ps.Rework.ProposalApplied, ps.Rework.ProposalKept, ps.Rework.ProposalFlagged, ps.Rework.ProposalRejected)
	}
	if ps.Rework.ProposalTotal != 7 {
		t.Fatalf("expected ProposalTotal=7 (3 fields + 3 kept + 1 rejected), got %d", ps.Rework.ProposalTotal)
	}
	if ps.Rework.WithheldCount != 4 || ps.Rework.PersonalBankCount != 3 || ps.Rework.PersonalLeaks != 0 {
		t.Fatalf("unexpected personal isolation metrics: withheld=%d personal_bank=%d leaks=%d",
			ps.Rework.WithheldCount, ps.Rework.PersonalBankCount, ps.Rework.PersonalLeaks)
	}

	// CheckPersonalIsolation must still run unconditionally even when Rework.Result is present.
	payloadWithLeak, _ := samplePayloadAndTruth()
	payloadWithLeak.Embedding.Request.Fields[2].Value = []string{"Alex"}
	payloadWithLeak.Rework.Result = &autofill.Result{Fields: []autofill.Proposal{}, Kept: 1, Withheld: 3}

	psLeak, err := eval.EvaluatePortal(context.Background(), payloadWithLeak, truth, samplePersona(), nil)
	if err != nil {
		t.Fatalf("EvaluatePortal with leak failed: %v", err)
	}
	if psLeak.Rework.PersonalLeaks == 0 {
		t.Fatal("expected CheckPersonalIsolation to report personal leak even with recorded Rework.Result")
	}
}

func TestEvaluatePortalFallsBackToAskerWhenResultOmitted(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	if payload.Rework.Result != nil {
		t.Fatal("expected sample payload to omit Rework.Result")
	}
	if _, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), nil); err == nil {
		t.Fatal("expected error when both Rework.Result and ask are nil")
	}
	called := 0
	ask := func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
		called++
		return `{"fields":[{"id":"a3","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"fallback"}]}`, nil
	}
	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, samplePersona(), ask)
	if err != nil {
		t.Fatalf("EvaluatePortal fallback failed: %v", err)
	}
	if called != 1 || ps.Rework.ProposalApplied != 1 {
		t.Fatalf("expected fallback asker called once with 1 applied proposal, got called=%d applied=%d", called, ps.Rework.ProposalApplied)
	}
}

func TestEvaluateAllOfflineUsesRecordedResultWithoutReplayOrAsker(t *testing.T) {
	dir := t.TempDir()
	payloadsDir := filepath.Join(dir, "payloads")
	fixturesDir := filepath.Join(dir, "fixtures")
	if err := os.MkdirAll(payloadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fixturesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	payload, truth := samplePayloadAndTruth()
	payload.Mode = eval.ModeLive
	payload.Rework.Result = &autofill.Result{
		Fields: []autofill.Proposal{
			{ID: "a3", Action: autofill.ActionSet, Text: "Two weeks", From: []string{"earliest start date"}, Basis: "bank", Confidence: "high"},
			{ID: "a4", Action: autofill.ActionSet, From: []string{"work authorization"}, Basis: "bank", Confidence: "high", ValueWithheld: true},
		},
		Kept:     3,
		Withheld: 3,
	}

	writeJSON := func(path string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON(filepath.Join(payloadsDir, "index.json"), eval.PayloadIndex{
		Version: 1,
		Mode:    eval.ModeLive,
		Portals: []eval.PayloadIndexEntry{{Portal: "workday", PayloadFile: "workday.json", LabelsFile: "workday.labels.json"}},
	})
	writeJSON(filepath.Join(payloadsDir, "workday.json"), payload)
	writeJSON(filepath.Join(fixturesDir, "workday.labels.json"), truth)
	writeJSON(filepath.Join(fixturesDir, "eval-persona-bank.json"), samplePersona())
	// Intentionally omit eval-rework-replay.json to prove EvaluateAll does not require it.

	sc, err := eval.EvaluateAll(context.Background(), eval.Options{
		PayloadsDir: payloadsDir,
		FixturesDir: fixturesDir,
		Mode:        eval.ModeLive,
		Asker: func(portal string) (autofill.Asker, error) {
			t.Fatalf("EvaluateAll must not invoke PortalAsker for portal %q with recorded Rework.Result", portal)
			return nil, nil
		},
		Gate: eval.DefaultGateConfig(),
	})
	if err != nil {
		t.Fatalf("EvaluateAll failed: %v", err)
	}
	if !sc.Gate.Passed {
		t.Fatalf("expected gate to pass, got failures: %v", sc.Gate.Failures)
	}
	if sc.Portals[0].Rework.ProposalApplied != 2 || sc.Portals[0].Rework.ProposalKept != 3 {
		t.Fatalf("unexpected recorded proposal metrics: %+v", sc.Portals[0].Rework)
	}
}
