package bamboohr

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

func makeBoard(n int) (string, []string, map[string]string) {
	ids := make([]string, n)
	details := make(map[string]string, n)
	for i := range ids {
		id := fmt.Sprint(i + 1)
		ids[i] = id
		details[id] = detailJSON(id, "")
	}
	return listJSON(n, ids...), ids, details
}

func TestLargeBoardDefersAndReusesAcrossRuns(t *testing.T) {
	list, _, details := makeBoard(350)

	// Run 1: empty ledger -> fetches 300, defers 50.
	d1 := site(list, details, nil)
	w1 := &waits{}
	var st1 Stats
	s1 := NewWith(d1, Options{
		Wait:   w1.wait,
		Stored: func(sources.Board) []posting.Posting { return nil },
		Report: func(_ sources.Board, st Stats) { st1 = st },
	}).(*source)
	s1.now = func() time.Time { return fixedNow }

	got1, err := s1.List(context.Background(), board)
	if err != nil {
		t.Fatalf("run 1 failed: %v", err)
	}
	if len(got1) != MaxDetails {
		t.Fatalf("run 1 got %d postings, want %d", len(got1), MaxDetails)
	}
	if st1.Listed != 350 || st1.Fetched != MaxDetails || st1.Deferred != 50 || st1.Reused != 0 {
		t.Fatalf("run 1 stats = %+v", st1)
	}
	if len(d1.URLs()) != MaxDetails+1 || len(w1.d) != MaxDetails {
		t.Fatalf("run 1 requests=%d waits=%d, want %d and %d", len(d1.URLs()), len(w1.d), MaxDetails+1, MaxDetails)
	}

	// Run 2 (same day): 300 stored -> reuses non-refreshing stored rows with 0 waits,
	// fetches the remaining 50 new rows plus any scheduled refreshes.
	d2 := site(list, details, nil)
	w2 := &waits{}
	var st2 Stats
	s2 := NewWith(d2, Options{
		Wait:   w2.wait,
		Stored: func(sources.Board) []posting.Posting { return got1 },
		Report: func(_ sources.Board, st Stats) { st2 = st },
	}).(*source)
	s2.now = func() time.Time { return fixedNow }

	got2, err := s2.List(context.Background(), board)
	if err != nil {
		t.Fatalf("run 2 failed: %v", err)
	}
	if len(got2) != 350 {
		t.Fatalf("run 2 got %d postings, want 350", len(got2))
	}
	if st2.Listed != 350 || st2.Fetched != 50 || st2.Deferred != 0 || st2.Reused+st2.Refreshed != 300 {
		t.Fatalf("run 2 stats = %+v", st2)
	}
	wantDetailReqs := st2.Fetched + st2.Refreshed
	if len(d2.URLs()) != wantDetailReqs+1 {
		t.Fatalf("run 2 requests=%d, want %d (1 list + %d details)", len(d2.URLs()), wantDetailReqs+1, wantDetailReqs)
	}
	if len(w2.d) != wantDetailReqs {
		t.Fatalf("run 2 waits=%d, want %d (only detail requests wait)", len(w2.d), wantDetailReqs)
	}
}

func TestBareNewFailsOver300BeforeAnyDetail(t *testing.T) {
	list, _, _ := makeBoard(MaxDetails + 1)
	d := site(list, nil, nil)
	got, err := New(d).List(context.Background(), board)
	if !errors.Is(err, srcutil.ErrTooManyPostings) || got != nil || len(d.URLs()) != 1 {
		t.Fatalf("got %v, %v after %d requests", got, err, len(d.URLs()))
	}
}

