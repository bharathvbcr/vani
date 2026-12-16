package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type funcDoer func(*http.Request) (*http.Response, error)

func (f funcDoer) Do(_ context.Context, req *http.Request) (*http.Response, error) { return f(req) }

func jsonResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func noVerifyWait(context.Context, time.Duration) error { return nil }

func TestVerifyAdzunaPromotesToVerifiedAndChecksAllAssumptions(t *testing.T) {
	stateDir := t.TempDir()
	secretAppID := "app-id-secret-123"
	secretAppKey := "app-key-secret-456"

	var calls int
	doer := funcDoer(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Host != "api.adzuna.com" {
			t.Errorf("unexpected host %q", req.URL.Host)
		}
		q := req.URL.Query()
		if q.Get("app_id") != secretAppID || q.Get("app_key") != secretAppKey {
			t.Errorf("missing credentials in query")
		}
		switch {
		case strings.HasSuffix(req.URL.Path, "/search/1"):
			return jsonResp(200, `{
				"count": 1,
				"results": [
					{
						"id": "1001",
						"title": "Staff Go Engineer",
						"description": "Build distributed systems in Go.",
						"redirect_url": "https://www.adzuna.com/land/ad/1001",
						"created": "2026-04-01T12:00:00Z",
						"company": {"display_name": "Acme Corp"},
						"location": {"display_name": "San Francisco, CA"}
					}
				]
			}`), nil
		case strings.HasSuffix(req.URL.Path, "/search/2"):
			return jsonResp(200, `{
				"count": 1,
				"results": []
			}`), nil
		default:
			return jsonResp(404, `{}`), nil
		}
	})

	fixedNow := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)
	res := verifySourceWith(context.Background(), posting.Adzuna, doer, verifyOptions{
		Query:    "go engineer",
		Country:  "us",
		StateDir: stateDir,
		AdzunaCreds: func(context.Context) (string, string, error) {
			return secretAppID, secretAppKey, nil
		},
		Wait: noVerifyWait,
		Now:  func() time.Time { return fixedNow },
	})
	if !res.OK {
		t.Fatalf("verify adzuna failed: err=%q checks=%+v", res.Error, res.Checks)
	}
	if res.Tier != sources.ReadinessVerified {
		t.Fatalf("tier = %q, want verified", res.Tier)
	}
	if calls < 2 {
		t.Fatalf("expected at least 2 calls (page 1 + page 2), got %d", calls)
	}
	// Verify all 4 Adzuna assumptions are checked and pass.
	wantChecks := map[string]bool{
		"payload_shape":          false,
		"count_exactness":        false,
		"paging_past_last":       false,
		"redirect_url_stability": false,
	}
	for _, c := range res.Checks {
		if _, ok := wantChecks[c.Name]; ok {
			if !c.OK {
				t.Errorf("check %q failed: %s", c.Name, c.Detail)
			}
			wantChecks[c.Name] = true
		}
	}
	for name, seen := range wantChecks {
		if !seen {
			t.Errorf("missing expected check %q", name)
		}
	}
	// Verify persisted readiness state.
	got, _ := readinessOf(stateDir, posting.Adzuna)
	if got.Tier != sources.ReadinessVerified || !got.VerifiedAt.Equal(fixedNow) {
		t.Fatalf("persisted readiness = %+v, want verified at %v", got, fixedNow)
	}
}

func TestVerifyAdzunaRedactsSecretsOnFailure(t *testing.T) {
	stateDir := t.TempDir()
	secretAppID := "secret-id-999"
	secretAppKey := "secret-key-888"

	doer := funcDoer(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("dial error for " + req.URL.String())
	})
	res := verifySourceWith(context.Background(), posting.Adzuna, doer, verifyOptions{
		StateDir: stateDir,
		AdzunaCreds: func(context.Context) (string, string, error) {
			return secretAppID, secretAppKey, nil
		},
	})
	if res.OK {
		t.Fatalf("expected failure")
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), secretAppID) || strings.Contains(string(raw), secretAppKey) {
		t.Fatalf("secret leaked in verifyResult: %s", string(raw))
	}
	if got, _ := readinessOf(stateDir, posting.Adzuna); got.Tier != sources.ReadinessUnverified {
		t.Fatalf("tier after failed verify = %q, want unverified", got.Tier)
	}
}

