package ledger

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/fileid"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestLastSightedFoldAndReplay(t *testing.T) {
	dir := t.TempDir()
	f := mustOpen(t, dir)
	ctx := context.Background()

	k := posting.Key("pg:www-linkedin-com-scrape:1001")
	p := posting.Posting{
		Key: k, ATS: posting.Page, Company: "Acme", Title: "Staff Engineer",
		Location: "Remote", URL: "https://www.linkedin.com/jobs/view/1001",
		Description: "build distributed systems",
	}

	day10 := t0.Add(10 * 24 * time.Hour)
	day15 := t0.Add(15 * 24 * time.Hour)
	day31 := t0.Add(31 * 24 * time.Hour)

	// 1. Initial ingest at t0 sets LastSighted = t0.
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p, Reason: "new",
	}); err != nil {
		t.Fatal(err)
	}
	// 2. Non-sighting events (triage, near-duplicate annotation, Day-30 deferral)
	// advance LastEvent but must never advance LastSighted.
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day10, Key: k, Status: posting.Live,
		Annotations: map[string]string{"dup.candidate_of": "gh:acme:1"},
		Reason:      "near-duplicate annotation",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day15, Key: k, Status: posting.Digested,
		Annotations: map[string]string{AnnRank: "85"},
		Reason:      "digested",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day31, Key: k, Status: posting.Digested,
		Annotations: map[string]string{scrapeSeenAtKey: t0.UTC().Format(time.RFC3339Nano)},
		Reason:      "scrape unrefreshed for 30 days, held one more read",
	}); err != nil {
		t.Fatal(err)
	}

	check := func(label string, r Record) {
		t.Helper()
		if !r.LastSighted.Equal(t0) {
			t.Fatalf("%s: LastSighted = %v, want %v", label, r.LastSighted, t0)
		}
		if !r.LastEvent.Equal(day31) {
			t.Fatalf("%s: LastEvent = %v, want %v", label, r.LastEvent, day31)
		}
		if !r.FirstSeen.Equal(t0) {
			t.Fatalf("%s: FirstSeen = %v, want %v", label, r.FirstSeen, t0)
		}
	}

	r, ok := f.Get(k)
	if !ok {
		t.Fatal("missing record in live File")
	}
	check("live File.Get", r)

	// Verify JSON tag last_sighted,omitempty serializes cleanly.
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"last_sighted":`) {
		t.Fatalf("expected last_sighted JSON key in %s", raw)
	}

	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Replay via Open, ReadSnapshot, and OpenReader must all agree.
	f2 := mustOpen(t, dir)
	defer f2.Close()
	r2, _ := f2.Get(k)
	check("replayed File.Get", r2)

	snap, err := ReadSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Records) != 1 {
		t.Fatalf("snapshot len = %d, want 1", len(snap.Records))
	}
	check("ReadSnapshot", snap.Records[0])

	rdr, err := OpenReader(dir, ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer rdr.Close()
	rsnap := rdr.Snapshot()
	if len(rsnap.Records) != 1 {
		t.Fatalf("reader snapshot len = %d, want 1", len(rsnap.Records))
	}
	check("OpenReader", rsnap.Records[0])
}

func TestLastSightedBodyRestoreVsFieldRefreshAndRescrape(t *testing.T) {
	dir := t.TempDir()
	f := mustOpen(t, dir)
	defer f.Close()
	ctx := context.Background()

	k := posting.Key("pg:www-glassdoor-com-scrape:2001")
	p := posting.Posting{
		Key: k, ATS: posting.Page, Company: "Acme", Title: "Engineer",
		Location: "Remote", URL: "https://www.glassdoor.com/job/2001",
		Description: "original body",
	}

	day5 := t0.Add(5 * 24 * time.Hour)
	day12 := t0.Add(12 * 24 * time.Hour)
	day20 := t0.Add(20 * 24 * time.Hour)

	// Ingest at t0, then drop at day5 (non-sighting).
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p, Reason: "new",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day5, Key: k, Status: posting.Dropped, Reason: "dropped",
	}); err != nil {
		t.Fatal(err)
	}

	// Body-restore heal: Posting != nil, Reason == "refreshed", At == prev LastEvent (day5).
	// Must NOT advance LastSighted beyond t0.
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day5, Key: k, Status: posting.Dropped, Posting: &p, Reason: "refreshed",
	}); err != nil {
		t.Fatal(err)
	}
	r, _ := f.Get(k)
	if !r.LastSighted.Equal(t0) {
		t.Fatalf("after body-restore heal: LastSighted = %v, want %v", r.LastSighted, t0)
	}

	// Normal field refresh at day12 (At != prev LastEvent): IS a sighting event.
	p2 := p
	p2.Location = "Austin, TX"
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day12, Key: k, Status: posting.Live, Posting: &p2, Reason: "refreshed",
	}); err != nil {
		t.Fatal(err)
	}
	r, _ = f.Get(k)
	if !r.LastSighted.Equal(day12) {
		t.Fatalf("after field refresh: LastSighted = %v, want %v", r.LastSighted, day12)
	}

	// Unchanged re-scrape (Reason == "re-scraped", Posting == nil) at day20 advances LastSighted.
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day20, Key: k, Status: posting.Live, Reason: "re-scraped",
	}); err != nil {
		t.Fatal(err)
	}
	r, _ = f.Get(k)
	if !r.LastSighted.Equal(day20) {
		t.Fatalf("after unchanged re-scrape: LastSighted = %v, want %v", r.LastSighted, day20)
	}
}

func TestLastSightedAdversarialFold(t *testing.T) {
	dir := t.TempDir()
	f := mustOpen(t, dir)
	defer f.Close()
	ctx := context.Background()

	k := posting.Key("pg:www-indeed-com-scrape:adv1")
	p := posting.Posting{
		Key: k, ATS: posting.Page, Company: "Acme", Title: "Role",
		Location: "Remote", URL: "https://www.indeed.com/viewjob?jk=adv1",
		Description: "desc",
	}

	day5 := t0.Add(5 * 24 * time.Hour)
	day10 := t0.Add(10 * 24 * time.Hour)
	day15 := t0.Add(15 * 24 * time.Hour)
	day20 := t0.Add(20 * 24 * time.Hour)

	// Ingest at day10.
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day10, Key: k, Status: posting.Live, Posting: &p, Reason: "new",
	}); err != nil {
		t.Fatal(err)
	}

	// Out-of-order sighting at day5 must not regress LastSighted below day10.
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day5, Key: k, Status: posting.Live, Posting: &p, Reason: "re-rendered",
	}); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.Get(k); !r.LastSighted.Equal(day10) {
		t.Fatalf("out-of-order sighting regressed LastSighted to %v, want %v", r.LastSighted, day10)
	}

	// Malformed scrape_seen_at annotation must be ignored without corrupting LastSighted.
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day15, Key: k, Status: posting.Live,
		Annotations: map[string]string{scrapeSeenAtKey: "not-a-timestamp"},
		Reason:      "bad annotation",
	}); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.Get(k); !r.LastSighted.Equal(day10) {
		t.Fatalf("malformed scrape_seen_at changed LastSighted to %v, want %v", r.LastSighted, day10)
	}

	// Historical scrape_seen_at older than LastSighted must not regress it.
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day15.Add(time.Hour), Key: k, Status: posting.Live,
		Annotations: map[string]string{scrapeSeenAtKey: day5.UTC().Format(time.RFC3339Nano)},
		Reason:      "old deferral",
	}); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.Get(k); !r.LastSighted.Equal(day10) {
		t.Fatalf("older scrape_seen_at regressed LastSighted to %v, want %v", r.LastSighted, day10)
	}

	// Historical scrape_seen_at newer than LastSighted advances LastSighted (backward compat).
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day20.Add(time.Hour), Key: k, Status: posting.Live,
		Annotations: map[string]string{scrapeSeenAtKey: day20.UTC().Format(time.RFC3339Nano)},
		Reason:      "legacy scrape refresh",
	}); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.Get(k); !r.LastSighted.Equal(day20) {
		t.Fatalf("newer historical scrape_seen_at: LastSighted = %v, want %v", r.LastSighted, day20)
	}
}

// A v1 checkpoint (format 1, lacking LastSighted) is ignored cleanly on open,
// refolded from JSONL, and replaced with a v2 checkpoint carrying accurate
// LastSighted timestamps. Corrupt v1 and v2 checkpoints also fall back cleanly.
func TestReaderUpgradesV1CheckpointAndHandlesCorruptCheckpoints(t *testing.T) {
	// v1Record mimics the pre-LastSighted gob layout.
	type v1Record struct {
		Key         posting.Key
		Status      posting.Status
		Posting     posting.Posting
		Annotations map[string]string
		FirstSeen   time.Time
		LastEvent   time.Time
		MissedRuns  int
		BodyEvicted bool
	}
	type v1Entry struct {
		Record  v1Record
		HasFP   bool
		FP      [16]byte
		HasBody bool
		BodyOff int64
		BodyN   int32
	}
	type v1CheckpointFile struct {
		Format, Schema int
		ID             FileID
		Good, Last     int64
		LastSum        [32]byte
		Samples        []lineSample
		Entries        []v1Entry
	}

	state := t.TempDir()
	dir := filepath.Join(state, "ledger")
	f := mustOpen(t, dir)
	ctx := context.Background()
	k := posting.Key("pg:www-linkedin-com-scrape:v1ck")
	p := posting.Posting{
		Key: k, ATS: posting.Page, Company: "Acme", Title: "Engineer",
		Location: "Remote", URL: "https://www.linkedin.com/jobs/view/v1ck",
		Description: "v1 checkpoint body",
	}
	day10 := t0.Add(10 * 24 * time.Hour)
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p, Reason: "new",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.Append(ctx, Event{
		V: SchemaVersion, At: day10, Key: k, Status: posting.Live,
		Annotations: map[string]string{"dup.candidate_of": "gh:acme:1"},
		Reason:      "near-duplicate annotation",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Write a genuine v1 checkpoint (Format: 1, no LastSighted field).
	evFile, err := os.Open(eventsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	id, err := fileid.Of(evFile)
	evFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(eventsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	v1 := v1CheckpointFile{
		Format: 1,
		Schema: SchemaVersion,
		ID:     id,
		Good:   fi.Size(),
		Entries: []v1Entry{{
			Record: v1Record{
				Key:       k,
				Status:    posting.Live,
				Posting:   p,
				FirstSeen: t0,
				LastEvent: day10,
			},
		}},
	}
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(&v1); err != nil {
		t.Fatal(err)
	}
	opts := ckOpts(state)
	if err := os.MkdirAll(filepath.Dir(opts.Checkpoint), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(opts.Checkpoint, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// First open: ignores v1 checkpoint, refolds from JSONL, saves v2 checkpoint.
	r, err := OpenReader(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	info := r.Info()
	if !strings.Contains(info.Checkpoint, "format 1 schema 1, this build reads 2 and 1") {
		t.Fatalf("v1 checkpoint info = %q, want format mismatch", info.Checkpoint)
	}
	if info.Saved != "saved" {
		t.Fatalf("expected v2 checkpoint saved, got %q", info.Saved)
	}
	snap := r.Snapshot()
	if len(snap.Records) != 1 || !snap.Records[0].LastSighted.Equal(t0) || !snap.Records[0].LastEvent.Equal(day10) {
		t.Fatalf("after v1 refold: got %+v, want LastSighted=%v LastEvent=%v", snap.Records, t0, day10)
	}
	r.Close()

	// Second open: loads the newly written v2 checkpoint with zero bytes refolded.
	r2, err := OpenReader(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if info2 := r2.Info(); info2.Checkpoint != "loaded" || info2.Folded != 0 {
		t.Fatalf("v2 checkpoint open: %+v, want loaded with Folded=0", info2)
	}
	snap2 := r2.Snapshot()
	if len(snap2.Records) != 1 || !snap2.Records[0].LastSighted.Equal(t0) || !snap2.Records[0].LastEvent.Equal(day10) {
		t.Fatalf("from v2 checkpoint: got %+v, want LastSighted=%v LastEvent=%v", snap2.Records, t0, day10)
	}
	sameView(t, "v2 checkpoint", viewOf(t, r2), freshView(t, dir))
	r2.Close()

	// Corrupt v1 and corrupt v2 checkpoints (truncated bytes) both fall back cleanly.
	v2Raw, err := os.ReadFile(opts.Checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"corrupt_v1", buf.Bytes()[:len(buf.Bytes())/2]},
		{"corrupt_v2", v2Raw[:len(v2Raw)/2]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(opts.Checkpoint, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			rc, err := OpenReader(dir, opts)
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			if !strings.Contains(rc.Info().Checkpoint, "unreadable") {
				t.Fatalf("%s: checkpoint info = %q, want unreadable", tc.name, rc.Info().Checkpoint)
			}
			s := rc.Snapshot()
			if len(s.Records) != 1 || !s.Records[0].LastSighted.Equal(t0) {
				t.Fatalf("%s: refolded record = %+v, want LastSighted=%v", tc.name, s.Records, t0)
			}
		})
	}
}
