package ledger

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Concurrent Body and Hydrate calls execute ReadAt and JSON decoding in
// parallel without serializing on Reader.mu.
func TestReaderHydrateAndBodyRunInParallel(t *testing.T) {
	dir := t.TempDir()
	growLedger(t, dir, 0, 8)
	r, err := OpenReader(dir, ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	snap := r.Snapshot()
	if len(snap.Records) < 4 {
		t.Fatalf("expected at least 4 records, got %d", len(snap.Records))
	}

	t.Run("Body and Hydrate overlap", func(t *testing.T) {
		var inside atomic.Int32
		both := make(chan struct{})
		release := make(chan struct{})
		var once, freed sync.Once
		free := func() { freed.Do(func() { close(release) }) }
		defer free()

		r.mu.Lock()
		r.readHook = func() {
			if inside.Add(1) == 2 {
				once.Do(func() { close(both) })
			}
			<-release
		}
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			r.readHook = nil
			r.mu.Unlock()
		}()

		bodyErr := make(chan error, 1)
		hydErr := make(chan error, 1)
		k0 := snap.Records[0].Key
		recs := []Record{snap.Records[1], snap.Records[2]}

		go func() {
			d, err := r.Body(k0)
			if err == nil && d == "" {
				err = errors.New("empty body")
			}
			bodyErr <- err
		}()
		go func() {
			hydErr <- r.Hydrate(recs, func(Record) bool { return true })
		}()

		select {
		case <-both:
		case <-time.After(5 * time.Second):
			free()
			t.Fatalf("Body and Hydrate did not run in parallel (inside=%d)", inside.Load())
		}
		free()
		if err := <-bodyErr; err != nil {
			t.Fatalf("Body: %v", err)
		}
		if err := <-hydErr; err != nil {
			t.Fatalf("Hydrate: %v", err)
		}
		for _, rec := range recs {
			if rec.BodyEvicted || rec.Posting.Description == "" {
				t.Fatalf("record %s was not hydrated", rec.Key)
			}
		}
	})

	t.Run("two Hydrate calls overlap", func(t *testing.T) {
		var inside atomic.Int32
		both := make(chan struct{})
		release := make(chan struct{})
		var once, freed sync.Once
		free := func() { freed.Do(func() { close(release) }) }
		defer free()

		r.mu.Lock()
		r.readHook = func() {
			if inside.Add(1) == 2 {
				once.Do(func() { close(both) })
			}
			<-release
		}
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			r.readHook = nil
			r.mu.Unlock()
		}()

		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for g := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				recs := []Record{snap.Records[g*2], snap.Records[g*2+1]}
				errs <- r.Hydrate(recs, func(Record) bool { return true })
			}()
		}
		select {
		case <-both:
		case <-time.After(5 * time.Second):
			free()
			wg.Wait()
			t.Fatalf("two Hydrate calls did not run in parallel (inside=%d)", inside.Load())
		}
		free()
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("Hydrate: %v", err)
			}
		}
	})
}

// Concurrent Hydrate, Body, Advance (with async checkpoints), refold (file
// replacement), and Close do not race or return unexpected errors under -race.
func TestReaderConcurrentHydrateBodyAdvanceRefoldClose(t *testing.T) {
	state := t.TempDir()
	dir := filepath.Join(state, "ledger")
	growLedger(t, dir, 0, 12)
	r, err := OpenReader(dir, ckOpts(state))
	if err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	report := func(err error) {
		if err == nil || errors.Is(err, ErrClosed) || errors.Is(err, ErrBodyUnavailable) {
			return
		}
		select {
		case errs <- err:
		default:
		}
	}

	// Concurrent Body and Hydrate readers.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				snap := r.Snapshot()
				for _, rec := range snap.Records {
					if rec.BodyEvicted {
						_, err := r.Body(rec.Key)
						report(err)
						break
					}
				}
				report(r.Hydrate(snap.Records, func(rec Record) bool {
					return strings.HasSuffix(string(rec.Key), "-0")
				}))
				_ = r.Info()
			}
		}()
	}

	// Concurrent Advance callers.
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
				_, err := r.Advance()
				report(err)
			}
		}()
	}

	// Appends and a file replacement (refold) while readers and async
	// checkpoints are active.
	growLedger(t, dir, 1, 6)
	other := t.TempDir()
	growLedger(t, other, 0, 10)
	growLedger(t, other, 2, 6)
	if err := atomicfile.Rename(eventsPath(other), eventsPath(dir)); err != nil {
		t.Fatal(err)
	}
	growLedger(t, dir, 3, 6)

	// Close while readers and Advance are still running.
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	close(stop)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("unexpected concurrent error: %v", err)
	}

	// Subsequent calls after Close must return ErrClosed.
	if _, err := r.Advance(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Advance after Close: %v, want ErrClosed", err)
	}
	if _, err := r.Body("gh:acme:0-0"); !errors.Is(err, ErrClosed) {
		t.Fatalf("Body after Close: %v, want ErrClosed", err)
	}
	if err := r.Hydrate([]Record{{Key: "gh:acme:0-0", BodyEvicted: true}}, func(Record) bool { return true }); !errors.Is(err, ErrClosed) {
		t.Fatalf("Hydrate after Close: %v, want ErrClosed", err)
	}
}

