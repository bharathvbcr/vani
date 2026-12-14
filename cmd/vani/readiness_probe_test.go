package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestVerifyRemoteOKSuccessAndAdversarialInputs(t *testing.T) {
	fixedNow := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	t.Run("valid payload with notice and rows promotes to verified", func(t *testing.T) {
		stateDir := t.TempDir()
		doer := funcDoer(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() != "https://remoteok.com/api" {
				t.Errorf("unexpected URL %q", req.URL.String())
			}
			return jsonResp(200, `[
				{"last_updated": 1794916000, "legal": "API Terms of Service"},
				{"id": "1137796", "company": "Acme", "position": "Go Engineer", "url": "https://remoteok.com/remote-jobs/1137796", "apply_url": "https://acme.example/apply/1"},
				{"id": 1137797, "company": "Beta", "position": "Platform Engineer", "url": "https://remoteok.com/remote-jobs/1137797"}
			]`), nil
		})
		res := verifySourceWith(context.Background(), posting.RemoteOK, doer, verifyOptions{
			StateDir: stateDir,
			Now:      func() time.Time { return fixedNow },
		})
		if !res.OK {
			t.Fatalf("verify ro failed: err=%q checks=%+v", res.Error, res.Checks)
		}
		if res.Tier != sources.ReadinessVerified || !res.VerifiedAt.Equal(fixedNow) || res.ConsecutiveFailures != 0 {
			t.Fatalf("unexpected verifyResult: %+v", res)
		}
		got, ok := readinessOf(stateDir, posting.RemoteOK)
		if !ok || got.Tier != sources.ReadinessVerified || !got.VerifiedAt.Equal(fixedNow) || !got.LastProbeAt.Equal(fixedNow) || got.ConsecutiveFailures != 0 {
			t.Fatalf("persisted readiness = %+v", got)
		}
	})

	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"non-array object", `{"jobs":[]}`, "payload_shape"},
		{"notice after first", `[{"legal":"ok"},{"id":"1","company":"Acme","position":"Eng","url":"https://remoteok.com/remote-jobs/1"},{"legal":"late"}]`, "notice"},
		{"bad row link", `[{"legal":"ok"},{"id":"1","company":"Acme","position":"Eng","url":"javascript:alert(1)"}]`, "link_stability"},
		{"missing company", `[{"legal":"ok"},{"id":"1","company":"","position":"Eng","url":"https://remoteok.com/remote-jobs/1"}]`, "link_stability"},
		{"non-numeric id", `[{"legal":"ok"},{"id":"abc","company":"Acme","position":"Eng","url":"https://remoteok.com/remote-jobs/1"}]`, "link_stability"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			doer := funcDoer(func(*http.Request) (*http.Response, error) {
				return jsonResp(200, tc.body), nil
			})
			res := verifySourceWith(context.Background(), posting.RemoteOK, doer, verifyOptions{
				StateDir: stateDir,
				Now:      func() time.Time { return fixedNow },
			})
			if res.OK {
				t.Fatalf("expected failure for %s, got pass: %+v", tc.name, res)
			}
			if res.Tier != sources.ReadinessUnverified {
				t.Fatalf("tier = %q, want unverified after first failure", res.Tier)
			}
			if res.ConsecutiveFailures != 1 {
				t.Fatalf("consecutive_failures = %d, want 1", res.ConsecutiveFailures)
			}
		})
	}
}

