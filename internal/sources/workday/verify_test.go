package workday

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestTwoPhaseStaffVerifyAndFloodBudget(t *testing.T) {
	// Flood board past MaxDetails: many Staff rows listed BEFORE regular fresh rows.
	// Regular fresh rows must claim detail budget ahead of Verify rows, and fetched
	// Verify rows are dropped post-fetch when DropFetched returns true.
	const staffFlood = MaxDetails + 10
	const regularCount = 5
	var jobs []fakeJob
	for i := 0; i < staffFlood; i++ {
		jobs = append(jobs, fakeJob{
			req:   1000 + i,
			title: fmt.Sprintf("Staff Engineer %d", i),
			path:  fmt.Sprintf("/job/SF/Staff-Engineer-%d_R%d", i, 1000+i),
		})
	}
	for i := 0; i < regularCount; i++ {
		jobs = append(jobs, fakeJob{
			req:   5000 + i,
			title: fmt.Sprintf("Software Engineer %d", i),
			path:  fmt.Sprintf("/job/SF/Software-Engineer-%d_R%d", i, 5000+i),
		})
	}
	// One listing-time drop row that must never be fetched.
	jobs = append(jobs, fakeJob{
		req:   9999,
		title: "Summer Intern",
		path:  "/job/SF/Summer-Intern_R9999",
	})

	fb := &fakeBoard{jobs: jobs}
	var st Stats
	s, _ := fakeSource(fb, &Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		ClassifyListed: func(p posting.Posting) srcutil.ListedVerdict {
			switch {
			case strings.Contains(p.Title, "Intern"):
				return srcutil.ListedDrop
			case strings.HasPrefix(p.Title, "Staff"):
				return srcutil.ListedDeferForDescription
			default:
				return srcutil.ListedKeep
			}
		},
		DropFetched: func(p posting.Posting) bool {
			// Keep Staff Engineer 0 (simulating a <7-year mis-titled role); drop all other Staff rows.
			return strings.HasPrefix(p.Title, "Staff") && p.Title != "Staff Engineer 0"
		},
		Report: func(_ sources.Board, x Stats) { st = x },
	})
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if fb.gets != MaxDetails {
		t.Fatalf("detail requests = %d, want MaxDetails=%d", fb.gets, MaxDetails)
	}
	// All 5 regular rows + 1 mis-titled staff row (Staff Engineer 0) must be emitted.
	if len(got) != regularCount+1 {
		t.Fatalf("emitted %d postings, want %d (stats=%+v)", len(got), regularCount+1, st)
	}
	wantDeferred := staffFlood + regularCount - MaxDetails
	wantPrefiltered := 1 + (MaxDetails - regularCount - 1)
	if st.Deferred != wantDeferred || st.Prefiltered != wantPrefiltered || st.Fetched != regularCount+1 {
		t.Fatalf("stats = %+v, want Deferred=%d Prefiltered=%d Fetched=%d", st, wantDeferred, wantPrefiltered, regularCount+1)
	}
}
