package egress

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMaxIdleConnsPerHostMatchesCeiling(t *testing.T) {
	c, err := New(Config{AllowedHosts: []string{"example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if c.cfg.MaxHostConcurrency != defaultMaxHostConcurrency {
		t.Fatalf("MaxHostConcurrency = %d, want %d", c.cfg.MaxHostConcurrency, defaultMaxHostConcurrency)
	}
	if c.transp.MaxIdleConnsPerHost != defaultMaxHostConcurrency {
		t.Fatalf("MaxIdleConnsPerHost = %d, want %d", c.transp.MaxIdleConnsPerHost, defaultMaxHostConcurrency)
	}
	c2, err := New(Config{AllowedHosts: []string{"example.com"}, MaxHostConcurrency: 6})
	if err != nil {
		t.Fatal(err)
	}
	if c2.transp.MaxIdleConnsPerHost != 6 {
		t.Fatalf("MaxIdleConnsPerHost = %d, want 6", c2.transp.MaxIdleConnsPerHost)
	}
	for name, cfg := range map[string]Config{
		"negative concurrency": {AllowedHosts: []string{"example.com"}, MaxHostConcurrency: -1},
		"huge concurrency":     {AllowedHosts: []string{"example.com"}, MaxHostConcurrency: maxMaxHostConcurrency + 1},
		"negative streak":      {AllowedHosts: []string{"example.com"}, ConcurrencyRampStreak: -1},
		"huge streak":          {AllowedHosts: []string{"example.com"}, ConcurrencyRampStreak: maxConcurrencyRampStreak + 1},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: New accepted invalid config %+v", name, cfg)
		}
	}
}

func TestAIMDRampUpAndBackoffOn429And5xx(t *testing.T) {
	var statusCode atomic.Int32
	statusCode.Store(http.StatusOK)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(statusCode.Load()))
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	dns := &fakeDNS{answers: map[string][]string{"example.com": {publicIP}}}
	c, _ := newTestClient(t, Config{
		AllowedHosts:          []string{"example.com"},
		MaxHostConcurrency:    6,
		ConcurrencyRampStreak: 2,
	}, dns, srv)

	if got := c.HostConcurrencyLimit("example.com"); got != 2 {
		t.Fatalf("initial limit = %d, want 2", got)
	}

	doOne := func() {
		t.Helper()
		resp, err := get(t, c, "https://example.com/")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}

	// Streak of 2 -> limit 3; another 2 -> limit 4; ... up to ceiling 6.
	for want := 3; want <= 6; want++ {
		doOne()
		if got := c.HostConcurrencyLimit("example.com"); got != want-1 {
			t.Fatalf("after 1st of streak: limit = %d, want %d", got, want-1)
		}
		doOne()
		if got := c.HostConcurrencyLimit("example.com"); got != want {
			t.Fatalf("after 2nd of streak: limit = %d, want %d", got, want)
		}
	}
	// Further 200s stay at ceiling 6.
	doOne()
	doOne()
	if got := c.HostConcurrencyLimit("example.com"); got != 6 {
		t.Fatalf("above ceiling: limit = %d, want 6", got)
	}

	// HTTP 429 drops limit immediately to 1.
	statusCode.Store(http.StatusTooManyRequests)
	doOne()
	if got := c.HostConcurrencyLimit("example.com"); got != 1 {
		t.Fatalf("after 429: limit = %d, want 1", got)
	}

	// Ramp back up to 2, then verify 5xx also drops to 1.
	statusCode.Store(http.StatusOK)
	doOne()
	doOne()
	if got := c.HostConcurrencyLimit("example.com"); got != 2 {
		t.Fatalf("after recovery streak: limit = %d, want 2", got)
	}
	statusCode.Store(http.StatusServiceUnavailable)
	doOne()
	if got := c.HostConcurrencyLimit("example.com"); got != 1 {
		t.Fatalf("after 503: limit = %d, want 1", got)
	}
	if inFlight := c.limiter.inFlight("example.com"); inFlight != 0 {
		t.Fatalf("inFlight = %d, want 0", inFlight)
	}
}

