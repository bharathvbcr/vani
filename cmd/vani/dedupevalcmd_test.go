package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/dedupeval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func seedDedupLedger(t *testing.T, stateDir string) {
	t.Helper()
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	words := func(prefix string, n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = fmt.Sprintf("%s_w%03d", prefix, i)
		}
		return strings.Join(parts, " ")
	}
	dSame := words("same", 80)
	dCrossA := words("crossa", 80)
	dCrossB := words("crossb", 80)

	events := []ledger.Event{
		{
			V: 1, At: jobsT0, Key: "gh:acme:1", Status: posting.Live,
			Posting: &posting.Posting{
				Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme",
				Title: "Senior Go Engineer", Location: "San Francisco, CA",
				URL: "https://boards.greenhouse.io/acme/jobs/1?token=dropme", Description: dSame, SeenAt: jobsT0,
			},
		},
		{
			V: 1, At: jobsT0, Key: "gh:acme:2", Status: posting.Duplicate,
			Posting: &posting.Posting{
				Key: "gh:acme:2", ATS: posting.Greenhouse, Company: "Acme",
				Title: "Senior Go Engineer", Location: "San Francisco, CA",
				URL: "https://boards.greenhouse.io/acme/jobs/2?utm=1", Description: dSame, SeenAt: jobsT0,
			},
			Annotations: map[string]string{
				pipeline.DuplicateOfKey: "gh:acme:1",
				pipeline.AnnDupMethod:   pipeline.DupMethodShingle,
			},
		},
		{
			V: 1, At: jobsT0, Key: "gh:beta:1", Status: posting.Live,
			Posting: &posting.Posting{
				Key: "gh:beta:1", ATS: posting.Greenhouse, Company: "Beta",
				Title: "Platform Engineer", Location: "Seattle, WA",
				URL: "https://boards.greenhouse.io/beta/jobs/1", Description: dCrossA, SeenAt: jobsT0,
			},
		},
		{
			V: 1, At: jobsT0, Key: "gh:gamma:1", Status: posting.Live,
			Posting: &posting.Posting{
				Key: "gh:gamma:1", ATS: posting.Greenhouse, Company: "Gamma",
				Title: "Platform Engineer", Location: "Seattle, WA",
				URL: "https://boards.greenhouse.io/gamma/jobs/1", Description: dCrossB, SeenAt: jobsT0,
			},
		},
	}
	for _, ev := range events {
		if err := l.Append(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDedupEvalEndToEndCLI(t *testing.T) {
	_, stateDir := setup(t)
	seedDedupLedger(t, stateDir)
	labelsDir := filepath.Join(t.TempDir(), "dedup_pairs")

	// 1. Draw stratified pairs deterministically.
	drawOut, _ := mustCode(t, 0, "dedup-eval", "draw", "--labels", labelsDir, "--seed", "42", "-n", "10", "--json")
	var drawRes dedupeval.DrawResult
	if err := json.Unmarshal([]byte(drawOut), &drawRes); err != nil {
		t.Fatalf("parse draw json: %v\n%s", err, drawOut)
	}
	if len(drawRes.Drawn) != 2 {
		t.Fatalf("expected 2 drawn pairs (dup:shingle + cross_company), got %d", len(drawRes.Drawn))
	}

	// Snapshots live under stateDir/eval/dedup_text.
	textDir := filepath.Join(stateDir, "eval", "dedup_text")
	if _, err := os.Stat(filepath.Join(textDir, dedupeval.DrawnFile)); err != nil {
		t.Fatalf("expected drawn.jsonl in %s: %v", textDir, err)
	}

	// 2. Label pairs interactively via scripted stdin.
	oldStdin := stdin
	defer func() { stdin = oldStdin }()
	// First drawn pair is dup:shingle -> 1 (duplicate); second is cross_company -> 2 (distinct).
	stdin = strings.NewReader("1\n2\n")
	labelOut, _ := mustCode(t, 0, "dedup-eval", "label", "--labels", labelsDir, "-n", "10")
	if !strings.Contains(labelOut, "labeled 2 of 2 queued pair(s)") {
		t.Fatalf("unexpected label output:\n%s", labelOut)
	}
	if strings.Contains(labelOut, "dropme") {
		t.Fatalf("label output leaked URL query token:\n%s", labelOut)
	}

	// Verify committed labels.jsonl has zero raw text.
	rawLabels, err := os.ReadFile(filepath.Join(labelsDir, dedupeval.LabelsFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"Acme", "same_w000", "greenhouse", "description"} {
		if strings.Contains(string(rawLabels), forbidden) {
			t.Fatalf("labels.jsonl leaked %q:\n%s", forbidden, rawLabels)
		}
	}

	// 3. Score labeled pairs with --json.
	scoreOut, _ := mustCode(t, 0, "dedup-eval", "score", "--labels", labelsDir, "--resamples", "50", "--seed", "7", "--json")
	var scoreRep dedupeval.ScoreReport
	if err := json.Unmarshal([]byte(scoreOut), &scoreRep); err != nil {
		t.Fatalf("parse score json: %v\n%s", err, scoreOut)
	}
	if scoreRep.Evaluated != 2 || scoreRep.Overall.TP != 1 || scoreRep.Overall.TN != 1 {
		t.Fatalf("unexpected score report: %+v", scoreRep.Overall)
	}
	if len(scoreRep.ByStratum) != 2 {
		t.Fatalf("expected 2 strata, got %d", len(scoreRep.ByStratum))
	}

	// 4. Sweep thresholds with --json.
	sweepOut, _ := mustCode(t, 0, "dedup-eval", "score", "--labels", labelsDir, "--resamples", "50", "--sweep-duplicate", "0.85,0.95", "--json")
	var sweepRep dedupeval.SweepReport
	if err := json.Unmarshal([]byte(sweepOut), &sweepRep); err != nil {
		t.Fatalf("parse sweep json: %v\n%s", err, sweepOut)
	}
	if len(sweepRep.Points) != 2 {
		t.Fatalf("expected 2 sweep points, got %d", len(sweepRep.Points))
	}

	// 5. Corrupt a local snapshot and ensure score fails closed with exitRuntime (1).
	badSnap := filepath.Join(textDir, drawRes.Drawn[0].HashA+".json")
	if err := os.WriteFile(badSnap, []byte(`{"bad":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr := mustCode(t, exitRuntime, "dedup-eval", "score", "--labels", labelsDir)
	if !strings.Contains(stderr, "SHA-256 mismatch") {
		t.Fatalf("expected hash mismatch error on stderr, got:\n%s", stderr)
	}
}

func TestDedupEvalUsageBounds(t *testing.T) {
	setup(t)
	mustCode(t, exitUsage, "dedup-eval")
	mustCode(t, exitUsage, "dedup-eval", "unknown")
	mustCode(t, exitUsage, "dedup-eval", "draw", "-n", "0")
	mustCode(t, exitUsage, "dedup-eval", "draw", "-n", "201")
	mustCode(t, exitUsage, "dedup-eval", "label", "-n", "201")
	mustCode(t, exitUsage, "dedup-eval", "score", "--sweep-duplicate", "1.5")
}
