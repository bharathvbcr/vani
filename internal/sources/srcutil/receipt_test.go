package srcutil

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestDoJSONHTMLInterstitialDoesNotCommitThrottles(t *testing.T) {
	noWait(t)

	const host = "acme.myworkdayjobs.com"
	const rawURL = "https://" + host + "/wday/cxs/acme/jobs"

	th := NewHostThrottle(nil, nil)
	th.limited(host, false) // host is in hostProbe (awaiting a real answer)

	fp := NewFamilyPace("Workday", time.Second)
	fp.every = maxFamilyPaceEvery // widened after an earlier 429
	fp.okStreak = familyPaceRecoverThreshold - 1

	var statuses []int
	ctx := WithHostThrottle(context.Background(), th)
	ctx = fp.With(ctx)
	ctx = withStatusHook(ctx, func(status int) {
		statuses = append(statuses, status)
	})

	htmlBody := []byte("<!DOCTYPE html><html><body>Just a moment...</body></html>")
	var out struct {
		OK bool `json:"ok"`
	}
	err := GetJSON(ctx, srctest.New(map[string]srctest.Reply{rawURL: {Status: http.StatusOK, Body: htmlBody}}), rawURL, &out)
	if err == nil {
		t.Fatal("GetJSON on HTML body succeeded, want decode error")
	}

	// Status hook must NOT have seen HTTP 200.
	if len(statuses) != 0 {
		t.Fatalf("status hook observed %v on HTML decode failure, want none", statuses)
	}
	// FamilyPace must NOT have recovered from the HTML 200.
	if got := fp.Every(); got != maxFamilyPaceEvery {
		t.Fatalf("FamilyPace.Every() = %s after HTML decode failure, want %s", got, maxFamilyPaceEvery)
	}
	// HostThrottle must stay in hostProbe (not reopened to hostOpen), and its
	// probing channel must be settled (nil) so subsequent callers do not deadlock.
	th.mu.Lock()
	e := th.entryLocked(host)
	if e == nil {
		th.mu.Unlock()
		t.Fatal("host entry disappeared")
	}
	phase, probing := e.phase, e.probing
	th.mu.Unlock()
	if phase != hostProbe {
		t.Fatalf("HostThrottle phase = %v after HTML decode failure, want hostProbe", phase)
	}
	if probing != nil {
		t.Fatal("HostThrottle probing channel was not settled after HTML decode failure")
	}

	// A subsequent valid JSON response commits cleanly and reopens the host.
	if err := GetJSON(ctx, srctest.New(map[string]srctest.Reply{rawURL: {Status: http.StatusOK, Body: []byte(`{"ok":true}`)}}), rawURL, &out); err != nil {
		t.Fatalf("GetJSON on valid JSON failed: %v", err)
	}
	if !out.OK {
		t.Fatal("decoded out.OK = false, want true")
	}
	if len(statuses) != 1 || statuses[0] != http.StatusOK {
		t.Fatalf("status hook = %v, want [200]", statuses)
	}
	if got := fp.Every(); got != time.Second {
		t.Fatalf("FamilyPace.Every() = %s after valid JSON recovery, want 1s", got)
	}
	th.mu.Lock()
	phase = th.entryLocked(host).phase
	th.mu.Unlock()
	if phase != hostOpen {
		t.Fatalf("HostThrottle phase = %v after valid JSON, want hostOpen", phase)
	}
}

