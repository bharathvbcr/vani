package srcutil

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

var t0 = time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeHosts answers every request through h(host, n), n being how many requests
// that host has had including this one, and counts them per host.
type fakeHosts struct {
	*srctest.Doer
	mu sync.Mutex
	n  map[string]int
}

func newFakeHosts(h func(host string, n int) srctest.Reply) *fakeHosts {
	f := &fakeHosts{n: map[string]int{}}
	f.Doer = srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		u, _ := url.Parse(r.URL)
		f.mu.Lock()
		f.n[u.Hostname()]++
		n := f.n[u.Hostname()]
		f.mu.Unlock()
		return h(u.Hostname(), n), true
	})
	return f
}

func (f *fakeHosts) count(host string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n[host]
}

var (
	always429 = func(string, int) srctest.Reply { return srctest.Reply{Status: 429} }
	ok200     = srctest.Reply{Status: 200, Body: []byte(`{"A":1}`)}
)

func hostURL(host string) string { return "https://" + host + "/x" }

func getFrom(ctx context.Context, f *fakeHosts, host string) error {
	var v struct{ A int }
	return GetJSON(ctx, f, hostURL(host), &v)
}

// boardCtx is a board's context: its own retry budget under the run's.
func boardCtx(run context.Context) context.Context { return WithRetryBudget(run, BoardRetryBudget) }

func wantWhy(t *testing.T, err error, sub string) *RateLimitedError {
	t.Helper()
	var rl *RateLimitedError
	if !errors.Is(err, ErrRateLimited) || !errors.As(err, &rl) || !strings.Contains(rl.Why, sub) {
		t.Fatalf("err = %v, want rate limited with %q", err, sub)
	}
	return rl
}

// Gap 1. Many boards on different hosts all throttle: the run as a whole waits
// at most RunRetryBudget, and the boards after that give up without sleeping.
func TestRunRetryBudgetCapsWaitingAcrossBoards(t *testing.T) {
	waits := noWait(t)
	noJitter(t)
	f := newFakeHosts(always429)
	run := WithRunRetryBudget(context.Background(), RunRetryBudget)
	const boards = 40 // each would wait 2+4+8+16 s on its own: 40 x 30 s is 20 min
	var spent, failFast int
	for i := 0; i < boards; i++ {
		before := len(*waits)
		err := getFrom(boardCtx(run), f, fmt.Sprintf("h%d.test", i))
		rl := wantWhy(t, err, "")
		if strings.Contains(rl.Why, "the run's retry budget is spent") {
			failFast++
			if len(*waits) != before {
				t.Errorf("board %d slept after the run's budget was spent", i)
			}
		}
		spent = 0
		for _, w := range *waits {
			spent += int(w)
		}
	}
	if time.Duration(spent) > RunRetryBudget {
		t.Errorf("run waited %v, over its %v budget", time.Duration(spent), RunRetryBudget)
	}
	if failFast == 0 {
		t.Errorf("no board was refused for the run's budget; waits %v", *waits)
	}
	if left, ok := RunRetryBudgetLeft(run); !ok || left < 0 || left > 30*time.Second {
		t.Errorf("run budget left %v (%v), want it nearly all spent", left, ok)
	}
}

// A 503 refused for the run's budget is the plain status, as before: only a 429
// is "rate limited".
func TestRunRetryBudgetRefusesA503AsUnavailable(t *testing.T) {
	waits := noWait(t)
	f := newFakeHosts(func(string, int) srctest.Reply { return srctest.Reply{Status: 503} })
	run := WithRunRetryBudget(context.Background(), 0)
	err := getFrom(boardCtx(run), f, "a.test")
	if err == nil || errors.Is(err, ErrRateLimited) || !strings.Contains(err.Error(), "the run's retry budget is spent") || len(*waits) != 0 || f.count("a.test") != 1 {
		t.Fatalf("err %v waits %v requests %d", err, *waits, f.count("a.test"))
	}
}

// A wait is charged to the board and the run together or to neither: a board
// that cannot cover it does not draw down the run.
func TestRetryBudgetsChargeAllLevelsOrNone(t *testing.T) {
	run := WithRunRetryBudget(context.Background(), time.Minute)
	board := WithRetryBudget(run, 5*time.Second)
	if ok, _ := spend(board, 3*time.Second); !ok {
		t.Fatal("3s refused")
	}
	if ok, by := spend(board, 3*time.Second); ok || by != "board" {
		t.Fatalf("second 3s: ok %v by %q, want refused by the board", ok, by)
	}
	if left, _ := RunRetryBudgetLeft(run); left != 57*time.Second {
		t.Errorf("run left %v, want 57s: the refused wait was charged", left)
	}
	if left, _ := RetryBudgetLeft(board); left != 2*time.Second {
		t.Errorf("board left %v, want 2s", left)
	}
	tight := WithRunRetryBudget(context.Background(), time.Second)
	if ok, by := spend(WithRetryBudget(tight, time.Hour), 2*time.Second); ok || by != "run" {
		t.Errorf("ok %v by %q, want refused by the run", ok, by)
	}
	if _, ok := RunRetryBudgetLeft(context.Background()); ok {
		t.Error("a context with no run budget reported one")
	}
}

