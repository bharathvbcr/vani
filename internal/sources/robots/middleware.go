package robots

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	defaultMaxRedirects = 5
	maxAllowedRedirects = 10
)

// CheckOptions configures CheckingDoer.
type CheckOptions struct {
	// Timeout bounds each robots.txt fetch. Zero defaults to DefaultTimeout.
	Timeout time.Duration
	// MaxRedirects bounds the redirect hops followed by CheckingDoer.
	// Zero defaults to 5; values above 10 are capped at 10.
	MaxRedirects int
	// MaxCrawlDelaySeconds is the Crawl-delay ceiling enforced per hop.
	// Zero defaults to MaxCrawlDelaySeconds (10s).
	MaxCrawlDelaySeconds float64
	// SameHost, when non-empty, restricts the initial request and every
	// redirect hop to this exact lower-case hostname.
	SameHost string
}

// CheckingDoer wraps an egress.Doer to enforce srcutil.AdmitHost (HostThrottle)
// and robots.txt (Allow/Disallow and Crawl-delay <= 10s) on the initial request
// and on every HTTP redirect hop.
//
// For full pre-dial redirect enforcement on real network clients, build the
// underlying egress.Client with egress.Config{NoRedirects: true}. As defense in
// depth, CheckingDoer also verifies resp.Request.URL if next followed a
// redirect internally.
type CheckingDoer struct {
	next                 egress.Doer
	timeout              time.Duration
	maxRedirects         int
	maxCrawlDelaySeconds float64
	sameHost             string
}

// NewCheckingDoer returns an egress.Doer that enforces AdmitHost and robots.txt
// on every request and redirect hop.
func NewCheckingDoer(next egress.Doer, opts CheckOptions) *CheckingDoer {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxRedir := opts.MaxRedirects
	if maxRedir <= 0 {
		maxRedir = defaultMaxRedirects
	} else if maxRedir > maxAllowedRedirects {
		maxRedir = maxAllowedRedirects
	}
	maxDelay := opts.MaxCrawlDelaySeconds
	if maxDelay <= 0 {
		maxDelay = MaxCrawlDelaySeconds
	}
	return &CheckingDoer{
		next:                 next,
		timeout:              timeout,
		maxRedirects:         maxRedir,
		maxCrawlDelaySeconds: maxDelay,
		sameHost:             strings.ToLower(strings.TrimSpace(opts.SameHost)),
	}
}

// Underlying returns the wrapped egress.Doer (used for direct robots.txt reads
// without re-entering CheckingDoer).
func (c *CheckingDoer) Underlying() egress.Doer {
	if c == nil {
		return nil
	}
	return c.next
}

// Do sends req after verifying AdmitHost and robots.txt on the initial URL and
// on every redirect hop.
func (c *CheckingDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if c == nil || c.next == nil {
		return nil, errors.New("robots: CheckingDoer has no underlying egress doer")
	}
	if ctx == nil {
		return nil, errors.New("robots: nil context")
	}
	if req == nil || req.URL == nil {
		return nil, errors.New("robots: nil request or URL")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	curReq := req.Clone(ctx)
	for hops := 0; ; hops++ {
		if err := c.checkHop(ctx, curReq.Method, curReq.URL); err != nil {
			return nil, err
		}

		resp, err := c.next.Do(ctx, curReq)
		if err != nil {
			return nil, err
		}
		if resp == nil {
			return nil, errors.New("robots: empty response from underlying doer")
		}

		// Defense in depth: if next followed a redirect internally (e.g. a
		// client without NoRedirects or a test stub that rewrote resp.Request),
		// verify the final URL before returning the response.
		if resp.Request != nil && resp.Request.URL != nil && !sameURL(resp.Request.URL, curReq.URL) {
			if err := c.checkHop(ctx, resp.Request.Method, resp.Request.URL); err != nil {
				if resp.Body != nil {
					_ = resp.Body.Close()
				}
				return nil, err
			}
		}

		loc := resp.Header.Get("Location")
		if !isRedirectStatus(resp.StatusCode) || strings.TrimSpace(loc) == "" {
			return resp, nil
		}

		if resp.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
		}

		if hops >= c.maxRedirects {
			return nil, fmt.Errorf("%w: more than %d", egress.ErrTooManyRedirects, c.maxRedirects)
		}

		nextURL, err := resolveRedirect(curReq.URL, loc)
		if err != nil {
			return nil, err
		}
		nextReq, err := buildRedirectRequest(ctx, curReq, nextURL, resp.StatusCode)
		if err != nil {
			return nil, err
		}
		curReq = nextReq
	}
}

