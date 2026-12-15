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

func TestMultiFixtureSamePortalMissedDiagnosticsAndBaselineDelta(t *testing.T) {
	dir := t.TempDir()
	writeJSON := func(name string, v any) {
		raw, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	p1, t1 := samplePayloadAndTruth()
	p1.FixtureID = "workday-step1"
	p1.Portal = "workday"
	p1.Fixture = "workday-step1.html"
	t1.FixtureID = "workday-step1"
	t1.Portal = "workday"
	t1.Fixture = "workday-step1.html"

	p2, t2 := samplePayloadAndTruth()
	p2.FixtureID = "workday-step2"
	p2.Portal = "workday"
	p2.Fixture = "workday-step2.html"
	t2.FixtureID = "workday-step2"
	t2.Portal = "workday"
	t2.Fixture = "workday-step2.html"
	// Leave one fillable field missed on step2 deterministic stage with an explicit missed_reason.
	p2.Deterministic.Observed[1].Value = nil
	p2.Deterministic.Observed[1].Filled = false
	p2.Deterministic.Observed[1].MissedReason = "mapping-miss"

	writeJSON("workday-step1.payload.json", p1)
	writeJSON("workday-step2.payload.json", p2)
	writeJSON("workday-step1.labels.json", t1)
	writeJSON("workday-step2.labels.json", t2)
	writeJSON("eval-persona-bank.json", samplePersona())
	writeJSON("eval-rework-replay.json", map[string]any{
		"version": 1,
		"portals": map[string]any{
			"workday-step1": map[string]any{"fields": []any{
				map[string]any{"id": "a3", "action": "set", "value": []string{"Two weeks"}, "from": []string{"earliest start date"}, "basis": "bank", "confidence": "high", "reason": "from bank"},
				map[string]any{"id": "a4", "action": "set", "from": []string{"work authorization"}, "basis": "bank", "confidence": "high", "reason": "from bank"},
			}},
			"workday-step2": map[string]any{"fields": []any{
				map[string]any{"id": "a3", "action": "set", "value": []string{"Two weeks"}, "from": []string{"earliest start date"}, "basis": "bank", "confidence": "high", "reason": "from bank"},
				map[string]any{"id": "a4", "action": "set", "from": []string{"work authorization"}, "basis": "bank", "confidence": "high", "reason": "from bank"},
			}},
		},
	})
	writeJSON("index.json", eval.PayloadIndex{
		Version: 1,
		Mode:    eval.ModeReplay,
		Portals: []eval.PayloadIndexEntry{
			{FixtureID: "workday-step1", Portal: "workday", PayloadFile: "workday-step1.payload.json", LabelsFile: "workday-step1.labels.json"},
			{FixtureID: "workday-step2", Portal: "workday", PayloadFile: "workday-step2.payload.json", LabelsFile: "workday-step2.labels.json"},
		},
	})

	sc, err := eval.EvaluateAll(context.Background(), eval.Options{
		PayloadsDir: dir,
		FixturesDir: dir,
		Mode:        eval.ModeReplay,
		Gate:        eval.DefaultGateConfig(),
	})
	if err != nil {
		t.Fatalf("EvaluateAll failed: %v", err)
	}
	if len(sc.Portals) != 2 {
		t.Fatalf("expected 2 coexisting workday fixtures, got %d", len(sc.Portals))
	}
	if sc.Portals[0].FixtureID != "workday-step1" || sc.Portals[1].FixtureID != "workday-step2" {
		t.Fatalf("unexpected fixture_ids: %q, %q", sc.Portals[0].FixtureID, sc.Portals[1].FixtureID)
	}
	// Step 2 deterministic should record missed count and emit a "missed" diagnostic with mapping-miss reason.
	if sc.Portals[1].Deterministic.Missed == 0 {
		t.Fatalf("expected workday-step2 deterministic missed > 0")
	}
	foundMissed := false
	for _, d := range sc.Portals[1].Diagnostics {
		if d.Kind == "missed" && d.FixtureID == "workday-step2" && d.Reason == "mapping-miss" {
			foundMissed = true
		}
	}
	if !foundMissed {
		t.Fatalf("expected missed diagnostic with reason mapping-miss on workday-step2")
	}
	if sc.Portals[0].Rework.Verified != sc.Portals[0].Rework.Correct || sc.Portals[0].Rework.MisMapped != 0 {
		t.Fatalf("unexpected rework breakdown: filled=%d verified=%d missed=%d mis_mapped=%d",
			sc.Portals[0].Rework.Filled, sc.Portals[0].Rework.Verified, sc.Portals[0].Rework.Missed, sc.Portals[0].Rework.MisMapped)
	}

	// ComputeBaselineDelta against a lower-recall baseline scorecard.
	baseline := sc
	baseline.Portals = append([]eval.PortalScorecard(nil), sc.Portals...)
	baseline.Portals[0].Rework.Recall = 0.60
	baseline.Portals[0].Rework.Filled -= 2
	baseline.Portals[0].Rework.Verified -= 2
	baseline.Portals[0].Rework.Missed += 2
	baseline.Aggregate.Rework.Recall = 0.80
	baseline.Aggregate.Rework.Filled -= 2
	baseline.Aggregate.Rework.Verified -= 2
	baseline.Aggregate.Rework.Missed += 2

	delta := eval.ComputeBaselineDelta(sc, baseline)
	if len(delta.Portals) != 2 {
		t.Fatalf("expected 2 portal deltas, got %d", len(delta.Portals))
	}
	if delta.Portals[0].Key != "workday-step1" || delta.Portals[0].Rework.RecallDelta <= 0 {
		t.Fatalf("expected positive recall delta for workday-step1, got %+v", delta.Portals[0])
	}
	if delta.Rework.FilledDelta != 2 || delta.Rework.VerifiedDelta != 2 || delta.Rework.MissedDelta != -2 {
		t.Fatalf("unexpected aggregate rework delta: %+v", delta.Rework)
	}
}
