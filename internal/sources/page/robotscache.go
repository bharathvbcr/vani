package page

import (
	"context"

	"github.com/bharathvbcr/Vani/internal/sources/robots"
)

const (
	// DefaultMaxRobotsCacheHosts is the default maximum number of hosts kept in
	// a run-scoped RobotsCache.
	DefaultMaxRobotsCacheHosts = robots.DefaultMaxCacheHosts
	// DefaultMaxRobotsCacheBytes is the default maximum total robots.txt body
	// bytes kept in a run-scoped RobotsCache.
	DefaultMaxRobotsCacheBytes = robots.DefaultMaxCacheBytes
)

// RobotsCache is a bounded, concurrency-safe, run-scoped cache of robots.txt
// reads shared with internal/sources/robots.
type RobotsCache = robots.RobotsCache

// NewRobotsCache returns a RobotsCache bounded to at most maxHosts entries and
// maxBytes total cached body bytes.
func NewRobotsCache(maxHosts int, maxBytes int64) *RobotsCache {
	return robots.NewRobotsCache(maxHosts, maxBytes)
}

// WithRobotsCache returns ctx carrying c so RobotsAllows, RobotsAllowsPaths,
// Paced, resolve, and site share cached robots.txt reads per host for the run.
func WithRobotsCache(ctx context.Context, c *RobotsCache) context.Context {
	return robots.WithCache(ctx, c)
}

func robotsCacheFrom(ctx context.Context) *RobotsCache {
	return robots.CacheFrom(ctx)
}
