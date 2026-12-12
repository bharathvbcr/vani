package srcutil

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type funcDoer func(ctx context.Context, req *http.Request) (*http.Response, error)

func (f funcDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	return f(ctx, req)
}

type timeoutErr struct{ msg string }

func (e timeoutErr) Error() string { return e.msg }
func (e timeoutErr) Timeout() bool { return true }

type failReader struct{ err error }

func (f failReader) Read([]byte) (int, error) { return 0, f.err }
func (f failReader) Close() error             { return f.err }

func TestKeyDoerHostPathPinningAndRedaction(t *testing.T) {
	const secret = "hml_s3cr3t+token/value=1"
	sec := NewSecrets(secret)
	called := 0
	kd := NewKeyDoer(KeyDoerConfig{
		Inner: funcDoer(func(_ context.Context, req *http.Request) (*http.Response, error) {
			called++
			if got := req.Header.Get("Authorization"); got != "Bearer "+secret {
				t.Errorf("Authorization = %q, want Bearer secret", got)
			}
			if got := req.Header.Get("Referer"); got != "https://api.example.test/" {
				t.Errorf("Referer = %q, want keyless host referer", got)
			}
			return nil, &url.Error{
				Op:  "Get",
				URL: "https://api.example.test/v1/search?key=" + url.QueryEscape(secret),
				Err: timeoutErr{msg: "dial failed for " + secret},
			}
		}),
		Name:       "example",
		Host:       "api.example.test",
		PathPrefix: "/v1/",
		Secrets:    sec,
		Apply: func(r *http.Request) error {
			r.Header.Set("Authorization", "Bearer "+secret)
			return nil
		},
	})

	// Wrong scheme, host, userinfo, or path must be refused before Inner is called.
	for _, badURL := range []string{
		"http://api.example.test/v1/search",
		"https://evil.example.test/v1/search",
		"https://user:pass@api.example.test/v1/search",
		"https://api.example.test/v2/search",
	} {
		req, _ := http.NewRequest(http.MethodGet, badURL, nil)
		if _, err := kd.Do(context.Background(), req); err == nil {
			t.Errorf("%s: expected refusal", badURL)
		}
	}
	if called != 0 {
		t.Fatalf("Inner called %d times on refused URLs", called)
	}

	// Valid URL invokes Inner and scrubs every encoded form of secret while keeping Timeout().
	req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/v1/search", nil)
	_, err := kd.Do(context.Background(), req)
	if err == nil {
		t.Fatal("expected error")
	}
	if sec.In(err.Error()) {
		t.Fatalf("error leaked secret: %q", err.Error())
	}
	var ue *url.Error
	if !errors.As(err, &ue) || !ue.Timeout() {
		t.Fatalf("expected scrubbed *url.Error preserving Timeout(), got %T: %v", err, err)
	}
}

func TestKeyDoerRefusesRedirectAndStripsHeadersAndScrubsBodyErr(t *testing.T) {
	const secret = "super_secret_token_999"
	sec := NewSecrets(secret)

	t.Run("transport-followed redirect to another host is refused", func(t *testing.T) {
		kd := NewKeyDoer(KeyDoerConfig{
			Inner: funcDoer(func(_ context.Context, _ *http.Request) (*http.Response, error) {
				finReq, _ := http.NewRequest(http.MethodGet, "https://other.example.test/v1/search", nil)
				return &http.Response{
					StatusCode: http.StatusOK,
					Request:    finReq,
					Body:       io.NopCloser(strings.NewReader("stolen")),
				}, nil
			}),
			Name:       "example",
			Host:       "api.example.test",
			PathPrefix: "/v1/",
			Secrets:    sec,
		})
		req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/v1/search", nil)
		if _, err := kd.Do(context.Background(), req); !errors.Is(err, ErrRedirected) {
			t.Fatalf("err = %v, want ErrRedirected", err)
		}
	})

	t.Run("non-2xx strips Location/Content-Location and 2xx body read error is scrubbed", func(t *testing.T) {
		kd := NewKeyDoer(KeyDoerConfig{
			Inner: funcDoer(func(_ context.Context, req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/v1/302" {
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"https://evil.test/?k=" + secret}, "Content-Location": {"https://evil.test/"}},
						Request:    req,
						Body:       io.NopCloser(strings.NewReader("")),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Request:    req,
					Body:       failReader{err: errors.New("broken stream with " + secret)},
				}, nil
			}),
			Name:       "example",
			Host:       "api.example.test",
			PathPrefix: "/v1/",
			Secrets:    sec,
		})

		r302, _ := http.NewRequest(http.MethodGet, "https://api.example.test/v1/302", nil)
		resp, err := kd.Do(context.Background(), r302)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Header.Get("Location") != "" || resp.Header.Get("Content-Location") != "" {
			t.Fatalf("redirect headers not stripped: %+v", resp.Header)
		}
		resp.Body.Close()

		r200, _ := http.NewRequest(http.MethodGet, "https://api.example.test/v1/ok", nil)
		resp, err = kd.Do(context.Background(), r200)
		if err != nil {
			t.Fatal(err)
		}
		_, rerr := io.ReadAll(resp.Body)
		if rerr == nil || sec.In(rerr.Error()) {
			t.Fatalf("body read error leaked secret or nil: %v", rerr)
		}
		if cerr := resp.Body.Close(); cerr == nil || sec.In(cerr.Error()) {
			t.Fatalf("body close error leaked secret or nil: %v", cerr)
		}
	})
}
