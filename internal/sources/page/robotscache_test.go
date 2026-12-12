package page

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestRobots429RetriesAndSucceeds(t *testing.T) {
	var waits []time.Duration
	t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}))

	var calls atomic.Int32
	d := &robotsDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
		n := calls.Add(1)
		if n <= 2 {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Retry-After": {"2"}},
				Body:       io.NopCloser(strings.NewReader("slow down")),
				Request:    req,
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader("User-agent: *\nDisallow: /private/\n")),
			Request:    req,
		}, nil
	}}

	cache := NewRobotsCache(16, 1<<20)
	th := srcutil.NewHostThrottle(nil, nil)
	ctx := WithRobotsCache(srcutil.WithHostThrottle(srcutil.WithRetryBudget(context.Background(), srcutil.BoardRetryBudget), th), cache)

	allowed, err := RobotsAllows(ctx, d, "retry.example.com", "/jobs/")
	if err != nil || !allowed {
		t.Fatalf("first RobotsAllows(/jobs/): got %v, %v; want true, nil", allowed, err)
	}
	if calls.Load() != 3 || len(waits) != 2 {
		t.Fatalf("calls=%d waits=%v, want 3 calls and 2 waits", calls.Load(), waits)
	}
	if c := th.Cooldowns(); len(c) != 0 {
		t.Errorf("unexpected cooldown after successful retry: %+v", c)
	}

	// Second call must hit the cache and respect Disallow without another fetch.
	allowed, err = RobotsAllows(ctx, d, "retry.example.com", "/private/secret")
	if err != nil || allowed {
		t.Fatalf("cached RobotsAllows(/private/secret): got %v, %v; want false, nil", allowed, err)
	}
	if calls.Load() != 3 {
		t.Errorf("calls=%d after cached read, want 3", calls.Load())
	}
}

func TestRobots429PersistentUpdatesThrottleAndFailsClosed(t *testing.T) {
	var waits []time.Duration
	t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}))

	d := robotsReply(http.StatusTooManyRequests, "User-agent: *\nAllow: /\n")
	cache := NewRobotsCache(16, 1<<20)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
	ctx := WithRobotsCache(srcutil.WithHostThrottle(srcutil.WithRetryBudget(context.Background(), srcutil.BoardRetryBudget), th), cache)

	allowed, err := RobotsAllows(ctx, d, "rl.example.com", "/jobs/")
	if allowed || !errors.Is(err, srcutil.ErrRateLimited) {
		t.Fatalf("RobotsAllows on persistent 429: got %v, %v; want false, srcutil.ErrRateLimited", allowed, err)
	}
	if len(waits) == 0 {
		t.Errorf("expected retry waits before giving up on 429")
	}
	if c := th.Cooldowns()["rl.example.com"]; c.Runs != 1 {
		t.Errorf("HostThrottle cooldowns = %+v, want Runs=1 for rl.example.com", th.Cooldowns())
	}
	if hosts, bytes := cache.stats(); hosts != 0 || bytes != 0 {
		t.Errorf("429 was cached: hosts=%d bytes=%d, want 0, 0", hosts, bytes)
	}
}

func TestRobots429UncachedFallbackFailsClosed(t *testing.T) {
	d := robotsReply(http.StatusTooManyRequests, "User-agent: *\nAllow: /\n")
	ctx := srcutil.WithRetryBudget(context.Background(), 0)
	allowed, err := RobotsAllows(ctx, d, "nocache.example.com", "/careers")
	if allowed || !errors.Is(err, srcutil.ErrRateLimited) {
		t.Fatalf("uncached 429: got %v, %v; want false, srcutil.ErrRateLimited", allowed, err)
	}
	if n := len(d.requests()); n != 1 {
		t.Errorf("requests=%d, want 1", n)
	}
}

