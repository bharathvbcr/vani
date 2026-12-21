package ashby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func gqlList(jobs string, teams string) string {
	if teams == "" {
		teams = `[]`
	}
	return `{"data":{"jobBoard":{"teams":` + teams + `,"jobPostings":` + jobs + `}}}`
}

func gqlDetail(body string) string {
	return `{"data":{"jobPosting":` + body + `}}`
}

func jobJSON(id, title, dept, loc, workplace, html, pay string, listed any) string {
	raw, err := json.Marshal(map[string]any{
		"id": id, "title": title, "departmentExternalName": dept,
		"locationName": loc, "workplaceType": workplace,
		"descriptionHtml": html, "isListed": listed,
		"scrapeableCompensationSalarySummary": pay,
	})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func gqlDoer(list string, details map[string]srctest.Reply) (*source, *srctest.Doer) {
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		switch r.URL {
		case boardURL:
			return srctest.Reply{Status: 404, Body: []byte(`{"error":"not found"}`)}, true
		case graphQLURL(jobBoardOp):
			return srctest.Reply{Status: 200, Body: []byte(list)}, true
		case graphQLURL(jobPostingOp):
			var req struct {
				Variables struct {
					ID string `json:"jobPostingId"`
				} `json:"variables"`
			}
			if json.Unmarshal(r.Body, &req) != nil {
				return srctest.Reply{}, false
			}
			reply, ok := details[req.Variables.ID]
			return reply, ok
		default:
			return srctest.Reply{}, false
		}
	})
	return &source{d: d, now: func() time.Time { return fixedNow }}, d
}

func TestJobBoardFallback(t *testing.T) {
	list := gqlList(`[{"id":"Job1","title":"From the list","locationName":"List City","workplaceType":"OnSite","teamId":"t1"}]`,
		`[{"id":"t1","name":"Internal","externalName":"Engineering"}]`)
	detail := jobJSON("Job1", "Backend Engineer", "Product", "Toronto", "Hybrid", "<p>Build &amp; ship</p>", "CA$160,000", true)
	s, d := gqlDoer(list, map[string]srctest.Reply{
		"Job1": {Status: 200, Body: []byte(gqlDetail(detail))},
	})
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d", len(got))
	}
	p := got[0]
	if p.Key != "ab:ashby:job1" || p.Company != "Ashby" || p.Title != "Backend Engineer" ||
		p.Location != "Toronto" || p.Department != "Product" || p.Remote ||
		p.URL != "https://jobs.ashbyhq.com/ashby/Job1" ||
		p.ApplyURL != "https://jobs.ashbyhq.com/ashby/Job1/application" ||
		!p.SeenAt.Equal(fixedNow) || !p.PostedAt.IsZero() {
		t.Fatalf("%+v", p)
	}
	if p.Description != "Compensation: CA$160,000\n\nBuild & ship" {
		t.Fatalf("description %q", p.Description)
	}
	urls := d.URLs()
	if len(urls) != 3 || urls[2] != graphQLURL(jobPostingOp) {
		t.Fatalf("urls %v", urls)
	}
	for _, u := range urls {
		if strings.Contains(u, "application") {
			t.Fatalf("fetched the apply page: %v", urls)
		}
	}
}

func TestJobBoardUsesTheListWhenTheDetailOmitsFields(t *testing.T) {
	list := gqlList(`[{"id":"a","title":"List Title","locationName":"Paris","workplaceType":"Remote","teamId":"t1"}]`,
		`[{"id":"t1","name":"Eng"}]`)
	detail := `{"id":"a","title":"","isListed":true,"compensationTierSummary":"tier pay"}`
	s, _ := gqlDoer(list, map[string]srctest.Reply{"a": {Status: 200, Body: []byte(gqlDetail(detail))}})
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 1 {
		t.Fatalf("%d %v", len(got), err)
	}
	p := got[0]
	if p.Title != "List Title" || p.Location != "Paris" || !p.Remote || p.Department != "Eng" {
		t.Fatalf("%+v", p)
	}
	if p.Description != "Compensation: tier pay" {
		t.Fatalf("description %q", p.Description)
	}
}

