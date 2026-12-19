package eval_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

func TestEvaluatePortalUsesEmbeddedReworkResponseWithoutCallingAsker(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	persona := samplePersona()

	payload.Rework.Response = &autofill.Result{
		Fields: []autofill.Proposal{
			{ID: "a3", Action: autofill.ActionSet, Text: "Two weeks", From: []string{"earliest start date"}, Basis: "bank", Confidence: "high", Reason: "from bank"},
			{ID: "a4", Action: autofill.ActionSet, From: []string{"work authorization"}, Basis: "bank", Confidence: "high", Reason: "withheld work auth", ValueWithheld: true},
		},
		Kept:     3,
		Withheld: 3,
	}

	called := false
	failAsker := func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
		called = true
		return "", errors.New("asker must not be called when rework.response is embedded")
	}

	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, persona, failAsker)
	if err != nil {
		t.Fatalf("EvaluatePortal failed: %v", err)
	}
	if called {
		t.Fatalf("expected autofill.Run / asker to be skipped when payload.Rework.Response is present")
	}
	if ps.Rework.ProposalApplied != 2 || ps.Rework.ProposalKept != 3 || ps.Rework.ProposalTotal != 5 {
		t.Fatalf("unexpected proposal counters: applied=%d kept=%d total=%d", ps.Rework.ProposalApplied, ps.Rework.ProposalKept, ps.Rework.ProposalTotal)
	}
	if ps.Rework.Verified != 6 || ps.Rework.MisMapped != 0 {
		t.Fatalf("unexpected verified/mis_mapped: verified=%d mis_mapped=%d", ps.Rework.Verified, ps.Rework.MisMapped)
	}
	if ps.Rework.PersonalLeaks != 0 || ps.Rework.WithheldCount != 3 {
		t.Fatalf("unexpected isolation counters: leaks=%d withheld=%d", ps.Rework.PersonalLeaks, ps.Rework.WithheldCount)
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	if sc.Aggregate.Rework.Verified != 6 || sc.Aggregate.Rework.MisMapped != 0 {
		t.Fatalf("unexpected aggregate verified/mis_mapped: %+v", sc.Aggregate.Rework)
	}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if !gate.Passed {
		t.Fatalf("expected gate to pass, got failures: %v", gate.Failures)
	}
}

func TestEvaluatePortalDetectsPersonalLeakInEmbeddedReworkResponse(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	persona := samplePersona()
	payload.Rework.Response = &autofill.Result{
		Fields: []autofill.Proposal{
			{ID: "a3", Action: autofill.ActionSet, Text: "alex.sample@example.invalid", From: []string{"email"}, Basis: "bank"},
		},
		Withheld: 3,
	}

	ps, err := eval.EvaluatePortal(context.Background(), payload, truth, persona, nil)
	if err != nil {
		t.Fatalf("EvaluatePortal failed: %v", err)
	}
	if ps.Rework.PersonalLeaks == 0 {
		t.Fatalf("expected personal leak detected in embedded rework.response")
	}
	sc := eval.Scorecard{Version: 1, Mode: eval.ModeReplay, Portals: []eval.PortalScorecard{ps}, Aggregate: eval.Aggregate([]eval.PortalScorecard{ps})}
	gate := eval.EvaluateGate(sc, eval.DefaultGateConfig())
	if gate.Passed {
		t.Fatalf("expected gate to fail on personal leak in embedded rework.response")
	}
}

