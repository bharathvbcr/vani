package adzuna

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type verifyDoerFunc func(ctx context.Context, req *http.Request) (*http.Response, error)

func (f verifyDoerFunc) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	return f(ctx, req)
}

func TestVerifyChecksDecodingPaginationDriftAndRedirectStability(t *testing.T) {
	const (
		appID  = "12345678"
		appKey = "secret_adzuna_key_999"
	)
	var page1Calls atomic.Int32
	d := verifyDoerFunc(func(_ context.Context, req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("app_id") != appID || req.URL.Query().Get("app_key") != appKey {
			t.Errorf("missing credentials on %s", req.URL)
		}
		var body string
		switch {
		case strings.HasSuffix(req.URL.Path, "/search/1"):
			n := page1Calls.Add(1)
			if n == 1 {
				body = `{"count":52,"results":[` +
					`{"id":"101","title":"Senior Go Engineer","description":"Build systems","created":"2026-12-01T10:00:00Z","redirect_url":"https://www.adzuna.co.uk/land/ad/101?v=abc&utm_source=test1","location":{"display_name":"London"},"company":{"display_name":"Acme"}},` +
					`{"id":"102","title":"Platform Engineer","description":"Run infra","created":"2026-12-01T11:00:00Z","redirect_url":"https://www.adzuna.co.uk/land/ad/102?v=stable","location":{"display_name":"London"},"company":{"display_name":""}}` +
					`]}`
			} else {
				// Count drifted by +1, utm_source changed (raw changed, stableLink unchanged).
				body = `{"count":53,"results":[` +
					`{"id":"101","title":"Senior Go Engineer","description":"Build systems","created":"2026-12-01T10:00:00Z","redirect_url":"https://www.adzuna.co.uk/land/ad/101?v=abc&utm_source=test2","location":{"display_name":"London"},"company":{"display_name":"Acme"}}` +
					`]}`
			}
		case strings.HasSuffix(req.URL.Path, "/search/3"):
			// count=52 -> lastPage=2 -> pastLastPage=3.
			body = `{"count":52,"results":[]}`
		default:
			t.Fatalf("unexpected path %s", req.URL.Path)
		}
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})

	rep, err := Verify(context.Background(), d, Options{
		Credentials: func(context.Context) (string, string, error) { return appID, appKey, nil },
		Wait:        func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	}, "gb", "golang")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Requests != 3 || rep.CountFirst != 52 || rep.CountSecond != 53 || rep.CountDrift != 1 {
		t.Fatalf("counts/requests = %+v", rep)
	}
	if rep.Page1Rows != 2 || rep.Page1Decoded != 1 || rep.Page1NoCompany != 1 || rep.Page1BadRows != 0 {
		t.Fatalf("page1 decode = %+v", rep)
	}
	if rep.PastLastPage != 3 || !rep.PastLastPageEmpty || rep.PastLastPageRows != 0 {
		t.Fatalf("past last page = %+v", rep)
	}
	if rep.Overlap != 1 || rep.RawRedirectChanged != 1 || rep.RawRedirectStable || rep.StableLinkChanged != 0 || !rep.StableLinkStable {
		t.Fatalf("redirect stability = %+v", rep)
	}
}

func TestVerifyScrubsSecretsAndHandlesMissingCredentials(t *testing.T) {
	t.Run("missing credentials", func(t *testing.T) {
		called := false
		d := verifyDoerFunc(func(context.Context, *http.Request) (*http.Response, error) {
			called = true
			return nil, errors.New("should not run")
		})
		_, err := Verify(context.Background(), d, Options{}, "us", "engineer")
		if !errors.Is(err, ErrNoCredentials) || called {
			t.Fatalf("err = %v, called = %v", err, called)
		}
	})

	t.Run("transport error scrubbed", func(t *testing.T) {
		const (
			appID  = "id999888"
			appKey = "super_secret_adzuna_key"
		)
		d := verifyDoerFunc(func(_ context.Context, req *http.Request) (*http.Response, error) {
			return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: errors.New("boom " + appKey)}
		})
		_, err := Verify(context.Background(), d, Options{
			Credentials: func(context.Context) (string, string, error) { return appID, appKey, nil },
			Wait:        func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		}, "us", "engineer")
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), appID) || strings.Contains(err.Error(), appKey) {
			t.Fatalf("error leaked credentials: %v", err)
		}
	})
}