func TestRobotsCacheSharedAcrossAllowsPathsAndPaced(t *testing.T) {
	d := robotsReply(http.StatusOK, "User-agent: *\nDisallow: /secret/\nCrawl-delay: 0\n")
	cache := NewRobotsCache(16, 1<<20)
	ctx := WithRobotsCache(context.Background(), cache)

	if ok, err := RobotsAllows(ctx, d, "Shared.Example.com", "/jobs"); err != nil || !ok {
		t.Fatalf("RobotsAllows(/jobs): %v, %v", ok, err)
	}
	if ok, err := RobotsAllows(ctx, d, "shared.example.com", "/secret/x"); err != nil || ok {
		t.Fatalf("RobotsAllows(/secret/x): %v, %v", ok, err)
	}
	if got, err := RobotsAllowsPaths(ctx, d, "SHARED.EXAMPLE.COM", "/jobs", "/secret/y"); err != nil || len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("RobotsAllowsPaths: %v, %v", got, err)
	}
	inner := &timingBrowser{}
	p := mustRobotsPaced(t, inner, d, 0)
	if _, err := p.Load(ctx, "https://shared.example.com/jobs/1"); err != nil {
		t.Fatalf("Paced.Load: %v", err)
	}
	if reqs := d.requests(); len(reqs) != 1 {
		t.Fatalf("got %d /robots.txt requests (%v), want exactly 1", len(reqs), reqs)
	}
}

func TestRobotsCacheCachesNon429FourXX(t *testing.T) {
	d := robotsReply(http.StatusNotFound, "not found")
	cache := NewRobotsCache(16, 1<<20)
	ctx := WithRobotsCache(context.Background(), cache)

	for i := range 3 {
		ok, err := RobotsAllows(ctx, d, "absent.example.com", "/jobs")
		if err != nil || !ok {
			t.Fatalf("call %d: got %v, %v; want true, nil", i, ok, err)
		}
	}
	if reqs := d.requests(); len(reqs) != 1 {
		t.Fatalf("got %d requests (%v), want 1", len(reqs), reqs)
	}
	if hosts, bytes := cache.stats(); hosts != 1 || bytes != 0 {
		t.Errorf("stats: hosts=%d bytes=%d, want 1, 0", hosts, bytes)
	}
}

func TestRobotsCacheDoesNotCacheErrors(t *testing.T) {
	noRetry := srcutil.WithRetryBudget(context.Background(), 0)
	cases := []struct {
		name   string
		handle func(ctx context.Context, req *http.Request) (*http.Response, error)
	}{
		{
			name: "429",
			handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			},
		},
		{
			name: "500",
			handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			},
		},
		{
			name: "503",
			handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			},
		},
		{
			name: "transport",
			handle: func(_ context.Context, _ *http.Request) (*http.Response, error) {
				return nil, errors.New("connection refused")
			},
		},
		{
			name: "oversized",
			handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(strings.Repeat("#", maxRobotsBytes+1))), Request: req}, nil
			},
		},
		{
			name: "timeout",
			handle: func(ctx context.Context, _ *http.Request) (*http.Response, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var fail atomic.Bool
			fail.Store(true)
			d := &robotsDoer{handle: func(ctx context.Context, req *http.Request) (*http.Response, error) {
				if fail.Load() {
					return tc.handle(ctx, req)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("User-agent: *\nAllow: /\n")), Request: req}, nil
			}}
			cache := NewRobotsCache(16, 1<<20)
			ctx := WithRobotsCache(noRetry, cache)

			timeout := robotsTimeout
			if tc.name == "timeout" {
				timeout = 30 * time.Millisecond
			}
			if ok, err := robotsAllows(ctx, d, "err.example.com", "/jobs", timeout); err == nil || ok {
				t.Fatalf("expected error on first call, got %v, %v", ok, err)
			}
			if hosts, _ := cache.stats(); hosts != 0 {
				t.Fatalf("error was cached: hosts=%d", hosts)
			}

			fail.Store(false)
			if ok, err := robotsAllows(ctx, d, "err.example.com", "/jobs", robotsTimeout); err != nil || !ok {
				t.Fatalf("second call after recovery: got %v, %v; want true, nil", ok, err)
			}
			if n := len(d.requests()); n != 2 {
				t.Fatalf("requests=%d, want 2", n)
			}
		})
	}
}

func TestRobotsCacheSingleFlightDeduplication(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	d := &robotsDoer{handle: func(ctx context.Context, req *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader("User-agent: *\nDisallow: /no\n")),
			Request:    req,
		}, nil
	}}

	cache := NewRobotsCache(16, 1<<20)
	ctx := WithRobotsCache(context.Background(), cache)

	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	got := make([]bool, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i], errs[i] = RobotsAllows(ctx, d, "sf.example.com", "/yes")
		}(i)
	}
	<-started
	// Give other goroutines a moment to queue on the in-flight call.
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()

	for i := range n {
		if errs[i] != nil || !got[i] {
			t.Errorf("caller %d: got %v, %v; want true, nil", i, got[i], errs[i])
		}
	}
	if c := calls.Load(); c != 1 {
		t.Fatalf("concurrent callers triggered %d HTTP requests, want 1", c)
	}
}

