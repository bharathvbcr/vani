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

	t.Run("malformed crawl-delay fails closed", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: 200, Body: []byte("User-agent: *\nCrawl-delay: soon\nAllow: /\n")},
		})
		_, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if !errors.Is(err, ErrRobotsUnavailable) {
			t.Fatalf("err = %v, want ErrRobotsUnavailable", err)
		}
	})

	t.Run("crawl-delay over 32 bytes fails closed", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: 200, Body: []byte("User-agent: *\nCrawl-delay: " + strings.Repeat("0", 33) + "\nAllow: /\n")},
		})
		_, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if !errors.Is(err, ErrRobotsUnavailable) {
			t.Fatalf("err = %v, want ErrRobotsUnavailable", err)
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

func TestResolveRedirectRobotsAndHopLimits(t *testing.T) {
	t.Run("allowed same-host 302 redirect resolves board", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://apply.workable.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://apply.workable.com/j/ABC123": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"/acme-hop/j/ABC123/"}},
			},
			"https://apply.workable.com/acme-hop/j/ABC123/": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte("<html><head><title>Acme Hop</title></head></html>"),
			},
		})
		res, err := Resolve(context.Background(), d, "https://apply.workable.com/j/ABC123", Options{Active: true})
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if len(res.Boards) != 1 || res.Boards[0].Board.ATS != posting.Workable || res.Boards[0].Board.Token != "acme-hop" {
			t.Fatalf("got %+v", res)
		}
		if res.FinalURL != "https://apply.workable.com/acme-hop/j/ABC123/" {
			t.Errorf("FinalURL = %q", res.FinalURL)
		}
		// robots.txt should only be fetched once for same-host hops.
		robotsHits := 0
		for _, u := range d.URLs() {
			if strings.HasSuffix(u, "/robots.txt") {
				robotsHits++
			}
		}
		if robotsHits != 1 {
			t.Errorf("robots.txt hits = %d, want 1 (urls=%v)", robotsHits, d.URLs())
		}
	})

	t.Run("disallowed same-host redirect fails before fetching target", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://apply.workable.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nDisallow: /private/\nAllow: /\n")},
			"https://apply.workable.com/j/ABC123": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"/private/j/ABC123/"}},
			},
			"https://apply.workable.com/private/j/ABC123/": {
				Status: 200,
				Body:   []byte("secret"),
			},
		})
		_, err := Resolve(context.Background(), d, "https://apply.workable.com/j/ABC123", Options{Active: true})
		if !errors.Is(err, ErrRobotsDisallowed) {
			t.Fatalf("err = %v, want ErrRobotsDisallowed", err)
		}
		for _, u := range d.URLs() {
			if strings.Contains(u, "/private/") {
				t.Errorf("fetched disallowed redirect target: %v", d.URLs())
			}
		}
	})

	t.Run("disallowed cross-host redirect fails before fetching target", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://acme.example/careers": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"https://other.example/secret-jobs"}},
			},
			"https://other.example/robots.txt":  {Status: 200, Body: []byte("User-agent: *\nDisallow: /secret-jobs\n")},
			"https://other.example/secret-jobs": {Status: 200, Body: []byte("secret")},
		})
		_, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if !errors.Is(err, ErrRobotsDisallowed) {
			t.Fatalf("err = %v, want ErrRobotsDisallowed", err)
		}
		for _, u := range d.URLs() {
			if u == "https://other.example/secret-jobs" {
				t.Errorf("fetched disallowed cross-host redirect target: %v", d.URLs())
			}
		}
	})

	t.Run("custom doer internal redirect checked against robots.txt", func(t *testing.T) {
		d := &customRedirectRobotsDoer{
			robotsByHost: map[string]string{
				"acme.example":  "User-agent: *\nAllow: /\n",
				"other.example": "User-agent: *\nDisallow: /blocked\n",
			},
			finalURL: "https://other.example/blocked",
		}
		_, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if !errors.Is(err, ErrRobotsDisallowed) {
			t.Fatalf("err = %v, want ErrRobotsDisallowed", err)
		}
	})

	t.Run("redirect hop limit enforced", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if strings.HasSuffix(r.URL, "/robots.txt") {
				return srctest.Reply{Status: 404}, true
			}
			return srctest.Reply{
				Status: http.StatusFound,
				Header: http.Header{"Location": {"https://acme.example/loop"}},
			}, true
		})
		_, err := Resolve(context.Background(), d, "https://acme.example/loop", Options{Active: true})
		if !errors.Is(err, egress.ErrTooManyRedirects) {
			t.Fatalf("err = %v, want egress.ErrTooManyRedirects", err)
		}
	})

	t.Run("redirect to non-https scheme rejected", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: 404},
			"https://acme.example/careers": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"http://acme.example/careers"}},
			},
		})
		_, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("err = %v, want ErrInvalidURL", err)
		}
	})
}

type customRedirectRobotsDoer struct {
	robotsByHost map[string]string
	finalURL     string
}

