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
	if p.Every() != time.Second {
		t.Fatalf("a 429 outside the family slowed it to %s", p.Every())
	}
	wantSteps := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}
	for i, want := range wantSteps {
		familyLimited(ctx, "a.wd5.myworkdayjobs.com")
		if p.Every() != want || p.Slowed() != i+1 {
			t.Fatalf("after %d 429(s): every %s slowed %d; want %s and %d", i+1, p.Every(), p.Slowed(), want, i+1)
		}
	}
	// Further 429s stay clamped at maxFamilyPaceEvery (16s) without incrementing Slowed.
	for range 5 {
		familyLimited(ctx, "b.wd1.myworkdayjobs.com")
	}
	if p.Every() != maxFamilyPaceEvery || p.Slowed() != len(wantSteps) {
		t.Fatalf("past the bound: every %s slowed %d; want %s and %d", p.Every(), p.Slowed(), maxFamilyPaceEvery, len(wantSteps))
	}
	// A zero or negative start cannot turn the pace off.
	if q := NewFamilyPace("Workday", 0); q.Every() <= 0 {
		t.Fatalf("zero start gave every %s", q.Every())
	}
	if q := NewFamilyPace("Workday", -time.Second); q.Every() <= 0 {
		t.Fatalf("negative start gave every %s", q.Every())
	}
}

func TestFamilyPaceAIMDRecoveryAndRobotsExclusion(t *testing.T) {
	recordWaits(t)
	p := NewFamilyPace("Workday", FamilyPaceEvery)
	ctx := p.With(context.Background())

	// Double up to 16s.
	for range 4 {
		familyLimited(ctx, "a.wd5.myworkdayjobs.com")
	}
	if p.Every() != 16*time.Second {
		t.Fatalf("every %s, want 16s", p.Every())
	}

	// Fewer than familyPaceRecoverThreshold consecutive 200s do not step down yet.
	d := statusSeq(200)
	var v struct{}
	for range familyPaceRecoverThreshold - 1 {
		if err := DoJSON(ctx, d, "GET", "https://a.wd5.myworkdayjobs.com/wday/cxs/a/b/jobs", nil, nil, &v); err != nil {
			t.Fatal(err)
		}
	}
	if p.Every() != 16*time.Second {
		t.Fatalf("stepped down early to %s after %d 200s", p.Every(), familyPaceRecoverThreshold-1)
	}

	// A /robots.txt 200 must NOT advance the recovery streak or reduce the gap.
	for range familyPaceRecoverThreshold * 2 {
		if _, err := GetBody(ctx, d, "https://a.wd5.myworkdayjobs.com/robots.txt"); err != nil {
			t.Fatal(err)
		}
	}
	if p.Every() != 16*time.Second {
		t.Fatalf("/robots.txt 200s triggered AIMD recovery to %s", p.Every())
	}

	// One more real API 200 completes the streak and reduces additively to 15s.
	if err := DoJSON(ctx, d, "GET", "https://b.wd1.myworkdayjobs.com/wday/cxs/b/c/jobs", nil, nil, &v); err != nil {
		t.Fatal(err)
	}
	if p.Every() != 15*time.Second {
		t.Fatalf("after %d consecutive 200s: every %s, want 15s", familyPaceRecoverThreshold, p.Every())
	}

	// A 429 resets the streak and doubles back toward the 16s ceiling.
	familyAnswered(ctx, "a.wd5.myworkdayjobs.com")
	familyLimited(ctx, "a.wd5.myworkdayjobs.com")
	if p.Every() != 16*time.Second {
		t.Fatalf("after 429 at 15s: every %s, want 16s", p.Every())
	}

	// Sustained 200s step down additively all the way back to FamilyPaceEvery (1s) and stop there.
	for want := 15 * time.Second; want >= FamilyPaceEvery; want -= familyPaceRecoverStep {
		for range familyPaceRecoverThreshold {
			if err := DoJSON(ctx, d, "GET", "https://a.wd5.myworkdayjobs.com/wday/cxs/a/b/jobs", nil, nil, &v); err != nil {
				t.Fatal(err)
			}
		}
		if p.Every() != want {
			t.Fatalf("every %s, want %s", p.Every(), want)
		}
	}
	// Extra 200s never drop below FamilyPaceEvery.
	for range familyPaceRecoverThreshold * 2 {
		if err := DoJSON(ctx, d, "GET", "https://a.wd5.myworkdayjobs.com/wday/cxs/a/b/jobs", nil, nil, &v); err != nil {
			t.Fatal(err)
		}
	}
	if p.Every() != FamilyPaceEvery {
		t.Fatalf("every %s dropped below floor %s", p.Every(), FamilyPaceEvery)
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