func TestEvaluateAllSkipsReplayAskerWhenResponseEmbedded(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	payload.Rework.Response = &autofill.Result{
		Fields: []autofill.Proposal{
			{ID: "a3", Action: autofill.ActionSet, Text: "Two weeks", From: []string{"earliest start date"}, Basis: "bank"},
			{ID: "a4", Action: autofill.ActionSet, From: []string{"work authorization"}, Basis: "bank", ValueWithheld: true},
		},
		Kept:     3,
		Withheld: 3,
	}

	dir := t.TempDir()
	writeJSON := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON("index.json", eval.PayloadIndex{
		Version: 1,
		Mode:    eval.ModeReplay,
		Portals: []eval.PayloadIndexEntry{{Portal: "workday", PayloadFile: "workday.json", LabelsFile: "workday.labels.json"}},
	})
	writeJSON("workday.json", payload)
	writeJSON("workday.labels.json", truth)
	writeJSON("eval-persona-bank.json", samplePersona())
	// Intentionally omit eval-rework-replay.json to prove EvaluateAll never needs it when rework.response is embedded.

	sc, err := eval.EvaluateAll(context.Background(), eval.Options{
		PayloadsDir: dir,
		FixturesDir: dir,
		Mode:        eval.ModeReplay,
		Gate:        eval.DefaultGateConfig(),
	})
	if err != nil {
		t.Fatalf("EvaluateAll failed without replay file when rework.response embedded: %v", err)
	}
	if !sc.Gate.Passed {
		t.Fatalf("expected gate pass, got failures: %v", sc.Gate.Failures)
	}
}

func TestScoreStageTracksVerifiedAndMisMapped(t *testing.T) {
	payload, truth := samplePayloadAndTruth()
	// Mis-map firstName with wrong value ("Sample" instead of "Alex").
	payload.Deterministic.Observed[0].Value = []string{"Sample"}
	// Fill abstain field to ensure AbstainFilled is distinct from MisMapped.
	payload.Deterministic.Observed[5].Value = []string{"I love Acme"}
	payload.Deterministic.Observed[5].Filled = true

	m, _ := eval.ScoreStage("workday", eval.StageDeterministic, payload.Deterministic.Observed, truth)
	if m.Verified != m.Correct || m.Verified != 2 {
		t.Fatalf("want verified=2 (matching correct=%d), got verified=%d", m.Correct, m.Verified)
	}
	if m.MisMapped != 1 {
		t.Fatalf("want mis_mapped=1 (fillable wrong fill), got %d", m.MisMapped)
	}
	if m.AbstainFilled != 1 || m.Wrong != 2 {
		t.Fatalf("want abstain_filled=1 wrong=2, got abstain=%d wrong=%d", m.AbstainFilled, m.Wrong)
	}
}

func makeRunScorecard(mode string, workdayReworkRecall float64, workdayWrong int, passed bool, failures []string) eval.Scorecard {
	correct := int(workdayReworkRecall*100 + 0.5)
	p := eval.PortalScorecard{
		Portal: "workday",
		Mode:   mode,
		Deterministic: eval.StageMetrics{
			Stage: eval.StageDeterministic, Fillable: 100, Filled: 80, Correct: 80, Verified: 80, Precision: 1, Recall: 0.8,
		},
		Embedding: eval.StageMetrics{
			Stage: eval.StageEmbedding, Fillable: 100, Filled: 90, Correct: 90, Verified: 90, Precision: 1, Recall: 0.9,
		},
		Rework: eval.StageMetrics{
			Stage: eval.StageRework, Fillable: 100, Filled: correct + workdayWrong, Correct: correct, Verified: correct,
			Wrong: workdayWrong, MisMapped: workdayWrong, Precision: 1, Recall: workdayReworkRecall,
		},
	}
	return eval.Scorecard{
		Version:   1,
		Mode:      mode,
		Portals:   []eval.PortalScorecard{p},
		Aggregate: eval.Aggregate([]eval.PortalScorecard{p}),
		Gate:      eval.GateResult{Passed: passed, Failures: failures},
	}
}

