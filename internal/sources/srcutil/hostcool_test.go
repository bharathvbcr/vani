package srcutil

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

// clockedWait replaces the retry wait with one that moves clk, so a wait takes
// exactly as long as it says and the throttle's own clock agrees. It returns
// the waits taken.
func clockedWait(t *testing.T, clk *fakeClock) *[]time.Duration {
	t.Helper()
	old := sleep
	var mu sync.Mutex
	var waits []time.Duration
	sleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		clk.advance(d)
		return nil
	}
	t.Cleanup(func() { sleep = old })
	return &waits
}

func retryAfterReply(v string) srctest.Reply {
	return srctest.Reply{Status: 429, Header: http.Header{"Retry-After": {v}}}
}

// coolRun is a run context with the budgets a run has and a throttle on clk.
func coolRun(clk *fakeClock) (context.Context, *HostThrottle) {
	th := NewHostThrottle(nil, clk.now)
	return WithHostThrottle(WithRunRetryBudget(context.Background(), RunRetryBudget), th), th
}

// A host that sent Retry-After is waited for exactly that long (not for the
// default), by the next board, which is then the probe; its 200 reopens the
// host for everyone after it.
func TestInRunCooldownHonoursRetryAfter(t *testing.T) {
	clk := &fakeClock{t: t0}
	waits := clockedWait(t, clk)
	noJitter(t)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n == 1 { // asks for more than a request waits (30s): it gives up at once
			return retryAfterReply("40")
		}
		return ok200
	})
	run, th := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")
	before := len(*waits)
	if err := getFrom(boardCtx(run), f, "gh.test"); err != nil {
		t.Fatalf("the probe after the cooldown: %v", err)
	}
	got := *waits
	if len(got) != before+1 || got[before] != 40*time.Second {
		t.Fatalf("waits %v; want the second board to wait the 40s the host asked for", got)
	}
	if f.count("gh.test") != 2 {
		t.Errorf("%d requests, want the 429 and the probe", f.count("gh.test"))
	}
	if err := getFrom(boardCtx(run), f, "gh.test"); err != nil || len(*waits) != before+1 {
		t.Errorf("a reopened host: err %v, waits %v; want no more waiting", err, *waits)
	}
	if len(th.Cooldowns()) != 0 {
		t.Errorf("cooldowns %+v after the host answered", th.Cooldowns())
	}
}

// With no Retry-After the cooldown is the short default, then doubles with
// each probe answered 429 up to the cap, and the third failed probe blocks the
// host for the run. Every probe is a single attempt.
func TestInRunCooldownEscalatesThenBlocks(t *testing.T) {
	clk := &fakeClock{t: t0}
	waits := clockedWait(t, clk)
	noJitter(t)
	f := newFakeHosts(always429)
	run, th := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")
	first := len(*waits)
	for i, want := range []time.Duration{inRunDefaultCool, 2 * inRunDefaultCool, maxInRunCool} {
		wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "probed once")
		if got := *waits; len(got) != first+i+1 || got[first+i] != want {
			t.Fatalf("probe %d: waits %v; want %v", i+1, got[first:], want)
		}
	}
	// The board's budget pays the sixth attempt: six, plus three single probes.
	if f.count("gh.test") != 6+3 {
		t.Fatalf("%d requests, want the first board's six and three single probes", f.count("gh.test"))
	}
	n := f.count("gh.test")
	rl := wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "probed once")
	if !rl.noRequest || f.count("gh.test") != n {
		t.Errorf("after three failed probes the host is blocked for the run: noRequest %v, %d requests", rl.noRequest, f.count("gh.test"))
	}
	if c := th.Cooldowns()["gh.test"]; c.Runs != 1 {
		t.Errorf("cooldowns %+v, want one rate-limited run", th.Cooldowns())
	}
}

