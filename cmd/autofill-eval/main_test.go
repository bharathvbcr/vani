package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

// A threshold that is not a finite rate in [0, 1] is a malformed flag, refused before
// any payload is read: NaN makes every comparison false, so a NaN floor would let a
// portal with zero recall pass.
func TestRunRejectsNonFiniteOrOutOfRangeThresholds(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-payloads")
	flags := []string{
		"min-precision", "min-recall", "min-portal-recall", "min-portal-det-recall",
		"min-portal-emb-recall", "min-portal-held-out-recall", "min-held-out-recall",
		"min-det-recall", "min-emb-recall", "max-recall-drop", "max-rejection-rate",
	}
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

// CI never reaches live mode: --mode live is refused before any server starts when CI or
// GITHUB_ACTIONS is set, and stays available locally when neither is.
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
		})
	}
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

func TestRefuseLiveReworkInCI(t *testing.T) {
	envOf := func(kv map[string]string) func(string) string {
		return func(k string) string { return kv[k] }
	}
	// Blocked on PR workflows even if VANI_ALLOW_LIVE_REWORK_CI=1 is set.
	for _, event := range []string{"pull_request", "pull_request_target"} {
		err := refuseLiveInCI(eval.ModeReplay, true, envOf(map[string]string{
			"GITHUB_ACTIONS":            "true",
			"GITHUB_EVENT_NAME":         event,
			"VANI_ALLOW_LIVE_REWORK_CI": "1",
		}))
		if err == nil || !strings.Contains(err.Error(), "refused in CI") {
			t.Fatalf("event=%s: expected --live-rework refused, got %v", event, err)
		}
	}
	// Blocked in CI without explicit opt-in.
	if err := refuseLiveInCI(eval.ModeReplay, true, envOf(map[string]string{
		"GITHUB_ACTIONS":    "true",
		"GITHUB_EVENT_NAME": "schedule",
	})); err == nil || !strings.Contains(err.Error(), "VANI_ALLOW_LIVE_REWORK_CI") {
		t.Fatalf("expected missing opt-in error, got %v", err)
	}
	// Blocked on push events even with opt-in.
	if err := refuseLiveInCI(eval.ModeReplay, true, envOf(map[string]string{
		"GITHUB_ACTIONS":            "true",
		"GITHUB_EVENT_NAME":         "push",
		"VANI_ALLOW_LIVE_REWORK_CI": "1",
	})); err == nil || !strings.Contains(err.Error(), "refused in CI") {
		t.Fatalf("expected push event refused, got %v", err)
	}
	// Allowed on schedule and workflow_dispatch with explicit opt-in.
	for _, event := range []string{"schedule", "workflow_dispatch"} {
		if err := refuseLiveInCI(eval.ModeReplay, true, envOf(map[string]string{
			"GITHUB_ACTIONS":            "true",
			"GITHUB_EVENT_NAME":         event,
			"VANI_ALLOW_LIVE_REWORK_CI": "1",
		})); err != nil {
			t.Fatalf("event=%s: expected allowed, got %v", event, err)
		}
	}
}

func TestRenderMarkdownWithBaselineDeltaColumns(t *testing.T) {
	sc := eval.Scorecard{
		Version: 1,
		Mode:    eval.ModeReplay,
		Portals: []eval.PortalScorecard{
			{
				Portal:        "greenhouse",
				Deterministic: eval.StageMetrics{Precision: 1, Recall: 0.90, F1: 0.95},
				Embedding:     eval.StageMetrics{Precision: 1, Recall: 1.00, F1: 1.00},
				Rework:        eval.StageMetrics{Precision: 1, Recall: 1.00, F1: 1.00, HeldOutRecall: 1.00},
			},
		},
		Aggregate: eval.AggregateScorecard{
			Deterministic: eval.StageMetrics{Precision: 1, Recall: 0.90, F1: 0.95},
			Embedding:     eval.StageMetrics{Precision: 1, Recall: 1.00, F1: 1.00},
			Rework:        eval.StageMetrics{Precision: 1, Recall: 1.00, F1: 1.00, HeldOutRecall: 1.00},
		},
		Gate: eval.GateResult{Passed: true},
		Baseline: &eval.BaselineDiff{
			BaselineMode:  eval.ModeReplay,
			MaxRecallDrop: 0.02,
			Aggregate: eval.StageDelta{
				DeterministicRecallDelta: 0.05,
				EmbeddingRecallDelta:     0.00,
				ReworkRecallDelta:        -0.01,
			},
			Portals: map[string]eval.PortalDelta{
				"greenhouse": {
					Portal:                   "greenhouse",
					DeterministicRecallDelta: 0.05,
					EmbeddingRecallDelta:     0.00,
					ReworkRecallDelta:        -0.01,
				},
			},
		},
	}
	md := renderMarkdown(sc)
	for _, want := range []string{"Δ Det R", "Δ Emb R", "Δ Rework R", "+0.05", "+0.00", "-0.01", "**Gate:** PASS"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}
}
