package srcutil

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

// acceptRedirects is a manual-redirect reader's success rule (site, page
// robots, resolve): 2xx and 3xx are answered, 429 is the throttle's.
func acceptRedirects(code int) bool { return code >= 200 && code < 400 }

// A 3xx a manual-redirect reader accepts is one hop of a request, not the
// host's answer: it must not clear a cooldown that the hop's destination may
// still answer with a 503 or a 429.
func TestGetExchangeRedirectHopKeepsHostCooldown(t *testing.T) {
	noWait(t)
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	th := NewHostThrottle(map[string]HostCooldown{
		"example.test": {Runs: 2, Last: at.Add(-24 * time.Hour)},
	}, func() time.Time { return at })
	ctx := WithHostThrottle(WithRetryBudget(context.Background(), BoardRetryBudget), th)
	from := "https://example.test/sitemap.xml"
	d := srctest.New(map[string]srctest.Reply{
		from: {Status: http.StatusFound, Header: http.Header{"Location": {"/next.xml"}}},
		u:    {Status: http.StatusTooManyRequests},
	})
	x, err := GetExchange(ctx, d, from, nil, "", 1024, acceptRedirects)
	if err != nil || x.Status != http.StatusFound {
		t.Fatalf("redirect hop: status=%d err=%v", x.Status, err)
	}
	if c := th.Cooldowns()["example.test"]; c.Runs != 2 {
		t.Fatalf("cooldowns after a redirect hop = %+v, want Runs=2 kept", th.Cooldowns())
	}
	// The next request is still the host's one probe.
	var v struct{}
	rl := rateLimited(t, GetJSON(ctx, d, u, &v))
	if !strings.Contains(rl.Why, "probed once") {
		t.Fatalf("why = %q, want the cooldown probe", rl.Why)
	}

	// Control: a 200 the same way still reopens the host.
	th2 := NewHostThrottle(map[string]HostCooldown{
		"example.test": {Runs: 2, Last: at.Add(-24 * time.Hour)},
	}, func() time.Time { return at })
	ctx2 := WithHostThrottle(WithRetryBudget(context.Background(), BoardRetryBudget), th2)
	d2 := srctest.New(map[string]srctest.Reply{from: {Status: http.StatusOK, Body: []byte("<x/>")}})
	if _, err := GetExchange(ctx2, d2, from, nil, "", 1024, acceptRedirects); err != nil {
		t.Fatal(err)
	}
	if cd := th2.Cooldowns(); len(cd) != 0 {
		t.Fatalf("cooldowns after a 200 = %+v, want cleared", cd)
	}
}

// A redirect's own body is not the document: it is drained under a small
// bound and dropped, so a hop with a valid Location and a large body reaches
// its destination, while the document's limit still holds.
func TestGetExchangeRedirectBodyIsNotChargedToTheLimit(t *testing.T) {
	big := []byte(strings.Repeat("r", 4096))
	huge := []byte(strings.Repeat("r", 1<<20)) // well past any drain bound
	for name, body := range map[string][]byte{"over the limit": big, "over the drain bound": huge} {
		t.Run(name, func(t *testing.T) {
			d := srctest.New(map[string]srctest.Reply{u: {
				Status: http.StatusMovedPermanently,
				Header: http.Header{"Location": {"https://example.test/b"}},
				Body:   body,
			}})
			x, err := GetExchange(context.Background(), d, u, nil, "", 16, acceptRedirects)
			if err != nil {
				t.Fatalf("err = %v, want the redirect's headers", err)
			}
			if x.Status != http.StatusMovedPermanently || x.Header.Get("Location") != "https://example.test/b" || len(x.Body) != 0 {
				t.Fatalf("exchange = status %d location %q body %d bytes", x.Status, x.Header.Get("Location"), len(x.Body))
			}
		})
	}
	t.Run("terminal document keeps its limit", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{u: {Status: http.StatusOK, Body: big}})
		if _, err := GetExchange(context.Background(), d, u, nil, "", 16, acceptRedirects); !errors.Is(err, ErrBodyTooLarge) {
			t.Fatalf("err = %v, want ErrBodyTooLarge", err)
		}
	})
}
