package srcutil

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/bharathvbcr/Vani/internal/egress"
)

type fetchThrottleOwnerKey struct{}

// withFetchThrottleOwned marks ctx as having fetchX already managing admission
// and outcome accounting for th, so a throttledDoer sharing th does not
// double-account or trigger premature host cooldowns on intermediate retries.
func withFetchThrottleOwned(ctx context.Context, th *HostThrottle) context.Context {
	return context.WithValue(ctx, fetchThrottleOwnerKey{}, th)
}

func fetchThrottleOwned(ctx context.Context) *HostThrottle {
	if ctx == nil {
		return nil
	}
	th, _ := ctx.Value(fetchThrottleOwnerKey{}).(*HostThrottle)
	return th
}

type throttledDoer struct {
	base egress.Doer
	th   *HostThrottle
}

// NewThrottledDoer wraps base with a decorator that enforces th on every
// outbound request. Requests to hosts in active cooldown are refused before
// forwarding to base with *RateLimitedError (matching errors.Is(err, ErrRateLimited)).
// HTTP 429 responses record limitedBy with Retry-After, /robots.txt and
// WithKeepHostProbe replies are treated as inconclusive, and other HTTP 2xx
// responses record answered.
//
// When used underneath srcutil.GetJSON/GetBodyLimit/GetExchange/PostJSON,
// fetchX detects the decorator and owns admission and retry-loop accounting so
// intermediate retries never trigger premature cooldowns or double-count 429s.
func NewThrottledDoer(base egress.Doer, th *HostThrottle) egress.Doer {
	if base == nil || th == nil {
		return base
	}
	return &throttledDoer{base: base, th: th}
}

func (d *throttledDoer) hostThrottle() *HostThrottle { return d.th }

func (d *throttledDoer) Unwrap() egress.Doer { return d.base }

// doerHostThrottle returns the *HostThrottle carried by d or any wrapped
// egress.Doer implementing Unwrap() egress.Doer, bounded to avoid cycles.
func doerHostThrottle(d egress.Doer) *HostThrottle {
	for depth := 0; d != nil && depth < 16; depth++ {
		if p, ok := d.(interface{ hostThrottle() *HostThrottle }); ok {
			if th := p.hostThrottle(); th != nil {
				return th
			}
		}
		u, ok := d.(interface{ Unwrap() egress.Doer })
		if !ok {
			return nil
		}
		d = u.Unwrap()
	}
	return nil
}

func (d *throttledDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if d.base == nil {
		return nil, errors.New("sources: no http doer configured")
	}
	if req == nil || req.URL == nil || d.th == nil {
		return d.base.Do(ctx, req)
	}
	if ctx == nil {
		ctx = req.Context()
	}
	if fetchThrottleOwned(ctx) == d.th {
		return d.base.Do(ctx, req)
	}
	host := strings.ToLower(req.URL.Hostname())
	if host == "" {
		return d.base.Do(ctx, req)
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	path := req.URL.Path
	rawURL := req.URL.String()

	probeWhy, err := d.th.admit(ctx, host, method, rawURL)
	if err != nil {
		return nil, err
	}
	resp, err := d.base.Do(ctx, req)
	if err != nil {
		if answeredHTTP(err) {
			d.th.heard(host)
		}
		var rl *RateLimitedError
		if errors.As(err, &rl) && !rl.noRequest {
			d.th.limitedBy(host, probeWhy != "", rl)
		} else {
			d.th.inconclusive(host, probeWhy != "")
		}
		return resp, err
	}
	if resp == nil {
		d.th.inconclusive(host, probeWhy != "")
		return nil, nil
	}

	d.th.heard(host)
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		ra, hasRA := retryAfter(resp.Header, d.th.clock())
		why := "HTTP 429"
		if probeWhy != "" {
			why = probeWhy
		}
		rl := &RateLimitedError{
			Host:     host,
			Method:   method,
			Path:     path,
			Attempts: 1,
			Why:      why,
			Status:   &egress.StatusError{Code: http.StatusTooManyRequests, Method: method, Host: host},
			ra:       ra,
			hasRA:    hasRA,
		}
		d.th.limitedBy(host, probeWhy != "", rl)
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if path == "/robots.txt" || keepHostProbe(ctx) {
			d.th.inconclusive(host, probeWhy != "")
		} else {
			d.th.answered(host)
		}
	default:
		d.th.inconclusive(host, probeWhy != "")
	}
	return resp, nil
}
