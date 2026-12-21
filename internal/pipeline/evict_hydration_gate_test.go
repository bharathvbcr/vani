package pipeline

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// TestApplyExclusionsSkipsHydrationWhenDescriptionsUnused verifies that
// ApplyExclusions performs zero ledger.Get calls on evicted records when
// ExcludeReadsDescriptions returns false or when Exclude is nil.
func TestApplyExclusionsSkipsHydrationWhenDescriptionsUnused(t *testing.T) {
	dir := t.TempDir()
	base := reopenLedger(t, dir, nil)
	intern := ghPost(t, "1", "a long description for an intern role")
	intern.Title = "Software Engineer Intern"
	if _, err := Reconcile(ctx, base, board, []posting.Posting{intern}, t0); err != nil {
		t.Fatal(err)
	}
	titleOnly := DropPolicy{
		Exclude: func(p posting.Posting) (string, bool) {
			if strings.Contains(strings.ToLower(p.Title), "intern") {
				return `title matches "intern"`, true
			}
			return "", false
		},
		ExcludeReadsDescriptions: func() bool { return false },
	}
	if ch, err := ApplyExclusions(ctx, base, t0.Add(time.Hour), titleOnly, nil, nil, nil); err != nil || len(ch.Drop) != 1 {
		t.Fatalf("first pass: %+v %v", ch, err)
	}
	base = reopenLedger(t, dir, base)
	if r := base.All()[0]; !r.BodyEvicted || r.Status != posting.Dropped {
		t.Fatalf("setup: want evicted dropped record, got %+v", r)
	}

	cl := &getCountingLedger{Ledger: base}
	ch, err := ApplyExclusions(ctx, cl, t0.Add(2*time.Hour), titleOnly, nil, nil, nil)
	if err != nil || len(ch.Drop) != 0 || len(ch.Reopen) != 0 || ch.BodyUnavailable != 0 {
		t.Fatalf("title-only pass: %+v %v", ch, err)
	}
	if got := cl.gets.Load(); got != 0 {
		t.Fatalf("ApplyExclusions called Get %d times when ExcludeReadsDescriptions is false, want 0", got)
	}

	// With Exclude == nil and a deferred reopen scope, ApplyExclusions must also
	// perform zero Get calls on evicted records.
	sc := &ReopenScope{
		Watched: func(posting.Key) bool { return true },
		Defer:   func(posting.Key) bool { return true },
		Pending: NewPendingReopens(),
	}
	ch, err = ApplyExclusions(ctx, cl, t0.Add(3*time.Hour), DropPolicy{}, nil, nil, sc)
	if err != nil || len(ch.Reopen) != 1 || ch.Deferred != 1 {
		t.Fatalf("nil-exclude pass: %+v %v", ch, err)
	}
	if got := cl.gets.Load(); got != 0 {
		t.Fatalf("ApplyExclusions called Get %d times when Exclude is nil, want 0", got)
	}
}

