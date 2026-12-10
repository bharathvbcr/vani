package ashby

import (
	"context"
	"encoding/json"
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

func makeGQLBoard(n int) (string, map[string]srctest.Reply) {
	rows := make([]string, n)
	details := make(map[string]srctest.Reply, n)
	for i := range rows {
		id := fmt.Sprintf("j%d", i+1)
		rows[i] = fmt.Sprintf(`{"id":%q,"title":"Role %d","locationName":"Remote","workplaceType":"Remote","teamId":"t1"}`, id, i+1)
		details[id] = srctest.Reply{Status: 200, Body: []byte(gqlDetail(jobJSON(id, fmt.Sprintf("Role %d", i+1), "Eng", "Remote", "Remote", "<p>Body</p>", "", true)))}
	}
	return gqlList("["+strings.Join(rows, ",")+"]", `[{"id":"t1","name":"Eng"}]`), details
}

func wiredGQLSource(t *testing.T, d *srctest.Doer, opt FormOptions) *source {
	t.Helper()
	if opt.Known == nil {
		opt.Known = func(posting.Key) (posting.Posting, bool) { return posting.Posting{}, false }
	}
	src, err := NewWithForms(d, opt)
	if err != nil {
		t.Fatal(err)
	}
	s := src.(*source)
	s.now = func() time.Time { return fixedNow }
	return s
}

func TestJobBoardLargeBoardDefersAndReuses(t *testing.T) {
	list, details := makeGQLBoard(350)

	// Run 1: fetches 300, defers 50.
	_, d1 := gqlDoer(list, details)
	var st1 Stats
	s1 := wiredGQLSource(t, d1, FormOptions{
		Stored:       func(sources.Board) []posting.Posting { return nil },
		DetailReport: func(_ sources.Board, st Stats) { st1 = st },
	})
	got1, err := s1.List(context.Background(), board)
	if err != nil {
		t.Fatalf("run 1 failed: %v", err)
	}
	if len(got1) != MaxDetails {
		t.Fatalf("run 1 got %d, want %d", len(got1), MaxDetails)
	}
	if st1.Listed != 350 || st1.Fetched != MaxDetails || st1.Deferred != 50 || st1.Reused != 0 {
		t.Fatalf("run 1 stats = %+v", st1)
	}
	// 1 posting-api 404 + 1 board list + 300 details = 302.
	if len(d1.URLs()) != MaxDetails+2 {
		t.Fatalf("run 1 requests = %d, want %d", len(d1.URLs()), MaxDetails+2)
	}

	// Run 2: reuses stored postings and fetches remaining 50 + scheduled refreshes.
	_, d2 := gqlDoer(list, details)
	var st2 Stats
	s2 := wiredGQLSource(t, d2, FormOptions{
		Stored:       func(sources.Board) []posting.Posting { return got1 },
		DetailReport: func(_ sources.Board, st Stats) { st2 = st },
	})
	got2, err := s2.List(context.Background(), board)
	if err != nil {
		t.Fatalf("run 2 failed: %v", err)
	}
	if len(got2) != 350 {
		t.Fatalf("run 2 got %d, want 350", len(got2))
	}
	if st2.Listed != 350 || st2.Fetched != 50 || st2.Deferred != 0 || st2.Reused+st2.Refreshed != 300 {
		t.Fatalf("run 2 stats = %+v", st2)
	}
	if gotReqs, wantReqs := len(d2.URLs()), st2.Fetched+st2.Refreshed+2; gotReqs != wantReqs {
		t.Fatalf("run 2 requests = %d, want %d", gotReqs, wantReqs)
	}
}

func TestJobBoardBareNewFailsOver300BeforeAnyDetail(t *testing.T) {
	list, _ := makeGQLBoard(MaxDetails + 1)
	s, d := gqlDoer(list, nil)
	got, err := s.List(context.Background(), board)
	if !errors.Is(err, srcutil.ErrTooManyPostings) || got != nil {
		t.Fatalf("got %v, %v", got, err)
	}
	if len(d.URLs()) != 2 { // posting-api 404 + board list
		t.Fatalf("urls = %d, want 2", len(d.URLs()))
	}
}

func TestJobBoardDropListedPrefiltersNewRowsOnly(t *testing.T) {
	list, details := makeGQLBoard(4)
	storedRow := posting.Posting{
		Key: "ab:ashby:j1", ATS: posting.Ashby, Company: "Ashby",
		Title: "Role 1", URL: "https://jobs.ashbyhq.com/ashby/j1", Description: "stored",
	}
	_, d := gqlDoer(list, details)
	var st Stats
	s := wiredGQLSource(t, d, FormOptions{
		Stored: func(sources.Board) []posting.Posting { return []posting.Posting{storedRow} },
		DropListed: func(p posting.Posting) bool {
			return p.Title == "Role 1" || p.Title == "Role 2" || p.Title == "Role 3"
		},
		DetailReport: func(_ sources.Board, got Stats) { st = got },
	})
	day := 0
	for srcutil.RefreshTurn("j1", day) {
		day++
	}
	s.now = func() time.Time { return time.Unix(int64(day)*86400, 0).UTC() }

	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Key != "ab:ashby:j1" || got[1].Key != "ab:ashby:j4" {
		t.Fatalf("got %+v", got)
	}
	if st.Reused != 1 || st.Fetched != 1 || st.Prefiltered != 2 {
		t.Fatalf("stats = %+v", st)
	}
	if len(d.URLs()) != 3 { // 404 + list + j4 detail
		t.Fatalf("urls = %v", d.URLs())
	}
}

func TestJobBoardFormFailureCircuitBreaker(t *testing.T) {
	list, _ := makeGQLBoard(10)
	var withFormCount, withoutFormCount int
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		switch r.URL {
		case boardURL:
			return srctest.Reply{Status: 404, Body: []byte(`{}`)}, true
		case graphQLURL(jobBoardOp):
			return srctest.Reply{Status: 200, Body: []byte(list)}, true
		case graphQLURL(jobPostingOp):
			var req struct {
				Query     string `json:"query"`
				Variables struct {
					ID string `json:"jobPostingId"`
				} `json:"variables"`
			}
			if json.Unmarshal(r.Body, &req) != nil {
				return srctest.Reply{}, false
			}
			if strings.Contains(req.Query, "applicationForm") {
				withFormCount++
				return srctest.Reply{Status: 200, Body: []byte(`{"errors":[{"message":"Cannot query field applicationForm"}],"data":{"jobPosting":null}}`)}, true
			}
			withoutFormCount++
			return srctest.Reply{Status: 200, Body: []byte(gqlDetail(jobJSON(req.Variables.ID, "Role", "Eng", "Remote", "Remote", "<p>Body</p>", "", true)))}, true
		default:
			return srctest.Reply{}, false
		}
	})
	s := wiredGQLSource(t, d, FormOptions{
		Stored: func(sources.Board) []posting.Posting { return nil },
	})
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 10 {
		t.Fatalf("got %d postings, want 10", len(got))
	}
	if withFormCount != maxFormFailures {
		t.Fatalf("sent formFields %d times, want circuit breaker to stop at %d", withFormCount, maxFormFailures)
	}
	if withoutFormCount != 10 {
		t.Fatalf("sent fallback query %d times, want 10", withoutFormCount)
	}
}

