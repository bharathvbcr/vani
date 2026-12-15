package page

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/robots"
)

// RobotsPolicy is one host's robots.txt as it applies to Vani: its Allow and
// Disallow rules and its Crawl-delay, validated to at most MaxInterval. The
// zero RobotsPolicy is a host with no robots.txt: every path allowed, no
// Crawl-delay.
type RobotsPolicy struct {
	found      bool
	policy     robots.Policy
	crawlDelay time.Duration
}

// Allows reports whether the policy permits fetching path (an absolute path
// without a query string). A host with no robots.txt allows every path.
func (p RobotsPolicy) Allows(path string) bool {
	if !p.found {
		return true
	}
	return p.policy.Allowed(path)
}

// CrawlDelay is the host's Crawl-delay for Vani, rounded up to the
// millisecond; 0 when the host sets none or has no robots.txt.
func (p RobotsPolicy) CrawlDelay() time.Duration { return p.crawlDelay }

// PaceInterval is the longer of floor (an adapter's own spacing) and the
// host's Crawl-delay: the gap a paced adapter keeps between requests.
func (p RobotsPolicy) PaceInterval(floor time.Duration) time.Duration {
	return max(floor, p.crawlDelay)
}

// ReadRobotsPolicy reads https://host/robots.txt once through d (sharing ctx's
// RobotsCache and honouring its HostThrottle, as every robots.txt read does).
// A non-429 4xx is no robots.txt: every path allowed, no Crawl-delay. A 5xx, a
// failed or timed-out request, an oversized file, a malformed Crawl-delay, or
// a Crawl-delay above MaxInterval (ErrCrawlDelayTooLong) is an error, never
// permission: a check that could not run must not pass as one that did, and a
// host that asks for a longer wait than Vani keeps is not fetched faster than
// it asked.
func ReadRobotsPolicy(ctx context.Context, d egress.Doer, host string) (RobotsPolicy, error) {
	return readRobotsPolicy(ctx, d, host, robotsTimeout)
}

func readRobotsPolicy(ctx context.Context, d egress.Doer, host string, timeout time.Duration) (RobotsPolicy, error) {
	host = strings.ToLower(host)
	body, found, err := readRobots(ctx, d, host, timeout, "whether it permits this path is unknown")
	if err != nil {
		return RobotsPolicy{}, err
	}
	if !found {
		return RobotsPolicy{}, nil
	}
	pol, err := robots.Parse(body, robotsAgent)
	if err != nil {
		return RobotsPolicy{}, fmt.Errorf("page: robots.txt for %s: %w", host, err)
	}
	secs, err := pol.CrawlDelay()
	if err != nil {
		return RobotsPolicy{}, fmt.Errorf("page: robots.txt for %s: %w", host, err)
	}
	if secs > MaxInterval.Seconds() {
		return RobotsPolicy{}, fmt.Errorf("%w: %s asks %gs, the cap is %s; its pages are not fetched", ErrCrawlDelayTooLong, host, secs, MaxInterval)
	}
	return RobotsPolicy{found: true, policy: pol, crawlDelay: delayDuration(secs)}, nil
}

// RobotsAllows reports whether the robots.txt of host permits Vani to fetch
// path (an absolute path without a query string), under ReadRobotsPolicy's
// rules: an error answers nothing and is never "allowed".
func RobotsAllows(ctx context.Context, d egress.Doer, host, path string) (bool, error) {
	return robotsAllows(ctx, d, host, path, robotsTimeout)
}

func robotsAllows(ctx context.Context, d egress.Doer, host, path string, timeout time.Duration) (bool, error) {
	got, err := robotsAllowsPaths(ctx, d, host, []string{path}, timeout)
	if err != nil {
		return false, err
	}
	return got[0], nil
}

// RobotsAllowsPaths is RobotsAllows for several paths of one host from a
// single read of its robots.txt: the answers are in the order of paths, and an
// error answers none of them.
func RobotsAllowsPaths(ctx context.Context, d egress.Doer, host string, paths ...string) ([]bool, error) {
	return robotsAllowsPaths(ctx, d, host, paths, robotsTimeout)
}

func robotsAllowsPaths(ctx context.Context, d egress.Doer, host string, paths []string, timeout time.Duration) ([]bool, error) {
	pol, err := readRobotsPolicy(ctx, d, host, timeout)
	if err != nil {
		return nil, err
	}
	out := make([]bool, len(paths))
	for i, p := range paths {
		out[i] = pol.Allows(p)
	}
	return out, nil
}
