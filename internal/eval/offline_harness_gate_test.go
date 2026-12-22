package eval_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/eval/harness"
)

const (
	offlineSuitePath    = "testdata/offline_suite.json"
	offlineBaselinePath = "testdata/offline_harness_baseline.json"
)

func TestOfflineEvalHarnessGate(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")

	ctx := context.Background()
	sc, err := harness.RunFile(ctx, offlineSuitePath, harness.RunOptions{})
	if err != nil {
		t.Fatalf("harness.RunFile(%s): %v", offlineSuitePath, err)
	}

	if os.Getenv("VANI_UPDATE_OFFLINE_EVAL_BASELINE") == "1" {
		if _, err := harness.SaveBaseline(offlineBaselinePath, sc); err != nil {
			t.Fatalf("SaveBaseline(%s): %v", offlineBaselinePath, err)
		}
		t.Logf("updated offline eval baseline at %s", offlineBaselinePath)
	}

	baseline, err := harness.LoadBaseline(offlineBaselinePath)
	if err != nil {
		t.Fatalf("LoadBaseline(%s): %v", offlineBaselinePath, err)
	}
	diff := harness.CompareBaseline(baseline, sc)
	md := harness.FormatMarkdownWithBaseline(sc, diff)
	t.Log("\n" + md)

	if summaryPath := os.Getenv("VANI_OFFLINE_EVAL_SUMMARY"); summaryPath != "" {
		if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
			t.Fatalf("mkdir offline summary dir: %v", err)
		}
		if err := os.WriteFile(summaryPath, []byte(md), 0o644); err != nil {
			t.Fatalf("write offline summary %s: %v", summaryPath, err)
		}
	}
	if jsonPath := os.Getenv("VANI_OFFLINE_EVAL_JSON"); jsonPath != "" {
		outSC := sc
		outSC.Baseline = &diff
		outSC.Passed = sc.Passed && diff.Passed
		raw, err := outSC.JSON()
		if err != nil {
			t.Fatalf("scorecard JSON: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(jsonPath), 0o755); err != nil {
			t.Fatalf("mkdir offline scorecard dir: %v", err)
		}
		if err := os.WriteFile(jsonPath, raw, 0o644); err != nil {
			t.Fatalf("write offline scorecard %s: %v", jsonPath, err)
		}
	}

	if sc.Wire.ExternalRequests != 0 {
		t.Errorf("Wire.ExternalRequests = %d, want 0 (must never contact external hosts)", sc.Wire.ExternalRequests)
	}
	if !strings.HasPrefix(sc.Wire.ListenAddr, "127.0.0.1:") {
		t.Errorf("Wire.ListenAddr = %q, want 127.0.0.1:*", sc.Wire.ListenAddr)
	}
	if sc.Wire.DoerRequests == 0 || sc.Wire.OpenRouterRequests == 0 || sc.Wire.ManviLLMRequests == 0 {
		t.Errorf("expected non-zero loopback wire requests through egress.Doer, got %+v", sc.Wire)
	}
	if sc.SchemaVersion != 2 {
		t.Errorf("Scorecard.SchemaVersion = %d, want 2", sc.SchemaVersion)
	}
	if len(sc.Stages) != 5 {
		t.Fatalf("len(Stages) = %d, want 5", len(sc.Stages))
	}
	wantStages := []string{
		"listing_prefilter",
		"triage_replay",
		"calibration_relevance",
		"rankfit_fitted_relevance",
		"digest_assembly",
	}
	for i, want := range wantStages {
		if sc.Stages[i].Name != want {
			t.Errorf("Stages[%d].Name = %q, want %q", i, sc.Stages[i].Name, want)
		}
	}

	// Verify required new metrics and 95% confidence intervals on all statistical metrics.
	nonStatistical := map[string]bool{
		"top_open_expired_count":          true,
		"new_roles_max_canonical_company": true,
		"top_open_max_canonical_company":  true,
		"explore_below_fold_count":        true,
		"explore_dropped_count":           true,
		"stale_board_leak_count":          true,
	}
	seenMetrics := map[string]harness.MetricResult{}
	for _, st := range sc.Stages {
		for _, m := range st.Metrics {
			seenMetrics[m.Name] = m
			if nonStatistical[m.Name] {
				continue
			}
			if m.CILo == nil || m.CIHi == nil {
				t.Errorf("statistical metric %s.%s missing 95%% CI (CILo=%v, CIHi=%v)", st.Name, m.Name, m.CILo, m.CIHi)
				continue
			}
			if *m.CILo > *m.CIHi {
				t.Errorf("metric %s.%s has inverted CI [%.4f, %.4f]", st.Name, m.Name, *m.CILo, *m.CIHi)
			}
			if m.SampleN <= 0 {
				t.Errorf("statistical metric %s.%s has SampleN = %d, want > 0", st.Name, m.Name, m.SampleN)
			}
			if m.CIMethod == "" {
				t.Errorf("statistical metric %s.%s has empty CIMethod", st.Name, m.Name)
			}
		}
	}
	for _, req := range []string{
		"prefilter_recall",
		"prefilter_expected_drop_rate",
		"prefilter_audit_capture_rate",
		"role_fit_log_loss",
		"domain_fit_log_loss",
		"platt_role_fit_log_loss_improvement",
		"platt_domain_fit_log_loss_improvement",
		"platt_fallback_log_loss_improvement",
	} {
		if _, ok := seenMetrics[req]; !ok {
			t.Errorf("scorecard missing required metric %q", req)
		}
	}
	scMD := sc.Markdown()
	for _, col := range []string{"| 95% CI |", "| SampleN |"} {
		if !strings.Contains(scMD, col) {
			t.Errorf("Scorecard.Markdown() missing %q column", col)
		}
	}

	if !sc.Passed {
		for _, b := range sc.Breached() {
			t.Errorf("BREACH %s.%s: got %.4f, want %s %.4f (delta %+.4f) %s",
				b.Stage, b.Name, b.Value, b.Op, b.Threshold, b.Delta, b.Detail)
		}
	}
	if !diff.Passed {
		for _, r := range diff.Regressions {
			t.Errorf("BASELINE REGRESSION: %s", r)
		}
	}

	// Verify determinism across repeated runs (ignoring ephemeral loopback port).
	sc2, err := harness.RunFile(ctx, offlineSuitePath, harness.RunOptions{})
	if err != nil {
		t.Fatalf("second harness.RunFile: %v", err)
	}
	sc.Wire.ListenAddr = ""
	sc2.Wire.ListenAddr = ""
	if !reflect.DeepEqual(sc, sc2) {
		t.Error("offline eval harness scorecard is not deterministic across repeated runs")
	}
}

