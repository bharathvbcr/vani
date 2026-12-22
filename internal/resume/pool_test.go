package resume

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/testutil/inflight"
)

// fakePoolWorker is an in-memory PoolWorker for deterministic pool unit tests.
type fakePoolWorker struct {
	hash     string
	gapFn    func(ctx context.Context, jd, persona string) (Gap, error)
	scoreFn  func(ctx context.Context, jd, persona string) (Score, error)
	closed   atomic.Int32
	inFlight atomic.Int32
}

func (f *fakePoolWorker) ToolsHash() string { return f.hash }

func (f *fakePoolWorker) Gap(ctx context.Context, jd, persona string) (Gap, error) {
	f.inFlight.Add(1)
	defer f.inFlight.Add(-1)
	if f.gapFn != nil {
		return f.gapFn(ctx, jd, persona)
	}
	return Gap{CoveragePct: 80, MustHaves: []Coverage{{Requirement: "go", Status: "covered"}}}, nil
}

func (f *fakePoolWorker) Score(ctx context.Context, jd, persona string) (Score, error) {
	f.inFlight.Add(1)
	defer f.inFlight.Add(-1)
	if f.scoreFn != nil {
		return f.scoreFn(ctx, jd, persona)
	}
	return Score{BlockIDs: []string{"b1"}}, nil
}

func (f *fakePoolWorker) Close() error {
	f.closed.Add(1)
	return nil
}

// TestPoolLazySpawning verifies:
// - 0 processes spawned before first call
// - 1 process spawned for serial calls
// - up to N (and never more than N) processes spawned under >= N concurrent callers.
func TestPoolLazySpawning(t *testing.T) {
	const ceiling = 4
	var starts atomic.Int32
	allStarted := make(chan struct{})
	release := make(chan struct{})
	var barrier atomic.Int32

	pool := NewPool(PoolConfig{
		MaxWorkers: ceiling,
		Start: func(ctx context.Context, cfg Config) (PoolWorker, error) {
			starts.Add(1)
			return &fakePoolWorker{
				hash: "hash-v1",
				gapFn: func(ctx context.Context, jd, persona string) (Gap, error) {
					if jd == "block" {
						if barrier.Add(1) == ceiling {
							close(allStarted)
						}
						select {
						case <-release:
						case <-ctx.Done():
							return Gap{}, ctx.Err()
						}
					}
					return Gap{CoveragePct: 75}, nil
				},
			}, nil
		},
	})
	defer pool.Close()

	// 0 processes before first call.
	if got := starts.Load(); got != 0 {
		t.Fatalf("starts before first call = %d, want 0", got)
	}

	// Serial calls reuse 1 process.
	ctx := context.Background()
	for range 5 {
		if _, err := pool.Gap(ctx, "serial", ""); err != nil {
			t.Fatalf("serial Gap: %v", err)
		}
		if _, err := pool.Score(ctx, "serial", ""); err != nil {
			t.Fatalf("serial Score: %v", err)
		}
	}
	if got := starts.Load(); got != 1 {
		t.Fatalf("starts after serial calls = %d, want 1", got)
	}

	// 2*ceiling concurrent callers spawn up to ceiling and never exceed it.
	var wg sync.WaitGroup
	for range ceiling * 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := pool.Gap(ctx, "block", ""); err != nil {
				t.Errorf("concurrent Gap: %v", err)
			}
		}()
	}
	select {
	case <-allStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ceiling concurrent workers")
	}
	// Give extra waiters a moment to confirm they do not spawn past ceiling.
	time.Sleep(25 * time.Millisecond)
	if got := starts.Load(); got != ceiling {
		t.Fatalf("starts under %d concurrent callers = %d, want %d", ceiling*2, got, ceiling)
	}
	close(release)
	wg.Wait()
	if got := starts.Load(); got != ceiling {
		t.Fatalf("final starts = %d, want %d", got, ceiling)
	}
}

