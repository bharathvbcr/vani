package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"os"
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

	// Because the live repair persisted SeenAtCorrected on the event, full
	// replay after real time passes the fast stamp still keeps fixed (matching
	// live state and checkpoints) and leaves FirstSeen at t0.
	later := &testClock{t: ahead.Add(2 * MaxSeenAhead)}
	h := openAt(t, dir, later)
	defer h.Close()
	check("replay after the fast stamp passed", h)
	r, ok := h.Get(key)
	if !ok {
		t.Fatalf("missing record %s", key)
	}
	if !r.FirstSeen.Equal(t0) {
		t.Fatalf("replay after the fast stamp passed: FirstSeen = %v, want %v", r.FirstSeen, t0)
	}
}

func TestValidateSeenAtCorrectedRequiresSeenAt(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	f, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	bad := ev("pg:ext-scrape:bad-corrected", posting.Live, t0)
	bad.SeenAtCorrected = true
	if err := f.Append(ctx, bad); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("Append(SeenAtCorrected with zero SeenAt) = %v, want ErrInvalidEvent", err)
	}
	if err := f.AppendBatch(ctx, []Event{bad}); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("AppendBatch(SeenAtCorrected with zero SeenAt) = %v, want ErrInvalidEvent", err)
	}

	// A file containing seen_at_corrected without seen_at is corrupt on Open.
	corruptDir := t.TempDir()
	line := `{"v":1,"at":"2026-01-01T00:00:00Z","seen_at_corrected":true,"key":"pg:ext-scrape:bad","status":"live"}` + "\n"
	if err := os.WriteFile(filepath.Join(corruptDir, eventsName), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(corruptDir); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open(corrupt seen_at_corrected) = %v, want ErrCorrupt", err)
	}
}

func TestFastClockInitialFirstSeenRepairedAndPersisted(t *testing.T) {
	const key = "pg:ext-scrape:fast-first"
	ctx := context.Background()
	dir := t.TempDir()
	fixed := t0.Add(24 * time.Hour)
	ahead := fixed.Add(3 * 24 * time.Hour)

	clock := &testClock{t: t0}
	f := openAt(t, dir, clock)
	p := posting.Posting{Key: key, Title: "Staff Engineer"}

	// First sighting recorded with the clock 3 days fast sets both FirstSeen
	// and LastSeenAt in the future.
	first := ev(key, posting.Live, ahead)
	first.SeenAt, first.Posting = ahead, &p
	if err := f.Append(ctx, first); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.Get(key); !r.FirstSeen.Equal(ahead) || !r.LastSeenAt.Equal(ahead) {
		t.Fatalf("after fast initial event: FirstSeen=%v LastSeenAt=%v, want %v", r.FirstSeen, r.LastSeenAt, ahead)
	}

	// Clock is corrected; the next sighting repairs both FirstSeen and LastSeenAt.
	clock.set(fixed)
	repaired := ev(key, posting.Live, fixed)
	repaired.SeenAt = fixed
	if err := f.Append(ctx, repaired); err != nil {
		t.Fatal(err)
	}

	checkRecord := func(when string, r Record) {
		t.Helper()
		if !r.FirstSeen.Equal(fixed) || !r.LastSeenAt.Equal(fixed) {
			t.Fatalf("%s: FirstSeen=%v LastSeenAt=%v, want both %v (not %v)", when, r.FirstSeen, r.LastSeenAt, fixed, ahead)
		}
	}
	r, _ := f.Get(key)
	checkRecord("live", r)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Replay before real time catches up to ahead.
	g := openAt(t, dir, &testClock{t: fixed})
	r, _ = g.Get(key)
	checkRecord("replay before ahead", r)
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}

	// Full replay long after real time passes ahead.
	h := openAt(t, dir, &testClock{t: ahead.Add(30 * 24 * time.Hour)})
	r, _ = h.Get(key)
	checkRecord("replay after ahead", r)
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}

	// ReadSnapshot and OpenReader (with and without checkpoint) agree.
	snap, err := ReadSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Records) != 1 {
		t.Fatalf("ReadSnapshot len = %d, want 1", len(snap.Records))
	}
	checkRecord("ReadSnapshot", snap.Records[0])

	ckPath := filepath.Join(t.TempDir(), "ledger.ckpt")
	rd1, err := OpenReader(dir, ReaderOptions{Checkpoint: ckPath})
	if err != nil {
		t.Fatal(err)
	}
	checkRecord("OpenReader initial", rd1.Snapshot().Records[0])
	if err := rd1.SaveCheckpoint(); err != nil {
		t.Fatal(err)
	}
	if err := rd1.Close(); err != nil {
		t.Fatal(err)
	}

	rd2, err := OpenReader(dir, ReaderOptions{Checkpoint: ckPath})
	if err != nil {
		t.Fatal(err)
	}
	defer rd2.Close()
	if rd2.Info().Checkpoint != "loaded" {
		t.Fatalf("expected checkpoint loaded, got %q", rd2.Info().Checkpoint)
	}
	checkRecord("OpenReader from checkpoint", rd2.Snapshot().Records[0])
}

