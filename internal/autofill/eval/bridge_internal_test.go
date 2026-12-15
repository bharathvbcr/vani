package eval

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The listener binds 127.0.0.1, and the handler checks the caller again: a request that arrives
// from another address is refused before any endpoint runs.
func TestBridgeHandlerRefusesNonLoopbackCaller(t *testing.T) {
	h := newBridgeHandler(map[string]SimilarReplayEntry{}, ReplayReworkFile{}, "", nil)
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
