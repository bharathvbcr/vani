package ziprecruiter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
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

func TestVerifyQuarantinesOn403And429AcrossAllStages(t *testing.T) {
	okSearch := func(idJSON []byte) *http.Response {
		return verifyJSONResp(200, `{"jsonrpc":"2.0","id":`+string(idJSON)+`,"result":{"structuredContent":{"status":"OK","meta":{"count":1,"total":1},"results":[{"listing_key":"zr-key-1","title":"Systems Engineer"}]}}}`)
	}

	for _, tc := range []struct {
		name       string
		failStage  string // "initialize", "offset0", "offset5"
		failStatus int
	}{
		{"initialize 403", "initialize", http.StatusForbidden},
		{"initialize 429", "initialize", http.StatusTooManyRequests},
		{"search_jobs offset 0 403", "offset0", http.StatusForbidden},
		{"search_jobs offset 0 429", "offset0", http.StatusTooManyRequests},
		{"search_jobs offset 5 403", "offset5", http.StatusForbidden},
		{"search_jobs offset 5 429", "offset5", http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
				body, _ := io.ReadAll(req.Body)
				var rpc struct {
					ID     any    `json:"id"`
					Method string `json:"method"`
					Params struct {
						Arguments map[string]any `json:"arguments"`
					} `json:"params"`
				}
				_ = json.Unmarshal(body, &rpc)
				switch rpc.Method {
				case "initialize":
					if tc.failStage == "initialize" {
						resp := verifyJSONResp(tc.failStatus, `{"error":"blocked"}`)
						resp.Header.Set("Retry-After", "0")
						return resp, nil
					}
					return &http.Response{
						StatusCode: 200,
						Header: http.Header{
							"Content-Type":   []string{"application/json"},
							"Mcp-Session-Id": []string{"sess-zr"},
						},
						Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`)),
					}, nil
				case "notifications/initialized":
					return verifyJSONResp(202, ``), nil
				case "tools/call":
					idJSON, _ := json.Marshal(rpc.ID)
					_, hasOffset := rpc.Params.Arguments["offset"]
					if !hasOffset && tc.failStage == "offset0" {
						resp := verifyJSONResp(tc.failStatus, `{"error":"blocked"}`)
						resp.Header.Set("Retry-After", "0")
						return resp, nil
					}
					if hasOffset && tc.failStage == "offset5" {
						resp := verifyJSONResp(tc.failStatus, `{"error":"blocked"}`)
						resp.Header.Set("Retry-After", "0")
						return resp, nil
					}
					return okSearch(idJSON), nil
				default:
					t.Fatalf("unexpected method %q", rpc.Method)
					return nil, nil
				}
			})

			res := Verifier().Verify(context.Background(), doer, sources.VerifyOptions{Query: "software engineer"})
			if res.OK {
				t.Fatalf("expected failure for %s", tc.name)
			}
			if res.Tier != sources.ReadinessQuarantined {
				t.Fatalf("Tier = %q, want %q (err=%q checks=%+v)", res.Tier, sources.ReadinessQuarantined, res.Error, res.Checks)
			}
		})
	}
}

func TestVerifySharesReplyValidationAndListingKeyRules(t *testing.T) {
	makeDoer := func(structuredContent string) verifyFuncDoer {
		return verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
			body, _ := io.ReadAll(req.Body)
			var rpc struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(body, &rpc)
			switch rpc.Method {
			case "initialize":
				return verifyJSONResp(200, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`), nil
			case "notifications/initialized":
				return verifyJSONResp(202, ``), nil
			default:
				idJSON, _ := json.Marshal(rpc.ID)
				return verifyJSONResp(200, `{"jsonrpc":"2.0","id":`+string(idJSON)+`,"result":{"structuredContent":`+structuredContent+`}}`), nil
			}
		})
	}

	t.Run("meta.count mismatch rejected by reply.check", func(t *testing.T) {
		res := Verify(context.Background(), makeDoer(`{"status":"OK","meta":{"count":2,"total":2},"results":[{"listing_key":"zr-key-1","title":"Engineer"}]}`), sources.VerifyOptions{})
		if res.OK {
			t.Fatalf("expected failure when meta.count != len(results)")
		}
	})

	t.Run("over-long listing_key rejected", func(t *testing.T) {
		longKey := strings.Repeat("k", maxListingKey+1)
		res := Verify(context.Background(), makeDoer(fmt.Sprintf(`{"status":"OK","meta":{"count":1,"total":1},"results":[{"listing_key":%q,"title":"Engineer"}]}`, longKey)), sources.VerifyOptions{})
		if res.OK {
			t.Fatalf("expected failure for listing_key longer than %d bytes", maxListingKey)
		}
	})

	t.Run("invalid listing_key format with colon rejected", func(t *testing.T) {
		res := Verify(context.Background(), makeDoer(`{"status":"OK","meta":{"count":1,"total":1},"results":[{"listing_key":"bad:key","title":"Engineer"}]}`), sources.VerifyOptions{})
		if res.OK {
			t.Fatalf("expected failure for listing_key containing ':'")
		}
	})
}
