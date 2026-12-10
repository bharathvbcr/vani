package jobvite

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestTwoPhaseStaffVerifyAndPostFetchDrop(t *testing.T) {
	d := site(t, fixture(t, "list.html"), fixtureIDs, nil)
	var reps []Stats
	seenNonAudit := 0
	s, err := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		ClassifyListed: func(p posting.Posting) srcutil.ListedVerdict {
			if strings.Contains(p.Title, "Audit") {
				return srcutil.ListedDrop
			}
			seenNonAudit++
			if seenNonAudit == 1 {
				return srcutil.ListedDeferForDescription
			}
			return srcutil.ListedKeep
		},
		DropFetched: func(p posting.Posting) bool {
			return true
		},
		Report: func(_ sources.Board, st Stats) { reps = append(reps, st) },
		Wait:   noWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	// 3 jobs in fixture: 1 ListedDrop (Audit), 1 Verify dropped post-fetch, 1 kept.
	if len(got) != 1 || len(reps) != 1 || reps[0].Prefiltered != 2 || reps[0].Fetched != 1 {
		t.Fatalf("got %d postings, reps %+v", len(got), reps)
	}
}
