package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

func seedEvalGateState(t *testing.T, stateDir string, n int) {
	t.Helper()
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := eval.NewStore(filepath.Join(stateDir, "eval", "labels"), filepath.Join(stateDir, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		key := posting.Key(fmt.Sprintf("gh:secretcorp-%02d:%03d", i%5, i))
		want := i%4 == 0
		verdict := "no"
		fitVal := "adjacent"
		fitP := "0.2000"
		cov := "95"
		postedAt := jobsT0.AddDate(0, 0, -1)
		title := fmt.Sprintf("SecretTitle-%03d Jordan Rivera", i)
		desc := fmt.Sprintf("Confidential JD description for Jordan Rivera at https://secretcorp.example/jobs/%d", i)
		if want {
			verdict = "yes"
			fitVal = "strong_fit"
			fitP = "0.9200"
			cov = "75"
			postedAt = jobsT0.AddDate(0, 0, -1)
		} else if i%4 == 1 {
			fitVal = "partial_fit"
			fitP = "0.2000"
			cov = "95"
		}
		p := posting.Posting{
			Key:         key,
			ATS:         "gh",
			Company:     fmt.Sprintf("SecretCorp %d", i%5),
			Title:       title,
			URL:         fmt.Sprintf("https://secretcorp.example/jobs/%d", i),
			Description: desc,
			PostedAt:    postedAt,
		}
		ann := map[string]string{
			"triage.role_fit":         fitVal,
			"triage.role_fit.reading": "answered",
			"triage.role_fit.backend": "d1-ultra",
			"triage.role_fit.p":       fitP,
			ledger.AnnCoverage:        cov,
		}
		ev := ledger.Event{V: 1, At: jobsT0, Key: key, Status: posting.Triaged, Posting: &p, Annotations: ann}
		if err := l.Append(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		entry := eval.Entry{
			V:         eval.SchemaVersion,
			Key:       key,
			Labels:    map[string]string{eval.WouldApply: verdict},
			LabeledAt: jobsT0,
			Source:    fmt.Sprintf("decile:%d", (i%10)+1),
			PSelect:   0.1,
		}
		if err := s.Put(entry); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestEvalGateMissingSnapshotFailsExplicitly(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")

	_, stderr := mustCode(t, 1, "eval", "gate")
	if !strings.Contains(stderr, "no local snapshot") {
		t.Fatalf("missing snapshot stderr = %q, want diagnostic naming missing snapshot", stderr)
	}

	stdout, _ := mustCode(t, 1, "eval", "gate", "--json")
	var rep map[string]any
	if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
		t.Fatalf("invalid JSON on missing snapshot: %v\n%s", err, stdout)
	}
	if errStr, _ := rep["error"].(string); !strings.Contains(errStr, "no local snapshot") {
		t.Fatalf("missing snapshot JSON error = %q, want diagnostic", errStr)
	}
}

func TestExportEvalSnapshotScrubsAndRefusesGitRepo(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	seedEvalGateState(t, stateDir, 24)

	// Refuse writing inside a Git repository.
	fakeRepo := t.TempDir()
	if err := os.Mkdir(filepath.Join(fakeRepo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, stderr := mustCode(t, 1, "export", "eval-snapshot", "--out", filepath.Join(fakeRepo, "snapshot.json"))
	if !strings.Contains(stderr, "Git repository") {
		t.Fatalf("expected Git repo refusal, got stderr=%q", stderr)
	}

	// Export into stateDir succeeds and strips all free text / PII.
	stdout, _ := mustCode(t, 0, "export", "eval-snapshot")
	if !strings.Contains(stdout, "exported 24 scrubbed posting(s)") {
		t.Fatalf("export stdout = %q", stdout)
	}
	snapPath := filepath.Join(stateDir, "eval", "gate", "snapshot.json")
	raw, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("read exported snapshot: %v", err)
	}
	text := string(raw)
	for _, leak := range []string{"SecretCorp", "SecretTitle", "Jordan Rivera", "Confidential JD", "secretcorp.example", "gh:secretcorp"} {
		if strings.Contains(text, leak) {
			t.Errorf("exported snapshot leaked %q", leak)
		}
	}
}

func TestEvalGateEndToEndReplayAndRegressions(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	seedEvalGateState(t, stateDir, 40)

	// 1. Export local scrubbed snapshot.
	mustCode(t, 0, "export", "eval-snapshot")

	// 2. Without a baseline, eval gate fails explicitly rather than passing silently.
	_, stderr := mustCode(t, 1, "eval", "gate")
	if !strings.Contains(stderr, "no local baseline") {
		t.Fatalf("missing baseline stderr = %q", stderr)
	}

	// 3. Pin baseline.
	baseOut, _ := mustCode(t, 0, "eval", "gate", "--write-baseline")
	if !strings.Contains(baseOut, "## Precision@K") || !strings.Contains(baseOut, "## Backend Brier Scores") {
		t.Fatalf("baseline markdown missing tables:\n%s", baseOut)
	}

	// 4. Re-running gate against identical snapshot passes deterministically and writes MD + JSON reports.
	reportDir := t.TempDir()
	mdPath := filepath.Join(reportDir, "gate.md")
	jsonPath := filepath.Join(reportDir, "gate.json")
	passMD, _ := mustCode(t, 0, "eval", "gate", "--out-md", mdPath, "--out-json", jsonPath)
	if !strings.Contains(passMD, "# Vani Eval Gate (PASS)") {
		t.Fatalf("expected PASS report:\n%s", passMD)
	}
	if b, err := os.ReadFile(mdPath); err != nil || !strings.Contains(string(b), "| Priority | 5 |") {
		t.Fatalf("out-md missing Priority@5 row: err=%v\n%s", err, string(b))
	}
	if b, err := os.ReadFile(jsonPath); err != nil || !strings.Contains(string(b), `"passed": true`) {
		t.Fatalf("out-json missing passed:true: err=%v\n%s", err, string(b))
	}

	// 5. Planted weight regression fails with exit code 1: over-weighting Coverage
	// promotes high-coverage non-wanted postings above strong_fit wanted ones.
	badShares := rankfit.Shares{Fit: 0.001, Coverage: 0.994, Semantic: 0.001, Keyword: 0.001, Title: 0.001, Employer: 0.002}
	badWeightsFile := rankfit.File{V: rankfit.FileVersion, FittedAt: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), Shares: &badShares}
	badWeightsPath := filepath.Join(t.TempDir(), "bad-weights.json")
	if err := rankfit.Write(badWeightsPath, badWeightsFile); err != nil {
		t.Fatalf("write bad weights: %v", err)
	}
	wOut, _ := mustCode(t, 1, "eval", "gate", "--fit=false", "--weights", badWeightsPath, "--json")
	var wReply evalGateReply
	if err := json.Unmarshal([]byte(wOut), &wReply); err != nil {
		t.Fatalf("unmarshal weight regression json: %v\n%s", err, wOut)
	}
	if wReply.Report == nil || wReply.Report.Passed || len(wReply.Report.Regressions) == 0 {
		t.Fatalf("expected weight regression failure in JSON report: %+v", wReply)
	}

	// 6. Planted calibration regression fails with exit code 1 on Brier score.
	badCalFile := rankfit.File{
		V:        rankfit.FileVersion,
		FittedAt: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
		Calibration: map[string]jobinsight.Calibration{
			"d1-ultra": {A: 0.1, B: -6.0, UsesP: true},
		},
	}
	badCalPath := filepath.Join(t.TempDir(), "bad-cal.json")
	if err := rankfit.Write(badCalPath, badCalFile); err != nil {
		t.Fatalf("write bad cal: %v", err)
	}
	cOut, _ := mustCode(t, 1, "eval", "gate", "--fit=false", "--weights", badCalPath)
	if !strings.Contains(cOut, "# Vani Eval Gate (FAIL)") || !strings.Contains(cOut, "Brier") {
		t.Fatalf("expected Brier FAIL report:\n%s", cOut)
	}
}

func TestTestScriptEvalGateHook(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("scripts/test.sh is a bash script")
	}
	passBin := filepath.Join(t.TempDir(), "fake-vani-pass")
	if err := os.WriteFile(passBin, []byte("#!/bin/sh\necho 'eval gate pass'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, code, _ := runTestScript(t, []string{"FAKE_BUN=pass", "VANI_EVAL_GATE_BIN=" + passBin}, "--suite", "bun", "--eval-gate")
	if code != 0 || !strings.Contains(out, "evalgate") {
		t.Fatalf("expected evalgate pass: code=%d\n%s", code, out)
	}

	failBin := filepath.Join(t.TempDir(), "fake-vani-fail")
	if err := os.WriteFile(failBin, []byte("#!/bin/sh\necho 'regression detected'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, code, _ = runTestScript(t, []string{"FAKE_BUN=pass", "VANI_EVAL_GATE_BIN=" + failBin}, "--suite", "bun", "--eval-gate")
	if code == 0 || !strings.Contains(out, "evalgate") {
		t.Fatalf("expected evalgate fail: code=%d\n%s", code, out)
	}
}
