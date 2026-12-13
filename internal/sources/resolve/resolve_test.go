package resolve

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestResolveDeterministicNoNetwork(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{})
	res, err := Resolve(context.Background(), d, "https://job-boards.eu.greenhouse.io/prolific/jobs/123", Options{Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != "deterministic" || len(res.Boards) != 1 {
		t.Fatalf("got %+v", res)
	}
	if b := res.Boards[0].Board; b.ATS != posting.Greenhouse || b.Token != "prolific" {
		t.Errorf("board = %+v", b)
	}
	if len(d.URLs()) != 0 {
		t.Errorf("deterministic resolve made requests: %v", d.URLs())
	}
}

func TestResolveInactiveReturnsAmbiguousWithoutNetwork(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{})
	res, err := Resolve(context.Background(), d, "https://apply.workable.com/j/ABC123", Options{Active: false})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Ambiguous || len(res.Boards) != 0 || res.Method != "deterministic" {
		t.Fatalf("got %+v", res)
	}
	if len(d.URLs()) != 0 {
		t.Errorf("inactive resolve made requests: %v", d.URLs())
	}
}

func TestResolveWorkableShortlinkViaCanonical(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://apply.workable.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
		"https://apply.workable.com/j/ABC123": {
			Status: 200,
			Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}},
			Body: []byte(`<!doctype html><html><head>
				<title>ML Engineer - Acme</title>
				<meta property="og:site_name" content="Acme Corp">
				<link rel="canonical" href="https://apply.workable.com/acme-corp/j/ABC123/">
			</head><body>
				<a href="https://boards.greenhouse.io/untrusted-in-jd/jobs/999">ignore jd links</a>
			</body></html>`),
		},
	})
	res, err := Resolve(context.Background(), d, "https://apply.workable.com/j/ABC123", Options{Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != "active" || len(res.Boards) != 1 {
		t.Fatalf("got %+v", res)
	}
	b := res.Boards[0].Board
	if b.ATS != posting.Workable || b.Token != "acme-corp" || b.Company != "Acme Corp" {
		t.Errorf("board = %+v", b)
	}
	if res.Boards[0].Source != "canonical" {
		t.Errorf("source = %q, want canonical", res.Boards[0].Source)
	}
}

func TestResolveVanityCareersWithEmbeddedIframe(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://acme.example/robots.txt": {Status: 404},
		"https://acme.example/careers": {
			Status: 200,
			Header: http.Header{"Content-Type": {"text/html"}},
			Body: []byte(`<!doctype html><html><head>
				<meta property="og:site_name" content="Acme">
			</head><body>
				<iframe src="https://boards.greenhouse.io/embed/job_board?for=acme"></iframe>
				<a href="https://jobs.lever.co/untrusted-body-link/1">untrusted</a>
			</body></html>`),
		},
	})
	res, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != "active" || len(res.Boards) != 1 {
		t.Fatalf("got %+v", res)
	}
	b := res.Boards[0].Board
	if b.ATS != posting.Greenhouse || b.Token != "acme" || b.Company != "Acme" || b.Domain != "acme.example" {
		t.Errorf("board = %+v", b)
	}
	if res.Boards[0].Source != "iframe" {
		t.Errorf("source = %q, want iframe", res.Boards[0].Source)
	}
}

