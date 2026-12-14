package ledger

import (
	"bufio"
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

func firstAndLastSeen(t *testing.T, f *File, key posting.Key) (time.Time, time.Time) {
	t.Helper()
	r, ok := f.Get(key)
	if !ok {
		t.Fatalf("missing record %s", key)
	}
	return r.FirstSeen, r.LastSeenAt
}

// A sighting recorded while the clock ran 3 days fast must not pin FirstSeen
// or LastSeenAt in the future once the clock is corrected: the next sighting
// repairs them and persists a ClockRepair marker so File.Open, ReadSnapshot,
// and OpenReader/Advance fold the exact same timestamps even after real time
// passes the fast-clock stamp. An ordinary out-of-order older sighting still
// leaves FirstSeen and LastSeenAt where they are.
func TestFutureSightingIsRepairedByACorrectedSighting(t *testing.T) {
	const (
		key          = "pg:ext-scrape:ahead"
		fastFirstKey = "pg:ext-scrape:fast-first"
	)
	ctx := context.Background()
	dir := t.TempDir()
	clock := &testClock{t: t0}
	f := openAt(t, dir, clock)
	p := posting.Posting{Key: key, Title: "Staff Engineer"}
	pFast := posting.Posting{Key: fastFirstKey, Title: "Principal Engineer"}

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
	// A posting whose very first event was recorded under the fast clock.
	fastFirst := ev(fastFirstKey, posting.Live, ahead)
	fastFirst.SeenAt, fastFirst.Posting = ahead, &pFast
	if err := f.Append(ctx, fastFirst); err != nil {
		t.Fatal(err)
	}
	if fs, ls := firstAndLastSeen(t, f, fastFirstKey); !fs.Equal(ahead) || !ls.Equal(ahead) {
		t.Fatalf("fastFirst initial: FirstSeen=%v LastSeenAt=%v, want %v", fs, ls, ahead)
	}

	// Non-sighting event (e.g. absence miss) under corrected clock must NOT lower FirstSeen.
	fixed := t0.Add(24 * time.Hour)
	clock.set(fixed)
	miss := ev(fastFirstKey, posting.Live, fixed)
	miss.Annotations = map[string]string{MissedRunsKey: "1"}
	if err := f.Append(ctx, miss); err != nil {
		t.Fatal(err)
	}
	if fs, ls := firstAndLastSeen(t, f, fastFirstKey); !fs.Equal(ahead) || !ls.Equal(ahead) {
		t.Fatalf("after non-sighting miss: FirstSeen=%v LastSeenAt=%v, want unchanged %v", fs, ls, ahead)
	}

	// The clock is corrected; the next real sighting repairs both keys.
	again := ev(key, posting.Live, fixed)
	again.SeenAt = fixed
	if err := f.Append(ctx, again); err != nil {
		t.Fatal(err)
	}
	againFastFirst := ev(fastFirstKey, posting.Live, fixed)
	againFastFirst.SeenAt = fixed
	if err := f.Append(ctx, againFastFirst); err != nil {
		t.Fatal(err)
	}

	checkRecords := func(when string, byKey map[posting.Key]Record) {
		t.Helper()
		r1, ok := byKey[key]
		if !ok {
			t.Fatalf("%s: missing %s", when, key)
		}
		if !r1.FirstSeen.Equal(t0) || !r1.LastSeenAt.Equal(fixed) {
			t.Fatalf("%s (%s): FirstSeen=%v LastSeenAt=%v, want FirstSeen=%v LastSeenAt=%v",
				when, key, r1.FirstSeen, r1.LastSeenAt, t0, fixed)
		}
		r2, ok := byKey[fastFirstKey]
		if !ok {
			t.Fatalf("%s: missing %s", when, fastFirstKey)
		}
		if !r2.FirstSeen.Equal(fixed) || !r2.LastSeenAt.Equal(fixed) {
			t.Fatalf("%s (%s): FirstSeen=%v LastSeenAt=%v, want both %v",
				when, fastFirstKey, r2.FirstSeen, r2.LastSeenAt, fixed)
		}
	}
	fileMap := func(fl *File) map[posting.Key]Record {
		m := map[posting.Key]Record{}
		for _, r := range fl.All() {
			m[r.Key] = r
		}
		return m
	}
	snapMap := func(sn Snapshot) map[posting.Key]Record {
		m := map[posting.Key]Record{}
		for _, r := range sn.Records {
			m[r.Key] = r
		}
		return m
	}

	checkRecords("live", fileMap(f))

	// Within the bound, an older sighting is out of order and ignored.
	clock.set(fixed.Add(30 * time.Minute))
	old := ev(key, posting.Live, fixed.Add(30*time.Minute))
	old.SeenAt = t0
	if err := f.Append(ctx, old); err != nil {
		t.Fatal(err)
	}
	checkRecords("after an older sighting", fileMap(f))
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify normal events omit "clock_repair" and only the two repairing sightings carry it.
	raw, err := os.ReadFile(filepath.Join(dir, eventsName))
	if err != nil {
		t.Fatal(err)
	}
	var repairCount, normalWithField int
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		line := sc.Text()
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if e.ClockRepair {
			repairCount++
		} else if strings.Contains(line, `"clock_repair"`) {
			normalWithField++
		}
	}
	if repairCount != 2 || normalWithField != 0 {
		t.Fatalf("events.jsonl clock_repair: repairCount=%d (want 2), normalWithField=%d (want 0)", repairCount, normalWithField)
	}

	// Replayed while the fast stamp is still in the future.
	g := openAt(t, dir, clock)
	checkRecords("replay before deadline", fileMap(g))
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}

	// Replayed after real time passes ahead + 2*MaxSeenAhead: persisted
	// ClockRepair keeps File.Open, ReadSnapshot, and OpenReader consistent.
	later := &testClock{t: ahead.Add(2 * MaxSeenAhead)}
	h := openAt(t, dir, later)
	checkRecords("File.Open after deadline", fileMap(h))
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}

	snap, err := ReadSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	checkRecords("ReadSnapshot after deadline", snapMap(snap))

	rd, err := OpenReader(dir, ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	checkRecords("OpenReader after deadline", snapMap(rd.Snapshot()))
}

