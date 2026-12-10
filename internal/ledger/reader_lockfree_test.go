package ledger

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestReaderReadsDoNotBlockDuringSlowAdvance proves that Snapshot, Body,
// Hydrate, BodyFP, and Info return immediately while a tail Advance is blocked
// in progress.
func TestReaderReadsDoNotBlockDuringSlowAdvance(t *testing.T) {
	dir := t.TempDir()
	growLedger(t, dir, 0, 5)
	r, err := OpenReader(dir, ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	r.foldHook = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}

	growLedger(t, dir, 1, 5)
	advDone := make(chan error, 1)
	go func() {
		_, err := r.Advance()
		advDone <- err
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Advance never entered foldHook")
	}

	// All read methods must complete promptly while Advance is blocked.
	readDone := make(chan error, 1)
	go func() {
		snap := r.Snapshot()
		if len(snap.Records) != 5 {
			readDone <- fmt.Errorf("got %d records during blocked Advance, want 5", len(snap.Records))
			return
		}
		k := snap.Records[0].Key
		if _, ok := r.BodyFP(k); !ok {
			readDone <- fmt.Errorf("BodyFP missing for %s", k)
			return
		}
		if _, err := r.Body(k); err != nil {
			readDone <- fmt.Errorf("Body(%s): %w", k, err)
			return
		}
		if err := r.Hydrate(snap.Records, func(rec Record) bool { return rec.Key == k }); err != nil {
			readDone <- fmt.Errorf("Hydrate: %w", err)
			return
		}
		_ = r.Info()
		readDone <- nil
	}()

	select {
	case err := <-readDone:
		if err != nil {
			close(release)
			<-advDone
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		<-advDone
		t.Fatal("reads blocked while Advance was in progress")
	}

	close(release)
	if err := <-advDone; err != nil {
		t.Fatalf("Advance failed: %v", err)
	}
	sameView(t, "after slow advance", viewOf(t, r), freshView(t, dir))
}

// TestReaderReadsDoNotBlockDuringSlowRefold proves that Snapshot, Body,
// Hydrate, and BodyFP continue answering from the previous immutable snapshot
// and its ref-counted file handle while a full refold (file replacement) is
// blocked in progress.
func TestReaderReadsDoNotBlockDuringSlowRefold(t *testing.T) {
	dir := t.TempDir()
	growLedger(t, dir, 0, 5)
	r, err := OpenReader(dir, ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	// Replace events.jsonl to force a full refold on the next Advance.
	other := t.TempDir()
	growLedger(t, other, 0, 3)
	growLedger(t, other, 1, 4)
	if err := atomicfile.Rename(eventsPath(other), eventsPath(dir)); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	r.foldHook = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}

	advDone := make(chan error, 1)
	go func() {
		_, err := r.Advance()
		advDone <- err
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("refold never entered foldHook")
	}

	// Reads must not block and must read cleanly from the old ref-counted FD.
	readDone := make(chan error, 1)
	go func() {
		snap := r.Snapshot()
		if len(snap.Records) != 5 {
			readDone <- fmt.Errorf("got %d records during blocked refold, want 5", len(snap.Records))
			return
		}
		for _, rec := range snap.Records {
			if rec.BodyEvicted {
				if _, err := r.Body(rec.Key); err != nil {
					readDone <- fmt.Errorf("Body(%s): %w", rec.Key, err)
					return
				}
			}
			if _, ok := r.BodyFP(rec.Key); !ok {
				readDone <- fmt.Errorf("BodyFP(%s) missing", rec.Key)
				return
			}
		}
		if err := r.Hydrate(snap.Records, func(Record) bool { return true }); err != nil {
			readDone <- fmt.Errorf("Hydrate: %w", err)
			return
		}
		readDone <- nil
	}()

	select {
	case err := <-readDone:
		if err != nil {
			close(release)
			<-advDone
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		<-advDone
		t.Fatal("reads blocked while refold was in progress")
	}

	close(release)
	if err := <-advDone; err != nil {
		t.Fatalf("refold Advance failed: %v", err)
	}
	if r.Info().Refolds != 1 {
		t.Fatalf("refolds=%d, want 1", r.Info().Refolds)
	}
	sameView(t, "after slow refold", viewOf(t, r), freshView(t, dir))
}

// TestReaderReadsDoNotBlockDuringSlowCheckpointSave proves that Advance returns
// immediately while the background checkpoint worker persists the newly
// published immutable snapshot, and that concurrent reads, Hydrate, and even a
// refold proceed without blocking on the checkpoint write.
func TestReaderReadsDoNotBlockDuringSlowCheckpointSave(t *testing.T) {
	state := t.TempDir()
	dir := filepath.Join(state, "ledger")
	growLedger(t, dir, 0, 6)
	opts := ckOpts(state)
	r, err := OpenReader(dir, opts)
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	r.checkpointHook = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}

	growLedger(t, dir, 1, 6)
	advDone := make(chan error, 1)
	go func() {
		_, err := r.Advance()
		advDone <- err
	}()

	// Advance must return immediately without waiting for the background checkpoint.
	select {
	case err := <-advDone:
		if err != nil {
			close(release)
			t.Fatalf("Advance failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("Advance blocked on background checkpoint save")
	}

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("background checkpoint worker never started")
	}

	// Concurrent reads and Hydrate must not block while checkpoint is saving.
	readDone := make(chan error, 1)
	go func() {
		snap := r.Snapshot()
		if len(snap.Records) != 12 {
			readDone <- fmt.Errorf("got %d records, want 12", len(snap.Records))
			return
		}
		k := snap.Records[0].Key
		if _, err := r.Body(k); err != nil {
			readDone <- err
			return
		}
		if err := r.Hydrate(snap.Records, func(rec Record) bool { return rec.Key == k }); err != nil {
			readDone <- err
			return
		}
		if _, ok := r.BodyFP(k); !ok {
			readDone <- fmt.Errorf("BodyFP(%s) missing", k)
			return
		}
		readDone <- nil
	}()
	select {
	case err := <-readDone:
		if err != nil {
			close(release)
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("reads blocked during background checkpoint save")
	}

	// Close must wait for the in-flight background checkpoint worker to finish.
	closeDone := make(chan error, 1)
	go func() { closeDone <- r.Close() }()
	select {
	case err := <-closeDone:
		t.Fatalf("Close returned (%v) while background checkpoint was still running", err)
	case <-time.After(30 * time.Millisecond):
	}

	// New operations after Close began must fail with ErrClosed.
	if _, err := r.Body("gh:acme:0-0"); !errors.Is(err, ErrClosed) {
		close(release)
		<-closeDone
		t.Fatalf("Body after Close: %v, want ErrClosed", err)
	}

	close(release)
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not complete after checkpoint worker finished")
	}

	// A fresh OpenReader must load the checkpoint saved by the background worker.
	r2, err := OpenReader(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	if info := r2.Info(); info.Checkpoint != "loaded" || info.Folded != 0 {
		t.Fatalf("reopened after background checkpoint: %+v", info)
	}
	sameView(t, "reopened after background checkpoint", viewOf(t, r2), freshView(t, dir))
}

// TestReaderCloseDrainsActiveHydrate proves that Close waits for active
// lock-free readers holding a refFile reference before closing the underlying
// file descriptor.
func TestReaderCloseDrainsActiveHydrate(t *testing.T) {
	dir := t.TempDir()
	growLedger(t, dir, 0, 3)
	r, err := OpenReader(dir, ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}

	snap := r.Snapshot()
	entered := make(chan struct{})
	release := make(chan struct{})
	hydDone := make(chan error, 1)
	go func() {
		hydDone <- r.Hydrate(snap.Records, func(rec Record) bool {
			if rec.Key == snap.Records[0].Key {
				close(entered)
				<-release
				return true
			}
			return false
		})
	}()
	<-entered

	closeDone := make(chan error, 1)
	go func() { closeDone <- r.Close() }()

	select {
	case err := <-closeDone:
		t.Fatalf("Close returned (%v) while Hydrate was active", err)
	case <-time.After(30 * time.Millisecond):
	}

	close(release)
	if err := <-hydDone; err != nil {
		t.Fatalf("in-flight Hydrate failed during Close: %v", err)
	}
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not finish after Hydrate completed")
	}
}

// TestReaderCowMapStructuralSharing verifies that small copy-on-write edits
// share unmodified shards by pointer and never mutate a previously published
// slot or its Annotations map.
func TestReaderCowMapStructuralSharing(t *testing.T) {
	baseEd := newCowSlotEditor()
	for i := range 2000 {
		k := posting.Key(fmt.Sprintf("gh:acme:%d", i))
		sl := baseEd.slotFor(Event{Key: k, At: t0})
		sl.Annotations["v"] = "old"
	}
	base := baseEd.finish()

	// Edit 3 keys in a derived editor.
	edit := editCowSlots(base)
	for i := range 3 {
		k := posting.Key(fmt.Sprintf("gh:acme:%d", i))
		sl := edit.slotFor(Event{Key: k, At: t0})
		sl.Annotations["v"] = "new"
	}
	next := edit.finish()

	sharedShards := 0
	for i := range cowShards {
		if base.shards[i] != nil && reflect.ValueOf(base.shards[i]).Pointer() == reflect.ValueOf(next.shards[i]).Pointer() {
			sharedShards++
		}
	}
	if sharedShards < cowShards-3 {
		t.Fatalf("only %d/%d shards shared after 3-key edit, want at least %d", sharedShards, cowShards, cowShards-3)
	}

	// Verify base slots and Annotations maps were not mutated.
	for i := range 3 {
		k := posting.Key(fmt.Sprintf("gh:acme:%d", i))
		oldSl, ok := base.get(k)
		if !ok || oldSl.Annotations["v"] != "old" {
			t.Fatalf("base[%s] mutated: %+v", k, oldSl)
		}
		newSl, ok := next.get(k)
		if !ok || newSl.Annotations["v"] != "new" {
			t.Fatalf("next[%s] not updated: %+v", k, newSl)
		}
	}
}

// TestReaderConcurrentRefoldsAndReads stresses concurrent readers with repeated
// file replacements (refolds) and background checkpoint saves under -race.
func TestReaderConcurrentRefoldsAndReads(t *testing.T) {
	state := t.TempDir()
	dir := filepath.Join(state, "ledger")
	growLedger(t, dir, 0, 5)
	r, err := OpenReader(dir, ckOpts(state))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	var stop atomic.Bool
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				snap := r.Snapshot()
				for _, rec := range snap.Records {
					_, _ = r.BodyFP(rec.Key)
					if rec.BodyEvicted {
						if _, err := r.Body(rec.Key); err != nil && !errors.Is(err, ErrBodyUnavailable) {
							t.Errorf("Body(%s): %v", rec.Key, err)
							return
						}
					}
				}
			}
		}()
	}

	for round := 1; round <= 5; round++ {
		other := t.TempDir()
		growLedger(t, other, round, 6)
		if err := atomicfile.Rename(eventsPath(other), eventsPath(dir)); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Advance(); err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	wg.Wait()
	sameView(t, "after concurrent refolds", viewOf(t, r), freshView(t, dir))
}