// Retry-After: 0 is no reason to ask again at once: the cooldown has a floor.
func TestInRunCooldownHasAFloor(t *testing.T) {
	clk := &fakeClock{t: t0}
	waits := clockedWait(t, clk)
	noJitter(t)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n <= 8 {
			return retryAfterReply("0")
		}
		return ok200
	})
	run, _ := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")
	before := len(*waits)
	_ = getFrom(boardCtx(run), f, "gh.test") // the probe: answered 429 again
	if got := *waits; len(got) <= before || got[before] != inRunMinCool {
		t.Fatalf("waits %v; want the floor of %v before the probe", got, inRunMinCool)
	}
}

// A host that asks for longer than a run waits is blocked at once, and a board
// that arrives is refused without a request or a wait.
func TestInRunCooldownOverTheCapBlocksAtOnce(t *testing.T) {
	clk := &fakeClock{t: t0}
	waits := clockedWait(t, clk)
	f := newFakeHosts(func(string, int) srctest.Reply { return retryAfterReply("600") })
	run, _ := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "asked to retry after")
	before, n := len(*waits), f.count("gh.test")
	rl := wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "asked to retry after 10m0s, over the 2m0s a run waits")
	if !rl.noRequest || f.count("gh.test") != n || len(*waits) != before {
		t.Errorf("noRequest %v, %d requests (was %d), waits %v", rl.noRequest, f.count("gh.test"), n, *waits)
	}
}

// A Retry-After between a request's own cap and the run's is waited out by the
// next board, not by the first one's retries.
func TestInRunCooldownWaitsAHostAskingBeyondARequestsCap(t *testing.T) {
	clk := &fakeClock{t: t0}
	waits := clockedWait(t, clk)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n == 1 {
			return retryAfterReply("90")
		}
		return ok200
	})
	run, _ := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "asked to retry after 1m30s")
	if len(*waits) != 0 || f.count("gh.test") != 1 {
		t.Fatalf("the first board waited %v over %d requests; a request does not wait past its cap", *waits, f.count("gh.test"))
	}
	if err := getFrom(boardCtx(run), f, "gh.test"); err != nil || len(*waits) != 1 || (*waits)[0] != 90*time.Second {
		t.Fatalf("second board: err %v waits %v; want one wait of 90s then the probe answered", err, *waits)
	}
}

// The wait is charged to the board's and the run's retry budgets: a board that
// cannot pay for it is refused without sleeping, and the host stays cooling for
// the board that can.
func TestInRunCooldownIsChargedToTheBudgets(t *testing.T) {
	clk := &fakeClock{t: t0}
	waits := clockedWait(t, clk)
	noJitter(t)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n <= 6 {
			return srctest.Reply{Status: 429}
		}
		return ok200
	})
	run, _ := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")
	before, n := len(*waits), f.count("gh.test")
	poor := WithRetryBudget(run, 10*time.Second)
	rl := wantWhy(t, getFrom(poor, f, "gh.test"), "the board's retry budget is spent")
	if !rl.noRequest || f.count("gh.test") != n || len(*waits) != before {
		t.Fatalf("a board that cannot pay: noRequest %v, %d requests, waits %v", rl.noRequest, f.count("gh.test"), *waits)
	}
	if left, _ := RetryBudgetLeft(poor); left != 10*time.Second {
		t.Errorf("a refused wait was charged: %v left", left)
	}
	before = len(*waits)
	if err := getFrom(boardCtx(run), f, "gh.test"); err != nil || len(*waits) != before+1 {
		t.Errorf("a board that can pay: err %v waits %v", err, *waits)
	}

	// And the run's budget: spent, nothing waits.
	clk2 := &fakeClock{t: t0}
	waits2 := clockedWait(t, clk2)
	f2 := newFakeHosts(always429)
	th := NewHostThrottle(nil, clk2.now)
	tight := WithHostThrottle(WithRunRetryBudget(context.Background(), 70*time.Second), th)
	wantWhy(t, getFrom(boardCtx(tight), f2, "gh.test"), "") // spends 62s of the 70s
	n2, w2 := f2.count("gh.test"), len(*waits2)
	rl = wantWhy(t, getFrom(boardCtx(tight), f2, "gh.test"), "the run's retry budget is spent")
	if !rl.noRequest || f2.count("gh.test") != n2 || len(*waits2) != w2 {
		t.Errorf("run budget spent: noRequest %v, %d requests, waits %v", rl.noRequest, f2.count("gh.test"), *waits2)
	}
}

