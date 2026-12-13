package page

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
)

// RobotsPolicy is the path permissions and validated Crawl-delay from a single
// read of a host's robots.txt.
type RobotsPolicy struct {
	Allowed    []bool
	CrawlDelay time.Duration
}

// RobotsAllows reports whether the robots.txt of host permits Vani to fetch
// path (an absolute path without a query string). It reads
// https://host/robots.txt through d under the same bounds as the Crawl-delay
// read: a 4xx is no robots.txt, which allows; a 5xx, a failed or timed-out
// request, an oversized file, a malformed Crawl-delay, or a Crawl-delay above
// MaxInterval is an error, never "allowed", because a check that could not run
// or a host that asks for a longer delay than Vani supports must not pass.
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
	pol, err := robotsPolicyForPaths(ctx, d, host, paths, timeout)
	if err != nil {
		return nil, err
	}
	return pol.Allowed, nil
}

// RobotsPolicyForPaths reads https://host/robots.txt once and reports whether
// each path in paths is allowed for Vani along with the host's validated
// Crawl-delay (0 when none is set). A malformed Crawl-delay returns a parse
// error, and a Crawl-delay above MaxInterval fails closed with
// ErrCrawlDelayTooLong.
func RobotsPolicyForPaths(ctx context.Context, d egress.Doer, host string, paths ...string) (RobotsPolicy, error) {
	return robotsPolicyForPaths(ctx, d, host, paths, robotsTimeout)
}

func robotsPolicyForPaths(ctx context.Context, d egress.Doer, host string, paths []string, timeout time.Duration) (RobotsPolicy, error) {
	body, found, err := readRobots(ctx, d, host, timeout, "whether it permits this path is unknown")
	if err != nil {
		return RobotsPolicy{}, err
	}
	var delay time.Duration
	if found {
		secs, err := parseCrawlDelay(body, robotsAgent)
		if err != nil {
			return RobotsPolicy{}, fmt.Errorf("page: robots.txt for %s: %w", host, err)
		}
		if secs > MaxInterval.Seconds() {
			return RobotsPolicy{}, fmt.Errorf("%w: %s asks %gs, the cap is %s; its pages are not fetched", ErrCrawlDelayTooLong, host, secs, MaxInterval)
		}
		delay = delayDuration(secs)
	}
	out := make([]bool, len(paths))
	for i, p := range paths {
		out[i] = !found || parseAllowed(body, robotsAgent, p)
	}
	return RobotsPolicy{Allowed: out, CrawlDelay: delay}, nil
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
