package srcutil

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
)

type stubDoerFunc func(ctx context.Context, req *http.Request) (*http.Response, error)

func (f stubDoerFunc) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	return f(ctx, req)
}

func httpResp(req *http.Request, status int, body string, hdr http.Header) *http.Response {
	if hdr == nil {
		hdr = http.Header{}
	}
	return &http.Response{
		StatusCode: status,
		Header:     hdr,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func TestThrottledDoerNilSafety(t *testing.T) {
	th := NewHostThrottle(nil, nil)
	if got := NewThrottledDoer(nil, th); got != nil {
		t.Fatalf("NewThrottledDoer(nil, th) = %#v, want nil", got)
	}
	base := stubDoerFunc(func(_ context.Context, req *http.Request) (*http.Response, error) {
		return httpResp(req, http.StatusOK, "ok", nil), nil
	})
	if got := NewThrottledDoer(base, nil); got == nil {
		t.Fatal("NewThrottledDoer(base, nil) returned nil")
	}
}

func TestThrottledDoerBlocksActiveCooldownZeroNetworkCalls(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	th := NewHostThrottle(map[string]HostCooldown{
		"api.example.com": {Runs: 1, Last: t0.Add(-5 * time.Minute), Until: t0.Add(time.Hour)},
	}, func() time.Time { return t0 })

	var calls atomic.Int32
	base := stubDoerFunc(func(_ context.Context, req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return httpResp(req, http.StatusOK, "ok", nil), nil
	})
	d := NewThrottledDoer(base, th)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.example.com/jobs", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := d.Do(context.Background(), req)
	if resp != nil {
		resp.Body.Close()
		t.Fatalf("expected nil response on active cooldown, got status %d", resp.StatusCode)
	}
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	var rl *RateLimitedError
	if !errors.As(err, &rl) || !rl.noRequest {
		t.Fatalf("expected *RateLimitedError with noRequest=true, got %#v", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("network calls = %d, want 0", got)
	}
}

func TestThrottledDoerRecords429AndRetryAfter(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	th := NewHostThrottle(nil, func() time.Time { return t0 })

	var calls atomic.Int32
	base := stubDoerFunc(func(_ context.Context, req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return httpResp(req, http.StatusTooManyRequests, "slow down", http.Header{
			"Retry-After": {"3600"},
		}), nil
	})
	d := NewThrottledDoer(base, th)

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.example.com/v1/jobs", nil)
	resp, err := d.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("first Do returned err = %v, want (429 resp, nil)", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", resp.StatusCode)
	}

	cds := th.Cooldowns()
	c, ok := cds["api.example.com"]
	if !ok {
		t.Fatalf("cooldown missing api.example.com: %+v", cds)
	}
	if c.Runs != 1 {
		t.Errorf("Runs = %d, want 1", c.Runs)
	}
	if wantUntil := t0.Add(time.Hour); !c.Until.Equal(wantUntil) {
		t.Errorf("Until = %v, want %v", c.Until, wantUntil)
	}

	// Subsequent request in same run is blocked immediately with zero network calls.
	req2, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.example.com/v1/other", nil)
	resp2, err := d.Do(context.Background(), req2)
	if resp2 != nil {
		resp2.Body.Close()
		t.Fatalf("expected nil response when blocked, got %d", resp2.StatusCode)
	}
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("second Do err = %v, want ErrRateLimited", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("total network calls = %d, want 1", got)
	}
}

func TestThrottledDoerRobotsAndKeepHostProbeInconclusive(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	// Expired cooldown: host is due for a probe.
	th := NewHostThrottle(map[string]HostCooldown{
		"acme.example": {Runs: 1, Last: t0.Add(-2 * time.Hour)},
	}, func() time.Time { return t0 })
	th.markSilent("acme.example")

	base := stubDoerFunc(func(_ context.Context, req *http.Request) (*http.Response, error) {
		return httpResp(req, http.StatusOK, "ok", nil), nil
	})
	d := NewThrottledDoer(base, th)

	// 1. /robots.txt 200 clears silent but does NOT clear the cooldown/probe state.
	reqRobots, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://acme.example/robots.txt", nil)
	resp, err := d.Do(context.Background(), reqRobots)
	if err != nil {
		t.Fatalf("/robots.txt Do failed: %v", err)
	}
	resp.Body.Close()
	if hostSilent(WithHostThrottle(context.Background(), th), "acme.example") {
		t.Error("/robots.txt 200 should clear silent")
	}
	if _, ok := th.Cooldowns()["acme.example"]; !ok {
		t.Fatal("/robots.txt 200 prematurely cleared cooldown")
	}

	// 2. WithKeepHostProbe 200 also leaves cooldown intact.
	keepCtx := WithKeepHostProbe(context.Background())
	reqKeep, _ := http.NewRequestWithContext(keepCtx, http.MethodPost, "https://acme.example/mcp", nil)
	resp, err = d.Do(keepCtx, reqKeep)
	if err != nil {
		t.Fatalf("keepHostProbe Do failed: %v", err)
	}
	resp.Body.Close()
	if _, ok := th.Cooldowns()["acme.example"]; !ok {
		t.Fatal("keepHostProbe 200 prematurely cleared cooldown")
	}

	// 3. Normal 2xx response clears the cooldown.
	reqReal, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://acme.example/jobs", nil)
	resp, err = d.Do(context.Background(), reqReal)
	if err != nil {
		t.Fatalf("real Do failed: %v", err)
	}
	resp.Body.Close()
	if cds := th.Cooldowns(); len(cds) != 0 {
		t.Fatalf("expected cooldown cleared after 200, got %+v", cds)
	}
}

func TestThrottledDoerProbeFailureAndInconclusiveStatuses(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	th := NewHostThrottle(map[string]HostCooldown{
		"probe.example": {Runs: 1, Last: t0.Add(-2 * time.Hour)},
	}, func() time.Time { return t0 })

	var calls atomic.Int32
	base := stubDoerFunc(func(_ context.Context, req *http.Request) (*http.Response, error) {
		n := calls.Add(1)
		switch n {
		case 1:
			return httpResp(req, http.StatusNotFound, "not found", nil), nil
		case 2:
			return nil, errors.New("temporary dial error")
		default:
			return httpResp(req, http.StatusTooManyRequests, "still limited", nil), nil
		}
	})
	d := NewThrottledDoer(base, th)

	// 404 is inconclusive: probe settles, cooldown remains Runs=1, host still probeable.
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://probe.example/missing", nil)
	resp, err := d.Do(context.Background(), req)
	if err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("404 attempt: resp=%v err=%v", resp, err)
	}
	resp.Body.Close()
	if c := th.Cooldowns()["probe.example"]; c.Runs != 1 {
		t.Fatalf("after 404 Runs = %d, want 1", c.Runs)
	}

	// Transport error is inconclusive: probe settles, cooldown remains Runs=1.
	req2, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://probe.example/err", nil)
	if _, err := d.Do(context.Background(), req2); err == nil {
		t.Fatal("expected transport error")
	}
	if c := th.Cooldowns()["probe.example"]; c.Runs != 1 {
		t.Fatalf("after transport error Runs = %d, want 1", c.Runs)
	}

	// 429 on probe increments Runs to 2 and blocks subsequent requests for the run.
	req3, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://probe.example/jobs", nil)
	resp3, err := d.Do(context.Background(), req3)
	if err != nil || resp3.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("probe 429 attempt: resp=%v err=%v", resp3, err)
	}
	resp3.Body.Close()
	if c := th.Cooldowns()["probe.example"]; c.Runs != 2 {
		t.Fatalf("after probe 429 Runs = %d, want 2", c.Runs)
	}

	req4, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://probe.example/jobs2", nil)
	if _, err := d.Do(context.Background(), req4); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("after probe 429 block: err = %v, want ErrRateLimited", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("network calls = %d, want 3", got)
	}
}

func TestThrottledDoerFetchXNoDoubleCountAndNoPrematureCooldown(t *testing.T) {
	oldSleep := sleep
	sleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { sleep = oldSleep })

	t.Run("intermediate 429 retry then 200 does not trigger premature cooldown", func(t *testing.T) {
		t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
		th := NewHostThrottle(nil, func() time.Time { return t0 })
		var calls atomic.Int32
		base := stubDoerFunc(func(_ context.Context, req *http.Request) (*http.Response, error) {
			if calls.Add(1) <= 2 {
				return httpResp(req, http.StatusTooManyRequests, "retry", http.Header{"Retry-After": {"1"}}), nil
			}
			return httpResp(req, http.StatusOK, `{"ok":true}`, nil), nil
		})
		d := NewThrottledDoer(base, th)

		body, err := GetBodyLimit(context.Background(), d, "https://himalayas.app/jobs/api", "application/json", 1024)
		if err != nil {
			t.Fatalf("GetBodyLimit failed: %v", err)
		}
		if string(body) != `{"ok":true}` {
			t.Fatalf("body = %q", string(body))
		}
		if got := calls.Load(); got != 3 {
			t.Fatalf("attempts = %d, want 3", got)
		}
		if cds := th.Cooldowns(); len(cds) != 0 {
			t.Fatalf("intermediate 429 retries left cooldown behind: %+v", cds)
		}
	})

	t.Run("exhausted 429 increments Runs once without ctx throttle and with ctx throttle", func(t *testing.T) {
		for _, withCtxThrottle := range []bool{false, true} {
			t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
			th := NewHostThrottle(nil, func() time.Time { return t0 })
			var calls atomic.Int32
			base := stubDoerFunc(func(_ context.Context, req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return httpResp(req, http.StatusTooManyRequests, "limited", http.Header{"Retry-After": {"3600"}}), nil
			})
			d := NewThrottledDoer(base, th)

			ctx := context.Background()
			if withCtxThrottle {
				ctx = WithHostThrottle(ctx, th)
			}
			_, err := GetBodyLimit(ctx, d, "https://freehire.me/api/v1/jobs/search", "application/json", 1024)
			if !errors.Is(err, ErrRateLimited) {
				t.Fatalf("withCtx=%v: err = %v, want ErrRateLimited", withCtxThrottle, err)
			}
			c, ok := th.Cooldowns()["freehire.me"]
			if !ok || c.Runs != 1 {
				t.Fatalf("withCtx=%v: cooldown = %+v (ok=%v), want Runs=1", withCtxThrottle, c, ok)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("withCtx=%v: calls = %d, want 1", withCtxThrottle, got)
			}
		}
	})

	t.Run("expired cooldown probe via fetchX sends exactly one attempt", func(t *testing.T) {
		t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
		th := NewHostThrottle(map[string]HostCooldown{
			"freehire.me": {Runs: 1, Last: t0.Add(-2 * time.Hour)},
		}, func() time.Time { return t0 })
		var calls atomic.Int32
		base := stubDoerFunc(func(_ context.Context, req *http.Request) (*http.Response, error) {
			calls.Add(1)
			return httpResp(req, http.StatusTooManyRequests, "still limited", http.Header{"Retry-After": {"1"}}), nil
		})
		d := NewThrottledDoer(base, th)

		_, err := GetBodyLimit(context.Background(), d, "https://freehire.me/api/v1/jobs/search", "application/json", 1024)
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("err = %v, want ErrRateLimited", err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("probe attempts = %d, want 1 (no full retry budget)", got)
		}
		if c := th.Cooldowns()["freehire.me"]; c.Runs != 2 {
			t.Fatalf("Runs = %d, want 2", c.Runs)
		}
	})

	t.Run("KeyDoer wrapping ThrottledDoer is detected by fetchX without double-counting", func(t *testing.T) {
		t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
		th := NewHostThrottle(nil, func() time.Time { return t0 })
		var calls atomic.Int32
		base := stubDoerFunc(func(_ context.Context, req *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				return httpResp(req, http.StatusTooManyRequests, "retry", http.Header{"Retry-After": {"1"}}), nil
			}
			return httpResp(req, http.StatusOK, `{"ok":true}`, nil), nil
		})
		var d egress.Doer = NewKeyDoer(KeyDoerConfig{
			Inner:      NewThrottledDoer(base, th),
			Name:       "test",
			Host:       "api.example.com",
			PathPrefix: "/v1/",
		})

		_, err := GetBodyLimit(context.Background(), d, "https://api.example.com/v1/jobs", "application/json", 1024)
		if err != nil {
			t.Fatalf("GetBodyLimit through KeyDoer+ThrottledDoer failed: %v", err)
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("calls = %d, want 2", got)
		}
		if cds := th.Cooldowns(); len(cds) != 0 {
			t.Fatalf("unexpected cooldown after retry recovery: %+v", cds)
		}
	})
}