// Cancelling while a request waits out the cooldown ends it with the context's
// error, not a rate limit, and the host is still cooling for the next request.
func TestInRunCooldownWaitEndsWithTheContext(t *testing.T) {
	clk := &fakeClock{t: t0}
	clockedWait(t, clk)
	noJitter(t)
	f := newFakeHosts(always429)
	run, th := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")
	n := f.count("gh.test")
	ctx, cancel := context.WithCancel(boardCtx(run))
	cancel()
	err := getFrom(ctx, f, "gh.test")
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrRateLimited) || f.count("gh.test") != n {
		t.Fatalf("err %v, %d requests (was %d); want the context's cancellation and nothing sent", err, f.count("gh.test"), n)
	}
	if e := th.hosts["gh.test"]; e == nil || !e.cooling || !clk.now().Before(e.until) {
		t.Errorf("the cooldown was lost to a cancelled request: %+v", e)
	}
}

// Many requests arriving while the host cools wait together and send one
// probe in all.
func TestInRunCooldownConcurrentRequestsShareOneProbe(t *testing.T) {
	clk := &fakeClock{t: t0}
	clockedWait(t, clk)
	noJitter(t)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n <= 6 {
			return srctest.Reply{Status: 429}
		}
		return ok200
	})
	run, _ := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := getFrom(boardCtx(run), f, "gh.test"); err != nil {
				t.Errorf("a request that waited for the probe: %v", err)
			}
		}()
	}
	wg.Wait()
	// One probe (request 7), then the other fifteen go out as an open host's.
	if n := f.count("gh.test"); n != 6+16 {
		t.Errorf("%d requests, want the first board's six and one each for the 16 callers", n)
	}
}

// A robots.txt read (outside the retry loop) waits out the cooldown as a
// request does, so the board that reads it first still reaches the probe: it
// is let through after the wait, the wait is charged to the budgets, and the
// next request through is the probe.
func TestHostBlockedWaitsForACoolingHost(t *testing.T) {
	clk := &fakeClock{t: t0}
	waits := clockedWait(t, clk)
	noJitter(t)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n <= 6 {
			return srctest.Reply{Status: 429}
		}
		return ok200
	})
	run, th := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")
	before := len(*waits)
	board := boardCtx(run)
	if err := HostBlocked(board, "gh.test", "GET", "https://gh.test/robots.txt"); err != nil {
		t.Fatalf("HostBlocked while cooling: %v, want it to wait and let the read through", err)
	}
	if got := *waits; len(got) != before+1 || got[before] != inRunDefaultCool {
		t.Fatalf("waits %v, want one of %v", got, inRunDefaultCool)
	}
	if left, _ := RetryBudgetLeft(board); left != BoardRetryBudget-inRunDefaultCool {
		t.Errorf("board budget left %v; the wait was not charged", left)
	}
	// Nothing was reserved: the host is due its probe, and the request that
	// follows the robots.txt read is it, sent once with no retries.
	if e := th.hosts["gh.test"]; e == nil || e.probing != nil || e.phase != hostProbe {
		t.Fatalf("host state after the wait: %+v", e)
	}
	if err := getFrom(board, f, "gh.test"); err != nil || f.count("gh.test") != 7 || len(*waits) != before+1 {
		t.Errorf("the probe after the robots.txt read: err %v, %d requests, waits %v", err, f.count("gh.test"), *waits)
	}
	// A board that cannot pay for the wait is refused without waiting, and the
	// host stays cooling for one that can.
	wantWhy(t, getFrom(boardCtx(run), newFakeHosts(always429), "other.test"), "") // another host cooling
	err := HostBlocked(WithRetryBudget(run, time.Second), "other.test", "GET", "https://other.test/robots.txt")
	var rl *RateLimitedError
	if !errors.As(err, &rl) || !strings.Contains(rl.Why, "retry budget is spent") || !rl.noRequest {
		t.Errorf("a board that cannot pay: %v", err)
	}
	if err := HostBlocked(WithRetryBudget(run, time.Minute), "other.test", "GET", "https://other.test/robots.txt"); err != nil {
		t.Errorf("a board that can pay: %v", err)
	}
	// Cancelled while waiting: the context's error, not a rate limit.
	wantWhy(t, getFrom(boardCtx(run), newFakeHosts(always429), "third.test"), "")
	ctx, cancel := context.WithCancel(boardCtx(run))
	cancel()
	if err := HostBlocked(ctx, "third.test", "GET", "https://third.test/robots.txt"); !errors.Is(err, context.Canceled) || errors.Is(err, ErrRateLimited) {
		t.Errorf("cancelled while waiting: %v", err)
	}
}

