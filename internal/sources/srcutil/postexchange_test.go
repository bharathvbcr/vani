package srcutil

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

const exURL = "https://example.test/mcp"

func exchangeDoer(rs ...srctest.Reply) *srctest.Doer {
	i := 0
	return srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if r.Method != http.MethodPost || r.URL != exURL || i >= len(rs) {
			return srctest.Reply{}, false
		}
		i++
		return rs[i-1], true
	})
}

// PostExchange returns the status and headers with the body, and takes 202
// and 204 as answers; PostBodyLimit, like every other caller, still takes only
// a 200.
func TestPostExchangeAcceptsNotificationStatuses(t *testing.T) {
	for _, code := range []int{200, 202, 204} {
		d := exchangeDoer(srctest.Reply{Status: code, Body: []byte("b"), Header: http.Header{"Mcp-Session-Id": {"s1"}}})
		x, err := PostExchange(context.Background(), d, exURL, []byte("{}"), http.Header{"X-T": {"1"}}, "application/json, text/event-stream", 0)
		if err != nil || x.Status != code || x.Header.Get("Mcp-Session-Id") != "s1" || string(x.Body) != "b" {
			t.Fatalf("%d: %+v, %v", code, x, err)
		}
		reqs := d.Requests()
		if len(reqs) != 1 || reqs[0].Header.Get("Accept") != "application/json, text/event-stream" || reqs[0].Header.Get("X-T") != "1" || string(reqs[0].Body) != "{}" {
			t.Fatalf("%d: request = %+v", code, reqs)
		}
	}
	d := exchangeDoer(srctest.Reply{Status: 202})
	if _, err := PostBodyLimit(context.Background(), d, exURL, []byte("{}"), nil, "", 0); err == nil {
		t.Fatal("PostBodyLimit took a 202")
	}
}

func TestPostExchangeFailures(t *testing.T) {
	noWait(t)
	if _, err := PostExchange(context.Background(), exchangeDoer(srctest.Reply{Status: 404}), exURL, nil, nil, "", 0); !errors.Is(err, ErrBoardNotFound) {
		t.Fatalf("404 err = %v", err)
	}
	if _, err := PostExchange(context.Background(), exchangeDoer(srctest.Reply{Status: 400}), exURL, nil, nil, "", 0); err == nil {
		t.Fatal("400 succeeded")
	}
	// A 429 is retried with the same body, then answered.
	d := exchangeDoer(srctest.Reply{Status: 429}, srctest.Reply{Status: 200, Body: []byte("ok")})
	x, err := PostExchange(context.Background(), d, exURL, []byte("same"), nil, "", 0)
	if err != nil || string(x.Body) != "ok" {
		t.Fatalf("after 429: %+v, %v", x, err)
	}
	for _, r := range d.Requests() {
		if string(r.Body) != "same" {
			t.Fatalf("retry body = %q", r.Body)
		}
	}
	big := make([]byte, 11)
	if _, err := PostExchange(context.Background(), exchangeDoer(srctest.Reply{Status: 200, Body: big}), exURL, nil, nil, "", 10); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("over cap err = %v", err)
	}
	if _, err := PostExchange(context.Background(), nil, exURL, nil, nil, "", 0); err == nil {
		t.Fatal("nil doer succeeded")
	}
}

