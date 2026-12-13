package page

import (
	"context"
	"fmt"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/robots"
)

// RobotsAllows reports whether the robots.txt of host permits Vani to fetch
// path (an absolute path without a query string).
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
// single read of its robots.txt.
func RobotsAllowsPaths(ctx context.Context, d egress.Doer, host string, paths ...string) ([]bool, error) {
	return robotsAllowsPaths(ctx, d, host, paths, robotsTimeout)
}

func robotsAllowsPaths(ctx context.Context, d egress.Doer, host string, paths []string, timeout time.Duration) ([]bool, error) {
	got, err := robots.AllowsPaths(ctx, d, host, paths, timeout)
	if err != nil {
		return nil, fmt.Errorf("page: %w", err)
	}
	return got, nil
}

func parseAllowed(body []byte, agent, path string) bool {
	return robots.ParseAllowed(body, agent, path)
}