func TestVerifyConsecutiveFailuresQuarantineAndManualRecovery(t *testing.T) {
	stateDir := t.TempDir()
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	// Start with RemoteOK verified.
	if err := saveBoardReadiness(stateDir, posting.RemoteOK, sources.ReadinessVerified, "initial", t0); err != nil {
		t.Fatal(err)
	}

	failDoer := funcDoer(func(*http.Request) (*http.Response, error) {
		return jsonResp(500, `{"error":"upstream error"}`), nil
	})

	// Failure 1: verified -> unverified (consecutive_failures=1).
	t1 := t0.Add(time.Hour)
	r1 := verifySourceWith(context.Background(), posting.RemoteOK, failDoer, verifyOptions{
		StateDir:                stateDir,
		Now:                     func() time.Time { return t1 },
		QuarantineAfterFailures: 3,
	})
	if r1.OK || r1.Tier != sources.ReadinessUnverified || r1.ConsecutiveFailures != 1 {
		t.Fatalf("failure 1 = %+v, want unverified with 1 failure", r1)
	}

	// Failure 2: stays unverified (consecutive_failures=2).
	t2 := t0.Add(2 * time.Hour)
	r2 := verifySourceWith(context.Background(), posting.RemoteOK, failDoer, verifyOptions{
		StateDir:                stateDir,
		Now:                     func() time.Time { return t2 },
		QuarantineAfterFailures: 3,
	})
	if r2.OK || r2.Tier != sources.ReadinessUnverified || r2.ConsecutiveFailures != 2 {
		t.Fatalf("failure 2 = %+v, want unverified with 2 failures", r2)
	}

	// Failure 3: escalates to quarantined (consecutive_failures=3).
	t3 := t0.Add(3 * time.Hour)
	r3 := verifySourceWith(context.Background(), posting.RemoteOK, failDoer, verifyOptions{
		StateDir:                stateDir,
		Now:                     func() time.Time { return t3 },
		QuarantineAfterFailures: 3,
	})
	if r3.OK || r3.Tier != sources.ReadinessQuarantined || r3.ConsecutiveFailures != 3 {
		t.Fatalf("failure 3 = %+v, want quarantined with 3 failures", r3)
	}
	got, _ := readinessOf(stateDir, posting.RemoteOK)
	if got.Tier != sources.ReadinessQuarantined || got.ConsecutiveFailures != 3 || !got.LastProbeAt.Equal(t3) || got.LastError == "" {
		t.Fatalf("persisted quarantined state = %+v", got)
	}

	// Manual recovery: passing probe resets consecutive_failures to 0 and restores verified.
	okDoer := funcDoer(func(*http.Request) (*http.Response, error) {
		return jsonResp(200, `[{"legal":"ok"},{"id":"101","company":"Acme","position":"Eng","url":"https://remoteok.com/remote-jobs/101"}]`), nil
	})
	t4 := t0.Add(4 * time.Hour)
	r4 := verifySourceWith(context.Background(), posting.RemoteOK, okDoer, verifyOptions{
		StateDir:                stateDir,
		Now:                     func() time.Time { return t4 },
		QuarantineAfterFailures: 3,
	})
	if !r4.OK || r4.Tier != sources.ReadinessVerified || r4.ConsecutiveFailures != 0 || !r4.VerifiedAt.Equal(t4) {
		t.Fatalf("recovery = %+v, want verified with 0 failures", r4)
	}
	got, _ = readinessOf(stateDir, posting.RemoteOK)
	if got.Tier != sources.ReadinessVerified || got.ConsecutiveFailures != 0 || got.LastError != "" || !got.VerifiedAt.Equal(t4) {
		t.Fatalf("persisted recovered state = %+v", got)
	}
}

func TestVerify403ImmediatelyQuarantinesVerifiedBoard(t *testing.T) {
	stateDir := t.TempDir()
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	if err := saveBoardReadiness(stateDir, posting.RemoteOK, sources.ReadinessVerified, "initial", t0); err != nil {
		t.Fatal(err)
	}
	doer := funcDoer(func(*http.Request) (*http.Response, error) {
		return jsonResp(403, `{"error":"forbidden"}`), nil
	})
	res := verifySourceWith(context.Background(), posting.RemoteOK, doer, verifyOptions{
		StateDir:                stateDir,
		Now:                     func() time.Time { return t0.Add(time.Hour) },
		QuarantineAfterFailures: 3,
	})
	if res.OK || res.Tier != sources.ReadinessQuarantined || res.ConsecutiveFailures != 1 {
		t.Fatalf("403 refusal = %+v, want immediate quarantine", res)
	}
}

