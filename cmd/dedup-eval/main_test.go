package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/pipeline/dedupeval"
)

func TestCLIReplayPassesAndWritesArtifacts(t *testing.T) {
	corpusDir := filepath.Join("..", "..", "internal", "pipeline", "testdata", "dedup-eval")
	tmp := t.TempDir()
	outJSON := filepath.Join(tmp, "scorecard.json")
	outMD := filepath.Join(tmp, "summary.md")

	err := run([]string{
		"--corpus", corpusDir,
		"--mode", dedupeval.ModeReplay,
		"--baseline", filepath.Join(corpusDir, "baseline.json"),
		"--out", outJSON,
		"--summary-md", outMD,
	})
	if err != nil {
		t.Fatalf("cli replay failed: %v", err)
	}

	raw, err := os.ReadFile(outJSON)
	if err != nil {
		t.Fatalf("read scorecard json: %v", err)
	}
	var sc dedupeval.Scorecard
	if err := json.Unmarshal(raw, &sc); err != nil {
		t.Fatalf("unmarshal scorecard json: %v", err)
	}
	if !sc.Gate.Passed || sc.Overall.WrongWayFolds != 0 {
		t.Fatalf("unexpected scorecard gate=%+v overall=%+v", sc.Gate, sc.Overall)
	}

	mdBytes, err := os.ReadFile(outMD)
	if err != nil {
		t.Fatalf("read summary md: %v", err)
	}
	if !strings.Contains(string(mdBytes), "**Gate:** PASS") {
		t.Errorf("summary markdown missing PASS:\n%s", mdBytes)
	}
}

func TestCLIRejectsBadModeAndEmptyCorpus(t *testing.T) {
	if err := run([]string{"--mode", "invalid"}); err == nil {
		t.Fatal("expected error for invalid mode")
	}
	emptyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(emptyDir, "pairs.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--corpus", emptyDir, "--mode", dedupeval.ModeReplay}); err == nil {
		t.Fatal("expected error for empty corpus")
	}
}
