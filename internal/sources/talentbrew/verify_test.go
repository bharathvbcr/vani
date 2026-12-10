package talentbrew

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestTwoPhaseStaffVerifyAndPostFetchDrop(t *testing.T) {
	locs := []string{
		"https://jobs.intuit.com/job/new-york/staff-software-engineer/27595/102000000601",
		"https://jobs.intuit.com/job/new-york/staff-data-engineer/27595/102000000602",
		"https://jobs.intuit.com/job/san-diego/summer-intern-marketing/27595/102000000603",
		"https://jobs.intuit.com/job/austin/software-engineer/27595/102000000604",
	}
	d := siteDoer(locs, nil)
	s, reps, _ := newBounded(t, d, Options{
		Stored: storedNone,
		ClassifyListed: func(p posting.Posting) srcutil.ListedVerdict {
			switch {
			case strings.Contains(strings.ToLower(p.Title), "intern"):
				return srcutil.ListedDrop
			case strings.Contains(strings.ToLower(p.Title), "staff"):
				return srcutil.ListedDeferForDescription
			default:
				return srcutil.ListedKeep
			}
		},
		DropFetched: func(p posting.Posting) bool {
			return strings.HasSuffix(string(p.Key), ":102000000601")
		},
	})
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	// Regular software engineer (locs[3]) must be fetched before the two Staff rows.
	if pageRequests(d) != 3 || d.URLs()[upfront] != locs[3] {
		t.Fatalf("requests %v, want %s first", d.URLs()[upfront:], locs[3])
	}
	if len(got) != 2 {
		t.Fatalf("emitted %d postings, want 2", len(got))
	}
	if want := (Stats{Listed: 4, Fetched: 2, Prefiltered: 2}); (*reps)[0] != want {
		t.Fatalf("stats = %+v, want %+v", (*reps)[0], want)
	}
}