func TestOfflineEvalHarnessSensitivity(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")

	suite, _, err := harness.LoadSuite(offlineSuitePath)
	if err != nil {
		t.Fatalf("harness.LoadSuite: %v", err)
	}

	results := harness.RunSensitivityChecks(context.Background(), suite)
	if len(results) < 10 {
		t.Fatalf("len(RunSensitivityChecks) = %d, want at least 10", len(results))
	}
	seen := map[string]bool{}
	for _, r := range results {
		seen[r.Name] = true
		t.Logf("sensitivity %-28s passed=%v rule7=%v detail=%s", r.Name, r.Passed, r.Rule7Preserved, r.Detail)
		if !r.Passed {
			t.Errorf("sensitivity check %q failed: expected breach %q, got %v (%s)",
				r.Name, r.ExpectedBreach, r.BreachedMetrics, r.Detail)
		}
		if !r.Rule7Preserved {
			t.Errorf("sensitivity check %q violated Rule 7 (Unsure preservation)", r.Name)
		}
	}
	for _, want := range []string{"prefilter_false_drop", "tail_overconfidence_log_loss"} {
		if !seen[want] {
			t.Errorf("RunSensitivityChecks missing %q", want)
		}
	}
}

// A floor the suite cannot meet must fail the gate and name the metric: the
// gate is a check that can come out the other way (ported from #654's CLI test).
func TestOfflineEvalHarnessBreachFails(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")

	suite, _, err := harness.LoadSuite(offlineSuitePath)
	if err != nil {
		t.Fatalf("harness.LoadSuite: %v", err)
	}
	suite.Thresholds.MaxRoleFitBrier = 0.001
	sc, err := harness.Run(context.Background(), suite, harness.RunOptions{})
	if err != nil {
		t.Fatalf("harness.Run: %v", err)
	}
	if sc.Passed {
		t.Fatal("gate passed with an impossible role_fit Brier ceiling")
	}
	found := false
	for _, b := range sc.Breached() {
		if b.Name == "role_fit_brier" {
			found = true
		}
	}
	if !found {
		t.Errorf("breaches %+v do not name role_fit_brier", sc.Breached())
	}

	// Verify Stage 2 log-loss ceiling breach fails and names role_fit_log_loss.
	suiteLL, _, err := harness.LoadSuite(offlineSuitePath)
	if err != nil {
		t.Fatalf("harness.LoadSuite: %v", err)
	}
	suiteLL.Thresholds.MaxRoleFitLogLoss = 0.01
	scLL, err := harness.Run(context.Background(), suiteLL, harness.RunOptions{})
	if err != nil {
		t.Fatalf("harness.Run(log_loss): %v", err)
	}
	if scLL.Passed {
		t.Fatal("gate passed with an impossible role_fit_log_loss ceiling")
	}
	foundLL := false
	for _, b := range scLL.Breached() {
		if b.Name == "role_fit_log_loss" {
			foundLL = true
		}
	}
	if !foundLL {
		t.Errorf("breaches %+v do not name role_fit_log_loss", scLL.Breached())
	}

	// Verify Stage 3 Platt log-loss improvement floor breach fails and names platt_role_fit_log_loss_improvement.
	suitePlatt, _, err := harness.LoadSuite(offlineSuitePath)
	if err != nil {
		t.Fatalf("harness.LoadSuite: %v", err)
	}
	suitePlatt.Thresholds.MinPlattLogLossImprovement = 0.99
	scPlatt, err := harness.Run(context.Background(), suitePlatt, harness.RunOptions{})
	if err != nil {
		t.Fatalf("harness.Run(platt_log_loss): %v", err)
	}
	if scPlatt.Passed {
		t.Fatal("gate passed with an impossible platt_role_fit_log_loss_improvement floor")
	}
	foundPlatt := false
	for _, b := range scPlatt.Breached() {
		if b.Name == "platt_role_fit_log_loss_improvement" {
			foundPlatt = true
		}
	}
	if !foundPlatt {
		t.Errorf("breaches %+v do not name platt_role_fit_log_loss_improvement", scPlatt.Breached())
	}
}
