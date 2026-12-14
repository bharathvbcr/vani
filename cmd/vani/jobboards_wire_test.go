package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// TestReadBoardsJobBoardReportHooksAndReconciliation verifies through the real
// wired.readBoards path (injecting a fake egress.Doer) that:
//  1. Every registered multi-employer job board (hm, ro, dc, ad, zr) fires its
//     adapter Report hook and populates w.fetches when active.
//  2. Non-windowed search boards (hm, dc, ad) reconcile through the search-board
//     liveness tier (SearchBoardHold = 7d): an absent posting stays open past
//     the 20h Hold, closes once absent for >7d, and never triggers MassDead.
//  3. Windowed boards (ro, zr, windowed dc, windowed ad) reconcile via
//     ReconcileWindow.
//  4. A quarantined adapter (zr by default) is skipped cleanly without making
//     any HTTP request or failing the run.
func TestReadBoardsJobBoardReportHooksAndReconciliation(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	t.Setenv(adzunaAppIDEnv, "test-adzuna-id")
	t.Setenv(adzunaAppKeyEnv, "test-adzuna-key")
	t.Setenv(himalayasAPIKeyEnv, "test-hm-key")

	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	curNow := base
	origNow := now
	now = func() time.Time { return curNow }
	defer func() { now = origNow }()

	t.Run("quarantined zr is skipped cleanly with zero network calls", func(t *testing.T) {
		stateDir := t.TempDir()
		led, err := ledger.Open(filepath.Join(stateDir, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		var zrCalls atomic.Int32
		doer := funcDoer(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Host, "ziprecruiter") {
				zrCalls.Add(1)
			}
			if strings.Contains(req.URL.Host, "remoteok") {
				return jsonResp(200, `[{"legal":"notice"},{"id":"1","position":"Go Engineer","company":"RemoteCo","url":"https://remoteok.com/remote-jobs/1","description":"Build Go services."}]`), nil
			}
			return jsonResp(500, `{}`), nil
		})

		cfg := config.Default()
		cfg.Watchlist = []sources.Board{
			{ATS: posting.RemoteOK, Token: "remoteok", Company: "Remote OK"},
			{ATS: posting.ZipRecruiter, Token: "ziprecruiter", Company: "ZipRecruiter", Searches: []string{"go"}},
		}
		var warn bytes.Buffer
		w := &wired{cfg: cfg, led: led, stateDir: stateDir, warn: &warn}
		counts, err := w.readBoards(context.Background(), SourceDeps{Doer: doer}, pipeline.DropPolicy{}, nil)
		if err != nil {
			t.Fatalf("readBoards failed when zr is quarantined: %v", err)
		}
		if zrCalls.Load() != 0 {
			t.Fatalf("expected 0 HTTP calls to quarantined zr, got %d", zrCalls.Load())
		}
		if counts.Read != 1 {
			t.Fatalf("counts.Read = %d, want 1 (ro read, zr skipped); warn=%s", counts.Read, warn.String())
		}
		if !strings.Contains(warn.String(), "quarantined") {
			t.Fatalf("expected quarantine skip warning, got: %s", warn.String())
		}
	})

	t.Run("all five job boards fire Report hooks and route reconciliation", func(t *testing.T) {
		stateDir := t.TempDir()
		// Promote zr (quarantined by default) and ad (unverified by default)
		// to verified so all 5 job boards run through readBoards.
		for _, ats := range []posting.ATS{posting.ZipRecruiter, posting.Adzuna} {
			if err := saveBoardReadiness(stateDir, ats, sources.ReadinessVerified, "verified in test", base); err != nil {
				t.Fatal(err)
			}
		}
		led, err := ledger.Open(filepath.Join(stateDir, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		hmDrop := false
		dcDrop := false
		adDrop := false

		mcpResp := func(body []byte, structured string) *http.Response {
			s := string(body)
			if strings.Contains(s, `"method":"initialize"`) {
				return &http.Response{
					StatusCode: 200,
					Header: http.Header{
						"Content-Type":   []string{"application/json"},
						"Mcp-Session-Id": []string{"sess-1"},
					},
					Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`)),
				}
			}
			if strings.Contains(s, `"method":"notifications/initialized"`) {
				return jsonResp(202, ``)
			}
			// Extract numeric id from JSON-RPC request.
			id := "2"
			if idx := strings.Index(s, `"id":`); idx >= 0 {
				rest := s[idx+5:]
				if end := strings.IndexAny(rest, ",}"); end > 0 {
					id = strings.TrimSpace(rest[:end])
				}
			}
			return jsonResp(200, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"structuredContent":%s}}`, id, structured))
		}

		doer := funcDoer(func(req *http.Request) (*http.Response, error) {
			host := req.URL.Host
			switch {
			case strings.Contains(host, "himalayas.app"):
				if hmDrop {
					return jsonResp(200, `{"totalCount":1,"jobs":[{"guid":"https://himalayas.app/companies/hmco/jobs/hm-keep","title":"Keep HM","companyName":"HMCo","applicationLink":"https://himalayas.app/companies/hmco/jobs/hm-keep","description":"Stay open"}]}`), nil
				}
				return jsonResp(200, `{"totalCount":2,"jobs":[
					{"guid":"https://himalayas.app/companies/hmco/jobs/hm-keep","title":"Keep HM","companyName":"HMCo","applicationLink":"https://himalayas.app/companies/hmco/jobs/hm-keep","description":"Stay open"},
					{"guid":"https://himalayas.app/companies/hmco/jobs/hm-miss","title":"Miss HM","companyName":"HMCo","applicationLink":"https://himalayas.app/companies/hmco/jobs/hm-miss","description":"Drops on run 2"}
				]}`), nil

			case strings.Contains(host, "remoteok.com"):
				return jsonResp(200, `[{"legal":"notice"},{"id":"101","position":"Go Dev","company":"ROCo","url":"https://remoteok.com/remote-jobs/101","description":"Remote Go role"}]`), nil

			case strings.Contains(host, "ziprecruiter.com"):
				body, _ := io.ReadAll(req.Body)
				return mcpResp(body, `{"status":"OK","meta":{"count":1,"total":1},"results":[{"listing_key":"zr-1","title":"Backend Eng","company":"ZRCo","location":"US","snippet":"Build services"}]}`), nil

			case strings.Contains(host, "adzuna.com"):
				if adDrop {
					return jsonResp(200, `{"count":1,"results":[{"id":"1001","title":"Keep AD","description":"Stay","redirect_url":"https://www.adzuna.com/land/ad/1001","company":{"display_name":"ADCo"},"location":{"display_name":"US"}}]}`), nil
				}
				return jsonResp(200, `{"count":2,"results":[
					{"id":"1001","title":"Keep AD","description":"Stay","redirect_url":"https://www.adzuna.com/land/ad/1001","company":{"display_name":"ADCo"},"location":{"display_name":"US"}},
					{"id":"1002","title":"Miss AD","description":"Drops","redirect_url":"https://www.adzuna.com/land/ad/1002","company":{"display_name":"ADCo"},"location":{"display_name":"US"}}
				]}`), nil

			case strings.Contains(host, "dice.com"):
				body, _ := io.ReadAll(req.Body)
				s := string(body)
				const dcKeepGUID = "11111111-1111-1111-1111-111111111111"
				const dcMissGUID = "22222222-2222-2222-2222-222222222222"
				if strings.Contains(s, `"name":"get_job_details"`) {
					id := dcKeepGUID
					if strings.Contains(s, dcMissGUID) {
						id = dcMissGUID
					}
					return mcpResp(body, fmt.Sprintf(`{"id":%q,"guid":%q,"title":"Dice Role","companyName":"DCCo","description":"Full description","detailsPageUrl":"https://www.dice.com/job-detail/%s"}`, id, id, id)), nil
				}
				// search_jobs
				if dcDrop {
					return mcpResp(body, fmt.Sprintf(`{"data":[{"id":%q,"guid":%q,"title":"Keep DC","companyName":"DCCo","detailsPageUrl":"https://www.dice.com/job-detail/%s"}],"metadata":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`, dcKeepGUID, dcKeepGUID, dcKeepGUID)), nil
				}
				return mcpResp(body, fmt.Sprintf(`{"data":[{"id":%q,"guid":%q,"title":"Keep DC","companyName":"DCCo","detailsPageUrl":"https://www.dice.com/job-detail/%s"},{"id":%q,"guid":%q,"title":"Miss DC","companyName":"DCCo","detailsPageUrl":"https://www.dice.com/job-detail/%s"}],"metadata":{"page":1,"pageSize":100,"total":2,"totalPages":1}}`, dcKeepGUID, dcKeepGUID, dcKeepGUID, dcMissGUID, dcMissGUID, dcMissGUID)), nil
			}
			return jsonResp(404, `{}`), nil
		})

		cfg := config.Default()
		cfg.Watchlist = []sources.Board{
			{ATS: posting.Himalayas, Token: "himalayas", Company: "Himalayas", Searches: []string{"go"}},
			{ATS: posting.RemoteOK, Token: "remoteok", Company: "Remote OK"},
			{ATS: posting.ZipRecruiter, Token: "ziprecruiter", Company: "ZipRecruiter", Searches: []string{"go"}},
			{ATS: posting.Dice, Token: "dice", Company: "Dice", Searches: []string{"go"}},
			{ATS: posting.Adzuna, Token: "us", Company: "Adzuna", Searches: []string{"go"}},
			{ATS: posting.Adzuna, Token: "gb", Company: "Adzuna UK", Searches: []string{"go"}, Filters: map[string][]string{"max_days_old": {"7"}}},
		}

		// Run 1 (t=0): seed all postings and verify Report hooks populated w.fetches.
		var warn bytes.Buffer
		w := &wired{cfg: cfg, led: led, stateDir: stateDir, warn: &warn}
		counts, err := w.readBoards(context.Background(), SourceDeps{Doer: doer}, pipeline.DropPolicy{}, nil)
		if err != nil {
			t.Fatalf("run 1 readBoards: %v", err)
		}
		if counts.Read != len(cfg.Watchlist) {
			t.Fatalf("run 1 counts.Read = %d, want %d (warn=%s)", counts.Read, len(cfg.Watchlist), warn.String())
		}

		// Verify every job board's Report hook fired into w.fetches.
		snap := w.fetchSnapshot()
		for _, tc := range []struct {
			ats      posting.ATS
			token    string
			windowed bool
		}{
			{posting.Himalayas, "himalayas", false},
			{posting.RemoteOK, "remoteok", true},
			{posting.ZipRecruiter, "ziprecruiter", true},
			{posting.Dice, "dice", false},
			{posting.Adzuna, "us", false},
			{posting.Adzuna, "gb", true},
		} {
			k := fetchKey(tc.ats, tc.token)
			got, ok := snap[k]
			if !ok {
				t.Errorf("Report hook did not fire for %s/%s", tc.ats, tc.token)
				continue
			}
			if got.Windowed != tc.windowed {
				t.Errorf("%s/%s Windowed = %v, want %v", tc.ats, tc.token, got.Windowed, tc.windowed)
			}
		}

		// Run 2 (t=+1h): hm-miss, dc-miss, ad-miss drop from search results.
		hmDrop, dcDrop, adDrop = true, true, true
		curNow = base.Add(1 * time.Hour)
		w2 := &wired{cfg: cfg, led: led, stateDir: stateDir, warn: &bytes.Buffer{}}
		if _, err := w2.readBoards(context.Background(), SourceDeps{Doer: doer}, pipeline.DropPolicy{}, nil); err != nil {
			t.Fatalf("run 2 readBoards: %v", err)
		}

		// Run 3 (t=+48h): past standard 20h Hold, still within 7d SearchBoardHold.
		// All three absent search-board postings MUST remain open (Live).
		curNow = base.Add(48 * time.Hour)
		w3 := &wired{cfg: cfg, led: led, stateDir: stateDir, warn: &bytes.Buffer{}}
		if _, err := w3.readBoards(context.Background(), SourceDeps{Doer: doer}, pipeline.DropPolicy{}, nil); err != nil {
			t.Fatalf("run 3 readBoards: %v", err)
		}
		hmMissKey, err := posting.HimalayasKey("himalayas", "hmco", "hm-miss")
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []posting.Key{
			hmMissKey,
			"dc:dice:22222222-2222-2222-2222-222222222222",
			"ad:us:1002",
		} {
			rec, ok := led.Get(k)
			if !ok {
				t.Fatalf("missing key %s in ledger", k)
			}
			if rec.Status != posting.Live {
				t.Fatalf("at +48h, %s status = %q, want Live (SearchBoardHold is 7d)", k, rec.Status)
			}
		}

		// Run 4 (t=+8d) + Run 5 (t=+8d+1h): past 7d SearchBoardHold (the second
		// read clears liveness's ClockWindow jump guard) -> all three absent
		// postings close as Dead.
		curNow = base.Add(8 * 24 * time.Hour)
		w4 := &wired{cfg: cfg, led: led, stateDir: stateDir, warn: &bytes.Buffer{}}
		if _, err := w4.readBoards(context.Background(), SourceDeps{Doer: doer}, pipeline.DropPolicy{}, nil); err != nil {
			t.Fatalf("run 4 readBoards: %v", err)
		}
		curNow = base.Add(8*24*time.Hour + time.Hour)
		w5 := &wired{cfg: cfg, led: led, stateDir: stateDir, warn: &bytes.Buffer{}}
		if _, err := w5.readBoards(context.Background(), SourceDeps{Doer: doer}, pipeline.DropPolicy{}, nil); err != nil {
			t.Fatalf("run 5 readBoards: %v", err)
		}
		for _, k := range []posting.Key{
			hmMissKey,
			"dc:dice:22222222-2222-2222-2222-222222222222",
			"ad:us:1002",
		} {
			rec, ok := led.Get(k)
			if !ok {
				t.Fatalf("missing key %s in ledger", k)
			}
			if rec.Status != posting.Dead {
				t.Fatalf("at +8d, %s status = %q, want Dead after SearchBoardHold", k, rec.Status)
			}
		}
	})
}
