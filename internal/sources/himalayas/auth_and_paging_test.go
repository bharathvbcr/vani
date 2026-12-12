package himalayas

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type funcDoer func(ctx context.Context, req *http.Request) (*http.Response, error)

func (f funcDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	return f(ctx, req)
}

func TestNewWithBearerKeyAndReport(t *testing.T) {
	const apiKey = "hml_secret_token_12345"
	var gotAuth, gotReferer string
	d := funcDoer(func(_ context.Context, req *http.Request) (*http.Response, error) {
		gotAuth = req.Header.Get("Authorization")
		gotReferer = req.Header.Get("Referer")
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(page(1, []string{row("1")}))),
			Request:    req,
		}, nil
	})
	var gotStats Stats
	var reported bool
	s, err := NewWith(d, Options{
		Credentials: func(context.Context) (string, error) { return "  " + apiKey + "  ", nil },
		Report: func(_ sources.Board, st Stats) {
			reported = true
			gotStats = st
		},
		Wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d postings, want 1", len(got))
	}
	if gotAuth != "Bearer "+apiKey {
		t.Fatalf("Authorization = %q, want Bearer key", gotAuth)
	}
	if gotReferer != "https://himalayas.app/" {
		t.Fatalf("Referer = %q, want https://himalayas.app/", gotReferer)
	}
	if !reported || !gotStats.Windowed || gotStats.Listed != 1 || gotStats.Requests != 1 || gotStats.Matched != 1 || gotStats.Tolerated != 0 {
		t.Fatalf("reported=%v stats=%+v", reported, gotStats)
	}
}

func TestNewWithKeylessWhenCredentialsEmptyOrNil(t *testing.T) {
	for name, creds := range map[string]func(context.Context) (string, error){
		"nil callback": nil,
		"empty key":    func(context.Context) (string, error) { return "   ", nil },
	} {
		t.Run(name, func(t *testing.T) {
			var gotAuth string
			d := funcDoer(func(_ context.Context, req *http.Request) (*http.Response, error) {
				gotAuth = req.Header.Get("Authorization")
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(page(1, []string{row("1")}))),
					Request:    req,
				}, nil
			})
			s, err := NewWith(d, Options{
				Credentials: creds,
				Wait:        func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
			})
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.List(context.Background(), board)
			if err != nil || len(got) != 1 {
				t.Fatalf("got %d, err %v", len(got), err)
			}
			if gotAuth != "" {
				t.Fatalf("keyless request carried Authorization header %q", gotAuth)
			}
		})
	}
}

func TestMalformedKeyRejectedWithoutLeaking(t *testing.T) {
	for name, bad := range map[string]string{
		"space inside":  "hml_bad key",
		"newline":       "hml_bad\nkey",
		"over 128":      strings.Repeat("a", maxCredential+1),
		"invalid utf-8": "hml_\xff\xfe",
	} {
		t.Run(name, func(t *testing.T) {
			called := false
			d := funcDoer(func(context.Context, *http.Request) (*http.Response, error) {
				called = true
				return nil, errors.New("should not be called")
			})
			s, err := NewWith(d, Options{
				Credentials: func(context.Context) (string, error) { return bad, nil },
				Wait:        func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.List(context.Background(), board)
			if !errors.Is(err, ErrBadCredentials) {
				t.Fatalf("err = %v, want ErrBadCredentials", err)
			}
			if called {
				t.Fatal("doer was called despite malformed key")
			}
			if strings.Contains(err.Error(), bad) {
				t.Fatalf("error leaked key: %v", err)
			}
		})
	}
}

func TestKeyDoerPinsHostAndPathAndRefusesRedirects(t *testing.T) {
	const apiKey = "hml_secret_9876"
	kd := &keyDoer{
		inner: funcDoer(func(_ context.Context, req *http.Request) (*http.Response, error) {
			t.Fatalf("inner doer should not have been called for %s", req.URL)
			return nil, nil
		}),
		key: apiKey,
		sec: newSecrets(apiKey),
	}
	for _, raw := range []string{
		"http://himalayas.app/jobs/api/search",
		"https://evil.example.com/jobs/api/search",
		"https://himalayas.app.evil.com/jobs/api/search",
		"https://user@himalayas.app/jobs/api/search",
		"https://himalayas.app/other/path",
	} {
		req, _ := http.NewRequest(http.MethodGet, raw, nil)
		if _, err := kd.Do(context.Background(), req); err == nil || strings.Contains(err.Error(), apiKey) {
			t.Errorf("url %s: err = %v", raw, err)
		}
	}

	// Redirected response to another host must return ErrRedirected.
	redirDoer := &keyDoer{
		inner: funcDoer(func(_ context.Context, _ *http.Request) (*http.Response, error) {
			other, _ := http.NewRequest(http.MethodGet, "https://evil.example.com/jobs/api/search", nil)
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader(`{}`)),
				Request:    other,
			}, nil
		}),
		key: apiKey,
		sec: newSecrets(apiKey),
	}
	req, _ := http.NewRequest(http.MethodGet, searchURL, nil)
	if _, err := redirDoer.Do(context.Background(), req); !errors.Is(err, ErrRedirected) {
		t.Fatalf("redirected response err = %v, want ErrRedirected", err)
	}
}

