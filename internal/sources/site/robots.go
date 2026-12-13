package site

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/page"
)

const (
	// MaxCrawlDelaySeconds is the upper bound on robots.txt Crawl-delay
	// (docs/LEGAL.md: a Crawl-delay above 10s fails the host closed).
	MaxCrawlDelaySeconds = 10.0
)

// ErrCrawlDelayTooLong is returned when robots.txt specifies a Crawl-delay > 10s.
var ErrCrawlDelayTooLong = errors.New("site: robots.txt Crawl-delay exceeds 10s")

type robotsPolicy struct {
	policy     *page.RobotsPolicy
	fetched    bool
	sitemaps   []string
	crawlDelay time.Duration
}

func (p robotsPolicy) allowed(rawPath string) bool {
	if !p.fetched || p.policy == nil {
		return true
	}
	return p.policy.Allowed(rawPath)
}

// loadRobotsPolicy reads https://<domain>/robots.txt through the shared
// page.FetchRobotsPolicy engine (honoring HostThrottle and RobotsCache),
// enforces same-host redirects, preserves site sentinel errors, and filters
// Sitemap directives to clean same-domain https URLs.
func loadRobotsPolicy(
	ctx context.Context,
	d egress.Doer,
	domain string,
	timeout time.Duration,
) (robotsPolicy, []string, error) {
	pol, err := page.FetchRobotsPolicy(ctx, d, domain, timeout)
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return robotsPolicy{}, nil, ctx.Err()
		}
		if errors.Is(err, page.ErrCrawlDelayTooLong) {
			return robotsPolicy{}, nil, fmt.Errorf("site: robots.txt for %s: %w: %w", domain, ErrCrawlDelayTooLong, err)
		}
		if errors.Is(err, page.ErrRobotsTooLarge) {
			return robotsPolicy{}, nil, fmt.Errorf("site: robots.txt for %s: %w: %w", domain, errBodyTooLarge, err)
		}
		return robotsPolicy{}, nil, fmt.Errorf("site: robots.txt for %s: %w", domain, err)
	}
	if pol.FinalHost != "" && !strings.EqualFold(pol.FinalHost, domain) {
		return robotsPolicy{}, nil, fmt.Errorf("site: robots.txt for %s redirected off %s to %s", domain, domain, pol.FinalHost)
	}
	if !pol.Fetched {
		status := pol.Status
		if status == 0 {
			status = http.StatusNotFound
		}
		note := fmt.Sprintf("robots.txt for %s returned HTTP %d (treating as absent)", domain, status)
		return robotsPolicy{policy: pol, fetched: false}, []string{note}, nil
	}

	var (
		sitemaps []string
		seenSM   = map[string]bool{}
		notes    []string
	)
	for _, val := range pol.Sitemaps {
		if clean, valid := cleanSameDomainSitemapURL(val, domain); valid {
			if !seenSM[clean] {
				seenSM[clean] = true
				sitemaps = append(sitemaps, clean)
			}
		} else if val != "" {
			notes = append(notes, fmt.Sprintf("ignored robots.txt sitemap directive %q", truncNote(val)))
		}
	}

	return robotsPolicy{
		policy:     pol,
		fetched:    true,
		sitemaps:   sitemaps,
		crawlDelay: pol.CrawlDelay,
	}, notes, nil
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
