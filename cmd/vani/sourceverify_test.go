package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
)

type cliDoerFunc func(ctx context.Context, req *http.Request) (*http.Response, error)

func (f cliDoerFunc) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	return f(ctx, req)
}

func TestSourceVerifyAdzunaCLI(t *testing.T) {
	const (
		appID  = "12345678"
		appKey = "super_secret_adzuna_cli_key"
	)
	t.Setenv(noKeychainEnv, "1")
	t.Setenv(adzunaAppIDEnv, appID)
	t.Setenv(adzunaAppKeyEnv, appKey)

	var p1Calls atomic.Int32
	oldDoer := sourceVerifyDoer
	oldWait := sourceVerifyWait
	sourceVerifyWait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	sourceVerifyDoer = func(hosts []string) (egress.Doer, error) {
		if len(hosts) != 1 || hosts[0] != adzuna.Host {
			t.Fatalf("allowed hosts = %v, want [%s]", hosts, adzuna.Host)
		}
		return cliDoerFunc(func(_ context.Context, req *http.Request) (*http.Response, error) {
			var body string
			switch {
			case strings.HasSuffix(req.URL.Path, "/search/1"):
				p1Calls.Add(1)
				body = `{"count":1,"results":[{"id":"101","title":"Go Dev","description":"Code","created":"2026-12-01T10:00:00Z","redirect_url":"https://www.adzuna.co.uk/land/ad/101?v=abc","location":{"display_name":"London"},"company":{"display_name":"Acme"}}]}`
			case strings.HasSuffix(req.URL.Path, "/search/2"):
				body = `{"count":1,"results":[]}`
			default:
				t.Fatalf("unexpected path %s", req.URL.Path)
			}
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		}), nil
	}
	t.Cleanup(func() {
		sourceVerifyDoer = oldDoer
		sourceVerifyWait = oldWait
	})

	var out, errBuf bytes.Buffer
	e := &env{stdout: &out, stderr: &errBuf}
	if err := e.dispatch([]string{"source", "verify", "ad", "--country", "gb", "--search", "go", "--json"}); err != nil {
		t.Fatalf("dispatch failed: %v", err)
	}
	if strings.Contains(out.String(), appID) || strings.Contains(out.String(), appKey) ||
		strings.Contains(errBuf.String(), appID) || strings.Contains(errBuf.String(), appKey) {
		t.Fatalf("credentials leaked in output: stdout=%q stderr=%q", out.String(), errBuf.String())
	}
	var rep adzuna.VerifyReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("invalid json %q: %v", out.String(), err)
	}
	if rep.Country != "gb" || rep.Page1Decoded != 1 || !rep.PastLastPageEmpty || !rep.StableLinkStable || rep.CountDrift != 0 {
		t.Fatalf("report = %+v", rep)
	}
}
