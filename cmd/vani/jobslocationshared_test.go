package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Exact company+title+location duplicates fold into one row of the ranked "new"
// view (jobinsight.Diversify), while same-title postings in distinct locations
// or remote scopes stay separate; the "all" view and the location filters still
// see every posting.
func TestJobsSameTitleFoldsInNewButLocationsStayFilterable(t *testing.T) {
	_, state := setup(t)
	fixedNow(t)
	l, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	for i, s := range []locSeed{
		{key: "gh:acme:1", where: "Las Cruces, New Mexico; El Paso, TX"},
		{key: "gh:acme:2", where: "Remote - US"},
		{key: "gh:acme:3", where: "London, United Kingdom"},
		{key: "gh:acme:4", where: "Remote (US)"},
	} {
		p := posting.Posting{Key: posting.Key(s.key), ATS: "gh", Company: "Acme", Title: "Engineer",
			URL: "https://boards.example.com/1", Location: s.where}
		e := ledger.Event{V: 1, At: jobsT0.Add(-time.Duration(i+1) * time.Hour), Key: p.Key, Status: posting.Explained, Posting: &p}
		if err := l.Append(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	n := listJSON(t)
	if !sameKeys(keys(n), "gh:acme:1 gh:acme:2 gh:acme:3") {
		t.Errorf("new view: %q, want distinct locations gh:acme:1 gh:acme:2 gh:acme:3", keys(n))
	}
	var remSimilar int
	for _, j := range n.Jobs {
		if j.Key == "gh:acme:2" {
			remSimilar = j.Similar
		} else if j.Similar != 0 {
			t.Errorf("new view: %s has similar %d, want 0", j.Key, j.Similar)
		}
	}
	if remSimilar != 1 {
		t.Errorf("new view: gh:acme:2 similar = %d, want 1 (folding gh:acme:4)", remSimilar)
	}
	if got := keys(listJSON(t, "--view", "all")); !sameKeys(got, "gh:acme:1 gh:acme:2 gh:acme:3 gh:acme:4") {
		t.Errorf("all view: %q", got)
	}
	if got := keys(listJSON(t, "--view", "all", "--state", "none")); !sameKeys(got, "gh:acme:2 gh:acme:3 gh:acme:4") {
		t.Errorf("--state none: %q", got)
	}
}
