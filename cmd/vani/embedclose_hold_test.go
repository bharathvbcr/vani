package main

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// closerGoroutineSlack is how far the goroutine count may drift for reasons
// other than the closer (the runtime, the test framework, a timer).
const closerGoroutineSlack = 4

// settledGoroutineCount polls runtime.NumGoroutine until two reads 50ms apart
// agree (or 2s pass), so goroutines earlier tests left to finish are not
// counted against this one.
func settledGoroutineCount() int {
	deadline := time.Now().Add(2 * time.Second)
	last := runtime.NumGoroutine()
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		n := runtime.NumGoroutine()
		if n == last {
			return n
		}
		last = n
	}
	return last
}

// openWithJoin opens j through openEmbedderJoining with the join bound join
// returns, read on each closer call.
func openWithJoin(t *testing.T, j *joinEmbedder, join func() time.Duration) (semantic.Embedder, func() error) {
	t.Helper()
	old := openEmbedder
	t.Cleanup(func() { openEmbedder = old })
	openEmbedder = j.opener()
	emb, closeEmb, err := openEmbedderJoining(context.Background(), config.Config{}, join)
	if err != nil {
		t.Fatal(err)
	}
	return emb, closeEmb
}

// 50 closer calls while an abandoned Embed is stuck leave the goroutine count
// where it was before the first call: no call parks a goroutine. When the
// Embed returns the model is closed exactly once.
func TestEmbedCloseRepeatedCallsParkNoGoroutines(t *testing.T) {
	j := newJoinEmbedder(t)
	emb, closeEmb := openWithJoin(t, j, func() time.Duration { return 0 })
	abandonOne(t, emb, j)
	base := settledGoroutineCount()
	const n = 50
	for i := 0; i < n; i++ {
		if err, _ := closeBounded(t, closeEmb, 5*time.Second); !errors.Is(err, errEmbedStillRunning) {
			t.Fatalf("close %d err %v, want errEmbedStillRunning", i, err)
		}
	}
	limit := base + closerGoroutineSlack
	got := runtime.NumGoroutine()
	for deadline := time.Now().Add(5 * time.Second); got > limit && time.Now().Before(deadline); got = runtime.NumGoroutine() {
		time.Sleep(10 * time.Millisecond)
	}
	if got > limit {
		t.Fatalf("%d goroutines after %d closer calls, %d before: calls left goroutines parked", got, n, base)
	}
	if j.closes.Load() != 0 {
		t.Fatal("closed while the Embed was inside")
	}
	j.letGo()
	j.waitIdle(t)
	j.waitClosedOnce(t)
}

// With a zero join bound and nothing in flight the model is closed before the
// closer returns, never deferred. No sleep or grace is involved.
func TestEmbedCloseZeroBoundIdleClosesBeforeReturn(t *testing.T) {
	for i := 0; i < 20; i++ {
		j := newJoinEmbedder(t)
		j.letGo()
		emb, closeEmb := openWithJoin(t, j, func() time.Duration { return 0 })
		cos, ok, err := semantic.NewSimilarity(emb, nil)(context.Background(), "", "one synthetic text", "", "another synthetic text")
		if err != nil || !ok || cos != 1 {
			t.Fatalf("a call with no deadline: cos %v ok %v err %v", cos, ok, err)
		}
		late := embedLateCloses.Load()
		if err := closeEmb(); err != nil {
			t.Fatalf("round %d: idle close with a zero bound: %v", i, err)
		}
		if n := j.closes.Load(); n != 1 {
			t.Fatalf("round %d: %d closes by the time the closer returned, want 1", i, n)
		}
		if n := embedLateCloses.Load() - late; n != 0 {
			t.Fatalf("round %d: %d deferred closes with nothing in flight", i, n)
		}
	}
}