func TestRobotsCacheSingleFlightCallerCancelDoesNotAbortOther(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var fetchCanceled atomic.Bool
	d := &robotsDoer{handle: func(ctx context.Context, req *http.Request) (*http.Response, error) {
		close(started)
		select {
		case <-release:
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("User-agent: *\nAllow: /\n")),
				Request:    req,
			}, nil
		case <-ctx.Done():
			fetchCanceled.Store(true)
			return nil, ctx.Err()
		}
	}}

	cache := NewRobotsCache(16, 1<<20)
	ctxA, cancelA := context.WithCancel(WithRobotsCache(context.Background(), cache))
	ctxB := WithRobotsCache(context.Background(), cache)

	resA := make(chan error, 1)
	go func() {
		_, err := RobotsAllows(ctxA, d, "cancel.example.com", "/jobs")
		resA <- err
	}()
	<-started

	resB := make(chan struct {
		ok  bool
		err error
	}, 1)
	go func() {
		ok, err := RobotsAllows(ctxB, d, "cancel.example.com", "/jobs")
		resB <- struct {
			ok  bool
			err error
		}{ok, err}
	}()
	// Wait until B has joined the in-flight entry.
	deadline := time.Now().Add(2 * time.Second)
	for {
		cache.mu.Lock()
		f := cache.inflight["cancel.example.com"]
		w := 0
		if f != nil {
			w = f.waiters
		}
		cache.mu.Unlock()
		if w == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second caller did not join in-flight request")
		}
		time.Sleep(time.Millisecond)
	}

	// Cancel the initiating caller A; B must still succeed.
	cancelA()
	if err := <-resA; !errors.Is(err, context.Canceled) {
		t.Fatalf("caller A err = %v, want context.Canceled", err)
	}
	close(release)
	gotB := <-resB
	if gotB.err != nil || !gotB.ok {
		t.Fatalf("caller B = %v, %v; want true, nil", gotB.ok, gotB.err)
	}
	if fetchCanceled.Load() {
		t.Errorf("shared fetch was cancelled despite active caller B")
	}
	if reqs := d.requests(); len(reqs) != 1 {
		t.Errorf("requests = %d, want 1", len(reqs))
	}
}

