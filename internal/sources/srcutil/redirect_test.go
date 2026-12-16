package srcutil

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/egress"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}

func TestGetBodyLimitTrackedCapturesFinalURL(t *testing.T) {
	const reqURL = "https://jobs.example.com/job/123"
	const final200 = "https://jobs.example.com/search"
	const final404 = "https://other.example.com/not-found"

	t.Run("200 followed redirect", func(t *testing.T) {
		landed := mustURL(t, final200)
		d := answerFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(bytes.NewReader([]byte("ok"))),
				Request:    &http.Request{URL: landed},
			}, nil
		})
		body, final, err := GetBodyTracked(context.Background(), d, reqURL)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if string(body) != "ok" {
			t.Fatalf("body = %q, want ok", string(body))
		}
		if final == nil || final.String() != final200 {
			t.Fatalf("final = %v, want %s", final, final200)
		}
	})

	t.Run("404 after off-host redirect preserves final URL", func(t *testing.T) {
		landed := mustURL(t, final404)
		d := answerFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     http.Header{},
				Body:       io.NopCloser(bytes.NewReader([]byte("missing"))),
				Request:    &http.Request{URL: landed},
			}, nil
		})
		_, final, err := GetBodyLimitTracked(context.Background(), d, reqURL, "text/html", 1024)
		if !errors.Is(err, ErrBoardNotFound) {
			t.Fatalf("err = %v, want ErrBoardNotFound", err)
		}
		if final == nil || final.String() != final404 {
			t.Fatalf("final = %v, want %s", final, final404)
		}
	})

	t.Run("nil doer fails without retrying", func(t *testing.T) {
		_, final, err := GetBodyTracked(context.Background(), nil, reqURL)
		if err == nil || final != nil {
			t.Fatalf("got final=%v err=%v, want nil final and error", final, err)
		}
	})

	t.Run("concurrent tracked calls are isolated", func(t *testing.T) {
		d := answerFunc(func(r *http.Request) (*http.Response, error) {
			u := *r.URL
			u.Path = r.URL.Path + "/final"
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(bytes.NewReader([]byte(u.Path))),
				Request:    &http.Request{URL: &u},
			}, nil
		})
		var wg sync.WaitGroup
		for i := range 12 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				u := "https://jobs.example.com/job/" + string(rune('a'+id))
				body, final, err := GetBodyTracked(context.Background(), d, u)
				if err != nil {
					t.Errorf("worker %d err: %v", id, err)
					return
				}
				wantPath := "/job/" + string(rune('a'+id)) + "/final"
				if string(body) != wantPath || final == nil || final.Path != wantPath {
					t.Errorf("worker %d got body=%q final=%v, want %s", id, string(body), final, wantPath)
				}
			}(i)
		}
		wg.Wait()
	})
}

