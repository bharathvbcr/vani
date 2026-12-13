package robots

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type stubDoer struct {
	mu     sync.Mutex
	handle func(ctx context.Context, req *http.Request) (*http.Response, error)
	urls   []string
}

func (s *stubDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.urls = append(s.urls, req.URL.String())
	s.mu.Unlock()
	return s.handle(ctx, req)
}

func (s *stubDoer) URLs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.urls...)
}

func TestParsePolicyAllowDisallowCrawlDelayAndSitemaps(t *testing.T) {
	body := strings.Join([]string{
		"\xef\xbb\xbf# comment",
		"User-agent: *",
		"Disallow: /private/",
		"Allow: /private/public",
		"Crawl-delay: 2.5",
		"Sitemap: https://acme.example/sitemap.xml",
		"Sitemap: https://other.example/evil.xml",
		"Sitemap: http://acme.example/insecure.xml",
		"Sitemap: https://acme.example/sitemap.xml", // duplicate
		"",
		"User-agent: Vani/0.1",
		"Disallow: /admin",
		"Crawl-delay: 4",
	}, "\n")

	pol := Parse([]byte(body), ProductAgent)
	if !pol.Fetched {
		t.Fatal("Fetched = false, want true")
	}
	// Named group for Vani beats "*": /private/ is allowed, /admin is disallowed.
	if !pol.Allowed("/private/x") {
		t.Error("expected /private/x allowed under named vani group")
	}
	if pol.Allowed("/admin/panel") {
		t.Error("expected /admin/panel disallowed under named vani group")
	}
	secs, err := pol.CrawlDelay()
	if err != nil || secs != 4 {
		t.Fatalf("CrawlDelay = %v, %v; want 4, nil", secs, err)
	}
	if dur, err := pol.CheckCrawlDelay(MaxCrawlDelaySeconds); err != nil || dur != 4*time.Second {
		t.Fatalf("CheckCrawlDelay = %v, %v; want 4s, nil", dur, err)
	}
	sms, notes := pol.Sitemaps("acme.example")
	if len(sms) != 1 || sms[0] != "https://acme.example/sitemap.xml" {
		t.Fatalf("Sitemaps = %v, want [https://acme.example/sitemap.xml]", sms)
	}
	if len(notes) != 2 {
		t.Fatalf("notes = %v, want 2 ignored sitemap notes", notes)
	}
}

func TestCheckCrawlDelayRejectsOverCap(t *testing.T) {
	pol := Parse([]byte("User-agent: *\nCrawl-delay: 11\n"), ProductAgent)
	if _, err := pol.CheckCrawlDelay(MaxCrawlDelaySeconds); !errors.Is(err, ErrCrawlDelayTooLong) {
		t.Fatalf("err = %v, want ErrCrawlDelayTooLong", err)
	}
}

func TestCheckingDoerBlocksDisallowedRedirectHop(t *testing.T) {
	d := &stubDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case "https://short.example/robots.txt":
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("User-agent: *\nAllow: /\n")), Request: req}, nil
		case "https://short.example/j/123":
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {"https://target.example/private/job"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		case "https://target.example/robots.txt":
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("User-agent: *\nDisallow: /private/\n")), Request: req}, nil
		case "https://target.example/private/job":
			t.Error("disallowed redirect target was fetched!")
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("secret")), Request: req}, nil
		default:
			return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
	}}

	cache := NewRobotsCache(16, 1<<20)
	ctx := WithCache(context.Background(), cache)
	cd := NewCheckingDoer(d, CheckOptions{Timeout: 2 * time.Second})
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://short.example/j/123", nil)
	resp, err := cd.Do(ctx, req)
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, ErrDisallowed) {
		t.Fatalf("err = %v, want ErrDisallowed", err)
	}
}