func TestRobotsCacheSingleFlightAllCallersCancelAbortsFetch(t *testing.T) {
	started := make(chan struct{})
	aborted := make(chan struct{})
	d := &robotsDoer{handle: func(ctx context.Context, _ *http.Request) (*http.Response, error) {
		close(started)
		<-ctx.Done()
		close(aborted)
		return nil, ctx.Err()
	}}

	cache := NewRobotsCache(16, 1<<20)
	ctx, cancel := context.WithCancel(WithRobotsCache(context.Background(), cache))
	done := make(chan error, 1)
	go func() {
		_, err := RobotsAllows(ctx, d, "abort.example.com", "/jobs")
		done <- err
	}()
	<-started
	cancel()

	select {
	case <-aborted:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight fetch was not cancelled after all waiters cancelled")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestRobotsCacheBoundsMaxHostsAndMaxBytes(t *testing.T) {
	t.Run("maxHosts evicts LRU", func(t *testing.T) {
		d := robotsReply(http.StatusOK, "User-agent: *\nAllow: /\n")
		cache := NewRobotsCache(2, 1<<20)
		ctx := WithRobotsCache(context.Background(), cache)

		for _, h := range []string{"a.example.com", "b.example.com"} {
			if _, err := RobotsAllows(ctx, d, h, "/"); err != nil {
				t.Fatal(err)
			}
		}
		// Touch a.example.com so b.example.com becomes LRU.
		if _, err := RobotsAllows(ctx, d, "a.example.com", "/"); err != nil {
			t.Fatal(err)
		}
		// Adding c.example.com evicts b.example.com.
		if _, err := RobotsAllows(ctx, d, "c.example.com", "/"); err != nil {
			t.Fatal(err)
		}
		if hosts, _ := cache.stats(); hosts != 2 {
			t.Fatalf("hosts = %d, want 2", hosts)
		}
		// a.example.com is still cached (3 requests total).
		if _, err := RobotsAllows(ctx, d, "a.example.com", "/"); err != nil {
			t.Fatal(err)
		}
		if n := len(d.requests()); n != 3 {
			t.Fatalf("requests = %d, want 3 (a still cached)", n)
		}
		// b.example.com was evicted, so reading it triggers a 4th request.
		if _, err := RobotsAllows(ctx, d, "b.example.com", "/"); err != nil {
			t.Fatal(err)
		}
		if n := len(d.requests()); n != 4 {
			t.Fatalf("requests = %d, want 4 (b evicted)", n)
		}
	})

	t.Run("maxBytes evicts and refuses oversized entry", func(t *testing.T) {
		bodies := map[string]string{
			"a.example.com":   strings.Repeat("a", 40),
			"b.example.com":   strings.Repeat("b", 40),
			"c.example.com":   strings.Repeat("c", 50),
			"big.example.com": strings.Repeat("x", 120),
		}
		d := &robotsDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(bodies[req.URL.Hostname()])),
				Request:    req,
			}, nil
		}}
		cache := NewRobotsCache(10, 100)
		ctx := WithRobotsCache(context.Background(), cache)

		for _, h := range []string{"a.example.com", "b.example.com"} {
			if _, err := RobotsAllows(ctx, d, h, "/"); err != nil {
				t.Fatal(err)
			}
		}
		if hosts, total := cache.stats(); hosts != 2 || total != 80 {
			t.Fatalf("after a+b: hosts=%d bytes=%d, want 2, 80", hosts, total)
		}
		// Adding c (50 bytes) exceeds 100 bytes -> evicts a (40 bytes), leaving b+c = 90 bytes.
		if _, err := RobotsAllows(ctx, d, "c.example.com", "/"); err != nil {
			t.Fatal(err)
		}
		if hosts, total := cache.stats(); hosts != 2 || total != 90 {
			t.Fatalf("after c: hosts=%d bytes=%d, want 2, 90", hosts, total)
		}
		// Adding big (120 bytes > maxBytes=100) succeeds for caller but is refused by cache without evicting b+c.
		if _, err := RobotsAllows(ctx, d, "big.example.com", "/"); err != nil {
			t.Fatal(err)
		}
		if hosts, total := cache.stats(); hosts != 2 || total != 90 {
			t.Fatalf("after big: hosts=%d bytes=%d, want 2, 90", hosts, total)
		}
		// Reading big again hits the network again.
		if _, err := RobotsAllows(ctx, d, "big.example.com", "/"); err != nil {
			t.Fatal(err)
		}
		if n := len(d.requests()); n != 5 {
			t.Fatalf("requests = %d, want 5", n)
		}
	})
}

func markHost429(t *testing.T, ctx context.Context, host, retryAfter string) {
	t.Helper()
	d429 := &robotsDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
		hdr := http.Header{}
		if retryAfter != "" {
			hdr.Set("Retry-After", retryAfter)
		}
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     hdr,
			Body:       io.NopCloser(strings.NewReader("rate limited")),
			Request:    req,
		}, nil
	}}
	_, err := srcutil.GetExchange(srcutil.WithRetryBudget(ctx, 0), d429, "https://"+host+"/api", nil, "", 1<<10, func(code int) bool {
		return code >= 200 && code < 300
	})
	if !errors.Is(err, srcutil.ErrRateLimited) {
		t.Fatalf("markHost429(%s): got %v, want ErrRateLimited", host, err)
	}
}

func TestRobotsCacheHonoursHostThrottleBlocked(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
	cache := NewRobotsCache(16, 1<<20)
	d := robotsReply(http.StatusOK, "User-agent: *\nDisallow: /private/\n")
	ctx := WithRobotsCache(srcutil.WithHostThrottle(srcutil.WithRetryBudget(context.Background(), srcutil.BoardRetryBudget), th), cache)

	// Prime the cache with a 200 response.
	if ok, err := RobotsAllows(ctx, d, "blocked.example.com", "/jobs/"); err != nil || !ok {
		t.Fatalf("prime RobotsAllows: got %v, %v; want true, nil", ok, err)
	}
	if n := len(d.requests()); n != 1 {
		t.Fatalf("requests after prime = %d, want 1", n)
	}

	// Mark the host blocked in HostThrottle (Retry-After > maxInRunCool).
	markHost429(t, ctx, "blocked.example.com", "3600")

	allowed, err := RobotsAllows(ctx, d, "blocked.example.com", "/jobs/")
	var rl *srcutil.RateLimitedError
	if allowed || !errors.Is(err, srcutil.ErrRateLimited) || !errors.As(err, &rl) {
		t.Fatalf("cached RobotsAllows on blocked host: got %v, %v; want false, *srcutil.RateLimitedError", allowed, err)
	}
	paths, err := RobotsAllowsPaths(ctx, d, "blocked.example.com", "/jobs/", "/private/x")
	rl = nil
	if paths != nil || !errors.Is(err, srcutil.ErrRateLimited) || !errors.As(err, &rl) {
		t.Fatalf("cached RobotsAllowsPaths on blocked host: got %v, %v; want nil, *srcutil.RateLimitedError", paths, err)
	}
	// Direct cache.do call must also enforce HostBlocked without invoking fn.
	fnCalled := false
	_, _, err = cache.do(ctx, "blocked.example.com", func(context.Context) ([]byte, bool, error) {
		fnCalled = true
		return nil, false, nil
	})
	rl = nil
	if fnCalled || !errors.Is(err, srcutil.ErrRateLimited) || !errors.As(err, &rl) {
		t.Fatalf("cache.do on blocked host: fnCalled=%v err=%v; want false, *srcutil.RateLimitedError", fnCalled, err)
	}
	if n := len(d.requests()); n != 1 {
		t.Fatalf("blocked host triggered extra HTTP requests: got %d, want 1", n)
	}
}

