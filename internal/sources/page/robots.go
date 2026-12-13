package page

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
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
	// maxDelayText is the longest Crawl-delay value parsed, and how much of a
	// malformed one an error quotes.
	maxDelayText = 32
)

var (
	// ErrCrawlDelayTooLong is a host whose Crawl-delay is above MaxInterval.
	// Its pages are not fetched: pacing them at the cap would go faster than
	// the site asked.
	ErrCrawlDelayTooLong = errors.New("page: robots.txt Crawl-delay exceeds the per-host wait cap")
	// ErrRobotsTooLarge is a robots.txt body over maxRobotsBytes.
	ErrRobotsTooLarge = errors.New("page: robots.txt exceeds the size limit")
)

// delayRE is the only Crawl-delay spelling accepted: decimal seconds.
var delayRE = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)$`)

// compiledRobotsRule is one compiled Allow or Disallow rule from robots.txt.
type compiledRobotsRule struct {
	allow bool
	raw   string
	re    *regexp.Regexp
}

// RobotsPolicy is the unified parsed robots.txt policy for a host, supporting
// RFC 9309 Allow/Disallow evaluation, Crawl-delay enforcement (<= MaxInterval),
// and raw Sitemap directive extraction.
type RobotsPolicy struct {
	// Fetched is true when a 2xx robots.txt was read, and false for a non-429
	// 4xx absence response (RFC 9309 §2.3.1).
	Fetched bool
	// Status is the HTTP status code observed for /robots.txt.
	Status int
	// FinalHost is the lower-cased hostname of the final response URL, if known.
	FinalHost string
	// CrawlDelay is the longest applicable Crawl-delay for Vani (<= MaxInterval).
	CrawlDelay time.Duration
	// Sitemaps holds the raw non-empty Sitemap directive values in file order.
	Sitemaps []string

	rules []compiledRobotsRule
}

// Allowed reports whether rawPath is permitted by p under RFC 9309 §2.2:
// longest matching Allow or Disallow wins, Allow wins ties, and no matching
// rule (or an absent robots.txt) allows.
func (p *RobotsPolicy) Allowed(rawPath string) bool {
	if p == nil || !p.Fetched || len(p.rules) == 0 {
		return true
	}
	if rawPath == "" {
		rawPath = "/"
	}
	best := -1
	allowed := true
	for _, r := range p.rules {
		if !r.re.MatchString(rawPath) {
			continue
		}
		n := len(r.raw)
		if n > best || (n == best && r.allow) {
			best = n
			allowed = r.allow
		}
	}
	return allowed
}

// ParseRobotsPolicy parses body for Vani's product token ("vani" falling back
// to "*"), enforces Crawl-delay <= MaxInterval, compiles Allow/Disallow rules,
// and extracts raw Sitemap directives.
func ParseRobotsPolicy(body []byte) (*RobotsPolicy, error) {
	g := parseRobotsGroups(body, robotsAgent)
	applicable := g.applicable()

	var maxDelay float64
	var firstDelayErr error
	rules := make([]compiledRobotsRule, 0, len(applicable))
	for _, r := range applicable {
		if r.key == "crawl-delay" {
			secs, err := parseDelayValue(r.val)
			switch {
			case err == nil:
				maxDelay = max(maxDelay, secs)
			case firstDelayErr == nil:
				firstDelayErr = err
			}
			continue
		}
		if r.val == "" {
			continue
		}
		re, err := ruleRegexp(r.val)
		if err != nil {
			continue
		}
		rules = append(rules, compiledRobotsRule{
			allow: r.key == "allow",
			raw:   r.val,
			re:    re,
		})
	}
	if firstDelayErr != nil {
		return nil, firstDelayErr
	}
	if maxDelay > MaxInterval.Seconds() {
		return nil, fmt.Errorf("%w (%gs > %gs)", ErrCrawlDelayTooLong, maxDelay, MaxInterval.Seconds())
	}
	return &RobotsPolicy{
		Fetched:    true,
		CrawlDelay: delayDuration(maxDelay),
		Sitemaps:   g.sitemaps,
		rules:      rules,
	}, nil
}

// FetchRobotsPolicy fetches https://host/robots.txt through d (honoring ctx's
// HostThrottle and sharing ctx's RobotsCache when present) and returns the
// parsed RobotsPolicy. A non-429 4xx returns a policy with Fetched=false
// (allowing all paths). HTTP 429, 5xx, transport errors, timeouts, oversized
// bodies, malformed Crawl-delay values, or Crawl-delay > MaxInterval fail
// closed with an error.
func FetchRobotsPolicy(ctx context.Context, d egress.Doer, host string, timeout time.Duration) (*RobotsPolicy, error) {
	if timeout <= 0 {
		timeout = robotsTimeout
	}
	res, err := readRobots(ctx, d, host, timeout, "its robots policy is unknown")
	if err != nil {
		return nil, err
	}
	if !res.found {
		return &RobotsPolicy{
			Fetched:   false,
			Status:    res.status,
			FinalHost: res.finalHost,
		}, nil
	}
	pol, err := ParseRobotsPolicy(res.body)
	if err != nil {
		return nil, fmt.Errorf("page: robots.txt for %s: %w", strings.ToLower(host), err)
	}
	pol.Status = res.status
	pol.FinalHost = res.finalHost
	return pol, nil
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
	res, err := readRobots(ctx, d, host, timeout, "its Crawl-delay is unknown")
	if err != nil || !res.found {
		return 0, err
	}
	secs, err := parseCrawlDelay(res.body, robotsAgent)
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
func readRobots(ctx context.Context, d egress.Doer, host string, timeout time.Duration, unknown string) (res robotsReadResult, err error) {
	host = strings.ToLower(host)
	robotsURL := (&url.URL{Scheme: "https", Host: host, Path: "/robots.txt"}).String()
	if err := srcutil.AdmitHost(ctx, host, http.MethodGet, robotsURL); err != nil {
		return robotsReadResult{}, fmt.Errorf("page: robots.txt for %s: %w", host, err)
	}
	if cache := robotsCacheFrom(ctx); cache != nil {
		res, err = cache.do(ctx, host, func(fetchCtx context.Context) (robotsReadResult, error) {
			return readRobotsUncached(fetchCtx, d, host, timeout, unknown)
		})
		if err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) && !strings.Contains(err.Error(), "page: robots.txt for ") {
			return robotsReadResult{}, fmt.Errorf("page: robots.txt for %s: %w", host, err)
		}
		return res, err
	}
	return readRobotsUncached(ctx, d, host, timeout, unknown)
}

func readRobotsUncached(ctx context.Context, d egress.Doer, host string, timeout time.Duration, unknown string) (robotsReadResult, error) {
	u := (&url.URL{Scheme: "https", Host: host, Path: "/robots.txt"}).String()
	fail := func(err error) (robotsReadResult, error) {
		return robotsReadResult{}, fmt.Errorf("page: robots.txt for %s: %w", host, err)
	}
	if d == nil {
		return fail(errors.New("sources: no http doer configured"))
	}
	fetchCtx, cancelFetch := context.WithCancel(ctx)
	defer cancelFetch()
	td := &attemptTimeoutDoer{next: d, timeout: timeout, onTimeout: cancelFetch}
	hdr := http.Header{"User-Agent": {UserAgent}}
	x, err := srcutil.GetExchange(fetchCtx, td, u, hdr, "", maxRobotsBytes, func(code int) bool {
		return code >= 200 && code < 300
	})
	if err != nil {
		if errors.Is(err, srcutil.ErrBoardNotFound) {
			return robotsReadResult{found: false, status: http.StatusNotFound}, nil
		}
		if errors.Is(err, srcutil.ErrBodyTooLarge) {
			return fail(ErrRobotsTooLarge)
		}
		var se *egress.StatusError
		if errors.As(err, &se) {
			if se.Code >= 400 && se.Code < 500 && se.Code != http.StatusTooManyRequests {
				return robotsReadResult{found: false, status: se.Code}, nil
			}
			if !errors.Is(err, srcutil.ErrRateLimited) {
				return fail(fmt.Errorf("status %d, so %s: %w", se.Code, unknown, err))
			}
		}
		return fail(err)
	}
	var finalHost string
	if x.FinalURL != nil {
		finalHost = strings.ToLower(x.FinalURL.Hostname())
	}
	return robotsReadResult{
		body:      x.Body,
		found:     true,
		status:    x.Status,
		finalHost: finalHost,
	}, nil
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

// parseCrawlDelay returns the Crawl-delay, in seconds, of the robots.txt
// groups that apply to agent: those naming it if any do, else those for "*".
// Several applicable groups or lines combine to the longest delay. No
// applicable Crawl-delay is 0.
//
// The content is untrusted. Lines that are not "key: value" and unknown keys
// are skipped, as RFC 9309 asks; a Crawl-delay in an applicable group that is
// not decimal seconds is an error, because guessing it as zero would pace
// faster than the site asked. An error quotes at most maxDelayText bytes of
// the value, escaped.
func parseCrawlDelay(body []byte, agent string) (float64, error) {
	var delay float64
	var first error // the first malformed Crawl-delay
	for _, r := range parseRobotsGroups(body, agent).applicable() {
		if r.key != "crawl-delay" {
			continue
		}
		secs, err := parseDelayValue(r.val)
		switch {
		case err == nil:
			delay = max(delay, secs)
		case first == nil:
			first = err
		}
	}
	if first != nil {
		return 0, first
	}
	return delay, nil
}

// parseDelayValue reads one Crawl-delay value as decimal seconds.
func parseDelayValue(val string) (float64, error) {
	if len(val) <= maxDelayText && delayRE.MatchString(val) {
		if secs, err := strconv.ParseFloat(val, 64); err == nil {
			return secs, nil
		}
	}
	if len(val) > maxDelayText {
		val = val[:maxDelayText]
	}
	return 0, fmt.Errorf("its Crawl-delay %q is not a number of seconds", val)
}

// productToken is the lower-cased leading product token of a user-agent
// value: "Vani/0.1 (+x)" is "vani".
func productToken(val string) string {
	end := strings.IndexFunc(val, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' || r == '-')
	})
	if end >= 0 {
		val = val[:end]
	}
	return strings.ToLower(val)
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