// A host already in cooldown when the run began is not given in-run cooldowns:
// it has been limited run after run, so its failed probe blocks it at once.
func TestInRunCooldownNeverAppliesToAHostAlreadyInCooldown(t *testing.T) {
	clk := &fakeClock{t: t0}
	waits := clockedWait(t, clk)
	f := newFakeHosts(always429)
	th := NewHostThrottle(map[string]HostCooldown{"gh.test": {Runs: 2, Last: t0.Add(-24 * time.Hour)}}, clk.now)
	run := WithHostThrottle(WithRunRetryBudget(context.Background(), RunRetryBudget), th)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "host in cooldown after 3 rate-limited runs; probed once")
	rl := wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "probed once")
	if !rl.noRequest || f.count("gh.test") != 1 || len(*waits) != 0 {
		t.Errorf("noRequest %v, %d requests, waits %v", rl.noRequest, f.count("gh.test"), *waits)
	}
}

// coolFor: the Retry-After wins over the default, has a floor, doubles with
// each failure up to the cap, and refuses what is over the cap.
func TestCoolFor(t *testing.T) {
	ra := func(d time.Duration) *RateLimitedError { return &RateLimitedError{ra: d, hasRA: true} }
	for name, tc := range map[string]struct {
		rl    *RateLimitedError
		fails int
		want  time.Duration
		ok    bool
	}{
		"no 429 known":    {nil, 0, inRunDefaultCool, true},
		"no retry-after":  {&RateLimitedError{}, 0, inRunDefaultCool, true},
		"retry-after":     {ra(10 * time.Second), 0, 10 * time.Second, true},
		"zero":            {ra(0), 0, inRunMinCool, true},
		"doubles":         {ra(10 * time.Second), 2, 40 * time.Second, true},
		"default doubles": {nil, 1, 2 * inRunDefaultCool, true},
		"capped":          {nil, 7, maxInRunCool, true},
		"at the cap":      {ra(maxInRunCool), 0, maxInRunCool, true},
		"over the cap":    {ra(maxInRunCool + time.Second), 0, 0, false},
		"an hour":         {ra(time.Hour), 0, 0, false},
		"huge fail count": {nil, 1 << 20, maxInRunCool, true},
	} {
		got, ok := coolFor(tc.rl, tc.fails)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: coolFor = %v, %v; want %v, %v", name, got, ok, tc.want, tc.ok)
		}
	}
}

