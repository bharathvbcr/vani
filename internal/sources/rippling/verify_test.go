package rippling

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestTwoPhaseStaffVerifyAndPostFetchDrop(t *testing.T) {
	d := boardDoer([]string{"staff-drop", "staff-keep", "intern", "regular"}, nil)
	s, reps := bounded(t, d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		ClassifyListed: func(p posting.Posting) srcutil.ListedVerdict {
			switch {
			case strings.Contains(p.Title, "intern"):
				return srcutil.ListedDrop
			case strings.Contains(p.Title, "staff"):
				return srcutil.ListedDeferForDescription
			default:
				return srcutil.ListedKeep
			}
		},
		DropFetched: func(p posting.Posting) bool {
			return strings.HasSuffix(string(p.Key), ":staff-drop")
		},
	})
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	// Regular fetched first, then staff-drop and staff-keep; intern never fetched.
	urls := d.URLs()[1:] // skip list request
	if len(urls) != 3 || urls[0] != detailURL("regular") {
		t.Fatalf("detail URLs = %v, want regular first", urls)
	}
	if len(got) != 2 {
		t.Fatalf("emitted %d postings, want 2", len(got))
	}
	// Verify post-fetch drop is counted in Prefiltered, not Unlisted.
	if st := (*reps)[0]; st.Prefiltered != 2 || st.Unlisted != 0 || st.Fetched != 2 {
		t.Fatalf("stats = %+v, want Prefiltered=2 Unlisted=0 Fetched=2", st)
	}
}