// AppendBatch stamps ClockRepair accurately whether a fast-clock event and a
// corrected sighting arrive across separate batches or within the same batch.
func TestAppendBatchClockRepair(t *testing.T) {
	const (
		crossKey = "pg:ext-scrape:batch-cross"
		intraKey = "pg:ext-scrape:batch-intra"
	)
	ctx := context.Background()
	dir := t.TempDir()
	ahead := t0.Add(3 * 24 * time.Hour)
	fixed := t0.Add(24 * time.Hour)
	laterSeen := fixed.Add(15 * time.Minute)
	clock := &testClock{t: t0.Add(time.Hour)}
	f := openAt(t, dir, clock)

	// Open a Reader before appends so we also exercise Reader.Advance.
	rd, err := OpenReader(dir, ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()

	// Batch 1 (under fast clock): crossKey first seen at ahead.
	pCross := posting.Posting{Key: crossKey, Title: "Backend Engineer"}
	crossFast := ev(crossKey, posting.Live, ahead)
	crossFast.SeenAt, crossFast.Posting = ahead, &pCross
	if err := f.AppendBatch(ctx, []Event{crossFast}); err != nil {
		t.Fatal(err)
	}

	// Batch 2 (under corrected clock):
	// - crossKey gets a corrected sighting + a normal follow-up sighting.
	// - intraKey gets a fast-clock first sighting, a non-sighting miss, a
	//   corrected sighting, and a normal follow-up sighting all in one batch.
	clock.set(laterSeen)
	crossFixed := ev(crossKey, posting.Live, fixed)
	crossFixed.SeenAt = fixed
	crossFollow := ev(crossKey, posting.Live, laterSeen)
	crossFollow.SeenAt = laterSeen

	pIntra := posting.Posting{Key: intraKey, Title: "Systems Engineer"}
	intraFast := ev(intraKey, posting.Live, ahead)
	intraFast.SeenAt, intraFast.Posting = ahead, &pIntra
	intraMiss := ev(intraKey, posting.Live, fixed)
	intraMiss.Annotations = map[string]string{MissedRunsKey: "1"}
	intraFixed := ev(intraKey, posting.Live, fixed)
	intraFixed.SeenAt = fixed
	intraFollow := ev(intraKey, posting.Live, laterSeen)
	intraFollow.SeenAt = laterSeen

	if err := f.AppendBatch(ctx, []Event{crossFixed, crossFollow, intraFast, intraMiss, intraFixed, intraFollow}); err != nil {
		t.Fatal(err)
	}

	checkAll := func(when string, recs []Record) {
		t.Helper()
		m := map[posting.Key]Record{}
		for _, r := range recs {
			m[r.Key] = r
		}
		for _, k := range []posting.Key{crossKey, intraKey} {
			r, ok := m[k]
			if !ok {
				t.Fatalf("%s: missing %s", when, k)
			}
			if !r.FirstSeen.Equal(fixed) || !r.LastSeenAt.Equal(laterSeen) {
				t.Fatalf("%s (%s): FirstSeen=%v LastSeenAt=%v, want FirstSeen=%v LastSeenAt=%v",
					when, k, r.FirstSeen, r.LastSeenAt, fixed, laterSeen)
			}
		}
	}
	checkAll("live", f.All())
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify exact ClockRepair flags written to events.jsonl:
	// [0] crossFast: false
	// [1] crossFixed: true
	// [2] crossFollow: false
	// [3] intraFast: false
	// [4] intraMiss: false
	// [5] intraFixed: true
	// [6] intraFollow: false
	wantRepair := []bool{false, true, false, false, false, true, false}
	raw, err := os.ReadFile(filepath.Join(dir, eventsName))
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	var gotRepair []bool
	for sc.Scan() {
		var e Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		gotRepair = append(gotRepair, e.ClockRepair)
	}
	if len(gotRepair) != len(wantRepair) {
		t.Fatalf("event count = %d, want %d", len(gotRepair), len(wantRepair))
	}
	for i, want := range wantRepair {
		if gotRepair[i] != want {
			t.Errorf("event[%d].ClockRepair = %v, want %v", i, gotRepair[i], want)
		}
	}

	// Replay after ahead + 2*MaxSeenAhead via File.Open, ReadSnapshot, and Reader.Advance.
	later := &testClock{t: ahead.Add(2 * MaxSeenAhead)}
	reopened := openAt(t, dir, later)
	checkAll("File.Open after deadline", reopened.All())
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}

	snap, err := ReadSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	checkAll("ReadSnapshot after deadline", snap.Records)

	changed, err := rd.Advance()
	if err != nil || !changed {
		t.Fatalf("Reader.Advance = %v, %v; want true, nil", changed, err)
	}
	checkAll("Reader.Advance after deadline", rd.Snapshot().Records)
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
		repair            bool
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
		{"clock repair replaces past stamp after deadline", t0.Add(72 * time.Hour), t0, t0.Add(100 * time.Hour), true, true},
		{"clock repair with zero seen does not wipe stamp", t0, time.Time{}, t0, true, false},
	} {
		if got := newerSighting(tc.stored, tc.seen, tc.now, tc.repair); got != tc.want {
			t.Errorf("%s: newerSighting = %v, want %v", tc.name, got, tc.want)
		}
	}
}