// Four concurrent workers sharing one BoardRetryBudget during an in-run
// cooldown pay the cooldown wait once across both admit and HostBlocked.
func TestInRunCooldownSingleFlightChargesBudgetOnce(t *testing.T) {
	for _, via := range []string{"admit", "HostBlocked"} {
		t.Run(via, func(t *testing.T) {
			clk := &fakeClock{t: t0}
			noJitter(t)
			f := newFakeHosts(func(_ string, n int) srctest.Reply {
				if n == 1 {
					return retryAfterReply("35") // over maxRetryWait: fails fast, cools 35s
				}
				return ok200
			})
			run, _ := coolRun(clk)
			wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")
			runBefore, _ := RunRetryBudgetLeft(run)

			oldSleep := sleep
			t.Cleanup(func() { sleep = oldSleep })
			entered := make(chan struct{}, 4)
			release := make(chan struct{})
			var sleepMu sync.Mutex
			var waits []time.Duration
			sleep = func(ctx context.Context, d time.Duration) error {
				sleepMu.Lock()
				waits = append(waits, d)
				sleepMu.Unlock()
				entered <- struct{}{}
				select {
				case <-release:
					clk.advance(d)
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}

			board := boardCtx(run)
			const workers = 4
			errs := make([]error, workers)
			var wg sync.WaitGroup
			for i := range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if via == "admit" {
						errs[i] = getFrom(board, f, "gh.test")
					} else {
						errs[i] = HostBlocked(board, "gh.test", "GET", "https://gh.test/robots.txt")
					}
				}()
			}

			<-entered
			// Let the other three workers enter admit/HostBlocked and park on e.coolingWait.
			time.Sleep(10 * time.Millisecond)
			close(release)
			wg.Wait()

			for i, err := range errs {
				if err != nil {
					t.Errorf("worker %d: %v", i, err)
				}
			}
			sleepMu.Lock()
			gotWaits := append([]time.Duration(nil), waits...)
			sleepMu.Unlock()
			const wantWait = 35 * time.Second
			if len(gotWaits) != 1 || gotWaits[0] != wantWait {
				t.Fatalf("sleep calls %v; want one wait of %v", gotWaits, wantWait)
			}
			if left, _ := RetryBudgetLeft(board); left != BoardRetryBudget-wantWait {
				t.Errorf("board budget left %v; want %v (charged once)", left, BoardRetryBudget-wantWait)
			}
			if left, _ := RunRetryBudgetLeft(run); left != runBefore-wantWait {
				t.Errorf("run budget left %v; want %v (charged once)", left, runBefore-wantWait)
			}
			if via == "admit" && f.count("gh.test") != 1+workers {
				t.Errorf("%d requests; want 1 initial 429 plus %d after cooldown", f.count("gh.test"), workers)
			}
		})
	}
}

// When the leader waiting out an in-run cooldown is cancelled mid-sleep, its
// coolingWait closes without clearing e.until, so a waiting follower claims
// the remaining cooldown and sends the probe.
func TestInRunCooldownLeaderCancelHandsOffToFollower(t *testing.T) {
	clk := &fakeClock{t: t0}
	noJitter(t)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n == 1 {
			return retryAfterReply("35")
		}
		return ok200
	})
	run, _ := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")

	oldSleep := sleep
	t.Cleanup(func() { sleep = oldSleep })
	leaderInSleep := make(chan struct{})
	var sleepMu sync.Mutex
	var waits []time.Duration
	sleep = func(ctx context.Context, d time.Duration) error {
		sleepMu.Lock()
		call := len(waits)
		waits = append(waits, d)
		sleepMu.Unlock()
		if call == 0 {
			clk.advance(10 * time.Second)
			close(leaderInSleep)
			<-ctx.Done()
			return ctx.Err()
		}
		clk.advance(d)
		return nil
	}

	leaderCtx, cancelLeader := context.WithCancel(boardCtx(run))
	followerBoard := boardCtx(run)
	leaderErr := make(chan error, 1)
	followerErr := make(chan error, 1)
	go func() { leaderErr <- getFrom(leaderCtx, f, "gh.test") }()
	<-leaderInSleep
	go func() { followerErr <- getFrom(followerBoard, f, "gh.test") }()
	// Let the follower park on e.coolingWait before cancelling the leader.
	time.Sleep(10 * time.Millisecond)
	cancelLeader()

	if err := <-leaderErr; !errors.Is(err, context.Canceled) || errors.Is(err, ErrRateLimited) {
		t.Fatalf("leader err = %v; want context.Canceled", err)
	}
	if err := <-followerErr; err != nil {
		t.Fatalf("follower err = %v; want nil after claiming remaining cooldown", err)
	}
	sleepMu.Lock()
	gotWaits := append([]time.Duration(nil), waits...)
	sleepMu.Unlock()
	if len(gotWaits) != 2 || gotWaits[0] != 35*time.Second || gotWaits[1] != 25*time.Second {
		t.Fatalf("waits = %v; want [35s 25s]", gotWaits)
	}
	if left, _ := RetryBudgetLeft(followerBoard); left != BoardRetryBudget-25*time.Second {
		t.Errorf("follower board budget left %v; want %v", left, BoardRetryBudget-25*time.Second)
	}
}

