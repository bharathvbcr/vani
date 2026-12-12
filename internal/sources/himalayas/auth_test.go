package himalayas

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestHimalayasAuthenticatedKeyAndRedaction(t *testing.T) {
	const apiKey = "hml_live_secret_token_xyz123"
	var gotAuth string
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		gotAuth = r.Header.Get("Authorization")
		return srctest.Reply{Status: 200, Body: []byte(page(1, []string{row("1")}))}, true
	})
	var reported Stats
	s, err := NewWith(d, Options{
		Credentials: func(context.Context) (string, error) { return apiKey, nil },
		Report:      func(_ sources.Board, st Stats) { reported = st },
		Wait:        func(context.Context, time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %d postings, err=%v; want 1", len(got), err)
	}
	if gotAuth != "Bearer "+apiKey {
		t.Fatalf("Authorization header = %q, want Bearer key", gotAuth)
	}
	if !reported.Authenticated || reported.Listed != 1 || reported.Requests != 1 {
		t.Fatalf("reported stats = %+v", reported)
	}

	// Malformed key is rejected without echoing the value.
	badKey := "hml_bad key\nwithnewline"
	sBad, _ := NewWith(d, Options{
		Credentials: func(context.Context) (string, error) { return badKey, nil },
		Wait:        func(context.Context, time.Duration) error { return nil },
	})
	_, err = sBad.List(context.Background(), board)
	if !errors.Is(err, ErrBadCredentials) || strings.Contains(err.Error(), "hml_bad") {
		t.Fatalf("bad key err = %v, want ErrBadCredentials without echoing key", err)
	}

	// 401 with key returns ErrAuth and never leaks the key.
	d401 := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: http.StatusUnauthorized, Body: []byte(`{"error":"bad key ` + apiKey + `"}`)}, true
	})
	s401, _ := NewWith(d401, Options{
		Credentials: func(context.Context) (string, error) { return apiKey, nil },
		Wait:        func(context.Context, time.Duration) error { return nil },
	})
	_, err = s401.List(context.Background(), board)
	if !errors.Is(err, ErrAuth) || strings.Contains(err.Error(), apiKey) {
		t.Fatalf("401 err = %v, want ErrAuth without secret", err)
	}
}

func TestHimalayasKeyless429ReturnsActionableError(t *testing.T) {
	d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{
			Status: http.StatusTooManyRequests,
			Header: http.Header{"Retry-After": {"22874"}},
			Body:   []byte(`{"error":"rate limit exceeded"}`),
		}, true
	})
	s, err := NewWith(d, Options{
		Credentials: func(context.Context) (string, error) { return "", nil },
		Wait:        func(context.Context, time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	// Use a short retry budget so GetJSON returns *srcutil.RateLimitedError immediately.
	ctx := srcutil.WithRunRetryBudget(context.Background(), time.Millisecond)
	_, err = s.List(ctx, board)
	if err == nil {
		t.Fatal("expected rate-limit error")
	}
	if !errors.Is(err, srcutil.ErrRateLimited) {
		t.Fatalf("err = %v, want errors.Is(srcutil.ErrRateLimited)", err)
	}
	if !strings.Contains(err.Error(), "VANI_HIMALAYAS_API_KEY") || !strings.Contains(err.Error(), "himalayas-api-key") {
		t.Fatalf("keyless 429 error lacks actionable key guidance: %q", err.Error())
	}
}