// Boards spending at once cannot overdraw the run: every grant is paid for.
func TestRunRetryBudgetConcurrentSpend(t *testing.T) {
	run := WithRunRetryBudget(context.Background(), time.Second)
	var wg sync.WaitGroup
	var mu sync.Mutex
	granted := 0
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := spend(WithRetryBudget(run, time.Minute), 100*time.Millisecond); ok {
				mu.Lock()
				granted++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if left, _ := RunRetryBudgetLeft(run); granted != 10 || left != 0 {
		t.Errorf("granted %d, left %v; want 10 grants of 100ms from 1s and nothing left", granted, left)
	}
}

// Gap 2a. A host that ended rate limited cools, and the next boards probe it
// once each, without retries, after a longer wait each time; a host that
// answers 429 to maxInRunProbeFailures probes is blocked for the rest of the
// run (this was: one probe, then blocked at once, which left every later board
// on a shared host unread because of one 429).
func TestHostThrottleSecondBoardProbesOnceThenBlocks(t *testing.T) {
	waits := noWait(t)
	noJitter(t)
	f := newFakeHosts(always429)
	th := NewHostThrottle(nil, nil)
	run := WithHostThrottle(WithRunRetryBudget(context.Background(), RunRetryBudget), th)

	// The board's budget pays for one longer wait after the five short attempts,
	// so the host is remembered limited only once that try has also failed.
	wantWhy(t, getFrom(boardCtx(run), f, "ms.test"), "gave up after 6 attempts")
	if f.count("ms.test") != 6 || len(*waits) != 5 || (*waits)[4] != maxRetryWait {
		t.Fatalf("first board: %d requests, waits %v", f.count("ms.test"), *waits)
	}
	spentBefore := len(*waits)

	// The probes of boards two to four wait the host's cooldown out first (the
	// waits are what the stub records; the real clock barely moves, so each is
	// the cooldown less a hair).
	for i, wantWait := range []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second} {
		wantWhy(t, getFrom(boardCtx(run), f, "ms.test"), "host rate limited earlier this run; probed once")
		got := *waits
		if f.count("ms.test") != 7+i || len(got) != spentBefore+i+1 || got[len(got)-1] > wantWait || got[len(got)-1] < wantWait-time.Second {
			t.Fatalf("board %d: %d requests in all, waits %v; want one probe after about %v", i+2, f.count("ms.test"), got, wantWait)
		}
	}
	spentBefore = len(*waits)
	rl := wantWhy(t, getFrom(boardCtx(run), f, "ms.test"), "host rate limited earlier this run; probed once")
	if f.count("ms.test") != 9 || len(*waits) != spentBefore || !rl.noRequest {
		t.Errorf("board five: %d requests in all, waits %v; want none sent and no waiting", f.count("ms.test"), *waits)
	}
	// Other hosts are unaffected.
	if err := getFrom(boardCtx(run), newFakeHosts(func(string, int) srctest.Reply { return ok200 }), "other.test"); err != nil {
		t.Errorf("other host: %v", err)
	}
	if c := th.Cooldowns()["ms.test"]; c.Runs != 1 {
		t.Errorf("cooldowns %+v, want one run for ms.test", th.Cooldowns())
	}
}

// The probe's 200 reopens the host: the board after it retries as usual, and
// the host leaves the cooldowns.
func TestHostThrottleRecoveryClearsAndRestoresRetries(t *testing.T) {
	waits := noWait(t)
	noJitter(t)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n <= 5 || n == 7 { // down for the first board, a 429 then 200 for the third
			return srctest.Reply{Status: 429}
		}
		return ok200
	})
	th := NewHostThrottle(nil, nil)
	run := WithHostThrottle(context.Background(), th)
	wantWhy(t, getFrom(run, f, "ms.test"), "")
	if err := getFrom(run, f, "ms.test"); err != nil { // request 6: the probe, answered
		t.Fatalf("probe: %v", err)
	}
	if len(th.Cooldowns()) != 0 {
		t.Errorf("cooldowns after recovery: %+v", th.Cooldowns())
	}
	before := len(*waits)
	if err := getFrom(run, f, "ms.test"); err != nil { // request 7 is 429: retried, then 8 is 200
		t.Fatalf("after recovery: %v", err)
	}
	if len(*waits) != before+1 || f.count("ms.test") != 8 {
		t.Errorf("a reopened host was not retried: waits %v, %d requests", *waits, f.count("ms.test"))
	}
}

// A cooldown from earlier runs: the first request is one probe with no retries;
// its 429 ends the host for the run, with the cooldown message, and the count
// goes up by one. Nothing waits.
func TestHostThrottleCooldownProbesOnceAcrossRuns(t *testing.T) {
	waits := noWait(t)
	clk := &fakeClock{t: t0}
	f := newFakeHosts(always429)
	th := NewHostThrottle(map[string]HostCooldown{"ms.test": {Runs: 2, Last: t0.Add(-24 * time.Hour)}}, clk.now)
	run := WithHostThrottle(context.Background(), th)

	wantWhy(t, getFrom(boardCtx(run), f, "ms.test"), "host in cooldown after 3 rate-limited runs; probed once")
	wantWhy(t, getFrom(boardCtx(run), f, "ms.test"), "host in cooldown after 3 rate-limited runs; probed once")
	if f.count("ms.test") != 1 || len(*waits) != 0 {
		t.Fatalf("%d requests, waits %v; want one probe and no waiting", f.count("ms.test"), *waits)
	}
	if c := th.Cooldowns()["ms.test"]; c.Runs != 3 || !c.Last.Equal(t0) {
		t.Errorf("cooldown %+v, want 3 runs at %v", c, t0)
	}
}

// A cooldown whose probe is answered is cleared; the next requests retry as usual.
func TestHostThrottleCooldownClearedBySuccess(t *testing.T) {
	waits := noWait(t)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n == 2 {
			return srctest.Reply{Status: 429}
		}
		return ok200
	})
	th := NewHostThrottle(map[string]HostCooldown{"ms.test": {Runs: 4, Last: t0.Add(-time.Hour * 24)}}, (&fakeClock{t: t0}).now)
	run := WithHostThrottle(context.Background(), th)
	if err := getFrom(run, f, "ms.test"); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if len(th.Cooldowns()) != 0 {
		t.Errorf("cooldown kept after a success: %+v", th.Cooldowns())
	}
	// Request 2 is a 429: a host that has answered is a bursty one, not a
	// blocked one, so it gets the usual retry (request 3 is a 200).
	if err := getFrom(run, f, "ms.test"); err != nil || len(*waits) != 1 {
		t.Errorf("after success: err %v waits %v, want one retry wait", err, *waits)
	}
}