// A caller whose context deadline is shorter than the remaining in-run
// cooldown is refused without spending retry budget or sleeping, and leaves
// e.until intact for a caller that can wait.
func TestInRunCooldownShortDeadlineRefusesWithoutSpendingBudget(t *testing.T) {
	clk := &fakeClock{t: t0} // past clock: verifies ctx.Deadline is compared against now()
	waits := clockedWait(t, clk)
	noJitter(t)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n == 1 {
			return retryAfterReply("35")
		}
		return ok200
	})
	run, th := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")
	runBefore, _ := RunRetryBudgetLeft(run)
	beforeWaits, beforeReqs := len(*waits), f.count("gh.test")

	board := boardCtx(run)
	shortCtx, cancel := context.WithTimeout(board, 15*time.Second)
	defer cancel()

	rl := wantWhy(t, getFrom(shortCtx, f, "gh.test"), "deadline")
	if !rl.noRequest {
		t.Errorf("short deadline refusal had noRequest=false")
	}
	if left, _ := RetryBudgetLeft(board); left != BoardRetryBudget {
		t.Errorf("board budget left %v; want %v (no budget spent)", left, BoardRetryBudget)
	}
	if left, _ := RunRetryBudgetLeft(run); left != runBefore {
		t.Errorf("run budget left %v; want %v (no budget spent)", left, runBefore)
	}
	if len(*waits) != beforeWaits || f.count("gh.test") != beforeReqs {
		t.Errorf("waits %v, requests %d; want no sleep and no request", *waits, f.count("gh.test"))
	}
	if e := th.hosts["gh.test"]; e == nil || !e.cooling || !clk.now().Before(e.until) {
		t.Fatalf("cooldown lost after short-deadline refusal: %+v", e)
	}

	// HostBlocked also refuses short deadlines without spending budget.
	rl2 := wantWhy(t, HostBlocked(shortCtx, "gh.test", "GET", "https://gh.test/robots.txt"), "deadline")
	if !rl2.noRequest {
		t.Errorf("HostBlocked short deadline refusal had noRequest=false")
	}
	if left, _ := RetryBudgetLeft(board); left != BoardRetryBudget {
		t.Errorf("board budget left %v after HostBlocked; want %v", left, BoardRetryBudget)
	}

	// A subsequent caller with no short deadline still waits out the intact cooldown.
	if err := getFrom(board, f, "gh.test"); err != nil {
		t.Fatalf("caller without short deadline: %v", err)
	}
	if got := *waits; len(got) != beforeWaits+1 || got[beforeWaits] != 35*time.Second {
		t.Fatalf("waits %v; want one 35s wait", got)
	}
}

