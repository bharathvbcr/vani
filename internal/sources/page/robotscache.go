package page

import (
	"container/list"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	// DefaultMaxRobotsCacheHosts is the default maximum number of hosts kept in
	// a run-scoped RobotsCache.
	DefaultMaxRobotsCacheHosts = 512
	// DefaultMaxRobotsCacheBytes is the default maximum total robots.txt body
	// bytes kept in a run-scoped RobotsCache.
	DefaultMaxRobotsCacheBytes = 8 << 20
)

type robotsCacheKey struct{}

// WithRobotsCache returns ctx carrying c so RobotsAllows, RobotsAllowsPaths,
// CheckRobots, and Paced share cached robots.txt reads per host for the run.
func WithRobotsCache(ctx context.Context, c *RobotsCache) context.Context {
	return context.WithValue(ctx, robotsCacheKey{}, c)
}

// EnsureRobotsCache returns ctx unchanged when it already carries a
// RobotsCache, or attaches a new default-bounded cache otherwise.
func EnsureRobotsCache(ctx context.Context) context.Context {
	if robotsCacheFrom(ctx) != nil {
		return ctx
	}
	return WithRobotsCache(ctx, NewRobotsCache(DefaultMaxRobotsCacheHosts, DefaultMaxRobotsCacheBytes))
}

func robotsCacheFrom(ctx context.Context) *RobotsCache {
	c, _ := ctx.Value(robotsCacheKey{}).(*RobotsCache)
	return c
}

type robotsCacheItem struct {
	host  string
	body  []byte
	found bool
}

type robotsFlight struct {
	done   chan struct{}
	cancel context.CancelFunc

	body  []byte
	found bool
	err   error

	waiters int // guarded by RobotsCache.mu
}

// RobotsCache is a bounded, concurrency-safe, run-scoped cache of robots.txt
// reads with per-host single-flight deduplication. Only successful HTTP 2xx
// bodies and non-429 HTTP 4xx absence results are cached; errors (including
// HTTP 429, 5xx, timeouts, and transport failures) are never cached.
type RobotsCache struct {
	mu         sync.Mutex
	maxHosts   int
	maxBytes   int64
	entries    map[string]*list.Element
	order      *list.List // front = most recently used, back = least recently used
	totalBytes int64
	inflight   map[string]*robotsFlight
}

// NewRobotsCache returns a RobotsCache bounded to at most maxHosts entries and
// maxBytes total cached body bytes. Non-positive limits fall back to
// DefaultMaxRobotsCacheHosts and DefaultMaxRobotsCacheBytes.
func NewRobotsCache(maxHosts int, maxBytes int64) *RobotsCache {
	if maxHosts <= 0 {
		maxHosts = DefaultMaxRobotsCacheHosts
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxRobotsCacheBytes
	}
	return &RobotsCache{
		maxHosts: maxHosts,
		maxBytes: maxBytes,
		entries:  make(map[string]*list.Element),
		order:    list.New(),
		inflight: make(map[string]*robotsFlight),
	}
}

func (c *RobotsCache) initLocked() {
	if c.maxHosts <= 0 {
		c.maxHosts = DefaultMaxRobotsCacheHosts
	}
	if c.maxBytes <= 0 {
		c.maxBytes = DefaultMaxRobotsCacheBytes
	}
	if c.entries == nil {
		c.entries = make(map[string]*list.Element)
	}
	if c.order == nil {
		c.order = list.New()
	}
	if c.inflight == nil {
		c.inflight = make(map[string]*robotsFlight)
	}
}

// do returns the cached robots.txt result for host or coordinates a single
// in-flight fetch via fn. Waiting callers honor their own ctx cancellation
// without aborting an in-flight fetch still awaited by another caller; if all
// waiters cancel, the in-flight fetch is cancelled.
func (c *RobotsCache) do(ctx context.Context, host string, fn func(context.Context) ([]byte, bool, error)) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	host = strings.ToLower(host)
	robotsURL := (&url.URL{Scheme: "https", Host: host, Path: "/robots.txt"}).String()
	if err := srcutil.AdmitHost(ctx, host, http.MethodGet, robotsURL); err != nil {
		return nil, false, fmt.Errorf("page: robots.txt for %s: %w", host, err)
	}

	c.mu.Lock()
	c.initLocked()
	if elem, ok := c.entries[host]; ok {
		c.order.MoveToFront(elem)
		item := elem.Value.(*robotsCacheItem)
		c.mu.Unlock()
		return item.body, item.found, nil
	}
	f, inFlight := c.inflight[host]
	if !inFlight {
		fetchCtx, fetchCancel := context.WithCancel(context.WithoutCancel(ctx))
		f = &robotsFlight{
			done:    make(chan struct{}),
			cancel:  fetchCancel,
			waiters: 1,
		}
		c.inflight[host] = f
		c.mu.Unlock()

		go func() {
			defer fetchCancel()
			body, found, err := fn(fetchCtx)
			c.mu.Lock()
			f.body, f.found, f.err = body, found, err
			// Only the host's current flight publishes: a flight detached when
			// its callers all cancelled may finish after a replacement cached a
			// newer policy, which its older read must not overwrite.
			if c.inflight[host] == f {
				if err == nil {
					c.putLocked(host, body, found)
				}
				delete(c.inflight, host)
			}
			close(f.done)
			c.mu.Unlock()
		}()
	} else {
		f.waiters++
		c.mu.Unlock()
	}

	select {
	case <-f.done:
		c.mu.Lock()
		f.waiters--
		c.mu.Unlock()
		return f.body, f.found, f.err
	case <-ctx.Done():
		c.mu.Lock()
		f.waiters--
		if f.waiters == 0 {
			if c.inflight[host] == f {
				delete(c.inflight, host)
			}
			f.cancel()
		}
		c.mu.Unlock()
		return nil, false, ctx.Err()
	}
}

func (c *RobotsCache) putLocked(host string, body []byte, found bool) {
	size := int64(len(body))
	if size > c.maxBytes {
		return
	}
	if elem, ok := c.entries[host]; ok {
		item := elem.Value.(*robotsCacheItem)
		c.totalBytes -= int64(len(item.body))
		item.body = body
		item.found = found
		c.totalBytes += size
		c.order.MoveToFront(elem)
	} else {
		item := &robotsCacheItem{host: host, body: body, found: found}
		elem := c.order.PushFront(item)
		c.entries[host] = elem
		c.totalBytes += size
	}
	for len(c.entries) > c.maxHosts || c.totalBytes > c.maxBytes {
		back := c.order.Back()
		if back == nil {
			break
		}
		item := back.Value.(*robotsCacheItem)
		c.order.Remove(back)
		delete(c.entries, item.host)
		c.totalBytes -= int64(len(item.body))
	}
}

// stats returns the current entry count and total cached bytes.
func (c *RobotsCache) stats() (hosts int, totalBytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries), c.totalBytes
}