func TestLoadLegacyReadinessJSONWithoutNewFields(t *testing.T) {
	stateDir := t.TempDir()
	path := readinessPath(stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{
  "version": 1,
  "boards": {
    "ad": {
      "tier": "verified",
      "reason": "legacy verified",
      "verified_at": "2026-05-01T00:00:00Z"
    }
  }
}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok := readinessOf(stateDir, posting.Adzuna)
	if !ok {
		t.Fatal("readinessOf(ad) returned false")
	}
	if got.Tier != sources.ReadinessVerified || got.ConsecutiveFailures != 0 || !got.LastProbeAt.IsZero() || got.LastError != "" {
		t.Fatalf("unexpected legacy readiness: %+v", got)
	}
}

func TestReadBoardsAutoProbeLifecycleAndAllowedHosts(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	curNow := base
	origNow := now
	now = func() time.Time { return curNow }
	defer func() { now = origNow }()

	t.Run("expired VerifiedAt auto-probes under allowed_hosts and refreshes VerifiedAt", func(t *testing.T) {
		stateDir := t.TempDir()
		led, err := ledger.Open(filepath.Join(stateDir, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		// Verified 20 days ago (> 14d default TTL).
		staleAt := base.Add(-20 * 24 * time.Hour)
		if err := saveBoardReadiness(stateDir, posting.RemoteOK, sources.ReadinessVerified, "old verify", staleAt); err != nil {
			t.Fatal(err)
		}

		var roCalls atomic.Int32
		doer := funcDoer(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "remoteok.com" {
				roCalls.Add(1)
				return jsonResp(200, `[{"legal":"notice"},{"id":"1","position":"Go Engineer","company":"RemoteCo","url":"https://remoteok.com/remote-jobs/1","description":"Build Go services."}]`), nil
			}
			return jsonResp(404, `{}`), nil
		})

		cfg := config.Default()
		cfg.AllowedHosts = append(cfg.AllowedHosts, "remoteok.com")
		cfg.Watchlist = []sources.Board{{ATS: posting.RemoteOK, Token: "remoteok", Company: "Remote OK"}}
		var warn bytes.Buffer
		w := &wired{cfg: cfg, led: led, stateDir: stateDir, warn: &warn}
		counts, err := w.readBoards(context.Background(), SourceDeps{Doer: doer}, pipeline.DropPolicy{}, nil)
		if err != nil {
			t.Fatalf("readBoards: %v", err)
		}
		if counts.Read != 1 {
			t.Fatalf("counts.Read = %d, want 1 (warn=%s)", counts.Read, warn.String())
		}
		// 1 call for pre-listing probe + 1 call for listing.
		if roCalls.Load() != 2 {
			t.Fatalf("roCalls = %d, want 2 (probe + list)", roCalls.Load())
		}
		got, _ := readinessOf(stateDir, posting.RemoteOK)
		if got.Tier != sources.ReadinessVerified || !got.VerifiedAt.Equal(base) {
			t.Fatalf("refreshed readiness = %+v, want verified at %v", got, base)
		}

		// Next run within TTL should NOT re-probe (only 1 listing call).
		roCalls.Store(0)
		curNow = base.Add(24 * time.Hour)
		w2 := &wired{cfg: cfg, led: led, stateDir: stateDir, warn: &bytes.Buffer{}}
		if _, err := w2.readBoards(context.Background(), SourceDeps{Doer: doer}, pipeline.DropPolicy{}, nil); err != nil {
			t.Fatalf("run 2 readBoards: %v", err)
		}
		if roCalls.Load() != 1 {
			t.Fatalf("fresh run roCalls = %d, want 1 (listing only, no re-probe)", roCalls.Load())
		}
	})

	t.Run("unlisted host is never contacted and unverified board is skipped", func(t *testing.T) {
		curNow = base
		stateDir := t.TempDir()
		led, err := ledger.Open(filepath.Join(stateDir, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		var adCalls atomic.Int32
		doer := funcDoer(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Host, "adzuna") {
				adCalls.Add(1)
			}
			return jsonResp(500, `{}`), nil
		})

		cfg := config.Default()
		// api.adzuna.com intentionally omitted from cfg.AllowedHosts.
		cfg.Watchlist = []sources.Board{{ATS: posting.Adzuna, Token: "us", Company: "Adzuna", Searches: []string{"go"}}}
		var warn bytes.Buffer
		w := &wired{cfg: cfg, led: led, stateDir: stateDir, warn: &warn}
		counts, err := w.readBoards(context.Background(), SourceDeps{Doer: doer}, pipeline.DropPolicy{}, nil)
		if err != nil {
			t.Fatalf("readBoards: %v", err)
		}
		if adCalls.Load() != 0 {
			t.Fatalf("expected 0 HTTP calls to unlisted host, got %d", adCalls.Load())
		}
		if counts.Read != 0 {
			t.Fatalf("counts.Read = %d, want 0 (unverified board skipped)", counts.Read)
		}
		if !strings.Contains(warn.String(), "not in allowed_hosts") {
			t.Fatalf("expected allowed_hosts skip warning, got: %s", warn.String())
		}
		if !strings.Contains(warn.String(), "unverified") {
			t.Fatalf("expected unverified skip warning, got: %s", warn.String())
		}
	})

	t.Run("failing probes downgrade, skip listing, escalate to quarantine, then stop auto-probing", func(t *testing.T) {
		curNow = base
		stateDir := t.TempDir()
		led, err := ledger.Open(filepath.Join(stateDir, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		staleAt := base.Add(-20 * 24 * time.Hour)
		if err := saveBoardReadiness(stateDir, posting.RemoteOK, sources.ReadinessVerified, "old", staleAt); err != nil {
			t.Fatal(err)
		}

		var calls atomic.Int32
		failDoer := funcDoer(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return jsonResp(500, `{"error":"broken"}`), nil
		})

		q := 2
		cfg := config.Default()
		cfg.AllowedHosts = append(cfg.AllowedHosts, "remoteok.com")
		cfg.Readiness.QuarantineAfterFailures = &q
		cfg.Watchlist = []sources.Board{{ATS: posting.RemoteOK, Token: "remoteok", Company: "Remote OK"}}

		// Run 1: probe fails -> downgraded to unverified -> skipped for listing.
		var warn1 bytes.Buffer
		w1 := &wired{cfg: cfg, led: led, stateDir: stateDir, warn: &warn1}
		c1, err := w1.readBoards(context.Background(), SourceDeps{Doer: failDoer}, pipeline.DropPolicy{}, nil)
		if err != nil {
			t.Fatalf("run 1: %v", err)
		}
		if c1.Read != 0 {
			t.Fatalf("run 1 Read = %d, want 0 (downgraded to unverified)", c1.Read)
		}
		got1, _ := readinessOf(stateDir, posting.RemoteOK)
		if got1.Tier != sources.ReadinessUnverified || got1.ConsecutiveFailures != 1 {
			t.Fatalf("after run 1: %+v", got1)
		}

		// Run 2: probe fails again -> reaches quarantine_after_failures=2 -> quarantined.
		curNow = base.Add(time.Hour)
		w2 := &wired{cfg: cfg, led: led, stateDir: stateDir, warn: &bytes.Buffer{}}
		c2, err := w2.readBoards(context.Background(), SourceDeps{Doer: failDoer}, pipeline.DropPolicy{}, nil)
		if err != nil {
			t.Fatalf("run 2: %v", err)
		}
		if c2.Read != 0 {
			t.Fatalf("run 2 Read = %d, want 0", c2.Read)
		}
		got2, _ := readinessOf(stateDir, posting.RemoteOK)
		if got2.Tier != sources.ReadinessQuarantined || got2.ConsecutiveFailures != 2 {
			t.Fatalf("after run 2: %+v", got2)
		}

		// Run 3: quarantined board must NOT be auto-probed (0 HTTP calls).
		calls.Store(0)
		curNow = base.Add(2 * time.Hour)
		w3 := &wired{cfg: cfg, led: led, stateDir: stateDir, warn: &bytes.Buffer{}}
		if _, err := w3.readBoards(context.Background(), SourceDeps{Doer: failDoer}, pipeline.DropPolicy{}, nil); err != nil {
			t.Fatalf("run 3: %v", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("run 3 made %d HTTP calls to quarantined board, want 0", calls.Load())
		}
	})
}

func TestCmdSourceVerifyAllowedHostsEnforcement(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	stateDir := filepath.Join(dir, "state")

	cfg := config.Default()
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	e := &env{configPath: cfgPath, stateDir: stateDir, stdout: &out, stderr: &errb}
	err = e.cmdSource([]string{"verify", "ro"})
	if err == nil || !strings.Contains(err.Error(), "not in allowed_hosts") || !strings.Contains(err.Error(), "--allow-unlisted") {
		t.Fatalf("cmdSource(verify ro) = %v, want allowed_hosts error with --allow-unlisted hint", err)
	}
}

func TestStatusAndConfigCheckSurfaceProbeMetadata(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	stateDir := filepath.Join(dir, "state")

	cfg := config.Default()
	cfg.Watchlist = []sources.Board{
		{ATS: posting.RemoteOK, Token: "remoteok", Company: "Remote OK"},
	}
	cfg.AllowedHosts = append(cfg.AllowedHosts, "remoteok.com")
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	probeAt := time.Date(2026, 6, 2, 15, 30, 0, 0, time.UTC)
	failDoer := funcDoer(func(*http.Request) (*http.Response, error) {
		return jsonResp(500, `{"error":"boom"}`), nil
	})
	_ = verifySourceWith(context.Background(), posting.RemoteOK, failDoer, verifyOptions{
		StateDir:                stateDir,
		Now:                     func() time.Time { return probeAt },
		QuarantineAfterFailures: 3,
	})

	var stdout, stderr bytes.Buffer
	e := &env{configPath: cfgPath, stateDir: stateDir, stdout: &stdout, stderr: &stderr}

	// Text `vani status` shows consecutive_failures, last_probe_at, last_error.
	if code := runEnv(e, []string{"status"}); code != exitOK {
		t.Fatalf("status exited %d, stderr=%s", code, stderr.String())
	}
	stOut := stdout.String()
	for _, want := range []string{"ro Remote OK", "unverified", "consecutive_failures=1", "last_probe_at=2026-06-02T15:30:00Z", "last_error="} {
		if !strings.Contains(stOut, want) {
			t.Errorf("status output missing %q:\n%s", want, stOut)
		}
	}

	// JSON `vani status --json` exposes the fields.
	stdout.Reset()
	stderr.Reset()
	if code := runEnv(e, []string{"status", "--json"}); code != exitOK {
		t.Fatalf("status --json exited %d, stderr=%s", code, stderr.String())
	}
	var st statusJSON
	if err := json.Unmarshal(stdout.Bytes(), &st); err != nil {
		t.Fatalf("decode status json: %v", err)
	}
	var foundRO bool
	for _, b := range st.JobBoards {
		if b.ATS == posting.RemoteOK {
			foundRO = true
			if b.ConsecutiveFailures != 1 || !b.LastProbeAt.Equal(probeAt) || b.LastError == "" {
				t.Errorf("status json ro = %+v, want failures=1, last_probe_at=%v, non-empty last_error", b, probeAt)
			}
		}
	}
	if !foundRO {
		t.Fatalf("RemoteOK missing from status --json job_boards")
	}

	// `vani config check` warns with consecutive_failures and last_probe_at.
	stdout.Reset()
	stderr.Reset()
	if code := runEnv(e, []string{"config", "check"}); code != exitOK {
		t.Fatalf("config check exited %d, stderr=%s", code, stderr.String())
	}
	chkErr := stderr.String()
	for _, want := range []string{"warning: board ro/remoteok", "consecutive_failures=1", "last_probe_at=2026-06-02T15:30:00Z"} {
		if !strings.Contains(chkErr, want) {
			t.Errorf("config check stderr missing %q:\n%s", want, chkErr)
		}
	}
}