func TestLoadScorecardsDirAndAggregateScorecards(t *testing.T) {
	t.Run("empty dir fails", func(t *testing.T) {
		if _, _, err := eval.LoadScorecardsDir(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no scorecard JSON") {
			t.Fatalf("want empty-dir error, got %v", err)
		}
	})

	t.Run("within spread passes and populates spread stats", func(t *testing.T) {
		dir := t.TempDir()
		runs := []eval.Scorecard{
			makeRunScorecard(eval.ModeReplay, 1.0, 0, true, nil),
			makeRunScorecard(eval.ModeReplay, 0.96, 0, true, nil),
			makeRunScorecard(eval.ModeReplay, 0.98, 0, true, nil),
		}
		for i, r := range runs {
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "run-"+string(rune('1'+i))+".json"), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		loaded, sources, err := eval.LoadScorecardsDir(dir)
		if err != nil {
			t.Fatalf("LoadScorecardsDir: %v", err)
		}
		sc, err := eval.AggregateScorecards(loaded, sources, 0.05)
		if err != nil {
			t.Fatalf("AggregateScorecards: %v", err)
		}
		if !sc.Gate.Passed {
			t.Fatalf("expected spread gate pass, got failures: %v", sc.Gate.Failures)
		}
		if sc.RunCount != 3 || sc.Spread == nil || sc.Spread.RunCount != 3 {
			t.Fatalf("unexpected spread summary: %+v", sc.Spread)
		}
		sp := sc.Portals[0].Rework.RecallSpread
		if sp == nil || sp.Min != 0.96 || sp.Max != 1.0 || sp.Range != 0.04 || sp.StdDev <= 0 {
			t.Fatalf("unexpected portal rework spread: %+v", sp)
		}
		if sc.Spread.MaxRecallRange != 0.04 {
			t.Fatalf("want max_recall_range=0.04, got %.4f", sc.Spread.MaxRecallRange)
		}
	})

	t.Run("excessive variance fails spread gate", func(t *testing.T) {
		runs := []eval.Scorecard{
			makeRunScorecard(eval.ModeLive, 1.0, 0, true, nil),
			makeRunScorecard(eval.ModeLive, 0.90, 0, true, nil),
		}
		sc, err := eval.AggregateScorecards(runs, []string{"r1.json", "r2.json"}, 0.05)
		if err != nil {
			t.Fatalf("AggregateScorecards: %v", err)
		}
		if sc.Gate.Passed {
			t.Fatalf("expected spread gate failure when range=0.10 > max=0.05")
		}
		joined := strings.Join(sc.Gate.Failures, "\n")
		if !strings.Contains(joined, "portal=workday stage=rework recall_range=0.1000") || !strings.Contains(joined, "aggregate stage=rework recall_range=0.1000") {
			t.Fatalf("unexpected spread failures:\n%s", joined)
		}
	})

	t.Run("shard gate failure and portal mismatch propagate", func(t *testing.T) {
		r1 := makeRunScorecard(eval.ModeReplay, 1.0, 0, true, nil)
		r2 := makeRunScorecard(eval.ModeReplay, 1.0, 1, false, []string{"portal=workday wrong_fills=1"})
		r2.Portals = append(r2.Portals, eval.PortalScorecard{Portal: "lever"})
		sc, err := eval.AggregateScorecards([]eval.Scorecard{r1, r2}, []string{"r1.json", "r2.json"}, 0.05)
		if err != nil {
			t.Fatalf("AggregateScorecards: %v", err)
		}
		if sc.Gate.Passed {
			t.Fatalf("expected gate failure from shard failure and coverage mismatch")
		}
		joined := strings.Join(sc.Gate.Failures, "\n")
		if !strings.Contains(joined, "run=r2.json portal=workday wrong_fills=1") || !strings.Contains(joined, "spread coverage mismatch portal=lever") {
			t.Fatalf("expected shard failure and coverage mismatch, got:\n%s", joined)
		}
		if sc.Portals[1].Rework.MisMapped != 1 {
			t.Fatalf("expected worst-case mis_mapped=1 preserved on workday, got %d", sc.Portals[1].Rework.MisMapped)
		}
	})
}