func TestJobBoardSkipsUnlistedBeforeValidation(t *testing.T) {
	list := gqlList(`[{"id":"bad"},{"id":"ok","title":"Kept","workplaceType":"Remote"}]`, "")
	s, _ := gqlDoer(list, map[string]srctest.Reply{
		"bad": {Status: 200, Body: []byte(gqlDetail(`{"id":"bad","isListed":false}`))},
		"ok":  {Status: 200, Body: []byte(gqlDetail(jobJSON("ok", "Kept", "", "Remote", "Remote", "<p>Go</p>", "", true)))},
	})
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 1 || got[0].Key != "ab:ashby:ok" || !got[0].Remote {
		t.Fatalf("%v %v", got, err)
	}
}

func TestJobBoardEmptyIsValid(t *testing.T) {
	s, d := gqlDoer(gqlList(`[]`, ""), nil)
	got, err := s.List(context.Background(), board)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("%#v %v", got, err)
	}
	if len(d.URLs()) != 2 {
		t.Fatalf("urls %v", d.URLs())
	}
}

func TestJobBoardNullIsNotFound(t *testing.T) {
	s, d := gqlDoer(`{"data":{"jobBoard":null}}`, nil)
	got, err := s.List(context.Background(), board)
	if !errors.Is(err, ErrBoardNotFound) || got != nil {
		t.Fatalf("%v %v", got, err)
	}
	if urls := d.URLs(); len(urls) != 2 {
		t.Fatalf("urls %v", urls)
	}
}

func TestJobBoardErrors(t *testing.T) {
	cases := map[string]string{
		"graphql error": `{"errors":[{"message":"nope"}],"data":{"jobBoard":null}}`,
		"no array":      `{"data":{"jobBoard":{"jobPostings":null,"teams":[]}}}`,
		"not json":      `<html>`,
		"empty id":      gqlList(`[{"id":""}]`, ""),
		"colon id":      gqlList(`[{"id":"a:b","title":"T"}]`, ""),
		"duplicate":     gqlList(`[{"id":"A","title":"T"},{"id":"a","title":"T"}]`, ""),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			s, d := gqlDoer(body, nil)
			got, err := s.List(context.Background(), board)
			if err == nil || got != nil {
				t.Fatalf("got %v %v", got, err)
			}
			if name != "graphql error" && errors.Is(err, ErrBoardNotFound) {
				t.Fatalf("shape error looked like a missing board: %v", err)
			}
			for _, u := range d.URLs() {
				if u == graphQLURL(jobPostingOp) {
					t.Fatalf("fetched a detail for %s", name)
				}
			}
		})
	}
}

func TestJobBoardServerError(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		boardURL:               {Status: 404, Body: []byte(`{}`)},
		graphQLURL(jobBoardOp): {Status: 500, Body: []byte(`{}`)},
	})
	s := &source{d: d, now: func() time.Time { return fixedNow }}
	got, err := s.List(context.Background(), board)
	if err == nil || errors.Is(err, ErrBoardNotFound) || got != nil {
		t.Fatalf("%v %v", got, err)
	}
}

func TestJobBoardDetailMissingIsNotAMissingBoard(t *testing.T) {
	list := gqlList(`[{"id":"a","title":"T"}]`, "")
	s, _ := gqlDoer(list, map[string]srctest.Reply{
		"a": {Status: 404, Body: []byte(`{}`)},
	})
	got, err := s.List(context.Background(), board)
	if err == nil || errors.Is(err, ErrBoardNotFound) || got != nil || !strings.Contains(err.Error(), "not on the board") {
		t.Fatalf("%v %v", got, err)
	}
}

func TestJobBoardDetailNullAndMismatch(t *testing.T) {
	list := gqlList(`[{"id":"a","title":"T"}]`, "")
	for name, body := range map[string]string{
		"null":     `{"data":{"jobPosting":null}}`,
		"mismatch": gqlDetail(`{"id":"other","title":"T","isListed":true}`),
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := gqlDoer(list, map[string]srctest.Reply{"a": {Status: 200, Body: []byte(body)}})
			got, err := s.List(context.Background(), board)
			if err == nil || got != nil || errors.Is(err, ErrBoardNotFound) {
				t.Fatalf("%v %v", got, err)
			}
		})
	}
}

func TestJobBoardEmptyTitle(t *testing.T) {
	s, _ := gqlDoer(gqlList(`[{"id":"a"}]`, ""), map[string]srctest.Reply{
		"a": {Status: 200, Body: []byte(gqlDetail(`{"id":"a","isListed":true}`))},
	})
	got, err := s.List(context.Background(), board)
	if err == nil || got != nil || !strings.Contains(err.Error(), "empty title") {
		t.Fatalf("%v %v", got, err)
	}
}

