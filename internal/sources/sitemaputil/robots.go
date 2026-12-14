// Package sitemaputil provides shared robots.txt, XML sitemap, bounded detail
// fetching, gone/bot-challenge detection, and structured-data extraction
// primitives for sitemap-driven career-site adapters.
package sitemaputil

import (
	"context"
	"fmt"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// CheckRobots fetches https://{host}/robots.txt once (paced as a request of
// the board), enforces Crawl-delay <= 10s, checks that every required path is
// allowed for Vani's User-Agent, and raises pace.Every to the host's
// Crawl-delay when it exceeds the adapter's default pace.
//
// It fails closed when robots.txt is unreadable, malformed, sets Crawl-delay
// above 10 seconds, or disallows any required path.
func CheckRobots(ctx context.Context, d egress.Doer, pace *srcutil.Pacer, host string, paths ...string) (*page.RobotsPolicy, error) {
	if pace != nil {
		if err := pace.Wait(ctx); err != nil {
			return nil, err
		}
	}
	pol, err := page.FetchRobotsPolicy(ctx, d, host)
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		if !pol.Allows(p) {
			return nil, fmt.Errorf("robots.txt of %s disallows %s", host, p)
		}
	}
	if pace != nil && pol.CrawlDelay() > pace.Every {
		pace.Every = pol.CrawlDelay()
	}
	return pol, nil
}
