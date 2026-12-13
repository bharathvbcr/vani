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
	if hosts, bytes := cache.Stats(); hosts != 0 || bytes != 0 {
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
	if hosts, bytes := cache.Stats(); hosts != 1 || bytes != 0 {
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
			if hosts, _ := cache.Stats(); hosts != 0 {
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
		if cache.InFlightWaiters("cancel.example.com") == 2 {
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

func TestRobotsCacheDetachesCancelledFlightForImmediateReplacement(t *testing.T) {
	firstStarted := make(chan struct{})
	firstCtxCanceled := make(chan struct{})
	firstRelease := make(chan struct{})
	firstExited := make(chan struct{})

	secondStarted := make(chan struct{})
	secondRelease := make(chan struct{})

	var calls atomic.Int32
	d := &robotsDoer{handle: func(ctx context.Context, req *http.Request) (*http.Response, error) {
		switch calls.Add(1) {
		case 1:
			close(firstStarted)
			<-ctx.Done()
			close(firstCtxCanceled)
			// Stay blocked after cancellation to simulate a slow-exiting fetch.
			<-firstRelease
			close(firstExited)
			return nil, ctx.Err()
		case 2:
			close(secondStarted)
			<-secondRelease
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("User-agent: *\nDisallow: /private/\n")),
				Request:    req,
			}, nil
		default:
			return nil, errors.New("unexpected third fetch")
		}
	}}

	cache := NewRobotsCache(16, 1<<20)
	ctx1, cancel1 := context.WithCancel(WithRobotsCache(context.Background(), cache))
	res1 := make(chan error, 1)
	go func() {
		_, err := RobotsAllows(ctx1, d, "detach.example.com", "/jobs")
		res1 <- err
	}()
	<-firstStarted

	// Cancel the sole waiter; flight 1 must be cancelled and detached from
	// c.inflight immediately, even before its goroutine exits.
	cancel1()
	if err := <-res1; !errors.Is(err, context.Canceled) {
		t.Fatalf("caller 1 err = %v, want context.Canceled", err)
	}
	<-firstCtxCanceled

	if cache.InFlightWaiters("detach.example.com") != 0 {
		t.Fatal("cancelled flight still attached to cache.inflight")
	}

	// A live caller arriving while flight 1 is still exiting must start a fresh
	// flight (flight 2) rather than joining the cancelled one.
	ctx2 := WithRobotsCache(context.Background(), cache)
	type result struct {
		ok  bool
		err error
	}
	res2 := make(chan result, 1)
	go func() {
		ok, err := RobotsAllows(ctx2, d, "detach.example.com", "/jobs")
		res2 <- result{ok, err}
	}()
	select {
	case <-secondStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("live caller did not start a fresh flight after previous flight detached")
	}

	// Let flight 1 exit while flight 2 is still in flight; flight 1 must not
	// remove flight 2 from c.inflight.
	close(firstRelease)
	<-firstExited

	// A third caller arriving now must join flight 2 rather than starting a 3rd HTTP call.
	res3 := make(chan result, 1)
	go func() {
		ok, err := RobotsAllows(ctx2, d, "detach.example.com", "/private/x")
		res3 <- result{ok, err}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if cache.InFlightWaiters("detach.example.com") == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("caller 3 did not join replacement flight 2")
		}
		time.Sleep(time.Millisecond)
	}

	close(secondRelease)
	got2 := <-res2
	if got2.err != nil || !got2.ok {
		t.Fatalf("caller 2: got %v, %v; want true, nil", got2.ok, got2.err)
	}
	got3 := <-res3
	if got3.err != nil || got3.ok {
		t.Fatalf("caller 3: got %v, %v; want false, nil", got3.ok, got3.err)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("HTTP calls = %d, want 2", n)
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
		if hosts, _ := cache.Stats(); hosts != 2 {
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
		if hosts, total := cache.Stats(); hosts != 2 || total != 80 {
			t.Fatalf("after a+b: hosts=%d bytes=%d, want 2, 80", hosts, total)
		}
		// Adding c (50 bytes) exceeds 100 bytes -> evicts a (40 bytes), leaving b+c = 90 bytes.
		if _, err := RobotsAllows(ctx, d, "c.example.com", "/"); err != nil {
			t.Fatal(err)
		}
		if hosts, total := cache.Stats(); hosts != 2 || total != 90 {
			t.Fatalf("after c: hosts=%d bytes=%d, want 2, 90", hosts, total)
		}
		// Adding big (120 bytes > maxBytes=100) succeeds for caller but is refused by cache without evicting b+c.
		if _, err := RobotsAllows(ctx, d, "big.example.com", "/"); err != nil {
			t.Fatal(err)
		}
		if hosts, total := cache.Stats(); hosts != 2 || total != 90 {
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

func TestRobotsCacheRespectsHostThrottleBlockedCoolingAndProbe(t *testing.T) {
	t.Run("cached entry refuses blocked host", func(t *testing.T) {
		t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))

		robotsD := robotsReply(http.StatusOK, "User-agent: *\nAllow: /\n")
		cache := NewRobotsCache(16, 1<<20)
		now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
		ctx := WithRobotsCache(srcutil.WithHostThrottle(srcutil.WithRetryBudget(context.Background(), srcutil.BoardRetryBudget), th), cache)

		// Populate RobotsCache while host is open.
		if ok, err := RobotsAllows(ctx, robotsD, "blocked.example.com", "/jobs"); err != nil || !ok {
			t.Fatalf("initial RobotsAllows: %v, %v", ok, err)
		}
		if n := len(robotsD.requests()); n != 1 {
			t.Fatalf("requests=%d, want 1", n)
		}

		// Trigger hostBlocked via a 429 with long Retry-After on an API call.
		api429 := &robotsDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Retry-After": {"7200"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		}}
		var v struct{}
		if err := srcutil.GetJSON(ctx, api429, "https://blocked.example.com/api", &v); !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("expected rate limit to block host, got %v", err)
		}

		// Cached RobotsAllows must refuse with *srcutil.RateLimitedError.
		ok, err := RobotsAllows(ctx, robotsD, "blocked.example.com", "/jobs")
		var rl *srcutil.RateLimitedError
		if ok || !errors.Is(err, srcutil.ErrRateLimited) || !errors.As(err, &rl) {
			t.Fatalf("cached RobotsAllows on blocked host = %v, %v; want false, *srcutil.RateLimitedError", ok, err)
		}
		if n := len(robotsD.requests()); n != 1 {
			t.Errorf("robots requests=%d, want 1", n)
		}
	})

	t.Run("cached entry waits out in-run cooling", func(t *testing.T) {
		var mu sync.Mutex
		now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		var waits []time.Duration
		t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			now = now.Add(d)
			waits = append(waits, d)
			mu.Unlock()
			return ctx.Err()
		}))
		clock := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}

		robotsD := robotsReply(http.StatusOK, "User-agent: *\nAllow: /\n")
		cache := NewRobotsCache(16, 1<<20)
		th := srcutil.NewHostThrottle(nil, clock)
		run := WithRobotsCache(srcutil.WithHostThrottle(srcutil.WithRunRetryBudget(context.Background(), srcutil.RunRetryBudget), th), cache)

		// Populate cache while host is open.
		if ok, err := RobotsAllows(srcutil.WithRetryBudget(run, srcutil.BoardRetryBudget), robotsD, "cool.example.com", "/jobs"); err != nil || !ok {
			t.Fatalf("initial RobotsAllows: %v, %v", ok, err)
		}

		// Put host into in-run cooling via 429s.
		api429 := robotsReply(http.StatusTooManyRequests, "")
		var v struct{}
		_ = srcutil.GetJSON(srcutil.WithRetryBudget(run, srcutil.BoardRetryBudget), api429, "https://cool.example.com/api", &v)

		// Caller without enough budget is refused with *srcutil.RateLimitedError.
		ok, err := RobotsAllows(srcutil.WithRetryBudget(run, time.Second), robotsD, "cool.example.com", "/jobs")
		var rl *srcutil.RateLimitedError
		if ok || !errors.Is(err, srcutil.ErrRateLimited) || !errors.As(err, &rl) {
			t.Fatalf("cooling with tight budget: got %v, %v; want *srcutil.RateLimitedError", ok, err)
		}

		// Caller with budget waits out cooling and serves cached entry without new HTTP fetch.
		mu.Lock()
		before := len(waits)
		mu.Unlock()
		if ok, err := RobotsAllows(srcutil.WithRetryBudget(run, srcutil.BoardRetryBudget), robotsD, "cool.example.com", "/jobs"); err != nil || !ok {
			t.Fatalf("cooling with budget: got %v, %v; want true, nil", ok, err)
		}
		mu.Lock()
		after := len(waits)
		mu.Unlock()
		if after <= before {
			t.Errorf("expected RobotsAllows to wait out in-run cooling (waits before=%d after=%d)", before, after)
		}
		if n := len(robotsD.requests()); n != 1 {
			t.Errorf("robots requests=%d, want 1", n)
		}
	})

	t.Run("cached entry waits for active probe", func(t *testing.T) {
		t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))

		for _, tc := range []struct {
			name        string
			probeStatus int
			wantRL      bool
		}{
			{name: "probe_429_fails_cached_caller", probeStatus: http.StatusTooManyRequests, wantRL: true},
			{name: "probe_200_serves_cached_entry", probeStatus: http.StatusOK, wantRL: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
				cache := NewRobotsCache(16, 1<<20)
				// Pre-populate cache directly on a fresh host, then attach throttle with due probe.
				robotsD := robotsReply(http.StatusOK, "User-agent: *\nAllow: /\n")
				if ok, err := RobotsAllows(WithRobotsCache(context.Background(), cache), robotsD, "probe.example.com", "/jobs"); err != nil || !ok {
					t.Fatalf("seed cache: %v, %v", ok, err)
				}

				th := srcutil.NewHostThrottle(map[string]srcutil.HostCooldown{
					"probe.example.com": {Runs: 1, Last: now.Add(-time.Hour)},
				}, func() time.Time { return now })
				ctx := WithRobotsCache(srcutil.WithHostThrottle(context.Background(), th), cache)

				probeStarted := make(chan struct{})
				releaseProbe := make(chan struct{})
				probeDoer := &robotsDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
					close(probeStarted)
					<-releaseProbe
					body := `{"ok":true}`
					if tc.probeStatus == http.StatusTooManyRequests {
						body = ""
					}
					return &http.Response{
						StatusCode: tc.probeStatus,
						Header:     http.Header{},
						Body:       io.NopCloser(strings.NewReader(body)),
						Request:    req,
					}, nil
				}}

				probeDone := make(chan error, 1)
				go func() {
					var v map[string]any
					probeDone <- srcutil.GetJSON(ctx, probeDoer, "https://probe.example.com/api", &v)
				}()
				<-probeStarted

				type res struct {
					ok  bool
					err error
				}
				cachedDone := make(chan res, 1)
				go func() {
					ok, err := RobotsAllows(ctx, robotsD, "probe.example.com", "/jobs")
					cachedDone <- res{ok, err}
				}()

				// Must wait while probe is in flight.
				select {
				case r := <-cachedDone:
					t.Fatalf("RobotsAllows returned (%v, %v) while probe was active", r.ok, r.err)
				case <-time.After(30 * time.Millisecond):
				}

				close(releaseProbe)
				<-probeDone

				select {
				case r := <-cachedDone:
					if tc.wantRL {
						var rl *srcutil.RateLimitedError
						if r.ok || !errors.Is(r.err, srcutil.ErrRateLimited) || !errors.As(r.err, &rl) {
							t.Fatalf("after 429 probe: got %v, %v; want false, *srcutil.RateLimitedError", r.ok, r.err)
						}
					} else if r.err != nil || !r.ok {
						t.Fatalf("after 200 probe: got %v, %v; want true, nil", r.ok, r.err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("RobotsAllows did not wake after probe settled")
				}
				if n := len(robotsD.requests()); n != 1 {
					t.Errorf("robots requests=%d, want 1", n)
				}
			})
		}
	})
}

