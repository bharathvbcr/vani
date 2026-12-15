package page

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
)

var (
	// ErrCrawlDelayTooLong is a host whose Crawl-delay is above MaxInterval.
	// Its pages are not fetched: pacing them at the cap would go faster than
	// the site asked.
	ErrCrawlDelayTooLong = errors.New("page: robots.txt Crawl-delay exceeds the per-host wait cap")
	// ErrRobotsTooLarge is a robots.txt body over maxRobotsBytes.
	ErrRobotsTooLarge = errors.New("page: robots.txt exceeds the size limit")
)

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

func readRobotsUncached(ctx context.Context, d egress.Doer, host string, timeout time.Duration, unknown string) (body []byte, found bool, err error) {
	u := (&url.URL{Scheme: "https", Host: host, Path: "/robots.txt"}).String()
	fail := func(err error) ([]byte, bool, error) {
		return nil, false, fmt.Errorf("page: robots.txt for %s: %w", host, err)
	}
	if d == nil {
		return fail(errors.New("sources: no http doer configured"))
	}
	fetchCtx, cancelFetch := context.WithCancel(ctx)
	defer cancelFetch()
	td := &attemptTimeoutDoer{next: d, timeout: timeout, onTimeout: cancelFetch}
	hdr := http.Header{"User-Agent": {UserAgent}}
	x, receipt, err := srcutil.GetExchangeReceipt(fetchCtx, td, u, hdr, "", maxRobotsBytes, func(code int) bool {
		return code >= 200 && code < 300
	})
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
		return fail(err)
	}
	defer receipt.Close()
	if _, err := robots.Parse(x.Body, robotsAgent); err != nil {
		receipt.MarkInconclusive()
		return fail(err)
	}
	receipt.ConfirmOK()
	return x.Body, true, nil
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
