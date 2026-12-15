package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func seedDedupLedger(t *testing.T, stateDir string) {
	t.Helper()
	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close()

	ctx := context.Background()
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	var words []string
	for i := 0; i < 80; i++ {
		words = append(words, "distributed_systems_word_"+string(rune('a'+(i%26))))
	}
	desc := strings.Join(words, " ")

	p1 := posting.Posting{
		Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme Corp",
		Title: "Senior Backend Engineer", Location: "San Francisco, CA",
		URL: "https://boards.greenhouse.io/acme/jobs/1?token=secret", Description: desc, SeenAt: t0,
	}
	p2 := posting.Posting{
		Key: "gh:acme:2", ATS: posting.Greenhouse, Company: "Acme Corp",
		Title: "Senior Backend Engineer", Location: "San Francisco, CA",
		URL: "https://boards.greenhouse.io/acme/jobs/2", Description: desc + " extra", SeenAt: t0,
	}
	if err := led.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0, Key: p1.Key, Status: posting.Live, Posting: &p1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := led.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: p2.Key, Status: posting.Duplicate, Posting: &p2,
		Annotations: map[string]string{
			pipeline.DuplicateOfKey: string(p1.Key),
			pipeline.AnnDupMethod:   pipeline.DupMethodShingle,
		},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEvalDedupCLIWorkflow(t *testing.T) {
	x := newIsoEnv(t)
	seedDedupLedger(t, x.stateDir)
	labelsDir := filepath.Join(t.TempDir(), "dedup_labels")

	// 1. Draw with --json
	out, _ := x.mustCode(t, exitOK, "eval", "dedup", "draw", "--labels", labelsDir, "-n", "10", "--seed", "42", "--json")
	var drawRes eval.DedupDrawResult
	if err := json.Unmarshal([]byte(out), &drawRes); err != nil {
		t.Fatalf("decode draw JSON: %v\n%s", err, out)
	}
	if drawRes.DrawnCount != 1 {
		t.Fatalf("drawn=%d, want 1", drawRes.DrawnCount)
	}

	// 2. Global --json refuses interactive eval dedup label with unsupported
	errOut, _ := x.mustCode(t, exitUsage, "--json", "eval", "dedup", "label", "--labels", labelsDir)
	errReply := onlyError(t, []string{"--json", "eval", "dedup", "label"}, errOut)
	if errReply.Code != codeUnsupported {
		t.Fatalf("code=%q, want %q", errReply.Code, codeUnsupported)
	}

	// 3. Label interactively via scripted stdin
	oldIn := stdin
	stdin = strings.NewReader("d\n")
	t.Cleanup(func() { stdin = oldIn })
	labelOut, _ := x.mustCode(t, exitOK, "eval", "dedup", "label", "--labels", labelsDir, "-n", "5")
	if !strings.Contains(labelOut, "labeled 1 dedup pair(s)") {
		t.Fatalf("unexpected label output:\n%s", labelOut)
	}

	// Verify labels file contains only hashes, no URL query token or description.
	rawLabels, err := os.ReadFile(filepath.Join(labelsDir, eval.DedupLabelsFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawLabels), "distributed_systems_word") || strings.Contains(string(rawLabels), "token=secret") {
		t.Fatalf("dedup_pairs.jsonl leaked raw posting content: %s", string(rawLabels))
	}

	// 4. Score with --json
	scoreOut, _ := x.mustCode(t, exitOK, "eval", "dedup", "score", "--labels", labelsDir, "--resamples", "20", "--json")
	var scoreRep eval.DedupScoreReport
	if err := json.Unmarshal([]byte(scoreOut), &scoreRep); err != nil {
		t.Fatalf("decode score JSON: %v\n%s", err, scoreOut)
	}
	if scoreRep.ScoredPairs != 1 || scoreRep.Overall.TP != 1 {
		t.Fatalf("unexpected score report: %+v", scoreRep)
	}

	// 5. Usage bounds
	x.mustCode(t, exitUsage, "eval", "dedup")
	x.mustCode(t, exitUsage, "eval", "dedup", "draw", "-n", "0")
	x.mustCode(t, exitUsage, "eval", "dedup", "score", "--resamples", "99999")
}

// eval dedup score only reads: it makes neither the label directory it is
// pointed at nor the state's text directory, and still reports an empty
// score when there is no label log.
func TestEvalDedupScoreCreatesNothing(t *testing.T) {
	x := newIsoEnv(t)
	labelsDir := filepath.Join(t.TempDir(), "no_such_labels")
	out, _ := x.mustCode(t, exitOK, "eval", "dedup", "score", "--labels", labelsDir, "--json")
	var rep eval.DedupScoreReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("decode score JSON: %v\n%s", err, out)
	}
	if rep.TotalLabels != 0 {
		t.Fatalf("empty store scored %d labels", rep.TotalLabels)
	}
	for _, d := range []string{labelsDir, filepath.Join(x.stateDir, "eval", "text"), filepath.Join(x.stateDir, "eval", "labels")} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Fatalf("score created %s (%v)", d, err)
		}
	}
	x.mustCode(t, exitUsage, "eval", "dedup", "score", "--resamples", "1")
}

// eval dedup score runs under the signal context, so Ctrl-C stops a long
// bootstrap instead of being ignored.
func TestEvalDedupScoreHonoursSignalContext(t *testing.T) {
	x := newIsoEnv(t)
	seedDedupLedger(t, x.stateDir)
	labelsDir := filepath.Join(t.TempDir(), "dedup_labels")
	x.mustCode(t, exitOK, "eval", "dedup", "draw", "--labels", labelsDir, "-n", "10", "--seed", "42", "--json")
	oldIn := stdin
	stdin = strings.NewReader("d\n")
	t.Cleanup(func() { stdin = oldIn })
	x.mustCode(t, exitOK, "eval", "dedup", "label", "--labels", labelsDir, "-n", "5")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	old := signalContext
	signalContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	t.Cleanup(func() { signalContext = old })
	if code, o, e := x.do("eval", "dedup", "score", "--labels", labelsDir, "--resamples", "20"); code == exitOK {
		t.Fatalf("score ignored a cancelled signal context: exit 0\nstdout: %s\nstderr: %s", o, e)
	}
}