func TestPostBodyLimitCheckRetriesAndRecordsThrottle(t *testing.T) {
	noWait(t)
	is429 := func(b []byte) bool { return bytes.Contains(b, []byte("429")) }

	t.Run("recovers on retry", func(t *testing.T) {
		d := exchangeDoer(
			srctest.Reply{Status: 200, Body: []byte(`{"error":"upstream 429"}`)},
			srctest.Reply{Status: 200, Body: []byte(`{"ok":true}`)},
		)
		nowT := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		th := NewHostThrottle(nil, func() time.Time { return nowT })
		ctx := WithHostThrottle(context.Background(), th)
		body, err := PostBodyLimitCheck(ctx, d, exURL, []byte("req"), nil, "", 0, is429)
		if err != nil || string(body) != `{"ok":true}` {
			t.Fatalf("got %q, %v", body, err)
		}
		if len(d.Requests()) != 2 {
			t.Fatalf("requests = %d, want 2", len(d.Requests()))
		}
		if cd := th.Cooldowns(); len(cd) != 0 {
			t.Fatalf("recovered request left cooldown: %+v", cd)
		}
	})

	t.Run("gives up and records HostThrottle without calling answered", func(t *testing.T) {
		var rs []srctest.Reply
		for range maxAttempts + 2 {
			rs = append(rs, srctest.Reply{Status: 200, Body: []byte(`{"error":"upstream 429"}`)})
		}
		d := exchangeDoer(rs...)
		nowT := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		th := NewHostThrottle(nil, func() time.Time { return nowT })
		ctx := WithHostThrottle(context.Background(), th)
		_, err := PostBodyLimitCheck(ctx, d, exURL, []byte("req"), nil, "", 0, is429)
		var rl *RateLimitedError
		if !errors.As(err, &rl) || !errors.Is(err, ErrRateLimited) {
			t.Fatalf("err = %v, want *RateLimitedError", err)
		}
		if rl.Attempts != maxAttempts || len(d.Requests()) != maxAttempts {
			t.Fatalf("attempts = %d, requests = %d, want %d", rl.Attempts, len(d.Requests()), maxAttempts)
		}
		cd := th.Cooldowns()
		if c, ok := cd["example.test"]; !ok || c.Runs != 1 {
			t.Fatalf("cooldowns = %+v, want example.test with Runs=1", cd)
		}
	})

	t.Run("respects retry budget and hostBlocked immediately", func(t *testing.T) {
		d := exchangeDoer(
			srctest.Reply{Status: 200, Body: []byte(`{"error":"upstream 429"}`)},
			srctest.Reply{Status: 200, Body: []byte(`{"ok":true}`)},
		)
		nowT := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		th := NewHostThrottle(map[string]HostCooldown{
			"example.test": {Runs: 2, Last: nowT.Add(-time.Minute)}, // inside 15m backoff window -> hostBlocked
		}, func() time.Time { return nowT })
		ctx := WithHostThrottle(context.Background(), th)
		_, err := PostBodyLimitCheck(ctx, d, exURL, []byte("req"), nil, "", 0, is429)
		if !errors.Is(err, ErrRateLimited) || len(d.Requests()) != 0 {
			t.Fatalf("blocked host: err=%v, requests=%d", err, len(d.Requests()))
		}

		// Zero retry budget stops after 1 attempt without retrying.
		d2 := exchangeDoer(
			srctest.Reply{Status: 200, Body: []byte(`{"error":"upstream 429"}`)},
			srctest.Reply{Status: 200, Body: []byte(`{"ok":true}`)},
		)
		ctxBudget := WithRetryBudget(context.Background(), 0)
		_, err = PostBodyLimitCheck(ctxBudget, d2, exURL, []byte("req"), nil, "", 0, is429)
		var rl *RateLimitedError
		if !errors.As(err, &rl) || rl.Attempts != 1 || len(d2.Requests()) != 1 {
			t.Fatalf("zero budget: err=%v, requests=%d", err, len(d2.Requests()))
		}
	})

	t.Run("non-matching body or nil predicate skips retries", func(t *testing.T) {
		d := exchangeDoer(srctest.Reply{Status: 200, Body: []byte(`{"error":"not found"}`)})
		body, err := PostBodyLimitCheck(context.Background(), d, exURL, []byte("req"), nil, "", 0, is429)
		if err != nil || string(body) != `{"error":"not found"}` || len(d.Requests()) != 1 {
			t.Fatalf("non-matching: body=%q err=%v reqs=%d", body, err, len(d.Requests()))
		}
		d2 := exchangeDoer(srctest.Reply{Status: 200, Body: []byte(`{"error":"upstream 429"}`)})
		body, err = PostBodyLimitCheck(context.Background(), d2, exURL, []byte("req"), nil, "", 0, nil)
		if err != nil || len(d2.Requests()) != 1 {
			t.Fatalf("nil predicate: body=%q err=%v reqs=%d", body, err, len(d2.Requests()))
		}
	})
}

