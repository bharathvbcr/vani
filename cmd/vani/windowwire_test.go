package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
	"github.com/bharathvbcr/Vani/internal/sources/himalayas"
	"github.com/bharathvbcr/Vani/internal/sources/remoteok"
)

type wiredFakeDoer struct {
	mu           sync.Mutex
	himalayasKey string
}

func (f *wiredFakeDoer) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	jsonResp := func(status int, body string, hdr map[string]string) *http.Response {
		h := make(http.Header)
		h.Set("Content-Type", "application/json")
		for k, v := range hdr {
			h.Set(k, v)
		}
		return &http.Response{
			StatusCode: status,
			Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
			Header:     h,
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}
	}

	switch req.URL.Host {
	case "remoteok.com":
		return jsonResp(200, `[
			{"legal":"notice"},
			{"id":"101","slug":"ml-101","epoch":1762000000,"company":"Acme","position":"ML Engineer 1","description":"Build models.","url":"https://remoteok.com/remote-jobs/ml-101"}
		]`, nil), nil

	case "himalayas.app":
		f.mu.Lock()
		f.himalayasKey = req.Header.Get("Authorization")
		f.mu.Unlock()
		return jsonResp(200, `{
			"totalCount": 1,
			"offset": 0,
			"limit": 20,
			"jobs": [{
				"guid": "https://himalayas.app/companies/acme/jobs/ml-1",
				"title": "ML Engineer 1",
				"companyName": "Acme",
				"description": "<p>Build models.</p>",
				"applicationLink": "https://himalayas.app/companies/acme/jobs/ml-1",
				"pubDate": 1762000000
			}]
		}`, nil), nil

	case "mcp.dice.com":
		body, _ := io.ReadAll(req.Body)
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.Unmarshal(body, &rpc)
		switch rpc.Method {
		case "initialize":
			return jsonResp(200, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{},"serverInfo":{"name":"dice","version":"1.0"}}}`, map[string]string{
				"Mcp-Session-Id": "test-session-1",
			}), nil
		case "notifications/initialized":
			return jsonResp(202, ``, nil), nil
		case "tools/call":
			if rpc.Params.Name == "search_jobs" {
				b, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"data": []map[string]any{{
								"guid":           "11111111-1111-4111-8111-111111111111",
								"title":          "ML Engineer 1",
								"companyName":    "Acme",
								"detailsPageUrl": "https://www.dice.com/job-detail/11111111-1111-4111-8111-111111111111",
								"postedDate":     "2026-11-01T00:00:00Z",
								"workplaceTypes": []string{"Remote"},
							}},
							"metadata": map[string]any{
								"page":       1,
								"pageSize":   100,
								"total":      1,
								"totalPages": 1,
							},
						},
					},
				})
				return jsonResp(200, string(b), nil), nil
			}
			if rpc.Params.Name == "get_job_details" {
				b, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"guid":           "11111111-1111-4111-8111-111111111111",
							"title":          "ML Engineer 1",
							"companyName":    "Acme",
							"description":    "<p>Build models.</p>",
							"detailsPageUrl": "https://www.dice.com/job-detail/11111111-1111-4111-8111-111111111111",
							"postedDate":     "2026-11-01T00:00:00Z",
							"workplaceTypes": []string{"Remote"},
						},
					},
				})
				return jsonResp(200, string(b), nil), nil
			}
		}
		return jsonResp(400, `{"error":"unexpected rpc"}`, nil), nil

	case "api.adzuna.com":
		return jsonResp(200, `{
			"count": 1,
			"results": [{
				"id": "9001",
				"title": "ML Engineer 1",
				"description": "Build models.",
				"redirect_url": "https://www.adzuna.com/land/ad/9001",
				"created": "2026-11-01T00:00:00Z",
				"company": {"display_name": "Acme"},
				"location": {"display_name": "Remote"}
			}]
		}`, nil), nil
	}
	return nil, fmt.Errorf("unexpected host %q in wiredFakeDoer", req.URL.Host)
}

// TestReadBoardsWiresWindowedReportHooks exercises the real wired.readBoards
// path through an injected egress.Doer for every windowed job-board adapter
// (Remote OK, Himalayas, Dice without posted_within_days, and Adzuna with
// max_days_old). Removing any adapter's Report hook in runwire.go causes this
// test to fail because 9 of 10 seeded postings are absent, which would trigger
// a non-windowed mass absence instead of a windowed short hold.
func TestReadBoardsWiresWindowedReportHooks(t *testing.T) {
	t.Setenv("VANI_HIMALAYAS_API_KEY", "hm-wired-test-key")
	t.Setenv("VANI_ADZUNA_APP_ID", "adz-wired-id")
	t.Setenv("VANI_ADZUNA_APP_KEY", "adz-wired-key")

	l := newTestLedger(t)
	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)

	boards := []sources.Board{
		{ATS: posting.RemoteOK, Token: remoteok.Token, Company: "Remote OK"},
		{ATS: posting.Himalayas, Token: himalayas.Token, Company: "Himalayas", Searches: []string{"ml"}},
		// Dice without posted_within_days must still be windowed.
		{ATS: posting.Dice, Token: dice.Token, Company: "Dice", Searches: []string{"ml"}},
		{ATS: posting.Adzuna, Token: "us", Company: "Adzuna", Searches: []string{"ml"}, Filters: map[string][]string{"max_days_old": {"7"}}},
	}

	// Seed 10 open postings per board so that returning 1 posting leaves 9
	// absent (90% absent, well above the mass-absence threshold).
	absentKeys := make(map[boardKey]posting.Key)
	for _, b := range boards {
		for i := 1; i <= 10; i++ {
			var k posting.Key
			switch b.ATS {
			case posting.RemoteOK:
				k = posting.Key(fmt.Sprintf("%s%d", b.KeyPrefix(), 100+i))
			case posting.Himalayas:
				k = posting.Key(fmt.Sprintf("%shttps://himalayas.app/companies/acme/jobs/ml-%d", b.KeyPrefix(), i))
			case posting.Dice:
				if i == 1 {
					k = posting.Key(b.KeyPrefix() + "11111111-1111-4111-8111-111111111111")
				} else {
					k = posting.Key(fmt.Sprintf("%s%08x-0000-4000-8000-%012x", b.KeyPrefix(), i, i))
				}
			case posting.Adzuna:
				k = posting.Key(fmt.Sprintf("%s%d", b.KeyPrefix(), 9000+i))
			}
			p := posting.Posting{
				Key:         k,
				ATS:         b.ATS,
				Company:     "Acme",
				Title:       fmt.Sprintf("ML Engineer %d", i),
				Description: "Build models.",
			}
			if err := l.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p}); err != nil {
				t.Fatal(err)
			}
			if i == 2 {
				absentKeys[fetchKey(b.ATS, b.Token)] = k
			}
		}
	}

	cfg := config.Default()
	cfg.Watchlist = boards

	warn := &bytes.Buffer{}
	w := &wired{
		cfg:      cfg,
		stateDir: t.TempDir(),
		led:      l,
		warn:     warn,
		live:     &liveNote{},
	}
	doer := &wiredFakeDoer{}

	counts, err := w.readBoards(context.Background(), doer, pipeline.DropPolicy{}, nil)
	if err != nil {
		t.Fatalf("readBoards: %v\nwarnings:\n%s", err, warn.String())
	}
	if counts.Configured != 4 || counts.Read != 4 {
		t.Fatalf("counts = %+v, want Configured=4 Read=4\nitems: %+v\nwarnings:\n%s", counts, w.boards.Items, warn.String())
	}
	if doer.himalayasKey != "Bearer hm-wired-test-key" {
		t.Errorf("Himalayas Authorization header = %q, want %q", doer.himalayasKey, "Bearer hm-wired-test-key")
	}

	if w.boards == nil {
		t.Fatal("w.boards is nil")
	}
	items := make(map[boardKey]boardReport, len(w.boards.Items))
	for _, it := range w.boards.Items {
		items[fetchKey(posting.ATS(it.ATS), it.Token)] = it
	}
	for _, b := range boards {
		bk := fetchKey(b.ATS, b.Token)
		it, ok := items[bk]
		if !ok {
			t.Fatalf("missing boardReport for %s/%s", b.ATS, b.Token)
		}
		if it.Outcome != boardRead {
			t.Errorf("%s/%s: Outcome = %q, want %q (err=%q)", b.ATS, b.Token, it.Outcome, boardRead, it.Error)
		}
		if !it.Windowed {
			t.Errorf("%s/%s: Windowed = false, want true (Report hook not wired?)", b.ATS, b.Token)
		}
		if it.Reconcile.Mass {
			t.Errorf("%s/%s: Reconcile.Mass = true, want false on windowed board", b.ATS, b.Token)
		}
		if it.Reconcile.MassMarked != 0 {
			t.Errorf("%s/%s: Reconcile.MassMarked = %d, want 0 on windowed board", b.ATS, b.Token, it.Reconcile.MassMarked)
		}
		if it.Reconcile.Dead != 0 {
			t.Errorf("%s/%s: Reconcile.Dead = %d, want 0 on first miss", b.ATS, b.Token, it.Reconcile.Dead)
		}
		ak := absentKeys[bk]
		rec, ok := l.Get(ak)
		if !ok {
			t.Fatalf("%s/%s: absent key %q missing from ledger", b.ATS, b.Token, ak)
		}
		if got := rec.Annotations[pipeline.MassShortKey]; got != "short" {
			t.Errorf("%s/%s: absent posting MassShortKey = %q, want %q", b.ATS, b.Token, got, "short")
		}
	}
}

// TestWindowedFirstCleanReadAfterUnreadableHoldDoesNotFailRun verifies that
// when a board (such as Himalayas) transitions from prior non-windowed
// unreadable-row holds to windowed folding, the first clean windowed read after
// the hold expires closes those postings as expected window closures
// (ShortDead) rather than a one-time mass-death failure (MassDead /
// UnreadableDead).
func TestWindowedFirstCleanReadAfterUnreadableHoldDoesNotFailRun(t *testing.T) {
	l := newTestLedger(t)
	b := sources.Board{ATS: posting.Himalayas, Token: himalayas.Token, Company: "Himalayas"}
	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)

	var all []posting.Posting
	for i := 1; i <= 2; i++ {
		p := posting.Posting{
			Key:         posting.Key(fmt.Sprintf("%shttps://himalayas.app/companies/acme/jobs/ml-%d", b.KeyPrefix(), i)),
			ATS:         posting.Himalayas,
			Company:     "Acme",
			Title:       fmt.Sprintf("ML Engineer %d", i),
			Description: "Build models.",
		}
		if err := l.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
		all = append(all, p)
	}

	warn := &bytes.Buffer{}
	w := &wired{cfg: config.Default(), stateDir: t.TempDir(), led: l, warn: warn, live: &liveNote{}}

	// Days 1..15: prior daily non-windowed reads with an unreadable row hold
	// all[1] via ReconcileUnreadable past the 14-day mass hold without killing
	// it.
	for day := 1; day <= 15; day++ {
		at := t0.Add(time.Duration(day) * 24 * time.Hour)
		w.mu.Lock()
		w.fetches = nil
		w.mu.Unlock()
		w.noteBoardFetch(b, boardFetch{BadRows: 1})
		rec, finish, err := w.runReconciler(nil, at)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.reconcileBoard(context.Background(), rec, b, all[:1], at); err != nil {
			finish()
			t.Fatal(err)
		}
		finish()
	}

	// Day 16 (past the 14-day mass hold): first clean windowed read for
	// Himalayas closes all[1] as ShortDead rather than MassDead/UnreadableDead.
	day16 := t0.Add(16 * 24 * time.Hour)
	w.mu.Lock()
	w.fetches = nil
	w.mu.Unlock()
	w.noteBoardFetch(b, himalayasFetch(himalayas.Stats{Listed: 1, Matched: 1, Windowed: true}))
	rec2, finish2, err := w.runReconciler(nil, day16)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := w.reconcileBoard(context.Background(), rec2, b, all[:1], day16)
	finish2()
	if err != nil {
		t.Fatal(err)
	}
	if sum.Dead != 1 || sum.ShortDead != 1 || sum.MassDead != 0 || sum.UnreadableDead != 0 {
		t.Fatalf("summary = %+v, want Dead=1 ShortDead=1 MassDead=0 UnreadableDead=0", sum)
	}

	// Verify the run record does not classify this as a failure.
	runRec := histRec(1, outcomeOK)
	listed := 1
	runRec.Boards = &boardsReport{
		Configured: 1,
		Read:       1,
		Listed:     1,
		Items: []boardReport{{
			ATS:       string(posting.Himalayas),
			Token:     himalayas.Token,
			Company:   "Himalayas",
			Outcome:   boardRead,
			Listed:    &listed,
			Windowed:  true,
			Reconcile: reconcileCountsOf(sum),
		}},
	}
	if runHasFailures(runRec, day16) {
		t.Fatalf("runHasFailures = true, want false after windowed transition")
	}
}

// TestZipRecruiterRetiredFromWatchlistAndRun verifies that ZipRecruiter is
// refused for new watchlist additions with a clear pointer to `vani jobs ingest`,
// is not registered in apiSources, and retains read-only source attribution for
// historical ledger keys.
func TestZipRecruiterRetiredFromWatchlistAndRun(t *testing.T) {
	if _, ok := apiSources(nil)[posting.ZipRecruiter]; ok {
		t.Fatal("apiSources still registers posting.ZipRecruiter")
	}
	if src := posting.SourceOf("zr:ziprecruiter:abc123"); src.Name != "ZipRecruiter" {
		t.Fatalf("SourceOf(zr:...) = %+v, want Name=ZipRecruiter", src)
	}

	x := newIsoEnv(t)
	code, _, stderr := x.do("watchlist", "add", "--ats", "zr", "--token", "ziprecruiter", "--company", "ZipRecruiter", "--search", "ml")
	if code == exitOK {
		t.Fatalf("watchlist add --ats zr succeeded, want refusal")
	}
	if !strings.Contains(stderr, "retired") || !strings.Contains(stderr, "vani jobs ingest") {
		t.Errorf("stderr = %q, want mention of retired and `vani jobs ingest`", stderr)
	}
}
