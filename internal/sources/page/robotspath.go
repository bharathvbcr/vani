package page

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
)

// RobotsPolicy is the parsed robots.txt policy for one host: its applicable
// Allow/Disallow rules and validated Crawl-delay (at most MaxInterval).
// A zero RobotsPolicy represents an absent robots.txt (allows all paths, zero
// Crawl-delay).
type RobotsPolicy struct {
	found      bool
	rules      []robotsRule
	crawlDelay time.Duration
}

// Allows reports whether the policy permits fetching path (an absolute path
// without a query string). When robots.txt is absent, every path is allowed.
func (p RobotsPolicy) Allows(path string) bool {
	if !p.found {
		return true
	}
	return parseAllowedRules(p.rules, path)
}

// CrawlDelay returns the host's robots.txt Crawl-delay for Vani, rounded up to
// the millisecond, or 0 when robots.txt is absent or sets none.
func (p RobotsPolicy) CrawlDelay() time.Duration {
	return p.crawlDelay
}

// PaceInterval returns the longer of floor and the policy's Crawl-delay.
func (p RobotsPolicy) PaceInterval(floor time.Duration) time.Duration {
	return max(floor, p.crawlDelay)
}

// ReadRobotsPolicy reads https://host/robots.txt once through d, parses its
// Crawl-delay and Allow/Disallow rules for Vani, and returns the resulting
// RobotsPolicy. A non-429 4xx means no robots.txt (all paths allowed, zero
// Crawl-delay). An unreadable robots.txt, a malformed Crawl-delay, or a
// Crawl-delay above MaxInterval fails closed with an error
// (ErrCrawlDelayTooLong when over MaxInterval).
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
	secs, err := parseCrawlDelay(body, robotsAgent)
	if err != nil {
		return RobotsPolicy{}, fmt.Errorf("page: robots.txt for %s: %w", host, err)
	}
	if secs > MaxInterval.Seconds() {
		return RobotsPolicy{}, fmt.Errorf("%w: %s asks %gs, the cap is %s; its pages are not fetched", ErrCrawlDelayTooLong, host, secs, MaxInterval)
	}
	return RobotsPolicy{
		found:      true,
		rules:      parseRobotsGroups(body, robotsAgent).applicable(),
		crawlDelay: delayDuration(secs),
	}, nil
}

// RobotsAllows reports whether the robots.txt of host permits Vani to fetch
// path (an absolute path without a query string). It reads
// https://host/robots.txt through d under the same bounds as ReadRobotsPolicy:
// a non-429 4xx is no robots.txt, which allows; a 5xx, a failed or timed-out
// request, an oversized file, a malformed Crawl-delay, or a Crawl-delay above
// MaxInterval is an error, never "allowed", because a check that could not run
// or whose Crawl-delay exceeds the cap must not pass.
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
	policy, err := readRobotsPolicy(ctx, d, host, timeout)
	if err != nil {
		return nil, err
	}
	out := make([]bool, len(paths))
	for i, p := range paths {
		out[i] = policy.Allows(p)
	}
	return out, nil
}

// parseAllowed applies RFC 9309 §2.2 to the robots.txt groups that apply to
// agent (those naming it if any do, else those for "*"): the longest matching
// Allow or Disallow rule wins, Allow on a tie, and no matching rule allows.
// An empty Disallow matches nothing. The content is untrusted: unknown lines
// are skipped, and a pattern that does not compile matches nothing.
func parseAllowed(body []byte, agent, path string) bool {
	return parseAllowedRules(parseRobotsGroups(body, agent).applicable(), path)
}

func parseAllowedRules(rules []robotsRule, path string) bool {
	best, allowed := -1, true
	for _, r := range rules {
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
