package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestEmptyDescriptionFastTracksNotesGate(t *testing.T) {
	errSpendCalled := errors.New("spend cap must not be consulted for empty_description")
	for _, tc := range []struct {
		name string
		desc string
		rel  func(ledger.Record) (float64, bool)
	}{
		{"blank desc unknown relevance", "", func(ledger.Record) (float64, bool) { return 0, false }},
		{"sub-threshold desc unknown relevance", "short", func(ledger.Record) (float64, bool) { return 0, false }},
		{"sub-threshold desc below floor", "short", func(ledger.Record) (float64, bool) { return 15, true }},
		{"sub-threshold desc above floor", "short", func(ledger.Record) (float64, bool) { return 90, true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			p := dupPost(t, "1", "Remote", tc.desc)
			reconcileFunnel(t, l, p)
			tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
			ex := &countExplainer{}
			gate := &NotesGate{
				MinRelevance: 40,
				Relevance:    tc.rel,
				Spend:        fakeSpend{err: errSpendCalled},
				SpendKey:     "notes",
			}
			r := newRunner(l, tr, Funnel{MinDescriptionRunes: 20, FailOpen: &FailOpen{}, Notes: gate})
			r.Explainer = ex
			if err := r.Advance(ctx, p.Key); err != nil {
				t.Fatalf("Advance: %v", err)
			}
			if tr.calls != 0 {
				t.Fatalf("Triager calls = %d, want 0", tr.calls)
			}
			if ex.calls != 0 {
				t.Fatalf("Explainer calls = %d, want 0", ex.calls)
			}
			got := rec(t, l, p.Key)
			if got.Status != posting.Explained {
				t.Fatalf("status = %s, want %s", got.Status, posting.Explained)
			}
			if got.Annotations[AnnTriageSkipped] != CauseEmptyDescription {
				t.Fatalf("triage.skipped = %q, want %q", got.Annotations[AnnTriageSkipped], CauseEmptyDescription)
			}
			if got.Annotations[ledger.AnnTriageUnsure] != "" {
				t.Fatalf("triage.unsure = %q, want empty", got.Annotations[ledger.AnnTriageUnsure])
			}
			if got.Annotations[AnnNotesSkipped] == "" {
				t.Fatalf("notes.skipped is empty: %v", got.Annotations)
			}
			if got.Annotations[AnnNotesDeferred] != "" {
				t.Fatalf("notes.deferred = %q, want empty", got.Annotations[AnnNotesDeferred])
			}
			if c := gate.Counts(); c != (NotesCounts{}) {
				t.Fatalf("gate counts = %+v, want zero", c)
			}
		})
	}
}

func TestExistingScoredSkippedRecordAdvancesToExplained(t *testing.T) {
	l := openLedger(t)
	p := dupPost(t, "1", "Remote", "")
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Scored, Posting: &p,
		Annotations: map[string]string{
			AnnTriageSkipped:       CauseEmptyDescription,
			ledger.AnnTriageUnsure: "description empty or too short to read; triage skipped, kept unread",
			AnnNotesDeferred:       DeferUnknownRelevance,
		},
	}); err != nil {
		t.Fatal(err)
	}
	tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
	ex := &countExplainer{}
	gate := &NotesGate{
		MinRelevance: 40,
		Relevance:    func(ledger.Record) (float64, bool) { return 0, false },
	}
	r := newRunner(l, tr, Funnel{MinDescriptionRunes: 20, Notes: gate})
	r.Explainer = ex
	if err := r.Advance(ctx, p.Key); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if tr.calls != 0 || ex.calls != 0 {
		t.Fatalf("calls triager=%d explainer=%d, want 0/0", tr.calls, ex.calls)
	}
	got := rec(t, l, p.Key)
	if got.Status != posting.Explained {
		t.Fatalf("status = %s, want %s", got.Status, posting.Explained)
	}
	if got.Annotations[AnnNotesSkipped] == "" || got.Annotations[AnnNotesDeferred] != "" {
		t.Fatalf("annotations = %v", got.Annotations)
	}
}

func TestSkippedPostingReopensWhenFullDescriptionArrives(t *testing.T) {
	l := openLedger(t)
	p := dupPost(t, "1", "Remote", "")
	reconcileFunnel(t, l, p)

	tr := &seqTriager{answers: []decide.Answer{okAns("remote", 0.99)}}
	ex := &countExplainer{}
	gate := &NotesGate{
		MinRelevance: 40,
		Relevance:    fromRank,
	}
	now := t0.Add(time.Minute)
	r := newRunner(l, tr, Funnel{MinDescriptionRunes: 20, FailOpen: &FailOpen{}, Notes: gate})
	r.Scorer = logScorer{cov: 80}
	r.Explainer = ex
	r.Now = func() time.Time { return now }

	if err := r.Advance(ctx, p.Key); err != nil {
		t.Fatalf("first Advance: %v", err)
	}
	if tr.calls != 0 || ex.calls != 0 {
		t.Fatalf("first run calls triager=%d explainer=%d, want 0/0", tr.calls, ex.calls)
	}
	got := rec(t, l, p.Key)
	if got.Status != posting.Explained || got.Annotations[AnnTriageSkipped] != CauseEmptyDescription || got.Annotations[AnnNotesSkipped] == "" {
		t.Fatalf("after first run: status=%s ann=%v", got.Status, got.Annotations)
	}

	// Board later publishes the full description; Reconcile reopens to Live.
	pFull := dupPost(t, "1", "Remote", longDesc)
	now = now.Add(time.Hour)
	if _, err := Reconcile(context.Background(), l, board, []posting.Posting{pFull}, now); err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	if reopened := rec(t, l, p.Key); reopened.Status != posting.Live {
		t.Fatalf("reopened status = %s, want %s", reopened.Status, posting.Live)
	}

	now = now.Add(time.Minute)
	if err := r.Advance(ctx, p.Key); err != nil {
		t.Fatalf("second Advance: %v", err)
	}
	if tr.calls != 1 || ex.calls != 1 {
		t.Fatalf("second run calls triager=%d explainer=%d, want 1/1", tr.calls, ex.calls)
	}
	got = rec(t, l, p.Key)
	if got.Status != posting.Explained {
		t.Fatalf("final status = %s, want %s", got.Status, posting.Explained)
	}
	if got.Annotations[AnnTriageSkipped] != "" || got.Annotations[AnnNotesSkipped] != "" || got.Annotations[AnnNotesDeferred] != "" {
		t.Fatalf("stale skip/defer annotations remain: %v", got.Annotations)
	}
	if got.Annotations[ledger.AnnExplanation] == "" {
		t.Fatalf("missing explanation after full description arrived: %v", got.Annotations)
	}
}
