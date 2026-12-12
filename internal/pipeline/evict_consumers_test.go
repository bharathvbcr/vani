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

func reopenLedger(t *testing.T, dir string, old *ledger.File) *ledger.File {
	t.Helper()
	if old != nil {
		old.Close()
	}
	l, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// A Dropped record's reading is inherited by a copy even after a restart has
// evicted the dropped record's description: the cache key is a hash of that
// description, so seed must read it back.
func TestInheritFromDroppedAfterRestart(t *testing.T) {
	dir := t.TempDir()
	l := reopenLedger(t, dir, nil)
	a, b := dupPost(t, "1", "Remote", longDesc), dupPost(t, "2", "Remote", longDesc)
	reconcileFunnel(t, l, a, b)
	tr := &seqTriager{answers: []decide.Answer{okAns("onsite", 0.95)}}
	if err := newRunner(l, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, a.Key); err != nil {
		t.Fatal(err)
	}
	if rec(t, l, a.Key).Status != posting.Dropped {
		t.Fatalf("setup: %s, want dropped", rec(t, l, a.Key).Status)
	}
	l = reopenLedger(t, dir, l)
	for _, r := range l.All() {
		if r.Key == a.Key && !r.BodyEvicted {
			t.Fatal("setup: the dropped record's body is resident")
		}
	}
	if err := newRunner(l, tr, Funnel{Cache: NewReadCache(), ModelID: "m1"}).Advance(ctx, b.Key); err != nil {
		t.Fatal(err)
	}
	if got := rec(t, l, b.Key); tr.calls != 1 || got.Annotations[AnnTriageInheritedFrom] != string(a.Key) {
		t.Fatalf("calls %d, ann %v: the dropped reading was not inherited", tr.calls, got.Annotations)
	}
}

// descExclude excludes postings whose description mentions the word.
func descExclude(word string) func(posting.Posting) (string, bool) {
	return func(p posting.Posting) (string, bool) {
		if strings.Contains(p.Description, word) {
			return "description mentions " + word, true
		}
		return "", false
	}
}

// An exclusion on the description still holds for a record it dropped once a
// restart has evicted that description, and is lifted only when it really no
// longer matches.
func TestApplyExclusionsJudgesEvictedDroppedByItsText(t *testing.T) {
	dir := t.TempDir()
	l := reopenLedger(t, dir, nil)
	hit := ghPost(t, "1", "we require relocation to Mars")
	if _, err := Reconcile(ctx, l, board, []posting.Posting{hit}, t0); err != nil {
		t.Fatal(err)
	}
	p := DropPolicy{Exclude: descExclude("relocation")}
	if ch, err := ApplyExclusions(ctx, l, t0.Add(time.Hour), p, nil, nil, nil); err != nil || len(ch.Drop) != 1 {
		t.Fatalf("first pass: %+v %v", ch, err)
	}
	l = reopenLedger(t, dir, l)
	if r := l.All()[0]; !r.BodyEvicted || r.Status != posting.Dropped {
		t.Fatalf("setup: %+v", r)
	}
	ch, err := ApplyExclusions(ctx, l, t0.Add(2*time.Hour), p, nil, nil, nil)
	if err != nil || len(ch.Reopen) != 0 || len(ch.Drop) != 0 {
		t.Fatalf("second pass after restart: %+v %v (the exclusion still matches)", ch, err)
	}
	if rec(t, l, hit.Key).Status != posting.Dropped {
		t.Fatal("an evicted excluded record was reopened")
	}
	ch, err = ApplyExclusions(ctx, l, t0.Add(3*time.Hour), DropPolicy{Exclude: descExclude("nothing")}, nil, nil, nil)
	if err != nil || len(ch.Reopen) != 1 {
		t.Fatalf("lifted exclusion: %+v %v", ch, err)
	}
	if got := rec(t, l, hit.Key); got.Status != posting.Live || got.BodyEvicted || got.Posting.Description != hit.Description {
		t.Fatalf("reopened record: %+v", got)
	}
}

type spyLedger struct {
	ledger.Ledger
	gets    []posting.Key
	batches [][]ledger.Event
}

func (s *spyLedger) Get(k posting.Key) (ledger.Record, bool) {
	s.gets = append(s.gets, k)
	return s.Ledger.Get(k)
}

func (s *spyLedger) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	cp := make([]ledger.Event, len(evs))
	copy(cp, evs)
	s.batches = append(s.batches, cp)
	return s.Ledger.AppendBatch(ctx, evs)
}

