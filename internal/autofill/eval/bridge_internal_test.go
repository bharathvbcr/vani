package eval

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The listener binds 127.0.0.1, and the handler checks the caller again: a request that arrives
// from another address is refused before any endpoint runs.
func TestBridgeHandlerRefusesNonLoopbackCaller(t *testing.T) {
	h := newBridgeHandler(map[string]SimilarReplayEntry{}, ReplayReworkFile{}, "", nil, nil)
	for _, remote := range []string{"203.0.113.5:4242", "[2001:db8::1]:4242", "not-an-addr"} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/similar", strings.NewReader(`{"texts":[],"split":0}`))
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("remote %s: status=%d, want 403", remote, rec.Code)
		}
	}
	for _, remote := range []string{"127.0.0.1:4242", "[::1]:4242"} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/similar", strings.NewReader(`{"texts":[],"split":0}`))
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("loopback remote %s: status=%d, want 200", remote, rec.Code)
		}
	}
}

// Every phase of a bridge request is bounded.
func TestBridgeHTTPServerIsBounded(t *testing.T) {
	s := newBridgeHTTPServer(http.NotFoundHandler())
	if s.ReadHeaderTimeout <= 0 || s.ReadTimeout <= 0 || s.WriteTimeout <= 0 || s.IdleTimeout <= 0 || s.MaxHeaderBytes <= 0 {
		t.Fatalf("unbounded bridge server: %+v", s)
	}
	if s.WriteTimeout <= bridgeProxyTimeout {
		t.Fatalf("write timeout %v must exceed the live proxy timeout %v so a slow upstream gets its 502", s.WriteTimeout, bridgeProxyTimeout)
	}
}

// The replay /similar answer is quadratic in the texts: a request inside the body and text bounds
// can still match one recorded pair many times over. The pair count is bounded before the reply is
// built, so an over-bound request is refused instead of allocating every pair.
func TestBridgeSimilarReplayBoundsPairCount(t *testing.T) {
	lookup := map[string]SimilarReplayEntry{
		"academic credential\x00highest degree": {A: "Academic credential", B: "Highest degree", Cos: 0.95, Tier: "likely"},
	}
	h := newBridgeHandler(lookup, ReplayReworkFile{}, "", nil, nil)
	ask := func(n int) *httptest.ResponseRecorder {
		texts := make([]string, 0, 2*n)
		for range n {
			texts = append(texts, "Academic credential")
		}
		for range n {
			texts = append(texts, "Highest degree")
		}
		body, err := json.Marshal(similarReq{Texts: texts, Split: n, MinCos: 0.9})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/similar", strings.NewReader(string(body)))
		req.RemoteAddr = "127.0.0.1:4242"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	// 200 x 200 = 40,000 matching pairs: over the bound.
	if rec := ask(200); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("40000 pairs: status=%d (reply %d bytes), want 413", rec.Code, rec.Body.Len())
	}
	// 100 x 100 = 10,000 pairs: inside the bound, answered in full.
	rec := ask(100)
	if rec.Code != http.StatusOK {
		t.Fatalf("10000 pairs: status=%d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp similarResp
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Pairs) != 100*100 {
		t.Fatalf("10000 pairs: got %d", len(resp.Pairs))
	}
}