// The ledger owns the ClockRepair marker: a caller that sets it on an event it
// appends must not force an older sighting over a stored LastSeenAt that is not
// ahead of the clock (newerSighting honours the marker unconditionally), and
// the marker the caller set must not reach events.jsonl, live or batched.
func TestAppendIgnoresCallerClockRepair(t *testing.T) {
	const key = "pg:ext-scrape:caller-marker"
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
	clock.set(t0.Add(time.Hour))
	old := ev(key, posting.Live, t0.Add(time.Hour))
	old.SeenAt, old.ClockRepair = t0.Add(-48*time.Hour), true
	if err := f.Append(ctx, old); err != nil {
		t.Fatal(err)
	}
	batched := old
	batched.At = t0.Add(time.Hour + time.Minute)
	if err := f.AppendBatch(ctx, []Event{batched}); err != nil {
		t.Fatal(err)
	}
	if got := lastSeen(t, f, key); !got.Equal(t0) {
		t.Fatalf("live: LastSeenAt = %v, want %v (a caller-set marker rolled it back)", got, t0)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "clock_repair") {
		t.Fatalf("events.jsonl carries a caller-set clock_repair marker:\n%s", raw)
	}
	g := openAt(t, dir, clock)
	defer g.Close()
	if got := lastSeen(t, g, key); !got.Equal(t0) {
		t.Fatalf("replay: LastSeenAt = %v, want %v", got, t0)
	}
}


// Ports #482's size-limit test onto #410's marker: stamping ClockRepair
// re-marshals the line, and the longer line must still meet MaxLineBytes and
// the rebuilt batch MaxBatchBytes before anything is written.
func TestClockRepairRemarshalEnforcesSizeLimits(t *testing.T) {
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
	// without ClockRepair, but exceeds MaxLineBytes once
	// ,"clock_repair":true (20 bytes) is added.
	probe := ev(string(key), posting.Live, fixed)
	probe.SeenAt = fixed
	base, err := json.Marshal(probe)
	if err != nil {
		t.Fatal(err)
	}
	// Reserve space for `,"reason":"..."` plus '\n', leaving < 20 bytes of headroom.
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
	// ClockRepair is stamped, but exceeds MaxBatchBytes after re-marshaling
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
	if len(batchRepairRaw)+1+len(`,"clock_repair":true`) > MaxLineBytes {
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
