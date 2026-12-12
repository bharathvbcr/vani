package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// Loosening or clearing a non-description exclusion with one corrupted evicted
// body must not abort ApplyExclusions: all drops and all readable reopens
// commit, the unreadable record stays untouched and is counted in
// BodyUnavailable, Reopened counts only committed reopens, and no extra Get
// calls happen before AppendBatch.
func TestApplyExclusionsNonDescReopenFallsBackOnUnavailableBody(t *testing.T) {
	dir := t.TempDir()
	base := reopenLedger(t, dir, nil)

	corruptIntern := ghPost(t, "1", "corrupted intern description token_alpha")
	corruptIntern.Title = "Software Engineer Intern"
	healthyIntern := ghPost(t, "2", "healthy intern description token_beta")
	healthyIntern.Title = "Data Science Intern"
	contractor := ghPost(t, "3", "contractor role description")
	contractor.Title = "Senior Contractor"

	if _, err := Reconcile(ctx, base, board, []posting.Posting{corruptIntern, healthyIntern, contractor}, t0); err != nil {
		t.Fatal(err)
	}
	dropInterns := DropPolicy{
		Exclude:                  excludeTitle("Intern"),
		ExcludeReadsDescriptions: func() bool { return false },
	}
	if ch, err := ApplyExclusions(ctx, base, t0.Add(time.Hour), dropInterns, nil, nil, nil); err != nil || len(ch.Drop) != 2 {
		t.Fatalf("initial drop: %+v (%v)", ch, err)
	}

	// Reopen ledger so both dropped records are evicted from memory.
	base = reopenLedger(t, dir, base)
	for _, k := range []posting.Key{corruptIntern.Key, healthyIntern.Key} {
		var found bool
		for _, r := range base.All() {
			if r.Key == k {
				found = true
				if !r.BodyEvicted || r.Status != posting.Dropped {
					t.Fatalf("setup %s: want evicted dropped record, got %+v", k, r)
				}
			}
		}
		if !found {
			t.Fatalf("setup: %s missing from ledger", k)
		}
	}

	// Corrupt corruptIntern's stored description on disk (same byte length to
	// trigger hash mismatch -> ledger.ErrBodyUnavailable).
	path := filepath.Join(dir, "events.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(raw, []byte("token_alpha"), []byte("XXXXXXXXXXX"), 1), 0o600); err != nil {
		t.Fatal(err)
	}

	// Replace the title exclusion: "Intern" is cleared (reopening both interns)
	// while "Contractor" is added (dropping contractor) in the same pass.
	cl := &getCountingLedger{Ledger: base}
	dropContractors := DropPolicy{
		Exclude:                  excludeTitle("Contractor"),
		ExcludeReadsDescriptions: func() bool { return false },
	}
	ch, err := ApplyExclusions(ctx, cl, t0.Add(2*time.Hour), dropContractors, nil, nil, nil)
	if err != nil {
		t.Fatalf("ApplyExclusions returned error: %v (ch=%+v)", err, ch)
	}
	if got := cl.gets.Load(); got != 0 {
		t.Fatalf("ApplyExclusions called Get %d times with ExcludeReadsDescriptions=false, want 0", got)
	}
	if len(ch.Drop) != 1 || ch.Drop[0].Key != contractor.Key {
		t.Fatalf("Drop = %+v, want [%s]", ch.Drop, contractor.Key)
	}
	if ch.BodyUnavailable != 1 {
		t.Fatalf("BodyUnavailable = %d, want 1", ch.BodyUnavailable)
	}
	if ch.Reopened != 1 {
		t.Fatalf("Reopened = %d, want 1 (only healthyIntern committed)", ch.Reopened)
	}
	if got := rec(t, base, contractor.Key); !Excluded(got) {
		t.Fatalf("contractor status=%s ann=%v, want Excluded", got.Status, got.Annotations)
	}
	if got := rec(t, base, healthyIntern.Key); got.Status != posting.Live || got.BodyEvicted || got.Posting.Description != healthyIntern.Description {
		t.Fatalf("healthyIntern = %+v, want Live with restored description", got)
	}
	if got := rec(t, base, corruptIntern.Key); !Excluded(got) {
		t.Fatalf("corruptIntern status=%s ann=%v, want untouched Excluded", got.Status, got.Annotations)
	}

	// Re-running is idempotent: already dropped and already reopened records are
	// not touched again, and the unreadable record is still skipped and counted.
	ch2, err := ApplyExclusions(ctx, cl, t0.Add(3*time.Hour), dropContractors, nil, nil, nil)
	if err != nil || len(ch2.Drop) != 0 || ch2.Reopened != 0 || ch2.BodyUnavailable != 1 {
		t.Fatalf("second pass: %+v (%v), want 0 drop, 0 reopened, 1 unavailable", ch2, err)
	}
}