// The backoff window: a host whose cooldown was just refreshed is left alone
// (no request), one whose window has passed is probed. The window grows with
// the count, is bounded, and the first rate-limited run earns none.
func TestHostThrottleBackoffWindow(t *testing.T) {
	noWait(t)
	for runs, want := range map[int]time.Duration{1: 0, 2: 15 * time.Minute, 3: 30 * time.Minute, 4: time.Hour, 5: 2 * time.Hour,
		6: 4 * time.Hour, 7: maxProbeGap, 8: maxProbeGap, 99: maxProbeGap} {
		if got := probeGap(runs); got != want {
			t.Errorf("probeGap(%d) = %v, want %v", runs, got, want)
		}
	}
	clk := &fakeClock{t: t0}
	f := newFakeHosts(always429)
	prior := map[string]HostCooldown{"ms.test": {Runs: 3, Last: t0.Add(-10 * time.Minute)}} // window 30m
	th := NewHostThrottle(prior, clk.now)
	run := WithHostThrottle(context.Background(), th)
	rl := wantWhy(t, getFrom(run, f, "ms.test"), "host in cooldown after 3 rate-limited runs; not probed until 2026-10-22 12:20 UTC")
	if f.count("ms.test") != 0 || !rl.noRequest {
		t.Errorf("a host inside its window was asked: %d requests", f.count("ms.test"))
	}
	// A skipped host learned nothing: its cooldown is exactly as it was.
	if got := th.Cooldowns()["ms.test"]; got != prior["ms.test"] {
		t.Errorf("cooldown changed without a request: %+v, was %+v", got, prior["ms.test"])
	}
	// Past the window it is probed.
	th = NewHostThrottle(prior, (&fakeClock{t: t0.Add(21 * time.Minute)}).now)
	wantWhy(t, getFrom(WithHostThrottle(context.Background(), th), f, "ms.test"), "probed once")
	if f.count("ms.test") != 1 {
		t.Errorf("past its window: %d requests, want one probe", f.count("ms.test"))
	}
}

// A cooldown stamped in the future (the clock was set back) cannot say how long
// ago it was: it is probed rather than waited out, however many runs it counts.
func TestHostThrottleFutureStampIsProbed(t *testing.T) {
	noWait(t)
	f := newFakeHosts(always429)
	th := NewHostThrottle(map[string]HostCooldown{"ms.test": {Runs: 9, Last: t0.Add(72 * time.Hour)}}, (&fakeClock{t: t0}).now)
	wantWhy(t, getFrom(WithHostThrottle(context.Background(), th), f, "ms.test"), "host in cooldown after 10 rate-limited runs; probed once")
	if f.count("ms.test") != 1 {
		t.Errorf("%d requests, want one probe", f.count("ms.test"))
	}
}

// A request that fails or is cancelled during the probe says nothing about the
// host: it stays a probe, and the next request is the one that is sent.
func TestHostThrottleInconclusiveProbeIsRetried(t *testing.T) {
	noWait(t)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n == 1 {
			return srctest.Reply{Status: 503}
		}
		return ok200
	})
	th := NewHostThrottle(map[string]HostCooldown{"ms.test": {Runs: 1, Last: t0.Add(-time.Hour)}}, (&fakeClock{t: t0}).now)
	run := WithHostThrottle(context.Background(), th)
	err := getFrom(run, f, "ms.test")
	if err == nil || errors.Is(err, ErrRateLimited) || f.count("ms.test") != 1 || !strings.Contains(err.Error(), "one attempt, no retries") {
		t.Fatalf("503 probe: err %v requests %d; want one attempt, a plain 503", err, f.count("ms.test"))
	}
	if err := getFrom(run, f, "ms.test"); err != nil {
		t.Errorf("next request after an inconclusive probe: %v", err)
	}
	if len(th.Cooldowns()) != 0 {
		t.Errorf("cooldowns %+v after the host answered", th.Cooldowns())
	}
}

// A request waiting for the probe ends with its own context, and the probe
// is not disturbed; cancelling the probe itself wakes the waiter, which then
// becomes the probe.
func TestHostThrottleCancellationWhileProbing(t *testing.T) {
	noWait(t)
	release := make(chan struct{})
	entered := make(chan struct{}, 4)
	var mu sync.Mutex
	calls := 0
	d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		entered <- struct{}{}
		if n == 1 {
			<-release
		}
		return ok200, true
	})
	prior := map[string]HostCooldown{"ms.test": {Runs: 1, Last: t0.Add(-time.Hour)}}
	th := NewHostThrottle(prior, (&fakeClock{t: t0}).now)
	run := WithHostThrottle(context.Background(), th)
	var v struct{ A int }

	probeDone := make(chan error, 1)
	go func() { probeDone <- GetJSON(run, d, hostURL("ms.test"), &v) }()
	<-entered // the probe is out

	waiterCtx, cancel := context.WithCancel(run)
	waiterDone := make(chan error, 1)
	go func() { waiterDone <- GetJSON(waiterCtx, d, hostURL("ms.test"), &v) }()
	cancel()
	if err := <-waiterDone; !errors.Is(err, context.Canceled) || errors.Is(err, ErrRateLimited) {
		t.Fatalf("waiter: %v, want the context's cancellation only", err)
	}
	mu.Lock()
	n := calls
	mu.Unlock()
	if n != 1 {
		t.Fatalf("%d requests while the probe was out, want 1", n)
	}
	close(release)
	if err := <-probeDone; err != nil {
		t.Fatalf("probe: %v", err)
	}
	if len(th.Cooldowns()) != 0 {
		t.Errorf("cooldowns %+v after the probe was answered", th.Cooldowns())
	}
}

