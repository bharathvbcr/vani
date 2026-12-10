package smartrecruiters

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestTwoPhaseStaffVerifyAndPostFetchDrop(t *testing.T) {
	a := board(4)
	// Row 0: Verify & dropped post-fetch; Row 1: Verify & kept post-fetch;
	// Row 2: ListedDrop (never fetched); Row 3: ListedKeep (fetched first).
	var stats Stats
	var dropFetchedSeen []string
	s := src(t, a.doer(), &Options{
		ClassifyListed: func(p posting.Posting) srcutil.ListedVerdict {
			switch p.Title {
			case "Role " + idOf(0), "Role " + idOf(1):
				return srcutil.ListedDeferForDescription
			case "Role " + idOf(2):
				return srcutil.ListedDrop
			default:
				return srcutil.ListedKeep
			}
		},
		DropFetched: func(p posting.Posting) bool {
			dropFetchedSeen = append(dropFetchedSeen, p.Title)
			return strings.HasSuffix(p.Title, idOf(0))
		},
		Report: func(_ sources.Board, st Stats) { stats = st },
	})
	got, err := s.List(context.Background(), srBoard())
	if err != nil {
		t.Fatal(err)
	}
	// Regular row 3 must be fetched before Verify rows 0 and 1; row 2 never fetched.
	fetched := a.fetchedIDs()
	if len(fetched) != 3 || fetched[0] != idOf(3) {
		t.Fatalf("fetched order = %v, want [%s, %s, %s]", fetched, idOf(3), idOf(0), idOf(1))
	}
	if len(got) != 2 || len(dropFetchedSeen) != 2 {
		t.Fatalf("got %d postings, dropFetchedSeen %v", len(got), dropFetchedSeen)
	}
	if stats.Prefiltered != 2 || stats.Fetched != 2 || stats.Listed != 4 {
		t.Fatalf("stats = %+v, want Prefiltered=2 Fetched=2 Listed=4", stats)
	}
}
