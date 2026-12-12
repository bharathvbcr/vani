package pipeline

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// A demoted posting is no survivor, whichever end the decisions are reached
// from: three copies are two duplicates of the first, not a chain.
func TestNearDupCopiesAllPointAtTheEarliest(t *testing.T) {
	l := openLedger(t)
	jd := words("duty", 100)
	a := ndAdd(t, l, "1", "Acme", "Engineer", "Remote", jd, t0)
	b := ndAdd(t, l, "2", "Acme", "Engineer", "Remote", jd, t0.Add(time.Minute))
	c := ndAdd(t, l, "3", "Acme", "Engineer", "Remote", jd, t0.Add(2*time.Minute))
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 2 || rep.Examined != 3 {
		t.Fatalf("report %+v", rep)
	}
	wantDuplicate(t, l, b, a)
	wantDuplicate(t, l, c, a)
	wantLive(t, l, a)
}

// Under a deadline the newest postings are the ones decided, and the
// decisions made are the complete ones a full run makes.
func TestNearDupDeadlineCostsTheOldestPostings(t *testing.T) {
	l := openLedger(t)
	jd2 := words("task", 100)
	old := ndAdd(t, l, "1", "Acme", "Engineer", "Remote", words("duty", 100), t0)
	older := ndAdd(t, l, "2", "Acme", "Engineer", "Remote", shares(80, 100), t0.Add(time.Minute)) // a candidate of old
	first := ndAdd(t, l, "3", "Globex", "Designer", "Remote", jd2, t0.Add(2*time.Minute))
	newest := ndAdd(t, l, "4", "Globex", "Designer", "Remote", jd2, t0.Add(3*time.Minute)) // a duplicate of first
	// The similarity reading of `older`'s candidate pair ignores its budget and
	// outruns the stage's deadline: the one cut the budget cannot prevent.
	const deadline = 200 * time.Millisecond
	rep := annotate(t, l, t1, NearDupOptions{
		Deadline: deadline,
		Similarity: func(ctx context.Context, a, b string) (float64, bool, error) {
			time.Sleep(deadline + 50*time.Millisecond)
			return 0, false, ctx.Err()
		},
	})
	// Decided: newest and first, and old, which `older` needed before it was cut.
	if !rep.Partial || !rep.PartialInSimilarity || rep.Examined != 3 || rep.Records != 4 || rep.Written != 1 ||
		rep.SimilarityErrors != 0 || rep.SimilaritySkipped != 0 {
		t.Fatalf("report %+v", rep)
	}
	wantDuplicate(t, l, newest, first)
	if a := rec(t, l, older).Annotations; a[AnnDupCandidateOf] != "" {
		t.Fatalf("a posting the deadline cut was annotated from part of its pairs: %v", a)
	}
	wantLive(t, l, old, first)

	// The next run, with time, decides the rest.
	rep = annotate(t, l, t1, NearDupOptions{})
	if rep.Partial || rep.Written != 1 || rec(t, l, older).Annotations[AnnDupCandidateOf] != string(old) {
		t.Fatalf("second run %+v", rep)
	}
}

// slowLedger is a fixed set of records whose Append takes a while, as an
// fsync does.
type slowLedger struct {
	recs  []ledger.Record
	delay time.Duration
	mu    sync.Mutex
	n     int
}

func (s *slowLedger) Append(ctx context.Context, e ledger.Event) error {
	return s.AppendBatch(ctx, []ledger.Event{e})
}

// AppendBatch delays once per batch, as one fsync does, and counts events.
func (s *slowLedger) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	s.n += len(evs)
	s.mu.Unlock()
	return nil
}
func (s *slowLedger) Get(k posting.Key) (ledger.Record, bool) { return ledger.Record{}, false }
func (s *slowLedger) All() []ledger.Record                    { return s.recs }
func (s *slowLedger) Close() error                            { return nil }

// Writing the decided events is not charged to the comparing deadline.
func TestNearDupWritesAreNotCountedAgainstTheDeadline(t *testing.T) {
	const pairs = 200
	jd := words("duty", 100)
	// The writes are one batch, so one delay: make it outlast the deadline.
	l := &slowLedger{delay: NearDupDeadline + 100*time.Millisecond}
	for i := range pairs {
		for j := range 2 {
			k, err := posting.GreenhouseKey("acme", fmt.Sprintf("%d-%d", i, j))
			if err != nil {
				t.Fatal(err)
			}
			l.recs = append(l.recs, ledger.Record{Key: k, Status: posting.Live, Annotations: map[string]string{},
				FirstSeen: t0.Add(time.Duration(2*i+j) * time.Second),
				Posting:   posting.Posting{Key: k, Company: fmt.Sprintf("Co%d", i), Title: "Engineer", Location: "Remote", Description: jd}})
		}
	}
	start := time.Now()
	rep, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{})
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Partial || rep.Examined != 2*pairs || rep.Written != pairs || l.n != pairs {
		t.Fatalf("report %+v, %d appended", rep, l.n)
	}
	if took <= NearDupDeadline {
		t.Fatalf("the writes took %v: the test no longer outlasts the deadline", took)
	}
}