func TestDropListedPrefiltersNewRowsOnly(t *testing.T) {
	list, _, details := makeBoard(4)
	storedRow := posting.Posting{
		Key: "bh:sortitt:1", ATS: posting.BambooHR, Company: "Sortitt",
		Title: "Job 1", URL: "https://sortitt.bamboohr.com/careers/1", Description: "stored",
	}
	d := site(list, details, nil)
	w := &waits{}
	var st Stats
	s := NewWith(d, Options{
		Wait:   w.wait,
		Stored: func(sources.Board) []posting.Posting { return []posting.Posting{storedRow} },
		DropListed: func(p posting.Posting) bool {
			return p.Title == "Job 1" || p.Title == "Job 2" || p.Title == "Job 3"
		},
		Report: func(_ sources.Board, got Stats) { st = got },
	}).(*source)
	// Pick a day where "1" is not on its refresh turn.
	day := 0
	for srcutil.RefreshTurn("1", day) {
		day++
	}
	s.now = func() time.Time { return time.Unix(int64(day)*86400, 0).UTC() }

	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Key != "bh:sortitt:1" || got[1].Key != "bh:sortitt:4" {
		t.Fatalf("got %+v", got)
	}
	if st.Reused != 1 || st.Fetched != 1 || st.Prefiltered != 2 {
		t.Fatalf("stats = %+v", st)
	}
	if len(d.URLs()) != 2 {
		t.Fatalf("requests = %v, want list + job 4 only", d.URLs())
	}
}

func TestGoneDetailsToleratedUpToMaxGone(t *testing.T) {
	for name, reply := range map[string]srctest.Reply{
		"404":              {Status: 404, Body: []byte(`{}`)},
		"410":              {Status: 410, Body: []byte(`{}`)},
		"null jobOpening":  ok(`{"result":{"jobOpening":null}}`),
	} {
		t.Run(name, func(t *testing.T) {
			list, _, details := makeBoard(20) // MaxGone(20) = 2
			bad := map[string]srctest.Reply{"1": reply, "2": reply}
			d := site(list, details, bad)
			w := &waits{}
			var st Stats
			s := NewWith(d, Options{
				Wait:   w.wait,
				Stored: func(sources.Board) []posting.Posting { return nil },
				Report: func(_ sources.Board, got Stats) { st = got },
			})
			got, err := s.List(context.Background(), board)
			if err != nil {
				t.Fatalf("2 gone of 20 failed: %v", err)
			}
			if len(got) != 18 || st.Gone != 2 || st.Fetched != 18 {
				t.Fatalf("got %d postings, stats %+v", len(got), st)
			}

			// 3 gone of 20 exceeds MaxGone(20)=2 -> fails board, not ErrBoardNotFound.
			bad["3"] = reply
			d2 := site(list, details, bad)
			s2 := NewWith(d2, Options{Wait: w.wait, Stored: func(sources.Board) []posting.Posting { return nil }})
			got2, err2 := s2.List(context.Background(), board)
			if err2 == nil || got2 != nil || errors.Is(err2, ErrBoardNotFound) {
				t.Fatalf("3 gone of 20: got %v, err %v", got2, err2)
			}
		})
	}
}

