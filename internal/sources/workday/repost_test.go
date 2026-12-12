package workday

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// A reposted posting is listed under its path plus "-1", so it matches no
// stored path and is planned as a new row. When its detail times out, leaving
// it out would age the stored posting of the same requisition as absent, so the
// stored posting its path names is listed in its place, seen now, as a stored
// row's missed re-read is. (Until 2026-12-04 the board failed instead, which
// kept the posting too but lost the board's whole listing.)
func TestATimedOutRepostKeepsTheStoredPosting(t *testing.T) {
	fb := missBoard(30)
	stored := storedJobs(fb, append([]int{0}, rangeIdx(10, 30)...)...) // under job 0's original path
	fb.jobs[0].path += "-1"
	opts := func() *Options { return &Options{Stored: func(sources.Board) []posting.Posting { return stored }} }

	// Control: the repost's detail answers, so the board does.
	if got, err := missSource(fb.handle, opts()).List(missNoRetry(), board); err != nil || !hasReq(got, fb.jobs[0].req) {
		t.Fatalf("control: %d postings, %v", len(got), err)
	}

	var st Stats
	o := opts()
	o.Report = func(_ sources.Board, x Stats) { st = x }
	got, err := missSource(failDetails(fb, missTimeout, 0), o).List(missNoRetry(), board)
	if err != nil {
		t.Fatalf("a timed-out repost failed the board: %v", err)
	}
	if st.Unanswered != 1 || len(got) != 30 {
		t.Fatalf("stats %+v, %d postings; want 1 unanswered and all 30 listed", st, len(got))
	}
	p, ok := byReq(got, fb.jobs[0].req)
	if !ok || p.Title != "stored "+fb.jobs[0].title || !p.SeenAt.Equal(fixedNow) {
		t.Fatalf("repost listed as %+v (found %v), want the stored posting seen now", p, ok)
	}
}

// A repost the plan defers past the request cap is the same hole: it was left
// out with no request at all.
func TestADeferredRepostFailsTheBoardInsteadOfAgingTheStoredPosting(t *testing.T) {
	n := MaxDetails + 5
	fb := missBoard(n)
	last := n - 1 // listed last, so among the deferred new rows
	stored := storedJobs(fb, last)
	opts := func() *Options { return &Options{Stored: func(sources.Board) []posting.Posting { return stored }} }

	// Control: listed under its stored path, the same board defers its new rows
	// and answers.
	var st Stats
	o := opts()
	o.Report = func(_ sources.Board, x Stats) { st = x }
	if got, err := missSource(fb.handle, o).List(missNoRetry(), board); err != nil || st.Deferred == 0 || !hasReq(got, fb.jobs[last].req) {
		t.Fatalf("control: %d postings, stats %+v, %v", len(got), st, err)
	}

	fb.jobs[last].path += "-1"
	got, err := missSource(fb.handle, opts()).List(missNoRetry(), board)
	if err == nil || got != nil {
		t.Fatalf("%d postings, %v; want the board to fail", len(got), err)
	}
	if !strings.Contains(err.Error(), "deferred") || !strings.Contains(err.Error(), "repost") {
		t.Fatalf("err = %v, want the deferred-repost refusal", err)
	}
}

// failOnce serves h, except that the first request for url times out.
func failOnce(h func(srctest.Request) (srctest.Reply, bool), url string) (func(srctest.Request) (srctest.Reply, bool), *int) {
	asked := 0
	return func(r srctest.Request) (srctest.Reply, bool) {
		if r.Method == "GET" && r.URL == url {
			if asked++; asked == 1 {
				return missTimeout, true
			}
		}
		return h(r)
	}, &asked
}

// A detail that times out once and answers on the retry is a Fetched row, not
// an Unanswered one.
func TestADetailThatAnswersOnTheRetryIsFetched(t *testing.T) {
	t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))
	fb := missBoard(30)
	p, _ := escapePath(fb.jobs[5].path)
	h, asked := failOnce(fb.handle, siteURL+p)
	var st Stats
	s := missSource(h, &Options{
		Stored: func(sources.Board) []posting.Posting { return storedJobs(fb, rangeIdx(10, 30)...) },
		Report: func(_ sources.Board, x Stats) { st = x },
	})
	got, err := s.List(srcutil.WithRetryBudget(context.Background(), time.Minute), board)
	if err != nil {
		t.Fatal(err)
	}
	if *asked != 2 || st.Unanswered != 0 || st.Fetched != 10 || len(got) != 30 || !hasReq(got, fb.jobs[5].req) {
		t.Fatalf("asked %d times, stats %+v, %d postings", *asked, st, len(got))
	}
}