// slowSnapshot is a ledger whose All takes its time, as copying a large
// ledger does on a loaded machine.
type slowSnapshot struct {
	slowLedger
	read time.Duration
}

func (s *slowSnapshot) All() []ledger.Record {
	time.Sleep(s.read)
	return s.recs
}

// Reading the ledger is not charged to the comparing deadline either: a
// snapshot slower than the deadline still leaves the comparing all of it. The
// failing case of the old code, which started the clock before the read and
// decided nothing (Examined 0, Partial) however few postings there were.
func TestNearDupLedgerReadIsNotCountedAgainstTheDeadline(t *testing.T) {
	const deadline = 100 * time.Millisecond
	jd := words("duty", 100)
	l := &slowSnapshot{read: 3 * deadline}
	for j := range 2 {
		k, err := posting.GreenhouseKey("acme", fmt.Sprint(j))
		if err != nil {
			t.Fatal(err)
		}
		l.recs = append(l.recs, ledger.Record{Key: k, Status: posting.Live, Annotations: map[string]string{},
			FirstSeen: t0.Add(time.Duration(j) * time.Second),
			Posting:   posting.Posting{Key: k, Company: "Acme", Title: "Engineer", Location: "Remote", Description: jd}})
	}
	rep, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{Deadline: deadline})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Partial || rep.Examined != 2 || rep.Duplicates != 1 || rep.Written != 1 {
		t.Fatalf("a slow ledger read cut the comparing: %+v", rep)
	}
	if rep.SetupTook < l.read || rep.CompareTook >= deadline {
		t.Fatalf("timings: setup %v (read alone %v), compare %v", rep.SetupTook, l.read, rep.CompareTook)
	}
}

// A context cancelled while the ledger is read is an error, not a run that
// compared nothing.
func TestNearDupCancelDuringTheLedgerReadIsAnError(t *testing.T) {
	l := &slowSnapshot{read: 100 * time.Millisecond}
	k, _ := posting.GreenhouseKey("acme", "1")
	l.recs = []ledger.Record{{Key: k, Status: posting.Live, Annotations: map[string]string{}, FirstSeen: t0,
		Posting: posting.Posting{Key: k, Company: "Acme", Title: "Engineer", Description: words("duty", 100)}}}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if _, err := AnnotateNearDuplicates(cctx, l, t1, NearDupOptions{}); err == nil {
		t.Fatal("a cancel during the read must be an error")
	}
}

func TestNearDupCancelDuringWritesIsAnError(t *testing.T) {
	jd := words("duty", 100)
	l := &slowLedger{delay: time.Hour}
	for j := range 2 {
		k, _ := posting.GreenhouseKey("acme", fmt.Sprint(j))
		l.recs = append(l.recs, ledger.Record{Key: k, Status: posting.Live, Annotations: map[string]string{},
			FirstSeen: t0.Add(time.Duration(j) * time.Second),
			Posting:   posting.Posting{Key: k, Company: "Acme", Title: "Engineer", Location: "Remote", Description: jd}})
	}
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := AnnotateNearDuplicates(cctx, l, t1, NearDupOptions{}); err == nil {
		t.Fatal("a cancelled write phase must be an error, not a clean run")
	}
}

