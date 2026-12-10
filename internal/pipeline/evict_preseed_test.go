package pipeline

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// evictCountingLedger wraps *ledger.File and counts All, Get, and HydrateBatch
// calls so tests can assert zero disk re-hydration and zero redundant All() clones.
type evictCountingLedger struct {
	*ledger.File
	allCalls     atomic.Int64
	getCalls     atomic.Int64
	hydrateCalls atomic.Int64
	hydrateKeys  atomic.Int64
}

func (c *evictCountingLedger) All() []ledger.Record {
	c.allCalls.Add(1)
	return c.File.All()
}

func (c *evictCountingLedger) Get(k posting.Key) (ledger.Record, bool) {
	c.getCalls.Add(1)
	return c.File.Get(k)
}

func (c *evictCountingLedger) HydrateBatch(keys []posting.Key) map[posting.Key]ledger.Record {
	c.hydrateCalls.Add(1)
	c.hydrateKeys.Add(int64(len(keys)))
	return c.File.HydrateBatch(keys)
}

func (c *evictCountingLedger) reset() {
	c.allCalls.Store(0)
	c.getCalls.Store(0)
	c.hydrateCalls.Store(0)
	c.hydrateKeys.Store(0)
}

// Regression test: ApplyExclusions performs zero disk reads (zero Get and zero
// HydrateBatch calls) when Exclude does not read descriptions.
func TestApplyExclusionsZeroDiskReadsWithoutDescriptionExclusions(t *testing.T) {
	dir := t.TempDir()
	l := reopenLedger(t, dir, nil)
	var ps []posting.Posting
	for i := range 25 {
		p := ghPost(t, fmt.Sprint(i), "long description about systems engineering")
		if i < 20 {
			p.Title = "Software Engineer Intern"
		} else {
			p.Title = "Software Engineer"
		}
		ps = append(ps, p)
	}
	if _, err := Reconcile(ctx, l, board, ps, t0); err != nil {
		t.Fatal(err)
	}
	pTitle := DropPolicy{Exclude: config.Exclude{Titles: []string{"intern"}}}
	if ch, err := ApplyExclusions(ctx, l, t0.Add(time.Hour), pTitle, nil, nil, nil); err != nil || len(ch.Drop) != 20 {
		t.Fatalf("first pass: %+v %v", ch, err)
	}
	l = reopenLedger(t, dir, l)
	cl := &evictCountingLedger{File: l}

	// Second pass with same title exclusion: zero Get, zero HydrateBatch.
	ch, err := ApplyExclusions(ctx, cl, t0.Add(2*time.Hour), pTitle, nil, nil, nil)
	if err != nil || len(ch.Drop) != 0 || len(ch.Reopen) != 0 {
		t.Fatalf("second pass: %+v %v", ch, err)
	}
	if cl.getCalls.Load() != 0 || cl.hydrateCalls.Load() != 0 {
		t.Fatalf("non-description exclusion hydrated from disk: gets=%d hydrateBatches=%d", cl.getCalls.Load(), cl.hydrateCalls.Load())
	}

	// Nil exclusion policy: zero Get, zero HydrateBatch, defers reopen under ReopenScope.
	cl.reset()
	sc := deferScope(NewPendingReopens())
	ch, err = ApplyExclusions(ctx, cl, t0.Add(3*time.Hour), DropPolicy{}, nil, nil, &sc)
	if err != nil || ch.Deferred != 20 {
		t.Fatalf("nil exclusion pass: %+v %v", ch, err)
	}
	if cl.getCalls.Load() != 0 || cl.hydrateCalls.Load() != 0 {
		t.Fatalf("nil exclusion hydrated from disk: gets=%d hydrateBatches=%d", cl.getCalls.Load(), cl.hydrateCalls.Load())
	}
}

// Regression test: ApplyExclusions uses a single HydrateBatch call (zero Get)
// when Exclude.ReadsDescriptions() is true.
func TestApplyExclusionsUsesSingleBatchHydrationForDescriptionExclusions(t *testing.T) {
	dir := t.TempDir()
	l := reopenLedger(t, dir, nil)
	var ps []posting.Posting
	for i := range 15 {
		desc := "build backend services"
		if i < 10 {
			desc = "requires security clearance in orbit"
		}
		ps = append(ps, ghPost(t, fmt.Sprint(i), desc))
	}
	if _, err := Reconcile(ctx, l, board, ps, t0); err != nil {
		t.Fatal(err)
	}
	pDesc := DropPolicy{Exclude: config.Exclude{Descriptions: []string{"security clearance"}}}
	if ch, err := ApplyExclusions(ctx, l, t0.Add(time.Hour), pDesc, nil, nil, nil); err != nil || len(ch.Drop) != 10 {
		t.Fatalf("first pass: %+v %v", ch, err)
	}
	l = reopenLedger(t, dir, l)
	cl := &evictCountingLedger{File: l}

	ch, err := ApplyExclusions(ctx, cl, t0.Add(2*time.Hour), pDesc, nil, nil, nil)
	if err != nil || len(ch.Drop) != 0 || len(ch.Reopen) != 0 {
		t.Fatalf("second pass: %+v %v", ch, err)
	}
	if cl.getCalls.Load() != 0 {
		t.Fatalf("expected zero per-record Get calls, got %d", cl.getCalls.Load())
	}
	if cl.hydrateCalls.Load() != 1 || cl.hydrateKeys.Load() != 10 {
		t.Fatalf("expected 1 HydrateBatch of 10 keys, got calls=%d keys=%d", cl.hydrateCalls.Load(), cl.hydrateKeys.Load())
	}
}