func TestRobotsCacheHonoursHostThrottleCooling(t *testing.T) {
	var (
		mu    sync.Mutex
		waits []time.Duration
	)
	t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return ctx.Err()
	}))

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
	cache := NewRobotsCache(16, 1<<20)
	d := robotsReply(http.StatusOK, "User-agent: *\nDisallow: /private/\n")
	base := WithRobotsCache(srcutil.WithHostThrottle(context.Background(), th), cache)
	budgeted := srcutil.WithRetryBudget(base, srcutil.BoardRetryBudget)
	noBudget := srcutil.WithRetryBudget(base, 0)

	// Prime cache for both hosts.
	if ok, err := RobotsAllows(budgeted, d, "cool-one.example.com", "/jobs/"); err != nil || !ok {
		t.Fatalf("prime cool-one: got %v, %v", ok, err)
	}
	if ok, err := RobotsAllows(budgeted, d, "cool-two.example.com", "/jobs/"); err != nil || !ok {
		t.Fatalf("prime cool-two: got %v, %v", ok, err)
	}
	if n := len(d.requests()); n != 2 {
		t.Fatalf("requests after prime = %d, want 2", n)
	}

	// Mark both hosts cooling in HostThrottle (Retry-After: 15 <= maxInRunCool).
	markHost429(t, base, "cool-one.example.com", "15")
	markHost429(t, base, "cool-two.example.com", "15")

	// With zero retry budget, cooling hosts refuse immediately with *RateLimitedError.
	var rl *srcutil.RateLimitedError
	if ok, err := RobotsAllows(noBudget, d, "cool-one.example.com", "/jobs/"); ok || !errors.Is(err, srcutil.ErrRateLimited) || !errors.As(err, &rl) {
		t.Fatalf("cooling RobotsAllows with zero budget: got %v, %v; want false, *srcutil.RateLimitedError", ok, err)
	}
	rl = nil
	if got, err := RobotsAllowsPaths(noBudget, d, "cool-two.example.com", "/jobs/", "/private/x"); got != nil || !errors.Is(err, srcutil.ErrRateLimited) || !errors.As(err, &rl) {
		t.Fatalf("cooling RobotsAllowsPaths with zero budget: got %v, %v; want nil, *srcutil.RateLimitedError", got, err)
	}
	if len(waits) != 0 {
		t.Fatalf("zero-budget calls waited %v, want none", waits)
	}

	// With retry budget, RobotsAllows waits out cooling and serves the cached entry with no extra HTTP request.
	if ok, err := RobotsAllows(budgeted, d, "cool-one.example.com", "/private/x"); err != nil || ok {
		t.Fatalf("cooling RobotsAllows with budget: got %v, %v; want false (disallowed), nil", ok, err)
	}
	if got, err := RobotsAllowsPaths(budgeted, d, "cool-two.example.com", "/jobs/", "/private/x"); err != nil || len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("cooling RobotsAllowsPaths with budget: got %v, %v; want [true false], nil", got, err)
	}
	if len(waits) != 2 || waits[0] != 15*time.Second || waits[1] != 15*time.Second {
		t.Fatalf("waits = %v, want [15s 15s]", waits)
	}
	if n := len(d.requests()); n != 2 {
		t.Fatalf("cooling cached reads triggered extra HTTP requests: got %d, want 2", n)
	}
}