type hookLedger struct {
	ledger.Ledger
	onBatch  func(context.Context, []ledger.Event) error
	onAppend func(context.Context, ledger.Event) error
}

func (h *hookLedger) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	if h.onBatch != nil {
		return h.onBatch(ctx, evs)
	}
	return h.Ledger.AppendBatch(ctx, evs)
}

func (h *hookLedger) Append(ctx context.Context, e ledger.Event) error {
	if h.onAppend != nil {
		return h.onAppend(ctx, e)
	}
	return h.Ledger.Append(ctx, e)
}

// Non-ErrBodyUnavailable errors and context cancellation must abort
// ApplyExclusions immediately without swallowing errors or retrying on non-body
// batch failures.
func TestApplyExclusionsFallbackStopsOnNonBodyErrorAndCancel(t *testing.T) {
	setupDropped := func(t *testing.T, n int) (*ledger.File, []posting.Key) {
		t.Helper()
		l := openLedger(t)
		ps := make([]posting.Posting, n)
		keys := make([]posting.Key, n)
		for i := range n {
			p := ghPost(t, fmt.Sprint(i+1), fmt.Sprintf("intern jd %d", i+1))
			p.Title = fmt.Sprintf("Software Engineer Intern %d", i+1)
			ps[i] = p
			keys[i] = p.Key
		}
		if _, err := Reconcile(ctx, l, board, ps, t0); err != nil {
			t.Fatal(err)
		}
		p := DropPolicy{
			Exclude:                  excludeTitle("Intern"),
			ExcludeReadsDescriptions: func() bool { return false },
		}
		if ch, err := ApplyExclusions(ctx, l, t0.Add(time.Hour), p, nil, nil, nil); err != nil || len(ch.Drop) != n {
			t.Fatalf("setup drop: %+v (%v)", ch, err)
		}
		return l, keys
	}

	t.Run("non-body batch error aborts without single-event fallback", func(t *testing.T) {
		l, keys := setupDropped(t, 2)
		appendCalls := 0
		hl := &hookLedger{
			Ledger: l,
			onBatch: func(context.Context, []ledger.Event) error {
				return ledger.ErrClosed
			},
			onAppend: func(ctx context.Context, e ledger.Event) error {
				appendCalls++
				return l.Append(ctx, e)
			},
		}
		ch, err := ApplyExclusions(ctx, hl, t0.Add(2*time.Hour), DropPolicy{}, nil, nil, nil)
		if !errors.Is(err, ledger.ErrClosed) {
			t.Fatalf("err = %v, want ErrClosed", err)
		}
		if appendCalls != 0 || ch.Reopened != 0 || ch.BodyUnavailable != 0 {
			t.Fatalf("appendCalls=%d ch=%+v, want 0 fallback calls and 0 reopened", appendCalls, ch)
		}
		for _, k := range keys {
			if rec(t, l, k).Status != posting.Dropped {
				t.Fatalf("%s reopened despite ErrClosed", k)
			}
		}
	})

	t.Run("non-body error during single-event fallback aborts immediately", func(t *testing.T) {
		l, keys := setupDropped(t, 3)
		appendCalls := 0
		hl := &hookLedger{
			Ledger: l,
			onBatch: func(context.Context, []ledger.Event) error {
				return fmt.Errorf("ledger: reopening %s: %w", keys[1], ledger.ErrBodyUnavailable)
			},
			onAppend: func(ctx context.Context, e ledger.Event) error {
				appendCalls++
				if appendCalls == 2 {
					return errDiskFull
				}
				return l.Append(ctx, e)
			},
		}
		ch, err := ApplyExclusions(ctx, hl, t0.Add(2*time.Hour), DropPolicy{}, nil, nil, nil)
		if !errors.Is(err, errDiskFull) {
			t.Fatalf("err = %v, want errDiskFull", err)
		}
		if ch.Reopened != 1 || ch.BodyUnavailable != 0 || appendCalls != 2 {
			t.Fatalf("ch=%+v appendCalls=%d, want Reopened=1 BodyUnavailable=0 appendCalls=2", ch, appendCalls)
		}
	})

	t.Run("context cancellation during single-event fallback aborts immediately", func(t *testing.T) {
		l, keys := setupDropped(t, 3)
		cctx, cancel := context.WithCancel(ctx)
		appendCalls := 0
		hl := &hookLedger{
			Ledger: l,
			onBatch: func(context.Context, []ledger.Event) error {
				return fmt.Errorf("ledger: reopening %s: %w", keys[1], ledger.ErrBodyUnavailable)
			},
			onAppend: func(ctx context.Context, e ledger.Event) error {
				appendCalls++
				if err := l.Append(ctx, e); err != nil {
					return err
				}
				cancel()
				return nil
			},
		}
		ch, err := ApplyExclusions(cctx, hl, t0.Add(2*time.Hour), DropPolicy{}, nil, nil, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if ch.Reopened != 1 || appendCalls != 1 {
			t.Fatalf("ch=%+v appendCalls=%d, want Reopened=1 appendCalls=1", ch, appendCalls)
		}
	})

	t.Run("cancellation on the last fallback append is not reported as success", func(t *testing.T) {
		l, keys := setupDropped(t, 1)
		cctx, cancel := context.WithCancel(ctx)
		hl := &hookLedger{
			Ledger: l,
			onBatch: func(context.Context, []ledger.Event) error {
				return fmt.Errorf("ledger: reopening %s: %w", keys[0], ledger.ErrBodyUnavailable)
			},
			onAppend: func(context.Context, ledger.Event) error {
				cancel()
				return fmt.Errorf("ledger: reopening %s: %w", keys[0], ledger.ErrBodyUnavailable)
			},
		}
		_, err := ApplyExclusions(cctx, hl, t0.Add(2*time.Hour), DropPolicy{}, nil, nil, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

// When a description exclusion is active and an evicted body becomes
// unavailable between the pre-check hydration and AppendBatch, the fallback
// catches ErrBodyUnavailable at write time and accumulates BodyUnavailable.
func TestApplyExclusionsDescRuleFallbackOnWriteTimeUnavailableBody(t *testing.T) {
	dir := t.TempDir()
	base := reopenLedger(t, dir, nil)

	precheckBad := ghPost(t, "1", "requires relocation to Mercury")
	writeTimeBad := ghPost(t, "2", "requires relocation to Venus")
	healthy := ghPost(t, "3", "requires relocation to Saturn")

	if _, err := Reconcile(ctx, base, board, []posting.Posting{precheckBad, writeTimeBad, healthy}, t0); err != nil {
		t.Fatal(err)
	}
	dropReloc := DropPolicy{
		Exclude:                  descExclude("relocation"),
		ExcludeReadsDescriptions: func() bool { return true },
	}
	if ch, err := ApplyExclusions(ctx, base, t0.Add(time.Hour), dropReloc, nil, nil, nil); err != nil || len(ch.Drop) != 3 {
		t.Fatalf("initial drop: %+v (%v)", ch, err)
	}
	base = reopenLedger(t, dir, base)

	// Corrupt precheckBad on disk so ledger.Full catches it during pre-check.
	path := filepath.Join(dir, "events.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(raw, []byte("Mercury"), []byte("XXXXXXX"), 1), 0o600); err != nil {
		t.Fatal(err)
	}

	// Simulate writeTimeBad becoming unavailable only when AppendBatch/Append runs.
	hl := &hookLedger{
		Ledger: base,
		onBatch: func(ctx context.Context, evs []ledger.Event) error {
			for _, e := range evs {
				if e.Key == writeTimeBad.Key {
					return fmt.Errorf("ledger: reopening %s: %w", e.Key, ledger.ErrBodyUnavailable)
				}
			}
			return base.AppendBatch(ctx, evs)
		},
		onAppend: func(ctx context.Context, e ledger.Event) error {
			if e.Key == writeTimeBad.Key {
				return fmt.Errorf("ledger: reopening %s: %w", e.Key, ledger.ErrBodyUnavailable)
			}
			return base.Append(ctx, e)
		},
	}

	loosen := DropPolicy{
		Exclude:                  descExclude("nomatch"),
		ExcludeReadsDescriptions: func() bool { return true },
	}
	ch, err := ApplyExclusions(ctx, hl, t0.Add(2*time.Hour), loosen, nil, nil, nil)
	if err != nil {
		t.Fatalf("ApplyExclusions returned error: %v (ch=%+v)", err, ch)
	}
	if ch.BodyUnavailable != 2 || ch.Reopened != 1 {
		t.Fatalf("ch=%+v, want BodyUnavailable=2 Reopened=1", ch)
	}
	if got := rec(t, base, healthy.Key); got.Status != posting.Live || got.BodyEvicted {
		t.Fatalf("healthy = %+v, want Live", got)
	}
	if got := rec(t, base, precheckBad.Key); !Excluded(got) {
		t.Fatalf("precheckBad = %+v, want Excluded", got)
	}
	if got := rec(t, base, writeTimeBad.Key); !Excluded(got) {
		t.Fatalf("writeTimeBad = %+v, want Excluded", got)
	}
}
