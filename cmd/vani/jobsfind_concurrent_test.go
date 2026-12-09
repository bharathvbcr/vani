package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// When an Advance triggers a checkpoint write that blocks in fsync, a
// stale-while-revalidate find (both matched and unmatched) answers immediately
// without blocking on jobsResident.mu or Reader.mu.
func TestServeFindDoesNotBlockOnCheckpointWrite(t *testing.T) {
	old := jobsCheckpointAfter
	jobsCheckpointAfter = 1
	t.Cleanup(func() { jobsCheckpointAfter = old })

	e, l := findFixture(t)
	s, res, clk := keptFindServer(t, e)
	const matchedPage = "https://boards.greenhouse.io/acme/jobs/1"
	const unmatchedPage = "https://nothing.example/jobs/999"

	// Build initial findView.
	askServed(t, s, e, matchedPage, true)

	// Block the next checkpoint write inside atomicfile.Write's temp-file Sync.
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var block atomic.Bool
	block.Store(true)
	var freed sync.Once
	free := func() { freed.Do(func() { close(release) }) }
	defer free()

	ckptDir := filepath.Join(e.stateDir, "readmodel")
	t.Cleanup(atomicfile.ObserveSyncForTest(ckptDir, true, func(_ string, isDir bool) error {
		if isDir || !block.Load() {
			return nil
		}
		block.Store(false)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return nil
	}))

	// Append a new posting and move clock past findRefreshAfter (within findStaleMax)
	// so the next find triggers a background refresh that folds and saves a checkpoint.
	extra := findCase{
		key:     "gh:acme:ckpt-trigger",
		company: "Acme",
		url:     "https://boards.greenhouse.io/acme/jobs/ckpt-trigger",
		desc:    "Appended to trigger an async checkpoint write.",
	}
	if err := l.Append(context.Background(), findFixtureEvent(extra, jobsT0)); err != nil {
		t.Fatal(err)
	}
	clk.add(findRefreshAfter + time.Second)

	// This find starts the background refresh and answers from the cached view.
	askServed(t, s, e, matchedPage, false)

	// Wait until the background checkpoint write is actively blocked in fsync.
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		free()
		t.Fatal("checkpoint write did not start")
	}

	// While the checkpoint write is blocked, matched and unmatched finds and
	// Reader.Body/Hydrate must all answer immediately without blocking.
	assertImmediateFind := func(label, page string, wantJob bool) {
		t.Helper()
		done := make(chan serveResponse, 1)
		go func() {
			done <- s.runOp("f", serveOps["find"], []string{"--url", page})
		}()
		select {
		case resp := <-done:
			if !resp.OK {
				free()
				t.Fatalf("%s: %+v", label, resp.Error)
			}
			var out jobFindJSON
			if err := json.Unmarshal(resp.Result, &out); err != nil {
				free()
				t.Fatalf("%s: %v", label, err)
			}
			if (out.Job != nil) != wantJob {
				free()
				t.Fatalf("%s: job=%v, want %v", label, out.Job != nil, wantJob)
			}
		case <-time.After(2 * time.Second):
			free()
			t.Fatalf("%s blocked while checkpoint write was in flight", label)
		}
	}

	assertImmediateFind("matched find during checkpoint write", matchedPage, true)
	assertImmediateFind("unmatched find during checkpoint write", unmatchedPage, false)

	// Direct Body and Hydrate calls must also complete immediately.
	hydDone := make(chan error, 1)
	go func() {
		if _, err := res.rd.Body("gh:acme:1"); err != nil {
			hydDone <- err
			return
		}
		recs := []ledger.Record{{Key: "gh:acme:1", BodyEvicted: true}}
		hydDone <- res.rd.Hydrate(recs, func(ledger.Record) bool { return true })
	}()
	select {
	case err := <-hydDone:
		if err != nil {
			free()
			t.Fatalf("Body/Hydrate during checkpoint write: %v", err)
		}
	case <-time.After(2 * time.Second):
		free()
		t.Fatal("Body/Hydrate blocked while checkpoint write was in flight")
	}

	free()
	settle(res)
}

// While a slow Advance holds jobsResident.advanceMu (as read() or refreshView()
// does during a large tail fold), a stale-while-revalidate find answers
// immediately from the cached findView without waiting on jobsResident.mu.
func TestServeFindDoesNotBlockOnSlowAdvance(t *testing.T) {
	e, _ := findFixture(t)
	s, res, clk := keptFindServer(t, e)
	const matchedPage = "https://boards.greenhouse.io/acme/jobs/1"
	const unmatchedPage = "https://nothing.example/jobs/999"

	// Build initial findView.
	askServed(t, s, e, matchedPage, true)

	// Hold advanceMu to simulate an active slow Advance in read() or refreshView().
	res.advanceMu.Lock()
	unlocked := false
	defer func() {
		if !unlocked {
			res.advanceMu.Unlock()
		}
	}()

	// Move clock past findRefreshAfter (still within findStaleMax) so find
	// triggers a background refresh (which blocks on advanceMu) and answers
	// stale-while-revalidate from the cached findView.
	clk.add(findRefreshAfter + time.Second)

	for _, tc := range []struct {
		name    string
		page    string
		wantKey posting.Key
	}{
		{"matched", matchedPage, "gh:acme:1"},
		{"unmatched", unmatchedPage, ""},
	} {
		done := make(chan serveResponse, 1)
		go func() {
			done <- s.runOp("f", serveOps["find"], []string{"--url", tc.page})
		}()
		select {
		case resp := <-done:
			if !resp.OK {
				t.Fatalf("%s find during slow Advance: %+v", tc.name, resp.Error)
			}
			var out jobFindJSON
			if err := json.Unmarshal(resp.Result, &out); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if tc.wantKey == "" && out.Job != nil {
				t.Fatalf("%s: unexpected job %+v", tc.name, out.Job)
			}
			if tc.wantKey != "" && (out.Job == nil || out.Job.Key != tc.wantKey) {
				t.Fatalf("%s: got %+v, want %s", tc.name, out.Job, tc.wantKey)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s find blocked while advanceMu was held", tc.name)
		}
	}

	res.advanceMu.Unlock()
	unlocked = true
	settle(res)
}