// Regression test: pre-seeded ReadCache seeds evicted records accurately even
// without AnnDescHash annotations, with zero disk reads and zero l.All() calls
// during concurrent triage startup.
func TestReadCachePreSeedZeroDiskReadsWithoutAnnDescHash(t *testing.T) {
	dir := t.TempDir()
	l := reopenLedger(t, dir, nil)
	seedPost := dupPost(t, "1", "Remote", longDesc)
	reconcileFunnel(t, l, seedPost)
	tr := &seqTriager{answers: []decide.Answer{okAns("onsite", 0.95)}}
	if err := newRunner(l, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, seedPost.Key); err != nil {
		t.Fatal(err)
	}
	// Clear AnnDescHash on the dropped record to prove ReadCache uses the
	// ledger-owned Record.DescriptionHash rather than pipeline annotations.
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: seedPost.Key, Status: posting.Dropped,
		Annotations: map[string]string{DescHashKey: ""}, Reason: "clear desc hash annotation",
	}); err != nil {
		t.Fatal(err)
	}

	// Add 8 identical Live postings to advance concurrently.
	var liveKeys []posting.Key
	var livePosts []posting.Posting
	for i := range 8 {
		p := dupPost(t, fmt.Sprintf("live-%d", i), "Remote", longDesc)
		livePosts = append(livePosts, p)
		liveKeys = append(liveKeys, p.Key)
	}
	reconcileFunnel(t, l, livePosts...)

	l = reopenLedger(t, dir, l)
	recs := l.All()
	// Verify seedPost is evicted, has no AnnDescHash, and has ledger DescriptionHash.
	foundSeed := false
	for _, r := range recs {
		if r.Key == seedPost.Key {
			foundSeed = true
			if !r.BodyEvicted || r.Annotations[DescHashKey] != "" || r.DescriptionHash == "" {
				t.Fatalf("setup: seedPost = %+v", r)
			}
		}
	}
	if !foundSeed {
		t.Fatal("setup: seedPost missing")
	}

	cache := NewReadCache()
	cache.Seed(recs, "m1")

	cl := &evictCountingLedger{File: l}
	tr2 := &seqTriager{} // must not be called at all
	r := newRunner(cl, tr2, Funnel{Cache: cache, ModelID: "m1"})

	var wg sync.WaitGroup
	errs := make(chan error, len(liveKeys))
	for _, k := range liveKeys {
		wg.Add(1)
		go func(key posting.Key) {
			defer wg.Done()
			if err := r.Advance(ctx, key); err != nil {
				errs <- err
			}
		}(k)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if tr2.calls != 0 {
		t.Fatalf("triager called %d times, want 0 (all inherited from pre-seeded ReadCache)", tr2.calls)
	}
	if cl.allCalls.Load() != 0 {
		t.Fatalf("l.All() called %d times during Advance, want 0 (already pre-seeded)", cl.allCalls.Load())
	}
	if cl.hydrateCalls.Load() != 0 {
		t.Fatalf("HydrateBatch called %d times, want 0", cl.hydrateCalls.Load())
	}
	// Each Advance calls l.Get(k) once for its own Live posting; never for seedPost.
	if cl.getCalls.Load() != int64(len(liveKeys)) {
		t.Fatalf("l.Get() called %d times, want %d (live postings only, zero evicted reads)", cl.getCalls.Load(), len(liveKeys))
	}
	for _, k := range liveKeys {
		if got := rec(t, l, k); got.Annotations[AnnTriageInheritedFrom] != string(seedPost.Key) {
			t.Fatalf("%s inherited from %q, want %q", k, got.Annotations[AnnTriageInheritedFrom], seedPost.Key)
		}
	}
}