func (c *customRedirectRobotsDoer) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/robots.txt" {
		body, ok := c.robotsByHost[req.URL.Hostname()]
		if !ok {
			return &http.Response{StatusCode: 404, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: ioNopCloser(body), Request: req}, nil
	}
	fu, _ := url.Parse(c.finalURL)
	reqCopy := req.Clone(req.Context())
	reqCopy.URL = fu
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {"text/html"}},
		Body:       ioNopCloser("<html></html>"),
		Request:    reqCopy,
	}, nil
}

func TestResolveCrawlDelayWaits(t *testing.T) {
	t.Run("waits Crawl-delay after robots.txt and between same-host hops", func(t *testing.T) {
		var sleeps []time.Duration
		oldSleep := resolveSleep
		resolveSleep = func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		}
		t.Cleanup(func() { resolveSleep = oldSleep })

		d := srctest.New(map[string]srctest.Reply{
			"https://apply.workable.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nCrawl-delay: 2\nAllow: /\n")},
			"https://apply.workable.com/j/ABC123": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"/acme-delay/j/ABC123/"}},
			},
			"https://apply.workable.com/acme-delay/j/ABC123/": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte("<html><head><title>Acme Delay</title></head></html>"),
			},
		})

		res, err := Resolve(context.Background(), d, "https://apply.workable.com/j/ABC123", Options{Active: true})
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if len(res.Boards) != 1 || res.Boards[0].Board.Token != "acme-delay" {
			t.Fatalf("got %+v", res)
		}
		// Expect two 2s waits: one between /robots.txt and /j/ABC123, and one before /acme-delay/j/ABC123/.
		if len(sleeps) != 2 || sleeps[0] != 2*time.Second || sleeps[1] != 2*time.Second {
			t.Fatalf("sleeps = %v, want [2s 2s]", sleeps)
		}
	})

	t.Run("context cancel interrupts real Crawl-delay sleep", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: 200, Body: []byte("User-agent: *\nCrawl-delay: 5\nAllow: /\n")},
			"https://acme.example/careers":    {Status: 200, Body: []byte("<html></html>")},
		})
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		_, err := Resolve(ctx, d, "https://acme.example/careers", Options{Active: true})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
		// Must not have fetched /careers after sleep was cancelled.
		if len(d.URLs()) != 1 {
			t.Errorf("urls = %v, want only robots.txt", d.URLs())
		}
	})
}

func TestResolveHostThrottleAndRobotsCache(t *testing.T) {
	t.Run("blocked host in HostThrottle makes zero requests", func(t *testing.T) {
		now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(map[string]srcutil.HostCooldown{
			"apply.workable.com": {Runs: 3, Last: now.Add(-time.Minute)},
		}, func() time.Time { return now })
		ctx := srcutil.WithHostThrottle(context.Background(), th)

		d := srctest.New(map[string]srctest.Reply{
			"https://apply.workable.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://apply.workable.com/j/ABC123":   {Status: 200, Body: []byte("<html></html>")},
		})
		_, err := Resolve(ctx, d, "https://apply.workable.com/j/ABC123", Options{Active: true})
		if !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("err = %v, want srcutil.ErrRateLimited", err)
		}
		if len(d.URLs()) != 0 {
			t.Errorf("blocked host received requests: %v", d.URLs())
		}
	})

	t.Run("HTTP 429 records cooldown in HostThrottle", func(t *testing.T) {
		now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
		ctx := srcutil.WithHostThrottle(srcutil.WithRetryBudget(context.Background(), 0), th)

		d := srctest.New(map[string]srctest.Reply{
			"https://apply.workable.com/robots.txt": {Status: 404},
			"https://apply.workable.com/j/ABC123": {
				Status: http.StatusTooManyRequests,
				Header: http.Header{"Retry-After": {"3600"}},
			},
		})
		_, err := Resolve(ctx, d, "https://apply.workable.com/j/ABC123", Options{Active: true})
		if !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("err = %v, want srcutil.ErrRateLimited", err)
		}
		if _, ok := th.Cooldowns()["apply.workable.com"]; !ok {
			t.Fatalf("HostThrottle missing apply.workable.com cooldown: %+v", th.Cooldowns())
		}
	})

	t.Run("shared RobotsCache reused across Resolve calls", func(t *testing.T) {
		var sleeps []time.Duration
		oldSleep := resolveSleep
		resolveSleep = func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		}
		t.Cleanup(func() { resolveSleep = oldSleep })

		d := srctest.New(map[string]srctest.Reply{
			"https://apply.workable.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nCrawl-delay: 1\nAllow: /\n")},
			"https://apply.workable.com/j/ONE": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><head><link rel="canonical" href="https://apply.workable.com/acme-one/j/ONE/"></head></html>`),
			},
			"https://apply.workable.com/j/TWO": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><head><link rel="canonical" href="https://apply.workable.com/acme-two/j/TWO/"></head></html>`),
			},
		})

		cache := page.NewRobotsCache(16, 1<<20)
		ctx := page.WithRobotsCache(context.Background(), cache)

		if _, err := Resolve(ctx, d, "https://apply.workable.com/j/ONE", Options{Active: true}); err != nil {
			t.Fatalf("first Resolve: %v", err)
		}
		if _, err := Resolve(ctx, d, "https://apply.workable.com/j/TWO", Options{Active: true}); err != nil {
			t.Fatalf("second Resolve: %v", err)
		}
		robotsHits := 0
		for _, u := range d.URLs() {
			if strings.HasSuffix(u, "/robots.txt") {
				robotsHits++
			}
		}
		if robotsHits != 1 {
			t.Errorf("robots.txt hits = %d, want 1 across two calls (urls=%v)", robotsHits, d.URLs())
		}
		// Only the first call fetched robots.txt, but both calls wait the
		// Crawl-delay before their page: /j/TWO follows /j/ONE on the same host,
		// and a cached robots.txt says nothing of when the host was last asked.
		// (#416 skipped the second wait, which fetched /j/TWO right after /j/ONE.)
		if len(sleeps) != 2 || sleeps[0] != time.Second || sleeps[1] != time.Second {
			t.Errorf("sleeps = %v, want [1s 1s]", sleeps)
		}
	})
}

