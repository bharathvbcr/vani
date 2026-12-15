package eval_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/eval/harness"
)

const offlineSuitePath = "testdata/offline_suite.json"

func TestOfflineEvalHarnessGate(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")

	ctx := context.Background()
	sc, err := harness.RunFile(ctx, offlineSuitePath, harness.RunOptions{})
	if err != nil {
		t.Fatalf("harness.RunFile(%s): %v", offlineSuitePath, err)
	}

	t.Log("\n" + sc.Markdown())

	if sc.Wire.ExternalRequests != 0 {
		t.Errorf("Wire.ExternalRequests = %d, want 0 (must never contact external hosts)", sc.Wire.ExternalRequests)
	}
	if !strings.HasPrefix(sc.Wire.ListenAddr, "127.0.0.1:") {
		t.Errorf("Wire.ListenAddr = %q, want 127.0.0.1:*", sc.Wire.ListenAddr)
	}
	if sc.Wire.DoerRequests == 0 || sc.Wire.OpenRouterRequests == 0 || sc.Wire.ManviLLMRequests == 0 {
		t.Errorf("expected non-zero loopback wire requests through egress.Doer, got %+v", sc.Wire)
	}
	if len(sc.Stages) != 3 {
		t.Fatalf("len(Stages) = %d, want 3", len(sc.Stages))
	}
	if !sc.Passed {
		for _, b := range sc.Breached() {
			t.Errorf("BREACH %s.%s: got %.4f, want %s %.4f (delta %+.4f) %s",
				b.Stage, b.Name, b.Value, b.Op, b.Threshold, b.Delta, b.Detail)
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
	if len(results) < 5 {
		t.Fatalf("len(RunSensitivityChecks) = %d, want at least 5", len(results))
	}
	for _, r := range results {
		t.Logf("sensitivity %-28s passed=%v rule7=%v detail=%s", r.Name, r.Passed, r.Rule7Preserved, r.Detail)
		if !r.Passed {
			t.Errorf("sensitivity check %q failed: expected breach %q, got %v (%s)",
				r.Name, r.ExpectedBreach, r.BreachedMetrics, r.Detail)
		}
		if !r.Rule7Preserved {
			t.Errorf("sensitivity check %q violated Rule 7 (Unsure preservation)", r.Name)
		}
	}
}
