// Package robots implements RFC 9309 robots.txt parsing, Crawl-delay
// validation, Sitemap directive collection, and path-matching rules using
// only the Go standard library.
package robots

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// MaxDelayText is the longest Crawl-delay value parsed, and how much of a
// malformed one an error quotes.
const MaxDelayText = 32

// delayRE is the only Crawl-delay spelling accepted: decimal seconds.
var delayRE = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)$`)

// rawRule is one rule line of a robots.txt group: key is "allow",
// "disallow" or "crawl-delay" (lower-cased), val the trimmed text after the
// colon, comment removed.
type rawRule struct{ key, val string }

// groups is the rule lines of the robots.txt groups that name one agent
// and of those that name "*", plus raw non-empty Sitemap directive values.
type groups struct {
	named, star []rawRule
	// sawNamed is true when some group names the agent, even one with no rules:
	// RFC 9309 §2.2.1 then ignores the "*" groups altogether.
	sawNamed bool
	sitemaps []string
}

// applicable is the rules that govern the agent: those of the groups naming it
// if any group does, else those of the "*" groups, each in file order.
func (g groups) applicable() []rawRule {
	if g.sawNamed {
		return g.named
	}
	return g.star
}

// parseGroups is the single RFC 9309 §2.2.1 group reader behind Crawl-delay,
// Allow/Disallow, and Sitemap extraction. A group is one or more user-agent
// lines followed by its rules; a user-agent line after a rule starts a new
// group. A group that names both the agent and "*" adds its rules to both
// lists. Sitemap directives (RFC 9309 §2.2.3) are collected outside groups
// without ending or starting a group. Lines that are not "key: value" and
// unknown keys are skipped and leave the current group as it was. The content
// is untrusted: nothing here interprets a rule's value.
func parseGroups(body []byte, agent string) groups {
	body = bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))
	agent = strings.ToLower(agent)
	var g groups
	inAgents := false                 // the previous directive was a user-agent line
	curNamed, curStar := false, false // the current group names agent / names "*"
	for line := range bytes.SplitSeq(body, []byte("\n")) {
		if i := bytes.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		k, v, ok := strings.Cut(string(line), ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "user-agent":
			if !inAgents {
				curNamed, curStar = false, false
			}
			inAgents = true
			switch {
			case ProductToken(val) == agent:
				curNamed, g.sawNamed = true, true
			case val == "*":
				curStar = true
			}
		case "sitemap":
			// RFC 9309 §2.2.3: Sitemap is outside groups and does not end or start one.
			if val != "" {
				g.sitemaps = append(g.sitemaps, val)
			}
		case "allow", "disallow", "crawl-delay":
			inAgents = false // a rule: the next user-agent line starts a new group
			r := rawRule{key: key, val: val}
			if curNamed {
				g.named = append(g.named, r)
			}
			if curStar {
				g.star = append(g.star, r)
			}
		}
	}
	return g
}

type compiledRule struct {
	allow bool
	raw   string
	re    *regexp.Regexp
}

// Policy is the parsed, precompiled robots.txt policy for one product token.
// A zero Policy allows all paths, has zero Crawl-delay, and lists no sitemaps.
type Policy struct {
	rules         []compiledRule
	sitemaps      []string
	crawlDelay    float64
	crawlDelayErr error
}

// Parse reads body as an RFC 9309 robots.txt file for agent (a product token,
// matched case-insensitively), precompiling applicable Allow/Disallow rules
// once, evaluating Crawl-delay directives, and collecting raw Sitemap values.
func Parse(body []byte, agent string) Policy {
	g := parseGroups(body, agent)
	applicable := g.applicable()
	p := Policy{
		sitemaps: g.sitemaps,
	}
	for _, r := range applicable {
		if r.key == "crawl-delay" {
			secs, err := parseDelayValue(r.val)
			switch {
			case err == nil:
				p.crawlDelay = max(p.crawlDelay, secs)
			case p.crawlDelayErr == nil:
				p.crawlDelayErr = err
			}
			continue
		}
		if r.val == "" {
			continue // "Disallow:" with no path allows everything; an empty Allow adds nothing
		}
		re, err := compilePattern(r.val)
		if err != nil {
			continue
		}
		p.rules = append(p.rules, compiledRule{
			allow: r.key == "allow",
			raw:   r.val,
			re:    re,
		})
	}
	if p.crawlDelayErr != nil {
		p.crawlDelay = 0
	}
	return p
}

// Allowed applies RFC 9309 §2.2 to path using the policy's precompiled Allow
// and Disallow rules: the longest matching rule wins, Allow wins on a tie, and
// no matching rule allows.
func (p Policy) Allowed(path string) bool {
	best, allowed := -1, true
	for _, r := range p.rules {
		if !r.re.MatchString(path) {
			continue
		}
		if n := len(r.raw); n > best || (n == best && r.allow) {
			best, allowed = n, r.allow
		}
	}
	return allowed
}

// CrawlDelay returns the maximum Crawl-delay in seconds for the applicable
// group(s), or the first malformed Crawl-delay error. No applicable
// Crawl-delay returns 0, nil.
func (p Policy) CrawlDelay() (float64, error) {
	if p.crawlDelayErr != nil {
		return 0, p.crawlDelayErr
	}
	return p.crawlDelay, nil
}

// Sitemaps returns the raw non-empty Sitemap directive values collected from
// the robots.txt file in file order.
func (p Policy) Sitemaps() []string {
	if len(p.sitemaps) == 0 {
		return nil
	}
	return append([]string(nil), p.sitemaps...)
}

// ParseCrawlDelay returns the Crawl-delay, in seconds, of the robots.txt
// groups that apply to agent: those naming it if any do, else those for "*".
// Several applicable groups or lines combine to the longest delay. No
// applicable Crawl-delay is 0.
//
// The content is untrusted. Lines that are not "key: value" and unknown keys
// are skipped, as RFC 9309 asks; a Crawl-delay in an applicable group that is
// not decimal seconds (or exceeds MaxDelayText bytes) is an error, because
// guessing it as zero would pace faster than the site asked. An error quotes
// at most MaxDelayText bytes of the value, escaped.
func ParseCrawlDelay(body []byte, agent string) (float64, error) {
	var delay float64
	var first error // the first malformed Crawl-delay
	for _, r := range parseGroups(body, agent).applicable() {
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
	if len(val) <= MaxDelayText && delayRE.MatchString(val) {
		if secs, err := strconv.ParseFloat(val, 64); err == nil {
			return secs, nil
		}
	}
	if len(val) > MaxDelayText {
		val = val[:MaxDelayText]
	}
	return 0, fmt.Errorf("its Crawl-delay %q is not a number of seconds", val)
}

// ProductToken is the lower-cased leading product token of a user-agent
// value: "Vani/0.1 (+x)" is "vani".
func ProductToken(val string) string {
	end := strings.IndexFunc(val, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' || r == '-')
	})
	if end >= 0 {
		val = val[:end]
	}
	return strings.ToLower(val)
}

// compilePattern compiles a robots.txt path pattern: a prefix match in which
// "*" is any run of characters and a trailing "$" anchors the end.
func compilePattern(pat string) (*regexp.Regexp, error) {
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
