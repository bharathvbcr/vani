package srcutil

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestDetailStepConcurrentOverlapAndOrderedCommit(t *testing.T) {
	const n = 12
	var cur, peak atomic.Int32
	pl := DetailPlan{New: n}
	for i := range n {
		pl.Fetch = append(pl.Fetch, i)
	}
	var acceptedOrder []int
	d := DetailStep{
		Rows: n, Plan: pl, CanDefer: true,
		Fetch: func(_ context.Context, i int) (*posting.Posting, error) {
			c := cur.Add(1)
			for {
				p := peak.Load()
				if c <= p || peak.CompareAndSwap(p, c) {
					break
				}
			}
			// Reverse latency so higher indices finish first (out-of-order responses).
			time.Sleep(time.Duration(n-i) * 4 * time.Millisecond)
			cur.Add(-1)
			return &posting.Posting{Key: posting.Key(fmt.Sprintf("k-%d", i))}, nil
		},
		Reuse: func(i int) posting.Posting { return posting.Posting{Key: posting.Key(fmt.Sprintf("r-%d", i))} },
		Accepted: func(idx, row int, p posting.Posting) error {
			acceptedOrder = append(acceptedOrder, row)
			return nil
		},
	}
	res, err := d.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if peak.Load() < 2 {
		t.Fatalf("expected concurrent overlap in DetailStep.Run, got peak=%d", peak.Load())
	}
	if peak.Load() > maxDetailWorkers {
		t.Fatalf("peak=%d exceeded maxDetailWorkers=%d", peak.Load(), maxDetailWorkers)
	}
	if res.Fetched != n {
		t.Fatalf("Fetched = %d, want %d", res.Fetched, n)
	}
	for i := range n {
		if acceptedOrder[i] != i {
			t.Fatalf("Accepted called out of order: %v", acceptedOrder)
		}
		if res.Slots[i] == nil || res.Slots[i].Key != posting.Key(fmt.Sprintf("k-%d", i)) {
			t.Fatalf("slot %d = %v", i, res.Slots[i])
		}
	}
}

func TestPacerConcurrentSafety(t *testing.T) {
	var calls atomic.Int32
	p := &Pacer{
		Every:  time.Millisecond,
		Budget: 50 * time.Millisecond,
		Sleep: func(ctx context.Context, d time.Duration) error {
			calls.Add(1)
			return nil
		},
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.Wait(context.Background()); err != nil {
				t.Errorf("Wait: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := calls.Load(); got != 15 {
		t.Fatalf("sleep calls = %d, want 15", got)
	}
}

type clampSpyDoer struct {
	mu           sync.Mutex
	clampedHosts []string
	ctxClamped   []bool
	status       int
}

func (d *clampSpyDoer) ClampHost(host string) {
	d.mu.Lock()
	d.clampedHosts = append(d.clampedHosts, host)
	d.mu.Unlock()
}

func (d *clampSpyDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	// Check whether ctx already carries a clamp of 1 by testing if WithMaxHostConcurrency(ctx, 1) returns the same ctx.
	isClamped := egress.WithMaxHostConcurrency(ctx, 1) == ctx
	d.mu.Lock()
	d.ctxClamped = append(d.ctxClamped, isClamped)
	status := d.status
	if status == 0 {
		status = http.StatusOK
	}
	d.mu.Unlock()
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader([]byte(`{}`))),
		Request:    req,
	}, nil
}

func TestFamilyPaceAndHostThrottleClampEgressConcurrency(t *testing.T) {
	oldSleep := sleep
	sleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { sleep = oldSleep })

	// 1. Slowed Workday FamilyPace clamps another Workday tenant to concurrency 1.
	fp := NewFamilyPace("Workday", FamilyPaceEvery)
	ctx := fp.With(context.Background())

	spy := &clampSpyDoer{status: http.StatusTooManyRequests}
	var out map[string]any
	// First tenant receives 429 -> slows Workday family and calls ClampHost.
	_ = GetJSON(ctx, spy, "https://acme.wd5.myworkdayjobs.com/jobs", &out)
	if fp.Slowed() == 0 {
		t.Fatal("expected FamilyPace to slow after 429")
	}
	spy.mu.Lock()
	clampedCount := len(spy.clampedHosts)
	spy.status = http.StatusOK
	spy.ctxClamped = nil
	spy.mu.Unlock()
	if clampedCount == 0 {
		t.Fatal("expected ClampHost to be called on 429")
	}

	// Second Workday tenant must be sent with egress.WithMaxHostConcurrency(ctx, 1).
	if err := GetJSON(ctx, spy, "https://nvidia.wd5.myworkdayjobs.com/jobs", &out); err != nil {
		t.Fatal(err)
	}
	spy.mu.Lock()
	gotClamped := append([]bool(nil), spy.ctxClamped...)
	spy.mu.Unlock()
	if len(gotClamped) != 1 || !gotClamped[0] {
		t.Fatalf("expected slowed Workday tenant request to be clamped to concurrency 1, got %v", gotClamped)
	}

	// Unrelated host outside Workday family is NOT clamped.
	spy.mu.Lock()
	spy.ctxClamped = nil
	spy.mu.Unlock()
	if err := GetJSON(ctx, spy, "https://boards.greenhouse.io/acme", &out); err != nil {
		t.Fatal(err)
	}
	spy.mu.Lock()
	gotClamped = append([]bool(nil), spy.ctxClamped...)
	spy.mu.Unlock()
	if len(gotClamped) != 1 || gotClamped[0] {
		t.Fatalf("non-family host should not be clamped, got %v", gotClamped)
	}

	// 2. HostThrottle in probe state clamps the probed host to concurrency 1.
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	th := NewHostThrottle(map[string]HostCooldown{
		"api.example.com": {Runs: 1, Last: at.Add(-time.Hour)},
	}, func() time.Time { return at })
	tctx := WithHostThrottle(context.Background(), th)
	spy.mu.Lock()
	spy.ctxClamped = nil
	spy.mu.Unlock()
	if err := GetJSON(tctx, spy, "https://api.example.com/jobs", &out); err != nil {
		t.Fatal(err)
	}
	spy.mu.Lock()
	gotClamped = append([]bool(nil), spy.ctxClamped...)
	spy.mu.Unlock()
	if len(gotClamped) != 1 || !gotClamped[0] {
		t.Fatalf("expected HostThrottle probe request to be clamped to concurrency 1, got %v", gotClamped)
	}
}