// Advance dispatches checkpoint writes to a single bounded background worker
// without blocking Advance, coalesces multiple triggers into the latest
// pending payload, and Close waits cleanly before closing the events file.
func TestReaderAsyncCheckpointCoalescesAndClosesCleanly(t *testing.T) {
	state := t.TempDir()
	dir := filepath.Join(state, "ledger")
	growLedger(t, dir, 0, 6)

	r, err := OpenReader(dir, ckOpts(state))
	if err != nil {
		t.Fatal(err)
	}

	// Block the first async checkpoint write inside atomicfile.Write's Sync.
	var inFlight, maxInFlight, syncCalls atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var blockFirst atomic.Bool
	blockFirst.Store(true)
	var freed sync.Once
	free := func() { freed.Do(func() { close(release) }) }
	defer free()

	ckptDir := filepath.Dir(ckOpts(state).Checkpoint)
	t.Cleanup(atomicfile.ObserveSyncForTest(ckptDir, true, func(path string, isDir bool) error {
		if isDir {
			return nil
		}
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)
		if syncCalls.Add(1) == 1 && blockFirst.Load() {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
		return nil
	}))

	// Round 1: Advance must return without blocking on the checkpoint write.
	growLedger(t, dir, 1, 4)
	advDone := make(chan error, 1)
	go func() {
		_, err := r.Advance()
		advDone <- err
	}()
	select {
	case err := <-advDone:
		if err != nil {
			t.Fatalf("Advance round 1: %v", err)
		}
	case <-time.After(5 * time.Second):
		free()
		t.Fatal("Advance blocked on async checkpoint write")
	}

	// Wait until the background worker is blocked inside the first write.
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		free()
		t.Fatal("background checkpoint worker did not start")
	}

	// While write #1 is blocked, Body and Hydrate must still succeed immediately,
	// and two more Advances must coalesce into a single pending write.
	if _, err := r.Body("gh:acme:1-0"); err != nil {
		free()
		t.Fatalf("Body while checkpoint blocked: %v", err)
	}
	f := mustOpen(t, dir)
	for i := range 2 {
		k := fmt.Sprintf("gh:acme:coalesce-%d", i)
		if err := f.Append(context.Background(), postEv(k, posting.Triaged, t0.Add(time.Duration(i)*time.Minute), "Eng", "body "+k)); err != nil {
			f.Close()
			free()
			t.Fatal(err)
		}
		if _, err := r.Advance(); err != nil {
			f.Close()
			free()
			t.Fatalf("Advance coalesce %d: %v", i, err)
		}
	}
	f.Close()

	// Release write #1 and wait for the coalesced write to finish via Close.
	blockFirst.Store(false)
	free()

	// Wait for the background worker to persist the coalesced checkpoint
	// before calling Close (Close drops unstarted pending jobs on shutdown).
	deadline := time.Now().Add(5 * time.Second)
	for syncCalls.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("coalesced checkpoint write did not run (syncCalls=%d)", syncCalls.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if m := maxInFlight.Load(); m != 1 {
		t.Fatalf("max concurrent checkpoint writes = %d, want 1", m)
	}
	if calls := syncCalls.Load(); calls != 2 {
		t.Fatalf("checkpoint writes = %d, want 2 (1 initial + 1 coalesced)", calls)
	}

	// A fresh Reader must load the coalesced checkpoint with 0 bytes left to fold.
	r2, err := OpenReader(dir, ckOpts(state))
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	if info := r2.Info(); info.Checkpoint != "loaded" || info.Folded != 0 {
		t.Fatalf("reopen after coalesced checkpoint: %+v", info)
	}
	sameView(t, "after async checkpoint", viewOf(t, r2), freshView(t, dir))
}
