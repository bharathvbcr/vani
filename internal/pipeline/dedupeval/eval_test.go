package dedupeval

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func corpusPath(t *testing.T) string {
	t.Helper()
	return filepath.Join("..", "testdata", "dedup-eval")
}

func TestReplayCorpusPassesAllStrataAndBudget(t *testing.T) {
	dir := corpusPath(t)
	start := time.Now()
	sc, err := Evaluate(context.Background(), Options{
		CorpusDir:    dir,
		Mode:         ModeReplay,
		BaselineFile: filepath.Join(dir, "baseline.json"),
		Gate:         DefaultGateConfig(),
	})
	if err != nil {
		t.Fatalf("Evaluate replay failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Errorf("replay evaluation took %v, exceeds 15s budget", elapsed)
	}
	if sc.Overall.Pairs < 60 {
		t.Errorf("corpus has %d pairs, want at least 60", sc.Overall.Pairs)
	}
	if sc.Overall.WrongWayFolds != 0 {
		t.Errorf("expected 0 wrong-way folds, got %d", sc.Overall.WrongWayFolds)
	}
	if !sc.Gate.Passed {
		t.Fatalf("expected gate PASS, got failures: %v\n%s", sc.Gate.Failures, RenderMarkdown(sc))
	}
	if sc.BaselineDiff == nil {
		t.Fatalf("expected non-nil BaselineDiff")
	}
	md := RenderMarkdown(sc)
	if !strings.Contains(md, "**Gate:** PASS") || !strings.Contains(md, "ΔF1") {
		t.Errorf("unexpected markdown summary:\n%s", md)
	}
}

func TestFailClosedOnInvalidCorpusAndVectors(t *testing.T) {
	t.Run("empty_corpus", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "pairs.jsonl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadCorpus(dir, RequiredStrata); err == nil {
			t.Fatal("expected error for empty corpus")
		}
	})

	t.Run("malformed_jsonl", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "pairs.jsonl"), []byte("{not json\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadCorpus(dir, RequiredStrata); err == nil {
			t.Fatal("expected error for malformed JSONL")
		}
	})

	t.Run("missing_required_stratum", func(t *testing.T) {
		dir := copyCorpusWithMutation(t, func(tc PairCase) (PairCase, bool) {
			if tc.Stratum == StratumSemanticVeto {
				return tc, false // drop entire stratum
			}
			return tc, true
		})
		if _, err := Evaluate(context.Background(), Options{
			CorpusDir: dir,
			Mode:      ModeReplay,
			Gate:      DefaultGateConfig(),
		}); err == nil || !strings.Contains(err.Error(), StratumSemanticVeto) {
			t.Fatalf("expected missing-stratum error naming %q, got %v", StratumSemanticVeto, err)
		}
	})

	t.Run("missing_vectors_file", func(t *testing.T) {
		dir := copyCorpusWithMutation(t, func(tc PairCase) (PairCase, bool) { return tc, true })
		if err := os.Remove(filepath.Join(dir, "vectors.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := Evaluate(context.Background(), Options{
			CorpusDir: dir,
			Mode:      ModeReplay,
			Gate:      DefaultGateConfig(),
		}); err == nil {
			t.Fatal("expected error when replay vectors.json is missing")
		}
	})
}

func TestDeliberateRegressionsFailGateAndNameStratum(t *testing.T) {
	t.Run("survivor_direction_flip", func(t *testing.T) {
		// Flip expected survivor on a strict_shingle positive pair (simulating a
		// wrong-way fold where the opposite posting survives).
		dir := copyCorpusWithMutation(t, func(tc PairCase) (PairCase, bool) {
			if tc.ID == "ss_dice_first_vs_gh" {
				tc.Expect.Survivor = "A" // real engine keeps B (Greenhouse employer)
			}
			return tc, true
		})
		sc, err := Evaluate(context.Background(), Options{
			CorpusDir: dir,
			Mode:      ModeReplay,
			Gate:      DefaultGateConfig(),
		})
		if err != nil {
			t.Fatalf("Evaluate returned unexpected error: %v", err)
		}
		if sc.Gate.Passed {
			t.Fatal("expected gate FAIL on survivor-direction flip")
		}
		if sc.Overall.WrongWayFolds == 0 {
			t.Fatalf("expected WrongWayFolds > 0, got 0")
		}
		joined := strings.Join(sc.Gate.Failures, "\n")
		if !strings.Contains(joined, StratumStrictShingle) || !strings.Contains(joined, "wrong_way_folds") {
			t.Fatalf("expected failure naming %s and wrong_way_folds, got:\n%s", StratumStrictShingle, joined)
		}
	})

	t.Run("widening_break", func(t *testing.T) {
		// Break related-company widening on a cross_board_widen case so it misses the fold.
		dir := copyCorpusWithMutation(t, func(tc PairCase) (PairCase, bool) {
			if tc.ID == "cbw_company_subset" {
				tc.B.Company = "Unrelated Corp"
			}
			return tc, true
		})
		sc, err := Evaluate(context.Background(), Options{
			CorpusDir: dir,
			Mode:      ModeReplay,
			Gate:      DefaultGateConfig(),
		})
		if err != nil {
			t.Fatalf("Evaluate returned unexpected error: %v", err)
		}
		if sc.Gate.Passed {
			t.Fatal("expected gate FAIL on widening break")
		}
		joined := strings.Join(sc.Gate.Failures, "\n")
		if !strings.Contains(joined, StratumCrossBoardWiden) || !strings.Contains(joined, "recall") {
			t.Fatalf("expected failure naming %s and recall, got:\n%s", StratumCrossBoardWiden, joined)
		}
	})

	t.Run("boilerplate_false_merge", func(t *testing.T) {
		// Inject a false merge in hard_negatives by giving both sides identical JDs.
		dir := copyCorpusWithMutation(t, func(tc PairCase) (PairCase, bool) {
			if tc.ID == "hn_boilerplate_overlap_only" {
				tc.B.Description = tc.A.Description
			}
			return tc, true
		})
		sc, err := Evaluate(context.Background(), Options{
			CorpusDir: dir,
			Mode:      ModeReplay,
			Gate:      DefaultGateConfig(),
		})
		if err != nil {
			t.Fatalf("Evaluate returned unexpected error: %v", err)
		}
		if sc.Gate.Passed {
			t.Fatal("expected gate FAIL on boilerplate false merge")
		}
		joined := strings.Join(sc.Gate.Failures, "\n")
		if !strings.Contains(joined, StratumHardNegatives) || !strings.Contains(joined, "false_merge_rate") {
			t.Fatalf("expected failure naming %s and false_merge_rate, got:\n%s", StratumHardNegatives, joined)
		}
	})
}

func copyCorpusWithMutation(t *testing.T, fn func(PairCase) (PairCase, bool)) string {
	t.Helper()
	srcDir := corpusPath(t)
	dstDir := t.TempDir()

	// Copy vectors.json
	vecBytes, err := os.ReadFile(filepath.Join(srcDir, "vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "vectors.json"), vecBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// Copy and mutate pairs.jsonl
	f, err := os.Open(filepath.Join(srcDir, "pairs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var out strings.Builder
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var tc PairCase
		if err := json.Unmarshal([]byte(line), &tc); err != nil {
			t.Fatal(err)
		}
		mutated, keep := fn(tc)
		if !keep {
			continue
		}
		raw, err := json.Marshal(mutated)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(raw)
		out.WriteByte('\n')
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "pairs.jsonl"), []byte(out.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return dstDir
}
