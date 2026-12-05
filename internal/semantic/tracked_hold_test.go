package semantic

import (
	"context"
	"math/rand"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// settledGoroutines polls runtime.NumGoroutine until two reads 50ms apart
// agree (or 2s pass) and returns the last read: goroutines earlier tests left
// to finish are not counted against the test that reads it.
func settledGoroutines() int {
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

// goroutinesAtMost polls, up to 5s, for runtime.NumGoroutine to be at most
// limit and returns the last read.
func goroutinesAtMost(limit int) int {
	deadline := time.Now().Add(5 * time.Second)
	n := runtime.NumGoroutine()
	for n > limit && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		n = runtime.NumGoroutine()
	}
	return n
}

// goroutineSlack is how far the goroutine count may drift for reasons other
// than the tracker (the runtime, the test framework, a timer).
const goroutineSlack = 4

// abandonedTracker returns a tracker whose one Embed, abandoned by callEmbed
// at its deadline, stays inside until the returned release is called.
func abandonedTracker(t *testing.T) (*TrackedEmbedder, *drainEmbedder, func()) {
	t.Helper()
	d := &drainEmbedder{release: make(chan struct{}), entered: make(chan struct{}, 1)}
	var once sync.Once
	release := func() { once.Do(func() { close(d.release) }) }
	t.Cleanup(release)
	tr := TrackEmbedder(d)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := callEmbed(ctx, tr, []string{"held"}, KindQuery); err == nil {
		t.Fatal("the abandoned call returned without an error")
	}
	select {
	case <-d.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Embed did not start")
	}
	return tr, d, release
}

// Wait and AfterDrain on a tracker held by an Embed that does not return
// leave no goroutine parked per call: 50 Wait(0), 50 Wait(1ms) and 50
// AfterDrain leave the goroutine count where it was. When the Embed returns,
// each callback runs exactly once, none under the Embed.
func TestTrackedWaitAndAfterDrainParkNoGoroutines(t *testing.T) {
	tr, d, release := abandonedTracker(t)
	base := settledGoroutines()
	const n = 50
	for i := 0; i < n; i++ {
		if tr.Wait(0) {
			t.Fatal("Wait(0) reported drained with an Embed inside")
		}
		if tr.Wait(time.Millisecond) {
			t.Fatal("Wait(1ms) reported drained with an Embed inside")
		}
	}
	runs := make([]atomic.Int32, n)
	var under atomic.Int32
	for i := 0; i < n; i++ {
		tr.AfterDrain(func() {
			if d.inside.Load() > 0 {
				under.Add(1)
			}
			runs[i].Add(1)
		})
	}
	if got := goroutinesAtMost(base + goroutineSlack); got > base+goroutineSlack {
		t.Fatalf("%d goroutines after %d Wait and %d AfterDrain calls, %d before: calls left goroutines parked", got, 2*n, n, base)
	}
	for i := range runs {
		if runs[i].Load() != 0 {
			t.Fatalf("callback %d ran while the Embed was inside", i)
		}
	}
	release()
	deadline := time.Now().Add(5 * time.Second)
	for {
		all := true
		for i := range runs {
			if runs[i].Load() == 0 {
				all = false
			}
		}
		if all {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not every callback ran within 5s of the Embed returning")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	for i := range runs {
		if r := runs[i].Load(); r != 1 {
			t.Fatalf("callback %d ran %d times, want 1", i, r)
		}
	}
	if under.Load() != 0 {
		t.Fatalf("%d callbacks ran under the Embed", under.Load())
	}
	if !tr.Wait(0) {
		t.Fatal("Wait(0) reported still running after the Embed returned")
	}
}

// Wait(0) on a tracker with nothing pinned or inside is true every time, with
// no grace and no sleep: the answer is read, not raced against a timer. With
// a pin it is false, and true again once the pin is dropped.
func TestTrackedWaitZeroIsExact(t *testing.T) {
	tr := TrackEmbedder(NewFakeEmbedder(8, nil))
	for i := 0; i < 5000; i++ {
		if !tr.Wait(0) {
			t.Fatalf("Wait(0) on an idle tracker said still running (iteration %d)", i)
		}
	}
	if _, err := callEmbed(context.Background(), tr, []string{"one synthetic text"}, KindDocument); err != nil {
		t.Fatal(err)
	}
	if !tr.Wait(0) {
		t.Fatal("Wait(0) after a call that returned said still running")
	}
	tr.pin()
	if tr.Wait(0) || tr.Wait(time.Millisecond) {
		t.Fatal("Wait reported drained with a pin held")
	}
	tr.unpin()
	if !tr.Wait(0) {
		t.Fatal("Wait(0) after the pin was dropped said still running")
	}
	if !tr.Wait(-time.Second) {
		t.Fatal("Wait with a negative bound on an idle tracker said still running")
	}
}

// Each callback runs exactly once, in its own goroutine (a callback that
// takes a lock its registrant holds does not deadlock), every callback
// registered for one drain runs, and after a re-arm (hold, drain, hold again)
// only the callbacks registered for the second drain run at the second.
func TestTrackedAfterDrainOncePerDrainAndRearms(t *testing.T) {
	tr := TrackEmbedder(NewFakeEmbedder(8, nil))
	var mu sync.Mutex
	ran := make(chan struct{}, 1)
	mu.Lock()
	tr.AfterDrain(func() {
		mu.Lock()
		defer mu.Unlock()
		ran <- struct{}{}
	})
	mu.Unlock()
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("a callback registered while idle did not run within 5s (run inline under its registrant's lock?)")
	}

	var first [3]atomic.Int32
	var second atomic.Int32
	waitRuns := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("%s within 5s", what)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}

	tr.pin()
	for i := range first {
		tr.AfterDrain(func() { first[i].Add(1) })
	}
	time.Sleep(30 * time.Millisecond)
	for i := range first {
		if first[i].Load() != 0 {
			t.Fatalf("callback %d ran with a pin held", i)
		}
	}
	tr.unpin()
	waitRuns("the first drain's callbacks did not all run", func() bool {
		return first[0].Load() == 1 && first[1].Load() == 1 && first[2].Load() == 1
	})

	tr.pin() // re-arm
	tr.AfterDrain(func() { second.Add(1) })
	time.Sleep(30 * time.Millisecond)
	if second.Load() != 0 {
		t.Fatal("the second drain's callback ran with a pin held")
	}
	tr.unpin()
	waitRuns("the second drain's callback did not run", func() bool { return second.Load() == 1 })
	time.Sleep(50 * time.Millisecond)
	for i := range first {
		if r := first[i].Load(); r != 1 {
			t.Fatalf("first-drain callback %d ran %d times, want 1", i, r)
		}
	}
	if r := second.Load(); r != 1 {
		t.Fatalf("second-drain callback ran %d times, want 1", r)
	}

	// A callback may call back into the tracker.
	nested := make(chan bool, 1)
	tr.AfterDrain(func() {
		tr.AfterDrain(func() { nested <- tr.Wait(0) })
	})
	select {
	case ok := <-nested:
		if !ok {
			t.Fatal("Wait(0) inside a callback on an idle tracker said still running")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a callback registered from a callback did not run")
	}
}

// Concurrent pins, unpins, Embed calls (some abandoned at their deadline),
// Waits and AfterDrains on a tracker and on a tracker that wraps it: no data
// race, no panic, and once everything has returned every callback has run
// exactly once on both trackers.
func TestTrackedHammerNoLostOrDoubleCallback(t *testing.T) {
	inner := TrackEmbedder(&sleepyEmbedder{})
	outer := &TrackedEmbedder{Embedder: inner}
	trackers := []*TrackedEmbedder{inner, outer}

	const workers, iters, registrars, perRegistrar = 8, 150, 4, 100
	var (
		wg   sync.WaitGroup
		runs [2][registrars * perRegistrar]atomic.Int32
	)
	stop := make(chan struct{})
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(w)))
			for i := 0; i < iters; i++ {
				tr := trackers[rng.Intn(2)]
				switch rng.Intn(3) {
				case 0:
					tr.pin()
					tr.unpin()
				default:
					ctx, cancel := context.WithTimeout(context.Background(), time.Duration(rng.Intn(400))*time.Microsecond)
					_, _ = callEmbed(ctx, tr, []string{"one synthetic text"}, KindDocument)
					cancel()
				}
			}
		}()
	}
	var (
		waiters  sync.WaitGroup
		stopOnce sync.Once
	)
	stopWaiters := func() { stopOnce.Do(func() { close(stop); waiters.Wait() }) }
	defer stopWaiters() // every exit path, a t.Fatal included
	for w := 0; w < 4; w++ {
		waiters.Add(1)
		go func() {
			defer waiters.Done()
			rng := rand.New(rand.NewSource(int64(100 + w)))
			for {
				select {
				case <-stop:
					return
				default:
				}
				trackers[rng.Intn(2)].Wait(time.Duration(rng.Intn(300)) * time.Microsecond)
			}
		}()
	}
	for r := 0; r < registrars; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perRegistrar; i++ {
				id := r*perRegistrar + i
				for k, tr := range trackers {
					tr.AfterDrain(func() { runs[k][id].Add(1) })
				}
				time.Sleep(time.Duration(i%3) * 100 * time.Microsecond)
			}
		}()
	}
	wg.Wait()
	stopWaiters()
	for k, tr := range trackers {
		if !tr.Wait(10 * time.Second) {
			t.Fatalf("tracker %d not drained 10s after every caller returned", k)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		missing := 0
		for k := range runs {
			for id := range runs[k] {
				if runs[k][id].Load() == 0 {
					missing++
				}
			}
		}
		if missing == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d callbacks never ran", missing)
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	for k := range runs {
		for id := range runs[k] {
			if r := runs[k][id].Load(); r != 1 {
				t.Fatalf("tracker %d callback %d ran %d times, want 1", k, id, r)
			}
		}
	}
}

// sleepyEmbedder answers after a short, varying pause that ignores ctx, so
// some calls outlive the caller's deadline and are abandoned.
type sleepyEmbedder struct{ n atomic.Int64 }

func (s *sleepyEmbedder) Model() string { return "sleepy/dim=2" }
func (s *sleepyEmbedder) Embed(_ context.Context, texts []string, _ Kind) ([][]float32, error) {
	time.Sleep(time.Duration(s.n.Add(1)%5) * 100 * time.Microsecond)
	rows := make([][]float32, len(texts))
	for i := range rows {
		rows[i] = []float32{1, 0}
	}
	return rows, nil
}

// A call pinned the way callEmbed pins it, before it enters Embed, already
// counts: Wait(0) is false and an AfterDrain callback waits. Both ways the
// pin ends (Embed entered and returned; unpin without entering) drain the
// tracker and run the callback exactly once.
func TestTrackedPinnedCallCountsBeforeEmbed(t *testing.T) {
	for _, exit := range []string{"embed", "unpin"} {
		t.Run(exit, func(t *testing.T) {
			tr := TrackEmbedder(NewFakeEmbedder(8, nil))
			tr.pin()
			var runs atomic.Int32
			tr.AfterDrain(func() { runs.Add(1) })
			if tr.Wait(0) {
				t.Fatal("Wait(0) reported drained with a pinned call not yet in Embed")
			}
			time.Sleep(30 * time.Millisecond)
			if runs.Load() != 0 {
				t.Fatal("the callback ran while a call was pinned")
			}
			switch exit {
			case "embed":
				if _, err := tr.Embed(context.Background(), []string{"one synthetic text"}, KindDocument); err != nil {
					t.Fatal(err)
				}
			case "unpin":
				tr.unpin()
			}
			if !tr.Wait(5 * time.Second) {
				t.Fatal("not drained after the pinned call ended")
			}
			deadline := time.Now().Add(5 * time.Second)
			for runs.Load() == 0 {
				if time.Now().After(deadline) {
					t.Fatal("the callback did not run within 5s of the drain")
				}
				time.Sleep(2 * time.Millisecond)
			}
			time.Sleep(50 * time.Millisecond)
			if r := runs.Load(); r != 1 {
				t.Fatalf("the callback ran %d times, want 1", r)
			}
		})
	}
}
