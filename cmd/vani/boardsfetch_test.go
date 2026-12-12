package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/inbox"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func stubBoardsFetchDoer(t *testing.T, fn func(host string) (egress.Doer, error)) {
	t.Helper()
	orig := boardsFetchDoer
	boardsFetchDoer = fn
	t.Cleanup(func() { boardsFetchDoer = orig })
}

func TestBoardsFetchHimalayasIngestsAttributedPostings(t *testing.T) {
	_, stateDir := setup(t)
	t.Setenv(noKeychainEnv, "1")
	t.Setenv(himalayasAPIKeyEnv, "hml_test_key_98765")

	var gotAuth string
	stubBoardsFetchDoer(t, func(host string) (egress.Doer, error) {
		if host != "himalayas.app" {
			t.Fatalf("unexpected host %q", host)
		}
		return srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			gotAuth = r.Header.Get("Authorization")
			body := `{"totalCount":1,"jobs":[{"title":"ML Engineer","companyName":"Acme Labs","companySlug":"acme-labs","guid":"https://himalayas.app/companies/acme-labs/jobs/ml-engineer","applicationLink":"https://himalayas.app/companies/acme-labs/jobs/ml-engineer?utm_source=api","description":"<p>Build models</p>","pubDate":1794735000}]}`
			return srctest.Reply{Status: 200, Body: []byte(body)}, true
		}), nil
	})

	out, stderr := mustCode(t, 0, "boards", "fetch", "hm", "--search", "machine learning", "--json")
	if strings.Contains(out, "hml_test_key_98765") || strings.Contains(stderr, "hml_test_key_98765") {
		t.Fatalf("leaked API key in output: out=%q stderr=%q", out, stderr)
	}
	if gotAuth != "Bearer hml_test_key_98765" {
		t.Fatalf("Authorization = %q, want Bearer key", gotAuth)
	}
	var rep boardsFetchJSON
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, out)
	}
	if rep.Board != posting.Himalayas || rep.Fetched != 1 || rep.Queued != 1 || rep.Batches != 1 || rep.SourceName != "Himalayas" {
		t.Fatalf("unexpected reply: %+v", rep)
	}

	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close()
	k := posting.Key("hm:himalayas:acme-labs:ml-engineer")
	rec, ok := led.Get(k)
	if !ok {
		t.Fatalf("expected %s in ledger", k)
	}
	if rec.Status != posting.Live || rec.Posting.ApplyURL != "https://himalayas.app/companies/acme-labs/jobs/ml-engineer?utm_source=api" {
		t.Fatalf("unexpected ledger record: %+v", rec)
	}
	if src := posting.SourceOf(k); src.Name != "Himalayas" {
		t.Fatalf("SourceOf = %+v", src)
	}
}