// Regression test: lazy fallback seeding in lookup uses ledger-owned
// DescriptionHash with zero disk reads and works without AnnDescHash.
func TestReadCacheLazyFallbackZeroDiskReads(t *testing.T) {
	dir := t.TempDir()
	l := reopenLedger(t, dir, nil)
	a, b := dupPost(t, "1", "Remote", longDesc), dupPost(t, "2", "Remote", longDesc)
	reconcileFunnel(t, l, a, b)
	tr := &seqTriager{answers: []decide.Answer{okAns("onsite", 0.95)}}
	if err := newRunner(l, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, a.Key); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(2 * time.Minute), Key: a.Key, Status: posting.Dropped,
		Annotations: map[string]string{DescHashKey: ""}, Reason: "clear desc hash",
	}); err != nil {
		t.Fatal(err)
	}
	l = reopenLedger(t, dir, l)
	cl := &evictCountingLedger{File: l}
	if err := newRunner(cl, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, b.Key); err != nil {
		t.Fatal(err)
	}
	if tr.calls != 1 {
		t.Fatalf("triager calls = %d, want 1", tr.calls)
	}
	if cl.allCalls.Load() != 1 {
		t.Fatalf("lazy fallback l.All() calls = %d, want 1", cl.allCalls.Load())
	}
	// Only 1 Get call (for Live b.Key); zero Get calls for evicted a.Key.
	if cl.getCalls.Load() != 1 {
		t.Fatalf("l.Get() calls = %d, want 1 (zero evicted hydration)", cl.getCalls.Load())
	}
}

func setupEvictedExclusionLedger(b *testing.B, nEvicted int, p DropPolicy) *ledger.File {
	b.Helper()
	dir := b.TempDir()
	l, err := ledger.Open(dir)
	if err != nil {
		b.Fatal(err)
	}
	evs := make([]ledger.Event, 0, nEvicted)
	for i := range nEvicted {
		k, err := posting.GreenhouseKey("acme", fmt.Sprint(i))
		if err != nil {
			b.Fatal(err)
		}
		post := posting.Posting{
			Key: k, ATS: posting.Greenhouse, Company: "Acme",
			Title:       "Software Engineer Intern",
			Location:    "Remote",
			URL:         "https://example.test/" + string(k),
			Description: fmt.Sprintf("Role %d requires security clearance and distributed systems experience. %0*d", i, 2000, 0),
			SeenAt:      t0,
		}
		evs = append(evs, ledger.Event{
			V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Dropped,
			Posting: &post,
			Annotations: map[string]string{
				AnnExcluded:            `excluded: title matches "intern"`,
				ledger.AnnTriagePrefix + "backend": "d1-ultra",
				AnnTriageModel:         "m1",
				ledger.AnnTriagePrefix + "remote" + ledger.AnnTriageSuffixReading: "answered",
				ledger.AnnTriagePrefix + "remote":                                 "onsite",
				ledger.AnnTriagePrefix + "remote" + ledger.AnnTriageSuffixP:       "0.95",
			},
			Reason: `excluded: title matches "intern"`,
		})
	}
	for len(evs) > 0 {
		n := min(len(evs), ledger.MaxBatchEvents)
		if err := l.AppendBatch(ctx, evs[:n]); err != nil {
			b.Fatal(err)
		}
		evs = evs[n:]
	}
	l.Close()
	l, err = ledger.Open(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { l.Close() })
	_ = p
	return l
}

func BenchmarkApplyExclusionsNoDesc(b *testing.B) {
	p := DropPolicy{Exclude: config.Exclude{Titles: []string{"intern"}}}
	l := setupEvictedExclusionLedger(b, 2000, p)
	cl := &evictCountingLedger{File: l}
	b.ReportAllocs()
	b.ResetTimer()
	var ops int
	for b.Loop() {
		ops++
		if _, err := ApplyExclusions(ctx, cl, t0.Add(time.Hour), p, nil, nil, nil); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(cl.getCalls.Load())/float64(ops), "gets/op")
	b.ReportMetric(float64(cl.hydrateCalls.Load())/float64(ops), "hydrate-batches/op")
}

func BenchmarkApplyExclusionsWithDesc(b *testing.B) {
	p := DropPolicy{Exclude: config.Exclude{Descriptions: []string{"security clearance"}}}
	l := setupEvictedExclusionLedger(b, 2000, p)
	cl := &evictCountingLedger{File: l}
	b.ReportAllocs()
	b.ResetTimer()
	var ops int
	for b.Loop() {
		ops++
		if _, err := ApplyExclusions(ctx, cl, t0.Add(time.Hour), p, nil, nil, nil); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(cl.getCalls.Load())/float64(ops), "gets/op")
	b.ReportMetric(float64(cl.hydrateCalls.Load())/float64(ops), "hydrate-batches/op")
}

func BenchmarkReadCachePreSeed(b *testing.B) {
	p := DropPolicy{Exclude: config.Exclude{Titles: []string{"intern"}}}
	l := setupEvictedExclusionLedger(b, 2000, p)
	recs := l.All()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		c := NewReadCache()
		c.Seed(recs, "m1")
	}
}
