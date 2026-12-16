package page

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/robots"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	// UserAgent is what every careers-page request carries: lightpanda's
	// (--user-agent) and Vani's own robots.txt read. One identity means the
	// robots.txt group lightpanda obeys for Allow/Disallow is the group whose
	// Crawl-delay Paced honours. lightpanda refuses any value containing
	// "Mozilla".
	UserAgent = "Vani/0.1 (+personal job-listing reader)"
	// robotsAgent is UserAgent's product token, lower-cased: the robots.txt
	// group Vani obeys.
	robotsAgent = "vani"
	// maxRobotsBytes bounds a robots.txt body: RFC 9309's 500 KiB parsing
	// minimum, rounded up. A longer file is an error rather than read in part:
	// the cut could fall before the Crawl-delay that mattered.
	maxRobotsBytes = 512 << 10
	// robotsTimeout bounds one robots.txt request, connection through body.
	robotsTimeout = 10 * time.Second
	// maxRobotsRedirects bounds manual 3xx hops when d has NoRedirects enabled.
	maxRobotsRedirects = 5
)

var (
	// ErrCrawlDelayTooLong is a host whose Crawl-delay is above MaxInterval.
	// Its pages are not fetched: pacing them at the cap would go faster than
	// the site asked.
	ErrCrawlDelayTooLong = errors.New("page: robots.txt Crawl-delay exceeds the per-host wait cap")
	// ErrRobotsTooLarge is a robots.txt body over maxRobotsBytes.
	ErrRobotsTooLarge = errors.New("page: robots.txt exceeds the size limit")
)

// OffHostRedirectError is returned (possibly wrapped) when a fetch on Domain
// is redirected to Target on a different host: a robots.txt read whose
// redirect the egress doer refused (Err wraps egress.ErrNotAllowed), or a
// same-host fetch (package site) that refuses to follow the redirect (Err is
// nil). Target is the validated redirect target; it was not requested. The
// one type serves page, site and resolve, so a caller matches it once.
type OffHostRedirectError struct {
	Domain string
	Target *url.URL
	Err    error
	// Robots is true when the redirect came from Domain's robots.txt read:
	// Target is then a policy file (any path, "/static/robots.txt" too), never
	// the page the caller asked for, so a retry keeps the caller's own path.
	Robots bool
}

func (e *OffHostRedirectError) Error() string {
	host := ""
	if e.Target != nil {
		host = e.Target.Hostname()
	}
	if e.Err != nil {
		return fmt.Sprintf("redirected off %s to %s: %v", e.Domain, host, e.Err)
	}
	return fmt.Sprintf("redirected off %s to %s", e.Domain, host)
}

func (e *OffHostRedirectError) Unwrap() error {
	return e.Err
}

// crawlDelay fetches https://host/robots.txt through d and returns the
// Crawl-delay it sets for Vani, in seconds (0 when it sets none).
//
// Following RFC 9309 §2.3.1: a 4xx means there is no robots.txt, so no delay.
// Anything else that does not yield a parsed file (a 5xx, a refused or failed
// request, a timeout, an oversized body) is an error: the delay is unknown,
// and fetching as if it were zero would be a check that could not run passing
// as one that did.
func crawlDelay(ctx context.Context, d egress.Doer, host string, timeout time.Duration) (float64, error) {
	body, found, err := readRobots(ctx, d, host, timeout, "its Crawl-delay is unknown")
	if err != nil || !found {
		return 0, err
	}
	secs, err := robots.ParseCrawlDelay(body, robotsAgent)
	if err != nil {
		return 0, fmt.Errorf("page: robots.txt for %s: %w", host, err)
	}
	return secs, nil
}

