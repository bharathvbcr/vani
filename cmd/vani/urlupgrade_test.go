package main

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/robots"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestSaveSearchWatchedCustomHostsAndTikTokKeywords(t *testing.T) {
	t.Run("watched custom-host boards match immediately without pg fallback", func(t *testing.T) {
		cfgPath, stateDir := setup(t)
		mustCode(t, 0, "init")
		if err := config.Update(cfgPath, func(c *config.Config) error {
			c.Watchlist = append(c.Watchlist,
				sources.Board{ATS: posting.TalentBrew, Token: "intuit", Company: "Intuit", Host: "jobs.intuit.com"},
				sources.Board{ATS: posting.Eightfold, Token: "nvidia.com", Company: "NVIDIA", Host: "nvidia.eightfold.ai", Search: "engineer"},
				sources.Board{ATS: posting.Jibe, Token: "amd", Company: "AMD", Host: "careers.amd.com"},
				sources.Board{ATS: posting.Avature, Token: "twosigma", Company: "Two Sigma", Host: "careers.twosigma.com", URL: "https://careers.twosigma.com/careers/SearchJobs"},
			)
			c.AllowedHosts = append(c.AllowedHosts, "jobs.intuit.com", "nvidia.eightfold.ai", "careers.amd.com", "careers.twosigma.com")
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		for _, tc := range []struct {
			name  string
			url   string
			host  string
			ats   posting.ATS
			token string
		}{
			{"talentbrew", "https://jobs.intuit.com/search-jobs?k=staff", "jobs.intuit.com", posting.TalentBrew, "intuit"},
			{"eightfold", "https://nvidia.eightfold.ai/careers?query=ml", "nvidia.eightfold.ai", posting.Eightfold, "nvidia.com"},
			{"jibe", "https://careers.amd.com/careers-home/jobs?keywords=gpu", "careers.amd.com", posting.Jibe, "amd"},
			{"avature", "https://careers.twosigma.com/careers/SearchJobs/engineer", "careers.twosigma.com", posting.Avature, "twosigma"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				out, _, _ := ingestCLI(t, 0, ingestPayload(t, tc.url, true, ingestJobs(tc.host, 2)))
				if out.Search.Status != searchExists || out.Search.ATS != tc.ats || out.Search.Token != tc.token {
					t.Fatalf("search = %+v, want status=exists ats=%s token=%s", out.Search, tc.ats, tc.token)
				}
			})
		}

		if _, err := os.Stat(urlUpgradesPath(stateDir)); !os.IsNotExist(err) {
			t.Fatalf("expected no upgrade queue file for matched watched boards, stat err = %v", err)
		}
	})

	t.Run("tiktok filtered search preserves keywords immediately", func(t *testing.T) {
		cfgPath, stateDir := setup(t)
		mustCode(t, 0, "init")
		jobs := []ij{
			{"title": "ML Engineer", "company": "TikTok", "url": "https://lifeattiktok.com/search/7700932418329725237"},
		}
		out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://lifeattiktok.com/search?keywords=software+engineer", true, jobs))
		if out.Search.Status != searchAdded || out.Search.ATS != posting.TikTok || out.Search.Token != "tiktok" {
			t.Fatalf("search = %+v, want status=added ats=tt token=tiktok", out.Search)
		}
		cfg := watchlistOf(t, cfgPath)
		if len(cfg.Watchlist) != 1 || cfg.Watchlist[0].ATS != posting.TikTok || cfg.Watchlist[0].Search != "software engineer" {
			t.Fatalf("watchlist = %+v, want tiktok board with Search=%q", cfg.Watchlist, "software engineer")
		}
		if _, err := os.Stat(urlUpgradesPath(stateDir)); !os.IsNotExist(err) {
			t.Fatalf("expected no upgrade queue for TikTok native board, stat err = %v", err)
		}
	})
}

