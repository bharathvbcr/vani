package page

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestFetchRobotsPolicyUnified(t *testing.T) {
	t.Run("allow disallow crawl-delay sitemaps and cache sharing", func(t *testing.T) {
		body := strings.Join([]string{
			"User-agent: *",
			"Disallow: /private",
			"Crawl-delay: 2",
			"Sitemap: https://acme.example/sitemap.xml",
			"Sitemap: https://other.example/ignored.xml",
			"",
			"User-agent: Vani/0.1",
			"Allow: /private/public",
			"Disallow: /private",
			"Crawl-delay: 1.5",
		}, "\n")
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: http.StatusOK, Body: []byte(body)},
		})
		cache := NewRobotsCache(0, 0)
		ctx := WithRobotsCache(context.Background(), cache)

		pol, err := FetchRobotsPolicy(ctx, d, "acme.example", 5*time.Second)
		if err != nil {
			t.Fatalf("FetchRobotsPolicy failed: %v", err)
		}
		if !pol.Fetched || pol.Status != http.StatusOK {
			t.Fatalf("Fetched=%v Status=%d, want true/200", pol.Fetched, pol.Status)
		}
		if pol.CrawlDelay != 1500*time.Millisecond {
			t.Errorf("CrawlDelay = %s, want 1.5s", pol.CrawlDelay)
		}
		if pol.Allowed("/private/secret") {
			t.Error("/private/secret should be disallowed")
		}
		if !pol.Allowed("/private/public/role") {
			t.Error("/private/public/role should be allowed by longer Allow rule")
		}
		if len(pol.Sitemaps) != 2 || pol.Sitemaps[0] != "https://acme.example/sitemap.xml" {
			t.Errorf("Sitemaps = %v", pol.Sitemaps)
		}

		// Second call with same RobotsCache should not issue another HTTP request.
		pol2, err := FetchRobotsPolicy(ctx, d, "acme.example", 5*time.Second)
		if err != nil || !pol2.Fetched || pol2.Allowed("/private/secret") {
			t.Fatalf("cached FetchRobotsPolicy = %+v, %v", pol2, err)
		}
		if len(d.URLs()) != 1 {
			t.Errorf("expected 1 robots.txt request with cache, got %v", d.URLs())
		}
	})

	t.Run("crawl-delay over MaxInterval fails closed", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://slow.example/robots.txt": {Status: http.StatusOK, Body: []byte("User-agent: *\nCrawl-delay: 11\n")},
		})
		_, err := FetchRobotsPolicy(context.Background(), d, "slow.example", 5*time.Second)
		if !errors.Is(err, ErrCrawlDelayTooLong) {
			t.Fatalf("err = %v, want ErrCrawlDelayTooLong", err)
		}
	})

	t.Run("404 means absent and allows all paths", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://absent.example/robots.txt": {Status: http.StatusNotFound},
		})
		pol, err := FetchRobotsPolicy(context.Background(), d, "absent.example", 5*time.Second)
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if pol.Fetched || pol.Status != http.StatusNotFound || !pol.Allowed("/anything") {
			t.Fatalf("pol = %+v", pol)
		}
	})
}