// readRobots fetches https://host/robots.txt through d (sharing a run-scoped
// RobotsCache when ctx carries one). It checks ctx's HostThrottle first via
// srcutil.AdmitHost so cached policy also honors live host blocks and
// in-run cooldowns. found is false for a non-429 4xx (RFC 9309 §2.3.1: there
// is no robots.txt). HTTP 429 retries through srcutil.GetExchange, updates
// HostThrottle, and fails closed with srcutil.ErrRateLimited. A 5xx, a refused
// or failed request, a timeout or a body over maxRobotsBytes is an error;
// unknown names what the caller could not learn, for the non-2xx/4xx status
// message.
func readRobots(ctx context.Context, d egress.Doer, host string, timeout time.Duration, unknown string) (body []byte, found bool, err error) {
	host = strings.ToLower(host)
	robotsURL := (&url.URL{Scheme: "https", Host: host, Path: "/robots.txt"}).String()
	if err := srcutil.AdmitHost(ctx, host, http.MethodGet, robotsURL); err != nil {
		return nil, false, fmt.Errorf("page: robots.txt for %s: %w", host, err)
	}
	if cache := robotsCacheFrom(ctx); cache != nil {
		body, found, err = cache.do(ctx, host, func(fetchCtx context.Context) ([]byte, bool, error) {
			return readRobotsUncached(fetchCtx, d, host, timeout, unknown)
		})
		if err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) && !strings.Contains(err.Error(), "page: robots.txt for ") {
			return nil, false, fmt.Errorf("page: robots.txt for %s: %w", host, err)
		}
		return body, found, err
	}
	return readRobotsUncached(ctx, d, host, timeout, unknown)
}