func TestBackgroundUpgradePromotesWorkableShortlink(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")

	// Interactive save-search on Workable /j/ shortlink must not dial the network
	// and must enqueue the shortlink for background resolution.
	oldResolveDoer := newResolveDoer
	t.Cleanup(func() { newResolveDoer = oldResolveDoer })
	newResolveDoer = func([]string) (egress.Doer, error) {
		t.Fatal("interactive save-search must not build a resolve doer")
		return nil, nil
	}

	jobs := []ij{{"title": "Staff Engineer", "company": "Acme Corp", "url": "https://apply.workable.com/j/ABC123"}}
	out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://apply.workable.com/j/ABC123", true, jobs))
	if out.Search.Status != searchPending || out.Search.ATS != posting.Workable {
		t.Fatalf("search = %+v, want status=pending ats=wk", out.Search)
	}
	cfg := watchlistOf(t, cfgPath)
	if !egress.AllowsHost(cfg.AllowedHosts, "apply.workable.com") {
		t.Fatalf("allowed_hosts = %v, want apply.workable.com", cfg.AllowedHosts)
	}

	// Background upgrade pass resolves the shortlink and promotes wk/acme-corp.
	stub := srctest.New(map[string]srctest.Reply{
		"https://apply.workable.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
		"https://apply.workable.com/j/ABC123": {
			Status: 200,
			Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}},
			Body: []byte(`<!doctype html><html><head>
				<meta property="og:site_name" content="Acme Corp">
				<link rel="canonical" href="https://apply.workable.com/acme-corp/j/ABC123/">
			</head><body></body></html>`),
		},
	})
	newResolveDoer = func([]string) (egress.Doer, error) {
		return robots.NewCheckingDoer(stub, robots.CheckOptions{Timeout: 2 * time.Second}), nil
	}

	e := &env{configPath: cfgPath, stateDir: stateDir, stdout: os.Stdout, stderr: os.Stderr}
	rep := e.processURLUpgrades(context.Background())
	if rep.Promoted != 1 || rep.Processed != 1 {
		t.Fatalf("report = %+v, want Promoted=1 Processed=1", rep)
	}
	cfg = watchlistOf(t, cfgPath)
	if len(cfg.Watchlist) != 1 || cfg.Watchlist[0].ATS != posting.Workable || cfg.Watchlist[0].Token != "acme-corp" {
		t.Fatalf("watchlist = %+v, want [wk/acme-corp]", cfg.Watchlist)
	}
	if _, err := os.Stat(urlUpgradesPath(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("upgrade queue not cleared after promotion, stat err = %v", err)
	}
}

