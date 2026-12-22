package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

// A threshold that is not a finite rate in [0, 1] is a malformed flag, refused before
// any payload is read: NaN makes every comparison false, so a NaN floor would let a
// portal with zero recall pass.
func TestRunRejectsNonFiniteOrOutOfRangeThresholds(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-payloads")
	flags := []string{"min-precision", "min-recall", "min-portal-det-recall", "min-portal-recall", "min-portal-emb-recall", "min-portal-held-out-recall", "min-held-out-recall", "min-det-recall", "min-emb-recall", "max-recall-drop", "min-file-attach-recall", "min-complex-widget-accuracy"}
	for _, name := range flags {
		for _, bad := range []string{"NaN", "nan", "+Inf", "-Inf", "-0.1", "1.5"} {
			err := run([]string{"--payloads", missing, "--fixtures", missing, "--" + name + "=" + bad})
			if err == nil || !strings.Contains(err.Error(), "--"+name) {
				t.Errorf("--%s=%s: want an error naming the flag, got %v", name, bad, err)
			}
		}
		// Zero is the explicit off switch, and 1 the strictest floor: both are accepted, so the
		// run goes on to read the (missing) payloads and fails there instead.
		for _, ok := range []string{"0", "1"} {
			err := run([]string{"--payloads", missing, "--fixtures", missing, "--" + name + "=" + ok})
			if err != nil && strings.Contains(err.Error(), "--"+name) {
				t.Errorf("--%s=%s refused: %v", name, ok, err)
			}
		}
	}
}

// CI never reaches live mode or --live-rework: both are refused before any server starts when CI or
// GITHUB_ACTIONS is set, and stay available locally when neither is.
func TestRunRefusesLiveModeInCI(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-payloads")
	for _, env := range []struct{ name, val string }{{"CI", "true"}, {"GITHUB_ACTIONS", "true"}, {"CI", "1"}} {
		t.Run(env.name+"="+env.val, func(t *testing.T) {
			t.Setenv("CI", "")
			t.Setenv("GITHUB_ACTIONS", "")
			t.Setenv(env.name, env.val)
			err := run([]string{"--payloads", missing, "--fixtures", missing, "--mode", "live", "--run-browser"})
			if err == nil || !strings.Contains(err.Error(), "refused in CI") {
				t.Fatalf("want live mode refused in CI, got %v", err)
			}
			err = run([]string{"--payloads", missing, "--fixtures", missing, "--mode", "live", "--live-rework"})
			if err == nil || !strings.Contains(err.Error(), "refused in CI") {
				t.Fatalf("want --live-rework refused in CI, got %v", err)
			}
		})
	}
	t.Run("live-rework requires live mode", func(t *testing.T) {
		t.Setenv("CI", "")
		t.Setenv("GITHUB_ACTIONS", "")
		err := run([]string{"--payloads", missing, "--fixtures", missing, "--mode", "replay", "--live-rework"})
		if err == nil || !strings.Contains(err.Error(), "--live-rework requires --mode live") {
			t.Fatalf("want --live-rework rejected in replay mode, got %v", err)
		}
	})
	t.Run("local", func(t *testing.T) {
		t.Setenv("CI", "")
		t.Setenv("GITHUB_ACTIONS", "")
		// Without --run-browser, live mode only scores (missing) payloads: it must fail there, not on CI.
		err := run([]string{"--payloads", missing, "--fixtures", missing, "--mode", "live"})
		if err != nil && strings.Contains(err.Error(), "refused in CI") {
			t.Fatalf("live mode refused outside CI: %v", err)
		}
	})
	t.Run("replay in CI", func(t *testing.T) {
		t.Setenv("CI", "true")
		err := run([]string{"--payloads", missing, "--fixtures", missing, "--mode", "replay"})
		if err != nil && strings.Contains(err.Error(), "refused in CI") {
			t.Fatalf("replay refused in CI: %v", err)
		}
	})
}