func TestJobBoardGoneDetailsToleratedUpToMaxGone(t *testing.T) {
	for name, reply := range map[string]srctest.Reply{
		"404":             {Status: 404, Body: []byte(`{}`)},
		"410":             {Status: 410, Body: []byte(`{}`)},
		"null jobPosting": {Status: 200, Body: []byte(`{"data":{"jobPosting":null}}`)},
	} {
		t.Run(name, func(t *testing.T) {
			list, details := makeGQLBoard(20) // MaxGone(20) = 2
			details["j1"] = reply
			details["j2"] = reply
			_, d := gqlDoer(list, details)
			var st Stats
			s := wiredGQLSource(t, d, FormOptions{
				Stored:       func(sources.Board) []posting.Posting { return nil },
				DetailReport: func(_ sources.Board, got Stats) { st = got },
			})
			got, err := s.List(context.Background(), board)
			if err != nil {
				t.Fatalf("2 gone of 20 failed: %v", err)
			}
			if len(got) != 18 || st.Gone != 2 || st.Fetched != 18 {
				t.Fatalf("got %d postings, stats %+v", len(got), st)
			}

			// 3 gone of 20 exceeds MaxGone(20)=2 -> fails board, not ErrBoardNotFound.
			details["j3"] = reply
			_, d2 := gqlDoer(list, details)
			s2 := wiredGQLSource(t, d2, FormOptions{
				Stored: func(sources.Board) []posting.Posting { return nil },
			})
			got2, err2 := s2.List(context.Background(), board)
			if err2 == nil || got2 != nil || errors.Is(err2, ErrBoardNotFound) {
				t.Fatalf("3 gone of 20: got %v, %v", got2, err2)
			}
		})
	}
}