// DropListed only applies to genuinely new rows. A stored posting listed under
// a reposted ("-1") or relocated path must still be fetched (even when marked
// Unusable), while an unmatched new row is still prefiltered.
func TestDropListedDoesNotDropRepostedOrMovedStoredPostings(t *testing.T) {
	fb := missBoard(30)
	// Jobs 0 (reposted + unusable), 1 (moved), and 3..29 (unchanged) are stored;
	// job 2 is a brand-new control row that DropListed must still drop.
	storedIdx := append([]int{0, 1}, rangeIdx(3, 30)...)
	stored := storedJobs(fb, storedIdx...)
	stored[0].Description = ""
	unusable := stored[0].Key
	fb.jobs[0].path += "-1"
	moveJob(fb, 1)

	var st Stats
	s := missSource(fb.handle, &Options{
		Stored:     func(sources.Board) []posting.Posting { return stored },
		Unusable:   func(k posting.Key) bool { return k == unusable },
		DropListed: func(posting.Posting) bool { return true },
		Report:     func(_ sources.Board, x Stats) { st = x },
	})
	got, err := s.List(missNoRetry(), board)
	if err != nil {
		t.Fatalf("DropListed on reposted/moved stored rows failed: %v", err)
	}
	if st.Prefiltered != 1 || st.Fetched != 2 || len(got) != 29 {
		t.Fatalf("stats %+v, %d postings; want Prefiltered=1, Fetched=2, 29 postings", st, len(got))
	}
	if hasReq(got, fb.jobs[2].req) {
		t.Fatal("control new row was not dropped by DropListed")
	}
	reposted, ok := byReq(got, fb.jobs[0].req)
	if !ok || strings.TrimSpace(reposted.Description) == "" || reposted.Description == "stored text" || !strings.HasSuffix(reposted.URL, "-1") {
		t.Fatalf("reposted unusable row listed as %+v (found %v), want fetched detail at repost path", reposted, ok)
	}
	moved, ok := byReq(got, fb.jobs[1].req)
	if !ok || moved.Title == "stored "+fb.jobs[1].title || !strings.Contains(moved.URL, "US-MA-Needham") {
		t.Fatalf("moved row listed as %+v (found %v), want fetched detail at moved path", moved, ok)
	}
}

// A reposted or moved stored row past MaxDetails must still trigger the
// deferred-repost refusal even when DropListed would match its title.
func TestADeferredRepostWithDropListedStillFailsTheBoard(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*fakeBoard, int)
	}{
		{"reposted", func(fb *fakeBoard, i int) { fb.jobs[i].path += "-1" }},
		{"moved", moveJob},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n := MaxDetails + 5
			fb := missBoard(n)
			last := n - 1
			stored := storedJobs(fb, last)
			tc.mutate(fb, last)
			dropTitle := fb.jobs[last].title
			s := missSource(fb.handle, &Options{
				Stored:     func(sources.Board) []posting.Posting { return stored },
				DropListed: func(p posting.Posting) bool { return p.Title == dropTitle },
			})
			got, err := s.List(missNoRetry(), board)
			if err == nil || got != nil {
				t.Fatalf("%d postings, %v; want the board to fail", len(got), err)
			}
			if !strings.Contains(err.Error(), "deferred") || !strings.Contains(err.Error(), "repost") {
				t.Fatalf("err = %v, want the deferred-repost refusal", err)
			}
		})
	}
}

// A timed-out detail on an unreadable reposted or moved stored posting with
// DropListed active must fail via LeftOut rather than being prefiltered out.
func TestATimedOutUnusableRepostWithDropListedFailsTheBoard(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*fakeBoard, int)
	}{
		{"reposted", func(fb *fakeBoard, i int) { fb.jobs[i].path += "-1" }},
		{"moved", moveJob},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fb := missBoard(30)
			stored := storedJobs(fb, append([]int{0}, rangeIdx(10, 30)...)...)
			stored[0].Description = ""
			unusable := stored[0].Key
			tc.mutate(fb, 0)
			s := missSource(failDetails(fb, missTimeout, 0), &Options{
				Stored:     func(sources.Board) []posting.Posting { return stored },
				Unusable:   func(k posting.Key) bool { return k == unusable },
				DropListed: func(posting.Posting) bool { return true },
			})
			got, err := s.List(missNoRetry(), board)
			for _, p := range got {
				if p.Description == "" {
					t.Fatalf("posting %s listed with an empty body (err %v)", p.Key, err)
				}
			}
			if err == nil || !strings.Contains(err.Error(), "cannot be read back") {
				t.Fatalf("err = %v, want the board to fail on the unreadable stored posting", err)
			}
		})
	}
}

// A timed-out detail on a readable reposted posting with DropListed active
// keeps the stored posting seen now instead of dropping it, while still
// prefiltering genuinely new rows.
func TestATimedOutRepostWithDropListedKeepsTheStoredPosting(t *testing.T) {
	fb := missBoard(30)
	stored := storedJobs(fb, append([]int{0}, rangeIdx(10, 30)...)...)
	fb.jobs[0].path += "-1"
	var st Stats
	s := missSource(failDetails(fb, missTimeout, 0), &Options{
		Stored:     func(sources.Board) []posting.Posting { return stored },
		DropListed: func(posting.Posting) bool { return true },
		Report:     func(_ sources.Board, x Stats) { st = x },
	})
	got, err := s.List(missNoRetry(), board)
	if err != nil {
		t.Fatalf("a timed-out repost with DropListed failed the board: %v", err)
	}
	// Jobs 1..9 are new rows dropped by DropListed; job 0 is kept via stored copy.
	if st.Unanswered != 1 || st.Prefiltered != 9 || len(got) != 21 {
		t.Fatalf("stats %+v, %d postings; want Unanswered=1, Prefiltered=9, 21 postings", st, len(got))
	}
	p, ok := byReq(got, fb.jobs[0].req)
	if !ok || p.Title != "stored "+fb.jobs[0].title || !p.SeenAt.Equal(fixedNow) {
		t.Fatalf("repost listed as %+v (found %v), want the stored posting seen now", p, ok)
	}
}