func (c *CheckingDoer) checkHop(ctx context.Context, method string, u *url.URL) error {
	if u == nil {
		return errors.New("robots: nil URL")
	}
	if !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" {
		return fmt.Errorf("%w: %q", egress.ErrScheme, u.Scheme)
	}
	if u.User != nil {
		return errors.New("robots: URL carries credentials")
	}
	host := strings.ToLower(strings.TrimRight(u.Hostname(), "."))
	if host == "" {
		return errors.New("robots: URL names no host")
	}
	if c.sameHost != "" && host != c.sameHost {
		return fmt.Errorf("%w: host %s outside %s", egress.ErrNotAllowed, host, c.sameHost)
	}
	if method == "" {
		method = http.MethodGet
	}
	if err := srcutil.AdmitHost(ctx, host, method, u.String()); err != nil {
		return err
	}
	// Do not check robots.txt for /robots.txt itself.
	if u.EscapedPath() == "/robots.txt" {
		return nil
	}
	res, err := Fetch(ctx, c.next, host, FetchOptions{
		Timeout:  c.timeout,
		SameHost: c.sameHost != "",
	})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if res.Found {
		if _, err := res.Policy.CheckCrawlDelay(c.maxCrawlDelaySeconds); err != nil {
			if errors.Is(err, ErrCrawlDelayTooLong) {
				return err
			}
			return fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		reqPath := RequestPath(u)
		if !res.Policy.Allowed(reqPath) {
			return fmt.Errorf("%w: %s disallows %s", ErrDisallowed, host, reqPath)
		}
	}
	return nil
}

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func resolveRedirect(base *url.URL, loc string) (*url.URL, error) {
	ref, err := url.Parse(strings.TrimSpace(loc))
	if err != nil {
		return nil, fmt.Errorf("robots: invalid redirect Location %q: %w", loc, err)
	}
	next := base.ResolveReference(ref)
	if !strings.EqualFold(next.Scheme, "https") || next.Opaque != "" {
		return nil, fmt.Errorf("%w: redirected to %q", egress.ErrScheme, next.Scheme)
	}
	if next.User != nil {
		return nil, errors.New("robots: redirect target carries credentials")
	}
	if next.Hostname() == "" {
		return nil, errors.New("robots: redirect target names no host")
	}
	return next, nil
}

func buildRedirectRequest(ctx context.Context, prev *http.Request, nextURL *url.URL, status int) (*http.Request, error) {
	method := prev.Method
	if status == http.StatusSeeOther || ((status == http.StatusMovedPermanently || status == http.StatusFound) && method != http.MethodGet && method != http.MethodHead) {
		method = http.MethodGet
	}
	nextReq, err := http.NewRequestWithContext(ctx, method, nextURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("robots: build redirect request: %w", err)
	}
	crossHost := !strings.EqualFold(prev.URL.Hostname(), nextURL.Hostname())
	for k, vals := range prev.Header {
		if crossHost && isSensitiveHeader(k) {
			continue
		}
		nextReq.Header[k] = append([]string(nil), vals...)
	}
	return nextReq, nil
}

func isSensitiveHeader(k string) bool {
	switch strings.ToLower(k) {
	case "authorization", "proxy-authorization", "cookie", "x-api-key":
		return true
	default:
		return false
	}
}

func sameURL(a, b *url.URL) bool {
	if a == nil || b == nil {
		return a == b
	}
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Hostname(), b.Hostname()) &&
		a.Port() == b.Port() &&
		a.EscapedPath() == b.EscapedPath() &&
		a.RawQuery == b.RawQuery
}
