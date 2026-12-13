package page

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
)

// CheckRobotsPolicy reports whether robots.txt for host permits Vani to fetch
// path and sets a Crawl-delay at or below maxCrawlDelay (MaxInterval when
// non-positive). It reads https://host/robots.txt through readRobots, sharing
// RobotsCache, HostThrottle admission (srcutil.AdmitHost), and
// srcutil.GetExchange.
//
// Following RFC 9309 §2.3.1, a non-429 4xx means there is no robots.txt
// (allowed=true, found=false, err=nil). A Crawl-delay above maxCrawlDelay
// returns ErrCrawlDelayTooLong. A 5xx, HTTP 429, timeout, oversized body, or
// malformed Crawl-delay returns a non-nil error (fail-closed).
func CheckRobotsPolicy(ctx context.Context, d egress.Doer, host, path string, maxCrawlDelay time.Duration) (allowed bool, found bool, err error) {
	return checkRobotsPolicy(ctx, d, host, path, maxCrawlDelay, robotsTimeout)
}

func checkRobotsPolicy(ctx context.Context, d egress.Doer, host, path string, maxCrawlDelay, timeout time.Duration) (allowed bool, found bool, err error) {
	if maxCrawlDelay <= 0 {
		maxCrawlDelay = MaxInterval
	}
	if path == "" {
		path = "/"
	}
	body, found, err := readRobots(ctx, d, host, timeout, "whether it permits this path is unknown")
	if err != nil {
		return false, false, err
	}
	if !found {
		return true, false, nil
	}
	secs, err := parseCrawlDelay(body, robotsAgent)
	if err != nil {
		return false, true, fmt.Errorf("page: robots.txt for %s: %w", strings.ToLower(host), err)
	}
	if secs > maxCrawlDelay.Seconds() {
		return false, true, fmt.Errorf("%w: %s asks %gs, the cap is %s", ErrCrawlDelayTooLong, strings.ToLower(host), secs, maxCrawlDelay)
	}
	return parseAllowed(body, robotsAgent, path), true, nil
}

// RobotsAllows reports whether the robots.txt of host permits Vani to fetch
// path (an absolute path without a query string). It reads
// https://host/robots.txt through d under the same bounds as the Crawl-delay
// read: a 4xx is no robots.txt, which allows; a 5xx, a failed or timed-out
// request or an oversized file is an error, never "allowed", because a check
// that could not run must not pass as one that did.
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
	body, found, err := readRobots(ctx, d, host, timeout, "whether it permits this path is unknown")
	if err != nil {
		return nil, err
	}
	out := make([]bool, len(paths))
	for i, p := range paths {
		out[i] = !found || parseAllowed(body, robotsAgent, p)
	}
	return out, nil
}

// parseAllowed applies RFC 9309 §2.2 to the robots.txt groups that apply to
// agent (those naming it if any do, else those for "*"): the longest matching
// Allow or Disallow rule wins, Allow on a tie, and no matching rule allows.
// An empty Disallow matches nothing. The content is untrusted: unknown lines
// are skipped, and a pattern that does not compile matches nothing.
func parseAllowed(body []byte, agent, path string) bool {
	best, allowed := -1, true
	for _, r := range parseRobotsGroups(body, agent).applicable() {
		if r.key == "crawl-delay" || r.val == "" {
			continue // "Disallow:" with no path allows everything; an empty Allow adds nothing
		}
		re, err := ruleRegexp(r.val)
		if err != nil || !re.MatchString(path) {
			continue
		}
		if n := len(r.val); n > best || (n == best && r.key == "allow") {
			best, allowed = n, r.key == "allow"
		}
	}
	return allowed
}

// ruleRegexp compiles a robots.txt path pattern: a prefix match in which "*"
// is any run of characters and a trailing "$" anchors the end.
func ruleRegexp(pat string) (*regexp.Regexp, error) {
	anchored := strings.HasSuffix(pat, "$")
	pat = strings.TrimSuffix(pat, "$")
	parts := strings.Split(pat, "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	expr := "^" + strings.Join(parts, ".*")
	if anchored {
		expr += "$"
	}
	return regexp.Compile(expr)
}