func TestBoardsFetchDiceIngestsWithAttributionAndNoOrdinaryHoldChurn(t *testing.T) {
	_, stateDir := setup(t)
	t.Setenv(noKeychainEnv, "1")

	const guid1 = "46f0d513-ff59-4049-b4ab-9b45d8002fbe"
	const guid2 = "11111111-2222-3333-4444-555555555555"
	callNum := 0
	stubBoardsFetchDoer(t, func(host string) (egress.Doer, error) {
		if host != "mcp.dice.com" {
			t.Fatalf("unexpected host %q", host)
		}
		return srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			var req struct {
				ID     any            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			_ = json.Unmarshal(r.Body, &req)
			hdr := http.Header{"Content-Type": {"application/json"}}
			switch req.Method {
			case "initialize":
				return srctest.Reply{Status: 200, Header: hdr, Body: []byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{},"serverInfo":{"name":"dice","version":"1"}}}`)}, true
			case "notifications/initialized":
				return srctest.Reply{Status: 202, Header: hdr}, true
			case "tools/call":
				name, _ := req.Params["name"].(string)
				if name == "search_jobs" {
					callNum++
					var data string
					if callNum == 1 {
						data = `[{"guid":"` + guid1 + `","title":"Staff ML Engineer","companyName":"Acme","summary":"Short","postedDate":"2026-12-10T00:00:00Z","detailsPageUrl":"https://www.dice.com/job-detail/` + guid1 + `?utm_source=mcp","isRemote":true},{"guid":"` + guid2 + `","title":"Platform Engineer","companyName":"Globex","summary":"Short","postedDate":"2026-12-10T00:00:00Z","detailsPageUrl":"https://www.dice.com/job-detail/` + guid2 + `","isRemote":false}]`
					} else {
						// Second fetch omits guid2; because it folds via inbox ReconcilePartial, guid2 must NOT be closed or marked absent!
						data = `[{"guid":"` + guid1 + `","title":"Staff ML Engineer","companyName":"Acme","summary":"Short","postedDate":"2026-12-10T00:00:00Z","detailsPageUrl":"https://www.dice.com/job-detail/` + guid1 + `","isRemote":true}]`
					}
					total := 2
					if callNum > 1 {
						total = 1
					}
					payload := map[string]any{
						"data":     json.RawMessage(data),
						"metadata": map[string]any{"page": 1, "pageSize": 100, "total": total, "totalPages": 1},
					}
					resp, _ := json.Marshal(map[string]any{
						"jsonrpc": "2.0", "id": req.ID,
						"result": map[string]any{"structuredContent": payload},
					})
					return srctest.Reply{Status: 200, Header: hdr, Body: resp}, true
				}
				if name == "get_job_details" {
					resp, _ := json.Marshal(map[string]any{
						"jsonrpc": "2.0", "id": req.ID,
						"result": map[string]any{"structuredContent": map[string]any{"description": "<p>Full job description from Dice</p>"}},
					})
					return srctest.Reply{Status: 200, Header: hdr, Body: resp}, true
				}
			}
			return srctest.Reply{Status: 400}, true
		}), nil
	})

	out, _ := mustCode(t, 0, "boards", "fetch", "dc", "--search", "machine learning", "--json")
	var rep boardsFetchJSON
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, out)
	}
	if rep.Board != posting.Dice || rep.Fetched != 2 || rep.Queued != 2 || rep.SourceName != "Dice" || !strings.Contains(rep.SourceNote, "AI") {
		t.Fatalf("unexpected reply: %+v", rep)
	}

	// Second fetch only sees guid1; guid2 must remain Live with no missed_since mark.
	mustCode(t, 0, "boards", "fetch", "dc", "--search", "machine learning", "--json")

	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close()
	k2 := posting.Key("dc:dice:" + guid2)
	rec2, ok := led.Get(k2)
	if !ok || rec2.Status != posting.Live {
		t.Fatalf("guid2 should remain Live after partial re-fetch: %+v (ok=%v)", rec2, ok)
	}
	if rec2.Annotations[pipeline.MissedSinceKey] != "" {
		t.Fatalf("guid2 should have no OrdinaryHold missed_since mark: %+v", rec2.Annotations)
	}
}

func TestBoardsFetchAdzunaDryRunVerifiesPayloadWithoutLeakingCredentials(t *testing.T) {
	_, stateDir := setup(t)
	const secretID = "ADZUNA-APP-ID-SECRET-111"
	const secretKey = "ADZUNA-APP-KEY-SECRET-222"
	t.Setenv(noKeychainEnv, "1")
	t.Setenv(adzunaAppIDEnv, secretID)
	t.Setenv(adzunaAppKeyEnv, secretKey)

	stubBoardsFetchDoer(t, func(host string) (egress.Doer, error) {
		if host != "api.adzuna.com" {
			t.Fatalf("unexpected host %q", host)
		}
		return srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if !strings.Contains(r.URL, "app_id="+secretID) || !strings.Contains(r.URL, "app_key="+secretKey) {
				return srctest.Reply{Status: 401, Body: []byte(`{"exception":"AUTH_FAIL"}`)}, true
			}
			body := `{"count":1,"results":[{"id":"987654321","title":"ML Engineer","description":"Build ML","created":"2026-12-10T00:00:00Z","redirect_url":"https://www.adzuna.com/land/ad/987654321?v=abc123&utm_source=api","company":{"display_name":"Acme"},"location":{"display_name":"Austin, TX"}}]}`
			return srctest.Reply{Status: 200, Body: []byte(body)}, true
		}), nil
	})

	out, stderr := mustCode(t, 0, "boards", "fetch", "ad", "--country", "us", "--search", "machine learning", "--dry-run", "--json")
	for _, secret := range []string{secretID, secretKey} {
		if strings.Contains(out, secret) || strings.Contains(stderr, secret) {
			t.Fatalf("leaked credential %q in output: out=%q stderr=%q", secret, out, stderr)
		}
	}
	var rep boardsFetchJSON
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, out)
	}
	if !rep.DryRun || rep.Fetched != 1 || rep.Queued != 0 || rep.Batches != 0 || rep.AdzunaCheck == nil {
		t.Fatalf("unexpected dry-run reply: %+v", rep)
	}
	c := rep.AdzunaCheck
	if !c.CountExact || c.Matched != 1 || c.Listed != 1 || c.Requests != 1 || !c.RedirectURLsStable || c.RedirectURLsWithV != 1 || c.RedirectURLsWithUTM != 0 {
		t.Fatalf("unexpected adzuna check: %+v", c)
	}

	// Verify nothing was written to inbox.
	if n, err := inbox.Pending(filepath.Join(stateDir, inbox.Dir)); err != nil || n != 0 {
		t.Fatalf("dry-run wrote %d inbox file(s) (err=%v)", n, err)
	}
}

func TestBoardsFetchRejectsZipRecruiter(t *testing.T) {
	setup(t)
	_, stderr := mustCode(t, exitUsage, "boards", "fetch", "zr", "--search", "ml")
	if !strings.Contains(stderr, "browser extension") || !strings.Contains(stderr, "vani jobs ingest") {
		t.Fatalf("unexpected stderr for zr: %q", stderr)
	}
}

func TestConfigCheckWarnsOnScheduledJobBoards(t *testing.T) {
	cfgPath, _ := setup(t)
	cfg := config.Default()
	cfg.Watchlist = []sources.Board{
		{ATS: posting.Himalayas, Token: "himalayas", Company: "Himalayas", Search: "ml"},
		{ATS: posting.Dice, Token: "dice", Company: "Dice", Search: "ml"},
		{ATS: posting.Adzuna, Token: "us", Company: "Adzuna", Search: "ml"},
		{ATS: posting.ZipRecruiter, Token: "ziprecruiter", Company: "ZipRecruiter", Search: "ml"},
		{ATS: posting.RemoteOK, Token: "remoteok", Company: "Remote OK"},
	}
	cfg.AllowedHosts = append(cfg.AllowedHosts, "himalayas.app", "mcp.dice.com", "api.adzuna.com", "api.ziprecruiter.com", "remoteok.com")
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	_, stderr := mustCode(t, 0, "config", "check")
	for _, want := range []string{
		"board hm/himalayas is no longer polled on a schedule",
		"board dc/dice is no longer polled on a schedule",
		"board ad/us is no longer polled on a schedule",
		"board zr/ziprecruiter is no longer polled",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("config check stderr missing %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stderr, "remoteok") {
		t.Errorf("config check should not warn about Remote OK:\n%s", stderr)
	}
}

func TestScheduledRunSkipsOnDemandBoardsAndPollsRemoteOK(t *testing.T) {
	var warns bytes.Buffer
	roPolled := false
	srcs := apiSources(srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if strings.Contains(r.URL, "remoteok.com") {
			roPolled = true
			return srctest.Reply{Status: 200, Body: []byte(`[{"legal":"ok"}]`)}, true
		}
		t.Errorf("scheduled run must not poll %s", r.URL)
		return srctest.Reply{}, false
	}))
	wl := []sources.Board{
		{ATS: posting.Himalayas, Token: "himalayas", Company: "Himalayas", Search: "ml"},
		{ATS: posting.Dice, Token: "dice", Company: "Dice", Search: "ml"},
		{ATS: posting.Adzuna, Token: "us", Company: "Adzuna", Search: "ml"},
		{ATS: posting.ZipRecruiter, Token: "ziprecruiter", Company: "ZipRecruiter", Search: "ml"},
		{ATS: posting.RemoteOK, Token: "remoteok", Company: "Remote OK"},
	}
	reconcile := func(_ context.Context, _ sources.Board, _ []posting.Posting, _ time.Time) (pipeline.Summary, error) {
		return pipeline.Summary{}, nil
	}
	rep, err := listBoards(context.Background(), wl, srcs, nil, reconcile, func(f string, a ...any) {
		warns.WriteString(strings.TrimSpace(f) + "\n")
	}, "")
	if err != nil {
		t.Fatalf("listBoards error: %v", err)
	}
	if !roPolled {
		t.Fatal("expected Remote OK to be polled in scheduled run")
	}
	if rep.Read != 1 || rep.Skipped != 4 || rep.Failed != 0 {
		t.Fatalf("unexpected board report: Read=%d Skipped=%d Failed=%d", rep.Read, rep.Skipped, rep.Failed)
	}
}
