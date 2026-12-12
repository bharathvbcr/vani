package himalayas

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestCredentialsBearerHeaderAndKeylessFallback(t *testing.T) {
	const testKey = "hml_example_key_for_unit_test"

	t.Run("sends Bearer header when key is provided", func(t *testing.T) {
		var gotAuth []string
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			gotAuth = append(gotAuth, r.Header.Get("Authorization"))
			return srctest.Reply{Status: 200, Body: []byte(page(1, []string{row("1")}))}, true
		})
		src := &source{
			d:    d,
			now:  func() time.Time { return fixedNow },
			wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
			opt: Options{
				Credentials: func(context.Context) (string, error) { return " " + testKey + " \n", nil },
			},
		}
		got, err := src.List(context.Background(), board)
		if err != nil || len(got) != 1 {
			t.Fatalf("List = %d postings, %v", len(got), err)
		}
		if len(gotAuth) != 1 || gotAuth[0] != "Bearer "+testKey {
			t.Fatalf("Authorization headers = %q, want %q", gotAuth, "Bearer "+testKey)
		}
	})

	t.Run("falls back to keyless mode when credentials returns empty", func(t *testing.T) {
		var gotAuth []string
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			gotAuth = append(gotAuth, r.Header.Get("Authorization"))
			return srctest.Reply{Status: 200, Body: []byte(page(1, []string{row("1")}))}, true
		})
		src := NewWith(d, Options{
			Credentials: func(context.Context) (string, error) { return "   ", nil },
		})
		got, err := src.List(context.Background(), board)
		if err != nil || len(got) != 1 {
			t.Fatalf("List = %d postings, %v", len(got), err)
		}
		if len(gotAuth) != 1 || gotAuth[0] != "" {
			t.Fatalf("Authorization headers = %q, want empty in keyless mode", gotAuth)
		}
	})

	t.Run("rejects malformed credentials without echoing value", func(t *testing.T) {
		for _, bad := range []string{
			"hml_bad with space",
			"hml_bad\nline",
			"hml_bad\x00null",
			strings.Repeat("a", maxAPIKey+1),
		} {
			d := srctest.New(nil)
			src := NewWith(d, Options{
				Credentials: func(context.Context) (string, error) { return bad, nil },
			})
			_, err := src.List(context.Background(), board)
			if !errors.Is(err, ErrBadCredentials) {
				t.Errorf("bad key %q: err = %v, want ErrBadCredentials", bad, err)
			}
			if strings.Contains(err.Error(), bad) {
				t.Errorf("error echoed bad key: %v", err)
			}
			if len(d.URLs()) != 0 {
				t.Errorf("sent %d requests with invalid key", len(d.URLs()))
			}
		}
	})

	t.Run("redacts key if transport error echoes it", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Err: fmt.Errorf("proxy rejected header Bearer %s", testKey)}, true
		})
		src := NewWith(d, Options{
			Credentials: func(context.Context) (string, error) { return testKey, nil },
		})
		_, err := src.List(context.Background(), board)
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), testKey) {
			t.Fatalf("error leaked key: %v", err)
		}
		if !strings.Contains(err.Error(), redacted) {
			t.Fatalf("error missing REDACTED marker: %v", err)
		}
	})

	t.Run("redaction preserves errors.Is for rate limit", func(t *testing.T) {
		d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 429}, true
		})
		src := NewWith(d, Options{
			Credentials: func(context.Context) (string, error) { return testKey, nil },
		})
		_, err := src.List(context.Background(), board)
		if !errors.Is(err, srcutil.ErrRateLimited) {
			t.Fatalf("err = %v, want ErrRateLimited", err)
		}
		if strings.Contains(err.Error(), testKey) {
			t.Fatalf("error leaked key: %v", err)
		}
	})
}

func TestAuthHeaderScopedToHimalayasHostOnly(t *testing.T) {
	const testKey = "hml_example_key_for_unit_test"
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://himalayas.app/jobs/api/search?q=go", true},
		{"https://HIMALAYAS.APP/jobs/api/search", true},
		{"http://himalayas.app/jobs/api/search", false},
		{"https://evil.test/jobs/api/search", false},
		{"https://himalayas.app.evil.test/jobs/api/search", false},
		{"https://api.himalayas.app/jobs/api/search", false},
		{"", false},
	} {
		h := authHeader(tc.url, testKey)
		got := h != nil && h.Get("Authorization") == "Bearer "+testKey
		if got != tc.want {
			t.Errorf("authHeader(%q) attached=%v, want %v", tc.url, got, tc.want)
		}
	}
	if h := authHeader(searchURL, ""); h != nil {
		t.Errorf("empty token produced header %v", h)
	}
}