func TestHostThrottleCancelledProbeWakesWaiter(t *testing.T) {
	noWait(t)
	probeCtx, cancelProbe := context.WithCancel(context.Background())
	entered := make(chan struct{}, 4)
	var mu sync.Mutex
	calls := 0
	d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		entered <- struct{}{}
		if n == 1 {
			<-probeCtx.Done()
			return srctest.Reply{}, false // the transport fails: the probe is cancelled
		}
		return ok200, true
	})
	th := NewHostThrottle(map[string]HostCooldown{"ms.test": {Runs: 1, Last: t0.Add(-time.Hour)}}, (&fakeClock{t: t0}).now)
	var v struct{ A int }
	probeDone := make(chan error, 1)
	go func() {
		probeDone <- GetJSON(WithHostThrottle(probeCtx, th), d, hostURL("ms.test"), &v)
	}()
	<-entered
	waiterDone := make(chan error, 1)
	go func() { waiterDone <- GetJSON(WithHostThrottle(context.Background(), th), d, hostURL("ms.test"), &v) }()
	cancelProbe()
	if err := <-probeDone; err == nil {
		t.Fatal("cancelled probe succeeded")
	}
	select {
	case err := <-waiterDone:
		if err != nil {
			t.Errorf("waiter after a cancelled probe: %v, want it sent and answered", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter was never woken by the cancelled probe")
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Errorf("%d requests, want the cancelled probe and the waiter's", calls)
	}
}

// Many requests at once on a throttled host send one probe in all.
func TestHostThrottleConcurrentRequestsShareOneProbe(t *testing.T) {
	noWait(t)
	f := newFakeHosts(always429)
	th := NewHostThrottle(map[string]HostCooldown{"ms.test": {Runs: 1, Last: t0.Add(-time.Hour)}}, (&fakeClock{t: t0}).now)
	run := WithHostThrottle(context.Background(), th)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := getFrom(run, f, "ms.test"); !errors.Is(err, ErrRateLimited) {
				t.Errorf("err = %v, want rate limited", err)
			}
		}()
	}
	wg.Wait()
	if f.count("ms.test") != 1 {
		t.Errorf("%d requests from 32 callers, want one probe", f.count("ms.test"))
	}
}

// A request already retrying when another request finds the host throttled
// stops retrying instead of spending its budget on a host known to be blocked.
func TestHostThrottleStopsRetriesOnceHostIsKnownLimited(t *testing.T) {
	waits := noWait(t)
	th := NewHostThrottle(nil, nil)
	run := WithHostThrottle(context.Background(), th)
	old := sleep
	t.Cleanup(func() { sleep = old })
	sleep = func(ctx context.Context, d time.Duration) error {
		*waits = append(*waits, d)
		th.limited("ms.test", false) // another request's retries ran out meanwhile
		return ctx.Err()
	}
	f := newFakeHosts(always429)
	wantWhy(t, getFrom(run, f, "ms.test"), "host rate limited earlier this run")
	if f.count("ms.test") != 2 || len(*waits) != 1 {
		t.Errorf("%d requests, waits %v; want to stop after the first wait", f.count("ms.test"), *waits)
	}
}

// More throttled hosts than the throttle tracks: the cooldowns stay bounded and
// the hosts beyond it keep the usual retries.
func TestHostThrottleManyHostsStayBounded(t *testing.T) {
	waits := noWait(t)
	f := newFakeHosts(always429)
	th := NewHostThrottle(nil, nil)
	run := WithHostThrottle(context.Background(), th)
	for i := 0; i < 3*maxThrottleHosts; i++ {
		wantWhy(t, getFrom(run, f, fmt.Sprintf("h%d.test", i)), "")
	}
	if got := len(th.Cooldowns()); got != maxThrottleHosts {
		t.Errorf("%d cooldowns, want the %d tracked", got, maxThrottleHosts)
	}
	if want := 3 * maxThrottleHosts * 4; len(*waits) != want {
		t.Errorf("%d waits, want %d: an untracked host must still be retried", len(*waits), want)
	}
	// Seeding with more than the bound keeps the bound.
	big := map[string]HostCooldown{}
	for i := 0; i < 500; i++ {
		big[fmt.Sprintf("s%d.test", i)] = HostCooldown{Runs: 1, Last: t0}
	}
	if got := len(NewHostThrottle(big, (&fakeClock{t: t0}).now).Cooldowns()); got != maxThrottleHosts {
		t.Errorf("seeded with 500: %d cooldowns, want %d", got, maxThrottleHosts)
	}
}

// Host names differ in case only: they are one host.
func TestHostThrottleHostCaseFolds(t *testing.T) {
	noWait(t)
	f := newFakeHosts(always429)
	th := NewHostThrottle(nil, nil)
	run := WithHostThrottle(context.Background(), th)
	wantWhy(t, getFrom(run, f, "MS.test"), "")
	wantWhy(t, getFrom(run, f, "ms.TEST"), "probed once")
	wantWhy(t, getFrom(run, f, "Ms.Test"), "probed once")
	if n := f.count("MS.test") + f.count("ms.TEST") + f.count("Ms.Test"); n != 7 {
		t.Errorf("%d requests, want 5 and 2 probes (the host cools between them)", n)
	}
}

// Without a throttle nothing changes: every request retries on its own.
func TestNoHostThrottleLeavesRetriesAlone(t *testing.T) {
	waits := noWait(t)
	f := newFakeHosts(always429)
	for i := 0; i < 2; i++ {
		wantWhy(t, getFrom(context.Background(), f, "ms.test"), "gave up after 5 attempts")
	}
	if f.count("ms.test") != 10 || len(*waits) != 8 {
		t.Errorf("%d requests, waits %v", f.count("ms.test"), *waits)
	}
}