func TestClassifyDetailRedirect(t *testing.T) {
	goneErr := errors.New("test detail gone")
	shapeErr := errors.New("test unexpected shape")
	const host = "jobs.example.com"

	cfg := DetailRedirect{
		Host: host,
		IsExpectedJob: func(u *url.URL) bool {
			return u.EscapedPath() == "/job/123"
		},
		IsAnyJob: func(u *url.URL) bool {
			return strings.HasPrefix(u.EscapedPath(), "/job/")
		},
		IsGone: func(u *url.URL) bool {
			p := strings.TrimRight(u.EscapedPath(), "/")
			return p == "" || p == "/search"
		},
		GoneErr:  goneErr,
		ShapeErr: shapeErr,
	}

	t.Run("same job 200", func(t *testing.T) {
		if err := ClassifyDetailRedirect(mustURL(t, "https://jobs.example.com/job/123"), nil, cfg); err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
	})

	t.Run("same job 200 with explicit default https port 443", func(t *testing.T) {
		if err := ClassifyDetailRedirect(mustURL(t, "https://jobs.example.com:443/job/123"), nil, cfg); err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
	})

	t.Run("cross job 200 is marked bad row", func(t *testing.T) {
		err := ClassifyDetailRedirect(mustURL(t, "https://jobs.example.com/job/999"), nil, cfg)
		if !errors.Is(err, shapeErr) || !IsBadRow(err) {
			t.Fatalf("err = %v (badRow=%v), want MarkBadRow(shapeErr)", err, IsBadRow(err))
		}
	})

	t.Run("gone path 200 returns goneErr", func(t *testing.T) {
		for _, dest := range []string{"https://jobs.example.com/", "https://jobs.example.com/search", "https://jobs.example.com/search/"} {
			err := ClassifyDetailRedirect(mustURL(t, dest), nil, cfg)
			if !errors.Is(err, goneErr) {
				t.Errorf("%s: err = %v, want goneErr", dest, err)
			}
		}
	})

	t.Run("same host 404 returns goneErr", func(t *testing.T) {
		err := ClassifyDetailRedirect(mustURL(t, "https://jobs.example.com/error"), ErrBoardNotFound, cfg)
		if !errors.Is(err, goneErr) {
			t.Fatalf("err = %v, want goneErr", err)
		}
	})

	t.Run("off-host 404 returns unmarked shapeErr", func(t *testing.T) {
		err := ClassifyDetailRedirect(mustURL(t, "https://evil.example/job/123"), ErrBoardNotFound, cfg)
		if !errors.Is(err, shapeErr) || IsBadRow(err) || errors.Is(err, goneErr) {
			t.Fatalf("err = %v (badRow=%v), want unmarked shapeErr", err, IsBadRow(err))
		}
	})

	t.Run("off-host 200 returns unmarked shapeErr", func(t *testing.T) {
		err := ClassifyDetailRedirect(mustURL(t, "https://evil.example/search"), nil, cfg)
		if !errors.Is(err, shapeErr) || IsBadRow(err) || errors.Is(err, goneErr) {
			t.Fatalf("err = %v (badRow=%v), want unmarked shapeErr", err, IsBadRow(err))
		}
	})

	t.Run("non-HTTPS 200 and 404 return unmarked shapeErr", func(t *testing.T) {
		for _, ferr := range []error{nil, ErrBoardNotFound} {
			err := ClassifyDetailRedirect(mustURL(t, "http://jobs.example.com/job/123"), ferr, cfg)
			if !errors.Is(err, shapeErr) || IsBadRow(err) || errors.Is(err, goneErr) {
				t.Errorf("fetchErr=%v: err = %v (badRow=%v), want unmarked shapeErr", ferr, err, IsBadRow(err))
			}
		}
	})

	t.Run("non-default port 200 and 404 return unmarked shapeErr", func(t *testing.T) {
		for _, ferr := range []error{nil, ErrBoardNotFound} {
			err := ClassifyDetailRedirect(mustURL(t, "https://jobs.example.com:8443/job/123"), ferr, cfg)
			if !errors.Is(err, shapeErr) || IsBadRow(err) || errors.Is(err, goneErr) {
				t.Errorf("fetchErr=%v: err = %v (badRow=%v), want unmarked shapeErr", ferr, err, IsBadRow(err))
			}
		}
	})

	t.Run("unexpected same-host path 200 returns unmarked shapeErr", func(t *testing.T) {
		err := ClassifyDetailRedirect(mustURL(t, "https://jobs.example.com/maintenance"), nil, cfg)
		if !errors.Is(err, shapeErr) || IsBadRow(err) || errors.Is(err, goneErr) {
			t.Fatalf("err = %v (badRow=%v), want unmarked shapeErr", err, IsBadRow(err))
		}
	})

	t.Run("unfollowed 3xx and 500 preserve original fetchErr", func(t *testing.T) {
		for _, code := range []int{http.StatusFound, http.StatusInternalServerError} {
			se := &egress.StatusError{Code: code, Method: http.MethodGet, Host: host}
			err := ClassifyDetailRedirect(mustURL(t, "https://jobs.example.com/job/123"), se, cfg)
			if !errors.Is(err, se) || errors.Is(err, goneErr) || errors.Is(err, shapeErr) {
				t.Errorf("status %d: err = %v, want original StatusError", code, err)
			}
		}
	})

	t.Run("rate limit and context errors pass through", func(t *testing.T) {
		rl := &RateLimitedError{Host: host}
		if err := ClassifyDetailRedirect(mustURL(t, "https://evil.example/x"), rl, cfg); !errors.Is(err, ErrRateLimited) {
			t.Errorf("rate limited: err = %v, want ErrRateLimited", err)
		}
		if err := ClassifyDetailRedirect(nil, context.DeadlineExceeded, cfg); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("deadline: err = %v, want DeadlineExceeded", err)
		}
	})
}

func TestCheckListingRedirect(t *testing.T) {
	shapeErr := errors.New("test listing shape")
	const host = "jobs.example.com"
	allow := func(u *url.URL) bool {
		return strings.TrimRight(u.EscapedPath(), "/") == "/search"
	}

	if err := CheckListingRedirect(mustURL(t, "https://jobs.example.com/search?page=2"), nil, host, allow, shapeErr); err != nil {
		t.Fatalf("valid listing path failed: %v", err)
	}
	if err := CheckListingRedirect(mustURL(t, "https://jobs.example.com/home"), nil, host, allow, shapeErr); !errors.Is(err, shapeErr) || IsBadRow(err) {
		t.Fatalf("unexpected path: err = %v, want unmarked shapeErr", err)
	}
	if err := CheckListingRedirect(mustURL(t, "https://evil.example/search"), nil, host, allow, shapeErr); !errors.Is(err, shapeErr) || IsBadRow(err) {
		t.Fatalf("off-host 200: err = %v, want unmarked shapeErr", err)
	}
	if err := CheckListingRedirect(mustURL(t, "https://evil.example/search"), ErrBoardNotFound, host, allow, shapeErr); !errors.Is(err, shapeErr) || errors.Is(err, ErrBoardNotFound) {
		t.Fatalf("off-host 404: err = %v, want unmarked shapeErr", err)
	}
	if err := CheckListingRedirect(mustURL(t, "http://jobs.example.com/search"), nil, host, allow, shapeErr); !errors.Is(err, shapeErr) {
		t.Fatalf("non-HTTPS: err = %v, want unmarked shapeErr", err)
	}
	if err := CheckListingRedirect(mustURL(t, "https://jobs.example.com:8443/search"), nil, host, allow, shapeErr); !errors.Is(err, shapeErr) {
		t.Fatalf("non-default port: err = %v, want unmarked shapeErr", err)
	}
	if err := CheckListingRedirect(mustURL(t, "https://jobs.example.com/search"), ErrBoardNotFound, host, allow, shapeErr); !errors.Is(err, ErrBoardNotFound) {
		t.Fatalf("same-host 404: err = %v, want ErrBoardNotFound", err)
	}
}