func TestJobBoardTooManyDoesNotFetchDetails(t *testing.T) {
	var jobs []string
	for i := 0; i < srcutil.MaxPostings+1; i++ {
		jobs = append(jobs, `{"id":"j`+itoa(i)+`","title":"T"}`)
	}
	s, d := gqlDoer(gqlList("["+strings.Join(jobs, ",")+"]", ""), nil)
	got, err := s.List(context.Background(), board)
	if !errors.Is(err, srcutil.ErrTooManyPostings) || got != nil {
		t.Fatalf("%v %v", got, err)
	}
	if len(d.URLs()) != 2 {
		t.Fatalf("urls %d", len(d.URLs()))
	}
}

func TestJobBoardBodyCap(t *testing.T) {
	old := maxGraphQLBody
	t.Cleanup(func() { maxGraphQLBody = old })
	maxGraphQLBody = 32
	list := gqlList(`[{"id":"a","title":"T"}]`, "")
	s, _ := gqlDoer(list, map[string]srctest.Reply{
		"a": {Status: 200, Body: []byte(gqlDetail(jobJSON("a", "T", "", "", "", "<p>"+strings.Repeat("x", 80)+"</p>", "", true)))},
	})
	got, err := s.List(context.Background(), board)
	if !errors.Is(err, srcutil.ErrBodyTooLarge) || got != nil {
		t.Fatalf("%v %v", got, err)
	}
}

func TestJobBoardCancelBeforeList(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s, d := gqlDoer(gqlList(`[]`, ""), nil)
	if _, err := s.List(ctx, board); err == nil {
		t.Fatal("want the cancelled context")
	}
	if len(d.URLs()) != 0 {
		t.Fatalf("urls %v", d.URLs())
	}
}

func TestJobBoardCancelDuringDetail(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	list := gqlList(`[{"id":"a","title":"T"},{"id":"b","title":"U"}]`, "")
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		switch r.URL {
		case boardURL:
			return srctest.Reply{Status: 404, Body: []byte(`{}`)}, true
		case graphQLURL(jobBoardOp):
			cancel()
			return srctest.Reply{Status: 200, Body: []byte(list)}, true
		default:
			return srctest.Reply{}, false
		}
	})
	s := &source{d: d, now: func() time.Time { return fixedNow }}
	got, err := s.List(ctx, board)
	if err == nil || got != nil {
		t.Fatalf("%v %v", got, err)
	}
	for _, u := range d.URLs() {
		if u == graphQLURL(jobPostingOp) {
			t.Fatal("fetched a detail after cancel")
		}
	}
}