// HostBlocked is the throttle's answer for a request made outside DoJSON (a
// robots.txt read): refused for a host that is blocked or inside its backoff
// window, sent for one that is open or due its probe, and it reserves nothing.
func TestHostBlocked(t *testing.T) {
	noWait(t)
	const url = "https://ms.test/robots.txt"
	// No throttle on the context, and no memory of the host.
	if err := HostBlocked(context.Background(), "ms.test", "GET", url); err != nil {
		t.Errorf("no throttle: %v", err)
	}
	clk := &fakeClock{t: t0}
	th := NewHostThrottle(nil, clk.now)
	run := WithHostThrottle(context.Background(), th)
	if err := HostBlocked(run, "ms.test", "GET", url); err != nil {
		t.Errorf("open host: %v", err)
	}

	// Inside a cooldown's window: refused, with the window in the message, no
	// request sent, and the host's memory untouched.
	prior := map[string]HostCooldown{"ms.test": {Runs: 3, Last: t0.Add(-10 * time.Minute)}}
	th = NewHostThrottle(prior, clk.now)
	run = WithHostThrottle(context.Background(), th)
	err := HostBlocked(run, "MS.test", "GET", url)
	var rl *RateLimitedError
	if !errors.Is(err, ErrRateLimited) || !errors.As(err, &rl) || !rl.noRequest || rl.Path != "/robots.txt" ||
		!strings.Contains(rl.Why, "not probed until 2026-10-22 12:20 UTC") {
		t.Errorf("inside the window: %v", err)
	}
	if got := th.Cooldowns()["ms.test"]; got != prior["ms.test"] {
		t.Errorf("cooldown changed by a check: %+v", got)
	}

	// Past the window the host is due its probe: the check lets a request go and
	// takes nothing from it, so the next request is still the probe.
	late := &fakeClock{t: t0.Add(21 * time.Minute)}
	th = NewHostThrottle(prior, late.now)
	run = WithHostThrottle(context.Background(), th)
	if err := HostBlocked(run, "ms.test", "GET", url); err != nil {
		t.Errorf("due its probe: %v", err)
	}
	f := newFakeHosts(always429)
	wantWhy(t, getFrom(run, f, "ms.test"), "probed once")
	if f.count("ms.test") != 1 {
		t.Errorf("%d requests after the check, want the one probe", f.count("ms.test"))
	}
	// The probe's 429 blocked the host: now the check refuses.
	if err := HostBlocked(run, "ms.test", "GET", url); !errors.Is(err, ErrRateLimited) || !strings.Contains(err.Error(), "probed once") {
		t.Errorf("blocked host: %v", err)
	}
	// Other hosts are unaffected.
	if err := HostBlocked(run, "other.test", "GET", "https://other.test/robots.txt"); err != nil {
		t.Errorf("other host: %v", err)
	}
}

func TestAdmitHostBlockedCoolingProbeAndCancel(t *testing.T) {
	const rawURL = "https://admit.test/jobs"

	t.Run("no throttle and open host", func(t *testing.T) {
		if err := AdmitHost(context.Background(), "admit.test", "GET", rawURL); err != nil {
			t.Fatalf("no throttle: %v", err)
		}
		th := NewHostThrottle(nil, (&fakeClock{t: t0}).now)
		run := WithHostThrottle(context.Background(), th)
		if err := AdmitHost(run, "admit.test", "GET", rawURL); err != nil {
			t.Fatalf("open host: %v", err)
		}
	})

	t.Run("blocked host and loaded cooldown window", func(t *testing.T) {
		noWait(t)
		clk := &fakeClock{t: t0}
		prior := map[string]HostCooldown{"admit.test": {Runs: 3, Last: t0.Add(-10 * time.Minute)}}
		th := NewHostThrottle(prior, clk.now)
		run := WithHostThrottle(context.Background(), th)
		err := AdmitHost(run, "ADMIT.test", "GET", rawURL)
		var rl *RateLimitedError
		if !errors.Is(err, ErrRateLimited) || !errors.As(err, &rl) || !rl.noRequest || rl.Path != "/jobs" {
			t.Fatalf("loaded cooldown window: got %v, want noRequest *RateLimitedError", err)
		}

		// Past window: probe fails 429 -> hostBlocked -> AdmitHost refuses.
		late := &fakeClock{t: t0.Add(21 * time.Minute)}
		th = NewHostThrottle(prior, late.now)
		run = WithHostThrottle(context.Background(), th)
		wantWhy(t, getFrom(run, newFakeHosts(always429), "admit.test"), "probed once")
		err = AdmitHost(run, "admit.test", "GET", rawURL)
		if !errors.Is(err, ErrRateLimited) || !errors.As(err, &rl) || !rl.noRequest || !strings.Contains(rl.Why, "probed once") {
			t.Fatalf("hostBlocked: got %v, want blocked *RateLimitedError", err)
		}
	})

	t.Run("waits out in-run cooling within retry budgets", func(t *testing.T) {
		clk := &fakeClock{t: t0}
		waits := clockedWait(t, clk)
		noJitter(t)
		th := NewHostThrottle(nil, clk.now)
		run := WithHostThrottle(WithRunRetryBudget(context.Background(), RunRetryBudget), th)
		wantWhy(t, getFrom(boardCtx(run), newFakeHosts(always429), "admit.test"), "")

		// Insufficient budget refuses without waiting and keeps host cooling.
		err := AdmitHost(WithRetryBudget(run, time.Second), "admit.test", "GET", rawURL)
		var rl *RateLimitedError
		if !errors.Is(err, ErrRateLimited) || !errors.As(err, &rl) || !strings.Contains(rl.Why, "retry budget is spent") {
			t.Fatalf("insufficient budget: got %v", err)
		}

		// Sufficient budget waits out the cooldown and admits.
		before := len(*waits)
		if err := AdmitHost(boardCtx(run), "admit.test", "GET", rawURL); err != nil {
			t.Fatalf("sufficient budget: %v", err)
		}
		if len(*waits) != before+1 || (*waits)[before] != inRunDefaultCool {
			t.Fatalf("waits = %v, want one wait of %v", *waits, inRunDefaultCool)
		}
	})

	t.Run("waits for active probe to settle into blocked or open", func(t *testing.T) {
		noWait(t)
		for _, tc := range []struct {
			name      string
			probeResp srctest.Reply
			wantRL    bool
		}{
			{name: "probe_429_blocks", probeResp: srctest.Reply{Status: 429}, wantRL: true},
			{name: "probe_200_opens", probeResp: ok200, wantRL: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				entered := make(chan struct{}, 1)
				release := make(chan struct{})
				d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
					entered <- struct{}{}
					<-release
					return tc.probeResp, true
				})
				prior := map[string]HostCooldown{"admit.test": {Runs: 1, Last: t0.Add(-time.Hour)}}
				th := NewHostThrottle(prior, (&fakeClock{t: t0}).now)
				run := WithHostThrottle(context.Background(), th)

				probeDone := make(chan error, 1)
				go func() {
					var v struct{ A int }
					probeDone <- GetJSON(run, d, hostURL("admit.test"), &v)
				}()
				<-entered

				admitDone := make(chan error, 1)
				go func() {
					admitDone <- AdmitHost(run, "admit.test", "GET", rawURL)
				}()

				select {
				case err := <-admitDone:
					t.Fatalf("AdmitHost returned %v while probe was still active", err)
				case <-time.After(30 * time.Millisecond):
				}

				close(release)
				<-probeDone

				select {
				case err := <-admitDone:
					if tc.wantRL {
						var rl *RateLimitedError
						if !errors.Is(err, ErrRateLimited) || !errors.As(err, &rl) || !rl.noRequest {
							t.Fatalf("AdmitHost after 429 probe = %v, want *RateLimitedError", err)
						}
					} else if err != nil {
						t.Fatalf("AdmitHost after 200 probe = %v, want nil", err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("AdmitHost did not wake after probe settled")
				}
			})
		}
	})

	t.Run("exits immediately on ctx.Done while waiting for probe", func(t *testing.T) {
		noWait(t)
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
			entered <- struct{}{}
			<-release
			return ok200, true
		})
		prior := map[string]HostCooldown{"admit.test": {Runs: 1, Last: t0.Add(-time.Hour)}}
		th := NewHostThrottle(prior, (&fakeClock{t: t0}).now)
		run := WithHostThrottle(context.Background(), th)

		probeDone := make(chan error, 1)
		go func() {
			var v struct{ A int }
			probeDone <- GetJSON(run, d, hostURL("admit.test"), &v)
		}()
		<-entered

		waitCtx, cancel := context.WithCancel(run)
		admitDone := make(chan error, 1)
		go func() {
			admitDone <- AdmitHost(waitCtx, "admit.test", "GET", rawURL)
		}()
		time.Sleep(20 * time.Millisecond)
		cancel()

		select {
		case err := <-admitDone:
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrRateLimited) {
				t.Fatalf("AdmitHost on cancel = %v, want context.Canceled only", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("AdmitHost did not exit on ctx.Done()")
		}

		close(release)
		<-probeDone
	})
}