func TestJobBoardTransientMissesAndRateLimit(t *testing.T) {
	list, details := makeGQLBoard(20)
	details["j1"] = srctest.Reply{Status: 503, Header: http.Header{"Retry-After": {"0"}}}
	details["j2"] = srctest.Reply{Status: 503, Header: http.Header{"Retry-After": {"0"}}}
	_, d := gqlDoer(list, details)
	var st Stats
	s := wiredGQLSource(t, d, FormOptions{
		Stored:       func(sources.Board) []posting.Posting { return nil },
		DetailReport: func(_ sources.Board, got Stats) { st = got },
	})
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatalf("2 transient misses failed: %v", err)
	}
	if len(got) != 18 || st.Unanswered != 2 || st.Fetched != 18 {
		t.Fatalf("got %d postings, stats %+v", len(got), st)
	}

	// 3rd transient miss exceeds MaxMissed(20, 0)=2 -> fails.
	details["j3"] = srctest.Reply{Status: 503, Header: http.Header{"Retry-After": {"0"}}}
	_, dOver := gqlDoer(list, details)
	sOver := wiredGQLSource(t, dOver, FormOptions{Stored: func(sources.Board) []posting.Posting { return nil }})
	if got, err := sOver.List(context.Background(), board); !errors.Is(err, srcutil.ErrTooManyMisses) || got != nil {
		t.Fatalf("3 misses: got %v, %v", got, err)
	}

	// Rate limit on j3 after j1 and j2 succeeded -> partial stop.
	listRL, detailsRL := makeGQLBoard(20)
	detailsRL["j3"] = srctest.Reply{Status: 429, Header: http.Header{"Retry-After": {"120"}}}
	_, dRL := gqlDoer(listRL, detailsRL)
	var stRL Stats
	sRL := wiredGQLSource(t, dRL, FormOptions{
		Stored:       func(sources.Board) []posting.Posting { return nil },
		DetailReport: func(_ sources.Board, got Stats) { stRL = got },
	})
	gotRL, errRL := sRL.List(context.Background(), board)
	if errRL != nil {
		t.Fatalf("rate limit after 2 answered failed: %v", errRL)
	}
	if len(gotRL) != 2 || stRL.Fetched != 2 || stRL.Unanswered != 18 {
		t.Fatalf("got %d postings, stats %+v", len(gotRL), stRL)
	}
	if len(dRL.URLs()) != 5 { // 404 + list + j1, j2, j3
		t.Fatalf("kept fetching after 429: %d requests", len(dRL.URLs()))
	}

	// Rate limit on j1 with nothing reused -> fails with ErrRateLimited.
	listRL0, detailsRL0 := makeGQLBoard(20)
	detailsRL0["j1"] = srctest.Reply{Status: 429, Header: http.Header{"Retry-After": {"120"}}}
	_, dRL0 := gqlDoer(listRL0, detailsRL0)
	sRL0 := wiredGQLSource(t, dRL0, FormOptions{Stored: func(sources.Board) []posting.Posting { return nil }})
	if got, err := sRL0.List(context.Background(), board); !errors.Is(err, srcutil.ErrRateLimited) || got != nil {
		t.Fatalf("rate limit with nothing answered: got %v, %v", got, err)
	}
}

func TestJobBoardBadDetailRowsWithAndWithoutSink(t *testing.T) {
	list, details := makeGQLBoard(5)
	details["j2"] = srctest.Reply{Status: 200, Body: []byte(gqlDetail(`{"id":"wrong-id","title":"Role 2","isListed":true}`))}

	// Without BadRowSink -> fails board.
	s, _ := gqlDoer(list, details)
	if got, err := s.List(context.Background(), board); err == nil || got != nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("without sink: got %v, %v", got, err)
	}

	// With BadRowSink and CountBadRows -> skips 1 bad row, reports 1, does not double-count total.
	var sinkCalls, sinkSkipped int
	var sinkFirst string
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, first string) {
		sinkCalls++
		sinkSkipped += n
		sinkFirst = first
	})
	ctx, counted := srcutil.CountBadRows(ctx)
	s2, _ := gqlDoer(list, details)
	got, err := s2.List(ctx, board)
	if err != nil {
		t.Fatalf("with sink: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("got %d postings, want 4", len(got))
	}
	if sinkCalls != 1 || sinkSkipped != 1 || !strings.Contains(sinkFirst, "does not match") {
		t.Fatalf("sink calls=%d skipped=%d first=%q", sinkCalls, sinkSkipped, sinkFirst)
	}
	lc := counted()
	if lc.Total != 5 || lc.Skipped != 1 {
		t.Fatalf("CountBadRows = %+v, want Total=5 Skipped=1 (no double-count)", lc)
	}

	// 2 bad detail rows -> fails board and reports nothing to sink.
	details["j3"] = srctest.Reply{Status: 200, Body: []byte(gqlDetail(`{"id":"wrong-id-3","title":"Role 3","isListed":true}`))}
	sinkCalls = 0
	s3, _ := gqlDoer(list, details)
	if got, err := s3.List(ctx, board); err == nil || got != nil {
		t.Fatalf("2 bad rows: got %v, %v", got, err)
	}
	if sinkCalls != 0 {
		t.Fatalf("failed board reported %d times to sink", sinkCalls)
	}
}
