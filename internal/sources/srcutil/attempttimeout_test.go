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
)

func TestNewAttemptTimeoutDoerNilAndNonPositive(t *testing.T) {
	if got := NewAttemptTimeoutDoer(nil, time.Second, nil); got != nil {
		t.Fatalf("nil next: got %v, want nil", got)
	}
	base := funcDoer(func(_ context.Context, req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
	})
	for _, timeout := range []time.Duration{0, -time.Second} {
		got := NewAttemptTimeoutDoer(base, timeout, nil)
		if got == nil {
			t.Fatalf("timeout %s: got nil", timeout)
		}
		if _, ok := got.(*attemptTimeoutDoer); ok {
			t.Fatalf("timeout %s: wrapped in attemptTimeoutDoer, want base unchanged", timeout)
		}
	}
}

func TestAttemptTimeoutDoerAbortsHungHeaders(t *testing.T) {
	var attempts atomic.Int32
	var onTimeoutCalls atomic.Int32
	var retryWaits atomic.Int32
	t.Cleanup(SetWaitForTest(func(ctx context.Context, _ time.Duration) error {
		retryWaits.Add(1)
		return ctx.Err()
	}))

	base := funcDoer(func(ctx context.Context, _ *http.Request) (*http.Response, error) {
		attempts.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	})

	fetchCtx, cancelFetch := context.WithCancel(WithRetryBudget(context.Background(), BoardRetryBudget))
	defer cancelFetch()
	td := NewAttemptTimeoutDoer(base, 30*time.Millisecond, func() {
		onTimeoutCalls.Add(1)
		cancelFetch()
	})

	start := time.Now()
	_, err := GetExchange(fetchCtx, td, "https://hung.example/jobs", nil, "", 1024, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("took %s, expected fast timeout", time.Since(start))
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1 (no transport retry after attempt timeout)", got)
	}
	if got := onTimeoutCalls.Load(); got != 1 {
		t.Fatalf("onTimeout calls = %d, want 1", got)
	}
	if got := retryWaits.Load(); got != 0 {
		t.Fatalf("retry sleeps = %d, want 0", got)
	}
}

type blockingBody struct {
	ctx context.Context
}

func (b *blockingBody) Read(_ []byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *blockingBody) Close() error { return nil }

func TestAttemptTimeoutDoerAbortsSlowBodyRead(t *testing.T) {
	var attempts atomic.Int32
	var onTimeoutCalls atomic.Int32
	var retryWaits atomic.Int32
	t.Cleanup(SetWaitForTest(func(ctx context.Context, _ time.Duration) error {
		retryWaits.Add(1)
		return ctx.Err()
	}))

	base := funcDoer(func(ctx context.Context, req *http.Request) (*http.Response, error) {
		attempts.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       &blockingBody{ctx: ctx},
			Request:    req,
		}, nil
	})

	fetchCtx, cancelFetch := context.WithCancel(WithRetryBudget(context.Background(), BoardRetryBudget))
	defer cancelFetch()
	td := NewAttemptTimeoutDoer(base, 30*time.Millisecond, func() {
		onTimeoutCalls.Add(1)
		cancelFetch()
	})

	start := time.Now()
	_, err := GetExchange(fetchCtx, td, "https://slowbody.example/jobs", nil, "", 1024, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("took %s, expected fast timeout", time.Since(start))
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1 (no transport retry after body timeout)", got)
	}
	if got := onTimeoutCalls.Load(); got != 1 {
		t.Fatalf("onTimeout calls = %d, want 1", got)
	}
	if got := retryWaits.Load(); got != 0 {
		t.Fatalf("retry sleeps = %d, want 0", got)
	}
}

func TestAttemptTimeoutDoerDoesNotAbort429RetrySleep(t *testing.T) {
	var waits []time.Duration
	t.Cleanup(SetWaitForTest(func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		// Sleep longer than the 25ms per-attempt timeout to prove the retry
		// sleep runs under the parent context rather than the attempt timer.
		timer := time.NewTimer(60 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}))

	var attempts atomic.Int32
	base := funcDoer(func(_ context.Context, req *http.Request) (*http.Response, error) {
		if attempts.Add(1) == 1 {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Retry-After": {"20"}},
				Body:       io.NopCloser(strings.NewReader("slow down")),
				Request:    req,
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
			Request:    req,
		}, nil
	})

	fetchCtx, cancelFetch := context.WithCancel(WithRetryBudget(context.Background(), BoardRetryBudget))
	defer cancelFetch()
	td := NewAttemptTimeoutDoer(base, 25*time.Millisecond, cancelFetch)

	x, err := GetExchange(fetchCtx, td, "https://retry429.example/jobs", nil, "", 1024, nil)
	if err != nil {
		t.Fatalf("GetExchange: %v", err)
	}
	if string(x.Body) != `{"ok":true}` {
		t.Fatalf("body = %q", x.Body)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}
	if len(waits) != 1 || waits[0] != 20*time.Second {
		t.Fatalf("waits = %v, want [20s]", waits)
	}
}

func TestAttemptTimeoutDoerPersistent429RecordsHostThrottleCooldown(t *testing.T) {
	var waits []time.Duration
	t.Cleanup(SetWaitForTest(func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		timer := time.NewTimer(50 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}))

	fixedNow := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	th := NewHostThrottle(nil, func() time.Time { return fixedNow })
	base := funcDoer(func(_ context.Context, req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Retry-After": {"20"}},
			Body:       io.NopCloser(strings.NewReader("still limited")),
			Request:    req,
		}, nil
	})

	ctx := WithHostThrottle(WithRetryBudget(context.Background(), 25*time.Second), th)
	fetchCtx, cancelFetch := context.WithCancel(ctx)
	defer cancelFetch()
	td := NewAttemptTimeoutDoer(base, 25*time.Millisecond, cancelFetch)

	_, err := GetExchange(fetchCtx, td, "https://limited.example/jobs", nil, "", 1024, nil)
	var rl *RateLimitedError
	if !errors.As(err, &rl) {
		t.Fatalf("err = %v, want *RateLimitedError", err)
	}
	if len(waits) != 1 || waits[0] != 20*time.Second {
		t.Fatalf("waits = %v, want [20s]", waits)
	}
	if _, ok := th.Cooldowns()["limited.example"]; !ok {
		t.Fatalf("HostThrottle missing limited.example cooldown: %+v", th.Cooldowns())
	}
}