// TestPoolEvictsOnlyDeadWorker verifies that ErrServerGone evicts and closes
// only the dead worker without blocking healthy workers, and allows a fresh
// replacement to be spawned.
func TestPoolEvictsOnlyDeadWorker(t *testing.T) {
	var starts atomic.Int32
	healthyBlock := make(chan struct{})
	healthyEntered := make(chan struct{})
	var w1, w2, w3 *fakePoolWorker

	pool := NewPool(PoolConfig{
		MaxWorkers:   2,
		RetryBackoff: 10 * time.Minute,
		Start: func(ctx context.Context, cfg Config) (PoolWorker, error) {
			n := starts.Add(1)
			switch n {
			case 1:
				w1 = &fakePoolWorker{
					hash: "h1",
					gapFn: func(ctx context.Context, jd, persona string) (Gap, error) {
						close(healthyEntered)
						<-healthyBlock
						return Gap{CoveragePct: 90}, nil
					},
				}
				return w1, nil
			case 2:
				w2 = &fakePoolWorker{
					hash: "h1",
					gapFn: func(ctx context.Context, jd, persona string) (Gap, error) {
						return Gap{}, fmt.Errorf("pipe eof: %w", ErrServerGone)
					},
				}
				return w2, nil
			default:
				w3 = &fakePoolWorker{hash: "h1"}
				return w3, nil
			}
		},
	})
	defer pool.Close()

	// Occupy worker 1 with a healthy in-flight call.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		g, err := pool.Gap(context.Background(), "slow-healthy", "")
		if err != nil || g.CoveragePct != 90 {
			t.Errorf("healthy worker: gap=%+v err=%v", g, err)
		}
	}()
	<-healthyEntered

	// Second concurrent call spawns worker 2, which dies with ErrServerGone.
	if _, err := pool.Gap(context.Background(), "die", ""); !errors.Is(err, ErrServerGone) {
		t.Fatalf("dead worker call: got %v, want ErrServerGone", err)
	}
	if w2.closed.Load() != 1 {
		t.Fatalf("dead worker closed %d times, want 1", w2.closed.Load())
	}
	if w1.closed.Load() != 0 {
		t.Fatalf("healthy worker was closed (%d)", w1.closed.Load())
	}

	// Next call while worker 1 is still busy spawns replacement worker 3.
	if _, err := pool.Score(context.Background(), "ok", ""); err != nil {
		t.Fatalf("replacement call: %v", err)
	}
	if starts.Load() != 3 {
		t.Fatalf("starts = %d, want 3", starts.Load())
	}

	close(healthyBlock)
	wg.Wait()
	if w1.closed.Load() != 0 {
		t.Fatalf("healthy worker closed prematurely (%d)", w1.closed.Load())
	}
}

// TestPoolRetryBackoffShared verifies repeated startup failures and repeated
// worker deaths share the RetryBackoff cooldown without busy-looping.
func TestPoolRetryBackoffShared(t *testing.T) {
	clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	var cmu sync.Mutex
	now := func() time.Time { cmu.Lock(); defer cmu.Unlock(); return clock }
	advance := func(d time.Duration) { cmu.Lock(); clock = clock.Add(d); cmu.Unlock() }

	var starts atomic.Int32
	pool := NewPool(PoolConfig{
		MaxWorkers:   4,
		RetryBackoff: 10 * time.Minute,
		Now:          now,
		Start: func(ctx context.Context, cfg Config) (PoolWorker, error) {
			if starts.Add(1) == 1 {
				return nil, errors.New("binary missing")
			}
			return &fakePoolWorker{hash: "h1"}, nil
		},
	})
	defer pool.Close()

	// First call fails start; subsequent calls inside window do not re-spawn.
	if _, err := pool.Gap(context.Background(), "jd", ""); err == nil || !strings.Contains(err.Error(), "binary missing") {
		t.Fatalf("first call: %v", err)
	}
	advance(5 * time.Minute)
	if _, err := pool.Score(context.Background(), "jd", ""); err == nil || starts.Load() != 1 {
		t.Fatalf("within backoff: err=%v starts=%d", err, starts.Load())
	}
	// After backoff elapses, spawn succeeds.
	advance(5 * time.Minute)
	if _, err := pool.Score(context.Background(), "jd", ""); err != nil || starts.Load() != 2 {
		t.Fatalf("after backoff: err=%v starts=%d", err, starts.Load())
	}
}