func TestAllGoneWithNothingReusedFails(t *testing.T) {
	list, _, details := makeBoard(1)
	d := site(list, details, map[string]srctest.Reply{"1": {Status: 404, Body: []byte(`{}`)}})
	s, _ := newSource(d)
	got, err := s.List(context.Background(), board)
	if err == nil || got != nil || errors.Is(err, ErrBoardNotFound) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestTransientMissesAndRateLimit(t *testing.T) {
	list, _, details := makeBoard(20)
	// 2 transient 503 misses (MaxMissed(20, 0) = 2) are absorbed when Stored is set.
	bad := map[string]srctest.Reply{
		"1": {Status: 503, Header: http.Header{"Retry-After": {"0"}}},
		"2": {Status: 503, Header: http.Header{"Retry-After": {"0"}}},
	}
	w := &waits{}
	var st Stats
	s := NewWith(site(list, details, bad), Options{
		Wait:   w.wait,
		Stored: func(sources.Board) []posting.Posting { return nil },
		Report: func(_ sources.Board, got Stats) { st = got },
	})
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatalf("2 transient misses failed: %v", err)
	}
	if len(got) != 18 || st.Unanswered != 2 || st.Fetched != 18 {
		t.Fatalf("got %d postings, stats %+v", len(got), st)
	}

	// 3rd transient miss exceeds MaxMissed(20, 0)=2 -> fails.
	bad["3"] = srctest.Reply{Status: 503, Header: http.Header{"Retry-After": {"0"}}}
	sOver := NewWith(site(list, details, bad), Options{
		Wait:   w.wait,
		Stored: func(sources.Board) []posting.Posting { return nil },
	})
	if got, err := sOver.List(context.Background(), board); !errors.Is(err, srcutil.ErrTooManyMisses) || got != nil {
		t.Fatalf("3 misses: got %v, %v", got, err)
	}

	// Rate limit on job 3 after 2 succeeded -> stops partially, keeps 2 postings.
	rlBad := map[string]srctest.Reply{
		"3": {Status: 429, Header: http.Header{"Retry-After": {"120"}}},
	}
	dRL := site(list, details, rlBad)
	var stRL Stats
	sRL := NewWith(dRL, Options{
		Wait:   w.wait,
		Stored: func(sources.Board) []posting.Posting { return nil },
		Report: func(_ sources.Board, got Stats) { stRL = got },
	})
	gotRL, errRL := sRL.List(context.Background(), board)
	if errRL != nil {
		t.Fatalf("rate limit after 2 answered failed: %v", errRL)
	}
	if len(gotRL) != 2 || stRL.Fetched != 2 || stRL.Unanswered != 18 {
		t.Fatalf("got %d postings, stats %+v", len(gotRL), stRL)
	}
	if len(dRL.URLs()) != 4 { // 1 list + jobs 1, 2, 3
		t.Fatalf("kept fetching after 429: %d requests", len(dRL.URLs()))
	}

	// Rate limit on job 1 with nothing reused -> fails with ErrRateLimited.
	sRL0 := NewWith(site(list, details, map[string]srctest.Reply{
		"1": {Status: 429, Header: http.Header{"Retry-After": {"120"}}},
	}), Options{
		Wait:   w.wait,
		Stored: func(sources.Board) []posting.Posting { return nil },
	})
	if got, err := sRL0.List(context.Background(), board); !errors.Is(err, srcutil.ErrRateLimited) || got != nil {
		t.Fatalf("rate limit with nothing answered: got %v, %v", got, err)
	}
}

func TestBadDetailRowsWithAndWithoutSink(t *testing.T) {
	list, _, details := makeBoard(5)
	details["2"] = detailJSON("2", `,"datePosted":"not-a-date"`)

	// Without BadRowSink -> fails board.
	s, _ := newSource(site(list, details, nil))
	if got, err := s.List(context.Background(), board); err == nil || got != nil || !strings.Contains(err.Error(), "datePosted") {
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
	s2, _ := newSource(site(list, details, nil))
	got, err := s2.List(ctx, board)
	if err != nil {
		t.Fatalf("with sink: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("got %d postings, want 4", len(got))
	}
	if sinkCalls != 1 || sinkSkipped != 1 || !strings.Contains(sinkFirst, "datePosted") {
		t.Fatalf("sink calls=%d skipped=%d first=%q", sinkCalls, sinkSkipped, sinkFirst)
	}
	lc := counted()
	if lc.Total != 5 || lc.Skipped != 1 {
		t.Fatalf("CountBadRows = %+v, want Total=5 Skipped=1 (no double-count)", lc)
	}

	// 2 bad detail rows -> fails board and reports nothing to sink.
	details["3"] = detailJSON("3", `,"datePosted":"still-bad"`)
	sinkCalls = 0
	s3, _ := newSource(site(list, details, nil))
	if got, err := s3.List(ctx, board); err == nil || got != nil {
		t.Fatalf("2 bad rows: got %v, %v", got, err)
	}
	if sinkCalls != 0 {
		t.Fatalf("failed board reported %d times to sink", sinkCalls)
	}
}