// TestApplyExclusionsChecksInMemoryBeforeHydrating verifies that when
// description exclusions are active:
//   - evicted records matched by a non-description rule (e.g. title) do not
//     trigger ledger.Get;
//   - evicted records not matched by any non-description rule still hydrate
//     and report BodyUnavailable if their body cannot be read back.
func TestApplyExclusionsChecksInMemoryBeforeHydrating(t *testing.T) {
	dir := t.TempDir()
	base := reopenLedger(t, dir, nil)
	titleHit := ghPost(t, "1", "we require relocation to Mars")
	titleHit.Title = "Software Engineer Intern"
	descHit := ghPost(t, "2", "we require relocation to Jupiter")
	descHit.Title = "Senior Software Engineer"
	if _, err := Reconcile(ctx, base, board, []posting.Posting{titleHit, descHit}, t0); err != nil {
		t.Fatal(err)
	}
	combined := DropPolicy{
		Exclude: func(p posting.Posting) (string, bool) {
			if strings.Contains(strings.ToLower(p.Title), "intern") {
				return `title matches "intern"`, true
			}
			if strings.Contains(p.Description, "relocation") {
				return "description matches an excluded phrase", true
			}
			return "", false
		},
		ExcludeReadsDescriptions: func() bool { return true },
	}
	if ch, err := ApplyExclusions(ctx, base, t0.Add(time.Hour), combined, nil, nil, nil); err != nil || len(ch.Drop) != 2 {
		t.Fatalf("first pass: %+v %v", ch, err)
	}
	base = reopenLedger(t, dir, base)

	cl := &getCountingLedger{Ledger: base}
	ch, err := ApplyExclusions(ctx, cl, t0.Add(2*time.Hour), combined, nil, nil, nil)
	if err != nil || len(ch.Drop) != 0 || len(ch.Reopen) != 0 || ch.BodyUnavailable != 0 {
		t.Fatalf("second pass: %+v %v", ch, err)
	}
	if got := cl.gets.Load(); got != 1 {
		t.Fatalf("ApplyExclusions called Get %d times, want 1 (only descHit, not titleHit)", got)
	}

	// Corrupt descHit's body on disk: titleHit still skips Get, descHit reports BodyUnavailable.
	path := filepath.Join(dir, "events.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(raw, []byte("Jupiter"), []byte("XXXXXXX"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	cl.gets.Store(0)
	ch, err = ApplyExclusions(ctx, cl, t0.Add(3*time.Hour), combined, nil, nil, nil)
	if err != nil || ch.BodyUnavailable != 1 || len(ch.Reopen) != 0 {
		t.Fatalf("corrupted descHit pass: %+v %v", ch, err)
	}
	if got := cl.gets.Load(); got != 1 {
		t.Fatalf("corrupted pass called Get %d times, want 1", got)
	}
}

// TestReadCacheSeedUsesDescHashWithoutHydration verifies that ReadCache.seed
// performs zero ledger.Get calls on evicted inheritable Dropped records that
// carry ledger.AnnDescHash, and falls back to Get only when DescHashKey is empty.
func TestReadCacheSeedUsesDescHashWithoutHydration(t *testing.T) {
	dir := t.TempDir()
	base := reopenLedger(t, dir, nil)
	a, b := dupPost(t, "1", "Remote", longDesc), dupPost(t, "2", "Remote", longDesc)
	reconcileFunnel(t, base, a, b)
	tr := &seqTriager{answers: []decide.Answer{okAns("onsite", 0.95)}}
	if err := newRunner(base, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, a.Key); err != nil {
		t.Fatal(err)
	}
	base = reopenLedger(t, dir, base)

	// Direct seed must perform zero Get calls on evicted records with DescHashKey.
	cl := &getCountingLedger{Ledger: base}
	c := NewReadCache()
	c.seed(cl, "m1")
	if got := cl.gets.Load(); got != 0 {
		t.Fatalf("ReadCache.seed called Get %d times on evicted record with DescHashKey, want 0", got)
	}
	// Advancing b with a fresh cache also inherits a's reading without hydrating a
	// (only b itself is fetched via Get by Runner.Advance).
	cl2 := &getCountingLedger{Ledger: base}
	if err := newRunner(cl2, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, b.Key); err != nil {
		t.Fatal(err)
	}
	if got := cl2.gets.Load(); got != 1 {
		t.Fatalf("Advance(b) called Get %d times, want 1 (only b itself, not evicted a)", got)
	}
	if got := rec(t, base, b.Key); tr.calls != 1 || got.Annotations[AnnTriageInheritedFrom] != string(a.Key) {
		t.Fatalf("calls %d, ann %v: dropped reading was not inherited", tr.calls, got.Annotations)
	}

	// Clearing DescHashKey forces a fallback Get on a fresh cache.
	if err := base.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: a.Key, Status: posting.Dropped,
		Annotations: map[string]string{DescHashKey: ""}, Reason: "clear desc hash",
	}); err != nil {
		t.Fatal(err)
	}
	base = reopenLedger(t, dir, base)
	cl = &getCountingLedger{Ledger: base}
	c2 := NewReadCache()
	c2.seed(cl, "m1")
	if got := cl.gets.Load(); got != 1 {
		t.Fatalf("ReadCache.seed called Get %d times for record missing DescHashKey, want 1", got)
	}
	if e, ok := c2.entries[readKey(a, "m1")]; !ok || e.from != a.Key {
		t.Fatalf("fallback seed did not populate key for a: %+v", e)
	}
}

type blockingGetLedger struct {
	ledger.Ledger
	entered chan struct{}
	release chan struct{}
}

func (b *blockingGetLedger) Get(k posting.Key) (ledger.Record, bool) {
	select {
	case b.entered <- struct{}{}:
	default:
	}
	<-b.release
	return b.Ledger.Get(k)
}

// TestReadCacheLookupDoesNotHoldMutexDuringDiskHydration verifies that
// ReadCache.lookup does not hold c.mu while fallback ledger.Full hydration is
// reading from disk.
func TestReadCacheLookupDoesNotHoldMutexDuringDiskHydration(t *testing.T) {
	dir := t.TempDir()
	base := reopenLedger(t, dir, nil)
	a := dupPost(t, "1", "Remote", longDesc)
	reconcileFunnel(t, base, a)
	tr := &seqTriager{answers: []decide.Answer{okAns("onsite", 0.95)}}
	if err := newRunner(base, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, a.Key); err != nil {
		t.Fatal(err)
	}
	// Clear DescHashKey so seed must fall back to ledger.Full -> Get.
	if err := base.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: a.Key, Status: posting.Dropped,
		Annotations: map[string]string{DescHashKey: ""}, Reason: "clear desc hash",
	}); err != nil {
		t.Fatal(err)
	}
	base = reopenLedger(t, dir, base)

	bl := &blockingGetLedger{
		Ledger:  base,
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	c := NewReadCache()
	done := make(chan error, 1)
	go func() {
		_, _, _, _, err := c.lookup(context.Background(), bl, "gh:acme:other", readKey(a, "m1"), "m1", escalateCachePolicy{})
		done <- err
	}()

	select {
	case <-bl.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fallback Get to start")
	}

	// While Get is blocked in fallback seeding, c.mu must NOT be held.
	if !c.mu.TryLock() {
		close(bl.release)
		t.Fatal("ReadCache.mu is held while fallback ledger.Full hydration is reading from disk")
	}
	c.mu.Unlock()

	close(bl.release)
	if err := <-done; err != nil {
		t.Fatalf("lookup returned error: %v", err)
	}
}
