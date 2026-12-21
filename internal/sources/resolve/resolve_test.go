package resolve

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/site"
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

func TestResolveDeterministicRegionalBoards(t *testing.T) {
	cases := []struct {
		name      string
		rawURL    string
		wantATS   posting.ATS
		wantToken string
		wantHost  string
	}{
		{
			name:      "oracle vanity co.uk",
			rawURL:    "https://enterpriseplatform.dell.co.uk/hcmUI/CandidateExperience/en/sites/CX/jobs",
			wantATS:   posting.OracleHCM,
			wantToken: "dell/CX",
			wantHost:  "enterpriseplatform.dell.co.uk",
		},
		{
			name:      "ziprecruiter co.uk",
			rawURL:    "https://www.ziprecruiter.co.uk/jobs/acme",
			wantATS:   posting.ZipRecruiter,
			wantToken: "ziprecruiter",
		},
		{
			name:      "ziprecruiter ca bare",
			rawURL:    "https://ziprecruiter.ca/jobs/acme",
			wantATS:   posting.ZipRecruiter,
			wantToken: "ziprecruiter",
		},
		{
			name:      "dice co.uk",
			rawURL:    "https://www.dice.co.uk/job-detail/abc",
			wantATS:   posting.Dice,
			wantToken: "dice",
		},
		{
			name:      "jibe vendor host",
			rawURL:    "https://amd.jibeapply.com/jobs?keywords=gpu",
			wantATS:   posting.Jibe,
			wantToken: "amd",
			wantHost:  "amd.jibeapply.com",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := srctest.New(map[string]srctest.Reply{})
			res, err := Resolve(context.Background(), d, tc.rawURL, Options{Active: false})
			if err != nil {
				t.Fatal(err)
			}
			if res.Ambiguous || res.Method != "deterministic" || len(res.Boards) != 1 {
				t.Fatalf("got %+v, want deterministic single board", res)
			}
			b := res.Boards[0].Board
			if b.ATS != tc.wantATS || b.Token != tc.wantToken || b.Host != tc.wantHost {
				t.Errorf("board = %+v, want %s/%s host %q", b, tc.wantATS, tc.wantToken, tc.wantHost)
			}
			if len(d.URLs()) != 0 {
				t.Errorf("deterministic resolve made requests: %v", d.URLs())
			}
		})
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

func TestResolveSuccessFactors(t *testing.T) {
	t.Run("deterministic hosted RCM", func(t *testing.T) {
		res, err := Resolve(context.Background(), nil, "https://career8.sapsf.com/career?company=AcmeCorp&career_ns=job_listing_summary", Options{})
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if res.Method != "deterministic" || len(res.Boards) != 1 {
			t.Fatalf("res = %+v, want 1 deterministic board", res)
		}
		b := res.Boards[0].Board
		if b.ATS != posting.SuccessFactors || b.Host != "career8.sapsf.com" || b.Token != "AcmeCorp" {
			t.Fatalf("board = %+v", b)
		}
	})

	t.Run("active embedded RCM iframe", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://careers.acme.example/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://careers.acme.example/jobs": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><head><title>Acme Careers</title></head><body><iframe src="https://career5.successfactors.eu/career?company=AcmeEU"></iframe></body></html>`),
			},
		})
		res, err := Resolve(context.Background(), d, "https://careers.acme.example/jobs", Options{Active: true})
		if err != nil {
			t.Fatalf("Resolve iframe: %v", err)
		}
		if res.Method != "active" || len(res.Boards) != 1 {
			t.Fatalf("res = %+v, want 1 active iframe board", res)
		}
		b := res.Boards[0].Board
		if b.ATS != posting.SuccessFactors || b.Host != "career5.successfactors.eu" || b.Token != "AcmeEU" || res.Boards[0].Source != "iframe" {
			t.Fatalf("candidate = %+v", res.Boards[0])
		}
	})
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

	t.Run("vanity domain fallback to site.Discover obeys HostThrottle", func(t *testing.T) {
		now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
		ctx := srcutil.WithHostThrottle(srcutil.WithRetryBudget(context.Background(), 0), th)

		// Initial active fetch of https://acme.com/careers returns 200 HTML with no
		// ATS link, triggering Check 4 fallback to site.Discover. site.Discover then
		// receives HTTP 429 on /sitemap.xml and records the cooldown in th.
		d1 := srctest.New(map[string]srctest.Reply{
			"https://acme.com/robots.txt": {Status: http.StatusNotFound},
			"https://acme.com/careers": {
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><head><title>Acme Careers</title></head><body>Join us</body></html>`),
			},
			"https://acme.com/sitemap.xml": {
				Status: http.StatusTooManyRequests,
				Header: http.Header{"Retry-After": {"3600"}},
			},
			"https://acme.com/": {
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><body>Home</body></html>`),
			},
		})
		_, err := Resolve(ctx, d1, "https://acme.com/careers", Options{Active: true})
		if !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("first Resolve err = %v, want srcutil.ErrRateLimited", err)
		}
		if _, ok := th.Cooldowns()["acme.com"]; !ok {
			t.Fatalf("HostThrottle missing acme.com cooldown after site fallback 429: %+v", th.Cooldowns())
		}

		// A follow-up Resolve during the recorded cooldown makes zero requests.
		th2 := srcutil.NewHostThrottle(th.Cooldowns(), func() time.Time { return now.Add(time.Minute) })
		ctx2 := srcutil.WithHostThrottle(context.Background(), th2)
		d2 := srctest.New(map[string]srctest.Reply{
			"https://acme.com/robots.txt": {Status: http.StatusOK, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://acme.com/careers": {
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><body>Careers</body></html>`),
			},
		})
		_, err = Resolve(ctx2, d2, "https://acme.com/careers", Options{Active: true})
		if !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("second Resolve err = %v, want srcutil.ErrRateLimited", err)
		}
		if len(d2.URLs()) != 0 {
			t.Fatalf("blocked vanity host received requests: %v", d2.URLs())
		}
	})
}

type cappedTLSDoer struct {
	client   *http.Client
	maxBytes int64
}

func (c *cappedTLSDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	resp, err := c.client.Do(req.WithContext(ctx))
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	resp.Body = &resolveLimitedBody{rc: resp.Body, remaining: c.maxBytes}
	return resp, nil
}

type resolveLimitedBody struct {
	rc        io.ReadCloser
	remaining int64
	over      bool
}

func (b *resolveLimitedBody) Read(p []byte) (int, error) {
	if b.over {
		return 0, egress.ErrBodyTooLarge
	}
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining <= 0 {
		var one [1]byte
		n, err := b.rc.Read(one[:])
		if n > 0 {
			b.over = true
			return 0, egress.ErrBodyTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.rc.Read(p)
	b.remaining -= int64(n)
	return n, err
}

func (b *resolveLimitedBody) Close() error { return b.rc.Close() }

func newResolveTLSTestDoer(t *testing.T, srv *httptest.Server, noRedirects bool, maxBytes int64) egress.Doer {
	t.Helper()
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	tr.TLSClientConfig.ServerName = "127.0.0.1"
	t.Cleanup(tr.CloseIdleConnections)

	hc := &http.Client{Transport: tr}
	if noRedirects {
		hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return &cappedTLSDoer{client: hc, maxBytes: maxBytes}
}

func TestResolveRedirectedRobotsSiteFallbackAndBodyCaps(t *testing.T) {
	padding := strings.Repeat("x", 3<<20)
	largeSitemap := fmt.Sprintf(
		`<?xml version="1.0" encoding="UTF-8"?><urlset><!-- %s --><url><loc>https://jobs.ashbyhq.com/vanity-large/42</loc></url></urlset>`,
		padding,
	)
	oversizedHTML := "<html><body>" + strings.Repeat("a", int(MaxBodyBytes)+1024) + "</body></html>"

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			w.Header().Set("Location", "/static/robots.txt")
			w.WriteHeader(http.StatusMovedPermanently)
		case "/static/robots.txt":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "User-agent: *\nAllow: /\n")
		case "/careers":
			w.Header().Set("Location", "/careers/")
			w.WriteHeader(http.StatusPermanentRedirect)
		case "/careers/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `<html><head><title>Vanity Co</title></head><body>Explore roles</body></html>`)
		case "/sitemap.xml":
			w.Header().Set("Location", "/sitemaps/main.xml")
			w.WriteHeader(http.StatusFound)
		case "/sitemaps/main.xml":
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, largeSitemap)
		case "/":
			w.Header().Set("Location", "/home")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "/home":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `<html><head><title>Vanity Co</title></head><body>Home</body></html>`)
		case "/huge":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, oversizedHTML)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for _, noRedirects := range []bool{true, false} {
		mode := "follow"
		if noRedirects {
			mode = "no-redirects"
		}
		t.Run(mode+"/3MiB sitemap fallback succeeds", func(t *testing.T) {
			d := newResolveTLSTestDoer(t, srv, noRedirects, site.MaxSitemapBytes+1)
			res, err := Resolve(context.Background(), d, "https://vanity.example/careers", Options{Active: true})
			if err != nil {
				t.Fatalf("Resolve(%s): %v", mode, err)
			}
			if res.Method != "site" || len(res.Boards) != 1 || res.Boards[0].Board.ATS != posting.Ashby || res.Boards[0].Board.Token != "vanity-large" {
				t.Fatalf("unexpected result: %+v", res)
			}
		})

		t.Run(mode+"/HTML over 2MiB still rejected by resolve.fetchURL", func(t *testing.T) {
			d := newResolveTLSTestDoer(t, srv, noRedirects, site.MaxSitemapBytes+1)
			_, err := Resolve(context.Background(), d, "https://vanity.example/huge", Options{Active: true})
			if !errors.Is(err, ErrBodyTooLarge) {
				t.Fatalf("Resolve(/huge, %s) err = %v, want ErrBodyTooLarge", mode, err)
			}
		})
	}
}

