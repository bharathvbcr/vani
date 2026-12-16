package adzuna

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type verifyFuncDoer func(*http.Request) (*http.Response, error)

func (f verifyFuncDoer) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	return f(req)
}

func verifyJSONResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestVerifyHighCountDoesNotClampAndEnforcesMinGap(t *testing.T) {
	const totalCount = 60000
	wantPastPage := totalCount/pageSize + 2 // 1202, past old 1000 clamp

	var seenPaths []string
	var waits []time.Duration
	clk := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)

	doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
		seenPaths = append(seenPaths, req.URL.Path)
		if got := req.URL.Query().Get("results_per_page"); got != "50" {
			t.Errorf("results_per_page = %q, want 50", got)
		}
		switch {
		case strings.HasSuffix(req.URL.Path, "/search/1"):
			return verifyJSONResp(200, fmt.Sprintf(`{
				"count": %d,
				"results": [{
					"id": "1001",
					"title": "Staff Go Engineer",
					"redirect_url": "http://www.adzuna.com/land/ad/1001?utm%%5Fsource=test&v=stable1"
				}]
			}`, totalCount)), nil
		case strings.HasSuffix(req.URL.Path, fmt.Sprintf("/search/%d", wantPastPage)):
			return verifyJSONResp(200, fmt.Sprintf(`{"count": %d, "results": []}`, totalCount)), nil
		default:
			t.Errorf("unexpected request path %q (want /search/1 or /search/%d)", req.URL.Path, wantPastPage)
			return verifyJSONResp(404, `{}`), nil
		}
	})

	res := Verifier().Verify(context.Background(), doer, sources.VerifyOptions{
		Query:   "software engineer",
		Country: "us",
		AdzunaCreds: func(context.Context) (string, string, error) {
			return "app-id-1", "app-key-1", nil
		},
		Now: func() time.Time { return clk },
		Wait: func(_ context.Context, d time.Duration) error {
			waits = append(waits, d)
			clk = clk.Add(d)
			return nil
		},
	})
	if !res.OK {
		t.Fatalf("Verify failed: err=%q checks=%+v", res.Error, res.Checks)
	}
	if res.Tier != sources.ReadinessVerified {
		t.Fatalf("Tier = %q, want %q", res.Tier, sources.ReadinessVerified)
	}
	if len(seenPaths) != 3 {
		t.Fatalf("requests = %d (%v), want 3", len(seenPaths), seenPaths)
	}
	if len(waits) != 2 {
		t.Fatalf("waits = %v, want 2 MinGap waits between 3 requests", waits)
	}
	for i, w := range waits {
		if w != MinGap {
			t.Errorf("wait[%d] = %v, want %v", i, w, MinGap)
		}
	}
}

func TestVerifyUsesStableLinkNormalizationAndBounds(t *testing.T) {
	t.Run("http upgraded and encoded utm stripped across calls", func(t *testing.T) {
		page1Calls := 0
		doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/search/1") {
				page1Calls++
				if page1Calls == 1 {
					return verifyJSONResp(200, `{
						"count": 1,
						"results": [{"id":"42","title":"Engineer","redirect_url":"http://www.adzuna.com/land/ad/42?utm%5Fsource=a&v=ok"}]
					}`), nil
				}
				return verifyJSONResp(200, `{
					"count": 1,
					"results": [{"id":"42","title":"Engineer","redirect_url":"https://www.adzuna.com/land/ad/42?utm_medium=b&v=ok"}]
				}`), nil
			}
			return verifyJSONResp(200, `{"count":1,"results":[]}`), nil
		})
		res := Verify(context.Background(), doer, sources.VerifyOptions{
			AdzunaCreds: func(context.Context) (string, string, error) { return "id1", "key1", nil },
			Wait:        func(context.Context, time.Duration) error { return nil },
		})
		if !res.OK {
			t.Fatalf("expected stableLink match across http/https and encoded utm_, got err=%q checks=%+v", res.Error, res.Checks)
		}
	})

	t.Run("rejects redirect_url over MaxURL", func(t *testing.T) {
		longURL := "https://www.adzuna.com/land/ad/42?" + strings.Repeat("a", srcutil.MaxURL)
		doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
			return verifyJSONResp(200, fmt.Sprintf(`{
				"count": 1,
				"results": [{"id":"42","title":"Engineer","redirect_url":%q}]
			}`, longURL)), nil
		})
		res := Verify(context.Background(), doer, sources.VerifyOptions{
			AdzunaCreds: func(context.Context) (string, string, error) { return "id1", "key1", nil },
			Wait:        func(context.Context, time.Duration) error { return nil },
		})
		if res.OK {
			t.Fatalf("expected failure for over-long redirect_url")
		}
	})
}

