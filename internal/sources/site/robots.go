package site

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/robots"
)

const (
	// MaxCrawlDelaySeconds is the upper bound on robots.txt Crawl-delay
	// (docs/LEGAL.md: a Crawl-delay above 10s fails the host closed).
	MaxCrawlDelaySeconds = robots.MaxCrawlDelaySeconds
)

// ErrCrawlDelayTooLong is returned when robots.txt specifies a Crawl-delay > 10s.
var ErrCrawlDelayTooLong = robots.ErrCrawlDelayTooLong

type robotsPolicy struct {
	fetched    bool
	policy     robots.Policy
	sitemaps   []string
	crawlDelay time.Duration
}

func (p robotsPolicy) allowed(rawPath string) bool {
	if !p.fetched {
		return true
	}
	return p.policy.Allowed(rawPath)
}

// fetchRobots reads https://<domain>/robots.txt once via internal/sources/robots.
// Non-429 4xx means no robots.txt (allowed); 5xx, 429, non-2xx/4xx status,
// timeout, network error, oversized body, or Crawl-delay > 10s fails closed.
func fetchRobots(
	ctx context.Context,
	d egress.Doer,
	domain string,
	timeout time.Duration,
) (robotsPolicy, []string, error) {
	if cd, ok := d.(*robots.CheckingDoer); ok {
		d = cd.Underlying()
	}
	res, err := robots.Fetch(ctx, d, domain, robots.FetchOptions{
		Timeout:  timeout,
		SameHost: true,
		Accept:   "text/plain; charset=utf-8, */*;q=0.1",
	})
	if err != nil {
		if errors.Is(err, robots.ErrTooLarge) {
			return robotsPolicy{}, nil, fmt.Errorf("site: %w: %w", errBodyTooLarge, err)
		}
		return robotsPolicy{}, nil, fmt.Errorf("site: %w", err)
	}
	if !res.Found {
		note := fmt.Sprintf("robots.txt for %s returned HTTP %d (treating as absent)", domain, res.Status)
		return robotsPolicy{fetched: false}, []string{note}, nil
	}
	delay, err := res.Policy.CheckCrawlDelay(MaxCrawlDelaySeconds)
	if err != nil {
		return robotsPolicy{}, nil, fmt.Errorf("site: robots.txt for %s: %w", domain, err)
	}
	sitemaps, notes := res.Policy.Sitemaps(domain)
	return robotsPolicy{
		fetched:    true,
		policy:     res.Policy,
		sitemaps:   sitemaps,
		crawlDelay: delay,
	}, notes, nil
}

func truncNote(s string) string {
	s = cleanLine(s, 120)
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}
