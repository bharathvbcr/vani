package srcutil

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

// statusSeq answers its requests with codes in turn, then the last one.
func statusSeq(codes ...int) *srctest.Doer {
	n := 0
	return srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		c := codes[min(n, len(codes)-1)]
		n++
		return srctest.Reply{Status: c, Body: []byte(`{}`)}, true
	})
}

// recordWaits replaces the wait and the clock for one test: waits are
// recorded, not taken, and the clock stands still.
func recordWaits(t *testing.T) *[]time.Duration {
	t.Helper()
	var got []time.Duration
	oldSleep, oldNow := sleep, now
	at := time.Date(2026, 12, 3, 22, 46, 0, 0, time.UTC)
	sleep = func(ctx context.Context, d time.Duration) error {
		got = append(got, d)
		return ctx.Err()
	}
	now = func() time.Time { return at }
	t.Cleanup(func() { sleep, now = oldSleep, oldNow })
	return &got
}

func TestFamilyPaceSpacesTheFamilysHostsAsOne(t *testing.T) {
	waits := recordWaits(t)
	p := NewFamilyPace("Workday", time.Second)
	ctx := p.With(context.Background())
	for _, h := range []string{"a.wd5.myworkdayjobs.com", "b.wd1.myworkdayjobs.com", "wd1.myworkdaysite.com", "a.wd5.myworkdayjobs.com"} {
		if err := paceFamily(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	want := []time.Duration{0, time.Second, 2 * time.Second, 3 * time.Second}
	if len(*waits) != len(want) {
		t.Fatalf("waits %v, want %v", *waits, want)
	}
	for i := range want {
		if (*waits)[i] != want[i] {
			t.Fatalf("waits %v, want %v", *waits, want)
		}
	}
}

func TestFamilyPaceLeavesOtherHostsAndContextsAlone(t *testing.T) {
	waits := recordWaits(t)
	p := NewFamilyPace("Workday", time.Second)
	ctx := p.With(context.Background())
	for _, h := range []string{"boards-api.greenhouse.io", "careers.example.com", "myworkdayjobs.com", ""} {
		if err := paceFamily(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	// No pace on the context, and a nil pace, pace nothing.
	if err := paceFamily(context.Background(), "a.wd5.myworkdayjobs.com"); err != nil {
		t.Fatal(err)
	}
	var nilPace *FamilyPace
	if got := nilPace.With(context.Background()); got != context.Background() {
		t.Fatal("a nil pace changed the context")
	}
	familyLimited(context.Background(), "a.wd5.myworkdayjobs.com") // no pace: no panic, no effect
	if len(*waits) != 0 {
		t.Fatalf("waits %v for hosts outside the family", *waits)
	}
	if p.Every() != time.Second || p.Slowed() != 0 {
		t.Fatalf("pace changed by other hosts: every %s slowed %d", p.Every(), p.Slowed())
	}
}

func TestFamilyPaceSlowsOnA429UpToItsBound(t *testing.T) {
	recordWaits(t)
	p := NewFamilyPace("Workday", time.Second)
	ctx := p.With(context.Background())
	familyLimited(ctx, "greenhouse.io") // outside the family: no effect
	if p.Every() != time.Second || p.Tripped() {
		t.Fatalf("a 429 outside the family slowed it to %s (tripped %v)", p.Every(), p.Tripped())
	}
	wantEvery := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second}
	for i, want := range wantEvery {
		familyLimited(ctx, "a.wd5.myworkdayjobs.com")
		if p.Every() != want || p.Slowed() != i+1 || p.Tripped() {
			t.Fatalf("after 429 #%d: every %s slowed %d tripped %v; want %s, %d, false",
				i+1, p.Every(), p.Slowed(), p.Tripped(), want, i+1)
		}
	}
	// The 5th consecutive 429 keeps the 10s ceiling and trips the in-run breaker.
	familyLimited(ctx, "b.wd1.myworkdayjobs.com")
	if p.Every() != maxFamilyPaceEvery || p.Slowed() != 4 || !p.Tripped() {
		t.Fatalf("after 5th 429: every %s slowed %d tripped %v; want %s, 4, true",
			p.Every(), p.Slowed(), p.Tripped(), maxFamilyPaceEvery)
	}
	// Further 429s do not widen past maxFamilyPaceEvery or increment Slowed.
	familyLimited(ctx, "c.wd3.myworkdayjobs.com")
	if p.Every() != maxFamilyPaceEvery || p.Slowed() != 4 || !p.Tripped() {
		t.Fatalf("past the bound: every %s slowed %d tripped %v; want %s, 4, true",
			p.Every(), p.Slowed(), p.Tripped(), maxFamilyPaceEvery)
	}
	// A zero or negative start cannot turn the pace off.
	if q := NewFamilyPace("Workday", 0); q.Every() <= 0 {
		t.Fatalf("zero start gave every %s", q.Every())
	}
	if q := NewFamilyPace("Workday", -time.Second); q.Every() <= 0 {
		t.Fatalf("negative start gave every %s", q.Every())
	}
}

func TestFamilyPaceBreakerRefusesWithoutCallingDoer(t *testing.T) {
	waits := recordWaits(t)
	p := NewFamilyPace("Workday", time.Second)
	ctx := p.With(context.Background())

	// Trip the breaker with 5 consecutive 429s across different Workday tenants.
	for _, h := range []string{
		"a.wd1.myworkdayjobs.com",
		"b.wd3.myworkdayjobs.com",
		"c.wd5.myworkdayjobs.com",
		"d.wd12.myworkdayjobs.com",
		"e.wd108.myworkdayjobs.com",
	} {
		familyLimited(ctx, h)
	}
	if !p.Tripped() {
		t.Fatal("breaker did not trip after 5 consecutive 429s")
	}

	// paceFamily itself returns *RateLimitedError with noRequest: true and does not sleep.
	err := paceFamily(ctx, "other.wd5.myworkdayjobs.com")
	var rl *RateLimitedError
	if !errors.As(err, &rl) || !errors.Is(err, ErrRateLimited) || !rl.noRequest {
		t.Fatalf("paceFamily err = %v (%T), want *RateLimitedError with noRequest=true", err, err)
	}
	if len(*waits) != 0 {
		t.Fatalf("tripped breaker waited %v, want no sleep", *waits)
	}

	// DoJSON to any tenant in the tripped family returns *RateLimitedError without calling egress.Doer.Do.
	calls := 0
	d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		calls++
		return srctest.Reply{Status: 200, Body: []byte(`{}`)}, true
	})
	var v struct{}
	err = DoJSON(ctx, d, "GET", "https://f.wd5.myworkdayjobs.com/wday/cxs/f/site/jobs", nil, nil, &v)
	rl = nil
	if !errors.As(err, &rl) || !errors.Is(err, ErrRateLimited) || !rl.noRequest {
		t.Fatalf("DoJSON err = %v, want *RateLimitedError with noRequest=true", err)
	}
	if calls != 0 {
		t.Fatalf("egress.Doer.Do called %d times after breaker tripped, want 0", calls)
	}

	// Once tripped, an in-flight 200 does not untrip the breaker for the remainder of the run.
	familyAnswered(ctx, "a.wd1.myworkdayjobs.com")
	if !p.Tripped() {
		t.Fatal("an intervening 200 untripped an already-tripped breaker")
	}

	// Hosts outside the tripped family are unaffected.
	if err := DoJSON(ctx, d, "GET", "https://boards-api.greenhouse.io/v1/boards/acme/jobs", nil, nil, &v); err != nil {
		t.Fatalf("unrelated host failed when Workday tripped: %v", err)
	}
	if calls != 1 {
		t.Fatalf("unrelated host calls = %d, want 1", calls)
	}
}

func TestFamilyPaceBreakerResetsOn200AndWindowExpiry(t *testing.T) {
	oldSleep, oldNow := sleep, now
	at := time.Date(2026, 12, 3, 22, 46, 0, 0, time.UTC)
	sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	now = func() time.Time { return at }
	t.Cleanup(func() { sleep, now = oldSleep, oldNow })

	p := NewFamilyPace("Workday", time.Second)
	ctx := p.With(context.Background())

	// 4 consecutive 429s, then a real 200 through DoJSON resets the consecutive streak.
	for range 4 {
		familyLimited(ctx, "a.wd5.myworkdayjobs.com")
	}
	if p.Tripped() {
		t.Fatal("tripped after only 4 429s")
	}
	d := statusSeq(200)
	var v struct{}
	if err := DoJSON(ctx, d, "GET", "https://b.wd5.myworkdayjobs.com/wday/cxs/b/site/jobs", nil, nil, &v); err != nil {
		t.Fatalf("200 request failed: %v", err)
	}
	// Another 4 consecutive 429s should still not trip.
	for range 4 {
		familyLimited(ctx, "c.wd5.myworkdayjobs.com")
	}
	if p.Tripped() {
		t.Fatal("tripped after 4 429s following an intervening 200")
	}

	// Advancing past the 60s window expires the 4 earlier 429s, so 4 more do not trip.
	at = at.Add(61 * time.Second)
	for range 4 {
		familyLimited(ctx, "d.wd5.myworkdayjobs.com")
	}
	if p.Tripped() {
		t.Fatal("tripped after window expired")
	}
	// A 5th within the new window trips the breaker.
	familyLimited(ctx, "e.wd5.myworkdayjobs.com")
	if !p.Tripped() {
		t.Fatal("did not trip on 5th consecutive 429 within window")
	}
}

func TestFamilyPaceBreakerConfigurableAndPreservesRetryBudget(t *testing.T) {
	recordWaits(t)
	oldJitter := jitter
	jitter = func(d time.Duration) time.Duration { return d }
	t.Cleanup(func() { jitter = oldJitter })

	run := WithRunRetryBudget(context.Background(), RunRetryBudget)
	famBudget := NewSharedRetryBudget(run, 3*time.Minute, "Workday family")
	p := NewFamilyPace("Workday", time.Second).WithBreaker(3, 30*time.Second)
	ctx := p.With(famBudget.With(run))

	calls := 0
	d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		calls++
		return srctest.Reply{Status: 429, Body: []byte(`{}`)}, true
	})
	var v struct{}
	// First request hits 3 429s (attempts 0, 1, 2): attempt 2 trips the breaker and stops retrying immediately.
	err := DoJSON(ctx, d, "GET", "https://a.wd5.myworkdayjobs.com/wday/cxs/a/site/jobs", nil, nil, &v)
	var rl *RateLimitedError
	if !errors.As(err, &rl) || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("first board err = %v, want *RateLimitedError", err)
	}
	if !p.Tripped() {
		t.Fatal("breaker did not trip at configured threshold 3")
	}
	if calls != 3 {
		t.Fatalf("first board made %d calls, want 3 (stopped on trip)", calls)
	}
	// Retry budget should still have almost all of its 3m left (only 2s + 4s = 6s spent).
	left, ok := RetryBudgetLeft(ctx)
	if !ok || left < 2*time.Minute+50*time.Second {
		t.Fatalf("family retry budget left = %s (ok=%v), want > 2m50s preserved", left, ok)
	}
	// Second board on another tenant sends 0 requests.
	err = DoJSON(ctx, d, "GET", "https://b.wd1.myworkdayjobs.com/wday/cxs/b/site/jobs", nil, nil, &v)
	rl = nil
	if !errors.As(err, &rl) || !rl.noRequest || calls != 3 {
		t.Fatalf("second board: err=%v noRequest=%v calls=%d; want refused unsent at 3 calls", err, rl != nil && rl.noRequest, calls)
	}
}

