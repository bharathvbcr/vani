package site

import (
	"context"
	"errors"
	"fmt"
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
	robotsProductAgent = "vani"
	// MaxCrawlDelaySeconds is the upper bound on robots.txt Crawl-delay
	// (docs/LEGAL.md: a Crawl-delay above 10s fails the host closed).
	MaxCrawlDelaySeconds = 10.0
)

// ErrCrawlDelayTooLong is returned when robots.txt specifies a Crawl-delay > 10s.
var ErrCrawlDelayTooLong = errors.New("site: robots.txt Crawl-delay exceeds 10s")

type robotsPolicy struct {
	fetched    bool
	policy     robots.Policy
	sitemaps   []string
	crawlDelay time.Duration
}

// fetchRobots reads https://<domain>/robots.txt once under MaxRobotsBytes.
// 4xx means no robots.txt (allowed); 5xx, non-2xx/4xx status, timeout,
// network error, oversized body, or Crawl-delay > 10s fails closed.
func fetchRobots(
	ctx context.Context,
	d egress.Doer,
	domain string,
	timeout time.Duration,
) (robotsPolicy, []string, error) {
	robotsURL := (&url.URL{Scheme: "https", Host: domain, Path: "/robots.txt"}).String()
	// Every hop of the robots.txt read keeps the host's throttle probe for the
	// board's own request: srcutil spots a robots read by its path, which a
	// redirect to /static/robots.txt no longer has.
	resp, err := fetchSameHost(
		srcutil.WithKeepHostProbe(ctx),
		d,
		nil,
		robotsURL,
		domain,
		"text/plain; charset=utf-8, */*;q=0.1",
		timeout,
		MaxRobotsBytes,
		nil,
	)
	if err != nil {
		return robotsPolicy{}, nil, fmt.Errorf("site: robots.txt for %s: %w", domain, err)
	}

	switch {
	case resp.status >= 200 && resp.status < 300:
		policy, notes, err := parseRobots(resp.body, domain)
		if err != nil {
			return robotsPolicy{}, nil, fmt.Errorf("site: robots.txt for %s: %w", domain, err)
		}
		policy.fetched = true
		return policy, notes, nil
	case resp.status >= 400 && resp.status < 500 && resp.status != 429:
		note := fmt.Sprintf("robots.txt for %s returned HTTP %d (treating as absent)", domain, resp.status)
		return robotsPolicy{fetched: false}, []string{note}, nil
	default:
		return robotsPolicy{}, nil, fmt.Errorf("site: robots.txt for %s returned status %d", domain, resp.status)
	}
}

// parseRobots implements RFC 9309 group selection ("vani" falling back to "*"),
// enforces Crawl-delay <= 10s, and extracts clean same-domain https Sitemap directives.
func parseRobots(body []byte, domain string) (robotsPolicy, []string, error) {
	pol := robots.Parse(body, robotsProductAgent)

	secs, err := pol.CrawlDelay()
	if err != nil {
		return robotsPolicy{}, nil, err
	}
	if secs > MaxCrawlDelaySeconds {
		return robotsPolicy{}, nil, fmt.Errorf("%w (%gs > %gs)", ErrCrawlDelayTooLong, secs, MaxCrawlDelaySeconds)
	}

	var (
		sitemaps []string
		seenSM   = map[string]bool{}
		notes    []string
	)
	for _, raw := range pol.Sitemaps() {
		if clean, valid := cleanSameDomainSitemapURL(raw, domain); valid {
			if !seenSM[clean] {
				seenSM[clean] = true
				sitemaps = append(sitemaps, clean)
			}
		} else if raw != "" {
			notes = append(notes, fmt.Sprintf("ignored robots.txt sitemap directive %q", truncNote(raw)))
		}
	}

	return robotsPolicy{
		policy:     pol,
		sitemaps:   sitemaps,
		crawlDelay: time.Duration(secs * float64(time.Second)),
	}, notes, nil
}

func (p robotsPolicy) allowed(rawPath string) bool {
	if !p.fetched {
		return true
	}
	if rawPath == "" {
		rawPath = "/"
	}
	return p.policy.Allowed(rawPath)
}

// policyCheck is p.allowed as fetchSameHost's redirect check: a refused
// target is recorded through recordDisallowed like any disallowed path.
func policyCheck(p robotsPolicy, recordDisallowed func(string)) func(string) bool {
	return func(path string) bool {
		if p.allowed(path) {
			return true
		}
		if recordDisallowed != nil {
			recordDisallowed(path)
		}
		return false
	}
}

// cleanSameDomainSitemapURL accepts only clean https://<domain>/... URLs with
// no userinfo, port, fragment, whitespace, or control characters.
func cleanSameDomainSitemapURL(raw, domain string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxURLLen || !utf8.ValidString(raw) {
		return "", false
	}
	if strings.ContainsAny(raw, " \t\r\n#") || strings.ContainsFunc(raw, unicode.IsControl) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" {
		return "", false
	}
	if u.User != nil || u.Port() != "" || u.Fragment != "" || u.RawFragment != "" {
		return "", false
	}
	if !strings.EqualFold(u.Hostname(), domain) {
		return "", false
	}
	if u.Path == "" || !strings.HasPrefix(u.Path, "/") || hasDotDotSegment(u.Path) {
		return "", false
	}
	u.Scheme = "https"
	u.Host = domain
	return u.String(), true
}

func hasDotDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func truncNote(s string) string {
	s = cleanLine(s, 120)
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}
