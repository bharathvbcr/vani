package page

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
)

// RobotsCheck is the result of checking a host's robots.txt for a path.
type RobotsCheck struct {
	// Allowed reports whether robots.txt permits Vani to fetch the path.
	Allowed bool
	// CrawlDelay is the applicable Crawl-delay duration (0 when none is set).
	CrawlDelay time.Duration
	// Found is true when robots.txt returned 2xx and false on a non-429 4xx.
	Found bool
	// Fetched is true when this call issued a network request for robots.txt
	// rather than reading from ctx's RobotsCache.
	Fetched bool
}

// CheckRobots reads https://host/robots.txt through d (sharing ctx's
// RobotsCache and honoring ctx's HostThrottle), checks whether path is allowed
// for Vani, and parses any applicable Crawl-delay. A Crawl-delay above
// MaxInterval fails with ErrCrawlDelayTooLong.
func CheckRobots(ctx context.Context, d egress.Doer, host, path string) (RobotsCheck, error) {
	return checkRobots(ctx, d, host, path, robotsTimeout)
}

func checkRobots(ctx context.Context, d egress.Doer, host, path string, timeout time.Duration) (RobotsCheck, error) {
	if path == "" {
		path = "/"
	}
	body, found, fetched, err := readRobotsStatus(ctx, d, host, timeout, "whether it permits this path is unknown")
	if err != nil {
		return RobotsCheck{}, err
	}
	if !found {
		return RobotsCheck{Allowed: true, Found: false, Fetched: fetched}, nil
	}
	secs, err := parseCrawlDelay(body, robotsAgent)
	if err != nil {
		return RobotsCheck{}, fmt.Errorf("page: robots.txt for %s: %w", host, err)
	}
	if secs > MaxInterval.Seconds() {
		return RobotsCheck{}, fmt.Errorf("page: robots.txt for %s: %w (%gs > %s)", host, ErrCrawlDelayTooLong, secs, MaxInterval)
	}
	return RobotsCheck{
		Allowed:    parseAllowed(body, robotsAgent, path),
		CrawlDelay: delayDuration(secs),
		Found:      true,
		Fetched:    fetched,
	}, nil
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