func TestVerifyHimalayasKeyless429GivesActionableError(t *testing.T) {
	stateDir := t.TempDir()
	doer := funcDoer(func(req *http.Request) (*http.Response, error) {
		resp := jsonResp(429, `{"error":"rate limited"}`)
		resp.Header.Set("Retry-After", "0")
		return resp, nil
	})
	res := verifySourceWith(context.Background(), posting.Himalayas, doer, verifyOptions{
		StateDir: stateDir,
		HmlCreds: func(context.Context) (string, error) { return "", nil },
	})
	if res.OK {
		t.Fatalf("expected failure on 429")
	}
	if !strings.Contains(res.Error, "VANI_HIMALAYAS_API_KEY") {
		t.Fatalf("error = %q, want actionable VANI_HIMALAYAS_API_KEY guidance", res.Error)
	}
}

func TestVerifyHimalayasSuccessWithBearerKey(t *testing.T) {
	stateDir := t.TempDir()
	var gotAuth string
	doer := funcDoer(func(req *http.Request) (*http.Response, error) {
		gotAuth = req.Header.Get("Authorization")
		if req.URL.Query().Get("page") == "1" {
			return jsonResp(200, `{
				"totalCount": 1,
				"jobs": [{
					"guid": "https://himalayas.app/companies/cloudco/jobs/platform-engineer",
					"title": "Platform Engineer",
					"companyName": "CloudCo",
					"applicationLink": "https://himalayas.app/companies/cloudco/jobs/platform-engineer"
				}]
			}`), nil
		}
		return jsonResp(200, `{"totalCount": 1, "jobs": []}`), nil
	})
	res := verifySourceWith(context.Background(), posting.Himalayas, doer, verifyOptions{
		StateDir: stateDir,
		HmlCreds: func(context.Context) (string, error) { return "hml_token_xyz", nil },
	})
	if !res.OK {
		t.Fatalf("verify himalayas failed: err=%q checks=%+v", res.Error, res.Checks)
	}
	if gotAuth != "Bearer hml_token_xyz" {
		t.Fatalf("Authorization header = %q, want Bearer hml_token_xyz", gotAuth)
	}
	if res.Tier != sources.ReadinessVerified {
		t.Fatalf("tier = %q, want verified", res.Tier)
	}
}

// diceOKDoer answers Dice's MCP initialize and search like a healthy board.
// diceOKGUID is a guid the Dice adapter accepts (a UUID).
const diceOKGUID = "0b6f3c2a-6d1e-4c8b-9a57-3f2e1d0c9b8a"

func diceOKDoer() funcDoer {
	return diceDoer(diceOKGUID, "https://www.dice.com/job-detail/"+diceOKGUID)
}