// IsRedirectStatus reports whether code is a redirect that names its target in
// Location (301, 302, 303, 307, 308): the hops a reader on a NoRedirects
// egress client follows itself.
func IsRedirectStatus(code int) bool {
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

// RedirectTarget resolves a redirect's Location against base and holds it to
// the rules every manual hop follows: valid UTF-8 without control characters,
// https only, no userinfo, no port but 443, a host name rather than an IP
// literal. The fragment is dropped and the host lower-cased. It is the one
// redirect check of the page and site readers.
func RedirectTarget(base *url.URL, rawLoc string) (*url.URL, error) {
	if !utf8.ValidString(rawLoc) || strings.ContainsFunc(rawLoc, unicode.IsControl) {
		return nil, errors.New("redirect Location contains invalid UTF-8 or control characters")
	}
	parsedLoc, err := url.Parse(rawLoc)
	if err != nil {
		return nil, fmt.Errorf("invalid redirect Location: %w", err)
	}
	next := base.ResolveReference(parsedLoc)
	if !strings.EqualFold(next.Scheme, "https") || next.Opaque != "" {
		return nil, fmt.Errorf("refused non-https redirect target %q", next.Redacted())
	}
	if next.User != nil {
		return nil, errors.New("refused redirect target with userinfo")
	}
	if p := next.Port(); p != "" && p != "443" {
		return nil, fmt.Errorf("refused redirect target with port %s", p)
	}
	nextHost := strings.ToLower(next.Hostname())
	if nextHost == "" {
		return nil, errors.New("refused redirect target without host")
	}
	if _, err := netip.ParseAddr(nextHost); err == nil {
		return nil, fmt.Errorf("refused redirect target to IP literal %q", nextHost)
	}
	next.Scheme = "https"
	next.Host = nextHost
	next.Fragment = ""
	next.RawFragment = ""
	return next, nil
}

func readRobotsUncached(ctx context.Context, d egress.Doer, host string, timeout time.Duration, unknown string) (body []byte, found bool, err error) {
	current := &url.URL{Scheme: "https", Host: strings.ToLower(host), Path: "/robots.txt"}
	fail := func(err error) ([]byte, bool, error) {
		return nil, false, fmt.Errorf("page: robots.txt for %s: %w", host, err)
	}
	if d == nil {
		return fail(errors.New("sources: no http doer configured"))
	}
	fetchCtx, cancelFetch := context.WithCancel(ctx)
	defer cancelFetch()
	probeCtx := srcutil.WithKeepHostProbe(fetchCtx)
	td := &attemptTimeoutDoer{next: d, timeout: timeout, onTimeout: cancelFetch}
	hdr := http.Header{"User-Agent": {UserAgent}}
	okStatus := func(code int) bool {
		return (code >= 200 && code < 300) || IsRedirectStatus(code)
	}

	for hops := 0; ; hops++ {
		if err := fetchCtx.Err(); err != nil {
			return fail(err)
		}
		x, err := srcutil.GetExchange(probeCtx, td, current.String(), hdr, "", maxRobotsBytes, okStatus)
		if err != nil {
			if errors.Is(err, srcutil.ErrBoardNotFound) {
				return nil, false, nil
			}
			if errors.Is(err, srcutil.ErrBodyTooLarge) {
				return fail(ErrRobotsTooLarge)
			}
			var se *egress.StatusError
			if errors.As(err, &se) {
				if se.Code >= 400 && se.Code < 500 && se.Code != http.StatusTooManyRequests {
					return nil, false, nil
				}
				if !errors.Is(err, srcutil.ErrRateLimited) {
					return fail(fmt.Errorf("status %d, so %s: %w", se.Code, unknown, err))
				}
			}
			if errors.Is(err, egress.ErrNotAllowed) && !strings.EqualFold(current.Hostname(), host) {
				return fail(&OffHostRedirectError{Domain: host, Target: current, Err: err, Robots: true})
			}
			return fail(err)
		}
		if IsRedirectStatus(x.Status) {
			if hops >= maxRobotsRedirects {
				return fail(fmt.Errorf("%w (more than %d), so %s", egress.ErrTooManyRedirects, maxRobotsRedirects, unknown))
			}
			loc := strings.Trim(x.Header.Get("Location"), " \t")
			if loc == "" {
				return fail(fmt.Errorf("status %d without Location header, so %s", x.Status, unknown))
			}
			base := current
			if x.FinalURL != nil {
				base = x.FinalURL
			}
			next, err := RedirectTarget(base, loc)
			if err != nil {
				return fail(fmt.Errorf("%s, so %s", err, unknown))
			}
			current = next
			continue
		}
		return x.Body, true, nil
	}
}

// attemptTimeoutDoer bounds each HTTP attempt (connection through body read)
// to timeout without cutting short retry sleeps on the parent context. When an
// attempt times out while the parent context is still active, onTimeout cancels
// the fetch context so srcutil does not sleep to retry a hung robots.txt host.
type attemptTimeoutDoer struct {
	next      egress.Doer
	timeout   time.Duration
	onTimeout context.CancelFunc
}

func (a *attemptTimeoutDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if a.timeout <= 0 {
		return a.next.Do(ctx, req)
	}
	rctx, cancel := context.WithTimeout(ctx, a.timeout)
	resp, err := a.next.Do(rctx, req.Clone(rctx))
	if err != nil {
		timedOut := ctx.Err() == nil && errors.Is(rctx.Err(), context.DeadlineExceeded)
		cancel()
		if timedOut {
			if a.onTimeout != nil {
				a.onTimeout()
			}
			return nil, fmt.Errorf("timed out after %s: %w", a.timeout, context.DeadlineExceeded)
		}
		return nil, err
	}
	if resp == nil || resp.Body == nil {
		cancel()
		return resp, nil
	}
	resp.Body = &timeoutReadCloser{
		ReadCloser: resp.Body,
		cancel:     cancel,
		parent:     ctx,
		rctx:       rctx,
		timeout:    a.timeout,
		onTimeout:  a.onTimeout,
	}
	return resp, nil
}

type timeoutReadCloser struct {
	io.ReadCloser
	cancel    context.CancelFunc
	parent    context.Context
	rctx      context.Context
	timeout   time.Duration
	onTimeout context.CancelFunc
}

func (t *timeoutReadCloser) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	if err != nil && t.parent.Err() == nil && errors.Is(t.rctx.Err(), context.DeadlineExceeded) {
		if t.onTimeout != nil {
			t.onTimeout()
		}
		return n, fmt.Errorf("timed out after %s: %w", t.timeout, context.DeadlineExceeded)
	}
	return n, err
}

func (t *timeoutReadCloser) Close() error {
	err := t.ReadCloser.Close()
	t.cancel()
	return err
}

// delayDuration turns a Crawl-delay in seconds into a wait, rounded up to the
// millisecond. secs must already be within MaxInterval.
func delayDuration(secs float64) time.Duration {
	ms := int64(secs * 1000)
	if float64(ms) < secs*1000 {
		ms++
	}
	return time.Duration(ms) * time.Millisecond
}