func TestCheckingDoerFollowsAllowedRedirectAndSharesCache(t *testing.T) {
	var robotsCalls int
	d := &stubDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case "https://apply.workable.com/robots.txt":
			robotsCalls++
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("User-agent: *\nAllow: /\n")), Request: req}, nil
		case "https://apply.workable.com/j/ABC123":
			return &http.Response{
				StatusCode: http.StatusMovedPermanently,
				Header:     http.Header{"Location": {"/acme/j/ABC123/"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		case "https://apply.workable.com/acme/j/ABC123/":
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: req}, nil
		default:
			return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
	}}

	cache := NewRobotsCache(16, 1<<20)
	ctx := WithCache(context.Background(), cache)
	cd := NewCheckingDoer(d, CheckOptions{Timeout: 2 * time.Second})
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://apply.workable.com/j/ABC123", nil)
	resp, err := cd.Do(ctx, req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.Request.URL.String() != "https://apply.workable.com/acme/j/ABC123/" {
		t.Fatalf("final URL = %s, want https://apply.workable.com/acme/j/ABC123/", resp.Request.URL)
	}
	if robotsCalls != 1 {
		t.Fatalf("robotsCalls = %d, want 1 (cached across same-host redirect)", robotsCalls)
	}
}

func TestCheckingDoerHonorsHostThrottleOnRedirectHop(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	th := srcutil.NewHostThrottle(nil, func() time.Time { return now })

	// Put target.example into a 429 cooldown via srcutil.GetExchange.
	rlDoer := &stubDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Retry-After": {"600"}},
			Body:       io.NopCloser(strings.NewReader("slow down")),
			Request:    req,
		}, nil
	}}
	seedCtx := srcutil.WithHostThrottle(srcutil.WithRetryBudget(context.Background(), time.Second), th)
	_, _ = srcutil.GetExchange(seedCtx, rlDoer, "https://target.example/jobs", nil, "", 1024, nil)

	d := &stubDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case "https://short.example/robots.txt":
			return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		case "https://short.example/go":
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {"https://target.example/careers"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		default:
			t.Errorf("throttled redirect target was dialed: %s", req.URL)
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
	}}

	ctx := srcutil.WithHostThrottle(WithCache(context.Background(), NewRobotsCache(16, 1<<20)), th)
	cd := NewCheckingDoer(d, CheckOptions{Timeout: 2 * time.Second})
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://short.example/go", nil)
	resp, err := cd.Do(ctx, req)
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, srcutil.ErrRateLimited) {
		t.Fatalf("err = %v, want srcutil.ErrRateLimited", err)
	}
}

func TestCheckingDoerRefusesSameHostViolationAndNonHTTPSRedirect(t *testing.T) {
	t.Run("same host violation", func(t *testing.T) {
		d := &stubDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/robots.txt" {
				return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			}
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {"https://evil.example/careers"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		}}
		cd := NewCheckingDoer(d, CheckOptions{SameHost: "acme.example"})
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://acme.example/careers", nil)
		resp, err := cd.Do(context.Background(), req)
		if resp != nil {
			resp.Body.Close()
		}
		if !errors.Is(err, egress.ErrNotAllowed) {
			t.Fatalf("err = %v, want egress.ErrNotAllowed", err)
		}
	})

	t.Run("non-https redirect", func(t *testing.T) {
		d := &stubDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/robots.txt" {
				return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			}
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {"http://acme.example/careers"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		}}
		cd := NewCheckingDoer(d, CheckOptions{})
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://acme.example/careers", nil)
		resp, err := cd.Do(context.Background(), req)
		if resp != nil {
			resp.Body.Close()
		}
		if !errors.Is(err, egress.ErrScheme) {
			t.Fatalf("err = %v, want egress.ErrScheme", err)
		}
	})

	t.Run("defense in depth on internal redirect", func(t *testing.T) {
		d := &stubDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
			switch req.URL.String() {
			case "https://short.example/robots.txt":
				return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			case "https://target.example/robots.txt":
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("User-agent: *\nDisallow: /secret\n")), Request: req}, nil
			default:
				rewritten := req.Clone(context.Background())
				rewritten.URL, _ = url.Parse("https://target.example/secret")
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("secret")), Request: rewritten}, nil
			}
		}}
		cd := NewCheckingDoer(d, CheckOptions{})
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://short.example/go", nil)
		resp, err := cd.Do(context.Background(), req)
		if resp != nil {
			resp.Body.Close()
		}
		if !errors.Is(err, ErrDisallowed) {
			t.Fatalf("err = %v, want ErrDisallowed", err)
		}
	})
}