func TestWithKeepHostProbePreservesProbeState(t *testing.T) {
	noWait(t)
	nowT := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	t.Run("preserves prior probe until next request fails as single probe", func(t *testing.T) {
		th := NewHostThrottle(map[string]HostCooldown{
			"example.test": {Runs: 2, Last: nowT.Add(-24 * time.Hour)},
		}, func() time.Time { return nowT })
		ctx := WithHostThrottle(context.Background(), th)
		keepCtx := WithKeepHostProbe(ctx)

		d := exchangeDoer(
			srctest.Reply{Status: 200, Body: []byte(`{"ok":true}`)},
			srctest.Reply{Status: 202},
			srctest.Reply{Status: 429},
			srctest.Reply{Status: 200, Body: []byte(`{"never":"reached"}`)},
		)
		if _, err := PostExchange(keepCtx, d, exURL, []byte("init"), nil, "", 0); err != nil {
			t.Fatalf("init PostExchange: %v", err)
		}
		if _, err := PostExchange(keepCtx, d, exURL, []byte("notify"), nil, "", 0); err != nil {
			t.Fatalf("notify PostExchange: %v", err)
		}
		// Cooldown must still reflect the saved prior state after handshake replies.
		if c := th.Cooldowns()["example.test"]; c.Runs != 2 {
			t.Fatalf("cooldowns after handshake = %+v, want Runs=2", th.Cooldowns())
		}

		// The next request without WithKeepHostProbe acts as the single probe.
		_, err := PostBodyLimitCheck(ctx, d, exURL, []byte("call"), nil, "", 0, nil)
		var rl *RateLimitedError
		if !errors.As(err, &rl) {
			t.Fatalf("err = %v, want *RateLimitedError", err)
		}
		if rl.Attempts != 1 || len(d.Requests()) != 3 {
			t.Fatalf("attempts=%d requests=%d, want 1 attempt (3 total)", rl.Attempts, len(d.Requests()))
		}
		if !strings.Contains(rl.Why, "host in cooldown after 3 rate-limited runs; probed once") {
			t.Fatalf("why = %q, want cooldown probe message", rl.Why)
		}
		if c := th.Cooldowns()["example.test"]; c.Runs != 3 {
			t.Fatalf("cooldowns after probe 429 = %+v, want Runs=3", th.Cooldowns())
		}
	})

	t.Run("normal request after kept probe clears cooldown", func(t *testing.T) {
		th := NewHostThrottle(map[string]HostCooldown{
			"example.test": {Runs: 2, Last: nowT.Add(-24 * time.Hour)},
		}, func() time.Time { return nowT })
		ctx := WithHostThrottle(context.Background(), th)

		d := exchangeDoer(
			srctest.Reply{Status: 200, Body: []byte(`{"ok":true}`)},
			srctest.Reply{Status: 200, Body: []byte(`{"data":1}`)},
		)
		if _, err := PostExchange(WithKeepHostProbe(ctx), d, exURL, []byte("init"), nil, "", 0); err != nil {
			t.Fatalf("init PostExchange: %v", err)
		}
		if _, err := PostBodyLimitCheck(ctx, d, exURL, []byte("call"), nil, "", 0, nil); err != nil {
			t.Fatalf("call PostBodyLimitCheck: %v", err)
		}
		if cd := th.Cooldowns(); len(cd) != 0 {
			t.Fatalf("cooldowns after answered call = %+v, want empty", cd)
		}
	})

	t.Run("blocked host is still refused and 429 on kept request still blocks", func(t *testing.T) {
		// Inside cross-run backoff window -> refused before any request is sent.
		thBlocked := NewHostThrottle(map[string]HostCooldown{
			"example.test": {Runs: 2, Last: nowT.Add(-time.Minute)},
		}, func() time.Time { return nowT })
		dBlocked := exchangeDoer(srctest.Reply{Status: 200, Body: []byte(`{}`)})
		_, err := PostExchange(WithKeepHostProbe(WithHostThrottle(context.Background(), thBlocked)), dBlocked, exURL, []byte("init"), nil, "", 0)
		if !errors.Is(err, ErrRateLimited) || len(dBlocked.Requests()) != 0 {
			t.Fatalf("blocked host: err=%v requests=%d", err, len(dBlocked.Requests()))
		}

		// A 429 on the kept request itself still records limitedBy and increments Runs.
		th429 := NewHostThrottle(map[string]HostCooldown{
			"example.test": {Runs: 2, Last: nowT.Add(-24 * time.Hour)},
		}, func() time.Time { return nowT })
		d429 := exchangeDoer(srctest.Reply{Status: 429})
		_, err = PostExchange(WithKeepHostProbe(WithHostThrottle(context.Background(), th429)), d429, exURL, []byte("init"), nil, "", 0)
		var rl *RateLimitedError
		if !errors.As(err, &rl) || rl.Attempts != 1 {
			t.Fatalf("429 on kept request: err=%v, want single-attempt RateLimitedError", err)
		}
		if c := th429.Cooldowns()["example.test"]; c.Runs != 3 {
			t.Fatalf("cooldowns = %+v, want Runs=3", th429.Cooldowns())
		}
	})
}
