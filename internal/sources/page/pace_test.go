package page

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// span is one inner run, start to end.
type span struct {
	url        string
	start, end time.Time
}

// timingBrowser records when each load starts and ends, fails on two
// overlapping loads from one host, counts Resets, and delegates to next (or
// answers a stub page).
type timingBrowser struct {
	next    Browser
	hold    time.Duration // how long each run takes
	block   chan struct{} // if set, each run waits for a receive from it
	entered chan struct{} // if set (buffered), signalled as each run starts
	err     error         // if set, returned by every run

	mu       sync.Mutex
	spans    []span
	inflight map[string]int
	overlap  bool
	resets   int
}

func (r *timingBrowser) Reset() error {
	r.mu.Lock()
	r.resets++
	r.mu.Unlock()
	if r.next != nil {
		return r.next.Reset()
	}
	return nil
}

func (r *timingBrowser) Load(ctx context.Context, u string) ([]byte, error) {
	host, _ := targetHost(u)
	r.mu.Lock()
	if r.inflight == nil {
		r.inflight = map[string]int{}
	}
	r.inflight[host]++
	if r.inflight[host] > 1 {
		r.overlap = true
	}
	r.mu.Unlock()
	start := time.Now()
	if r.entered != nil {
		select {
		case r.entered <- struct{}{}:
		default:
		}
	}

	if r.hold > 0 {
		time.Sleep(r.hold)
	}
	err := r.err
	if r.block != nil {
		select {
		case <-r.block:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	var out []byte
	if err == nil {
		if r.next != nil {
			out, err = r.next.Load(ctx, u)
		} else {
			out = []byte("<html></html>")
		}
	}

	end := time.Now()
	r.mu.Lock()
	r.inflight[host]--
	r.spans = append(r.spans, span{url: u, start: start, end: end})
	r.mu.Unlock()
	return out, err
}

func (r *timingBrowser) recorded() ([]span, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.spans), r.overlap
}

// checkGaps fails unless, in start order, each run started at least interval
// after the previous one ended.
func checkGaps(t *testing.T, spans []span, interval time.Duration) {
	t.Helper()
	slices.SortFunc(spans, func(a, b span) int { return a.start.Compare(b.start) })
	for i := 1; i < len(spans); i++ {
		if gap := spans[i].start.Sub(spans[i-1].end); gap < interval {
			t.Errorf("run %d started %s after run %d ended, want at least %s", i, gap, i-1, interval)
		}
	}
}

// mustPaced paces by interval alone: every host's robots.txt is missing.
func mustPaced(t *testing.T, next Browser, interval time.Duration) *Paced {
	t.Helper()
	return mustRobotsPaced(t, next, robotsReply(404, ""), interval)
}

// A load the wrapper cannot attribute to a host is refused, never made
// unpaced.
func TestPacedRefusesUntargetedURLs(t *testing.T) {
	inner := &timingBrowser{}
	p := mustPaced(t, inner, time.Second)
	for _, u := range []string{"", "--dump", "http://careers.example.com/x",
		"https://", "careers.example.com/jobs", "%zz", "file:///etc/passwd"} {
		if _, err := p.Load(context.Background(), u); err == nil {
			t.Errorf("url %q loaded", u)
		}
	}
	if spans, _ := inner.recorded(); len(spans) != 0 {
		t.Fatalf("inner runner called %d times", len(spans))
	}
}

// Runs to one host, however its name is spelled, are spaced from the previous
// run's end.
func TestPacedSpacesOneHost(t *testing.T) {
	const interval = 80 * time.Millisecond
	inner := &timingBrowser{hold: 20 * time.Millisecond}
	p := mustPaced(t, inner, interval)
	for _, u := range []string{"https://careers.example.com/a", "https://CAREERS.example.com/b", "https://careers.example.com:443/c"} {
		if _, err := p.Load(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	spans, _ := inner.recorded()
	if len(spans) != 3 {
		t.Fatalf("%d runs", len(spans))
	}
	checkGaps(t, spans, interval)
}

// Concurrent callers for one host run one at a time, each after the previous
// one's rest.
func TestPacedSameHostConcurrently(t *testing.T) {
	const interval = 40 * time.Millisecond
	inner := &timingBrowser{hold: 10 * time.Millisecond}
	p := mustPaced(t, inner, interval)
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for i := range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := p.Load(context.Background(), "https://careers.example.com/"+strings.Repeat("x", i+1))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	spans, overlap := inner.recorded()
	if overlap {
		t.Fatal("two runs to one host overlapped")
	}
	if len(spans) != 5 {
		t.Fatalf("%d runs", len(spans))
	}
	checkGaps(t, spans, interval)
}

// A host resting holds up no other host.
func TestPacedHostsDoNotWaitOnEachOther(t *testing.T) {
	const interval = 400 * time.Millisecond
	inner := &timingBrowser{}
	p := mustPaced(t, inner, interval)
	begin := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for _, u := range []string{"https://a.example.com/", "https://b.example.com/", "https://c.example.org/"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := p.Load(context.Background(), u)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	// Each host rests once, after its robots.txt read; one after another
	// would be at least 3*interval.
	if took := time.Since(begin); took >= 2*interval {
		t.Fatalf("three hosts took %s; they waited on each other", took)
	}

	// a.example.com itself is still resting: a second run must wait.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := p.Load(ctx, "https://a.example.com/again"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second run to a resting host: %v", err)
	}
	if spans, _ := inner.recorded(); len(spans) != 3 {
		t.Fatalf("%d runs, want 3: the resting host ran", len(spans))
	}
}

// Cancelling a caller during the rest returns at once, starts no run, and
// does not hold up the caller queued behind it.
func TestPacedCancelMidWait(t *testing.T) {
	const interval = 300 * time.Millisecond
	inner := &timingBrowser{}
	p := mustPaced(t, inner, interval)
	if _, err := p.Load(context.Background(), "https://careers.example.com/1"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := p.Load(ctx, "https://careers.example.com/cancelled")
		first <- err
	}()
	time.Sleep(30 * time.Millisecond) // let it take the host's token and start resting
	second := make(chan error, 1)
	go func() {
		_, err := p.Load(context.Background(), "https://careers.example.com/2")
		second <- err
	}()
	time.Sleep(30 * time.Millisecond)

	cancelled := time.Now()
	cancel()
	select {
	case err := <-first:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled caller: %v", err)
		}
		if d := time.Since(cancelled); d > time.Second {
			t.Fatalf("cancelled caller returned after %s", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled caller did not return")
	}
	select {
	case err := <-second:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("caller behind a cancelled one never ran")
	}
	spans, _ := inner.recorded()
	for _, s := range spans {
		if strings.HasSuffix(s.url, "/cancelled") {
			t.Fatal("the cancelled caller started a run")
		}
	}
	if len(spans) != 2 {
		t.Fatalf("%d runs, want 2", len(spans))
	}
	checkGaps(t, spans, interval)
}

// Cancelling a caller queued behind a run in flight returns without waiting
// for that run.
func TestPacedCancelWhileHostBusy(t *testing.T) {
	inner := &timingBrowser{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	p := mustPaced(t, inner, 10*time.Millisecond)
	done := make(chan error, 1)
	go func() {
		_, err := p.Load(context.Background(), "https://careers.example.com/slow")
		done <- err
	}()
	<-inner.entered // the slow run holds the host

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := p.Load(ctx, "https://careers.example.com/queued"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued caller: %v", err)
	}
	close(inner.block)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	spans, overlap := inner.recorded()
	if overlap || len(spans) != 1 {
		t.Fatalf("%d runs, want 1 (overlap %v): the queued caller ran", len(spans), overlap)
	}
}

// A failed run still counts as a visit: the host rests after it, and the
// error comes back unchanged.
func TestPacedFailedRunStillRests(t *testing.T) {
	const interval = 60 * time.Millisecond
	boom := errors.New("boom")
	inner := &timingBrowser{err: boom}
	p := mustPaced(t, inner, interval)
	for range 2 {
		if _, err := p.Load(context.Background(), "https://careers.example.com/x"); !errors.Is(err, boom) {
			t.Fatalf("got %v, want the inner error", err)
		}
	}
	spans, _ := inner.recorded()
	checkGaps(t, spans, interval)
}

// Hosts whose rest is over and that nobody is using are forgotten, so the
// schedule does not grow with every host ever fetched.
func TestPacedForgetsIdleHosts(t *testing.T) {
	inner := &timingBrowser{}
	p := mustPaced(t, inner, 50*time.Millisecond)
	t0 := time.Now()
	p.now = func() time.Time { return t0 } // every host stays within its rest
	for _, u := range []string{"https://a.example.com/", "https://b.example.com/", "https://c.example.com/"} {
		if _, err := p.Load(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	p.mu.Lock()
	n := len(p.hosts)
	p.now = func() time.Time { return time.Now().Add(2 * time.Second) }
	p.mu.Unlock()
	if n != 3 {
		t.Fatalf("%d hosts tracked during their rest, want 3", n)
	}
	if _, err := p.Load(context.Background(), "https://d.example.com/"); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.hosts) != 1 || p.hosts["d.example.com"] == nil {
		t.Fatalf("hosts after their rest: %v", p.hosts)
	}
}

// Through the source: the listing page and each posting page on one host are
// spaced by the interval, and the board's end resets the browser through
// Paced.
func TestListThroughPacedBrowser(t *testing.T) {
	const interval = 50 * time.Millisecond
	pages := &fakeBrowser{pages: map[string]string{
		listURL:                                  listing("/jobs/eng-1", "/jobs/ops-2"),
		"https://careers.example.com/jobs/eng-1": ldPage("Eng", `{"@type":"JobPosting","title":"Eng"}`),
		"https://careers.example.com/jobs/ops-2": ldPage("Ops", `{"@type":"JobPosting","title":"Ops"}`),
	}}
	inner := &timingBrowser{next: pages}
	got, err := newSrc(mustPaced(t, inner, interval)).List(context.Background(), board())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%d postings", len(got))
	}
	spans, overlap := inner.recorded()
	if overlap || len(spans) != 3 {
		t.Fatalf("%d runs, overlap %v", len(spans), overlap)
	}
	checkGaps(t, spans, interval)
	if inner.resets != 1 || pages.resetCount() != 1 {
		t.Errorf("resets: Paced's inner %d, browser %d; want 1 each", inner.resets, pages.resetCount())
	}
}

// Reset reaches the wrapped browser and keeps the run's schedule: a host
// still resting after a Reset still waits.
func TestPacedResetKeepsTheSchedule(t *testing.T) {
	const interval = 300 * time.Millisecond
	boom := errors.New("cannot end it")
	inner := &timingBrowser{next: &fakeBrowser{pages: map[string]string{"https://careers.example.com/a": "<p>x</p>"}, resetErr: boom}}
	p := mustPaced(t, inner, interval)
	if _, err := p.Load(context.Background(), "https://careers.example.com/a"); err != nil {
		t.Fatal(err)
	}
	if err := p.Reset(); !errors.Is(err, boom) {
		t.Fatalf("Reset: %v, want the browser's error", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := p.Load(ctx, "https://careers.example.com/a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("load right after a Reset: %v; the host's rest must survive the Reset", err)
	}
}

func TestPacedRespectsHostThrottleBlockedCoolingAndProbe(t *testing.T) {
	t.Run("cached interval refuses blocked host without navigating", func(t *testing.T) {
		t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))

		inner := &timingBrowser{}
		p := mustPaced(t, inner, 0)
		now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
		ctx := srcutil.WithHostThrottle(srcutil.WithRetryBudget(context.Background(), srcutil.BoardRetryBudget), th)

		// First load caches p.intervals["careers.example.com"].
		if _, err := p.Load(ctx, "https://careers.example.com/1"); err != nil {
			t.Fatalf("first Load: %v", err)
		}

		// Block the host in HostThrottle via a 429 with long Retry-After.
		api429 := &robotsDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Retry-After": {"7200"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		}}
		var v struct{}
		_ = srcutil.GetJSON(ctx, api429, "https://careers.example.com/api", &v)

		// Subsequent Load and LoadPage must fail with *srcutil.RateLimitedError and not navigate.
		var rl *srcutil.RateLimitedError
		if _, err := p.Load(ctx, "https://careers.example.com/2"); !errors.Is(err, srcutil.ErrRateLimited) || !errors.As(err, &rl) {
			t.Fatalf("Load on blocked host: got %v, want *srcutil.RateLimitedError", err)
		}
		if _, err := p.LoadPage(ctx, "https://careers.example.com/3", LoadOptions{}); !errors.Is(err, srcutil.ErrRateLimited) || !errors.As(err, &rl) {
			t.Fatalf("LoadPage on blocked host: got %v, want *srcutil.RateLimitedError", err)
		}
		if spans, _ := inner.recorded(); len(spans) != 1 {
			t.Fatalf("browser navigated %d times, want 1 (blocked host must not navigate)", len(spans))
		}
	})

	t.Run("cached interval waits out in-run cooling", func(t *testing.T) {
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

		inner := &timingBrowser{}
		p := mustPaced(t, inner, 0)
		th := srcutil.NewHostThrottle(nil, clock)
		run := srcutil.WithHostThrottle(srcutil.WithRunRetryBudget(context.Background(), srcutil.RunRetryBudget), th)

		// Populate p.intervals.
		if _, err := p.Load(srcutil.WithRetryBudget(run, srcutil.BoardRetryBudget), "https://cool.example.com/1"); err != nil {
			t.Fatalf("first Load: %v", err)
		}

		// Put host into in-run cooling.
		api429 := robotsReply(http.StatusTooManyRequests, "")
		var v struct{}
		_ = srcutil.GetJSON(srcutil.WithRetryBudget(run, srcutil.BoardRetryBudget), api429, "https://cool.example.com/api", &v)

		// Tight budget refuses without navigating.
		var rl *srcutil.RateLimitedError
		if _, err := p.Load(srcutil.WithRetryBudget(run, time.Second), "https://cool.example.com/2"); !errors.Is(err, srcutil.ErrRateLimited) || !errors.As(err, &rl) {
			t.Fatalf("tight budget Load: got %v, want *srcutil.RateLimitedError", err)
		}
		if spans, _ := inner.recorded(); len(spans) != 1 {
			t.Fatalf("browser navigated %d times on refused cooling host, want 1", len(spans))
		}

		// Sufficient budget waits out cooling and then navigates.
		mu.Lock()
		before := len(waits)
		mu.Unlock()
		if _, err := p.Load(srcutil.WithRetryBudget(run, srcutil.BoardRetryBudget), "https://cool.example.com/3"); err != nil {
			t.Fatalf("Load after cooling wait: %v", err)
		}
		mu.Lock()
		after := len(waits)
		mu.Unlock()
		if after <= before {
			t.Errorf("expected Paced.Load to wait out in-run cooling (waits before=%d after=%d)", before, after)
		}
		if spans, _ := inner.recorded(); len(spans) != 2 {
			t.Fatalf("browser navigated %d times, want 2", len(spans))
		}
	})

	t.Run("cached interval waits for active probe before navigating", func(t *testing.T) {
		t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))

		for _, tc := range []struct {
			name        string
			probeStatus int
			wantRL      bool
			wantNavs    int
		}{
			{name: "probe_429_aborts_navigation", probeStatus: http.StatusTooManyRequests, wantRL: true, wantNavs: 1},
			{name: "probe_200_allows_navigation", probeStatus: http.StatusOK, wantRL: false, wantNavs: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				inner := &timingBrowser{}
				p := mustPaced(t, inner, 0)
				// Seed p.intervals without throttle.
				if _, err := p.Load(context.Background(), "https://probe.example.com/1"); err != nil {
					t.Fatalf("seed Load: %v", err)
				}

				now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
				th := srcutil.NewHostThrottle(map[string]srcutil.HostCooldown{
					"probe.example.com": {Runs: 1, Last: now.Add(-time.Hour)},
				}, func() time.Time { return now })
				ctx := srcutil.WithHostThrottle(context.Background(), th)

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

				loadDone := make(chan error, 1)
				go func() {
					_, err := p.Load(ctx, "https://probe.example.com/2")
					loadDone <- err
				}()

				// Must not navigate while probe is in flight.
				select {
				case err := <-loadDone:
					t.Fatalf("Paced.Load returned %v while probe was active", err)
				case <-time.After(30 * time.Millisecond):
				}
				if spans, _ := inner.recorded(); len(spans) != 1 {
					t.Fatalf("browser navigated during active probe (%d spans)", len(spans))
				}

				close(releaseProbe)
				<-probeDone

				select {
				case err := <-loadDone:
					if tc.wantRL {
						var rl *srcutil.RateLimitedError
						if !errors.Is(err, srcutil.ErrRateLimited) || !errors.As(err, &rl) {
							t.Fatalf("after 429 probe: got %v, want *srcutil.RateLimitedError", err)
						}
					} else if err != nil {
						t.Fatalf("after 200 probe: got %v, want nil", err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("Paced.Load did not wake after probe settled")
				}
				if spans, _ := inner.recorded(); len(spans) != tc.wantNavs {
					t.Fatalf("browser navigated %d times, want %d", len(spans), tc.wantNavs)
				}
			})
		}
	})
}

// Even when Paced already cached a host's interval, a blocked host in
// HostThrottle stops Load and LoadPage without invoking the browser or
// recording a visit.
func TestPacedCachedIntervalHonorsHostThrottleBlock(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
	inner := &timingBrowser{}
	p := mustPaced(t, inner, 100*time.Millisecond)
	cur := now
	p.now = func() time.Time { return cur }

	ctx := srcutil.WithHostThrottle(context.Background(), th)
	// First load populates p.intervals["careers.example.com"].
	cur = cur.Add(time.Second)
	if _, err := p.Load(ctx, "https://careers.example.com/1"); err != nil {
		t.Fatalf("first Load: %v", err)
	}
	// Advance past the host's rest interval so the next load won't block in rest().
	cur = cur.Add(time.Second)

	// Block the host in HostThrottle via a 429 with a long Retry-After.
	rlDoer := &robotsDoer{handle: func(_ context.Context, req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Retry-After": {"600"}},
			Body:       io.NopCloser(strings.NewReader("rate limited")),
			Request:    req,
		}, nil
	}}
	if _, err := srcutil.GetExchange(srcutil.WithRetryBudget(ctx, 0), rlDoer, "https://careers.example.com/api", nil, "", 1024, nil); !errors.Is(err, srcutil.ErrRateLimited) {
		t.Fatalf("seed 429: got %v, want srcutil.ErrRateLimited", err)
	}

	p.mu.Lock()
	freeBefore := p.hosts["careers.example.com"].free
	p.mu.Unlock()

	if _, err := p.Load(ctx, "https://careers.example.com/2"); !errors.Is(err, srcutil.ErrRateLimited) {
		t.Fatalf("Load on blocked host: got %v, want srcutil.ErrRateLimited", err)
	}
	if _, err := p.LoadPage(ctx, "https://careers.example.com/3", LoadOptions{}); !errors.Is(err, srcutil.ErrRateLimited) {
		t.Fatalf("LoadPage on blocked host: got %v, want srcutil.ErrRateLimited", err)
	}

	if spans, _ := inner.recorded(); len(spans) != 1 {
		t.Fatalf("inner runs = %d, want 1 (blocked loads must not run)", len(spans))
	}
	p.mu.Lock()
	freeAfter := p.hosts["careers.example.com"].free
	p.mu.Unlock()
	if !freeAfter.Equal(freeBefore) {
		t.Fatalf("slot.free changed from %v to %v; blocked load must not call visited", freeBefore, freeAfter)
	}
}

type funcBrowser struct {
	load func(ctx context.Context, u string) ([]byte, error)
}

func (f *funcBrowser) Load(ctx context.Context, u string) ([]byte, error) { return f.load(ctx, u) }
func (f *funcBrowser) Reset() error                                       { return nil }

func live429Err(host, path string) error {
	return &srcutil.RateLimitedError{
		Host:     host,
		Method:   http.MethodGet,
		Path:     path,
		Attempts: 1,
		Why:      "lightpanda reported HTTP 429",
		Status:   &egress.StatusError{Code: http.StatusTooManyRequests, Method: http.MethodGet, Host: host},
	}
}

func TestPacedReportsOutcomesToHostThrottle(t *testing.T) {
	t.Run("browser 429 persists cooldown and triggers in-run cooling", func(t *testing.T) {
		t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))

		now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(nil, func() time.Time { return now })
		ctx := srcutil.WithHostThrottle(context.Background(), th)

		var calls int
		inner := &funcBrowser{load: func(_ context.Context, _ string) ([]byte, error) {
			calls++
			return nil, live429Err("careers.example.com", "/jobs/1")
		}}
		p := mustPaced(t, inner, 0)

		if _, err := p.Load(srcutil.WithRetryBudget(ctx, srcutil.BoardRetryBudget), "https://careers.example.com/jobs/1"); !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("first Load = %v, want ErrRateLimited", err)
		}
		cds := th.Cooldowns()
		cd, ok := cds["careers.example.com"]
		if !ok || cd.Runs != 1 || !cd.Last.Equal(now) {
			t.Fatalf("Cooldowns = %+v, want careers.example.com Runs=1 Last=%v", cds, now)
		}

		// A tight budget cannot wait out the in-run cooldown and must refuse without navigating.
		if _, err := p.Load(srcutil.WithRetryBudget(ctx, time.Second), "https://careers.example.com/jobs/2"); !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("cooling Load with tight budget = %v, want ErrRateLimited", err)
		}
		if calls != 1 {
			t.Fatalf("browser navigated %d times, want 1", calls)
		}
	})

	t.Run("loaded cooldown browser 429 probe blocks host and persists incremented runs", func(t *testing.T) {
		t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))

		now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(map[string]srcutil.HostCooldown{
			"careers.example.com": {Runs: 1, Last: now.Add(-time.Hour)},
		}, func() time.Time { return now })
		ctx := srcutil.WithHostThrottle(context.Background(), th)

		probeEntered := make(chan struct{})
		releaseProbe := make(chan struct{})
		var calls int
		inner := &funcBrowser{load: func(_ context.Context, _ string) ([]byte, error) {
			calls++
			close(probeEntered)
			<-releaseProbe
			return nil, live429Err("careers.example.com", "/jobs/1")
		}}
		// Use a 200 robots.txt to verify fetchX's inconclusive /robots.txt leaves the probe for the navigation.
		p := mustRobotsPaced(t, inner, robotsReply(http.StatusOK, "User-agent: *\n"), 0)

		probeDone := make(chan error, 1)
		go func() {
			_, err := p.Load(ctx, "https://careers.example.com/jobs/1")
			probeDone <- err
		}()
		<-probeEntered

		// A concurrent caller waiting via AdmitHost must block while the browser probe is in flight.
		waiterDone := make(chan error, 1)
		go func() {
			waiterDone <- srcutil.AdmitHost(ctx, "careers.example.com", http.MethodGet, "https://careers.example.com/jobs/2")
		}()
		select {
		case err := <-waiterDone:
			t.Fatalf("AdmitHost returned %v while browser probe was active", err)
		case <-time.After(30 * time.Millisecond):
		}

		close(releaseProbe)
		if err := <-probeDone; !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("probe Load = %v, want ErrRateLimited", err)
		}
		select {
		case err := <-waiterDone:
			if !errors.Is(err, srcutil.ErrRateLimited) {
				t.Fatalf("waiter after 429 probe = %v, want ErrRateLimited", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("waiter did not wake after 429 probe settled")
		}

		// Subsequent browser loads are refused immediately without navigating.
		if _, err := p.LoadPage(ctx, "https://careers.example.com/jobs/3", LoadOptions{}); !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("LoadPage after blocked probe = %v, want ErrRateLimited", err)
		}
		if calls != 1 {
			t.Fatalf("browser navigated %d times, want 1", calls)
		}
		cds := th.Cooldowns()
		if cd := cds["careers.example.com"]; cd.Runs != 2 || !cd.Last.Equal(now) {
			t.Fatalf("Cooldowns = %+v, want careers.example.com Runs=2 Last=%v", cds, now)
		}
	})

	t.Run("loaded cooldown browser 200 probe recovers and clears cooldown", func(t *testing.T) {
		t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))

		now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(map[string]srcutil.HostCooldown{
			"careers.example.com": {Runs: 2, Last: now.Add(-time.Hour)},
		}, func() time.Time { return now })
		ctx := srcutil.WithHostThrottle(context.Background(), th)

		inner := &timingBrowser{}
		p := mustRobotsPaced(t, inner, robotsReply(http.StatusOK, "User-agent: *\n"), 0)

		if _, err := p.Load(ctx, "https://careers.example.com/jobs/1"); err != nil {
			t.Fatalf("probe Load = %v, want nil", err)
		}
		if cds := th.Cooldowns(); len(cds) != 0 {
			t.Fatalf("Cooldowns after 200 probe = %+v, want empty", cds)
		}
		if _, err := p.Load(ctx, "https://careers.example.com/jobs/2"); err != nil {
			t.Fatalf("second Load after recovery = %v, want nil", err)
		}
		if spans, _ := inner.recorded(); len(spans) != 2 {
			t.Fatalf("browser navigated %d times, want 2", len(spans))
		}
	})

	t.Run("non-429 error and panic settle active probe as inconclusive without deadlocking", func(t *testing.T) {
		t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))

		now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		th := srcutil.NewHostThrottle(map[string]srcutil.HostCooldown{
			"careers.example.com": {Runs: 1, Last: now.Add(-time.Hour)},
		}, func() time.Time { return now })
		ctx := srcutil.WithHostThrottle(context.Background(), th)

		var calls int
		inner := &funcBrowser{load: func(_ context.Context, _ string) ([]byte, error) {
			calls++
			switch calls {
			case 1:
				return nil, ErrEmptyDocument
			case 2:
				panic("simulated browser panic")
			default:
				return []byte("<html>ok</html>"), nil
			}
		}}
		p := mustPaced(t, inner, 0)

		// First attempt returns non-429 error: probe settles inconclusive, cooldown stays at Runs=1.
		if _, err := p.Load(ctx, "https://careers.example.com/jobs/1"); !errors.Is(err, ErrEmptyDocument) {
			t.Fatalf("first Load = %v, want ErrEmptyDocument", err)
		}
		if cd := th.Cooldowns()["careers.example.com"]; cd.Runs != 1 {
			t.Fatalf("Cooldowns after non-429 error = %+v, want Runs=1", th.Cooldowns())
		}

		// Second attempt panics: deferred finish settles probe inconclusive (not answered!), no deadlock.
		var panicked bool
		func() {
			defer func() {
				if recover() != nil {
					panicked = true
				}
			}()
			_, _ = p.Load(ctx, "https://careers.example.com/jobs/2")
		}()
		if !panicked {
			t.Fatal("expected panic from browser")
		}
		if cd := th.Cooldowns()["careers.example.com"]; cd.Runs != 1 {
			t.Fatalf("Cooldowns after panic = %+v, want Runs=1 (panic must not clear cooldown)", th.Cooldowns())
		}

		// Waiting caller must not deadlock and third attempt (200) clears the cooldown.
		done := make(chan error, 1)
		go func() {
			_, err := p.Load(ctx, "https://careers.example.com/jobs/3")
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("third Load = %v, want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("third Load deadlocked after inconclusive/panic probes")
		}
		if cds := th.Cooldowns(); len(cds) != 0 {
			t.Fatalf("Cooldowns after 200 recovery = %+v, want empty", cds)
		}
	})
}
