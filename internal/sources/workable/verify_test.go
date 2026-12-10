package workable

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestTwoPhaseStaffVerifyAndPostFetchDrop(t *testing.T) {
	ids := []string{"S001", "S002", "D001", "R001"}
	var st Stats
	_, d := newSource(replies(ids...))
	got, err := w4cBounded(d, Options{
		Stored: w4cNone,
		ClassifyListed: func(p posting.Posting) srcutil.ListedVerdict {
			switch {
			case strings.HasSuffix(p.Title, "D001"):
				return srcutil.ListedDrop
			case strings.HasSuffix(p.Title, "S001"), strings.HasSuffix(p.Title, "S002"):
				return srcutil.ListedDeferForDescription
			default:
				return srcutil.ListedKeep
			}
		},
		DropFetched: func(p posting.Posting) bool {
			return strings.HasSuffix(string(p.Key), ":s001")
		},
		Report: func(_ sources.Board, x Stats) { st = x },
	}).List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || w4cDetailRequests(d) != 3 {
		t.Fatalf("got %d postings, %d detail requests (stats=%+v)", len(got), w4cDetailRequests(d), st)
	}
	// Verify post-fetch drop is counted in Prefiltered, not Skipped.
	if st.Prefiltered != 2 || st.Skipped != 0 || st.Fetched != 2 {
		t.Fatalf("stats = %+v, want Prefiltered=2 Skipped=0 Fetched=2", st)
	}
}