func TestAIMDBackoffOnTimeoutAndNoPermitLeak(t *testing.T) {
	unblock := make(chan struct{})
	defer close(unblock)
	var slow atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slow.Load() {
			select {
			case <-unblock:
			case <-r.Context().Done():
			}
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	dns := &fakeDNS{answers: map[string][]string{"example.com": {publicIP}}}
	c, _ := newTestClient(t, Config{
		AllowedHosts:          []string{"example.com"},
		Timeout:               80 * time.Millisecond,
		MaxHostConcurrency:    6,
		ConcurrencyRampStreak: 1,
	}, dns, srv)

	// Ramp up to 4.
	for range 2 {
		resp, err := get(t, c, "https://example.com/")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	if got := c.HostConcurrencyLimit("example.com"); got != 4 {
		t.Fatalf("limit = %d, want 4", got)
	}

	// Trigger timeout -> drops to 1 and releases permit.
	slow.Store(true)
	_, err := get(t, c, "https://example.com/")
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if got := c.HostConcurrencyLimit("example.com"); got != 1 {
		t.Fatalf("after timeout: limit = %d, want 1", got)
	}
	if inFlight := c.limiter.inFlight("example.com"); inFlight != 0 {
		t.Fatalf("inFlight after timeout = %d, want 0", inFlight)
	}
}

func TestNoPermitLeakOnCanceledContextAndBodyErrors(t *testing.T) {
	gate := make(chan struct{})
	entered := make(chan struct{}, 4)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hold":
			entered <- struct{}{}
			select {
			case <-gate:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusOK)
		case "/big":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(strings.Repeat("x", 1024)))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()

	dns := &fakeDNS{answers: map[string][]string{"example.com": {publicIP}}}
	c, _ := newTestClient(t, Config{
		AllowedHosts:       []string{"example.com"},
		MaxBodyBytes:       64,
		MaxHostConcurrency: 4,
	}, dns, srv)

	// Occupy both initial permits (limit = 2).
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := get(t, c, "https://example.com/hold")
			if err == nil {
				_, _ = io.ReadAll(resp.Body)
				_ = resp.Body.Close()
			}
		}()
	}
	<-entered
	<-entered

	// Third request waits for a permit and is canceled: must return promptly
	// and never leak a permit.
	cancelCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequest(http.MethodGet, "https://example.com/ok", nil)
	if _, err := c.Do(cancelCtx, req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded waiting for permit, got %v", err)
	}

	close(gate)
	wg.Wait()
	if inFlight := c.limiter.inFlight("example.com"); inFlight != 0 {
		t.Fatalf("inFlight after hold release = %d, want 0", inFlight)
	}

	// Body overrun error + multiple Close calls must release permit exactly once
	// and must not advance the ramp streak.
	limitBefore := c.HostConcurrencyLimit("example.com")
	resp, err := get(t, c, "https://example.com/big")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(resp.Body); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("expected ErrBodyTooLarge, got %v", err)
	}
	_ = resp.Body.Close()
	_ = resp.Body.Close()
	if inFlight := c.limiter.inFlight("example.com"); inFlight != 0 {
		t.Fatalf("inFlight after body overrun = %d, want 0", inFlight)
	}
	if got := c.HostConcurrencyLimit("example.com"); got != limitBefore {
		t.Fatalf("body overrun changed limit from %d to %d", limitBefore, got)
	}
}