// TestPoolPinnedToolsHash verifies:
//  1. Explicit PinnedToolsHash mismatch rejects spawned worker with ErrToolsChanged.
//  2. Unset PinnedToolsHash auto-pins to the first healthy worker's ToolsHash and
//     rejects a subsequent worker reporting a different ToolsHash.
func TestPoolPinnedToolsHash(t *testing.T) {
	// Case 1: explicit mismatch with real fake server binary.
	t.Run("explicit_mismatch", func(t *testing.T) {
		cfg := fakeConfig(t)
		cfg.PinnedToolsHash = "0000000000000000000000000000000000000000000000000000000000000000"
		pool := NewPool(PoolConfig{Client: cfg, MaxWorkers: 2})
		defer pool.Close()

		_, err := pool.Gap(context.Background(), "ok", "")
		if !errors.Is(err, ErrToolsChanged) {
			t.Fatalf("explicit mismatch: got %v, want ErrToolsChanged", err)
		}
	})

	// Case 2: unset PinnedToolsHash auto-pins from first healthy worker and
	// rejects a second worker whose ToolsHash differs (real fake server v1 vs v2).
	t.Run("auto_pin_rejects_second_worker", func(t *testing.T) {
		var starts atomic.Int32
		blockFirst := make(chan struct{})
		firstEntered := make(chan struct{})

		pool := NewPool(PoolConfig{
			Client:     fakeConfig(t),
			MaxWorkers: 2,
			Start: func(ctx context.Context, cfg Config) (PoolWorker, error) {
				n := starts.Add(1)
				if n == 1 {
					c, err := Start(ctx, cfg)
					if err != nil {
						return nil, err
					}
					return &blockingClientWrapper{Client: c, entered: firstEntered, release: blockFirst}, nil
				}
				// Second worker runs with mutated tool schema (v2).
				cfg2 := cfg
				cfg2.Env = append(append([]string(nil), cfg.Env...), "VANI_FAKE_TOOLS=v2")
				return Start(ctx, cfg2)
			},
		})
		defer pool.Close()

		// First call completes to establish pinned hash (or runs while second spawns).
		if _, err := pool.Score(context.Background(), "ok", ""); err != nil {
			t.Fatalf("first healthy call: %v", err)
		}
		if pool.ToolsHash() == "" {
			t.Fatal("expected pool.ToolsHash() to be pinned after first healthy worker")
		}

		// Hold worker 1 busy so a second call forces spawning worker 2.
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = pool.Gap(context.Background(), "ok", "")
		}()
		<-firstEntered

		_, err := pool.Score(context.Background(), "ok", "")
		close(blockFirst)
		wg.Wait()
		if !errors.Is(err, ErrToolsChanged) {
			t.Fatalf("second worker mismatch: got %v, want ErrToolsChanged", err)
		}
	})
}

type blockingClientWrapper struct {
	*Client
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingClientWrapper) Gap(ctx context.Context, jd, personaID string) (Gap, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return b.Client.Gap(ctx, jd, personaID)
}

// TestPoolContextCancellationReleasesWaiters verifies a caller waiting for a
// busy pool slot returns promptly on ctx cancellation without leaking the slot.
func TestPoolContextCancellationReleasesWaiters(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})

	pool := NewPool(PoolConfig{
		MaxWorkers: 1,
		Start: func(ctx context.Context, cfg Config) (PoolWorker, error) {
			return &fakePoolWorker{
				hash: "h1",
				gapFn: func(ctx context.Context, jd, persona string) (Gap, error) {
					if jd == "hold" {
						close(entered)
						<-release
					}
					return Gap{CoveragePct: 88}, nil
				},
			}, nil
		},
	})
	defer pool.Close()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := pool.Gap(context.Background(), "hold", ""); err != nil {
			t.Errorf("holder Gap: %v", err)
		}
	}()
	<-entered

	// Second caller waits on the single slot, then cancels promptly.
	wctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := pool.Gap(wctx, "waiter", "")
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter: got %v, want context.DeadlineExceeded", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("waiter cancellation took %v, expected prompt return", elapsed)
	}

	// Release holder and confirm the pool still works cleanly.
	close(release)
	wg.Wait()
	g, err := pool.Gap(context.Background(), "after", "")
	if err != nil || g.CoveragePct != 88 {
		t.Fatalf("after cancellation: gap=%+v err=%v", g, err)
	}
}