// A flight whose only caller cancelled is detached: a replacement flight may
// then cache a newer policy, and the detached flight finishing later must not
// overwrite it with the older one it fetched.
func TestRobotsCacheDetachedFlightDoesNotOverwriteReplacement(t *testing.T) {
	c := NewRobotsCache(0, 0)
	const host = "detached.example.com"
	release := make(chan struct{})
	started := make(chan struct{})
	finishedA := make(chan struct{})
	var call atomic.Int32
	d := &robotsDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
		if call.Add(1) == 1 {
			close(started)
			<-release // finishes its fetch despite the cancel
			defer close(finishedA)
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("User-agent: *\nDisallow: /old\n")), Request: req}, nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("User-agent: *\nDisallow: /new\n")), Request: req}, nil
	}}

	ctxA, cancelA := context.WithCancel(WithRobotsCache(context.Background(), c))
	errA := make(chan error, 1)
	go func() {
		_, err := RobotsAllows(ctxA, d, host, "/old")
		errA <- err
	}()
	<-started
	if c.InFlightWaiters(host) == 0 {
		t.Fatal("no flight for A")
	}
	cancelA()
	if err := <-errA; !errors.Is(err, context.Canceled) {
		t.Fatalf("A returned %v, want context.Canceled", err)
	}

	ctxB := WithRobotsCache(context.Background(), c)
	ok, err := RobotsAllows(ctxB, d, host, "/new")
	if err != nil || ok {
		t.Fatalf("replacement RobotsAllows(/new) = %v, %v; want false, nil", ok, err)
	}

	close(release)
	<-finishedA
	time.Sleep(10 * time.Millisecond)

	ok, err = RobotsAllows(ctxB, d, host, "/new")
	if err != nil || ok {
		t.Fatalf("after detached flight finished: RobotsAllows(/new) = %v, %v; want false, nil", ok, err)
	}
	ok, err = RobotsAllows(ctxB, d, host, "/old")
	if err != nil || !ok {
		t.Fatalf("after detached flight finished: RobotsAllows(/old) = %v, %v; want true, nil", ok, err)
	}
	if len(d.requests()) != 2 {
		t.Fatalf("requests = %d, want 2 (cached host must not be fetched again)", len(d.requests()))
	}
}
