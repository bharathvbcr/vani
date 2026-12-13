package page

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// RobotsAllows reports whether the robots.txt of host permits Vani to fetch
// path (an absolute path without a query string). It reads
// https://host/robots.txt through d under the same bounds as the Crawl-delay
// read: a 4xx is no robots.txt, which allows; a 5xx, a failed or timed-out
// request, an oversized file, a malformed Crawl-delay, or a Crawl-delay above
// MaxInterval (ErrCrawlDelayTooLong) is an error, never "allowed", because a
// check that could not run or exceeds the pacing cap must not pass.
func RobotsAllows(ctx context.Context, d egress.Doer, host, path string) (bool, error) {
	return robotsAllows(ctx, d, host, path, robotsTimeout)
}

func robotsAllows(ctx context.Context, d egress.Doer, host, path string, timeout time.Duration) (bool, error) {
	got, _, err := robotsAllowsPaths(ctx, d, host, []string{path}, timeout)
	if err != nil {
		return false, err
	}
	return got[0], nil
}

// RobotsAllowsPaths is RobotsAllows for several paths of one host from a
// single read of its robots.txt: the answers are in the order of paths, and an
// error answers none of them.
func RobotsAllowsPaths(ctx context.Context, d egress.Doer, host string, paths ...string) ([]bool, error) {
	got, _, err := robotsAllowsPaths(ctx, d, host, paths, robotsTimeout)
	return got, err
}

// RobotsCheck paces a single read of host's robots.txt through pace, enforces
// its Crawl-delay (rejecting malformed values and failing closed with
// ErrCrawlDelayTooLong when the delay exceeds MaxInterval), raises pace.Every
// to max(pace.Every, delay), and reports whether each path in paths is allowed.
func RobotsCheck(ctx context.Context, d egress.Doer, pace *srcutil.Pacer, host string, paths ...string) ([]bool, error) {
	if pace == nil {
		return nil, errors.New("page: RobotsCheck needs a pacer")
	}
	if err := pace.Wait(ctx); err != nil {
		return nil, err
	}
	allowed, delay, err := robotsAllowsPaths(ctx, d, host, paths, robotsTimeout)
	if err != nil {
		return nil, err
	}
	pace.Every = max(pace.Every, delay)
	return allowed, nil
}

func robotsAllowsPaths(ctx context.Context, d egress.Doer, host string, paths []string, timeout time.Duration) ([]bool, time.Duration, error) {
	body, found, err := readRobots(ctx, d, host, timeout, "whether it permits this path is unknown")
	if err != nil {
		return nil, 0, err
	}
	var delay time.Duration
	if found {
		secs, err := parseCrawlDelay(body, robotsAgent)
		if err != nil {
			return nil, 0, fmt.Errorf("page: robots.txt for %s: %w", strings.ToLower(host), err)
		}
		if secs > MaxInterval.Seconds() {
			return nil, 0, fmt.Errorf("%w: %s asks %gs, the cap is %s; its pages are not fetched", ErrCrawlDelayTooLong, strings.ToLower(host), secs, MaxInterval)
		}
		delay = delayDuration(secs)
	}
	out := make([]bool, len(paths))
	for i, p := range paths {
		out[i] = !found || parseAllowed(body, robotsAgent, p)
	}
	return out, delay, nil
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