func TestResolveVanityCareersFallsBackToSiteDiscover(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://beta.example/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
		"https://beta.example/careers":    {Status: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: []byte(`<html><head><title>Beta</title></head><body>See our roles</body></html>`)},
		"https://beta.example/sitemap.xml": {
			Status: 200,
			Header: http.Header{"Content-Type": {"application/xml"}},
			Body:   []byte(`<?xml version="1.0"?><urlset><url><loc>https://jobs.ashbyhq.com/beta-ai/123</loc></url></urlset>`),
		},
		"https://beta.example/": {Status: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: []byte(`<html><head><title>Beta</title></head><body></body></html>`)},
	})
	res, err := Resolve(context.Background(), d, "https://beta.example/careers", Options{Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != "site" || len(res.Boards) != 1 {
		t.Fatalf("got %+v", res)
	}
	if b := res.Boards[0].Board; b.ATS != posting.Ashby || b.Token != "beta-ai" {
		t.Errorf("board = %+v", b)
	}
}

func TestResolveRefusesSecurityAndRobotsViolations(t *testing.T) {
	t.Run("non-https URL", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{})
		_, err := Resolve(context.Background(), d, "http://acme.example/careers", Options{Active: true})
		if !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("err = %v, want ErrInvalidURL", err)
		}
		if len(d.URLs()) != 0 {
			t.Errorf("made requests for http URL: %v", d.URLs())
		}
	})

	t.Run("ip literal", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{})
		_, err := Resolve(context.Background(), d, "https://127.0.0.1/careers", Options{Active: true})
		if !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("err = %v, want ErrInvalidURL", err)
		}
	})

	t.Run("robots disallowed", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: 200, Body: []byte("User-agent: *\nDisallow: /careers\n")},
			"https://acme.example/careers":    {Status: 200, Body: []byte(`<iframe src="https://jobs.lever.co/acme"></iframe>`)},
		})
		_, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if !errors.Is(err, ErrRobotsDisallowed) {
			t.Fatalf("err = %v, want ErrRobotsDisallowed", err)
		}
		if len(d.URLs()) != 1 {
			t.Errorf("fetched disallowed page: %v", d.URLs())
		}
	})

	t.Run("robots unreadable fails closed", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: 503},
		})
		_, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if !errors.Is(err, ErrRobotsUnavailable) {
			t.Fatalf("err = %v, want ErrRobotsUnavailable", err)
		}
	})

	t.Run("crawl-delay over 10s fails closed", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: 200, Body: []byte("User-agent: *\nCrawl-delay: 15\nAllow: /\n")},
		})
		_, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if !errors.Is(err, ErrCrawlDelayTooLong) {
			t.Fatalf("err = %v, want ErrCrawlDelayTooLong", err)
		}
	})

	t.Run("oversized body", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: 404},
			"https://acme.example/careers":    {Status: 200, Body: []byte(strings.Repeat("x", 2048))},
		})
		_, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true, MaxBodyBytes: 1024})
		if !errors.Is(err, ErrBodyTooLarge) {
			t.Fatalf("err = %v, want ErrBodyTooLarge", err)
		}
	})

	t.Run("cross-host redirect refused by egress allowlist", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if strings.HasSuffix(r.URL, "/robots.txt") {
				return srctest.Reply{Status: 404}, true
			}
			return srctest.Reply{Err: egress.ErrNotAllowed}, true
		})
		_, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if !errors.Is(err, egress.ErrNotAllowed) {
			t.Fatalf("err = %v, want egress.ErrNotAllowed", err)
		}
	})

	t.Run("context canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		d := srctest.New(map[string]srctest.Reply{})
		_, err := Resolve(ctx, d, "https://acme.example/careers", Options{Active: true})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})

	t.Run("timeout cancellation", func(t *testing.T) {
		d := &blockingDoer{}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err := Resolve(ctx, d, "https://acme.example/careers", Options{Active: true, RequestTimeout: 50 * time.Millisecond})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
	})
}

type blockingDoer struct{}

func (*blockingDoer) Do(ctx context.Context, _ *http.Request) (*http.Response, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestResolveWorkableShortlinkViaRedirect(t *testing.T) {
	d := &redirectDoer{
		robotsStatus: 404,
		finalURL:     "https://apply.workable.com/acme-redirect/j/ABC123/",
		body:         "<html><head><title>Acme Redirect</title></head></html>",
	}
	res, err := Resolve(context.Background(), d, "https://apply.workable.com/j/ABC123", Options{Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Boards) != 1 || res.Boards[0].Board.ATS != posting.Workable || res.Boards[0].Board.Token != "acme-redirect" {
		t.Fatalf("got %+v", res)
	}
	if res.Boards[0].Source != "redirect" {
		t.Errorf("source = %q, want redirect", res.Boards[0].Source)
	}
}

type redirectDoer struct {
	robotsStatus int
	finalURL     string
	body         string
}

func (r *redirectDoer) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	if strings.HasSuffix(req.URL.Path, "/robots.txt") {
		return &http.Response{
			StatusCode: r.robotsStatus,
			Header:     http.Header{},
			Body:       http.NoBody,
			Request:    req,
		}, nil
	}
	fu, _ := url.Parse(r.finalURL)
	reqCopy := req.Clone(req.Context())
	reqCopy.URL = fu
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {"text/html"}},
		Body:       ioNopCloser(r.body),
		Request:    reqCopy,
	}, nil
}

func ioNopCloser(s string) *stringCloser { return &stringCloser{Reader: strings.NewReader(s)} }

type stringCloser struct{ *strings.Reader }

func (*stringCloser) Close() error { return nil }