func TestResolvePerAttemptTimeoutAnd429Retries(t *testing.T) {
	t.Run("transient 429 retry longer than RequestTimeout succeeds", func(t *testing.T) {
		var waits []time.Duration
		t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, d time.Duration) error {
			waits = append(waits, d)
			timer := time.NewTimer(60 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}))

		pageHits := 0
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if r.URL == "https://apply.workable.com/robots.txt" {
				return srctest.Reply{Status: http.StatusNotFound}, true
			}
			if r.URL == "https://apply.workable.com/j/ABC123" {
				pageHits++
				if pageHits == 1 {
					return srctest.Reply{
						Status: http.StatusTooManyRequests,
						Header: http.Header{"Retry-After": {"20"}},
					}, true
				}
				return srctest.Reply{
					Status: http.StatusOK,
					Header: http.Header{"Content-Type": {"text/html"}},
					Body:   []byte(`<html><head><link rel="canonical" href="https://apply.workable.com/acme-retry/j/ABC123/"></head></html>`),
				}, true
			}
			return srctest.Reply{}, false
		})

		ctx := srcutil.WithRetryBudget(context.Background(), srcutil.BoardRetryBudget)
		res, err := Resolve(ctx, d, "https://apply.workable.com/j/ABC123", Options{
			Active:         true,
			RequestTimeout: 25 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if len(res.Boards) != 1 || res.Boards[0].Board.Token != "acme-retry" {
			t.Fatalf("got %+v", res)
		}
		if pageHits != 2 {
			t.Fatalf("pageHits = %d, want 2", pageHits)
		}
		if len(waits) != 1 || waits[0] != 20*time.Second {
			t.Fatalf("waits = %v, want [20s]", waits)
		}
	})

	t.Run("persistent 429 longer than RequestTimeout returns ErrRateLimited and records cooldown", func(t *testing.T) {
		var waits []time.Duration
		t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, d time.Duration) error {
			waits = append(waits, d)
			timer := time.NewTimer(50 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}))

		now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
		d := srctest.New(map[string]srctest.Reply{
			"https://apply.workable.com/robots.txt": {Status: http.StatusNotFound},
			"https://apply.workable.com/j/ABC123": {
				Status: http.StatusTooManyRequests,
				Header: http.Header{"Retry-After": {"20"}},
			},
		})

		ctx := srcutil.WithHostThrottle(srcutil.WithRetryBudget(context.Background(), 25*time.Second), th)
		_, err := Resolve(ctx, d, "https://apply.workable.com/j/ABC123", Options{
			Active:         true,
			RequestTimeout: 25 * time.Millisecond,
		})
		if !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("err = %v, want srcutil.ErrRateLimited", err)
		}
		if len(waits) != 1 || waits[0] != 20*time.Second {
			t.Fatalf("waits = %v, want [20s]", waits)
		}
		if _, ok := th.Cooldowns()["apply.workable.com"]; !ok {
			t.Fatalf("HostThrottle missing apply.workable.com cooldown: %+v", th.Cooldowns())
		}
	})

	t.Run("hung page fetch aborts at RequestTimeout without retrying", func(t *testing.T) {
		pageHits := 0
		d := &hungPageDoer{onPage: func() { pageHits++ }}
		start := time.Now()
		_, err := Resolve(srcutil.WithRetryBudget(context.Background(), srcutil.BoardRetryBudget), d, "https://acme.example/careers", Options{
			Active:         true,
			RequestTimeout: 30 * time.Millisecond,
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("took %s, expected fast timeout", time.Since(start))
		}
		if pageHits != 1 {
			t.Fatalf("pageHits = %d, want 1", pageHits)
		}
	})
}

type hungPageDoer struct {
	onPage func()
}

func (h *hungPageDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/robots.txt" {
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
	}
	if h.onPage != nil {
		h.onPage()
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