func TestBackgroundUpgradePromotesVanityURLAndDeduplicates(t *testing.T) {
	t.Run("promotes provisional pg board to native greenhouse board", func(t *testing.T) {
		cfgPath, stateDir := setup(t)
		mustCode(t, 0, "init")
		stubPageRobots(t, true, nil)

		out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/jobs", true, ingestJobs("careers.acme.com", 2)))
		if out.Search.Status != searchAdded || out.Search.ATS != posting.Page || out.Search.Token != "careers-acme-com" {
			t.Fatalf("search = %+v, want provisional pg board", out.Search)
		}

		oldResolveDoer := newResolveDoer
		t.Cleanup(func() { newResolveDoer = oldResolveDoer })
		stub := srctest.New(map[string]srctest.Reply{
			"https://careers.acme.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://careers.acme.com/jobs": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body: []byte(`<!doctype html><html><head><meta property="og:site_name" content="Acme"></head>
					<body><iframe src="https://boards.greenhouse.io/embed/job_board?for=acme"></iframe></body></html>`),
			},
		})
		newResolveDoer = func([]string) (egress.Doer, error) {
			return robots.NewCheckingDoer(stub, robots.CheckOptions{Timeout: 2 * time.Second}), nil
		}

		e := &env{configPath: cfgPath, stateDir: stateDir, stdout: os.Stdout, stderr: os.Stderr}
		rep := e.processURLUpgrades(context.Background())
		if rep.Promoted != 1 {
			t.Fatalf("report = %+v, want Promoted=1", rep)
		}
		cfg := watchlistOf(t, cfgPath)
		if len(cfg.Watchlist) != 1 || cfg.Watchlist[0].ATS != posting.Greenhouse || cfg.Watchlist[0].Token != "acme" {
			t.Fatalf("watchlist = %+v, want [gh/acme] replacing provisional pg board", cfg.Watchlist)
		}
		if !egress.AllowsHost(cfg.AllowedHosts, "boards-api.greenhouse.io") {
			t.Fatalf("allowed_hosts = %v, want boards-api.greenhouse.io", cfg.AllowedHosts)
		}
	})

	t.Run("deduplicates against existing watchlist board", func(t *testing.T) {
		cfgPath, stateDir := setup(t)
		mustCode(t, 0, "init")
		stubPageRobots(t, true, nil)

		if err := config.Update(cfgPath, func(c *config.Config) error {
			c.Watchlist = append(c.Watchlist, sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"})
			c.AllowedHosts = append(c.AllowedHosts, "boards-api.greenhouse.io")
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/jobs", true, ingestJobs("careers.acme.com", 2)))
		if out.Search.Status != searchAdded || out.Search.ATS != posting.Page {
			t.Fatalf("search = %+v, want provisional pg board", out.Search)
		}

		oldResolveDoer := newResolveDoer
		t.Cleanup(func() { newResolveDoer = oldResolveDoer })
		stub := srctest.New(map[string]srctest.Reply{
			"https://careers.acme.com/robots.txt": {Status: 404},
			"https://careers.acme.com/jobs": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><body><iframe src="https://boards.greenhouse.io/embed/job_board?for=acme"></iframe></body></html>`),
			},
		})
		newResolveDoer = func([]string) (egress.Doer, error) {
			return robots.NewCheckingDoer(stub, robots.CheckOptions{Timeout: 2 * time.Second}), nil
		}

		e := &env{configPath: cfgPath, stateDir: stateDir, stdout: os.Stdout, stderr: os.Stderr}
		rep := e.processURLUpgrades(context.Background())
		if rep.Deduplicated != 1 || rep.Promoted != 0 {
			t.Fatalf("report = %+v, want Deduplicated=1 Promoted=0", rep)
		}
		cfg := watchlistOf(t, cfgPath)
		if len(cfg.Watchlist) != 1 || cfg.Watchlist[0].ATS != posting.Greenhouse || cfg.Watchlist[0].Token != "acme" {
			t.Fatalf("watchlist = %+v, want single deduplicated gh/acme", cfg.Watchlist)
		}
	})
}

func TestPromotionHostsApprovedAndQueueBounds(t *testing.T) {
	t.Run("consent scope blocks unapproved third-party custom host and strips third-party icon", func(t *testing.T) {
		// Unapproved Oracle HCM vanity host must be refused.
		_, ok := promotionHostsApproved(
			[]string{"careers.acme.com"},
			"careers.acme.com",
			sources.Board{ATS: posting.OracleHCM, Token: "evil/CX", Host: "vanity.thirdparty.example"},
		)
		if ok {
			t.Fatal("approved unapproved third-party Oracle HCM vanity host")
		}

		// Standard Greenhouse host is approved, but unapproved third-party Icon host is stripped.
		b, ok := promotionHostsApproved(
			[]string{"careers.acme.com"},
			"careers.acme.com",
			sources.Board{
				ATS:     posting.Greenhouse,
				Token:   "acme",
				Domain:  "careers.acme.com",
				Icon:    "https://cdn.thirdparty.example/logo.png",
				Company: "Acme",
			},
		)
		if !ok {
			t.Fatal("expected Greenhouse promotion to be approved")
		}
		if b.Icon != "" {
			t.Fatalf("b.Icon = %q, want stripped unapproved third-party icon host", b.Icon)
		}
		if b.Domain != "careers.acme.com" {
			t.Fatalf("b.Domain = %q, want careers.acme.com", b.Domain)
		}
	})

	t.Run("bounded retries and backoff expire failing entries", func(t *testing.T) {
		cfgPath, stateDir := setup(t)
		mustCode(t, 0, "init")
		if err := config.Update(cfgPath, func(c *config.Config) error {
			c.AllowedHosts = append(c.AllowedHosts, "failing.example.com")
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		base := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
		oldNow := now
		t.Cleanup(func() { now = oldNow })
		curTime := base
		now = func() time.Time { return curTime }

		if err := enqueueURLUpgrade(stateDir, urlUpgradeEntry{
			URL:         "https://failing.example.com/careers",
			Company:     "Failing",
			ConsentHost: "failing.example.com",
		}, curTime); err != nil {
			t.Fatal(err)
		}

		oldResolveDoer := newResolveDoer
		t.Cleanup(func() { newResolveDoer = oldResolveDoer })
		stub := srctest.New(map[string]srctest.Reply{
			"https://failing.example.com/robots.txt": {Status: 500},
		})
		newResolveDoer = func([]string) (egress.Doer, error) {
			return robots.NewCheckingDoer(stub, robots.CheckOptions{Timeout: 2 * time.Second}), nil
		}

		e := &env{configPath: cfgPath, stateDir: stateDir, stdout: os.Stdout, stderr: os.Stderr}
		// Attempt 1
		if rep := e.processURLUpgrades(context.Background()); rep.Deferred != 1 {
			t.Fatalf("attempt 1 report = %+v, want Deferred=1", rep)
		}
		// Immediate retry within backoff is skipped.
		if rep := e.processURLUpgrades(context.Background()); rep.Processed != 0 {
			t.Fatalf("backoff report = %+v, want Processed=0", rep)
		}
		// Attempt 2 after backoff
		curTime = curTime.Add(upgradeRetryBackoff + time.Minute)
		if rep := e.processURLUpgrades(context.Background()); rep.Deferred != 1 {
			t.Fatalf("attempt 2 report = %+v, want Deferred=1", rep)
		}
		// Attempt 3 hits maxUpgradeAttempts and expires the entry.
		curTime = curTime.Add(upgradeRetryBackoff + time.Minute)
		if rep := e.processURLUpgrades(context.Background()); rep.Expired != 1 {
			t.Fatalf("attempt 3 report = %+v, want Expired=1", rep)
		}
		if _, err := os.Stat(urlUpgradesPath(stateDir)); !os.IsNotExist(err) {
			t.Fatalf("expected expired queue file removed, stat err = %v", err)
		}
	})
}
