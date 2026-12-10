package srcutil

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

const getExURL = "https://example.test/robots.txt"

func getExchangeDoer(rs ...srctest.Reply) *srctest.Doer {
	i := 0
	return srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if r.Method != http.MethodGet || r.URL != getExURL || i >= len(rs) {
			return srctest.Reply{}, false
		}
		i++
		return rs[i-1], true
	})
}

func TestGetExchangeAcceptsCustomStatusesAndHeaders(t *testing.T) {
	is2xx := func(code int) bool { return code >= 200 && code < 300 }
	for _, code := range []int{200, 204, 299} {
		d := getExchangeDoer(srctest.Reply{Status: code, Body: []byte("User-agent: *\n"), Header: http.Header{"X-R": {"ok"}}})
		x, err := GetExchange(context.Background(), d, getExURL, http.Header{"User-Agent": {"Vani/0.1"}}, "", 1024, is2xx)
		if err != nil || x.Status != code || x.Header.Get("X-R") != "ok" || string(x.Body) != "User-agent: *\n" {
			t.Fatalf("%d: %+v, %v", code, x, err)
		}
		reqs := d.Requests()
		if len(reqs) != 1 || reqs[0].Header.Get("User-Agent") != "Vani/0.1" || reqs[0].Header.Get("Accept") != "" {
			t.Fatalf("%d: request = %+v", code, reqs)
		}
	}
	// A nil ok predicate defaults to HTTP 200 only.
	if _, err := GetExchange(context.Background(), getExchangeDoer(srctest.Reply{Status: 204}), getExURL, nil, "text/plain", 0, nil); err == nil {
		t.Fatal("nil ok accepted 204")
	}
}

func TestGetExchangeFailuresAndThrottle(t *testing.T) {
	noWait(t)
	if _, err := GetExchange(context.Background(), getExchangeDoer(srctest.Reply{Status: 404}), getExURL, nil, "", 0, nil); !errors.Is(err, ErrBoardNotFound) {
		t.Fatalf("404 err = %v", err)
	}
	var se *egress.StatusError
	if _, err := GetExchange(context.Background(), getExchangeDoer(srctest.Reply{Status: 403}), getExURL, nil, "", 0, nil); !errors.As(err, &se) || se.Code != 403 {
		t.Fatalf("403 err = %v", err)
	}
	// Transient 429 is retried and answered.
	d := getExchangeDoer(srctest.Reply{Status: 429}, srctest.Reply{Status: 200, Body: []byte("ok")})
	x, err := GetExchange(context.Background(), d, getExURL, nil, "", 0, nil)
	if err != nil || string(x.Body) != "ok" || len(d.Requests()) != 2 {
		t.Fatalf("after 429: %+v, %v, reqs=%d", x, err, len(d.Requests()))
	}
	// Persistent 429 returns *RateLimitedError and records HostThrottle state.
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	th := NewHostThrottle(nil, func() time.Time { return now })
	ctx := WithHostThrottle(WithRetryBudget(context.Background(), 0), th)
	_, err = GetExchange(ctx, getExchangeDoer(srctest.Reply{Status: 429}), getExURL, nil, "", 0, nil)
	var rl *RateLimitedError
	if !errors.Is(err, ErrRateLimited) || !errors.As(err, &rl) {
		t.Fatalf("persistent 429 err = %v, want *RateLimitedError", err)
	}
	if _, limited := th.Cooldowns()["example.test"]; !limited {
		t.Fatalf("host not recorded in HostThrottle: %+v", th.Cooldowns())
	}
	// Body cap and nil doer.
	if _, err := GetExchange(context.Background(), getExchangeDoer(srctest.Reply{Status: 200, Body: make([]byte, 11)}), getExURL, nil, "", 10, nil); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("over cap err = %v", err)
	}
	if _, err := GetExchange(context.Background(), nil, getExURL, nil, "", 0, nil); err == nil {
		t.Fatal("nil doer succeeded")
	}
}
