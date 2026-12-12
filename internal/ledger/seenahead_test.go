package ledger

import (
	"context"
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

	// Documented limit (newerSighting, replay): replay measures against the
	// clock at Open, so once real time has passed the fast stamp it is no
	// longer future and replay keeps it, a later sighting than the live fold
	// held. Consumers accept it then, since it is not ahead of now.
	later := &testClock{t: ahead.Add(2 * MaxSeenAhead)}
	h := openAt(t, dir, later)
	defer h.Close()
	if got := lastSeen(t, h, key); !got.Equal(ahead) {
		t.Fatalf("replay after the fast stamp passed: LastSeenAt = %v, want %v", got, ahead)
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
		want              bool
	}{
		{"first sighting", time.Time{}, t0, t0, true},
		{"later sighting", t0, t0.Add(time.Minute), t0.Add(time.Minute), true},
		{"older sighting, stored agrees with the clock", t0, t0.Add(-time.Hour), t0, false},
		{"delayed event: older sighting long after the stored one", t0, t0.Add(-2 * time.Hour), t0.Add(30 * 24 * time.Hour), false},
		{"equal sighting", t0, t0, t0, false},
		{"stored exactly at the bound", t0.Add(MaxSeenAhead), t0, t0, false},
		{"stored past the bound", t0.Add(MaxSeenAhead + time.Second), t0, t0, true},
		{"stored 3 days past now", t0.Add(72 * time.Hour), t0.Add(-time.Hour), t0, true},
		{"zero seen never replaces a past stamp", t0, time.Time{}, t0, false},
	} {
		if got := newerSighting(tc.stored, tc.seen, tc.now); got != tc.want {
			t.Errorf("%s: newerSighting = %v, want %v", tc.name, got, tc.want)
		}
	}
}