func TestResolveATSRedirectShortCircuitAndSiteHostPropagation(t *testing.T) {
	t.Run("cross-host ATS redirect short-circuits without contacting ATS host", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			switch r.URL {
			case "https://acme.example/robots.txt":
				return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}, true
			case "https://acme.example/careers":
				return srctest.Reply{
					Status: http.StatusFound,
					Header: http.Header{"Location": {"https://boards.greenhouse.io/acme"}},
				}, true
			default:
				return srctest.Reply{Err: egress.ErrNotAllowed}, true
			}
		})

		res, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if res.Method != "active" || res.FinalURL != "https://boards.greenhouse.io/acme" {
			t.Fatalf("unexpected result: %+v", res)
		}
		if len(res.Boards) != 1 {
			t.Fatalf("boards = %+v, want 1", res.Boards)
		}
		b := res.Boards[0].Board
		if b.ATS != posting.Greenhouse || b.Token != "acme" || b.Domain != "acme.example" {
			t.Errorf("board = %+v, want gh/acme domain=acme.example", b)
		}
		if res.Boards[0].Source != "redirect" {
			t.Errorf("source = %q, want redirect", res.Boards[0].Source)
		}
		for _, u := range d.URLs() {
			if strings.Contains(u, "greenhouse.io") {
				t.Errorf("contacted ATS host during redirect short-circuit: %v", d.URLs())
			}
		}
	})

	t.Run("apex to www to ATS redirect sets post-redirect Domain without contacting ATS", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			switch r.URL {
			case "https://acme.example/robots.txt", "https://www.acme.example/robots.txt":
				return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}, true
			case "https://acme.example/careers":
				return srctest.Reply{
					Status: http.StatusMovedPermanently,
					Header: http.Header{"Location": {"https://www.acme.example/careers"}},
				}, true
			case "https://www.acme.example/careers":
				return srctest.Reply{
					Status: http.StatusFound,
					Header: http.Header{"Location": {"https://jobs.lever.co/acme"}},
				}, true
			default:
				return srctest.Reply{Err: egress.ErrNotAllowed}, true
			}
		})

		res, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if len(res.Boards) != 1 {
			t.Fatalf("boards = %+v, want 1", res.Boards)
		}
		b := res.Boards[0].Board
		if b.ATS != posting.Lever || b.Token != "acme" || b.Domain != "www.acme.example" {
			t.Errorf("board = %+v, want lv/acme domain=www.acme.example", b)
		}
		for _, u := range d.URLs() {
			if strings.Contains(u, "lever.co") {
				t.Errorf("contacted ATS host: %v", d.URLs())
			}
		}
	})

	t.Run("apex to www redirect propagates post-redirect host to Check 4 site.Discover", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt":     {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://www.acme.example/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://acme.example/careers": {
				Status: http.StatusMovedPermanently,
				Header: http.Header{"Location": {"https://www.acme.example/careers"}},
			},
			"https://www.acme.example/careers": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><head><title>Acme</title></head><body>See roles</body></html>`),
			},
			"https://www.acme.example/sitemap.xml": {
				Status: 200,
				Header: http.Header{"Content-Type": {"application/xml"}},
				Body:   []byte(`<?xml version="1.0"?><urlset><url><loc>https://jobs.ashbyhq.com/acme-hq/1</loc></url></urlset>`),
			},
			"https://www.acme.example/": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><head><title>Acme</title></head><body>Home</body></html>`),
			},
		})

		res, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if res.Method != "site" || len(res.Boards) != 1 {
			t.Fatalf("got %+v", res)
		}
		b := res.Boards[0].Board
		if b.ATS != posting.Ashby || b.Token != "acme-hq" || b.Domain != "www.acme.example" {
			t.Errorf("board = %+v, want ab/acme-hq domain=www.acme.example", b)
		}
	})

	t.Run("unallowed cross-host redirect surfaces typed OffHostRedirectError", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			replies  map[string]srctest.Reply
			wantPath string
		}{
			{
				name: "robots redirect",
				replies: map[string]srctest.Reply{
					"https://acme.example/robots.txt": {
						Status: http.StatusMovedPermanently,
						Header: http.Header{"Location": {"https://www.acme.example/robots.txt"}},
					},
					"https://www.acme.example/robots.txt": {Err: egress.ErrNotAllowed},
				},
				wantPath: "/robots.txt",
			},
			{
				name: "page redirect",
				replies: map[string]srctest.Reply{
					"https://acme.example/robots.txt": {Status: 404},
					"https://acme.example/careers": {
						Status: http.StatusMovedPermanently,
						Header: http.Header{"Location": {"https://www.acme.example/careers"}},
					},
					"https://www.acme.example/robots.txt": {Err: egress.ErrNotAllowed},
				},
				wantPath: "/careers",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := srctest.New(tc.replies)
				_, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
				if !errors.Is(err, egress.ErrNotAllowed) {
					t.Fatalf("err = %v, want egress.ErrNotAllowed", err)
				}
				var offHost *site.OffHostRedirectError
				if !errors.As(err, &offHost) || offHost.Target == nil {
					t.Fatalf("err = %v, want *site.OffHostRedirectError", err)
				}
				if offHost.Domain != "acme.example" || offHost.Target.Hostname() != "www.acme.example" || offHost.Target.Path != tc.wantPath {
					t.Errorf("offHost = %+v, want domain=acme.example target=www.acme.example%s", offHost, tc.wantPath)
				}
			})
		}
	})
}

func TestResolveHeuristicVanityMatchIsInspectedNotTrusted(t *testing.T) {
	// careers.<host>/careers?domain=<d> only looks like Eightfold; the page
	// itself embeds Greenhouse. Resolution must read the page, not report an
	// Eightfold board from the URL shape.
	const vanity = "https://careers.acme.example/careers?domain=acme.example"
	page := srctest.Reply{
		Status: 200,
		Header: http.Header{"Content-Type": {"text/html"}},
		Body:   []byte(`<html><head><title>Acme</title></head><body><iframe src="https://boards.greenhouse.io/acme"></iframe></body></html>`),
	}
	allow := srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}
	for _, tc := range []struct {
		name  string
		input string
		extra map[string]srctest.Reply
	}{
		{
			name:  "redirect to heuristic vanity URL",
			input: "https://acme.example/jobs",
			extra: map[string]srctest.Reply{
				"https://acme.example/robots.txt": allow,
				"https://acme.example/jobs": {
					Status: http.StatusFound,
					Header: http.Header{"Location": {vanity}},
				},
			},
		},
		{name: "heuristic vanity URL given directly", input: vanity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := map[string]srctest.Reply{
				"https://careers.acme.example/robots.txt": allow,
				vanity: page,
			}
			for k, v := range tc.extra {
				replies[k] = v
			}
			d := srctest.New(replies)
			res, err := Resolve(context.Background(), d, tc.input, Options{Active: true})
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if len(res.Boards) != 1 {
				t.Fatalf("boards = %+v, want only the embedded Greenhouse board", res.Boards)
			}
			b := res.Boards[0].Board
			if b.ATS != posting.Greenhouse || b.Token != "acme" {
				t.Errorf("board = %+v, want gh/acme", b)
			}
			fetched := false
			for _, u := range d.URLs() {
				if u == vanity {
					fetched = true
				}
			}
			if !fetched {
				t.Errorf("vanity page was not inspected: %v", d.URLs())
			}
		})
	}

	t.Run("redirect to the vendor's own Eightfold host still short-circuits", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": allow,
			"https://acme.example/jobs": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"https://acme.eightfold.ai/careers?domain=acme.example"}},
			},
		})
		res, err := Resolve(context.Background(), d, "https://acme.example/jobs", Options{Active: true})
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if len(res.Boards) != 1 || res.Boards[0].Board.ATS != posting.Eightfold {
			t.Fatalf("boards = %+v, want one Eightfold board", res.Boards)
		}
		for _, u := range d.URLs() {
			if strings.Contains(u, "eightfold.ai") {
				t.Errorf("contacted the ATS host: %v", d.URLs())
			}
		}
	})
}

func TestResolveScriptEmbeds(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantATS   posting.ATS
		wantToken string
	}{
		{
			name:      "greenhouse US script embed",
			body:      `<html><head><title>Acme</title><script src="https://boards.greenhouse.io/embed/job_board/js?for=acme"></script></head><body></body></html>`,
			wantATS:   posting.Greenhouse,
			wantToken: "acme",
		},
		{
			name:      "greenhouse EU script embed",
			body:      `<html><head><title>Acme EU</title><script src="https://job-boards.eu.greenhouse.io/embed/job_board/js?for=acmeeu"></script></head><body></body></html>`,
			wantATS:   posting.Greenhouse,
			wantToken: "acmeeu",
		},
		{
			name:      "ashby script embed",
			body:      `<html><head><title>Acme</title><script src="https://jobs.ashbyhq.com/acme-ai/embed"></script></head><body></body></html>`,
			wantATS:   posting.Ashby,
			wantToken: "acme-ai",
		},
		{
			name:      "tenant subdomain script embed",
			body:      `<html><head><title>Acme</title><script src="https://acme.pinpointhq.com/embed.js"></script></head><body></body></html>`,
			wantATS:   posting.Pinpoint,
			wantToken: "acme",
		},
		{
			name:      "relative script src resolved against base href",
			body:      `<html><head><base href="https://boards.greenhouse.io/"><title>Acme</title><script src="embed/job_board/js?for=baseco"></script></head><body></body></html>`,
			wantATS:   posting.Greenhouse,
			wantToken: "baseco",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := srctest.New(map[string]srctest.Reply{
				"https://acme.example/robots.txt": {Status: http.StatusNotFound},
				"https://acme.example/careers": {
					Status: http.StatusOK,
					Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}},
					Body:   []byte(tc.body),
				},
			})
			res, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
			if err != nil {
				t.Fatalf("Resolve failed: %v", err)
			}
			if res.Method != "active" || len(res.Boards) != 1 {
				t.Fatalf("got %+v, want 1 active board", res)
			}
			got := res.Boards[0]
			if got.Board.ATS != tc.wantATS || got.Board.Token != tc.wantToken {
				t.Errorf("board = %+v, want %s/%s", got.Board, tc.wantATS, tc.wantToken)
			}
			if got.Source != "script" {
				t.Errorf("source = %q, want %q", got.Source, "script")
			}
		})
	}
}

func TestResolveHTMLScanRegexRegressions(t *testing.T) {
	t.Run("commented-out canonical tag is ignored", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: http.StatusNotFound},
			"https://acme.example/careers": {
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body: []byte(`<html><head>
					<!-- <link rel="canonical" href="https://jobs.lever.co/commented-out"> -->
					<link rel="canonical" href="https://jobs.ashbyhq.com/real-board">
				</head><body>
					<a href="https://boards.greenhouse.io/untrusted-body-link">Apply</a>
				</body></html>`),
			},
		})
		res, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		if len(res.Boards) != 1 || res.Boards[0].Board.ATS != posting.Ashby || res.Boards[0].Board.Token != "real-board" {
			t.Fatalf("boards = %+v, want only ab/real-board", res.Boards)
		}
	})

	t.Run("quoted angle bracket in attribute does not truncate src", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: http.StatusNotFound},
			"https://acme.example/careers": {
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body: []byte(`<html><body>
					<iframe data-expr="a>b" title='c>d' src="https://boards.greenhouse.io/embed/job_board?for=quoted-co"></iframe>
				</body></html>`),
			},
		})
		res, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		if len(res.Boards) != 1 || res.Boards[0].Board.ATS != posting.Greenhouse || res.Boards[0].Board.Token != "quoted-co" {
			t.Fatalf("boards = %+v, want gh/quoted-co", res.Boards)
		}
		if res.Boards[0].Source != "iframe" {
			t.Errorf("source = %q, want iframe", res.Boards[0].Source)
		}
	})

	t.Run("tags after 512 matches are still extracted", func(t *testing.T) {
		manyMeta := strings.Repeat(`<meta name="x" content="y">`, 600)
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: http.StatusNotFound},
			"https://acme.example/careers": {
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body: []byte(`<html><head>` + manyMeta +
					`<script src="https://jobs.ashbyhq.com/after-512/embed"></script>` +
					`</head><body></body></html>`),
			},
		})
		res, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		if len(res.Boards) != 1 || res.Boards[0].Board.ATS != posting.Ashby || res.Boards[0].Board.Token != "after-512" {
			t.Fatalf("boards = %+v, want ab/after-512", res.Boards)
		}
		if res.Boards[0].Source != "script" {
			t.Errorf("source = %q, want script", res.Boards[0].Source)
		}
	})

	t.Run("truncated HTML records note", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: http.StatusNotFound},
			"https://acme.example/careers": {
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body: []byte(`<html><head>
					<link rel="canonical" href="https://jobs.ashbyhq.com/partial-board">
					<!-- unterminated comment`),
			},
		})
		res, err := Resolve(context.Background(), d, "https://acme.example/careers", Options{Active: true})
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		if len(res.Boards) != 1 || res.Boards[0].Board.Token != "partial-board" {
			t.Fatalf("boards = %+v, want partial-board", res.Boards)
		}
		foundNote := false
		for _, n := range res.Notes {
			if strings.Contains(n, "truncated:") && strings.Contains(n, "unterminated comment") {
				foundNote = true
				break
			}
		}
		if !foundNote {
			t.Errorf("notes = %v, want truncation note for unterminated comment", res.Notes)
		}
	})
}