// Postings at one company that share only a single generic title word ("Engineer")
// below NearDupTitleMin (0.8) have no titleMatches and must not have their
// descriptions shingled during pre-warming or starve newest-first decisions.
func TestNearDupPrewarmDoesNotShingleUnrelatedTitlesOrStarveNewest(t *testing.T) {
	bigDesc := words(" clauses", 8000)
	dupDesc := words("design", 100)
	l := &slowLedger{}
	const unrelated = 600
	for i := range unrelated {
		k, err := posting.GreenhouseKey("acme", fmt.Sprintf("u-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		title := fmt.Sprintf("Engineer T1_%d T2_%d T3_%d T4_%d T5_%d", i, i, i, i, i)
		l.recs = append(l.recs, ledger.Record{
			Key: k, Status: posting.Live, Annotations: map[string]string{},
			FirstSeen: t0.Add(time.Duration(i) * time.Second),
			Posting:   posting.Posting{Key: k, Company: "Acme", Title: title, Location: "Remote", Description: bigDesc},
		})
	}
	for j := range 2 {
		k, err := posting.GreenhouseKey("globex", fmt.Sprintf("d-%d", j))
		if err != nil {
			t.Fatal(err)
		}
		l.recs = append(l.recs, ledger.Record{
			Key: k, Status: posting.Live, Annotations: map[string]string{},
			FirstSeen: t0.Add(time.Duration(unrelated+j) * time.Second),
			Posting:   posting.Posting{Key: k, Company: "Globex", Title: "Product Designer", Location: "Remote", Description: dupDesc},
		})
	}

	// What starves the newest postings is the work the pre-warm spends on
	// descriptions nothing will compare, so that work is what is asserted: the
	// number of descriptions read (rep.Shingled), not how far a 60ms wall-clock
	// deadline happened to get on a loaded machine. The deadline here is far
	// past anything the run needs, so a cut can only mean the machine was slow,
	// never the code; the regression this guards shows as Shingled climbing to
	// the unrelated postings' count.
	rep, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{Deadline: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Duplicates != 1 || rep.Written != 1 {
		t.Fatalf("newest duplicate was starved by unrelated pre-warming: %+v", rep)
	}
	if rep.Partial || rep.Examined != unrelated+2 || rep.Compared != 1 {
		t.Fatalf("expected all %d records examined with 1 comparison and no partial cut, got %+v", unrelated+2, rep)
	}
	if rep.Shingled != 2 {
		t.Fatalf("shingled %d descriptions, want the 2 of the one candidate pair and none of the %d unrelated titles: %+v", rep.Shingled, unrelated, rep)
	}

	// And under the tight deadline the code was written for, the newest pair
	// is still decided whatever else the cut costs. Only the fields the cut
	// cannot change are asserted: how many of the unrelated postings were
	// reached (Examined, Partial) is the machine's speed, not the code's.
	l2 := &slowLedger{recs: append([]ledger.Record(nil), l.recs...)}
	tight, err := AnnotateNearDuplicates(ctx, l2, t1, NearDupOptions{Deadline: 60 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if tight.Duplicates != 1 || tight.Written != 1 || tight.Compared != 1 || tight.Shingled != 2 || tight.Examined < 2 {
		t.Fatalf("the newest duplicate was starved under a tight deadline: %+v", tight)
	}
}

// When the stage deadline expires or ctx is cancelled during a large
// related-company scan, relatedMatches halts promptly and AnnotateNearDuplicates
// reports Partial (for deadline expiry) or returns the context error (for cancel).
func TestNearDupRelatedMatchesRespectsDeadlineAndCancel(t *testing.T) {
	jd := words("duty", 100)
	buildLedger := func(n int) *slowLedger {
		l := &slowLedger{}
		for i := range n {
			k, err := posting.GreenhouseKey("acme", fmt.Sprintf("e-%d", i))
			if err != nil {
				t.Fatal(err)
			}
			l.recs = append(l.recs, ledger.Record{
				Key: k, Status: posting.Digested, Annotations: map[string]string{},
				FirstSeen: t0.Add(time.Duration(i) * time.Second),
				Posting:   posting.Posting{Key: k, ATS: k.ATS(), Company: "Acme", Title: "Staff Engineer", Location: "Austin, TX", Description: jd},
			})
		}
		// Older job-board subject (not newest) that scans related-company employers.
		olderBoard := boardKey(t, "dc", "older")
		l.recs = append(l.recs, ledger.Record{
			Key: olderBoard, Status: posting.Live, Annotations: map[string]string{},
			FirstSeen: t1,
			Posting:   posting.Posting{Key: olderBoard, ATS: olderBoard.ATS(), Company: "Acme Systems", Title: "Staff Engineer", Location: "Austin, TX", Description: jd},
		})
		// Newest posting at an unrelated company so olderBoard is non-newest and deadline-bound.
		newest, err := posting.GreenhouseKey("globex", "newest")
		if err != nil {
			t.Fatal(err)
		}
		l.recs = append(l.recs, ledger.Record{
			Key: newest, Status: posting.Live, Annotations: map[string]string{},
			FirstSeen: t1.Add(time.Hour),
			Posting:   posting.Posting{Key: newest, ATS: newest.ATS(), Company: "Globex", Title: "Designer", Location: "Remote", Description: jd},
		})
		return l
	}

	t.Run("expired deadline reports partial completion", func(t *testing.T) {
		l := buildLedger(200)
		rep, err := AnnotateNearDuplicates(ctx, l, t1.Add(2*time.Hour), NearDupOptions{Deadline: -time.Second})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !rep.Partial {
			t.Fatalf("expected Partial=true on expired deadline, got %+v", rep)
		}
	})

	t.Run("cancelled context returns context.Canceled", func(t *testing.T) {
		l := buildLedger(200)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := AnnotateNearDuplicates(cctx, l, t1.Add(2*time.Hour), NearDupOptions{})
		if err != context.Canceled {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}