func TestWatchHostSignalAndCleanup(t *testing.T) {
	noWait(t)

	// Nil throttle and empty host return a non-closed channel without panicking.
	select {
	case <-WatchHost(context.Background(), "watch.test"):
		t.Fatal("WatchHost without throttle returned closed channel")
	default:
	}

	clk := &fakeClock{t: t0}
	prior := map[string]HostCooldown{"watch.test": {Runs: 1, Last: t0.Add(-time.Hour)}}
	th := NewHostThrottle(prior, clk.now)
	run := WithHostThrottle(context.Background(), th)

	// Watcher cancels cleanly before host blocks, removing itself from th.watchers.
	cancelCtx, cancel := context.WithCancel(run)
	chCancel := th.WatchHost(cancelCtx, "WATCH.test")
	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for {
		th.mu.Lock()
		n := len(th.watchers["watch.test"])
		th.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("watcher was not cleaned up after ctx cancel: %d remaining", n)
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-chCancel:
		t.Fatal("canceled watcher channel should not be closed")
	default:
	}

	// Active watcher closes as soon as host enters hostBlocked.
	activeCtx, cancelActive := context.WithCancel(run)
	defer cancelActive()
	ch := WatchHost(activeCtx, "watch.test")
	select {
	case <-ch:
		t.Fatal("watcher closed before host was blocked")
	default:
	}

	wantWhy(t, getFrom(run, newFakeHosts(always429), "watch.test"), "probed once")
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher was not closed when host entered hostBlocked")
	}

	// Watching an already-blocked host returns an already-closed channel immediately.
	select {
	case <-th.WatchHost(context.Background(), "watch.test"):
	default:
		t.Fatal("WatchHost on already-blocked host did not return closed channel")
	}
}

