package page

import (
	"context"
	"fmt"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/robots"
)

const (
	// UserAgent is what every careers-page request carries: lightpanda's
	// (--user-agent) and Vani's own robots.txt read.
	UserAgent = robots.UserAgent
	// robotsAgent is UserAgent's product token, lower-cased: the robots.txt
	// group Vani obeys.
	robotsAgent = robots.ProductAgent
	// maxRobotsBytes bounds a robots.txt body (RFC 9309).
	maxRobotsBytes = robots.MaxRobotsBytes
	// robotsTimeout bounds one robots.txt request, connection through body.
	robotsTimeout = robots.DefaultTimeout
	// maxDelayText is the longest Crawl-delay value parsed.
	maxDelayText = robots.MaxDelayText
)

var (
	// ErrCrawlDelayTooLong is a host whose Crawl-delay is above MaxInterval.
	ErrCrawlDelayTooLong = robots.ErrCrawlDelayTooLong
	// ErrRobotsTooLarge is a robots.txt body over maxRobotsBytes.
	ErrRobotsTooLarge = robots.ErrTooLarge
)

func crawlDelay(ctx context.Context, d egress.Doer, host string, timeout time.Duration) (float64, error) {
	secs, err := robots.CrawlDelay(ctx, d, host, timeout)
	if err != nil {
		return 0, fmt.Errorf("page: %w", err)
	}
	return secs, nil
}

func readRobots(ctx context.Context, d egress.Doer, host string, timeout time.Duration, unknown string) ([]byte, bool, error) {
	body, found, _, err := robots.ReadRaw(ctx, d, host, robots.FetchOptions{
		Timeout: timeout,
		Unknown: unknown,
	})
	if err != nil {
		return nil, false, fmt.Errorf("page: %w", err)
	}
	return body, found, nil
}

func parseCrawlDelay(body []byte, agent string) (float64, error) {
	return robots.ParseCrawlDelay(body, agent)
}

func productToken(val string) string {
	return robots.ProductToken(val)
}

func delayDuration(secs float64) time.Duration {
	return robots.DelayDuration(secs)
}