// diceDoer answers the MCP handshake and every search_jobs page with one row
// carrying guid and detailsPageUrl page.
func diceDoer(guid, page string) funcDoer {
	row, _ := json.Marshal(map[string]string{"guid": guid, "title": "Go Developer", "companyName": "TechCo", "detailsPageUrl": page})
	return funcDoer(func(req *http.Request) (*http.Response, error) {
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
					"Mcp-Session-Id": []string{"sess-1"},
				},
				Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`)),
			}, nil
		case "notifications/initialized":
			return jsonResp(202, ``), nil
		default:
			idJSON, _ := json.Marshal(rpc.ID)
			return jsonResp(200, `{"jsonrpc":"2.0","id":`+string(idJSON)+`,"result":{"structuredContent":{"data":[`+string(row)+`],"metadata":{"page":1,"pageSize":5,"total":1,"totalPages":1}}}}`), nil
		}
	})
}

func TestVerifyDiceSuccess(t *testing.T) {
	stateDir := t.TempDir()
	doer := diceOKDoer()
	res := verifySourceWith(context.Background(), posting.Dice, doer, verifyOptions{
		StateDir: stateDir,
	})
	if !res.OK {
		t.Fatalf("verify dice failed: err=%q checks=%+v", res.Error, res.Checks)
	}
	if res.Tier != sources.ReadinessVerified {
		t.Fatalf("tier = %q, want verified", res.Tier)
	}
}

func TestVerifyZipRecruiterQuarantineAndPromotion(t *testing.T) {
	stateDir := t.TempDir()
	// 1. Blocked with 403 keeps zr quarantined.
	blocked := funcDoer(func(req *http.Request) (*http.Response, error) {
		return jsonResp(403, `{"error":"blocked"}`), nil
	})
	res := verifySourceWith(context.Background(), posting.ZipRecruiter, blocked, verifyOptions{StateDir: stateDir})
	if res.OK {
		t.Fatalf("expected failure on 403")
	}
	if res.Tier != sources.ReadinessQuarantined {
		t.Fatalf("tier = %q, want quarantined", res.Tier)
	}
	if got, _ := readinessOf(stateDir, posting.ZipRecruiter); got.Tier != sources.ReadinessQuarantined {
		t.Fatalf("persisted tier = %q, want quarantined", got.Tier)
	}

	// 2. Passing MCP probe promotes zr to verified.
	var searchCalls int
	okDoer := funcDoer(func(req *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(req.Body)
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if err := json.Unmarshal(body, &rpc); err != nil {
			t.Fatalf("unmarshal rpc body: %v", err)
		}
		switch rpc.Method {
		case "initialize":
			return &http.Response{
				StatusCode: 200,
				Header: http.Header{
					"Content-Type":   []string{"application/json"},
					"Mcp-Session-Id": []string{"sess-zr"},
				},
				Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`)),
			}, nil
		case "notifications/initialized":
			return jsonResp(202, ``), nil
		case "tools/call":
			searchCalls++
			if rpc.Params.Name != "search_jobs" {
				t.Fatalf("call %d tool name = %q, want search_jobs", searchCalls, rpc.Params.Name)
			}
			args := rpc.Params.Arguments
			if got, ok := args["job_role"].(string); !ok || got != defaultVerifyQuery {
				t.Fatalf("call %d job_role = %#v, want %q", searchCalls, args["job_role"], defaultVerifyQuery)
			}
			if got, ok := args["country_admin_code"].(string); !ok || got != "US" {
				t.Fatalf("call %d country_admin_code = %#v, want %q", searchCalls, args["country_admin_code"], "US")
			}
			if _, hasQuery := args["query"]; hasQuery {
				t.Fatalf("call %d unexpectedly sent query argument: %#v", searchCalls, args)
			}
			if _, hasCountry := args["country"]; hasCountry {
				t.Fatalf("call %d unexpectedly sent country argument: %#v", searchCalls, args)
			}
			switch searchCalls {
			case 1:
				if _, hasOffset := args["offset"]; hasOffset {
					t.Fatalf("call 1 unexpectedly sent offset argument: %#v", args["offset"])
				}
			case 2:
				if got, ok := args["offset"].(float64); !ok || got != 5 {
					t.Fatalf("call 2 offset = %#v, want 5", args["offset"])
				}
			default:
				t.Fatalf("unexpected tools/call #%d", searchCalls)
			}
			idJSON, _ := json.Marshal(rpc.ID)
			return jsonResp(200, `{"jsonrpc":"2.0","id":`+string(idJSON)+`,"result":{"structuredContent":{"status":"OK","meta":{"count":1,"total":1},"results":[{"listing_key":"zr-key-1","title":"Systems Engineer"}]}}}`), nil
		default:
			t.Fatalf("unexpected MCP method %q", rpc.Method)
			return nil, nil
		}
	})
	res = verifySourceWith(context.Background(), posting.ZipRecruiter, okDoer, verifyOptions{StateDir: stateDir})
	if !res.OK {
		t.Fatalf("verify ziprecruiter failed: err=%q checks=%+v", res.Error, res.Checks)
	}
	if searchCalls != 2 {
		t.Fatalf("search_jobs calls = %d, want 2", searchCalls)
	}
	if res.Tier != sources.ReadinessVerified {
		t.Fatalf("tier = %q, want verified", res.Tier)
	}
	if got, _ := readinessOf(stateDir, posting.ZipRecruiter); got.Tier != sources.ReadinessVerified {
		t.Fatalf("persisted tier = %q, want verified", got.Tier)
	}
}