// When 38 Workday tenant hosts return HTTP 429 during a run, HostThrottle
// transitions the shared Workday family entry to hostBlocked after
// maxInRunProbeFailures probes, leaves len(t.hosts) unaffected by Workday
// hostnames, returns *RateLimitedError with noRequest: true for blocked
// tenants, and does not let a /robots.txt 200 clear the family cooldown.
func TestHostThrottleFamilyStormBlocksSharedEntryAndPreservesHostTable(t *testing.T) {
	noWait(t)
	noJitter(t)
	clk := &fakeClock{t: t0}
	th := NewHostThrottle(nil, clk.now)
	run := WithHostThrottle(WithRunRetryBudget(t.Context(), RunRetryBudget), th)

	f := newFakeHosts(always429)
	totalTenants := 38
	blockedCount := 0
	for i := range totalTenants {
		host := fmt.Sprintf("tenant%d.wd5.myworkdayjobs.com", i)
		err := getFrom(boardCtx(run), f, host)
		var rl *RateLimitedError
		if !errors.As(err, &rl) {
			t.Fatalf("tenant %d (%s): err %v, want *RateLimitedError", i, host, err)
		}
		if i > maxInRunProbeFailures {
			if !rl.noRequest {
				t.Errorf("tenant %d (%s): expected noRequest=true once family blocked", i, host)
			}
			blockedCount++
		}
	}
	if blockedCount != totalTenants-1-maxInRunProbeFailures {
		t.Fatalf("blockedCount %d, want %d", blockedCount, totalTenants-1-maxInRunProbeFailures)
	}

	th.mu.Lock()
	hostTableLen := len(th.hosts)
	famEntry := th.families["Workday"]
	famPhase := hostOpen
	if famEntry != nil {
		famPhase = famEntry.phase
	}
	th.mu.Unlock()

	if hostTableLen != 0 {
		t.Errorf("len(th.hosts) = %d, want 0 (Workday tenants must not occupy host slots)", hostTableLen)
	}
	if famPhase != hostBlocked {
		t.Errorf("Workday family phase = %v, want hostBlocked", famPhase)
	}

	// Only 1st tenant (maxAttempts + 1 stretch attempt = 6) + maxInRunProbeFailures (3) single probes should have hit the network.
	totalRequests := 0
	for i := range totalTenants {
		totalRequests += f.count(fmt.Sprintf("tenant%d.wd5.myworkdayjobs.com", i))
	}
	wantRequests := (maxAttempts + 1) + maxInRunProbeFailures
	if totalRequests != wantRequests {
		t.Errorf("total Workday requests = %d, want %d (%d initial + %d probes)", totalRequests, wantRequests, maxAttempts+1, maxInRunProbeFailures)
	}

	// Cooldowns holds one "Workday" family entry, not 38 hostnames.
	cds := th.Cooldowns()
	if len(cds) != 1 || cds["Workday"].Runs != 1 {
		t.Fatalf("cooldowns = %+v, want only Workday with Runs=1", cds)
	}

	// A /robots.txt 200 on a Workday host must not clear a family cooldown.
	thProbe := NewHostThrottle(map[string]HostCooldown{
		"Workday": {Runs: 1, Last: t0.Add(-time.Hour)},
	}, clk.now)
	probeCtx := WithHostThrottle(t.Context(), thProbe)
	robotsDoer := newFakeHosts(func(string, int) srctest.Reply { return ok200 })
	if _, err := GetBody(probeCtx, robotsDoer, "https://acme.wd5.myworkdayjobs.com/robots.txt"); err != nil {
		t.Fatalf("/robots.txt failed: %v", err)
	}
	if c := thProbe.Cooldowns(); c["Workday"].Runs != 1 {
		t.Fatalf("/robots.txt 200 cleared Workday family cooldown: %+v", c)
	}
}

func testTicket(probe bool) admitTicket {
	if probe {
		return admitTicket{probeWhy: "probe"}
	}
	return admitTicket{}
}

// Only an ATS whose edge was seen rate limiting across tenants is a family
// (Workday: family.go). Other multi-tenant ATS hosts keep their own throttle
// entry, so one tenant's block does not refuse another tenant's board, and
// their boards are not paced or capped together.
func TestTenantsOutsideARecordedFamilyKeepTheirOwnThrottle(t *testing.T) {
	for _, pair := range [][2]string{
		{"jpmc.fa.oraclecloud.com", "eeho.fa.us2.oraclecloud.com"},
		{"acme.eightfold.ai", "nvidia.eightfold.ai"},
		{"acme.avature.net", "other.avature.net"},
		{"syrve.recruitee.com", "other.recruitee.com"},
		{"sortitt.bamboohr.com", "other.bamboohr.com"},
	} {
		if fam := RateFamily(pair[0]); fam != "" {
			t.Errorf("RateFamily(%q) = %q, want none", pair[0], fam)
		}
		th := NewHostThrottle(nil, (&fakeClock{t: t0}).now)
		run := WithHostThrottle(context.Background(), th)
		th.limitedBy(pair[0], testTicket(true), &RateLimitedError{ra: 2 * time.Hour, hasRA: true})
		if err := HostBlocked(run, pair[0], "GET", "https://"+pair[0]+"/x"); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("%s: not blocked after a probe 429 with a long Retry-After: %v", pair[0], err)
		}
		if err := HostBlocked(run, pair[1], "GET", "https://"+pair[1]+"/x"); err != nil {
			t.Errorf("%s blocked by %s's 429: %v", pair[1], pair[0], err)
		}
	}
	// Workday tenants do share one entry.
	th := NewHostThrottle(nil, (&fakeClock{t: t0}).now)
	run := WithHostThrottle(context.Background(), th)
	th.limitedBy("a.wd5.myworkdayjobs.com", testTicket(true), &RateLimitedError{ra: 2 * time.Hour, hasRA: true})
	if err := HostBlocked(run, "b.wd1.myworkdayjobs.com", "GET", "https://b.wd1.myworkdayjobs.com/x"); !errors.Is(err, ErrRateLimited) {
		t.Errorf("Workday tenant not refused after another tenant's block: %v", err)
	}
}

// A detail step watching one Workday tenant (DetailStep.Host) must wake when
// the family's shared entry is blocked through another tenant's 429.
func TestWatchHostWakesOnFamilyBlock(t *testing.T) {
	th := NewHostThrottle(nil, (&fakeClock{t: t0}).now)
	ctx, cancel := context.WithCancel(WithHostThrottle(context.Background(), th))
	defer cancel()
	ch := WatchHost(ctx, "b.wd1.myworkdayjobs.com")
	other := WatchHost(ctx, "c.greenhouse.test")
	th.limitedBy("a.wd5.myworkdayjobs.com", testTicket(true), &RateLimitedError{ra: 2 * time.Hour, hasRA: true})
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher of a Workday tenant did not wake when the Workday family was blocked")
	}
	select {
	case <-other:
		t.Fatal("watcher of a host outside the family woke")
	default:
	}
	// Watching a tenant of an already blocked family returns a closed channel.
	select {
	case <-WatchHost(ctx, "d.wd3.myworkdayjobs.com"):
	default:
		t.Fatal("WatchHost on a tenant of a blocked family did not return a closed channel")
	}
}

