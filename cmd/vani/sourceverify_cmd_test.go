package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// The command takes its adapter as a positional argument. A run with an
// unknown adapter must reach the adapter check (no network: it fails before
// any egress client is built), and the flag parser must not refuse the
// argument as stray.
func TestCmdSourceVerifyAcceptsTheAdapterArgument(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"verify", "zz"}, "unsupported adapter"},
		{[]string{"verify", "--json", "zz"}, "unsupported adapter"},
		{[]string{"verify", "--query", "go", "zz"}, "unsupported adapter"},
		{[]string{"verify"}, "expected one job board adapter key"},
		{[]string{"verify", "dc", "hm"}, "expected one job board adapter key"},
	} {
		var out, errb bytes.Buffer
		e := &env{stateDir: t.TempDir(), stdout: &out, stderr: &errb}
		err := e.cmdSource(tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v, want it to mention %q", tc.args, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "unexpected arguments") {
			t.Errorf("%v: the adapter was refused as a stray argument: %v", tc.args, err)
		}
	}
}

// A probe that passes but cannot record the promotion is not a pass: the
// scheduled listing reads the persisted tier, not the probe's result.
func TestVerifySourceReportsAReadinessWriteFailure(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(blocker, []byte("a file where the state dir should be"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := verifySourceWith(context.Background(), posting.Dice, diceOKDoer(), verifyOptions{StateDir: blocker})
	if res.OK {
		t.Fatalf("verify reported OK though readiness could not be saved: %+v", res)
	}
	if !res.VerifiedAt.IsZero() {
		t.Errorf("verified_at = %v, want the unsaved promotion left out", res.VerifiedAt)
	}
	if !strings.Contains(res.Error, "readiness was not saved") {
		t.Errorf("error = %q, want it to name the failed save", res.Error)
	}
}

// Two commands saving different boards at once both keep their decision.
func TestSaveBoardReadinessKeepsConcurrentDecisions(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	boards := []posting.ATS{posting.Dice, posting.Himalayas, posting.Adzuna, posting.ZipRecruiter}
	for round := range 20 {
		dir := t.TempDir()
		var wg sync.WaitGroup
		errs := make([]error, len(boards))
		for i, b := range boards {
			wg.Go(func() {
				errs[i] = saveBoardReadiness(dir, b, sources.ReadinessVerified, fmt.Sprintf("round %d", round), at)
			})
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d: save %s: %v", round, boards[i], err)
			}
		}
		for _, b := range boards {
			if got, ok := readinessOf(dir, b); !ok || got.Tier != sources.ReadinessVerified {
				t.Fatalf("round %d: %s lost its decision: %+v (ok=%v)", round, b, got, ok)
			}
		}
	}
}