func writeMinimalEvalFixture(t *testing.T) (payloadsDir, fixturesDir string) {
	t.Helper()
	dir := t.TempDir()
	payloadsDir = filepath.Join(dir, "payloads")
	fixturesDir = filepath.Join(dir, "fixtures")
	if err := os.MkdirAll(payloadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fixturesDir, 0o755); err != nil {
		t.Fatal(err)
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

	req := &autofill.Request{
		V:   1,
		Job: autofill.Job{Company: "Acme", Title: "Engineer", URL: "https://wd5.myworkdayjobs.com/apply"},
		Fields: []autofill.Field{
			{ID: "a0", Label: "First Name", Kind: "text", ValueWithheld: true, Fill: autofill.Fill{State: autofill.StateConfident, Via: "autocomplete", Key: "first name"}},
			{ID: "a1", Label: "Primary programming language", Kind: "text", Value: []string{"Go"}, Fill: autofill.Fill{State: autofill.StateReview, Via: "label", Key: "primary programming language"}},
			{ID: "a2", Label: "How soon could you join our team?", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
		},
		Bank: []autofill.Answer{
			{Key: "first name", Labels: []string{"First Name"}, Kind: "text", ValueWithheld: true},
			{Key: "primary programming language", Labels: []string{"Primary programming language"}, Kind: "text", Value: []string{"Go"}},
			{Key: "earliest start date", Labels: []string{"Earliest start date"}, Kind: "text", Value: []string{"Two weeks"}},
		},
	}
	detObs := []eval.ObservedField{
		{Index: 0, WireID: "a0", Label: "First Name", Name: "firstName", Kind: "text", Value: []string{"Alex"}, Filled: true, FillState: "confident"},
		{Index: 1, WireID: "a1", Label: "Primary programming language", Name: "lang", Kind: "text"},
		{Index: 2, WireID: "a2", Label: "How soon could you join our team?", Name: "join", Kind: "text"},
	}
	embObs := []eval.ObservedField{
		detObs[0],
		{Index: 1, WireID: "a1", Label: "Primary programming language", Name: "lang", Kind: "text", Value: []string{"Go"}, Filled: true, FillState: "review"},
		detObs[2],
	}
	rewObs := []eval.ObservedField{
		embObs[0],
		embObs[1],
		{Index: 2, WireID: "a2", Label: "How soon could you join our team?", Name: "join", Kind: "text", Value: []string{"Two weeks"}, Filled: true, FillState: "review"},
	}
	localBank := map[string][]string{"first name": {"Alex"}, "primary programming language": {"Go"}, "earliest start date": {"Two weeks"}}

	writeJSON(filepath.Join(payloadsDir, "index.json"), eval.PayloadIndex{
		Version: 1,
		Mode:    eval.ModeReplay,
		Portals: []eval.PayloadIndexEntry{{Portal: "workday", PayloadFile: "workday.json", LabelsFile: "workday.labels.json"}},
	})
	writeJSON(filepath.Join(payloadsDir, "workday.json"), eval.PortalPayload{
		Version:       1,
		Portal:        "workday",
		Mode:          eval.ModeReplay,
		Deterministic: eval.StageOutput{Stage: eval.StageDeterministic, Observed: detObs, Request: req, LocalBank: localBank},
		Embedding:     eval.StageOutput{Stage: eval.StageEmbedding, Observed: embObs, Request: req, LocalBank: localBank},
		Rework:        eval.StageOutput{Stage: eval.StageRework, Observed: rewObs, LocalBank: localBank},
	})
	writeJSON(filepath.Join(fixturesDir, "workday.labels.json"), eval.GroundTruthFile{
		Version: 1,
		Portal:  "workday",
		Fields: []eval.FieldLabel{
			{MatchName: "firstName", MatchLabel: "First Name", Category: eval.CategoryPersonal, Expected: []string{"Alex"}, Personal: true, ExpectedStage: eval.StageDeterministic},
			{MatchName: "lang", MatchLabel: "Primary programming language", Category: eval.CategoryStandard, Expected: []string{"Go"}, HeldOut: true, ExpectedStage: eval.StageEmbedding},
			{MatchName: "join", MatchLabel: "How soon could you join our team?", Category: eval.CategoryStandard, Expected: []string{"Two weeks"}, HeldOut: true, ExpectedStage: eval.StageRework},
		},
	})
	writeJSON(filepath.Join(fixturesDir, "eval-persona-bank.json"), eval.PersonaBankFile{
		Version:        1,
		PersonalValues: []string{"Alex"},
	})
	writeJSON(filepath.Join(fixturesDir, "eval-rework-replay.json"), eval.ReplayReworkFile{
		Version: 1,
		Portals: map[string]json.RawMessage{
			"workday": json.RawMessage(`{"fields":[{"id":"a2","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"from bank"}]}`),
		},
	})
	return payloadsDir, fixturesDir
}

func TestRunLiveReworkInvokesConfiguredAskerLocally(t *testing.T) {
	t.Setenv("CI", "")
	t.Setenv("GITHUB_ACTIONS", "")
	payloadsDir, fixturesDir := writeMinimalEvalFixture(t)

	prev := buildLiveReworkAsker
	t.Cleanup(func() { buildLiveReworkAsker = prev })

	invoked := 0
	var gotProvider, gotModel string
	buildLiveReworkAsker = func(_ context.Context, provider, model string) (eval.PortalAsker, time.Duration, error) {
		gotProvider, gotModel = provider, model
		return func(_ string) (autofill.Asker, error) {
			return func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
				invoked++
				return `{"fields":[{"id":"a2","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"live rework"}]}`, nil
			}, nil
		}, time.Minute, nil
	}

	err := run([]string{
		"--payloads", payloadsDir,
		"--fixtures", fixturesDir,
		"--mode", "live",
		"--live-rework",
		"--rework-provider", "claude-code",
		"--rework-model", "test-model",
		"--min-det-recall", "0.30",
		"--min-portal-det-recall", "0.30",
		// The minimal fixture has no file_upload or complex_widget field; the
		// slice floors (#686) fail closed when there is nothing to measure, so
		// this test of the live asker turns them off explicitly.
		"--min-file-attach-recall", "0",
		"--min-complex-widget-accuracy", "0",
	})
	if err != nil {
		t.Fatalf("live-rework run failed: %v", err)
	}
	if invoked != 1 || gotProvider != "claude-code" || gotModel != "test-model" {
		t.Fatalf("expected live asker invoked once with provider=claude-code model=test-model, got invoked=%d provider=%q model=%q", invoked, gotProvider, gotModel)
	}
}

func TestRunBaselineDeltaRenderingAndRegressionGate(t *testing.T) {
	payloadsDir, fixturesDir := writeMinimalEvalFixture(t)
	dir := t.TempDir()

	// 1. Malformed baseline JSON must fail clearly.
	badBaseline := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badBaseline, []byte(`{bad`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--payloads", payloadsDir, "--fixtures", fixturesDir, "--baseline", badBaseline}); err == nil || !strings.Contains(err.Error(), "baseline:") {
		t.Fatalf("want clear baseline parse error, got %v", err)
	}

	// 2. Baseline with higher Stage 1 recall (0.90 vs current 0.3333) fails --max-recall-drop=0.05 and renders delta table.
	basePortal := eval.PortalScorecard{
		Portal:        "workday",
		Deterministic: eval.StageMetrics{Stage: eval.StageDeterministic, Fillable: 10, Filled: 9, Correct: 9, Precision: 1, Recall: 0.90},
		Embedding:     eval.StageMetrics{Stage: eval.StageEmbedding, Fillable: 10, Filled: 9, Correct: 9, Precision: 1, Recall: 0.90},
		Rework:        eval.StageMetrics{Stage: eval.StageRework, Fillable: 10, Filled: 10, Correct: 10, Precision: 1, Recall: 1.00},
	}
	base := eval.Scorecard{
		Version:   1,
		Mode:      eval.ModeReplay,
		Portals:   []eval.PortalScorecard{basePortal},
		Aggregate: eval.Aggregate([]eval.PortalScorecard{basePortal}),
	}
	baseBytes, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(dir, "baseline.json")
	if err := os.WriteFile(basePath, baseBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	mdPath := filepath.Join(dir, "summary.md")
	err = run([]string{
		"--payloads", payloadsDir,
		"--fixtures", fixturesDir,
		"--baseline", basePath,
		"--max-recall-drop", "0.05",
		"--min-det-recall", "0.30",
		"--min-portal-det-recall", "0.30",
		"--summary-md", mdPath,
	})
	if err == nil || !strings.Contains(err.Error(), "baseline regression") {
		t.Fatalf("want baseline regression gate failure, got %v", err)
	}
	mdRaw, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("read summary-md: %v", err)
	}
	md := string(mdRaw)
	for _, want := range []string{"Δ Det (R / W)", "Δ Emb (R / W)", "Δ Rework (R / W)", "-0.57 / +0", "**Aggregate**"} {
		if !strings.Contains(md, want) {
			t.Errorf("summary markdown missing %q:\n%s", want, md)
		}
	}
}

// A slice with nothing to measure prints n/a: #686 printed the parser-dropzone precision of a
// portal with no dropzone as 1.00, which reads as a check that ran and passed.
func TestRenderMarkdownSliceWithNothingToMeasureIsNA(t *testing.T) {
	p := eval.PortalScorecard{
		Portal: "lever",
		Rework: eval.StageMetrics{Stage: eval.StageRework, ParserDropzoneAbstainPrecision: 1, FileUploadFillable: 2, FileUploadRecall: 0.5},
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{p}, Aggregate: eval.Aggregate([]eval.PortalScorecard{p})}
	md := renderMarkdown(sc, nil)
	var row string
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(line, "| lever |") {
			row = line
		}
	}
	cells := strings.Split(row, " | ")
	if len(cells) < 9 {
		t.Fatalf("lever row has %d cells: %q", len(cells), row)
	}
	// Portal, Det, Emb, Rework, Held-Out R, Files R, Dropzone P, Widget Acc, ...
	if got := cells[5]; got != "0.50" {
		t.Errorf("Files R=%q, want 0.50", got)
	}
	if got := cells[6]; got != "n/a" {
		t.Errorf("Dropzone P=%q, want n/a for a portal with no parser dropzone", got)
	}
	if got := cells[7]; got != "n/a" {
		t.Errorf("Widget Acc=%q, want n/a for a portal with no complex widget", got)
	}
}

