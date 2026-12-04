package workday

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// A posting Workday lists under another path than the one stored (a repost's
// "-N", or a new primary location) is a new row whose path id still names the
// stored posting. These are the run of 2026-12-04: Palo Alto Networks failed
// on a 429 for such a row, and HPE on a missed row after such a row answered.

func byReq(got []posting.Posting, req int) (posting.Posting, bool) {
	suffix := strings.ToLower(fmt.Sprintf(":JR%d", req))
	for _, p := range got {
		if strings.HasSuffix(string(p.Key), suffix) {
			return p, true
		}
	}
	return posting.Posting{}, false
}

// moveJob lists job i under a new location segment, its id unchanged.
func moveJob(fb *fakeBoard, i int) {
	fb.jobs[i].path = fmt.Sprintf("/job/US-MA-Needham/Job-%d_JR%d", i, fb.jobs[i].req)
}

// Palo Alto Networks' shape: the moved row's detail is rate limited. The
// listing is kept, the stored posting its path names listed in its place.
func TestARateLimitedMovedRowKeepsTheStoredPosting(t *testing.T) {
	t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))
	fb := missBoard(30)
	stored := storedJobs(fb, append([]int{0}, rangeIdx(10, 30)...)...)
	moveJob(fb, 0)
	var st Stats
	s := missSource(failDetails(fb, srctest.Reply{Status: http.StatusTooManyRequests}, 0), &Options{
		Stored: func(sources.Board) []posting.Posting { return stored },
		Report: func(_ sources.Board, x Stats) { st = x },
	})
	got, err := s.List(missNoRetry(), board)
	if err != nil {
		t.Fatalf("a 429 on a moved row failed the board: %v", err)
	}
	p, ok := byReq(got, fb.jobs[0].req)
	if !ok || p.Title != "stored "+fb.jobs[0].title || !p.SeenAt.Equal(fixedNow) {
		t.Fatalf("moved row listed as %+v (found %v), want the stored posting seen now", p, ok)
	}
	if st.Unanswered == 0 {
		t.Fatalf("stats %+v: the rate limit left rows unanswered but none counted", st)
	}
}

// HPE's shape: a moved row answers (its posting is stored), and another new
// row times out. The moved row's path names its posting, so it says nothing
// about the missed row, which holds no stored posting: the board answers.
func TestAMovedRowThatAnswersDoesNotDistrustAMissedNewRow(t *testing.T) {
	fb := missBoard(30)
	stored := storedJobs(fb, append([]int{0}, rangeIdx(10, 30)...)...)
	moveJob(fb, 0)
	var st Stats
	s := missSource(failDetails(fb, missTimeout, 5), &Options{
		Stored: func(sources.Board) []posting.Posting { return stored },
		Report: func(_ sources.Board, x Stats) { st = x },
	})
	got, err := s.List(missNoRetry(), board)
	if err != nil {
		t.Fatalf("a missed new row beside a moved row failed the board: %v", err)
	}
	if _, ok := byReq(got, fb.jobs[5].req); ok {
		t.Fatal("the missed posting was returned")
	}
	p, ok := byReq(got, fb.jobs[0].req)
	if !ok || p.Title == "stored "+fb.jobs[0].title || !strings.Contains(p.URL, "US-MA-Needham") {
		t.Fatalf("moved row listed as %+v (found %v), want its fetched detail at the new path", p, ok)
	}
	if st.Unanswered != 1 || len(got) != 29 {
		t.Fatalf("stats %+v, %d postings", st, len(got))
	}
}

// Two rows name one stored posting: its stored path and a moved copy whose
// detail misses. The posting is listed once.
func TestTwoRowsNamingOneStoredPostingListItOnce(t *testing.T) {
	fb := missBoard(12)
	kept := -1
	for i, j := range fb.jobs {
		if i != 1 && !srcutil.RefreshTurn(j.path, srcutil.Day(fixedNow)) {
			kept = i
			break
		}
	}
	if kept < 0 {
		t.Fatal("every job is due a re-read on the fixed day")
	}
	stored := storedJobs(fb, kept)
	fb.jobs[1].req = fb.jobs[kept].req
	fb.jobs[1].path = fmt.Sprintf("/job/US-MA-Needham/Job-%d_JR%d", kept, fb.jobs[kept].req)
	s := missSource(failDetails(fb, missTimeout, 1), &Options{Stored: func(sources.Board) []posting.Posting { return stored }})
	got, err := s.List(missNoRetry(), board)
	if err != nil {
		t.Fatalf("board failed: %v", err)
	}
	n := 0
	for _, p := range got {
		if _, ok := byReq([]posting.Posting{p}, fb.jobs[kept].req); ok {
			n++
		}
	}
	if n != 1 || len(got) != 11 {
		t.Fatalf("%d copies of the stored posting, %d postings; want 1 and 11", n, len(got))
	}
}

// A moved row whose detail is gone is closed: it is left out, and the stored
// posting it names is not listed in its place.
func TestAGoneMovedRowIsLeftOut(t *testing.T) {
	fb := missBoard(30)
	stored := storedJobs(fb, append([]int{0}, rangeIdx(10, 30)...)...)
	moveJob(fb, 0)
	s := missSource(failDetails(fb, srctest.Reply{Status: http.StatusNotFound}, 0), &Options{
		Stored: func(sources.Board) []posting.Posting { return stored },
	})
	got, err := s.List(missNoRetry(), board)
	if err != nil {
		t.Fatalf("one gone row failed the board: %v", err)
	}
	if _, ok := byReq(got, fb.jobs[0].req); ok {
		t.Fatal("a gone moved row listed its stored posting")
	}
}

// A moved row whose detail misses, naming a stored posting whose text could
// not be read back (Options.Unusable, an empty stored Description): listing
// the stored copy would list an empty body, which reconcile reads as changed
// text and re-triages. The row is not kept that way; the board fails rather
// than list it empty or age the posting as absent.
func TestAMissedMovedRowNamingAnUnreadablePostingIsNeverListedEmpty(t *testing.T) {
	fb := missBoard(30)
	stored := storedJobs(fb, append([]int{0}, rangeIdx(10, 30)...)...)
	stored[0].Description = ""
	moveJob(fb, 0)
	unusable := stored[0].Key
	s := missSource(failDetails(fb, missTimeout, 0), &Options{
		Stored:   func(sources.Board) []posting.Posting { return stored },
		Unusable: func(k posting.Key) bool { return k == unusable },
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
}

// The same row rate limited: the board's failure still reads as a rate limit,
// so the run retries it first and counts its host's cooldown.
func TestARateLimitedMovedRowNamingAnUnreadablePostingFailsAsRateLimited(t *testing.T) {
	t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))
	fb := missBoard(30)
	stored := storedJobs(fb, append([]int{0}, rangeIdx(10, 30)...)...)
	stored[0].Description = ""
	moveJob(fb, 0)
	unusable := stored[0].Key
	s := missSource(failDetails(fb, srctest.Reply{Status: http.StatusTooManyRequests}, 0), &Options{
		Stored:   func(sources.Board) []posting.Posting { return stored },
		Unusable: func(k posting.Key) bool { return k == unusable },
	})
	_, err := s.List(missNoRetry(), board)
	if err == nil || !errors.Is(err, srcutil.ErrRateLimited) {
		t.Fatalf("err = %v, want a rate-limited failure", err)
	}
}