func TestJobBoardDescriptionIsCapped(t *testing.T) {
	list := gqlList(`[{"id":"a","title":"T"}]`, "")
	html := "<p>" + strings.Repeat("y", srcutil.MaxDescription+100) + "</p>"
	s, _ := gqlDoer(list, map[string]srctest.Reply{
		"a": {Status: 200, Body: []byte(gqlDetail(jobJSON("a", "T", "", "", "", html, "", true)))},
	})
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 1 || len(got[0].Description) > srcutil.MaxDescription {
		t.Fatalf("len %d err %v", len(got), err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestJobBoardOverMaxDetailsDefersReusesAndPrefilters(t *testing.T) {
	// 360 jobs: 40 stored, 10 prefiltered, 310 remaining new (300 fetched, 10 deferred).
	const total = 360
	var listJobs []string
	details := map[string]srctest.Reply{}
	var stored []posting.Posting
	for i := range total {
		id := fmt.Sprintf("j%d", i+1)
		title := fmt.Sprintf("Role %d", i+1)
		listJobs = append(listJobs, fmt.Sprintf(`{"id":%q,"title":%q,"locationName":"NYC","workplaceType":"Hybrid"}`, id, title))
		details[id] = srctest.Reply{Status: 200, Body: []byte(gqlDetail(jobJSON(id, title, "Eng", "NYC", "Hybrid", "<p>Body</p>", "", true)))}
		if i < 40 {
			stored = append(stored, posting.Posting{
				Key:         posting.Key("ab:ashby:" + id),
				ATS:         posting.Ashby,
				Company:     board.Company,
				Title:       "Stored " + id,
				Description: "Stored body",
			})
		}
	}
	list := gqlList("["+strings.Join(listJobs, ",")+"]", "")

	// Without Stored, a board over MaxDetails fails before any detail request.
	sNoStored, dNoStored := gqlDoer(list, details)
	if got, err := sNoStored.List(context.Background(), board); !errors.Is(err, srcutil.ErrTooManyPostings) || got != nil {
		t.Fatalf("without Stored: got=%v err=%v, want ErrTooManyPostings", got, err)
	}
	if len(dNoStored.URLs()) != 2 {
		t.Fatalf("without Stored fetched details: %d urls", len(dNoStored.URLs()))
	}

	// With Stored, reuses 40, prefilters 10, fetches 300, defers 10.
	_, d := gqlDoer(list, details)
	var stats srcutil.DetailStats
	src, err := NewWithForms(d, FormOptions{
		Known:  func(posting.Key) (posting.Posting, bool) { return posting.Posting{}, false },
		Stored: func(sources.Board) []posting.Posting { return stored },
		DropListed: func(p posting.Posting) bool {
			for i := 41; i <= 50; i++ {
				if p.Title == fmt.Sprintf("Role %d", i) {
					return true
				}
			}
			return false
		},
		DetailReport: func(_ sources.Board, st srcutil.DetailStats) { stats = st },
	})
	if err != nil {
		t.Fatal(err)
	}
	src.(*source).now = func() time.Time { return fixedNow }
	got, err := src.List(context.Background(), board)
	if err != nil {
		t.Fatalf("with Stored failed: %v", err)
	}
	if stats.Listed != total || stats.Reused != 40 || stats.Prefiltered != 10 || stats.Fetched != MaxDetails || stats.Deferred != 10 || len(got) != 340 {
		t.Fatalf("stats=%+v len=%d", stats, len(got))
	}
	// 1 posting-API 404 + 1 board list + 300 detail requests = 302.
	if len(d.URLs()) != 302 {
		t.Fatalf("urls=%d, want 302", len(d.URLs()))
	}
}

func TestJobBoardFormFailureCircuitBreaker(t *testing.T) {
	const total = 10
	var listJobs []string
	for i := range total {
		listJobs = append(listJobs, fmt.Sprintf(`{"id":"j%d","title":"Role %d"}`, i+1, i+1))
	}
	list := gqlList("["+strings.Join(listJobs, ",")+"]", "")
	var withFormCount, withoutFormCount atomic.Int32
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
				withFormCount.Add(1)
				return srctest.Reply{Status: 200, Body: []byte(`{"errors":[{"message":"form field broken"}],"data":{"jobPosting":null}}`)}, true
			}
			withoutFormCount.Add(1)
			return srctest.Reply{Status: 200, Body: []byte(gqlDetail(jobJSON(req.Variables.ID, "Role", "Eng", "NYC", "Hybrid", "<p>Body</p>", "", true)))}, true
		default:
			return srctest.Reply{}, false
		}
	})
	s := &source{d: d, now: func() time.Time { return fixedNow }}
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatalf("circuit breaker failed: %v", err)
	}
	if len(got) != total {
		t.Fatalf("got %d postings, want %d", len(got), total)
	}
	if gotWith, gotWithout := int(withFormCount.Load()), int(withoutFormCount.Load()); gotWith != maxFormFailures || gotWithout != total {
		t.Fatalf("withForm=%d withoutForm=%d, want %d and %d", gotWith, gotWithout, maxFormFailures, total)
	}
}