// A live rework turn can outlast the browser's default waits (25 s for the Review preview, 60 s
// for the /autofill post), so the runner is told the turn budget; replay runs keep the defaults.
func TestEvalRunnerArgsCarryTheLiveTurnBudget(t *testing.T) {
	live := evalRunnerArgs("fx", "live", "out", "http://127.0.0.1:1/similar", "http://127.0.0.1:1/autofill", "", false, false, 150*time.Second)
	i := slices.Index(live, "--rework-turn-ms")
	if i < 0 || i+1 >= len(live) || live[i+1] != "150000" {
		t.Fatalf("live args = %v, want --rework-turn-ms 150000", live)
	}
	replay := evalRunnerArgs("fx", "replay", "out", "http://127.0.0.1:1/similar", "http://127.0.0.1:1/autofill", "", false, false, 0)
	if slices.Contains(replay, "--rework-turn-ms") {
		t.Fatalf("replay args = %v, want no turn budget", replay)
	}
	withScenarios := evalRunnerArgs("fx", "replay", "out", "http://127.0.0.1:1/similar", "http://127.0.0.1:1/autofill", "", false, true, 0)
	si := slices.Index(withScenarios, "--with-scenarios")
	if si < 0 || si+1 >= len(withScenarios) || withScenarios[si+1] != "true" {
		t.Fatalf("withScenarios args = %v, want --with-scenarios true", withScenarios)
	}
}