func TestKeyScrubbedFromErrorsAndPreserves429(t *testing.T) {
	const apiKey = "hml_super_secret_key+/"
	t.Run("transport error scrubbed", func(t *testing.T) {
		d := funcDoer(func(_ context.Context, req *http.Request) (*http.Response, error) {
			return nil, &url.Error{
				Op:  "Get",
				URL: req.URL.String(),
				Err: errors.New("upstream rejected Bearer " + apiKey + " (" + url.QueryEscape(apiKey) + ")"),
			}
		})
		s, _ := NewWith(d, Options{
			Credentials: func(context.Context) (string, error) { return apiKey, nil },
			Wait:        func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		})
		_, err := s.List(context.Background(), board)
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), apiKey) || strings.Contains(err.Error(), url.QueryEscape(apiKey)) {
			t.Fatalf("error leaked secret: %v", err)
		}
		if !strings.Contains(err.Error(), redacted) {
			t.Fatalf("error missing REDACTED marker: %v", err)
		}
	})

	t.Run("HTTP 429 preserves RateLimitedError and scrubs key", func(t *testing.T) {
		d := funcDoer(func(_ context.Context, req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Retry-After": {"60"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":"rate limited"}`)),
				Request:    req,
			}, nil
		})
		s, _ := NewWith(d, Options{
			Credentials: func(context.Context) (string, error) { return apiKey, nil },
			Wait:        func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		})
		_, err := s.List(context.Background(), board)
		var rl *srcutil.RateLimitedError
		var se *egress.StatusError
		if !errors.As(err, &rl) && !errors.As(err, &se) {
			t.Fatalf("429 err = %v, want RateLimitedError or StatusError", err)
		}
		if strings.Contains(err.Error(), apiKey) {
			t.Fatalf("429 error leaked key: %v", err)
		}
	})
}

func TestApproximateTotalCountZeroGrowthNearEnd(t *testing.T) {
	rowsRange := func(lo, hi int) []string {
		out := make([]string, 0, hi-lo)
		for i := lo; i < hi; i++ {
			out = append(out, row(strconv.Itoa(i)))
		}
		return out
	}

	t.Run("repeat page within shortfall stops cleanly and reports tolerated", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			switch u.Query().Get("page") {
			case "1":
				return srctest.Reply{Status: 200, Body: []byte(page(25, rowsRange(0, 20)))}, true
			case "2":
				return srctest.Reply{Status: 200, Body: []byte(page(25, rowsRange(20, 24)))}, true
			case "3":
				// Approximate totalCount says 25, but page 3 repeats row 23 (added == 0, 1 short of 25 <= shortfall(25)=1).
				return srctest.Reply{Status: 200, Body: []byte(page(25, rowsRange(23, 24)))}, true
			}
			return srctest.Reply{}, false
		})
		var st Stats
		s, err := NewWith(d, Options{
			Report: func(_ sources.Board, got Stats) { st = got },
			Wait:   func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		})
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.List(context.Background(), board)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 24 {
			t.Fatalf("got %d postings, want 24", len(got))
		}
		if !st.Windowed || st.Tolerated != 1 || st.Matched != 25 || st.Listed != 24 || st.Requests != 3 {
			t.Fatalf("stats = %+v", st)
		}
	})

	t.Run("repeat page beyond shortfall still fails ErrShape", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			switch u.Query().Get("page") {
			case "1":
				return srctest.Reply{Status: 200, Body: []byte(page(45, rowsRange(0, 20)))}, true
			case "2":
				// Repeats page 1 completely (20 of 45 read, 25 short > shortfall(45)=1).
				return srctest.Reply{Status: 200, Body: []byte(page(45, rowsRange(0, 20)))}, true
			}
			return srctest.Reply{}, false
		})
		s, _ := NewWith(d, Options{
			Wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		})
		if _, err := s.List(context.Background(), board); !errors.Is(err, ErrShape) {
			t.Fatalf("err = %v, want ErrShape", err)
		}
	})
}
