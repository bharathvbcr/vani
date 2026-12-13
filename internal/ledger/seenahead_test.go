package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// testClock is a settable File clock: the real current time a test pretends.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func openAt(t *testing.T, dir string, c *testClock) *File {
	t.Helper()
	f, err := openClock(dir, c.now)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return f
}

func lastSeen(t *testing.T, f *File, key posting.Key) time.Time {
	t.Helper()
	r, ok := f.Get(key)
	if !ok {
		t.Fatalf("missing record %s", key)
	}
	return r.LastSeenAt
}

// A sighting recorded while the clock ran 3 days fast must not pin LastSeenAt
// in the future once the clock is corrected: the next sighting replaces it,
// live and after replay. An ordinary out-of-order older sighting still leaves
// LastSeenAt where it is.
func TestFutureSightingIsRepairedByACorrectedSighting(t *testing.T) {
	const key = "pg:ext-scrape:ahead"
	ctx := context.Background()
	dir := t.TempDir()
	clock := &testClock{t: t0}
	f := openAt(t, dir, clock)
	p := posting.Posting{Key: key, Title: "Staff Engineer"}

	first := ev(key, posting.Live, t0)
	first.SeenAt, first.Posting = t0, &p
	if err := f.Append(ctx, first); err != nil {
		t.Fatal(err)
	}
	// One run with the clock 3 days fast; the real time is t0+1h.
	clock.set(t0.Add(time.Hour))
	ahead := t0.Add(time.Hour + 3*24*time.Hour)
	fast := ev(key, posting.Live, ahead)
	fast.SeenAt = ahead
	if err := f.Append(ctx, fast); err != nil {
		t.Fatal(err)
	}
	if got := lastSeen(t, f, key); !got.Equal(ahead) {
		t.Fatalf("after the fast run: LastSeenAt = %v, want %v", got, ahead)
	}
	// The clock is corrected; the next real sighting repairs the stamp.
	fixed := t0.Add(24 * time.Hour)
	clock.set(fixed)
	again := ev(key, posting.Live, fixed)
	again.SeenAt = fixed
	if err := f.Append(ctx, again); err != nil {
		t.Fatal(err)
	}
	check := func(when string, f *File) {
		t.Helper()
		if got := lastSeen(t, f, key); !got.Equal(fixed) {
			t.Fatalf("%s: LastSeenAt = %v, want the corrected sighting %v (not the fast clock's %v)", when, got, fixed, ahead)
		}
	}
	check("live", f)

	// Within the bound, an older sighting is out of order and ignored.
	clock.set(fixed.Add(30 * time.Minute))
	old := ev(key, posting.Live, fixed.Add(30*time.Minute))
	old.SeenAt = t0
	if err := f.Append(ctx, old); err != nil {
		t.Fatal(err)
	}
	check("after an older sighting", f)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	// Replayed while the fast stamp is still in the future, the file folds to
	// what the live appends held.
	g := openAt(t, dir, clock)
	check("replay", g)
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}

	// Persisted ClockCorrected keeps the repaired LastSeenAt even after real
	// time passes the fast stamp, so full replays, ReadSnapshot, and
	// checkpoints always agree.
	later := &testClock{t: ahead.Add(2 * MaxSeenAhead)}
	h := openAt(t, dir, later)
	defer h.Close()
	check("replay after the fast stamp passed", h)

	ckPath := filepath.Join(t.TempDir(), "ledger.ckpt")
	rd, err := OpenReader(dir, ReaderOptions{Checkpoint: ckPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := rd.SaveCheckpoint(); err != nil {
		t.Fatal(err)
	}
	if err := rd.Close(); err != nil {
		t.Fatal(err)
	}
	rd2, err := OpenReader(dir, ReaderOptions{Checkpoint: ckPath})
	if err != nil {
		t.Fatal(err)
	}
	defer rd2.Close()
	if rd2.Info().Checkpoint != "loaded" {
		t.Fatalf("checkpoint = %q, want loaded", rd2.Info().Checkpoint)
	}
	snap, err := ReadSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, recs := range map[string][]Record{
		"checkpoint":   rd2.Snapshot().Records,
		"ReadSnapshot": snap.Records,
	} {
		if len(recs) != 1 || !recs[0].LastSeenAt.Equal(fixed) {
			t.Fatalf("%s: got %+v, want LastSeenAt=%v", name, recs, fixed)
		}
	}
}

// A sighting at 14:00 followed by an event that reports a 12:00 sighting (a
// delayed event, written later by a clock that is right) keeps 14:00, through
// every way a sighting is recorded, live and after replay (review on #383,
// finding 2: the event's own time is no evidence of a fast clock).
func TestDelayedSightingDoesNotRollBack(t *testing.T) {
	ctx := context.Background()
	day := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	at14, at12 := day.Add(14*time.Hour), day.Add(12*time.Hour)
	now := at14.Add(5 * time.Minute)
	stamp := at12.Format(time.RFC3339Nano)

	seen := func(key string, at, seen time.Time) Event {
		e := ev(key, posting.Live, at)
		e.SeenAt = seen
		return e
	}
	sighting14 := func(key string) Event {
		e := seen(key, at14, at14)
		p := posting.Posting{Key: posting.Key(key), Title: "Platform Engineer"}
		e.Posting = &p
		return e
	}
	legacy := func(key string) Event { // no SeenAt: Posting on a live event
		e := ev(key, posting.Live, at12)
		p := posting.Posting{Key: posting.Key(key), Title: "Platform Engineer"}
		e.Posting = &p
		return e
	}
	annotated := func(key string) Event { // the legacy scrape_seen_at annotation
		e := ev(key, posting.Live, at12)
		e.Annotations = map[string]string{AnnScrapeSeenAt: stamp}
		return e
	}
	cases := []struct {
		key     string
		delayed Event
		batch   bool
	}{
		{"gh:delay:batch", seen("gh:delay:batch", at12, at12), true},
		{"gh:delay:append", seen("gh:delay:append", at12, at12), false},
		{"gh:delay:late-written", seen("gh:delay:late-written", now, at12), false},
		{"gh:delay:days", seen("gh:delay:days", at12.Add(-72*time.Hour), at12.Add(-72*time.Hour)), false},
		{"gh:delay:legacy", legacy("gh:delay:legacy"), false},
		{"gh:delay:annotation", annotated("gh:delay:annotation"), false},
	}
	dir := t.TempDir()
	clock := &testClock{t: now}
	f := openAt(t, dir, clock)
	for _, tc := range cases {
		var err error
		if tc.batch {
			err = f.AppendBatch(ctx, []Event{sighting14(tc.key), tc.delayed})
		} else if err = f.Append(ctx, sighting14(tc.key)); err == nil {
			err = f.Append(ctx, tc.delayed)
		}
		if err != nil {
			t.Fatalf("%s: %v", tc.key, err)
		}
	}
	check := func(when string, f *File) {
		t.Helper()
		for _, tc := range cases {
			if got := lastSeen(t, f, posting.Key(tc.key)); !got.Equal(at14) {
				t.Errorf("%s, %s: LastSeenAt = %v, want 14:00 (%v)", when, tc.key, got, at14)
			}
		}
	}
	check("live", f)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	// Replay at the same time, at a much later time, and with the real
	// clock (ReadSnapshot, OpenReader) folds the same.
	for _, c := range []*testClock{{t: now}, {t: now.Add(400 * 24 * time.Hour)}} {
		g := openAt(t, dir, c)
		check("replay at "+c.t.Format(time.RFC3339), g)
		if err := g.Close(); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := ReadSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	rd, err := OpenReader(dir, ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	fromReader := map[posting.Key]time.Time{}
	for _, r := range rd.Snapshot().Records {
		fromReader[r.Key] = r.LastSeenAt
	}
	fromSnap := map[posting.Key]time.Time{}
	for _, r := range snap.Records {
		fromSnap[r.Key] = r.LastSeenAt
	}
	for _, tc := range cases {
		k := posting.Key(tc.key)
		if !fromSnap[k].Equal(at14) || !fromReader[k].Equal(at14) {
			t.Errorf("%s: ReadSnapshot %v, Reader %v; want 14:00 (%v)", tc.key, fromSnap[k], fromReader[k], at14)
		}
	}
}

func TestNewerSighting(t *testing.T) {
	for _, tc := range []struct {
		name              string
		stored, seen, now time.Time
		corrected         bool
		want              bool
	}{
		{"first sighting", time.Time{}, t0, t0, false, true},
		{"later sighting", t0, t0.Add(time.Minute), t0.Add(time.Minute), false, true},
		{"older sighting, stored agrees with the clock", t0, t0.Add(-time.Hour), t0, false, false},
		{"delayed event: older sighting long after the stored one", t0, t0.Add(-2 * time.Hour), t0.Add(30 * 24 * time.Hour), false, false},
		{"equal sighting", t0, t0, t0, false, false},
		{"stored exactly at the bound", t0.Add(MaxSeenAhead), t0, t0, false, false},
		{"stored past the bound", t0.Add(MaxSeenAhead + time.Second), t0, t0, false, true},
		{"stored 3 days past now", t0.Add(72 * time.Hour), t0.Add(-time.Hour), t0, false, true},
		{"zero seen never replaces a past stamp", t0, time.Time{}, t0, false, false},
		{"persisted clock correction repairs stored even after real time passes it", t0.Add(72 * time.Hour), t0.Add(24 * time.Hour), t0.Add(100 * time.Hour), true, true},
		{"zero seen never replaces even when corrected", t0.Add(72 * time.Hour), time.Time{}, t0, true, false},
	} {
		if got := newerSighting(tc.stored, tc.seen, tc.now, tc.corrected); got != tc.want {
			t.Errorf("%s: newerSighting = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A fast first event sets both FirstSeen and LastSeenAt in the future. Once
// the clock is corrected, subsequent appends repair both timestamps live, on
// immediate and late replays, and across checkpoints.
func TestFastFirstEventRepairsFirstSeenAndLastSeenAt(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ahead := t0.Add(72 * time.Hour)
	fixed := t0.Add(24 * time.Hour)
	sightingAfter := fixed.Add(10 * time.Minute)
	clock := &testClock{t: t0}
	f := openAt(t, dir, clock)

	const kDirect = posting.Key("pg:ext-scrape:fast-first")
	const kSplit = posting.Key("pg:ext-scrape:fast-first-split")

	// Key 1: fast first event repaired by a sighting.
	p1 := posting.Posting{Key: kDirect, Title: "Staff Engineer"}
	e1 := ev(string(kDirect), posting.Live, ahead)
	e1.SeenAt, e1.Posting = ahead, &p1
	if err := f.Append(ctx, e1); err != nil {
		t.Fatal(err)
	}

	// Key 2: fast first event followed by a non-sighting event (repairs
	// FirstSeen), then a sighting event (repairs LastSeenAt).
	p2 := posting.Posting{Key: kSplit, Title: "Principal Engineer"}
	e2 := ev(string(kSplit), posting.Live, ahead)
	e2.SeenAt, e2.Posting = ahead, &p2
	if err := f.Append(ctx, e2); err != nil {
		t.Fatal(err)
	}

	// Clock is corrected to real time.
	clock.set(fixed)
	rep1 := ev(string(kDirect), posting.Live, fixed)
	rep1.SeenAt = fixed
	if err := f.Append(ctx, rep1); err != nil {
		t.Fatal(err)
	}

	// Non-sighting event for kSplit does not lower FirstSeen (protecting
	// liveness.go's lower bound against set-back miss events).
	nonSight := ev(string(kSplit), posting.Triaged, fixed)
	if err := f.Append(ctx, nonSight); err != nil {
		t.Fatal(err)
	}
	rSplitMid, ok := f.Get(kSplit)
	if !ok {
		t.Fatalf("missing %s", kSplit)
	}
	if !rSplitMid.FirstSeen.Equal(ahead) || !rSplitMid.LastSeenAt.Equal(ahead) {
		t.Fatalf("kSplit after non-sighting: FirstSeen=%v LastSeenAt=%v, want %v / %v",
			rSplitMid.FirstSeen, rSplitMid.LastSeenAt, ahead, ahead)
	}

	// Subsequent sighting for kSplit repairs both FirstSeen and LastSeenAt.
	clock.set(sightingAfter)
	rep2 := ev(string(kSplit), posting.Live, sightingAfter)
	rep2.SeenAt = sightingAfter
	if err := f.Append(ctx, rep2); err != nil {
		t.Fatal(err)
	}

	checkFile := func(when string, lf *File) {
		t.Helper()
		r1, ok := lf.Get(kDirect)
		if !ok || !r1.FirstSeen.Equal(fixed) || !r1.LastSeenAt.Equal(fixed) {
			t.Fatalf("%s %s: FirstSeen=%v LastSeenAt=%v, want %v / %v", when, kDirect, r1.FirstSeen, r1.LastSeenAt, fixed, fixed)
		}
		r2, ok := lf.Get(kSplit)
		if !ok || !r2.FirstSeen.Equal(sightingAfter) || !r2.LastSeenAt.Equal(sightingAfter) {
			t.Fatalf("%s %s: FirstSeen=%v LastSeenAt=%v, want %v / %v", when, kSplit, r2.FirstSeen, r2.LastSeenAt, sightingAfter, sightingAfter)
		}
	}
	checkFile("live", f)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Immediate replay and late replay (well after ahead has passed) both match.
	for name, c := range map[string]*testClock{
		"immediate replay": {t: sightingAfter},
		"late replay":      {t: ahead.Add(10 * 24 * time.Hour)},
	} {
		g := openAt(t, dir, c)
		checkFile(name, g)
		if err := g.Close(); err != nil {
			t.Fatal(err)
		}
	}

	// Checkpoint matches full replay.
	ckPath := filepath.Join(t.TempDir(), "ledger.ckpt")
	rd, err := OpenReader(dir, ReaderOptions{Checkpoint: ckPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := rd.SaveCheckpoint(); err != nil {
		t.Fatal(err)
	}
	if err := rd.Close(); err != nil {
		t.Fatal(err)
	}
	rd2, err := OpenReader(dir, ReaderOptions{Checkpoint: ckPath})
	if err != nil {
		t.Fatal(err)
	}
	defer rd2.Close()
	if rd2.Info().Checkpoint != "loaded" {
		t.Fatalf("checkpoint = %q, want loaded", rd2.Info().Checkpoint)
	}
	byKey := map[posting.Key]Record{}
	for _, r := range rd2.Snapshot().Records {
		byKey[r.Key] = r
	}
	if r := byKey[kDirect]; !r.FirstSeen.Equal(fixed) || !r.LastSeenAt.Equal(fixed) {
		t.Fatalf("checkpoint %s: FirstSeen=%v LastSeenAt=%v, want %v / %v", kDirect, r.FirstSeen, r.LastSeenAt, fixed, fixed)
	}
	if r := byKey[kSplit]; !r.FirstSeen.Equal(sightingAfter) || !r.LastSeenAt.Equal(sightingAfter) {
		t.Fatalf("checkpoint %s: FirstSeen=%v LastSeenAt=%v, want %v / %v", kSplit, r.FirstSeen, r.LastSeenAt, sightingAfter, sightingAfter)
	}
}

// A batch holding a fast event, its repair, and a subsequent delayed sighting
// for the same key behaves identically to separate Appends.
func TestAppendBatchClockCorrectionMatchesSeparateAppends(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ahead := t0.Add(72 * time.Hour)
	fixed := t0.Add(24 * time.Hour)
	clock := &testClock{t: fixed}
	f := openAt(t, dir, clock)

	const key = posting.Key("pg:ext-scrape:batch-repair")
	p := posting.Posting{Key: key, Title: "Backend Engineer"}
	fast := ev(string(key), posting.Live, ahead)
	fast.SeenAt, fast.Posting = ahead, &p
	repair := ev(string(key), posting.Live, fixed)
	repair.SeenAt = fixed
	delayed := ev(string(key), posting.Live, fixed.Add(5*time.Minute))
	delayed.SeenAt = t0

	if err := f.AppendBatch(ctx, []Event{fast, repair, delayed}); err != nil {
		t.Fatal(err)
	}
	check := func(when string, lf *File) {
		t.Helper()
		r, ok := lf.Get(key)
		if !ok {
			t.Fatalf("%s: missing %s", when, key)
		}
		if !r.FirstSeen.Equal(fixed) || !r.LastSeenAt.Equal(fixed) {
			t.Fatalf("%s: FirstSeen=%v LastSeenAt=%v, want %v / %v", when, r.FirstSeen, r.LastSeenAt, fixed, fixed)
		}
	}
	check("live", f)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	g := openAt(t, dir, &testClock{t: ahead.Add(5 * 24 * time.Hour)})
	defer g.Close()
	check("late replay", g)
}

// Re-marshaling with ClockCorrected=true must still enforce MaxLineBytes and
// MaxBatchBytes before writing anything to disk.
func TestClockCorrectedRemarshalEnforcesSizeLimits(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ahead := t0.Add(72 * time.Hour)
	fixed := t0.Add(24 * time.Hour)
	clock := &testClock{t: fixed}
	f := openAt(t, dir, clock)
	defer f.Close()

	const key = posting.Key("pg:ext-scrape:oversize-repair")
	fast := ev(string(key), posting.Live, ahead)
	fast.SeenAt = ahead
	if err := f.Append(ctx, fast); err != nil {
		t.Fatal(err)
	}

	// Build an event whose serialized line + '\n' is within MaxLineBytes
	// without ClockCorrected, but exceeds MaxLineBytes once
	// ,"clock_corrected":true (23 bytes) is added.
	probe := ev(string(key), posting.Live, fixed)
	probe.SeenAt = fixed
	base, err := json.Marshal(probe)
	if err != nil {
		t.Fatal(err)
	}
	// Reserve space for `,"reason":"..."` plus '\n', leaving < 23 bytes of headroom.
	padLen := MaxLineBytes - (len(base) + len(`,"reason":""`) + 1) - 5
	oversized := ev(string(key), posting.Live, fixed)
	oversized.SeenAt = fixed
	oversized.Reason = strings.Repeat("a", padLen)
	raw, err := json.Marshal(oversized)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw)+1 > MaxLineBytes {
		t.Fatalf("setup: expected pre-correction line <= MaxLineBytes, got %d", len(raw)+1)
	}

	if err := f.Append(ctx, oversized); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("Append: got %v, want ErrLineTooLong", err)
	}
	if err := f.AppendBatch(ctx, []Event{oversized}); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("AppendBatch: got %v, want ErrLineTooLong", err)
	}

	// Build a batch whose total size is within MaxBatchBytes before
	// ClockCorrected is stamped, but exceeds MaxBatchBytes after re-marshaling
	// (while each individual line stays well under MaxLineBytes).
	filler := ev("pg:ext-scrape:filler", posting.Live, fixed)
	filler.SeenAt = fixed
	fillerBase, err := json.Marshal(filler)
	if err != nil {
		t.Fatal(err)
	}
	const targetFillerLen = MaxLineBytes - 1024
	fillerPad := targetFillerLen - (len(fillerBase) + len(`,"reason":""`) + 1)
	filler.Reason = strings.Repeat("b", fillerPad)
	fillerRaw, err := json.Marshal(filler)
	if err != nil {
		t.Fatal(err)
	}
	fillerLen := len(fillerRaw) + 1
	nFillers := MaxBatchBytes / fillerLen
	rem := MaxBatchBytes - nFillers*fillerLen
	batchRepair := ev(string(key), posting.Live, fixed)
	batchRepair.SeenAt = fixed
	batchRepair.Reason = strings.Repeat("c", rem-(len(base)+len(`,"reason":""`)+1)-5)
	batchRepairRaw, err := json.Marshal(batchRepair)
	if err != nil {
		t.Fatal(err)
	}
	if len(batchRepairRaw)+1+len(`,"clock_corrected":true`) > MaxLineBytes {
		t.Fatalf("setup: expected batchRepair line to stay under MaxLineBytes")
	}
	if nFillers*fillerLen+len(batchRepairRaw)+1 > MaxBatchBytes {
		t.Fatalf("setup: expected pre-correction batch <= MaxBatchBytes")
	}
	batch := make([]Event, 0, nFillers+1)
	for range nFillers {
		batch = append(batch, filler)
	}
	batch = append(batch, batchRepair)
	if err := f.AppendBatch(ctx, batch); !errors.Is(err, ErrBatchTooLarge) {
		t.Fatalf("AppendBatch oversized batch: got %v, want ErrBatchTooLarge", err)
	}

	// Stored record must remain untouched because nothing was written.
	r, ok := f.Get(key)
	if !ok || !r.FirstSeen.Equal(ahead) || !r.LastSeenAt.Equal(ahead) {
		t.Fatalf("record mutated on failed oversized append: %+v", r)
	}
}