func TestWithMaxHostConcurrencyClampsToOne(t *testing.T) {
	var cur, peak atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
		cur.Add(-1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	dns := &fakeDNS{answers: map[string][]string{"example.com": {publicIP}}}
	c, _ := newTestClient(t, Config{
		AllowedHosts:          []string{"example.com"},
		MaxHostConcurrency:    8,
		ConcurrencyRampStreak: 1,
	}, dns, srv)

	ctx := WithMaxHostConcurrency(context.Background(), 1)
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, "https://example.com/", nil)
			resp, err := c.Do(ctx, req)
			if err != nil {
				t.Errorf("Do: %v", err)
				return
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
		}()
	}
	wg.Wait()
	if peak.Load() != 1 {
		t.Fatalf("peak concurrency under clamp = %d, want 1", peak.Load())
	}
}

func TestHostLimiterMemoryBounded(t *testing.T) {
	l := newHostLimiter(2, 8, 4, 16)
	for i := range 64 {
		host := fmt.Sprintf("host-%d.example.com", i)
		rel, err := l.acquire(context.Background(), host, 0)
		if err != nil {
			t.Fatal(err)
		}
		rel(outcomeSuccess)
	}
	if n := l.hostCount(); n > 16 {
		t.Fatalf("hostCount = %d, want <= 16", n)
	}
}

func TestAdaptiveHTTP2WallTimeImprovement(t *testing.T) {
	const (
		totalReqs = 24
		latency   = 35 * time.Millisecond
	)
	var cur, peak atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(latency)
		cur.Add(-1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	dns := &fakeDNS{answers: map[string][]string{"slow.example.com": {publicIP}}}

	runAll := func(maxConc int) time.Duration {
		c, _ := newTestClient(t, Config{
			AllowedHosts:          []string{"slow.example.com"},
			MaxHostConcurrency:    maxConc,
			ConcurrencyRampStreak: 2,
		}, dns, srv)
		start := time.Now()
		var wg sync.WaitGroup
		sem := make(chan struct{}, 8)
		for range totalReqs {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				resp, err := get(t, c, "https://slow.example.com/")
				if err != nil {
					t.Errorf("Do: %v", err)
					return
				}
				_, _ = io.ReadAll(resp.Body)
				_ = resp.Body.Close()
			}()
		}
		wg.Wait()
		return time.Since(start)
	}

	seqDur := runAll(1)
	peak.Store(0)
	adaptDur := runAll(8)

	t.Logf("HTTP/2 mock (%d reqs x %s): sequential=%s adaptive=%s speedup=%.2fx peak=%d",
		totalReqs, latency, seqDur, adaptDur, float64(seqDur)/float64(adaptDur), peak.Load())

	if peak.Load() < 4 {
		t.Fatalf("adaptive peak concurrency = %d, want >= 4", peak.Load())
	}
	if adaptDur >= seqDur/2 {
		t.Fatalf("adaptive wall time %s not significantly faster than sequential %s", adaptDur, seqDur)
	}
}

func BenchmarkAdaptiveHTTP2(b *testing.B) {
	const (
		totalReqs = 24
		latency   = 25 * time.Millisecond
	)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(latency)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	dns := &fakeDNS{answers: map[string][]string{"slow.example.com": {publicIP}}}

	for _, tc := range []struct {
		name    string
		maxConc int
	}{
		{"Sequential_1", 1},
		{"Adaptive_8", 8},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				c, _ := newTestClient(&testing.T{}, Config{
					AllowedHosts:          []string{"slow.example.com"},
					MaxHostConcurrency:    tc.maxConc,
					ConcurrencyRampStreak: 2,
				}, dns, srv)
				var wg sync.WaitGroup
				sem := make(chan struct{}, 8)
				for range totalReqs {
					wg.Add(1)
					sem <- struct{}{}
					go func() {
						defer wg.Done()
						defer func() { <-sem }()
						req, _ := http.NewRequest(http.MethodGet, "https://slow.example.com/", nil)
						resp, err := c.Do(context.Background(), req)
						if err != nil {
							b.Errorf("Do: %v", err)
							return
						}
						_, _ = io.ReadAll(resp.Body)
						_ = resp.Body.Close()
					}()
				}
				wg.Wait()
			}
		})
	}
}