func TestConfigCheckAndStatusExposeReadiness(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	stateDir := filepath.Join(dir, "state")

	cfg := config.Default()
	cfg.Watchlist = []sources.Board{
		{ATS: posting.Adzuna, Token: "us", Company: "Adzuna", Searches: []string{"go"}},
		{ATS: posting.ZipRecruiter, Token: "ziprecruiter", Company: "ZipRecruiter", Searches: []string{"go"}},
	}
	cfg.AllowedHosts = append(cfg.AllowedHosts, "api.adzuna.com", "api.ziprecruiter.com")
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. `vani config check` warns for unverified ad and quarantined zr, but exits 0.
	var stdout, stderr bytes.Buffer
	e := &env{configPath: cfgPath, stateDir: stateDir, stdout: &stdout, stderr: &stderr}
	if code := runEnv(e, []string{"config", "check"}); code != exitOK {
		t.Fatalf("config check exited %d, stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "warning: board ad/") || !strings.Contains(stderr.String(), "warning: board zr/") {
		t.Fatalf("expected readiness warnings on stderr, got: %s", stderr.String())
	}

	// 2. `vani config check --json` includes job_boards.
	stdout.Reset()
	stderr.Reset()
	if code := runEnv(e, []string{"config", "check", "--json"}); code != exitOK {
		t.Fatalf("config check --json exited %d, stderr=%s", code, stderr.String())
	}
	var chk configCheckReply
	if err := json.Unmarshal(stdout.Bytes(), &chk); err != nil {
		t.Fatalf("decode config check json: %v", err)
	}
	if len(chk.JobBoards) == 0 {
		t.Fatalf("expected job_boards in config check --json")
	}

	// 3. `vani status --json` includes job_boards with ad=unverified and zr=quarantined.
	stdout.Reset()
	stderr.Reset()
	if code := runEnv(e, []string{"status", "--json"}); code != exitOK {
		t.Fatalf("status --json exited %d, stderr=%s", code, stderr.String())
	}
	var st statusJSON
	if err := json.Unmarshal(stdout.Bytes(), &st); err != nil {
		t.Fatalf("decode status json: %v", err)
	}
	tiers := map[posting.ATS]sources.ReadinessTier{}
	for _, b := range st.JobBoards {
		tiers[b.ATS] = b.Tier
	}
	if tiers[posting.Adzuna] != sources.ReadinessUnverified {
		t.Fatalf("ad tier = %q, want unverified", tiers[posting.Adzuna])
	}
	if tiers[posting.ZipRecruiter] != sources.ReadinessQuarantined {
		t.Fatalf("zr tier = %q, want quarantined", tiers[posting.ZipRecruiter])
	}

	// 4. Text `vani status` surfaces unverified/quarantined watched job boards.
	stdout.Reset()
	stderr.Reset()
	if code := runEnv(e, []string{"status"}); code != exitOK {
		t.Fatalf("status exited %d, stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "ad Adzuna") || !strings.Contains(stdout.String(), "unverified") {
		t.Fatalf("expected ad readiness line in status output, got:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "zr ZipRecruiter") || !strings.Contains(stdout.String(), "quarantined") {
		t.Fatalf("expected zr readiness line in status output, got:\n%s", stdout.String())
	}
}

// Redirect stability is proven only by comparing at least one URL: an empty
// search, or two first pages that share no id, compare nothing, and that is
// inconclusive, not a pass that promotes the board.
func TestVerifyAdzunaStabilityNeedsAComparison(t *testing.T) {
	for _, tc := range []struct {
		name  string
		page1 func(call int) string
	}{
		{"empty search", func(int) string { return `{"count":0,"results":[]}` }},
		{"no shared ids", func(call int) string {
			id := 2001 + call
			return fmt.Sprintf(`{"count":1,"results":[{"id":"%d","title":"Go Engineer","redirect_url":"https://www.adzuna.com/land/ad/%d"}]}`, id, id)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			page1Calls := 0
			doer := funcDoer(func(req *http.Request) (*http.Response, error) {
				if strings.HasSuffix(req.URL.Path, "/search/1") {
					page1Calls++
					return jsonResp(200, tc.page1(page1Calls)), nil
				}
				return jsonResp(200, `{"count":0,"results":[]}`), nil
			})
			res := verifySourceWith(context.Background(), posting.Adzuna, doer, verifyOptions{
				StateDir:    stateDir,
				AdzunaCreds: func(context.Context) (string, string, error) { return "id-1", "key-1", nil },
				Wait:        noVerifyWait,
			})
			if res.OK || res.Tier == sources.ReadinessVerified {
				t.Fatalf("verify passed with nothing compared: %+v", res)
			}
			var stab *sources.VerifyCheck
			for i := range res.Checks {
				if res.Checks[i].Name == "redirect_url_stability" {
					stab = &res.Checks[i]
				}
			}
			if stab == nil || stab.OK || !strings.Contains(stab.Detail, "inconclusive") {
				t.Errorf("redirect_url_stability = %+v, want an inconclusive failure", stab)
			}
			if got, ok := readinessOf(stateDir, posting.Adzuna); ok && got.Tier == sources.ReadinessVerified {
				t.Errorf("persisted tier = %q, want the current tier kept", got.Tier)
			}
		})
	}
}

// Verification judges a row's identity as the adapter does: a guid that is not
// a UUID, or a detailsPageUrl that is not the job's own page, is a row the
// adapter would refuse, so the board is not recorded as Verified.
func TestVerifyDiceRefusesRowsTheAdapterRefuses(t *testing.T) {
	for _, tc := range []struct{ name, guid, page string }{
		{"guid not a UUID", "dc-1", "https://www.dice.com/job-detail/dc-1"},
		{"page of another job", diceOKGUID, "https://www.dice.com/job-detail/11111111-2222-3333-4444-555555555555"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			res := verifySourceWith(context.Background(), posting.Dice, diceDoer(tc.guid, tc.page), verifyOptions{StateDir: stateDir})
			if res.OK || !res.VerifiedAt.IsZero() {
				t.Fatalf("verify passed a row the adapter refuses: %+v", res)
			}
			if got, ok := readinessOf(stateDir, posting.Dice); ok && !got.VerifiedAt.IsZero() {
				t.Errorf("persisted readiness = %+v, want no verification recorded", got)
			}
		})
	}
}

func TestVerifyAdzunaHighCountAndPacing(t *testing.T) {
	stateDir := t.TempDir()
	const totalCount = 60000
	const wantPastPage = 1202 // 60000/50 + 2, past old 1000 clamp

	var waits []time.Duration
	clk := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)
	doer := funcDoer(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/search/1"):
			return jsonResp(200, fmt.Sprintf(`{
				"count": %d,
				"results": [{
					"id": "1001",
					"title": "Staff Go Engineer",
					"redirect_url": "http://www.adzuna.com/land/ad/1001?utm%%5Fsource=x&v=1"
				}]
			}`, totalCount)), nil
		case strings.HasSuffix(req.URL.Path, fmt.Sprintf("/search/%d", wantPastPage)):
			return jsonResp(200, fmt.Sprintf(`{"count": %d, "results": []}`, totalCount)), nil
		default:
			t.Errorf("unexpected Adzuna path %q", req.URL.Path)
			return jsonResp(404, `{}`), nil
		}
	})

	res := verifySourceWith(context.Background(), posting.Adzuna, doer, verifyOptions{
		Query:    "software engineer",
		Country:  "us",
		StateDir: stateDir,
		AdzunaCreds: func(context.Context) (string, string, error) {
			return "app-id-high", "app-key-high", nil
		},
		Now: func() time.Time { return clk },
		Wait: func(_ context.Context, d time.Duration) error {
			waits = append(waits, d)
			clk = clk.Add(d)
			return nil
		},
	})
	if !res.OK || res.Tier != sources.ReadinessVerified {
		t.Fatalf("verify adzuna high-count failed: err=%q tier=%q checks=%+v", res.Error, res.Tier, res.Checks)
	}
	if len(waits) != 2 || waits[0] != adzuna.MinGap || waits[1] != adzuna.MinGap {
		t.Fatalf("waits = %v, want two %v waits", waits, adzuna.MinGap)
	}
	if got, _ := readinessOf(stateDir, posting.Adzuna); got.Tier != sources.ReadinessVerified {
		t.Fatalf("persisted tier = %q, want verified", got.Tier)
	}
}