func TestFetchReceiptUncommittedCloseUnblocksProbeWaiters(t *testing.T) {
	noWait(t)

	const host = "probe.example.com"
	const rawURL = "https://" + host + "/api"

	th := NewHostThrottle(nil, nil)
	th.limited(host, false) // hostProbe with no cooldown -> next caller becomes probe
	ctx := WithHostThrottle(context.Background(), th)

	// Acquire the probe via GetExchangeReceipt and hold it before closing.
	okDoer := srctest.New(map[string]srctest.Reply{rawURL: {Status: http.StatusOK, Body: []byte("ok")}})
	_, receipt, err := GetExchangeReceipt(ctx, okDoer, rawURL, nil, "", 1024, nil)
	if err != nil {
		t.Fatalf("GetExchangeReceipt: %v", err)
	}

	// Verify the probe channel is currently active while receipt is uncommitted.
	th.mu.Lock()
	probingActive := th.entryLocked(host).probing != nil
	th.mu.Unlock()
	if !probingActive {
		t.Fatal("expected probing channel to remain open while FetchReceipt is uncommitted")
	}

	// Start a second caller that must block waiting on e.probing until receipt.Close().
	waiterDone := make(chan error, 1)
	go func() {
		_, wErr := GetBody(ctx, okDoer, rawURL)
		waiterDone <- wErr
	}()

	// Give the waiter goroutine a moment to enter the select on e.probing.
	time.Sleep(20 * time.Millisecond)
	select {
	case wErr := <-waiterDone:
		t.Fatalf("waiter returned before receipt was closed: %v", wErr)
	default:
	}

	// Simulate an early return / deferred close without calling ConfirmOK.
	func() {
		defer receipt.Close()
	}()

	// Waiter must unblock and succeed.
	select {
	case wErr := <-waiterDone:
		if wErr != nil {
			t.Fatalf("waiter failed after receipt.Close(): %v", wErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter deadlocked after uncommitted receipt.Close()")
	}

	// Probing channel must be nil.
	th.mu.Lock()
	probingAfter := th.entryLocked(host).probing
	th.mu.Unlock()
	if probingAfter != nil {
		t.Fatal("probing channel leaked after receipt.Close()")
	}
}

func TestFetchReceiptIdempotentAndConcurrent(t *testing.T) {
	noWait(t)

	const host = "idem.myworkdayjobs.com"
	const rawURL = "https://" + host + "/api"

	// Nil receiver is a safe no-op.
	var nilReceipt *FetchReceipt
	nilReceipt.ConfirmOK()
	nilReceipt.MarkInconclusive()
	nilReceipt.MarkRateLimited()
	nilReceipt.Close()

	// ConfirmOK wins and subsequent MarkRateLimited / MarkInconclusive / Close are no-ops.
	var okCalls, rlCalls int
	th := NewHostThrottle(nil, nil)
	th.limited(host, false)
	ctx := WithHostThrottle(context.Background(), th)
	ctx = withStatusHook(ctx, func(status int) {
		switch status {
		case http.StatusOK:
			okCalls++
		case http.StatusTooManyRequests:
			rlCalls++
		}
	})

	_, receipt, err := GetExchangeReceipt(ctx, srctest.New(map[string]srctest.Reply{rawURL: {Status: http.StatusOK, Body: []byte("ok")}}), rawURL, nil, "", 1024, nil)
	if err != nil {
		t.Fatalf("GetExchangeReceipt: %v", err)
	}
	receipt.ConfirmOK()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			receipt.ConfirmOK()
			receipt.MarkInconclusive()
			receipt.MarkRateLimited()
			receipt.Close()
		}()
	}
	wg.Wait()

	if okCalls != 1 || rlCalls != 0 {
		t.Fatalf("status hook counts: ok=%d rl=%d, want 1, 0", okCalls, rlCalls)
	}
}

func TestFetchReceiptMarkRateLimitedUpdatesThrottleFamilyAndStatus(t *testing.T) {
	noWait(t)

	const host = "rl.myworkdayjobs.com"
	const rawURL = "https://" + host + "/api"

	th := NewHostThrottle(nil, nil)
	fp := NewFamilyPace("Workday", time.Second)
	var statuses []int
	ctx := WithHostThrottle(context.Background(), th)
	ctx = fp.With(ctx)
	ctx = withStatusHook(ctx, func(status int) {
		statuses = append(statuses, status)
	})

	_, receipt, err := PostBodyLimitReceipt(ctx, srctest.New(map[string]srctest.Reply{rawURL: {Status: http.StatusOK, Body: []byte(`{"error":"rate_limited"}`)}}), rawURL, []byte(`{}`), nil, "", 1024, nil)
	if err != nil {
		t.Fatalf("PostBodyLimitReceipt: %v", err)
	}
	defer receipt.Close()
	receipt.MarkRateLimited()

	if len(statuses) != 1 || statuses[0] != http.StatusTooManyRequests {
		t.Fatalf("status hook = %v, want [429]", statuses)
	}
	if got := fp.Every(); got != 2*time.Second {
		t.Fatalf("FamilyPace.Every() = %s, want 2s", got)
	}
	th.mu.Lock()
	e := th.entryLocked(host)
	phase := e.phase
	th.mu.Unlock()
	if phase != hostProbe {
		t.Fatalf("HostThrottle phase = %v after MarkRateLimited, want hostProbe", phase)
	}
}
