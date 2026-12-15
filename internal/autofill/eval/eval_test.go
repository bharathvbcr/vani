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
	}

	embObs := make([]eval.ObservedField, len(detObs))
	copy(embObs, detObs)
	embObs[2].Value = []string{"Go"}
	embObs[2].Filled = true
	embObs[2].FillState = "review"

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
			{MatchName: "workAuth", MatchLabel: "Are you legally authorized to work in the United States?", Category: eval.CategoryWorkAuthorization, Expected: []string{"Yes"}, Personal: true, HeldOut: true, ExpectedStage: eval.StageRework},
			{MatchName: "whyAcme", MatchLabel: "Why do you want to work at Acme?", Category: eval.CategoryAbstain, Abstain: true, ExpectedStage: "abstain"},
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
	if ps.Deterministic.Correct != 2 || ps.Embedding.Correct != 3 || ps.Rework.Correct != 5 {
		t.Fatalf("unexpected stage progression: det=%d emb=%d rew=%d", ps.Deterministic.Correct, ps.Embedding.Correct, ps.Rework.Correct)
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
	if ps.Deterministic.AbstainFilled != 1 || ps.Deterministic.AbstainFPR != 1.0 {
		t.Fatalf("expected abstain_filled=1 fpr=1.0, got %d %.2f", ps.Deterministic.AbstainFilled, ps.Deterministic.AbstainFPR)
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

func TestDiffScorecards(t *testing.T) {
	base := eval.Scorecard{
		Version: 1,
		Mode:    eval.ModeReplay,
		Portals: []eval.PortalScorecard{
			{
				Portal:        "greenhouse",
				Deterministic: eval.StageMetrics{Precision: 1, Recall: 0.90, F1: 0.95},
				Embedding:     eval.StageMetrics{Precision: 1, Recall: 0.90, F1: 0.95},
				Rework:        eval.StageMetrics{Precision: 1, Recall: 1.00, F1: 1.00, HeldOutRecall: 1.00},
			},
			{
				Portal: "removed_ats",
				Rework: eval.StageMetrics{Precision: 1, Recall: 1.00, F1: 1.00},
			},
		},
		Aggregate: eval.AggregateScorecard{
			Deterministic: eval.StageMetrics{Precision: 1, Recall: 0.90, F1: 0.95},
			Embedding:     eval.StageMetrics{Precision: 1, Recall: 0.90, F1: 0.95},
			Rework:        eval.StageMetrics{Precision: 1, Recall: 1.00, F1: 1.00, HeldOutRecall: 1.00},
		},
	}
	cur := eval.Scorecard{
		Version: 1,
		Mode:    eval.ModeLive,
		Portals: []eval.PortalScorecard{
			{
				Portal:        "greenhouse",
				Deterministic: eval.StageMetrics{Precision: 1, Recall: 0.90, F1: 0.95},
				Embedding:     eval.StageMetrics{Precision: 1, Recall: 0.95, F1: 0.97},
				Rework:        eval.StageMetrics{Precision: 1, Recall: 0.95, F1: 0.97, Wrong: 1, HeldOutRecall: 0.80},
			},
			{
				Portal: "taleo",
				Rework: eval.StageMetrics{Precision: 1, Recall: 1.00, F1: 1.00, HeldOutRecall: 1.00},
			},
		},
		Aggregate: eval.AggregateScorecard{
			Deterministic: eval.StageMetrics{Precision: 1, Recall: 0.90, F1: 0.95},
			Embedding:     eval.StageMetrics{Precision: 1, Recall: 0.95, F1: 0.97},
			Rework:        eval.StageMetrics{Precision: 1, Recall: 0.95, F1: 0.97, Wrong: 1, HeldOutRecall: 0.80},
		},
	}

	diff := eval.DiffScorecards(base, cur)
	if diff.BaselineMode != eval.ModeReplay || diff.CurrentMode != eval.ModeLive {
		t.Fatalf("unexpected modes: %+v", diff)
	}
	if len(diff.Portals) != 3 {
		t.Fatalf("expected 3 portal deltas (greenhouse, removed_ats, taleo), got %d", len(diff.Portals))
	}
	byPortal := map[string]eval.PortalDelta{}
	for _, p := range diff.Portals {
		byPortal[p.Portal] = p
	}
	if byPortal["greenhouse"].Status != "compared" || byPortal["greenhouse"].Embedding.RecallDelta != 0.05 || byPortal["greenhouse"].Rework.WrongDelta != 1 {
		t.Fatalf("unexpected greenhouse delta: %+v", byPortal["greenhouse"])
	}
	if byPortal["taleo"].Status != "added" || byPortal["removed_ats"].Status != "removed" {
		t.Fatalf("unexpected added/removed statuses: taleo=%q removed=%q", byPortal["taleo"].Status, byPortal["removed_ats"].Status)
	}
	if diff.Aggregate.Rework.HeldOutRecallDelta != -0.20 {
		t.Fatalf("expected aggregate held_out_recall_delta=-0.20, got %.4f", diff.Aggregate.Rework.HeldOutRecallDelta)
	}
}

func TestLiveReworkPortalAskerValidation(t *testing.T) {
	persona := samplePersona()
	if _, err := eval.LiveReworkPortalAsker(eval.LiveReworkConfig{}, persona); err == nil {
		t.Fatalf("expected error for missing provider")
	}
	if _, err := eval.LiveReworkPortalAsker(eval.LiveReworkConfig{Provider: "gemini"}, persona); err == nil {
		t.Fatalf("expected error for missing model")
	}
	if _, err := eval.LiveReworkPortalAsker(eval.LiveReworkConfig{Provider: "unknown", Model: "x"}, persona); err == nil {
		t.Fatalf("expected error for unsupported provider")
	}
}