func TestVerifyHimalayasCredsErrorAndStrictRules(t *testing.T) {
	t.Run("HmlCreds error fails without keyless fallback", func(t *testing.T) {
		stateDir := t.TempDir()
		called := false
		doer := funcDoer(func(req *http.Request) (*http.Response, error) {
			called = true
			return jsonResp(200, `{"totalCount":0,"jobs":[]}`), nil
		})
		res := verifySourceWith(context.Background(), posting.Himalayas, doer, verifyOptions{
			StateDir: stateDir,
			HmlCreds: func(context.Context) (string, error) { return "", errors.New("keychain unavailable") },
		})
		if res.OK {
			t.Fatalf("expected failure on HmlCreds error")
		}
		if called {
			t.Fatalf("unexpected HTTP request after HmlCreds error")
		}
		if !strings.Contains(res.Error, "keychain unavailable") {
			t.Fatalf("error = %q, want keychain unavailable", res.Error)
		}
	})

	t.Run("companySlug mismatch fails link_stability", func(t *testing.T) {
		stateDir := t.TempDir()
		doer := funcDoer(func(req *http.Request) (*http.Response, error) {
			if req.URL.Query().Get("page") == "1" {
				return jsonResp(200, `{
					"totalCount": 1,
					"jobs": [{
						"guid": "https://himalayas.app/companies/cloudco/jobs/platform-engineer",
						"title": "Platform Engineer",
						"companyName": "CloudCo",
						"companySlug": "wrongco",
						"applicationLink": "https://himalayas.app/companies/cloudco/jobs/platform-engineer"
					}]
				}`), nil
			}
			return jsonResp(200, `{"totalCount": 1, "jobs": []}`), nil
		})
		res := verifySourceWith(context.Background(), posting.Himalayas, doer, verifyOptions{
			StateDir: stateDir,
		})
		if res.OK {
			t.Fatalf("expected failure on companySlug mismatch, got %+v", res)
		}
	})
}