// Once a closer has deferred the close, a later call returns at once with the
// same error, even under a one-hour bound; it arranges no second late close.
// After the late close has run a call returns nil.
func TestEmbedCloseRepeatAfterDeferralDoesNotWaitAgain(t *testing.T) {
	j := newJoinEmbedder(t)
	var join atomic.Int64
	join.Store(int64(30 * time.Millisecond))
	emb, closeEmb := openWithJoin(t, j, func() time.Duration { return time.Duration(join.Load()) })
	abandonOne(t, emb, j)
	late := embedLateCloses.Load()
	if err, _ := closeBounded(t, closeEmb, 5*time.Second); !errors.Is(err, errEmbedStillRunning) {
		t.Fatalf("first close err %v, want errEmbedStillRunning", err)
	}
	join.Store(int64(time.Hour))
	// A regression waits for the hour: this releases the Embed so the test
	// fails with a message instead of hanging.
	var rescued atomic.Bool
	rescue := time.AfterFunc(4*time.Second, func() { rescued.Store(true); j.letGo() })
	defer rescue.Stop()
	err, took := closeBounded(t, closeEmb, 10*time.Second)
	if rescued.Load() || took > time.Second {
		t.Fatalf("the repeat call took %v under a 1h bound (held until the rescue: %v)", took, rescued.Load())
	}
	if !errors.Is(err, errEmbedStillRunning) {
		t.Fatalf("repeat close err %v, want errEmbedStillRunning", err)
	}
	if n := embedLateCloses.Load() - late; n != 1 {
		t.Fatalf("%d deferred closes arranged, want 1", n)
	}
	if j.closes.Load() != 0 {
		t.Fatal("closed while the Embed was inside")
	}
	j.letGo()
	j.waitIdle(t)
	j.waitClosedOnce(t)
	if err, took := closeBounded(t, closeEmb, 5*time.Second); err != nil || took > time.Second {
		t.Fatalf("a call after the late close: err %v after %v, want nil at once", err, took)
	}
}

// Concurrent closer calls close the model once: with nothing in flight, and
// with a stuck Embed that is released while they run.
func TestEmbedCloseConcurrentCallsCloseOnce(t *testing.T) {
	const callers = 16
	run := func(t *testing.T, closeEmb func() error) []error {
		t.Helper()
		errs := make([]error, callers)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range errs {
			wg.Add(1)
			go func() { defer wg.Done(); <-start; errs[i] = closeEmb() }()
		}
		close(start)
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("concurrent closer calls did not all return within 10s")
		}
		return errs
	}
	t.Run("idle", func(t *testing.T) {
		j := newJoinEmbedder(t)
		j.letGo()
		_, closeEmb := openWithJoin(t, j, func() time.Duration { return time.Hour })
		for i, err := range run(t, closeEmb) {
			if err != nil {
				t.Fatalf("caller %d: %v", i, err)
			}
		}
		if n := j.closes.Load(); n != 1 {
			t.Fatalf("%d closes, want 1", n)
		}
	})
	t.Run("stuck then released", func(t *testing.T) {
		j := newJoinEmbedder(t)
		emb, closeEmb := openWithJoin(t, j, func() time.Duration { return 100 * time.Millisecond })
		abandonOne(t, emb, j)
		go func() { time.Sleep(50 * time.Millisecond); j.letGo() }()
		for i, err := range run(t, closeEmb) {
			if err != nil && !errors.Is(err, errEmbedStillRunning) {
				t.Fatalf("caller %d: %v", i, err)
			}
		}
		j.waitIdle(t)
		j.waitClosedOnce(t)
	})
}

// A closer call waiting out a long bound does not hold up another call or the
// late close: a second call with a short bound defers at once, and when the
// stuck Embed returns both calls end and the model is closed once.
func TestEmbedCloseWaitDoesNotBlockOtherCallsOrLateClose(t *testing.T) {
	j := newJoinEmbedder(t)
	var calls atomic.Int32
	longEntered := make(chan struct{})
	emb, closeEmb := openWithJoin(t, j, func() time.Duration {
		if calls.Add(1) == 1 {
			close(longEntered)
			return time.Hour
		}
		return 30 * time.Millisecond
	})
	abandonOne(t, emb, j)
	var rescued atomic.Bool
	rescue := time.AfterFunc(4*time.Second, func() { rescued.Store(true); j.letGo() })
	defer rescue.Stop()

	longDone := make(chan error, 1)
	go func() { longDone <- closeEmb() }()
	select {
	case <-longEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("the long call did not start")
	}
	err, took := closeBounded(t, closeEmb, 10*time.Second)
	if rescued.Load() || took > time.Second {
		t.Fatalf("the short call took %v behind a call waiting out a 1h bound (held until the rescue: %v)", took, rescued.Load())
	}
	if !errors.Is(err, errEmbedStillRunning) {
		t.Fatalf("short call err %v, want errEmbedStillRunning", err)
	}
	if j.closes.Load() != 0 {
		t.Fatal("closed while the Embed was inside")
	}
	j.letGo()
	select {
	case err := <-longDone:
		if err != nil && !errors.Is(err, errEmbedStillRunning) {
			t.Fatalf("long call err %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the long call did not end within 5s of the Embed returning")
	}
	j.waitIdle(t)
	j.waitClosedOnce(t)
}