func TestResolveUsesRobotsCacheAndHostThrottleAcrossRedirects(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
	cache := page.NewRobotsCache(16, 1<<20)
	ctx := page.WithRobotsCache(srcutil.WithHostThrottle(srcutil.WithRetryBudget(context.Background(), 0), th), cache)

	d := srctest.New(map[string]srctest.Reply{
		"https://short.example/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
		"https://short.example/go": {
			Status: 302,
			Header: http.Header{"Location": {"/step2"}},
		},
		"https://short.example/step2": {
			Status: 302,
			Header: http.Header{"Location": {"https://apply.workable.com/acme-corp/j/ABC123/"}},
		},
		"https://apply.workable.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
		"https://apply.workable.com/acme-corp/j/ABC123/": {
			Status: 200,
			Header: http.Header{"Content-Type": {"text/html"}},
			Body:   []byte(`<html><head><title>Acme Corp</title></head></html>`),
		},
	})

	res, err := Resolve(ctx, d, "https://short.example/go", Options{Active: true})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(res.Boards) != 1 || res.Boards[0].Board.ATS != posting.Workable || res.Boards[0].Board.Token != "acme-corp" {
		t.Fatalf("got %+v", res)
	}
	if res.Boards[0].Source != "redirect" {
		t.Errorf("source = %q, want redirect", res.Boards[0].Source)
	}

	// Verify short.example/robots.txt was fetched only once (cached across the
	// same-host /go -> /step2 redirect) and apply.workable.com/robots.txt was
	// fetched before the cross-host redirect target.
	urls := d.URLs()
	shortRobotsCount := 0
	workableRobotsIdx, workablePageIdx := -1, -1
	for i, u := range urls {
		switch u {
		case "https://short.example/robots.txt":
			shortRobotsCount++
		case "https://apply.workable.com/robots.txt":
			workableRobotsIdx = i
		case "https://apply.workable.com/acme-corp/j/ABC123/":
			workablePageIdx = i
		}
	}
	if shortRobotsCount != 1 {
		t.Errorf("short.example/robots.txt fetched %d times, want 1 (urls: %v)", shortRobotsCount, urls)
	}
	if workableRobotsIdx == -1 || workablePageIdx == -1 || workableRobotsIdx >= workablePageIdx {
		t.Errorf("redirected host robots.txt must be checked before page fetch (urls: %v)", urls)
	}
}

