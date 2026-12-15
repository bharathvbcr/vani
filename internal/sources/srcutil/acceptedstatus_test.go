package srcutil

import (
	"net/http"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

// A caller that accepts every status but 429 (site discovery reads a 404 or a
// 503 itself) must not have a 5xx or 4xx it accepted count as the host
// answering: only a 2xx or 3xx reopens a rate-limited host and drops its
// cooldown, exactly as when the same status fails the request.
func TestAcceptedErrorStatusDoesNotReopenHost(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusServiceUnavailable} {
		clk := &fakeClock{t: t0}
		th := NewHostThrottle(map[string]HostCooldown{"ae.test": {Runs: 1, Last: t0.Add(-time.Hour)}}, clk.now)
		f := newFakeHosts(func(string, int) srctest.Reply { return srctest.Reply{Status: code} })
		ctx := WithRetryBudget(WithHostThrottle(t.Context(), th), -1)
		x, err := GetExchange(ctx, f, hostURL("ae.test"), nil, "", 0, func(c int) bool { return c != http.StatusTooManyRequests })
		if err != nil || x.Status != code {
			t.Fatalf("%d: status %d, err %v", code, x.Status, err)
		}
		if c, kept := th.Cooldowns()["ae.test"]; !kept || c.Runs != 1 {
			t.Errorf("%d accepted: cooldowns %+v, want the host's 1-run cooldown kept", code, th.Cooldowns())
		}
		if _, limited := hostLimitedWhy(ctx, "ae.test"); !limited {
			t.Errorf("%d accepted: host reopened", code)
		}
	}
	// A 200 still reopens it.
	th := NewHostThrottle(map[string]HostCooldown{"ae.test": {Runs: 1, Last: t0.Add(-time.Hour)}}, (&fakeClock{t: t0}).now)
	f := newFakeHosts(func(string, int) srctest.Reply { return srctest.Reply{Status: http.StatusOK, Body: []byte("{}")} })
	ctx := WithHostThrottle(t.Context(), th)
	if _, err := GetExchange(ctx, f, hostURL("ae.test"), nil, "", 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, kept := th.Cooldowns()["ae.test"]; kept {
		t.Errorf("200: cooldown kept, want dropped")
	}
}