func TestFetchWithRedirectsHopValidationAndCap(t *testing.T) {
	t.Run("follows valid multi-hop redirect chain", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://start.example/robots.txt": {Status: http.StatusNotFound},
			"https://start.example/go": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"https://mid.example/step"}},
			},
			"https://mid.example/robots.txt": {Status: http.StatusOK, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://mid.example/step": {
				Status: http.StatusMovedPermanently,
				Header: http.Header{"Location": {"/final"}},
			},
			"https://mid.example/final": {
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte("<html>ok</html>"),
			},
		})
		ctx := WithRobotsCache(context.Background(), NewRobotsCache(0, 0))
		res, err := FetchWithRedirects(ctx, d, "https://start.example/go", FetchOptions{
			Timeout:      5 * time.Second,
			MaxBodyBytes: 1 << 20,
		})
		if err != nil {
			t.Fatalf("FetchWithRedirects failed: %v", err)
		}
		if res.Status != http.StatusOK || string(res.Body) != "<html>ok</html>" {
			t.Fatalf("unexpected result: status=%d body=%q", res.Status, res.Body)
		}
		if res.FinalURL == nil || res.FinalURL.String() != "https://mid.example/final" {
			t.Fatalf("FinalURL = %v, want https://mid.example/final", res.FinalURL)
		}
		// mid.example/robots.txt was fetched once and reused for /final via RobotsCache.
		robotsCount := 0
		for _, u := range d.URLs() {
			if u == "https://mid.example/robots.txt" {
				robotsCount++
			}
		}
		if robotsCount != 1 {
			t.Errorf("mid.example/robots.txt fetched %d times, want 1 (%v)", robotsCount, d.URLs())
		}
	})

	t.Run("rejects invalid hop URLs before fetching target", func(t *testing.T) {
		badLocations := []struct {
			name string
			loc  string
		}{
			{"http downgrade", "http://evil.example/jobs"},
			{"explicit port", "https://evil.example:8443/jobs"},
			{"userinfo", "https://user:pass@evil.example/jobs"},
			{"ip literal", "https://127.0.0.1/jobs"},
			{"missing location", ""},
		}
		for _, tc := range badLocations {
			t.Run(tc.name, func(t *testing.T) {
				hdr := http.Header{}
				if tc.loc != "" {
					hdr.Set("Location", tc.loc)
				}
				d := srctest.New(map[string]srctest.Reply{
					"https://start.example/robots.txt": {Status: http.StatusNotFound},
					"https://start.example/go":         {Status: http.StatusFound, Header: hdr},
				})
				_, err := FetchWithRedirects(context.Background(), d, "https://start.example/go", FetchOptions{
					Timeout:      5 * time.Second,
					MaxBodyBytes: 1 << 20,
				})
				if !errors.Is(err, ErrInvalidURL) {
					t.Fatalf("err = %v, want ErrInvalidURL", err)
				}
				for _, u := range d.URLs() {
					if !strings.HasPrefix(u, "https://start.example/") {
						t.Errorf("fetched invalid hop target %s", u)
					}
				}
			})
		}
	})

	t.Run("enforces ValidateHop same-host restriction", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/robots.txt": {Status: http.StatusNotFound},
			"https://acme.example/careers": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"https://other.example/careers"}},
			},
		})
		_, err := FetchWithRedirects(context.Background(), d, "https://acme.example/careers", FetchOptions{
			Timeout:      5 * time.Second,
			MaxBodyBytes: 1 << 20,
			ValidateHop: func(u *url.URL) error {
				if u.Hostname() != "acme.example" {
					return errors.New("off-host redirect")
				}
				return nil
			},
		})
		if err == nil || !strings.Contains(err.Error(), "off-host redirect") {
			t.Fatalf("err = %v, want off-host redirect", err)
		}
		if len(d.URLs()) != 2 {
			t.Errorf("unexpected requests after off-host refusal: %v", d.URLs())
		}
	})

	t.Run("caps redirect chain at egress.DefaultMaxRedirects", func(t *testing.T) {
		replies := map[string]srctest.Reply{
			"https://loop.example/robots.txt": {Status: http.StatusNotFound},
		}
		for i := range egress.DefaultMaxRedirects + 2 {
			replies[fmt.Sprintf("https://loop.example/hop/%d", i)] = srctest.Reply{
				Status: http.StatusFound,
				Header: http.Header{"Location": {fmt.Sprintf("/hop/%d", i+1)}},
			}
		}
		d := srctest.New(replies)
		ctx := WithRobotsCache(context.Background(), NewRobotsCache(0, 0))
		_, err := FetchWithRedirects(ctx, d, "https://loop.example/hop/0", FetchOptions{
			Timeout:      5 * time.Second,
			MaxBodyBytes: 1 << 20,
		})
		if !errors.Is(err, egress.ErrTooManyRedirects) {
			t.Fatalf("err = %v, want egress.ErrTooManyRedirects", err)
		}
	})
}

func TestFetchWithRedirectsChecksRobotsAndAttributes429ToHopHost(t *testing.T) {
	t.Run("checks robots.txt before every redirect hop", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://start.example/robots.txt": {Status: http.StatusOK, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://start.example/go": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"https://target.example/private/jobs"}},
			},
			"https://target.example/robots.txt":   {Status: http.StatusOK, Body: []byte("User-agent: *\nDisallow: /private/\n")},
			"https://target.example/private/jobs": {Status: http.StatusOK, Body: []byte("should not fetch")},
		})
		_, err := FetchWithRedirects(context.Background(), d, "https://start.example/go", FetchOptions{
			Timeout:      5 * time.Second,
			MaxBodyBytes: 1 << 20,
		})
		if !errors.Is(err, ErrRobotsDisallowed) {
			t.Fatalf("err = %v, want ErrRobotsDisallowed", err)
		}
		for _, u := range d.URLs() {
			if u == "https://target.example/private/jobs" {
				t.Fatalf("fetched robots-disallowed hop target: %v", d.URLs())
			}
		}
	})

	t.Run("checks HostThrottle on hop and attributes 429 cooldown to hop host", func(t *testing.T) {
		now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
		ctx := WithRobotsCache(
			srcutil.WithHostThrottle(srcutil.WithRunRetryBudget(context.Background(), srcutil.RunRetryBudget), th),
			NewRobotsCache(0, 0),
		)

		d := srctest.New(map[string]srctest.Reply{
			"https://start.example/robots.txt": {Status: http.StatusNotFound},
			"https://start.example/go": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"https://hop.example/jobs"}},
			},
			"https://hop.example/robots.txt": {Status: http.StatusNotFound},
			"https://hop.example/jobs": {
				Status: http.StatusTooManyRequests,
				Header: http.Header{"Retry-After": {"300"}},
			},
		})

		_, err := FetchWithRedirects(ctx, d, "https://start.example/go", FetchOptions{
			Timeout:      5 * time.Second,
			MaxBodyBytes: 1 << 20,
		})
		if !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("err = %v, want srcutil.ErrRateLimited", err)
		}
		cds := th.Cooldowns()
		if _, ok := cds["hop.example"]; !ok {
			t.Errorf("expected hop.example in HostThrottle cooldowns, got %+v", cds)
		}
		if _, ok := cds["start.example"]; ok {
			t.Errorf("start.example should not be cooled down by hop.example 429: %+v", cds)
		}

		// Subsequent redirect to hop.example is refused immediately by HostThrottle
		// before contacting hop.example again.
		beforeReqs := len(d.URLs())
		_, err = FetchWithRedirects(ctx, d, "https://start.example/go", FetchOptions{
			Timeout:      5 * time.Second,
			MaxBodyBytes: 1 << 20,
		})
		if !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("second call err = %v, want srcutil.ErrRateLimited", err)
		}
		for _, u := range d.URLs()[beforeReqs:] {
			if strings.Contains(u, "hop.example") {
				t.Errorf("contacted throttled hop.example after cooldown: %v", d.URLs()[beforeReqs:])
			}
		}
	})
}