func TestVerifyDiceRetriesUpstream429ToolError(t *testing.T) {
	t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))
	stateDir := t.TempDir()
	row, _ := json.Marshal(map[string]string{
		"guid":           diceOKGUID,
		"title":          "Go Developer",
		"companyName":    "TechCo",
		"detailsPageUrl": "https://www.dice.com/job-detail/" + diceOKGUID,
	})
	var searchCalls int
	doer := funcDoer(func(req *http.Request) (*http.Response, error) {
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
					"Mcp-Session-Id": []string{"sess-dice-429"},
				},
				Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`)),
			}, nil
		case "notifications/initialized":
			return jsonResp(202, ``), nil
		default:
			searchCalls++
			idJSON, _ := json.Marshal(rpc.ID)
			if searchCalls == 1 {
				return jsonResp(200, `{"jsonrpc":"2.0","id":`+string(idJSON)+`,"result":{"isError":true,"content":[{"type":"text","text":"API request failed with status 502: The Job Search API request failed with status 429"}]}}`), nil
			}
			return jsonResp(200, `{"jsonrpc":"2.0","id":`+string(idJSON)+`,"result":{"structuredContent":{"data":[`+string(row)+`],"metadata":{"page":1,"pageSize":10,"total":1,"totalPages":1}}}}`), nil
		}
	})

	res := verifySourceWith(context.Background(), posting.Dice, doer, verifyOptions{StateDir: stateDir})
	if !res.OK || res.Tier != sources.ReadinessVerified {
		t.Fatalf("verify dice after 429 retry failed: err=%q tier=%q checks=%+v", res.Error, res.Tier, res.Checks)
	}
	if searchCalls != 3 {
		t.Fatalf("searchCalls = %d, want 3", searchCalls)
	}
	if got, _ := readinessOf(stateDir, posting.Dice); got.Tier != sources.ReadinessVerified {
		t.Fatalf("persisted tier = %q, want verified", got.Tier)
	}
}

func TestVerifyZipRecruiterQuarantinesOnSearchJobs403And429(t *testing.T) {
	t.Cleanup(srcutil.SetWaitForTest(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))

	for _, tc := range []struct {
		name       string
		failStage  string // "offset0" or "offset5"
		failStatus int
	}{
		{"offset 0 HTTP 403", "offset0", http.StatusForbidden},
		{"offset 0 HTTP 429", "offset0", http.StatusTooManyRequests},
		{"offset 5 HTTP 403", "offset5", http.StatusForbidden},
		{"offset 5 HTTP 429", "offset5", http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			// Start from Verified so persistence of ReadinessQuarantined is proven.
			if err := saveBoardReadiness(stateDir, posting.ZipRecruiter, sources.ReadinessVerified, "previously verified", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			doer := funcDoer(func(req *http.Request) (*http.Response, error) {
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
					return &http.Response{
						StatusCode: 200,
						Header: http.Header{
							"Content-Type":   []string{"application/json"},
							"Mcp-Session-Id": []string{"sess-zr"},
						},
						Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`)),
					}, nil
				case "notifications/initialized":
					return jsonResp(202, ``), nil
				default:
					_, hasOffset := rpc.Params.Arguments["offset"]
					if (!hasOffset && tc.failStage == "offset0") || (hasOffset && tc.failStage == "offset5") {
						resp := jsonResp(tc.failStatus, `{"error":"blocked"}`)
						resp.Header.Set("Retry-After", "0")
						return resp, nil
					}
					idJSON, _ := json.Marshal(rpc.ID)
					return jsonResp(200, `{"jsonrpc":"2.0","id":`+string(idJSON)+`,"result":{"structuredContent":{"status":"OK","meta":{"count":1,"total":1},"results":[{"listing_key":"zr-key-1","title":"Systems Engineer"}]}}}`), nil
				}
			})

			res := verifySourceWith(context.Background(), posting.ZipRecruiter, doer, verifyOptions{StateDir: stateDir})
			if res.OK {
				t.Fatalf("expected failure for %s", tc.name)
			}
			if res.Tier != sources.ReadinessQuarantined {
				t.Fatalf("res.Tier = %q, want quarantined (err=%q checks=%+v)", res.Tier, res.Error, res.Checks)
			}
			if got, _ := readinessOf(stateDir, posting.ZipRecruiter); got.Tier != sources.ReadinessQuarantined {
				t.Fatalf("persisted tier = %q, want quarantined", got.Tier)
			}
		})
	}
}