func TestVerifyStabilityFailsOnUndecodableRepeatedRow(t *testing.T) {
	// Page 1 has two rows; the repeat keeps row 1 identical and returns row 2
	// with a numeric redirect_url. The one comparison that still decodes
	// matches, so skipping the bad row would report stable links.
	page1Calls := 0
	doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/search/1") {
			page1Calls++
			if page1Calls == 1 {
				return verifyJSONResp(200, `{"count":2,"results":[
					{"id":"41","title":"Engineer","redirect_url":"https://www.adzuna.com/land/ad/41?v=ok"},
					{"id":"42","title":"Engineer","redirect_url":"https://www.adzuna.com/land/ad/42?v=ok"}]}`), nil
			}
			return verifyJSONResp(200, `{"count":2,"results":[
				{"id":"41","title":"Engineer","redirect_url":"https://www.adzuna.com/land/ad/41?v=ok"},
				{"id":"42","title":"Engineer","redirect_url":42}]}`), nil
		}
		return verifyJSONResp(200, `{"count":2,"results":[]}`), nil
	})
	res := Verify(context.Background(), doer, sources.VerifyOptions{
		AdzunaCreds: func(context.Context) (string, string, error) { return "id1", "key1", nil },
		Wait:        func(context.Context, time.Duration) error { return nil },
	})
	if res.OK {
		t.Fatalf("expected failure when a repeated row does not decode, got checks=%+v", res.Checks)
	}
	found := false
	for _, c := range res.Checks {
		if c.Name == "redirect_url_stability" {
			found = true
			if c.OK || !strings.Contains(c.Detail, "did not decode") {
				t.Errorf("redirect_url_stability = %+v, want a failed check naming the undecodable row", c)
			}
		}
	}
	if !found {
		t.Fatalf("no redirect_url_stability check in %+v", res.Checks)
	}
}

func TestVerifyAuthFailureAndSecretRedaction(t *testing.T) {
	const secretID = "secret-app-id-xyz"
	const secretKey = "secret-app-key-abc"

	doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
		return verifyJSONResp(401, `{"exception":"AUTH_FAIL"}`), nil
	})
	res := Verify(context.Background(), doer, sources.VerifyOptions{
		AdzunaCreds: func(context.Context) (string, string, error) { return secretID, secretKey, nil },
		Wait:        func(context.Context, time.Duration) error { return nil },
	})
	if res.OK {
		t.Fatalf("expected failure on HTTP 401 AUTH_FAIL")
	}
	if !strings.Contains(res.Error, "AUTH_FAIL") {
		t.Errorf("error = %q, want AUTH_FAIL explanation", res.Error)
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), secretID) || strings.Contains(string(raw), secretKey) {
		t.Fatalf("secrets leaked in VerifyResult: %s", string(raw))
	}
}

func TestVerifyCredentialsErrorFailsWithoutRequests(t *testing.T) {
	called := false
	doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
		called = true
		return verifyJSONResp(200, `{"count":0,"results":[]}`), nil
	})
	res := Verify(context.Background(), doer, sources.VerifyOptions{
		AdzunaCreds: func(context.Context) (string, string, error) {
			return "", "", errors.New("keychain locked")
		},
	})
	if res.OK {
		t.Fatalf("expected failure on credentials error")
	}
	if called {
		t.Fatalf("HTTP request was sent despite credentials error")
	}
	if !strings.Contains(res.Error, "keychain locked") {
		t.Errorf("error = %q, want keychain locked", res.Error)
	}
}
