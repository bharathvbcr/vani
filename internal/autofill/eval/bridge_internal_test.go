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
	h := newBridgeHandler(map[string]SimilarReplayEntry{}, ReplayReworkFile{}, "", nil, nil, nil)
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
	h := newBridgeHandler(lookup, ReplayReworkFile{}, "", nil, nil, nil)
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

func assertBridgeJSONError(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status=%d, want %d (body=%q)", rec.Code, wantStatus, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type=%q, want application/json (status=%d body=%q)", ct, rec.Code, rec.Body.String())
	}
	var payload struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response is not valid JSON: %v (body=%q)", err, rec.Body.String())
	}
	if payload.Error == "" {
		t.Fatalf("expected non-empty error field, got %+v", payload)
	}
	if payload.Code != wantCode {
		t.Fatalf("code=%q, want %q (error=%q)", payload.Code, wantCode, payload.Error)
	}
}

// Every bridge error path (400, 403, 405, 413, 421, 500, 502) returns application/json {error, code}.
func TestBridgeErrorPathsReturnJSONContract(t *testing.T) {
	rework := ReplayReworkFile{
		Version: 1,
		Portals: map[string]json.RawMessage{
			"broken": json.RawMessage(`not-json`),
			"ok":     json.RawMessage(`{"fields":[]}`),
		},
	}
	h := newBridgeHandler(map[string]SimilarReplayEntry{}, rework, "", nil, nil, nil)

	run := func(method, target, remote, host, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.RemoteAddr = remote
		if host != "" {
			req.Host = host
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 400 Bad Request (/similar invalid json, /similar bad split, /autofill invalid step, /autofill invalid json)
	assertBridgeJSONError(t, run(http.MethodPost, "http://127.0.0.1/similar", "127.0.0.1:4242", "", "{bad"), http.StatusBadRequest, "bad_request")
	assertBridgeJSONError(t, run(http.MethodPost, "http://127.0.0.1/similar", "127.0.0.1:4242", "", `{"texts":["a"],"split":5}`), http.StatusBadRequest, "bad_request")
	assertBridgeJSONError(t, run(http.MethodPost, "http://127.0.0.1/autofill?portal=ok&step=-1", "127.0.0.1:4242", "", `{}`), http.StatusBadRequest, "bad_request")
	assertBridgeJSONError(t, run(http.MethodPost, "http://127.0.0.1/autofill?portal=ok&step=1", "127.0.0.1:4242", "", `{bad`), http.StatusBadRequest, "bad_request")

	// 403 Forbidden (non-loopback caller)
	assertBridgeJSONError(t, run(http.MethodPost, "http://127.0.0.1/similar", "203.0.113.5:4242", "", `{}`), http.StatusForbidden, "forbidden")
	assertBridgeJSONError(t, run(http.MethodPost, "http://127.0.0.1/autofill?portal=ok", "203.0.113.5:4242", "", `{}`), http.StatusForbidden, "forbidden")

	// 405 Method Not Allowed
	assertBridgeJSONError(t, run(http.MethodGet, "http://127.0.0.1/similar", "127.0.0.1:4242", "", ""), http.StatusMethodNotAllowed, "method_not_allowed")
	assertBridgeJSONError(t, run(http.MethodGet, "http://127.0.0.1/autofill?portal=ok", "127.0.0.1:4242", "", ""), http.StatusMethodNotAllowed, "method_not_allowed")

	// 413 Request Entity Too Large
	bigSimilar := `{"texts":["` + strings.Repeat("x", maxSimilarBodyBytes+10) + `"],"split":0}`
	assertBridgeJSONError(t, run(http.MethodPost, "http://127.0.0.1/similar", "127.0.0.1:4242", "", bigSimilar), http.StatusRequestEntityTooLarge, "request_too_large")

	// 421 Misdirected Request (non-loopback Host)
	assertBridgeJSONError(t, run(http.MethodPost, "http://127.0.0.1/similar", "127.0.0.1:4242", "attacker.example", `{}`), http.StatusMisdirectedRequest, "misdirected_request")
	assertBridgeJSONError(t, run(http.MethodPost, "http://127.0.0.1/autofill?portal=ok", "127.0.0.1:4242", "attacker.example:80", `{}`), http.StatusMisdirectedRequest, "misdirected_request")

	// 500 Internal Server Error (malformed step replay JSON)
	assertBridgeJSONError(t, run(http.MethodPost, "http://127.0.0.1/autofill?portal=broken&step=1", "127.0.0.1:4242", "", `{}`), http.StatusInternalServerError, "internal_error")
}
