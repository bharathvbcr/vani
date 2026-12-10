package main

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// The footer counts deferred and budget-pending notes only for roles the digest
// could list. The listing excludes a Hidden role and nothing else, so an Applied
// role still counts, and so does a Saved or unmarked one.
func TestW4aNotesDeferredCountFollowsListingMarkRule(t *testing.T) {
	mk := func(k posting.Key, reason string) ledger.Record {
		return ledger.Record{
			Key: k, Status: posting.Scored,
			Annotations: map[string]string{pipeline.AnnNotesDeferred: reason},
		}
	}
	budgetRecs := []ledger.Record{
		mk("gh:a:none", pipeline.DeferBudget),
		mk("gh:a:applied", pipeline.DeferBudget),
		mk("gh:a:hidden", pipeline.DeferBudget),
		mk("gh:a:saved", pipeline.DeferBudget),
	}
	unknownRecs := []ledger.Record{
		mk("gh:a:none", pipeline.DeferUnknownRelevance),
		mk("gh:a:applied", pipeline.DeferUnknownRelevance),
		mk("gh:a:hidden", pipeline.DeferUnknownRelevance),
		mk("gh:a:saved", pipeline.DeferUnknownRelevance),
	}
	m := map[posting.Key]marks.Mark{
		"gh:a:applied": marks.Applied,
		"gh:a:hidden":  marks.Hidden,
		"gh:a:saved":   marks.Saved,
	}
	day := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	if c := countsFor(budgetRecs, m, day, time.UTC); c.NotesPending != 3 || c.NotesDeferred != 0 {
		t.Fatalf("budget counts = (pending=%d, deferred=%d), want (3, 0)", c.NotesPending, c.NotesDeferred)
	}
	if c := countsFor(budgetRecs, nil, day, time.UTC); c.NotesPending != 4 || c.NotesDeferred != 0 {
		t.Fatalf("budget counts with no marks = (pending=%d, deferred=%d), want (4, 0)", c.NotesPending, c.NotesDeferred)
	}
	if c := countsFor(unknownRecs, m, day, time.UTC); c.NotesDeferred != 3 || c.NotesPending != 0 {
		t.Fatalf("unknown counts = (pending=%d, deferred=%d), want (0, 3)", c.NotesPending, c.NotesDeferred)
	}
	if c := countsFor(unknownRecs, nil, day, time.UTC); c.NotesDeferred != 4 || c.NotesPending != 0 {
		t.Fatalf("unknown counts with no marks = (pending=%d, deferred=%d), want (0, 4)", c.NotesPending, c.NotesDeferred)
	}
}