func TestJobBoardGoneBadRowsAndRateLimit(t *testing.T) {
	list4 := gqlList(`[{"id":"a","title":"A"},{"id":"b","title":"B"},{"id":"c","title":"C"},{"id":"d","title":"D"}]`, "")
	okDetail := func(id string) srctest.Reply {
		return srctest.Reply{Status: 200, Body: []byte(gqlDetail(jobJSON(id, "Title "+id, "", "", "", "<p>Body</p>", "", true)))}
	}
	goneCases := map[string]srctest.Reply{
		"404":  {Status: 404, Body: []byte(`{}`)},
		"410":  {Status: 410, Body: []byte(`{}`)},
		"null": {Status: 200, Body: []byte(`{"data":{"jobPosting":null}}`)},
	}
	for name, rep := range goneCases {
		t.Run("gone_"+name, func(t *testing.T) {
			s, _ := gqlDoer(list4, map[string]srctest.Reply{
				"a": okDetail("a"), "b": rep, "c": okDetail("c"), "d": okDetail("d"),
			})
			got, err := s.List(context.Background(), board)
			if err != nil || len(got) != 3 {
				t.Fatalf("1 of 4 gone: got=%d err=%v", len(got), err)
			}
			// 2 of 4 gone fails over MaxGone(4)=1.
			s2, _ := gqlDoer(list4, map[string]srctest.Reply{
				"a": okDetail("a"), "b": rep, "c": rep, "d": okDetail("d"),
			})
			if got, err := s2.List(context.Background(), board); err == nil || got != nil || errors.Is(err, ErrBoardNotFound) {
				t.Fatalf("2 of 4 gone: got=%v err=%v", got, err)
			}
		})
	}

	// Bad row (empty title) is skipped with BadRowSink and reported once.
	listBad := gqlList(`[{"id":"a","title":"A"},{"id":"b"},{"id":"c","title":"C"},{"id":"d","title":"D"}]`, "")
	sBad, _ := gqlDoer(listBad, map[string]srctest.Reply{
		"a": okDetail("a"),
		"b": {Status: 200, Body: []byte(gqlDetail(`{"id":"b","isListed":true}`))},
		"c": okDetail("c"),
		"d": okDetail("d"),
	})
	var sinkCalls []int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	})
	ctx, count := srcutil.CountBadRows(ctx)
	gotBad, err := sBad.List(ctx, board)
	if err != nil || len(gotBad) != 3 {
		t.Fatalf("bad row with sink: got=%d err=%v", len(gotBad), err)
	}
	if len(sinkCalls) != 1 || sinkCalls[0] != 1 {
		t.Fatalf("sinkCalls=%v, want [1]", sinkCalls)
	}
	if lc := count(); lc.Total != 4 || lc.Skipped != 1 || lc.Held != 0 {
		t.Fatalf("CountBadRows=%+v", lc)
	}

	// Rate limit with Stored stops further requests and keeps read postings.
	_, dRL := gqlDoer(list4, map[string]srctest.Reply{
		"a": okDetail("a"),
		"b": {Status: 429, Header: http.Header{"Retry-After": {"0"}}},
		"c": okDetail("c"),
		"d": okDetail("d"),
	})
	var rlStats srcutil.DetailStats
	srcRL, err := NewWithForms(dRL, FormOptions{
		Known:        func(posting.Key) (posting.Posting, bool) { return posting.Posting{}, false },
		Stored:       func(sources.Board) []posting.Posting { return nil },
		DetailReport: func(_ sources.Board, st srcutil.DetailStats) { rlStats = st },
	})
	if err != nil {
		t.Fatal(err)
	}
	srcRL.(*source).now = func() time.Time { return fixedNow }
	gotRL, err := srcRL.List(context.Background(), board)
	if err != nil || len(gotRL) != 1 || rlStats.Fetched != 1 || rlStats.Unanswered != 3 {
		t.Fatalf("rate limit: got=%d stats=%+v err=%v", len(gotRL), rlStats, err)
	}
}

func TestJobBoardSecondaryLocations(t *testing.T) {
	list := gqlList(`[{"id":"j1","title":"Eng","locationName":"London, UK","secondaryLocations":[{"locationName":"San Francisco, CA"},{"locationName":"london, uk"}],"workplaceType":"Hybrid"}]`, "")
	detail := `{"id":"j1","title":"Eng","locationName":"London, UK","secondaryLocations":[{"locationName":"San Francisco, CA"},{"locationName":"New York, NY"}],"workplaceType":"Hybrid","descriptionHtml":"<p>Go</p>","isListed":true}`
	s, _ := gqlDoer(list, map[string]srctest.Reply{
		"j1": {Status: 200, Body: []byte(gqlDetail(detail))},
	})
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %d, %v", len(got), err)
	}
	want := "London, UK; San Francisco, CA; New York, NY"
	if got[0].Location != want {
		t.Fatalf("detail Location = %q, want %q", got[0].Location, want)
	}

	// When detail omits secondaryLocations, fall back to the list row's secondaryLocations.
	detailNoSec := `{"id":"j1","title":"Eng","locationName":"London, UK","workplaceType":"Hybrid","descriptionHtml":"<p>Go</p>","isListed":true}`
	s, _ = gqlDoer(list, map[string]srctest.Reply{
		"j1": {Status: 200, Body: []byte(gqlDetail(detailNoSec))},
	})
	got, err = s.List(context.Background(), board)
	if err != nil || len(got) != 1 {
		t.Fatalf("fallback: got %d, %v", len(got), err)
	}
	if want := "London, UK; San Francisco, CA"; got[0].Location != want {
		t.Fatalf("fallback Location = %q, want %q", got[0].Location, want)
	}
}
