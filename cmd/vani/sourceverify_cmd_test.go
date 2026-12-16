package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

// A quarantine that could not be saved changes nothing the scheduler reads:
// the result reports the tier still on disk, with both errors kept.
func TestVerifySourceReportsPersistedTierWhenQuarantineIsNotSaved(t *testing.T) {
	stateDir := t.TempDir()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if err := saveBoardReadiness(stateDir, posting.ZipRecruiter, sources.ReadinessVerified, "earlier probe", at); err != nil {
		t.Fatal(err)
	}
	// A directory where the lock file goes makes the next save fail at once.
	lockPath := readinessPath(stateDir) + ".lock"
	if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	blocked := funcDoer(func(*http.Request) (*http.Response, error) {
		return jsonResp(403, `{"error":"blocked"}`), nil
	})
	res := verifySourceWith(context.Background(), posting.ZipRecruiter, blocked, verifyOptions{StateDir: stateDir})
	if res.OK {
		t.Fatalf("expected failure on 403: %+v", res)
	}
	if !strings.Contains(res.Error, "refused") || !strings.Contains(res.Error, "readiness was not saved") {
		t.Errorf("error = %q, want the probe failure and the save error", res.Error)
	}
	if got, _ := readinessOf(stateDir, posting.ZipRecruiter); got.Tier != sources.ReadinessVerified {
		t.Fatalf("persisted tier = %q, want verified (the save failed)", got.Tier)
	}
	if res.Tier != sources.ReadinessVerified {
		t.Errorf("tier = %q, want the persisted verified tier", res.Tier)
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

// A probe whose check failed without a command-level error (Dice page 2
// failing, say) still shows which check failed: the text lists the checks and
// the JSON reply is the result itself, checks included, with a nonzero exit.
func TestReplyVerifyKeepsFailedChecks(t *testing.T) {
	res := sources.VerifyResult{
		ATS: posting.Dice, Name: "Dice", Tier: sources.ReadinessUnverified,
		Checks: []sources.VerifyCheck{
			{Name: "payload_shape", OK: true, Detail: "ok"},
			{Name: "paging", OK: false, Detail: "page 2 timed out"},
		},
	}
	var out, errb bytes.Buffer
	e := &env{stdout: &out, stderr: &errb}
	if err := e.replyVerify(false, res); err == nil {
		t.Fatal("text: a failed verification returned no error")
	}
	if !strings.Contains(out.String(), "paging") || !strings.Contains(out.String(), "page 2 timed out") {
		t.Errorf("text output %q does not name the failed check", out.String())
	}

	out.Reset()
	err := e.replyVerify(true, res)
	if err == nil {
		t.Fatal("json: a failed verification returned no error")
	}
	var got sources.VerifyResult
	if jerr := json.Unmarshal(out.Bytes(), &got); jerr != nil {
		t.Fatalf("json reply %q: %v", out.String(), jerr)
	}
	if got.OK || len(got.Checks) != 2 || got.Checks[1].Name != "paging" || got.Checks[1].OK {
		t.Errorf("json reply lost the checks: %s", out.String())
	}
	if !strings.Contains(got.Error, "paging") {
		t.Errorf("json error = %q, want it to name the failed check", got.Error)
	}
}
