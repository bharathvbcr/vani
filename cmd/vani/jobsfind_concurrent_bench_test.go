package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func percentileDuration(ds []time.Duration, p float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	idx := int(float64(len(s)-1) * p)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(s) {
		idx = len(s) - 1
	}
	return s[idx]
}

// BenchmarkServeFindAndHydrateDuringCheckpoint measures concurrent stale-while-revalidate
// find and Hydrate latencies (p95 and max) while an Advance folds > jobsCheckpointAfter
// (8 MiB) of newly appended events and triggers a checkpoint save.
func BenchmarkServeFindAndHydrateDuringCheckpoint(b *testing.B) {
	b.Setenv("VANI_NO_KEYCHAIN", "1")
	dir := b.TempDir()
	stateDir := filepath.Join(dir, "state")
	cfgPath := filepath.Join(dir, "config.json")
	e := &env{stateDir: stateDir, configPath: cfgPath, stdout: io.Discard, stderr: io.Discard}

	cfg := config.Default()
	cfg.TargetSummary = "Platform engineering in Go and Rust."
	cfg.Watchlist = []sources.Board{
		{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"},
	}
	cfg.AllowedHosts = append(cfg.AllowedHosts, "boards-api.greenhouse.io")
	if err := config.Save(cfgPath, cfg); err != nil {
		b.Fatal(err)
	}

	ledgerDir := filepath.Join(stateDir, "ledger")
	if err := os.MkdirAll(ledgerDir, 0o700); err != nil {
		b.Fatal(err)
	}

	desc := strings.Repeat("Distributed systems and Go backend engineering services on Kubernetes. ", 30)
	baseEvents := func(path string, count int) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			b.Fatal(err)
		}
		defer f.Close()
		for i := range count {
			co := fmt.Sprintf("Co%03d", i%200)
			k := fmt.Sprintf("gh:%s:%d", strings.ToLower(co), i)
			url := fmt.Sprintf("https://boards.greenhouse.io/%s/jobs/%d", strings.ToLower(co), i)
			ev := findFixtureEvent(findCase{key: k, company: co, url: url, desc: desc}, jobsT0.Add(time.Duration(i)*time.Second))
			line, err := json.Marshal(ev)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := f.Write(append(line, '\n')); err != nil {
				b.Fatal(err)
			}
		}
		if err := f.Sync(); err != nil {
			b.Fatal(err)
		}
	}

	// Build an initial 20,000-record ledger (~48 MiB events.jsonl) so checkpoint
	// serialization and fsync represent realistic resident server load.
	const initialRecords = 20000
	eventsPath := filepath.Join(ledgerDir, "events.jsonl")
	baseEvents(eventsPath, initialRecords)

	// Pre-build a > 8 MiB (jobsCheckpointAfter) tail payload to append per iteration.
	var tailBuf strings.Builder
	for i := 0; tailBuf.Len() < int(jobsCheckpointAfter)+(1<<20); i++ {
		co := fmt.Sprintf("TailCo%02d", i%50)
		k := fmt.Sprintf("gh:%s:tail-%d", strings.ToLower(co), i)
		url := fmt.Sprintf("https://boards.greenhouse.io/%s/jobs/tail-%d", strings.ToLower(co), i)
		ev := findFixtureEvent(findCase{key: k, company: co, url: url, desc: desc}, jobsT0.Add(time.Duration(initialRecords+i)*time.Second))
		line, err := json.Marshal(ev)
		if err != nil {
			b.Fatal(err)
		}
		tailBuf.Write(line)
		tailBuf.WriteByte('\n')
	}
	tailBytes := []byte(tailBuf.String())

	targetPage := "https://boards.greenhouse.io/co000/jobs/0"

	var findDurations, hydrateDurations []time.Duration
	b.ResetTimer()
	for iter := range b.N {
		b.StopTimer()
		// Reset events.jsonl to base size + remove old checkpoint so each
		// iteration crosses jobsCheckpointAfter cleanly.
		if iter > 0 {
			baseEvents(eventsPath, initialRecords)
			_ = os.Remove(filepath.Join(stateDir, "readmodel", "ledger.ckpt"))
		}
		res, err := e.openJobsResident()
		if err != nil {
			b.Fatal(err)
		}
		clk := &fakeClock{t: jobsT0}
		res.clock = clk.now
		s := newJobsServer(e, res, io.Discard)
		// Warm the find view and snapshot.
		if resp := s.runOp("warm", serveOps["find"], []string{"--url", targetPage}); !resp.OK {
			b.Fatalf("warm find: %+v", resp.Error)
		}
		snap := res.rd.Snapshot()
		// Pick 32 records for concurrent Hydrate calls.
		hydrateBase := make([]ledger.Record, 32)
		copy(hydrateBase, snap.Records[:32])

		// Append > 8 MiB (jobsCheckpointAfter) to events.jsonl.
		af, err := os.OpenFile(eventsPath, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := af.Write(tailBytes); err != nil {
			af.Close()
			b.Fatal(err)
		}
		af.Close()

		// Advance clock past findRefreshAfter (within findStaleMax) so find is
		// stale-while-revalidate.
		clk.add(findRefreshAfter + time.Second)

		b.StartTimer()
		var wg sync.WaitGroup
		var mu sync.Mutex
		stop := make(chan struct{})

		// Trigger the 8+ MiB Advance + checkpoint save via res.read() in background.
		advDone := make(chan error, 1)
		go func() {
			_, _, err := res.read()
			advDone <- err
		}()

		// Give res.read() a tiny head start so it enters Advance/checkpoint.
		time.Sleep(5 * time.Millisecond)

		// Concurrently run stale-while-revalidate finds and Hydrate calls while
		// Advance + checkpoint save is running.
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					t0 := time.Now()
					resp := s.runOp("f", serveOps["find"], []string{"--url", targetPage})
					d := time.Since(t0)
					if !resp.OK {
						b.Errorf("find: %+v", resp.Error)
						return
					}
					mu.Lock()
					findDurations = append(findDurations, d)
					mu.Unlock()
					time.Sleep(2 * time.Millisecond)
				}
			}()
		}
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					recs := slices.Clone(hydrateBase)
					t0 := time.Now()
					err := res.rd.Hydrate(recs, func(ledger.Record) bool { return true })
					d := time.Since(t0)
					if err != nil {
						b.Errorf("hydrate: %v", err)
						return
					}
					mu.Lock()
					hydrateDurations = append(hydrateDurations, d)
					mu.Unlock()
					time.Sleep(2 * time.Millisecond)
				}
			}()
		}

		if err := <-advDone; err != nil {
			b.Fatal(err)
		}
		// Keep sampling briefly after Advance returns so async checkpoint writes
		// overlap with find and Hydrate calls too.
		time.Sleep(50 * time.Millisecond)
		close(stop)
		wg.Wait()
		b.StopTimer()

		// Ensure clean close (also waits for any background checkpoint write).
		if err := res.Close(); err != nil {
			b.Fatal(err)
		}
		_ = context.Background()
	}

	findP95 := percentileDuration(findDurations, 0.95)
	findMax := percentileDuration(findDurations, 1.0)
	hydP95 := percentileDuration(hydrateDurations, 0.95)
	hydMax := percentileDuration(hydrateDurations, 1.0)
	b.ReportMetric(float64(findP95.Microseconds())/1000.0, "find-p95-ms")
	b.ReportMetric(float64(findMax.Microseconds())/1000.0, "find-max-ms")
	b.ReportMetric(float64(hydP95.Microseconds())/1000.0, "hydrate-p95-ms")
	b.ReportMetric(float64(hydMax.Microseconds())/1000.0, "hydrate-max-ms")
	b.Logf("find (n=%d): p95=%s max=%s | hydrate (n=%d): p95=%s max=%s",
		len(findDurations), findP95.Round(time.Microsecond), findMax.Round(time.Microsecond),
		len(hydrateDurations), hydP95.Round(time.Microsecond), hydMax.Round(time.Microsecond))
}