func TestRunWithScenariosGatingAndMarkdown(t *testing.T) {
	t.Setenv("CI", "")
	t.Setenv("GITHUB_ACTIONS", "")
	payloadsDir, fixturesDir := writeMinimalEvalFixture(t)

	// Without scenarios.json referenced in index.json, --with-scenarios fails the gate.
	err := run([]string{
		"--payloads", payloadsDir,
		"--fixtures", fixturesDir,
		"--with-scenarios",
		"--min-det-recall", "0.30",
		"--min-portal-det-recall", "0.30",
		"--min-file-attach-recall", "0",
		"--min-complex-widget-accuracy", "0",
	})
	if err == nil || !strings.Contains(err.Error(), "scenarios required") {
		t.Fatalf("expected missing scenarios gate failure, got %v", err)
	}

	// Write a failing scenarios.json and reference it in index.json -> gate must fail.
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
		Version:       1,
		Mode:          eval.ModeReplay,
		Portals:       []eval.PayloadIndexEntry{{Portal: "workday", PayloadFile: "workday.json", LabelsFile: "workday.labels.json"}},
		ScenariosFile: "scenarios.json",
	})
	writeJSON(filepath.Join(payloadsDir, "scenarios.json"), eval.ScenarioReport{
		Version:   1,
		Total:     1,
		Passed:    0,
		Failed:    1,
		AllPassed: false,
		Scenarios: []eval.ScenarioResult{
			{
				ID:     "rerender-persistence",
				Name:   "Re-render persistence",
				Host:   "spa.acme-careers.invalid",
				Passed: false,
				Checks: []eval.ScenarioCheck{
					{Name: "values_persisted_after_rerender", Passed: false, Detail: "firstName reset to empty"},
				},
			},
		},
	})
	err = run([]string{
		"--payloads", payloadsDir,
		"--fixtures", fixturesDir,
		"--with-scenarios",
		"--min-det-recall", "0.30",
		"--min-portal-det-recall", "0.30",
		"--min-file-attach-recall", "0",
		"--min-complex-widget-accuracy", "0",
	})
	if err == nil || !strings.Contains(err.Error(), "scenario=rerender-persistence failed") {
		t.Fatalf("expected scenario failure gate error, got %v", err)
	}

	// Passing scenarios.json with widget breakdown -> gate passes and renders markdown sections.
	writeJSON(filepath.Join(payloadsDir, "scenarios.json"), eval.ScenarioReport{
		Version:   1,
		Total:     1,
		Passed:    1,
		Failed:    0,
		AllPassed: true,
		Scenarios: []eval.ScenarioResult{
			{
				ID:     "unknown-career-site",
				Name:   "Unknown site",
				Host:   "careers.northstar-labs.invalid",
				Passed: true,
				Checks: []eval.ScenarioCheck{{Name: "custom_combobox_filled", Passed: true}},
			},
		},
		WidgetBreakdown: map[string]eval.WidgetMetrics{
			"combobox": {Fillable: 1, Correct: 1, Accuracy: 1.0},
		},
	})
	mdPath := filepath.Join(t.TempDir(), "summary.md")
	err = run([]string{
		"--payloads", payloadsDir,
		"--fixtures", fixturesDir,
		"--with-scenarios",
		"--min-det-recall", "0.30",
		"--min-portal-det-recall", "0.30",
		"--min-file-attach-recall", "0",
		"--min-complex-widget-accuracy", "0",
		"--summary-md", mdPath,
	})
	if err != nil {
		t.Fatalf("expected passing scenarios run, got %v", err)
	}
	mdRaw, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("read summary: %v", err)
	}
	md := string(mdRaw)
	for _, want := range []string{"### Stateful Scenarios", "unknown-career-site", "### Complex Widget Breakdown", "| combobox | 1 | 1 | 1.00 |"} {
		if !strings.Contains(md, want) {
			t.Errorf("summary markdown missing %q:\n%s", want, md)
		}
	}
}