func TestFamilyPaceWaitEndsWithTheContext(t *testing.T) {
	oldSleep := sleep
	sleep = Sleep // the real wait, so a cancelled context ends it
	t.Cleanup(func() { sleep = oldSleep })
	p := NewFamilyPace("Workday", time.Hour)
	ctx, cancel := context.WithCancel(p.With(context.Background()))
	if err := paceFamily(ctx, "a.wd5.myworkdayjobs.com"); err != nil {
		t.Fatal(err) // the first slot is now
	}
	cancel()
	start := time.Now()
	err := paceFamily(ctx, "a.wd5.myworkdayjobs.com")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want context.Canceled", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("a cancelled wait did not end promptly")
	}
}

// A 429 answered through DoJSON slows the family the request belongs to.
func TestDoJSON429SlowsItsFamily(t *testing.T) {
	recordWaits(t)
	p := NewFamilyPace("Workday", time.Second)
	ctx := p.With(context.Background())
	d := statusSeq(429, 200)
	var v struct{}
	if err := DoJSON(ctx, d, "GET", "https://a.wd5.myworkdayjobs.com/wday/cxs/a/b/jobs", nil, nil, &v); err != nil {
		t.Fatal(err)
	}
	if p.Every() != 2*time.Second || p.Slowed() != 1 {
		t.Fatalf("every %s slowed %d after one 429; want 2s and 1", p.Every(), p.Slowed())
	}
}