func TestAppendBatchFastThenCorrectedStampsCorrection(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	fixed := t0.Add(24 * time.Hour)
	ahead := fixed.Add(3 * 24 * time.Hour)

	clock := &testClock{t: t0}
	f := openAt(t, dir, clock)

	const existingKey = posting.Key("pg:ext-scrape:batch-existing")
	const newKey = posting.Key("pg:ext-scrape:batch-new")
	pExisting := posting.Posting{Key: existingKey, Title: "Existing"}
	pNew := posting.Posting{Key: newKey, Title: "New"}

	initEv := ev(string(existingKey), posting.Live, t0)
	initEv.SeenAt, initEv.Posting = t0, &pExisting
	if err := f.Append(ctx, initEv); err != nil {
		t.Fatal(err)
	}

	clock.set(fixed)
	fastNew := ev(string(newKey), posting.Live, ahead)
	fastNew.SeenAt, fastNew.Posting = ahead, &pNew
	fixNew := ev(string(newKey), posting.Live, fixed)
	fixNew.SeenAt = fixed

	fastExisting := ev(string(existingKey), posting.Live, ahead)
	fastExisting.SeenAt = ahead
	fixExisting := ev(string(existingKey), posting.Live, fixed)
	fixExisting.SeenAt = fixed

	if err := f.AppendBatch(ctx, []Event{fastNew, fixNew, fastExisting, fixExisting}); err != nil {
		t.Fatal(err)
	}

	check := func(when string, lf *File) {
		t.Helper()
		rn, ok := lf.Get(newKey)
		if !ok {
			t.Fatalf("%s: missing %s", when, newKey)
		}
		if !rn.FirstSeen.Equal(fixed) || !rn.LastSeenAt.Equal(fixed) {
			t.Fatalf("%s (%s): FirstSeen=%v LastSeenAt=%v, want both %v", when, newKey, rn.FirstSeen, rn.LastSeenAt, fixed)
		}
		re, ok := lf.Get(existingKey)
		if !ok {
			t.Fatalf("%s: missing %s", when, existingKey)
		}
		if !re.FirstSeen.Equal(t0) || !re.LastSeenAt.Equal(fixed) {
			t.Fatalf("%s (%s): FirstSeen=%v LastSeenAt=%v, want %v and %v", when, existingKey, re.FirstSeen, re.LastSeenAt, t0, fixed)
		}
	}
	check("live", f)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	h := openAt(t, dir, &testClock{t: ahead.Add(30 * 24 * time.Hour)})
	defer h.Close()
	check("replay after ahead", h)
}

