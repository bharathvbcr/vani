package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

func TestNotesDeferredByBudget(t *testing.T) {
	cases := []struct {
		name string
		rec  ledger.Record
		want bool
	}{
		{"scored budget", ledger.Record{Status: posting.Scored, Annotations: map[string]string{AnnNotesDeferred: DeferBudget}}, true},
		{"digested budget", ledger.Record{Status: posting.Digested, Annotations: map[string]string{AnnNotesDeferred: DeferBudget}}, true},
		{"scored unknown", ledger.Record{Status: posting.Scored, Annotations: map[string]string{AnnNotesDeferred: DeferUnknownRelevance}}, false},
		{"digested unknown", ledger.Record{Status: posting.Digested, Annotations: map[string]string{AnnNotesDeferred: DeferUnknownRelevance}}, false},
		{"explained budget", ledger.Record{Status: posting.Explained, Annotations: map[string]string{AnnNotesDeferred: DeferBudget}}, false},
		{"dead budget", ledger.Record{Status: posting.Dead, Annotations: map[string]string{AnnNotesDeferred: DeferBudget}}, false},
		{"dropped budget", ledger.Record{Status: posting.Dropped, Annotations: map[string]string{AnnNotesDeferred: DeferBudget}}, false},
		{"scored empty", ledger.Record{Status: posting.Scored, Annotations: map[string]string{AnnNotesDeferred: ""}}, false},
		{"scored nil ann", ledger.Record{Status: posting.Scored}, false},
	}
	for _, tc := range cases {
		if got := NotesDeferredByBudget(tc.rec); got != tc.want {
			t.Errorf("%s: NotesDeferredByBudget = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMarkDigestedPreservesDeferBudgetAndBackfillExplainsInPlace(t *testing.T) {
	// Day 1: budget is spent, so Scored record gets AnnNotesDeferred = DeferBudget.
	gSpent := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: fakeSpend{err: decide.ErrBudget}, SpendKey: "notes"}
	r, ex, l, k := scoredRunner(t, 80, gSpent)
	if err := r.Advance(ctx, k); err != nil {
		t.Fatal(err)
	}
	if got := rec(t, l, k); got.Status != posting.Scored || got.Annotations[AnnNotesDeferred] != DeferBudget || ex.calls != 0 {
		t.Fatalf("day 1 after gate: status=%s ann=%v calls=%d", got.Status, got.Annotations, ex.calls)
	}

	// Same-day digest publishes the DeferBudget role and marks it Digested;
	// AnnNotesDeferred = DeferBudget must stay intact.
	if err := r.MarkDigested(ctx, []posting.Key{k}); err != nil {
		t.Fatal(err)
	}
	got := rec(t, l, k)
	if got.Status != posting.Digested || !NotesDeferredByBudget(got) {
		t.Fatalf("after MarkDigested: status=%s ann=%v", got.Status, got.Annotations)
	}

	// Same-day rerun while budget is still spent: CanBackfillNotes is false,
	// AdvanceableForNotesBudget excludes it, and even direct Advance writes nothing.
	if r.CanBackfillNotes(ctx) {
		t.Fatal("CanBackfillNotes = true while budget is spent")
	}
	if AdvanceableForNotesBudget(got, false) {
		t.Fatal("AdvanceableForNotesBudget(digested DeferBudget, false) = true, want false")
	}
	lastBefore := got.LastEvent
	if err := r.Advance(ctx, k); err != nil {
		t.Fatal(err)
	}
	if after := rec(t, l, k); !after.LastEvent.Equal(lastBefore) || ex.calls != 0 {
		t.Fatalf("same-day rerun thrashed ledger or called explainer: lastEvent=%v->%v calls=%d", lastBefore, after.LastEvent, ex.calls)
	}

	// Day 2: budget resets; CanBackfillNotes is true and AdvanceableForNotesBudget includes it.
	r.Notes = &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: fakeSpend{}, SpendKey: "notes"}
	if !r.CanBackfillNotes(ctx) {
		t.Fatal("CanBackfillNotes = false after budget reset")
	}
	if !AdvanceableForNotesBudget(got, true) {
		t.Fatal("AdvanceableForNotesBudget(digested DeferBudget, true) = false, want true")
	}
	if err := r.Advance(ctx, k); err != nil {
		t.Fatal(err)
	}
	got = rec(t, l, k)
	if got.Status != posting.Digested {
		t.Fatalf("after backfill: status = %s, want %s (must not revert to Explained)", got.Status, posting.Digested)
	}
	if got.Annotations[ledger.AnnExplanation] != "note" {
		t.Fatalf("after backfill: explanation = %q, want %q", got.Annotations[ledger.AnnExplanation], "note")
	}
	if got.Annotations[AnnNotesDeferred] != "" || NotesDeferredByBudget(got) {
		t.Fatalf("after backfill: AnnNotesDeferred not cleared: %v", got.Annotations)
	}
	if ex.calls != 1 {
		t.Fatalf("explainer calls = %d, want 1", ex.calls)
	}
}

func TestDigestedBackfillBelowFloorPreservesDigestedStatus(t *testing.T) {
	gSpent := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: fakeSpend{err: decide.ErrBudget}, SpendKey: "notes"}
	r, ex, l, k := scoredRunner(t, 80, gSpent)
	if err := r.Advance(ctx, k); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkDigested(ctx, []posting.Key{k}); err != nil {
		t.Fatal(err)
	}
	// Raise floor above record's relevance: gate should skip note while keeping Digested status.
	r.Notes = &NotesGate{MinRelevance: 95, Relevance: fromRank, Spend: fakeSpend{}, SpendKey: "notes"}
	if err := r.Advance(ctx, k); err != nil {
		t.Fatal(err)
	}
	got := rec(t, l, k)
	if got.Status != posting.Digested || got.Annotations[AnnNotesDeferred] != "" || got.Annotations[AnnNotesSkipped] == "" || ex.calls != 0 {
		t.Fatalf("after below-floor backfill: status=%s ann=%v calls=%d", got.Status, got.Annotations, ex.calls)
	}
}

func TestCorruptNotesBudgetFailsClosed(t *testing.T) {
	dir := t.TempDir()
	budgetPath := filepath.Join(dir, "jev-notes.json")
	cap, err := decide.NewDailyCap(budgetPath, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt the budget file on disk after initialization.
	if err := os.WriteFile(budgetPath, []byte("{corrupt json"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := &NotesGate{MinRelevance: 10, Relevance: fromRank, Spend: cap, SpendKey: "openrouter"}
	r, ex, l, k := scoredRunner(t, 80, g)
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: time.Now(), Key: k, Status: posting.Digested,
		Annotations: map[string]string{ledger.AnnRank: "80", AnnNotesDeferred: DeferBudget}}); err != nil {
		t.Fatal(err)
	}
	if g.HasBudget(context.Background()) {
		t.Fatal("HasBudget = true for corrupt budget file, want false (fail closed)")
	}
	if r.CanBackfillNotes(context.Background()) {
		t.Fatal("CanBackfillNotes = true for corrupt budget file, want false (fail closed)")
	}
	// Direct Advance must also fail closed without calling Explainer.
	err = r.Advance(context.Background(), k)
	if err == nil || errors.Is(err, decide.ErrBudget) {
		t.Fatalf("Advance on corrupt budget = %v, want non-ErrBudget error", err)
	}
	if ex.calls != 0 {
		t.Fatalf("explainer called %d times on corrupt budget, want 0", ex.calls)
	}
}