// Loosening or clearing non-description exclusions (needsDesc == false) must
// pre-check evicted bodies for immediate reopen candidates so one unreadable
// record is skipped and counted in BodyUnavailable without aborting the pass
// or falling back to per-event writes.
func TestApplyExclusionsNonDescReopenSkipsUnavailableEvictedBody(t *testing.T) {
	t.Run("loosening exclusion with drops and reopens in same pass", func(t *testing.T) {
		dir := t.TempDir()
		l := reopenLedger(t, dir, nil)

		bad := ghPost(t, "1", "unreadable intern description token_bad_body")
		bad.Title = "Data Intern"
		good := ghPost(t, "2", "healthy intern description token_good_body")
		good.Title = "Product Intern"
		toDrop := ghPost(t, "3", "contractor description")
		toDrop.Title = "Staff Contractor"
		if _, err := Reconcile(ctx, l, board, []posting.Posting{bad, good, toDrop}, t0); err != nil {
			t.Fatal(err)
		}

		// Drop the two Intern postings via a non-description rule.
		p1 := DropPolicy{
			Exclude:                  excludeTitle("Intern"),
			ExcludeReadsDescriptions: func() bool { return false },
		}
		if ch, err := ApplyExclusions(ctx, l, t0.Add(time.Hour), p1, nil, nil, nil); err != nil || len(ch.Drop) != 2 {
			t.Fatalf("initial drop pass: %+v %v", ch, err)
		}

		// Reopen the ledger so both dropped records have their bodies evicted.
		l = reopenLedger(t, dir, l)
		for _, k := range []posting.Key{bad.Key, good.Key} {
			for _, r := range l.All() {
				if r.Key == k && (!r.BodyEvicted || r.Status != posting.Dropped) {
					t.Fatalf("setup %s: evicted=%v status=%s", k, r.BodyEvicted, r.Status)
				}
			}
		}

		// Corrupt bad's stored description in events.jsonl so reading it fails.
		path := filepath.Join(dir, "events.jsonl")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		corrupted := bytes.Replace(raw, []byte("token_bad_body"), []byte("token_xxx_body"), 1)
		if bytes.Equal(raw, corrupted) {
			t.Fatal("setup: failed to corrupt bad body")
		}
		if err := os.WriteFile(path, corrupted, 0o600); err != nil {
			t.Fatal(err)
		}

		// Loosen the title exclusion to "Contractor": both Intern postings would
		// reopen immediately, and Staff Contractor should drop in the same pass.
		spy := &spyLedger{Ledger: l}
		p2 := DropPolicy{
			Exclude:                  excludeTitle("Contractor"),
			ExcludeReadsDescriptions: func() bool { return false },
		}
		ch, err := ApplyExclusions(ctx, spy, t0.Add(2*time.Hour), p2, nil, nil, nil)
		if err != nil {
			t.Fatalf("ApplyExclusions failed: %v", err)
		}
		if ch.BodyUnavailable != 1 || ch.Reopened != 1 || len(ch.Drop) != 1 {
			t.Fatalf("want BodyUnavailable=1 Reopened=1 Drop=1, got %+v", ch)
		}
		if len(spy.batches) != 1 || len(spy.batches[0]) != 2 {
			t.Fatalf("want 1 AppendBatch of 2 events (1 drop + 1 reopen), got %d batch(es): %+v", len(spy.batches), spy.batches)
		}
		if got := rec(t, l, bad.Key); got.Status != posting.Dropped {
			t.Errorf("unreadable record status = %s, want dropped", got.Status)
		}
		if got := rec(t, l, good.Key); got.Status != posting.Live || got.BodyEvicted || got.Posting.Description != good.Description {
			t.Errorf("healthy reopen: status=%s evicted=%v desc=%q", got.Status, got.BodyEvicted, got.Posting.Description)
		}
		if got := rec(t, l, toDrop.Key); !Excluded(got) {
			t.Errorf("new drop: status=%s ann=%v, want excluded", got.Status, got.Annotations)
		}
	})

	t.Run("clearing exclusions skips unreadable evicted body", func(t *testing.T) {
		dir := t.TempDir()
		l := reopenLedger(t, dir, nil)

		bad := ghPost(t, "1", "unreadable clear body token_clear_bad")
		bad.Title = "Data Intern"
		good := ghPost(t, "2", "healthy clear body token_clear_good")
		good.Title = "Product Intern"
		if _, err := Reconcile(ctx, l, board, []posting.Posting{bad, good}, t0); err != nil {
			t.Fatal(err)
		}
		p := DropPolicy{
			Exclude:                  excludeTitle("Intern"),
			ExcludeReadsDescriptions: func() bool { return false },
		}
		if ch, err := ApplyExclusions(ctx, l, t0.Add(time.Hour), p, nil, nil, nil); err != nil || len(ch.Drop) != 2 {
			t.Fatalf("initial drop pass: %+v %v", ch, err)
		}
		l = reopenLedger(t, dir, l)
		path := filepath.Join(dir, "events.jsonl")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, bytes.Replace(raw, []byte("token_clear_bad"), []byte("token_clear_xxx"), 1), 0o600); err != nil {
			t.Fatal(err)
		}

		spy := &spyLedger{Ledger: l}
		ch, err := ApplyExclusions(ctx, spy, t0.Add(2*time.Hour), DropPolicy{}, nil, nil, nil)
		if err != nil {
			t.Fatalf("ApplyExclusions with cleared policy failed: %v", err)
		}
		if ch.BodyUnavailable != 1 || ch.Reopened != 1 || len(ch.Drop) != 0 {
			t.Fatalf("want BodyUnavailable=1 Reopened=1 Drop=0, got %+v", ch)
		}
		if len(spy.batches) != 1 || len(spy.batches[0]) != 1 {
			t.Fatalf("want 1 AppendBatch of 1 event, got %d batch(es)", len(spy.batches))
		}
		if got := rec(t, l, bad.Key); got.Status != posting.Dropped {
			t.Errorf("unreadable record status = %s, want dropped", got.Status)
		}
		if got := rec(t, l, good.Key); got.Status != posting.Live || got.BodyEvicted {
			t.Errorf("healthy record: status=%s evicted=%v, want live & resident", got.Status, got.BodyEvicted)
		}
	})
}

