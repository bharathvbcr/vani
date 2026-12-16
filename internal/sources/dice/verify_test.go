package dice

import (
	"context"
	"encoding/json"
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

const verifyOKGUID = "0b6f3c2a-6d1e-4c8b-9a57-3f2e1d0c9b8a"

func TestVerifyRetriesUpstream429ToolError(t *testing.T) {
	var searchCalls int
	row, _ := json.Marshal(map[string]string{
		"guid":           verifyOKGUID,
		"title":          "Go Developer",
		"companyName":    "TechCo",
		"detailsPageUrl": "https://www.dice.com/job-detail/" + verifyOKGUID,
	})
	doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(req.Body)
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &rpc)
		switch rpc.Method {
		case "initialize":
			return &http.Response{
				StatusCode: 200,
				Header: http.Header{
					"Content-Type":   []string{"application/json"},
					"Mcp-Session-Id": []string{"sess-dice"},
				},
				Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`)),
			}, nil
		case "notifications/initialized":
			return verifyJSONResp(202, ``), nil
		case "tools/call":
			searchCalls++
			idJSON, _ := json.Marshal(rpc.ID)
			if searchCalls == 1 {
				return verifyJSONResp(200, `{"jsonrpc":"2.0","id":`+string(idJSON)+`,"result":{"isError":true,"content":[{"type":"text","text":"API request failed with status 502: The Job Search API request failed with status 429"}]}}`), nil
			}
			return verifyJSONResp(200, `{"jsonrpc":"2.0","id":`+string(idJSON)+`,"result":{"structuredContent":{"data":[`+string(row)+`],"metadata":{"page":1,"pageSize":10,"total":1,"totalPages":1}}}}`), nil
		default:
			t.Fatalf("unexpected method %q", rpc.Method)
			return nil, nil
		}
	})

	res := Verifier().Verify(context.Background(), doer, sources.VerifyOptions{Query: "go"})
	if !res.OK {
		t.Fatalf("Verify failed after retryable 429 tool error: err=%q checks=%+v", res.Error, res.Checks)
	}
	if searchCalls != 3 {
		t.Fatalf("search_jobs calls = %d, want 3 (1 rate-limited + 1 retry for page 1 + 1 for page 2)", searchCalls)
	}
}

func TestVerifyFailsPagingOnUndecodablePage2Rows(t *testing.T) {
	row, _ := json.Marshal(map[string]string{
		"guid":           verifyOKGUID,
		"title":          "Go Developer",
		"companyName":    "TechCo",
		"detailsPageUrl": "https://www.dice.com/job-detail/" + verifyOKGUID,
	})
	for _, tc := range []struct {
		name   string
		page2  string
		wantOK bool
	}{
		{"numeric guid on page 2", `[{"guid":123}]`, false},
		{"non-object row on page 2", `["x"]`, false},
		{"valid empty page 2", `[]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
				body, _ := io.ReadAll(req.Body)
				var rpc struct {
					ID     any    `json:"id"`
					Method string `json:"method"`
					Params struct {
						Arguments struct {
							Page int `json:"page_number"`
						} `json:"arguments"`
					} `json:"params"`
				}
				_ = json.Unmarshal(body, &rpc)
				switch rpc.Method {
				case "initialize":
					return verifyJSONResp(200, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`), nil
				case "notifications/initialized":
					return verifyJSONResp(202, ``), nil
				default:
					idJSON, _ := json.Marshal(rpc.ID)
					data := "[" + string(row) + "]"
					if rpc.Params.Arguments.Page == 2 {
						data = tc.page2
					}
					return verifyJSONResp(200, `{"jsonrpc":"2.0","id":`+string(idJSON)+`,"result":{"structuredContent":{"data":`+data+`,"metadata":{"page":1,"pageSize":10,"total":2,"totalPages":2}}}}`), nil
				}
			})
			res := Verify(context.Background(), doer, sources.VerifyOptions{})
			if res.OK != tc.wantOK {
				t.Fatalf("OK = %v, want %v (err=%q checks=%+v)", res.OK, tc.wantOK, res.Error, res.Checks)
			}
			for _, c := range res.Checks {
				if c.Name == "paging" && c.OK != tc.wantOK {
					t.Errorf("paging check = %+v, want OK=%v", c, tc.wantOK)
				}
			}
		})
	}
}

func TestVerifyUsesCheckIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, guid, page string
	}{
		{"non-UUID guid", "not-a-uuid", "https://www.dice.com/job-detail/not-a-uuid"},
		{"mismatched detailsPageUrl", verifyOKGUID, "https://www.dice.com/job-detail/11111111-2222-3333-4444-555555555555"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, _ := json.Marshal(map[string]string{
				"guid":           tc.guid,
				"title":          "Go Developer",
				"companyName":    "TechCo",
				"detailsPageUrl": tc.page,
			})
			doer := verifyFuncDoer(func(req *http.Request) (*http.Response, error) {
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
					return verifyJSONResp(200, `{"jsonrpc":"2.0","id":`+string(idJSON)+`,"result":{"structuredContent":{"data":[`+string(row)+`],"metadata":{"page":1,"pageSize":10,"total":1,"totalPages":1}}}}`), nil
				}
			})
			res := Verify(context.Background(), doer, sources.VerifyOptions{})
			if res.OK {
				t.Fatalf("expected failure for %s, got %+v", tc.name, res)
			}
		})
	}
}