func TestResolveCrossHostRedirectPolicyFailures(t *testing.T) {
	t.Run("redirect to disallowed path fails closed before fetching target", func(t *testing.T) {
		ctx := page.WithRobotsCache(srcutil.WithRetryBudget(context.Background(), 0), page.NewRobotsCache(16, 1<<20))
		d := srctest.New(map[string]srctest.Reply{
			"https://short.example/robots.txt": {Status: 404},
			"https://short.example/go": {
				Status: 302,
				Header: http.Header{"Location": {"https://target.example/private/jobs"}},
			},
			"https://target.example/robots.txt":   {Status: 200, Body: []byte("User-agent: *\nDisallow: /private\n")},
			"https://target.example/private/jobs": {Status: 200, Body: []byte("should not be fetched")},
		})
		_, err := Resolve(ctx, d, "https://short.example/go", Options{Active: true})
		if !errors.Is(err, ErrRobotsDisallowed) {
			t.Fatalf("err = %v, want ErrRobotsDisallowed", err)
		}
		for _, u := range d.URLs() {
			if u == "https://target.example/private/jobs" {
				t.Fatalf("fetched disallowed redirect target: %v", d.URLs())
			}
		}
	})

	t.Run("redirect to host with Crawl-delay over 10s fails closed", func(t *testing.T) {
		ctx := srcutil.WithRetryBudget(context.Background(), 0)
		d := srctest.New(map[string]srctest.Reply{
			"https://short.example/robots.txt": {Status: 404},
			"https://short.example/go": {
				Status: 302,
				Header: http.Header{"Location": {"https://slow.example/careers"}},
			},
			"https://slow.example/robots.txt": {Status: 200, Body: []byte("User-agent: *\nCrawl-delay: 15\nAllow: /\n")},
			"https://slow.example/careers":    {Status: 200, Body: []byte("should not be fetched")},
		})
		_, err := Resolve(ctx, d, "https://short.example/go", Options{Active: true})
		if !errors.Is(err, ErrCrawlDelayTooLong) {
			t.Fatalf("err = %v, want ErrCrawlDelayTooLong", err)
		}
		for _, u := range d.URLs() {
			if u == "https://slow.example/careers" {
				t.Fatalf("fetched slow redirect target: %v", d.URLs())
			}
		}
	})

	t.Run("redirect to cooling host fails closed with zero requests to target", func(t *testing.T) {
		now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(map[string]srcutil.HostCooldown{
			"cooling.example": {Runs: 2, Last: now.Add(-1 * time.Minute)},
		}, func() time.Time { return now })
		ctx := srcutil.WithHostThrottle(srcutil.WithRetryBudget(context.Background(), 0), th)
		d := srctest.New(map[string]srctest.Reply{
			"https://short.example/robots.txt": {Status: 404},
			"https://short.example/go": {
				Status: 302,
				Header: http.Header{"Location": {"https://cooling.example/careers"}},
			},
			"https://cooling.example/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://cooling.example/careers":    {Status: 200, Body: []byte("should not be fetched")},
		})
		_, err := Resolve(ctx, d, "https://short.example/go", Options{Active: true})
		if !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("err = %v, want srcutil.ErrRateLimited", err)
		}
		for _, u := range d.URLs() {
			if strings.Contains(u, "cooling.example") {
				t.Fatalf("sent request to cooling redirect target: %v", d.URLs())
			}
		}
	})

	t.Run("HTTP 429 on redirected host records cooldown on redirected host only", func(t *testing.T) {
		now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
		ctx := srcutil.WithHostThrottle(srcutil.WithRetryBudget(context.Background(), 0), th)
		d := srctest.New(map[string]srctest.Reply{
			"https://short.example/robots.txt": {Status: 404},
			"https://short.example/go": {
				Status: 302,
				Header: http.Header{"Location": {"https://ratelimited.example/careers"}},
			},
			"https://ratelimited.example/robots.txt": {Status: 404},
			"https://ratelimited.example/careers": {
				Status: 429,
				Header: http.Header{"Retry-After": {"3600"}},
			},
		})
		_, err := Resolve(ctx, d, "https://short.example/go", Options{Active: true})
		if !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("err = %v, want srcutil.ErrRateLimited", err)
		}
		cd := th.Cooldowns()
		if _, ok := cd["ratelimited.example"]; !ok {
			t.Errorf("expected cooldown on ratelimited.example, got %+v", cd)
		}
		if _, ok := cd["short.example"]; ok {
			t.Errorf("initial host short.example must not be cooled, got %+v", cd)
		}
	})

	t.Run("redirect chain capped at MaxRedirects", func(t *testing.T) {
		ctx := page.WithRobotsCache(srcutil.WithRetryBudget(context.Background(), 0), page.NewRobotsCache(16, 1<<20))
		d := srctest.New(map[string]srctest.Reply{
			"https://loop.example/robots.txt": {Status: 404},
			"https://loop.example/0":          {Status: 302, Header: http.Header{"Location": {"/1"}}},
			"https://loop.example/1":          {Status: 302, Header: http.Header{"Location": {"/2"}}},
			"https://loop.example/2":          {Status: 302, Header: http.Header{"Location": {"/3"}}},
			"https://loop.example/3":          {Status: 302, Header: http.Header{"Location": {"/4"}}},
			"https://loop.example/4":          {Status: 302, Header: http.Header{"Location": {"/5"}}},
			"https://loop.example/5":          {Status: 302, Header: http.Header{"Location": {"/6"}}},
			"https://loop.example/6":          {Status: 200, Body: []byte("too far")},
		})
		_, err := Resolve(ctx, d, "https://loop.example/0", Options{Active: true})
		if !errors.Is(err, egress.ErrTooManyRedirects) {
			t.Fatalf("err = %v, want egress.ErrTooManyRedirects", err)
		}
	})

	t.Run("redirect to invalid URL fails closed", func(t *testing.T) {
		for _, badLoc := range []string{
			"http://target.example/careers",
			"https://target.example:8443/careers",
			"https://user:pass@target.example/careers",
			"https://127.0.0.1/careers",
		} {
			d := srctest.New(map[string]srctest.Reply{
				"https://short.example/robots.txt": {Status: 404},
				"https://short.example/go": {
					Status: 302,
					Header: http.Header{"Location": {badLoc}},
				},
			})
			_, err := Resolve(context.Background(), d, "https://short.example/go", Options{Active: true})
			if !errors.Is(err, ErrInvalidURL) {
				t.Errorf("Location %q: err = %v, want ErrInvalidURL", badLoc, err)
			}
		}
	})
}