// If an in-flight request answers 200 while callers are waiting on
// e.coolingWait, answered closes e.coolingWait so followers resume right away
// and the leader's deferred cleanup does not double-close the channel.
func TestInRunCooldownAnsweredWakesWaiters(t *testing.T) {
	clk := &fakeClock{t: t0}
	noJitter(t)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n == 1 {
			return retryAfterReply("35")
		}
		return ok200
	})
	run, th := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")

	oldSleep := sleep
	t.Cleanup(func() { sleep = oldSleep })
	leaderInSleep := make(chan struct{})
	releaseLeader := make(chan struct{})
	sleep = func(ctx context.Context, d time.Duration) error {
		close(leaderInSleep)
		select {
		case <-releaseLeader:
			clk.advance(d)
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	leaderDone := make(chan error, 1)
	followerDone := make(chan error, 1)
	go func() { leaderDone <- getFrom(boardCtx(run), f, "gh.test") }()
	<-leaderInSleep
	go func() { followerDone <- getFrom(boardCtx(run), f, "gh.test") }()
	time.Sleep(10 * time.Millisecond)

	th.answered("gh.test")

	select {
	case err := <-followerDone:
		if err != nil {
			t.Fatalf("follower after answered: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("follower did not wake up when answered closed coolingWait")
	}

	close(releaseLeader)
	if err := <-leaderDone; err != nil {
		t.Fatalf("leader after release: %v", err)
	}
}

// Four concurrent workers sharing a 2m BoardRetryBudget during a 30s
// inRunDefaultCool deduct 30s once and send one probe (the other three wait on
// e.probing until the probe answers).
func TestInRunDefaultCoolChargesBudgetOnceAndSendsOneProbe(t *testing.T) {
	clk := &fakeClock{t: t0}
	noJitter(t)

	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	var probeOnce sync.Once
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n <= 6 {
			return srctest.Reply{Status: 429} // no Retry-After -> inRunDefaultCool (30s)
		}
		if n == 7 {
			probeOnce.Do(func() { close(probeStarted) })
			<-releaseProbe
		}
		return ok200
	})
	run, _ := coolRun(clk)
	clockedWait(t, clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")
	runBefore, _ := RunRetryBudgetLeft(run)

	oldSleep := sleep
	t.Cleanup(func() { sleep = oldSleep })
	entered := make(chan struct{}, 4)
	releaseCool := make(chan struct{})
	var sleepMu sync.Mutex
	var waits []time.Duration
	sleep = func(ctx context.Context, d time.Duration) error {
		sleepMu.Lock()
		waits = append(waits, d)
		sleepMu.Unlock()
		entered <- struct{}{}
		select {
		case <-releaseCool:
			clk.advance(d)
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	board := boardCtx(run)
	const workers = 4
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = getFrom(board, f, "gh.test")
		}()
	}

	<-entered
	time.Sleep(10 * time.Millisecond)
	close(releaseCool)

	<-probeStarted
	time.Sleep(10 * time.Millisecond)
	// While the probe (request 7) is in flight, no other worker may send.
	if got := f.count("gh.test"); got != 7 {
		close(releaseProbe)
		wg.Wait()
		t.Fatalf("requests while probe in flight = %d, want 7 (one probe only)", got)
	}
	close(releaseProbe)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("worker %d: %v", i, err)
		}
	}
	sleepMu.Lock()
	gotWaits := append([]time.Duration(nil), waits...)
	sleepMu.Unlock()
	if len(gotWaits) != 1 || gotWaits[0] != inRunDefaultCool {
		t.Fatalf("sleep calls = %v; want one wait of %v", gotWaits, inRunDefaultCool)
	}
	if left, _ := RetryBudgetLeft(board); left != BoardRetryBudget-inRunDefaultCool {
		t.Errorf("board budget left %v; want %v (deducted once)", left, BoardRetryBudget-inRunDefaultCool)
	}
	if left, _ := RunRetryBudgetLeft(run); left != runBefore-inRunDefaultCool {
		t.Errorf("run budget left %v; want %v (deducted once)", left, runBefore-inRunDefaultCool)
	}
}

// When the elected cooldown lease holder lacks retry budget, it refuses without
// sleeping or clearing e.until, waking waiting followers so a funded follower
// acquires the lease for the remaining window.
func TestInRunCooldownLeaderWithoutBudgetHandsOffToFollower(t *testing.T) {
	clk := &fakeClock{t: t0}
	waits := clockedWait(t, clk)
	noJitter(t)
	f := newFakeHosts(func(_ string, n int) srctest.Reply {
		if n == 1 {
			return retryAfterReply("35")
		}
		return ok200
	})
	run, th := coolRun(clk)
	wantWhy(t, getFrom(boardCtx(run), f, "gh.test"), "")

	poor := WithRetryBudget(run, 10*time.Second)
	rich := boardCtx(run)
	rl := wantWhy(t, getFrom(poor, f, "gh.test"), "the board's retry budget is spent")
	if !rl.noRequest {
		t.Fatal("poor caller refusal had noRequest=false")
	}
	if e := th.hosts["gh.test"]; e == nil || !e.cooling || !clk.now().Before(e.until) || e.coolingWait != nil {
		t.Fatalf("cooldown state after budget refusal: %+v; want intact e.until and nil coolingWait", e)
	}
	if err := getFrom(rich, f, "gh.test"); err != nil {
		t.Fatalf("funded follower after handoff: %v", err)
	}
	if got := *waits; len(got) != 1 || got[0] != 35*time.Second {
		t.Fatalf("waits = %v; want [35s]", got)
	}
	if left, _ := RetryBudgetLeft(rich); left != BoardRetryBudget-35*time.Second {
		t.Errorf("funded follower budget left %v; want %v", left, BoardRetryBudget-35*time.Second)
	}
}