// TestPoolCloseTerminatesAllProcesses spawns N real fake DevPrism subprocesses
// and verifies Close() terminates all of them cleanly with no orphans.
func TestPoolCloseTerminatesAllProcesses(t *testing.T) {
	const workers = 4
	pidFile := filepath.Join(t.TempDir(), "pids.txt")
	cfg := fakeConfig(t, "VANI_FAKE_PID_LOG="+pidFile)
	pool := NewPool(PoolConfig{Client: cfg, MaxWorkers: workers})

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := pool.Gap(context.Background(), "DELAY:60", ""); err != nil {
				t.Errorf("Gap: %v", err)
			}
		}()
	}
	wg.Wait()

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read pid file: %v", err)
	}
	var pids []int
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		pid, err := strconv.Atoi(line)
		if err != nil {
			t.Fatalf("parse pid %q: %v", line, err)
		}
		pids = append(pids, pid)
	}
	if len(pids) != workers {
		t.Fatalf("spawned %d processes, want %d", len(pids), workers)
	}

	if err := pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Second Close is a safe no-op.
	if err := pool.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	// Calls after Close fail with ErrServerGone.
	if _, err := pool.Gap(context.Background(), "ok", ""); !errors.Is(err, ErrServerGone) {
		t.Fatalf("Gap after Close: got %v, want ErrServerGone", err)
	}

	// Verify every spawned PID is gone (signal 0 fails with ESRCH).
	for _, pid := range pids {
		proc, err := os.FindProcess(pid)
		if err != nil {
			continue
		}
		if err := proc.Signal(syscall.Signal(0)); err == nil {
			t.Errorf("orphan DevPrism process %d still alive after Pool.Close()", pid)
		}
	}
}

// runPostings runs Gap + Score for count postings across workers goroutines
// using scorer.
func runPostings(ctx context.Context, scorer Scorer, postings, workers int, jd string) error {
	jobs := make(chan int, postings)
	for i := range postings {
		jobs <- i
	}
	close(jobs)

	var (
		wg   sync.WaitGroup
		emu  sync.Mutex
		errs []error
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				if _, err := scorer.Gap(ctx, jd, ""); err != nil {
					emu.Lock()
					errs = append(errs, err)
					emu.Unlock()
					return
				}
				if _, err := scorer.Score(ctx, jd, ""); err != nil {
					emu.Lock()
					errs = append(errs, err)
					emu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// holdCalls listens for the fake server's HOLD calls, passes each through gate
// and then lets it answer. It returns the jd_text that makes a call do so.
func holdCalls(t *testing.T, gate *inflight.Gate) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				gate.Pass()
				conn.Close()
			}()
		}
	}()
	return "HOLD:" + ln.Addr().String()
}

// TestPoolKeepsEveryWorkerBusy is the concurrency regression test: 16 postings
// (each a Gap then a Score against a real DevPrism process) keep all 4 pooled
// workers in a call from the first to the last, where a single shared Client
// answers one at a time. BenchmarkPoolParallel measures the time this saves.
func TestPoolKeepsEveryWorkerBusy(t *testing.T) {
	const (
		postings = 16
		workers  = 4
	)
	ctx := context.Background()
	cfg := fakeConfig(t)
	cfg.CallTimeout = time.Minute // the gate gives up long before this

	// Baseline: single Client shared across 4 goroutines (serializes on Client.mu).
	one := inflight.New(1)
	if err := runPostings(ctx, startFake(t, cfg), postings, workers, holdCalls(t, one)); err != nil {
		t.Fatalf("single-client baseline: %v", err)
	}
	if err := one.Check(2 * postings); err != nil {
		t.Errorf("single client: %v", err)
	}

	pool := NewPool(PoolConfig{Client: cfg, MaxWorkers: workers})
	defer pool.Close()
	all := inflight.New(workers)
	if err := runPostings(ctx, pool, postings, workers, holdCalls(t, all)); err != nil {
		t.Fatalf("pooled run: %v", err)
	}
	if err := all.Check(2 * postings); err != nil {
		t.Errorf("pool: %v", err)
	}
}

// BenchmarkPoolParallel compares a single shared Client vs a 4-worker Pool over
// 16 postings with a simulated blocking DevPrism binary.
func BenchmarkPoolParallel(b *testing.B) {
	const (
		postings = 16
		workers  = 4
		jd       = "DELAY:25"
	)
	cfg := Config{
		BinaryPath:   os.Args[0],
		Args:         []string{"-test.run=^TestHelperProcess$"},
		Env:          []string{"VANI_FAKE_SERVER=1"},
		CallTimeout:  5 * time.Second,
		StartTimeout: 10 * time.Second,
	}
	ctx := context.Background()

	b.Run("single_client", func(b *testing.B) {
		c, err := Start(ctx, cfg)
		if err != nil {
			b.Fatalf("Start: %v", err)
		}
		defer c.Close()
		b.ResetTimer()
		for range b.N {
			if err := runPostings(ctx, c, postings, workers, jd); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("pool_4_workers", func(b *testing.B) {
		pool := NewPool(PoolConfig{Client: cfg, MaxWorkers: workers})
		defer pool.Close()
		b.ResetTimer()
		for range b.N {
			if err := runPostings(ctx, pool, postings, workers, jd); err != nil {
				b.Fatal(err)
			}
		}
	})
}
