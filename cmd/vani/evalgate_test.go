package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/eval/harness"
)

func TestEvalGateCLISuccessAndArtifacts(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")

	suitePath := filepath.Join("..", "..", "internal", "eval", "testdata", "offline_suite.json")
	tmpDir := t.TempDir()
	jsonOut := filepath.Join(tmpDir, "out", "scorecard.json")
	mdOut := filepath.Join(tmpDir, "out", "scorecard.md")

	var stdout, stderr bytes.Buffer
	e := &env{
		stdout: &stdout,
		stderr: &stderr,
	}
	if err := e.cmdEval([]string{
		"gate",
		"--suite", suitePath,
		"--json-out", jsonOut,
		"--markdown-out", mdOut,
	}); err != nil {
		t.Fatalf("cmdEval gate failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}

	if !strings.Contains(stdout.String(), "# Vani Offline Eval Gate Scorecard (PASS)") {
		t.Errorf("stdout missing PASS scorecard header:\n%s", stdout.String())
	}

	rawJSON, err := os.ReadFile(jsonOut)
	if err != nil {
		t.Fatalf("read json-out: %v", err)
	}
	var sc harness.Scorecard
	if err := json.Unmarshal(rawJSON, &sc); err != nil {
		t.Fatalf("unmarshal json-out: %v", err)
	}
	if !sc.Passed || sc.SchemaVersion != harness.ScorecardSchemaVersion {
		t.Fatalf("json-out scorecard passed=%v schema=%d, want true/%d", sc.Passed, sc.SchemaVersion, harness.ScorecardSchemaVersion)
	}
	if sc.Wire.ExternalRequests != 0 {
		t.Errorf("ExternalRequests = %d, want 0", sc.Wire.ExternalRequests)
	}

	rawMD, err := os.ReadFile(mdOut)
	if err != nil {
		t.Fatalf("read markdown-out: %v", err)
	}
	if !strings.Contains(string(rawMD), "role_fit_brier") || !strings.Contains(string(rawMD), "platt_fallback_brier_improvement") {
		t.Errorf("markdown-out missing expected metrics:\n%s", string(rawMD))
	}
}

func TestEvalGateCLIJSONAndBreachNonZero(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")

	suitePath := filepath.Join("..", "..", "internal", "eval", "testdata", "offline_suite.json")
	suite, _, err := harness.LoadSuite(suitePath)
	if err != nil {
		t.Fatalf("LoadSuite: %v", err)
	}
	// Set an impossible Brier ceiling to guarantee a breach.
	suite.Thresholds.MaxRoleFitBrier = 0.001
	raw, err := json.MarshalIndent(suite, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent: %v", err)
	}
	badSuitePath := filepath.Join(t.TempDir(), "breached_suite.json")
	if err := os.WriteFile(badSuitePath, raw, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var stdout, stderr bytes.Buffer
	e := &env{
		stdout: &stdout,
		stderr: &stderr,
	}
	err = e.cmdEval([]string{"gate", "--suite", badSuitePath, "--json"})
	if err == nil {
		t.Fatalf("expected non-zero error on breached floor, got nil\nstdout:\n%s", stdout.String())
	}
	if code := exitCode("eval", err); code == 0 {
		t.Fatalf("exitCode = %d, want non-zero", code)
	}
	if !strings.Contains(stdout.String(), `"role_fit_brier"`) {
		t.Errorf("--json stdout should still emit scorecard with breached metric:\n%s", stdout.String())
	}
}
