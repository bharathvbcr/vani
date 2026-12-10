package pipeline

import (
	"strconv"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// fromRank is a stand-in relevance reader for the gate tests: the rank
// annotation, with zero or missing read as not computable.
func fromRank(r ledger.Record) (float64, bool) {
	v, err := strconv.ParseFloat(r.Annotations[ledger.AnnRank], 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

// The gate reads the injected relevance, never the coverage: a posting whose
// DevPrism coverage is exactly 0 still gets a note when its relevance clears
// the floor, and is explained (not deferred) when it does not.
func TestNotesGateKeysOnRelevanceNotCoverage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rel    func(ledger.Record) (float64, bool)
		status posting.Status
		calls  int
		defer_ string
	}{
		{"relevance above floor despite coverage 0", func(ledger.Record) (float64, bool) { return 55, true }, posting.Explained, 1, ""},
		{"relevance below floor despite coverage 0", func(ledger.Record) (float64, bool) { return 20, true }, posting.Explained, 0, ""},
		{"relevance not computable", func(ledger.Record) (float64, bool) { return 0, false }, posting.Scored, 0, DeferUnknownRelevance},
		{"no reader", nil, posting.Scored, 0, DeferUnknownRelevance},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &NotesGate{MinRelevance: 40, Relevance: tc.rel}
			r, ex, l, k := scoredRunner(t, 0, g) // coverage 0, the suspected parse-failure signature
			if err := r.Advance(ctx, k); err != nil {
				t.Fatal(err)
			}
			got := rec(t, l, k)
			if got.Status != tc.status || ex.calls != tc.calls || got.Annotations[AnnNotesDeferred] != tc.defer_ {
				t.Fatalf("status %s calls %d ann %v", got.Status, ex.calls, got.Annotations)
			}
		})
	}
}

func TestNotesDeferredByBudget(t *testing.T) {
	for _, tc := range []struct {
		name           string
		rec            ledger.Record
		wantDeferred   bool
		wantByBudget   bool
	}{
		{
			name:         "scored deferred by budget",
			rec:          ledger.Record{Status: posting.Scored, Annotations: map[string]string{AnnNotesDeferred: DeferBudget}},
			wantDeferred: true,
			wantByBudget: true,
		},
		{
			name:         "scored deferred by unknown relevance",
			rec:          ledger.Record{Status: posting.Scored, Annotations: map[string]string{AnnNotesDeferred: DeferUnknownRelevance}},
			wantDeferred: true,
			wantByBudget: false,
		},
		{
			name:         "scored deferred by other reason",
			rec:          ledger.Record{Status: posting.Scored, Annotations: map[string]string{AnnNotesDeferred: "other"}},
			wantDeferred: true,
			wantByBudget: false,
		},
		{
			name:         "scored not deferred empty",
			rec:          ledger.Record{Status: posting.Scored, Annotations: map[string]string{AnnNotesDeferred: ""}},
			wantDeferred: false,
			wantByBudget: false,
		},
		{
			name:         "scored nil annotations",
			rec:          ledger.Record{Status: posting.Scored},
			wantDeferred: false,
			wantByBudget: false,
		},
		{
			name:         "live with budget annotation",
			rec:          ledger.Record{Status: posting.Live, Annotations: map[string]string{AnnNotesDeferred: DeferBudget}},
			wantDeferred: false,
			wantByBudget: false,
		},
		{
			name:         "explained with budget annotation",
			rec:          ledger.Record{Status: posting.Explained, Annotations: map[string]string{AnnNotesDeferred: DeferBudget}},
			wantDeferred: false,
			wantByBudget: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NotesDeferred(tc.rec); got != tc.wantDeferred {
				t.Errorf("NotesDeferred = %v, want %v", got, tc.wantDeferred)
			}
			if got := NotesDeferredByBudget(tc.rec); got != tc.wantByBudget {
				t.Errorf("NotesDeferredByBudget = %v, want %v", got, tc.wantByBudget)
			}
		})
	}
}