// A stale non-probe 429 carrying an older epoch ticket after answered reopened
// the host must not move the host back to hostProbe or hostBlocked, nor record
// a cooldown. A same-epoch 429 after a 200 on an already-open host is still
// honored.
func TestStaleEpochNonProbe429IgnoredAfterReopen(t *testing.T) {
	clk := &fakeClock{t: t0}
	th := NewHostThrottle(nil, clk.now)
	ctx := WithHostThrottle(t.Context(), th)

	staleTicket, err := th.admit(ctx, "reopen.test", "GET", hostURL("reopen.test"))
	if err != nil || staleTicket.probeWhy != "" || staleTicket.epoch != 0 {
		t.Fatalf("admit epoch 0 = (%+v, %v)", staleTicket, err)
	}

	// Another epoch-0 request gets 429 -> hostProbe, then a probe answers 200 -> hostOpen (epoch 1).
	th.limitedBy("reopen.test", staleTicket, &RateLimitedError{ra: 30 * time.Second, hasRA: true})
	th.answered("reopen.test")

	e := th.hosts["reopen.test"]
	if e.phase != hostOpen || e.epoch != 1 {
		t.Fatalf("after reopen: phase=%v epoch=%d, want hostOpen epoch 1", e.phase, e.epoch)
	}

	// Late non-probe 429 from epoch 0 (even with a long Retry-After) is ignored.
	watch := WatchHost(ctx, "reopen.test")
	th.limitedBy("reopen.test", staleTicket, &RateLimitedError{ra: 5 * time.Hour, hasRA: true})
	if e.phase != hostOpen || e.epoch != 1 {
		t.Fatalf("after stale 429: phase=%v epoch=%d, want hostOpen epoch 1", e.phase, e.epoch)
	}
	if cds := th.Cooldowns(); len(cds) != 0 {
		t.Fatalf("stale 429 recorded cooldowns: %+v", cds)
	}
	select {
	case <-watch:
		t.Fatal("stale 429 closed WatchHost")
	default:
	}

	// Two concurrent requests in epoch 1: first answers 200 (host already open,
	// so epoch stays 1), second gets 429 -> must still transition to hostProbe.
	t1, err := th.admit(ctx, "reopen.test", "GET", hostURL("reopen.test"))
	if err != nil || t1.epoch != 1 {
		t.Fatalf("admit epoch 1 = (%+v, %v)", t1, err)
	}
	t2, err := th.admit(ctx, "reopen.test", "GET", hostURL("reopen.test"))
	if err != nil || t2.epoch != 1 {
		t.Fatalf("second admit epoch 1 = (%+v, %v)", t2, err)
	}
	th.answered("reopen.test")
	if e.epoch != 1 {
		t.Fatalf("answered on already-open host changed epoch to %d, want 1", e.epoch)
	}
	th.limitedBy("reopen.test", t2, &RateLimitedError{ra: 30 * time.Second, hasRA: true})
	if e.phase != hostProbe {
		t.Fatalf("same-epoch 429 after already-open 200: phase=%v, want hostProbe", e.phase)
	}
}

// End-to-end through fetchX: a slow in-flight 429 admitted before a probe
// reopened the host does not re-throttle the reopened host.
func TestConcurrentStaleNonProbe429DoesNotReThrottleReopenedHost(t *testing.T) {
	clk := &fakeClock{t: t0}
	clockedWait(t, clk)
	noJitter(t)

	th := NewHostThrottle(nil, clk.now)
	run := WithHostThrottle(WithRunRetryBudget(context.Background(), RunRetryBudget), th)

	staleInFlight := make(chan struct{})
	releaseStale := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	f := srctest.NewFunc(func(req srctest.Request) (srctest.Reply, bool) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		switch req.URL {
		case "https://reopen.test/stale":
			if n == 1 {
				close(staleInFlight)
			}
			<-releaseStale
			// Retry-After > maxRetryWait so fetchLoop gives up on the first 429.
			return retryAfterReply("7200"), true
		case "https://reopen.test/first429":
			return retryAfterReply("40"), true
		default:
			return ok200, true
		}
	})

	// Worker 1 enters fetchLoop while host is open (epoch 0) and stalls.
	staleDone := make(chan error, 1)
	go func() {
		_, err := GetBody(boardCtx(run), f, "https://reopen.test/stale")
		staleDone <- err
	}()
	<-staleInFlight

	// Worker 2 gets a 429 (Retry-After: 40s) -> host enters hostProbe (epoch 0).
	if _, err := GetBody(boardCtx(run), f, "https://reopen.test/first429"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("first429 err = %v, want ErrRateLimited", err)
	}

	// Worker 3 waits out cooldown, probes, and gets 200 -> host reopens (epoch 1).
	if _, err := GetBody(boardCtx(run), f, "https://reopen.test/probe"); err != nil {
		t.Fatalf("probe err = %v, want nil", err)
	}

	// Release Worker 1 so its stale epoch-0 429 (with 2h Retry-After) completes.
	close(releaseStale)
	if err := <-staleDone; !errors.Is(err, ErrRateLimited) {
		t.Fatalf("stale worker err = %v, want ErrRateLimited", err)
	}

	// Host must remain hostOpen with no cooldowns, and subsequent requests succeed.
	if e := th.hosts["reopen.test"]; e.phase != hostOpen {
		t.Fatalf("phase after stale 429 = %v, want hostOpen", e.phase)
	}
	if cds := th.Cooldowns(); len(cds) != 0 {
		t.Fatalf("cooldowns after stale 429 = %+v, want empty", cds)
	}
	if _, err := GetBody(boardCtx(run), f, "https://reopen.test/after"); err != nil {
		t.Fatalf("request after stale 429 = %v, want nil", err)
	}
}
