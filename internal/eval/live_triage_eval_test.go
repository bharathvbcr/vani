//go:build live_eval

package eval_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
)

// TestLiveTriageEval executes jdtriage.Triager (including ExtraSlots for
// domain_fit) against a real decision backend over testdata/drop_recall_golden.json
// under a strict decide/spend.go per-run budget cap.
//
// It is gated behind the `live_eval` build tag so offline PR runs never touch
// the network or require API secrets.
func TestLiveTriageEval(t *testing.T) {
	fx, err := eval.LoadGoldenFixture("testdata/drop_recall_golden.json")
	if err != nil {
		t.Fatalf("LoadGoldenFixture: %v", err)
	}

	budget := eval.DefaultLiveEvalBudgetUSD
	if raw := strings.TrimSpace(os.Getenv("VANI_LIVE_EVAL_BUDGET_USD")); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			t.Fatalf("invalid VANI_LIVE_EVAL_BUDGET_USD=%q: %v", raw, err)
		}
		budget = v
	}

	cfg := eval.LiveEvalConfig{
		Provider:      strings.TrimSpace(os.Getenv("VANI_LIVE_EVAL_PROVIDER")),
		Model:         strings.TrimSpace(os.Getenv("VANI_LIVE_EVAL_MODEL")),
		BudgetUSD:     budget,
		TargetSummary: fx.TargetSummary,
	}

	spendPath := filepath.Join(t.TempDir(), "live-eval-spend.json")
	decider, backendName, meter, err := eval.NewLiveDecider(cfg, spendPath)
	if err != nil {
		t.Fatalf("NewLiveDecider: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	rep, runErr := eval.RunLiveTriageEval(ctx, fx, decider, backendName, meter, cfg)
	if dir := strings.TrimSpace(os.Getenv("VANI_EVAL_REPORT_DIR")); dir != "" {
		jsonPath := filepath.Join(dir, "live-triage-report.json")
		mdPath := filepath.Join(dir, "live-triage-report.md")
		if werr := rep.WriteFiles(jsonPath, mdPath); werr != nil {
			t.Errorf("GateReport.WriteFiles: %v", werr)
		}
	}

	t.Logf("\n%s", rep.Markdown())

	if runErr != nil {
		t.Fatalf("RunLiveTriageEval failed: %v", runErr)
	}
	if !rep.Passed {
		t.Fatalf("live triage evaluation failed statistical thresholds:\n%s", strings.Join(rep.Failures, "\n"))
	}
}