func TestFutureIncomingSightingDoesNotStampOrOverwriteFirstSeen(t *testing.T) {
	const key = "pg:ext-scrape:two-fast"
	ctx := context.Background()
	dir := t.TempDir()
	fixed := t0.Add(24 * time.Hour)
	ahead1 := fixed.Add(3 * 24 * time.Hour)
	ahead2 := fixed.Add(2 * 24 * time.Hour) // still > fixed + MaxSeenAhead

	clock := &testClock{t: fixed}
	f := openAt(t, dir, clock)
	p := posting.Posting{Key: key, Title: "Staff Engineer"}

	e1 := ev(key, posting.Live, ahead1)
	e1.SeenAt, e1.Posting = ahead1, &p
	e2 := ev(key, posting.Live, ahead2)
	e2.SeenAt = ahead2
	if err := f.Append(ctx, e1); err != nil {
		t.Fatal(err)
	}
	if err := f.Append(ctx, e2); err != nil {
		t.Fatal(err)
	}
	r, _ := f.Get(key)
	if !r.FirstSeen.Equal(ahead1) {
		t.Fatalf("after second fast sighting: FirstSeen = %v, want %v (must not overwrite with another future time %v)", r.FirstSeen, ahead1, ahead2)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify the second event on disk did NOT get SeenAtCorrected stamped.
	raw, err := os.ReadFile(filepath.Join(dir, eventsName))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d", len(lines))
	}
	var persisted Event
	if err := json.Unmarshal([]byte(lines[1]), &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.SeenAtCorrected {
		t.Fatalf("future incoming sighting must not be stamped SeenAtCorrected")
	}

	// A real corrected sighting now repairs both FirstSeen and LastSeenAt.
	g := openAt(t, dir, clock)
	e3 := ev(key, posting.Live, fixed)
	e3.SeenAt = fixed
	if err := g.Append(ctx, e3); err != nil {
		t.Fatal(err)
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}

	h := openAt(t, dir, &testClock{t: ahead1.Add(30 * 24 * time.Hour)})
	defer h.Close()
	r, _ = h.Get(key)
	if !r.FirstSeen.Equal(fixed) || !r.LastSeenAt.Equal(fixed) {
		t.Fatalf("after real correction + late replay: FirstSeen=%v LastSeenAt=%v, want both %v", r.FirstSeen, r.LastSeenAt, fixed)
	}
}

func TestLegacyUnmarkedFastClockRepairedWhileFuture(t *testing.T) {
	const key = "pg:ext-scrape:legacy-fast"
	dir := t.TempDir()
	fixed := t0.Add(24 * time.Hour)
	ahead := fixed.Add(3 * 24 * time.Hour)

	p := posting.Posting{Key: key, Title: "Legacy"}
	e1 := ev(key, posting.Live, ahead)
	e1.SeenAt, e1.Posting = ahead, &p
	e2 := ev(key, posting.Live, fixed)
	e2.SeenAt = fixed // no SeenAtCorrected, simulating a legacy events.jsonl

	b1, err := json.Marshal(e1)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := json.Marshal(e2)
	if err != nil {
		t.Fatal(err)
	}
	content := append(append(b1, '\n'), append(b2, '\n')...)
	if err := os.WriteFile(filepath.Join(dir, eventsName), content, 0o600); err != nil {
		t.Fatal(err)
	}

	f := openAt(t, dir, &testClock{t: fixed})
	defer f.Close()
	r, ok := f.Get(key)
	if !ok {
		t.Fatalf("missing record %s", key)
	}
	if !r.FirstSeen.Equal(fixed) || !r.LastSeenAt.Equal(fixed) {
		t.Fatalf("legacy replay while ahead is future: FirstSeen=%v LastSeenAt=%v, want both %v", r.FirstSeen, r.LastSeenAt, fixed)
	}
}

func TestSeenAtCorrectedRechecksLineLimit(t *testing.T) {
	const key = "pg:ext-scrape:limit"
	ctx := context.Background()
	dir := t.TempDir()
	fixed := t0.Add(24 * time.Hour)
	ahead := fixed.Add(3 * 24 * time.Hour)

	clock := &testClock{t: fixed}
	f := openAt(t, dir, clock)
	defer f.Close()

	p := posting.Posting{Key: key, Title: "Limit"}
	fast := ev(key, posting.Live, ahead)
	fast.SeenAt, fast.Posting = ahead, &p
	if err := f.Append(ctx, fast); err != nil {
		t.Fatal(err)
	}

	// Build a corrected sighting whose marshaled line (with newline) is exactly
	// MaxLineBytes before SeenAtCorrected is added, so stamping pushes it over.
	nearLimit := ev(key, posting.Live, fixed)
	nearLimit.SeenAt = fixed
	base, err := json.Marshal(nearLimit)
	if err != nil {
		t.Fatal(err)
	}
	// Adding `"reason":"..."` costs len(`,"reason":""`) = 12 bytes plus len(reason).
	pad := MaxLineBytes - (len(base) + 1) - len(`,"reason":""`)
	nearLimit.Reason = strings.Repeat("a", pad)
	checkLen, err := json.Marshal(nearLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(checkLen)+1 != MaxLineBytes {
		t.Fatalf("setup mismatch: line len = %d, want %d", len(checkLen)+1, MaxLineBytes)
	}

	if err := f.Append(ctx, nearLimit); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("Append(near MaxLineBytes + SeenAtCorrected) = %v, want ErrLineTooLong", err)
	}
	if err := f.AppendBatch(ctx, []Event{nearLimit}); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("AppendBatch(near MaxLineBytes + SeenAtCorrected) = %v, want ErrLineTooLong", err)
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
