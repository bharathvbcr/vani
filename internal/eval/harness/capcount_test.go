package harness

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/samecompany"
)

func capRecs(companies ...string) ([]posting.Key, map[posting.Key]ledger.Record) {
	keys := make([]posting.Key, len(companies))
	recs := make(map[posting.Key]ledger.Record, len(companies))
	for i, c := range companies {
		k := posting.Key("gh:test:" + string(rune('a'+i/26)) + string(rune('a'+i%26)))
		keys[i] = k
		recs[k] = ledger.Record{Key: k, Posting: posting.Posting{Company: c}}
	}
	return keys, recs
}

// A list that runs out of other companies' rows (as the New section does once
// the age cap withholds stale roles) must not count Diversify's unavoidable
// surplus as a capping failure.
func TestMaxCanonicalCompanyCountSkipsUnavoidableSurplus(t *testing.T) {
	// Diversify output for 2 other companies + 6 Birch rows, window 50, cap 3:
	// head = B B O B P (5 rows under cap), then the deferred Birch surplus.
	keys, recs := capRecs("Birch", "Birch", "Other", "Birch", "Pine", "Birch", "Birch", "Birch")
	co := samecompany.NewCompanies(nil)
	got, top, unavoidable := maxCanonicalCompanyCount(keys, nil, recs, co, jobinsight.DiversityWindow, 3)
	if got != 3 || unavoidable != 3 {
		t.Fatalf("max=%d (company %s) unavoidable=%d, want max 3 and 3 unavoidable surplus rows", got, top, unavoidable)
	}
}

// A surplus row ahead of a row from a company still under the cap is a real
// capping failure and is counted.
func TestMaxCanonicalCompanyCountCountsAvoidableSurplus(t *testing.T) {
	keys, recs := capRecs("Birch", "Birch", "Birch", "Birch", "Birch", "Other")
	co := samecompany.NewCompanies(nil)
	got, _, unavoidable := maxCanonicalCompanyCount(keys, nil, recs, co, jobinsight.DiversityWindow, 3)
	if got != 5 || unavoidable != 0 {
		t.Fatalf("max=%d unavoidable=%d, want 5 and 0", got, unavoidable)
	}
}

func TestMaxCanonicalCompanyCountEmptyAndWindow(t *testing.T) {
	co := samecompany.NewCompanies(nil)
	if got, top, u := maxCanonicalCompanyCount(nil, nil, nil, co, jobinsight.DiversityWindow, 3); got != 0 || top != "" || u != 0 {
		t.Fatalf("empty: %d %q %d", got, top, u)
	}
	// Rows beyond the window are not counted even when over the cap.
	keys, recs := capRecs("Other", "Birch", "Birch", "Birch", "Birch")
	if got, _, _ := maxCanonicalCompanyCount(keys, nil, recs, co, 2, 3); got != 1 {
		t.Fatalf("window 2: max=%d, want 1", got)
	}
}