// When a caller is sleeping inside coolWait (and a second caller is waiting on
// e.coolingWait), a concurrent 429 that transitions the host to hostBlocked
// cancels the sleep immediately so both callers return a rate-limit refusal
// within milliseconds rather than waiting out the cooldown timer.
func TestCoolWaitInterruptedImmediatelyOnHostBlocked(t *testing.T) {
	clk := &fakeClock{t: t0}
	noJitter(t)
	f := newFakeHosts(func(string, int) srctest.Reply { return ok200 })
	run, th := coolRun(clk)

	// Worker A puts the host into a 30s in-run cooldown.
	th.limitedBy("gh.test", admitTicket{}, &RateLimitedError{ra: 30 * time.Second, hasRA: true})

	oldSleep := sleep
	t.Cleanup(func() { sleep = oldSleep })
	leaderInSleep := make(chan struct{})
	sleep = func(ctx context.Context, d time.Duration) error {
		close(leaderInSleep)
		return Sleep(ctx, d)
	}

	watch := WatchHost(run, "gh.test")
	leaderDone := make(chan error, 1)
	followerDone := make(chan error, 1)
	go func() { leaderDone <- getFrom(boardCtx(run), f, "gh.test") }()
	<-leaderInSleep
	go func() { followerDone <- getFrom(boardCtx(run), f, "gh.test") }()
	time.Sleep(15 * time.Millisecond)

	// Worker B finishes with a 2h Retry-After in the same epoch.
	start := time.Now()
	th.limitedBy("gh.test", admitTicket{}, &RateLimitedError{ra: 2 * time.Hour, hasRA: true})

	select {
	case <-watch:
	case <-time.After(time.Second):
		t.Fatal("WatchHost did not close on hostBlocked")
	}

	for name, ch := range map[string]chan error{"leader": leaderDone, "follower": followerDone} {
		select {
		case err := <-ch:
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Errorf("%s took %v after hostBlocked; want immediate wakeup", name, elapsed)
			}
			rl := wantWhy(t, err, "asked to retry after 2h0m0s, over the 2m0s a run waits")
			if !rl.noRequest {
				t.Errorf("%s refusal had noRequest=false", name)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s did not return after hostBlocked", name)
		}
	}

	if got := f.count("gh.test"); got != 0 {
		t.Errorf("sent %d requests after block, want 0", got)
	}
}

// AdmitHost sleeping in coolWait is also interrupted immediately when a
// concurrent 429 blocks the host.
func TestAdmitHostCoolWaitInterruptedImmediatelyOnHostBlocked(t *testing.T) {
	clk := &fakeClock{t: t0}
	noJitter(t)
	run, th := coolRun(clk)
	th.limitedBy("gh.test", admitTicket{}, &RateLimitedError{ra: 30 * time.Second, hasRA: true})

	oldSleep := sleep
	t.Cleanup(func() { sleep = oldSleep })
	inSleep := make(chan struct{})
	sleep = func(ctx context.Context, d time.Duration) error {
		close(inSleep)
		return Sleep(ctx, d)
	}

	done := make(chan error, 1)
	go func() { done <- AdmitHost(boardCtx(run), "gh.test", "GET", hostURL("gh.test")) }()
	<-inSleep

	start := time.Now()
	th.limitedBy("gh.test", admitTicket{}, &RateLimitedError{ra: 2 * time.Hour, hasRA: true})

	select {
	case err := <-done:
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("AdmitHost took %v after hostBlocked; want immediate wakeup", elapsed)
		}
		rl := wantWhy(t, err, "asked to retry after 2h0m0s, over the 2m0s a run waits")
		if !rl.noRequest {
			t.Errorf("AdmitHost refusal had noRequest=false")
		}
	case <-time.After(time.Second):
		t.Fatal("AdmitHost did not wake when host transitioned to hostBlocked")
	}
}