// When needsDesc is false, deferred records on watched boards (as well as stale
// and dropped records) must not trigger ledger.Full hydration; only immediate
// reopen candidates in atOnce are hydrated.
func TestApplyExclusionsDeferredRecordsDoNotHydrateWhenNeedsDescFalse(t *testing.T) {
	dir := t.TempDir()
	l := reopenLedger(t, dir, nil)

	watched := ghPost(t, "1", "watched board jd")
	watched.Title = "Intern"
	if _, err := Reconcile(ctx, l, board, []posting.Posting{watched}, t0); err != nil {
		t.Fatal(err)
	}
	unwatchedKey, err := posting.GreenhouseKey("gone", "2")
	if err != nil {
		t.Fatal(err)
	}
	unwatched := posting.Posting{
		Key: unwatchedKey, ATS: posting.Greenhouse, Company: "Gone",
		Title: "Intern", Location: "Remote", Description: "unwatched board jd",
	}
	weakKey, err := posting.FallbackKey("Acme", "Intern", "Remote")
	if err != nil {
		t.Fatal(err)
	}
	weak := posting.Posting{
		Key: weakKey, ATS: weakKey.ATS(), Company: "Acme",
		Title: "Intern", Location: "Remote", Description: "weakly keyed jd",
	}
	toDrop := ghPost(t, "3", "contractor jd")
	toDrop.Title = "Contractor"
	for _, p := range []posting.Posting{unwatched, weak, toDrop} {
		pc := p
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Reason: "new", Posting: &pc}); err != nil {
			t.Fatal(err)
		}
	}

	p1 := DropPolicy{
		Exclude:                  excludeTitle("Intern"),
		ExcludeReadsDescriptions: func() bool { return false },
	}
	if ch, err := ApplyExclusions(ctx, l, t0.Add(time.Hour), p1, nil, nil, nil); err != nil || len(ch.Drop) != 3 {
		t.Fatalf("initial drop pass: %+v %v", ch, err)
	}
	l = reopenLedger(t, dir, l)

	spy := &spyLedger{Ledger: l}
	s := NewPendingReopens()
	sc := deferScope(s)
	sc.Watched = func(k posting.Key) bool { return k == watched.Key }
	sc.Defer = sc.Watched
	p2 := DropPolicy{
		Exclude:                  excludeTitle("Contractor"),
		ExcludeReadsDescriptions: func() bool { return false },
	}
	ch, err := ApplyExclusions(ctx, spy, t0.Add(2*time.Hour), p2, nil, nil, &sc)
	if err != nil {
		t.Fatalf("ApplyExclusions failed: %v", err)
	}
	if ch.Deferred != 1 || ch.Stale != 1 || ch.Reopened != 1 || len(ch.Drop) != 1 || ch.BodyUnavailable != 0 {
		t.Fatalf("unexpected counts: %+v", ch)
	}
	if len(spy.gets) != 1 || spy.gets[0] != weakKey {
		t.Fatalf("ledger.Get called for %v, want only immediate reopen %s", spy.gets, weakKey)
	}
}
