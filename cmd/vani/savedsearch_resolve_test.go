package main

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func stubIngestResolveDoer(t *testing.T, fn func(allowed []string) (egress.Doer, error)) {
	t.Helper()
	old := newIngestResolveDoer
	t.Cleanup(func() { newIngestResolveDoer = old })
	newIngestResolveDoer = fn
}

func TestDeriveBoardAndSaveSearchWatchedCustomHosts(t *testing.T) {
	wl := []sources.Board{
		{ATS: posting.TalentBrew, Token: "intuit", Company: "Intuit", Host: "jobs.intuit.com"},
		{ATS: posting.Eightfold, Token: "nvidia.com", Company: "NVIDIA", Host: "nvidia.eightfold.ai", Search: "engineer"},
		{ATS: posting.Jibe, Token: "target", Company: "Target", Host: "corporate.target.com", Search: "engineer"},
		{ATS: posting.Avature, Token: "twosigma", Company: "Two Sigma", Host: "careers.twosigma.com", URL: "https://careers.twosigma.com/careers/OpenRoles"},
	}

	for name, tc := range map[string]struct {
		url     string
		wantATS posting.ATS
		wantTok string
	}{
		"talentbrew":            {url: "https://jobs.intuit.com/search-jobs?k=engineer", wantATS: posting.TalentBrew, wantTok: "intuit"},
		"talentbrew mixed case": {url: "https://JOBS.INTUIT.COM./job/san-diego/se/27595/1", wantATS: posting.TalentBrew, wantTok: "intuit"},
		"eightfold":             {url: "https://nvidia.eightfold.ai/careers?query=ml", wantATS: posting.Eightfold, wantTok: "nvidia.com"},
		"jibe":                  {url: "https://corporate.target.com/careers/job-search", wantATS: posting.Jibe, wantTok: "target"},
		"avature portal match":  {url: "https://careers.twosigma.com/careers/SearchJobs", wantATS: posting.Avature, wantTok: "twosigma"},
	} {
		t.Run("deriveBoard/"+name, func(t *testing.T) {
			b, res := deriveBoard(tc.url, nil, "Company", wl)
			if res.Status != "" || b.ATS != tc.wantATS || b.Token != tc.wantTok {
				t.Fatalf("deriveBoard(%q) = (%+v, %+v), want %s/%s", tc.url, b, res, tc.wantATS, tc.wantTok)
			}
		})
	}

	// End-to-end saveSearch: watched custom hosts report "exists" without creating a duplicate pg board
	// and without invoking active resolution.
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	cfg := watchlistOf(t, cfgPath)
	cfg.Watchlist = append(cfg.Watchlist, wl...)
	cfg.AllowedHosts = append(cfg.AllowedHosts, "jobs.intuit.com", "nvidia.eightfold.ai", "corporate.target.com", "careers.twosigma.com")
	writeConfig(t, cfgPath, cfg)

	var resolveCalled int
	stubIngestResolveDoer(t, func([]string) (egress.Doer, error) {
		resolveCalled++
		return srctest.New(map[string]srctest.Reply{}), nil
	})

	for _, tc := range []struct {
		host    string
		pageURL string
		wantATS posting.ATS
		wantTok string
	}{
		{"jobs.intuit.com", "https://jobs.intuit.com/search-jobs?k=ml", posting.TalentBrew, "intuit"},
		{"nvidia.eightfold.ai", "https://nvidia.eightfold.ai/careers?query=ml", posting.Eightfold, "nvidia.com"},
		{"corporate.target.com", "https://corporate.target.com/careers/job-search", posting.Jibe, "target"},
		{"careers.twosigma.com", "https://careers.twosigma.com/careers/SearchJobs", posting.Avature, "twosigma"},
	} {
		out, _, _ := ingestCLI(t, 0, ingestPayload(t, tc.pageURL, true, ingestJobs(tc.host, 2)))
		if out.Search.Status != searchExists || out.Search.ATS != tc.wantATS || out.Search.Token != tc.wantTok {
			t.Errorf("%s: search = %+v, want exists %s/%s", tc.pageURL, out.Search, tc.wantATS, tc.wantTok)
		}
	}
	if resolveCalled != 0 {
		t.Errorf("watched custom-host boards should not trigger active resolution, got %d calls", resolveCalled)
	}
	after := watchlistOf(t, cfgPath)
	if len(after.Watchlist) != len(wl) {
		t.Errorf("watchlist grew from %d to %d: %+v", len(wl), len(after.Watchlist), after.Watchlist)
	}
}

func TestSaveSearchActiveResolveWorkableAndVanity(t *testing.T) {
	t.Run("workable shortlink resolves via redirect to native wk board", func(t *testing.T) {
		cfgPath, _ := setup(t)
		mustCode(t, 0, "init")

		var gotAllowed []string
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			switch r.URL {
			case "https://apply.workable.com/robots.txt":
				return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}, true
			case "https://apply.workable.com/j/ABC123":
				return srctest.Reply{
					Status: http.StatusFound,
					Header: http.Header{"Location": {"https://apply.workable.com/acme-ai/j/ABC123/"}},
				}, true
			case "https://apply.workable.com/acme-ai/j/ABC123/":
				return srctest.Reply{
					Status: 200,
					Header: http.Header{"Content-Type": {"text/html"}},
					Body:   []byte(`<html><head><title>Acme AI</title></head></html>`),
				}, true
			}
			return srctest.Reply{Status: 404}, true
		})
		stubIngestResolveDoer(t, func(allowed []string) (egress.Doer, error) {
			gotAllowed = slices.Clone(allowed)
			return d, nil
		})

		out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://apply.workable.com/j/ABC123", true, ingestJobs("apply.workable.com", 2)))
		if out.Search.Status != searchAdded || out.Search.ATS != posting.Workable || out.Search.Token != "acme-ai" {
			t.Fatalf("search = %+v, want added wk/acme-ai", out.Search)
		}
		if out.Queued != 2 {
			t.Errorf("queued = %d, want 2", out.Queued)
		}
		if !slices.Contains(gotAllowed, "apply.workable.com") {
			t.Errorf("allowed hosts = %v, want apply.workable.com included", gotAllowed)
		}
		cfg := watchlistOf(t, cfgPath)
		if len(cfg.Watchlist) != 1 || cfg.Watchlist[0].ATS != posting.Workable || cfg.Watchlist[0].Token != "acme-ai" {
			t.Errorf("watchlist = %+v", cfg.Watchlist)
		}
	})

	t.Run("vanity career URL resolves via embedded iframe to native gh board", func(t *testing.T) {
		cfgPath, _ := setup(t)
		mustCode(t, 0, "init")

		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			switch r.URL {
			case "https://careers.acme.example/robots.txt":
				return srctest.Reply{Status: 404}, true
			case "https://careers.acme.example/open-roles":
				return srctest.Reply{
					Status: 200,
					Header: http.Header{"Content-Type": {"text/html"}},
					Body:   []byte(`<html><head><title>Acme</title></head><body><iframe src="https://boards.greenhouse.io/embed/job_board?for=acme"></iframe></body></html>`),
				}, true
			}
			return srctest.Reply{Status: 404}, true
		})
		stubIngestResolveDoer(t, func([]string) (egress.Doer, error) { return d, nil })

		out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.example/open-roles", true, ingestJobs("careers.acme.example", 2)))
		if out.Search.Status != searchAdded || out.Search.ATS != posting.Greenhouse || out.Search.Token != "acme" {
			t.Fatalf("search = %+v, want added gh/acme", out.Search)
		}
		cfg := watchlistOf(t, cfgPath)
		if len(cfg.Watchlist) != 1 || cfg.Watchlist[0].ATS != posting.Greenhouse || cfg.Watchlist[0].Token != "acme" {
			t.Errorf("watchlist = %+v", cfg.Watchlist)
		}
	})
}

func TestSaveSearchActiveResolveFallbacksToPageAndQueuesJobs(t *testing.T) {
	t.Run("ambiguous multiple boards fall back to pg", func(t *testing.T) {
		setup(t)
		mustCode(t, 0, "init")
		stubPageRobots(t, true, nil)

		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			switch r.URL {
			case "https://multi.example/robots.txt":
				return srctest.Reply{Status: 404}, true
			case "https://multi.example/careers":
				return srctest.Reply{
					Status: 200,
					Header: http.Header{"Content-Type": {"text/html"}},
					Body: []byte(`<html><body>
						<iframe src="https://boards.greenhouse.io/embed/job_board?for=one"></iframe>
						<iframe src="https://jobs.lever.co/two"></iframe>
					</body></html>`),
				}, true
			}
			return srctest.Reply{Status: 404}, true
		})
		stubIngestResolveDoer(t, func([]string) (egress.Doer, error) { return d, nil })

		out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://multi.example/careers", true, ingestJobs("multi.example", 2)))
		if out.Search.Status != searchAdded || out.Search.ATS != posting.Page {
			t.Fatalf("search = %+v, want pg fallback", out.Search)
		}
		if out.Queued != 2 {
			t.Errorf("queued = %d, want 2", out.Queued)
		}
	})

	t.Run("unsupported saved-search ATS falls back to pg", func(t *testing.T) {
		setup(t)
		mustCode(t, 0, "init")
		stubPageRobots(t, true, nil)

		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			switch r.URL {
			case "https://remote.example/robots.txt":
				return srctest.Reply{Status: 404}, true
			case "https://remote.example/careers":
				return srctest.Reply{
					Status: 200,
					Header: http.Header{"Content-Type": {"text/html"}},
					Body:   []byte(`<html><head><link rel="canonical" href="https://himalayas.app/companies/acme/jobs/1"></head></html>`),
				}, true
			}
			return srctest.Reply{Status: 404}, true
		})
		stubIngestResolveDoer(t, func([]string) (egress.Doer, error) { return d, nil })

		out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://remote.example/careers", true, ingestJobs("remote.example", 2)))
		if out.Search.Status != searchAdded || out.Search.ATS != posting.Page {
			t.Fatalf("search = %+v, want pg fallback for !SupportsSavedSearch", out.Search)
		}
	})

	t.Run("resolve timeout falls back to pg and still queues batch", func(t *testing.T) {
		setup(t)
		mustCode(t, 0, "init")
		stubPageRobots(t, true, nil)

		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Err: context.DeadlineExceeded}, true
		})
		stubIngestResolveDoer(t, func([]string) (egress.Doer, error) { return d, nil })

		out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://slow.example/careers", true, ingestJobs("slow.example", 2)))
		if out.Search.Status != searchAdded || out.Search.ATS != posting.Page {
			t.Fatalf("search = %+v, want pg fallback on timeout", out.Search)
		}
		if out.Queued != 2 {
			t.Errorf("queued = %d, want 2", out.Queued)
		}
	})
}

func TestDiscoverURLAttachesHostThrottleAndRobotsCache(t *testing.T) {
	t.Run("honors persisted HostThrottle cooldown", func(t *testing.T) {
		_, stateDir := setup(t)
		mustCode(t, 0, "init")

		now := time.Now().UTC()
		cooldownPath := filepath.Join(stateDir, "hosts", "cooldown.json")
		if err := srcutil.SaveCooldowns(cooldownPath, map[string]srcutil.HostCooldown{
			"throttled.example": {Runs: 3, Last: now.Add(-time.Minute), Until: now.Add(time.Hour)},
		}, now); err != nil {
			t.Fatal(err)
		}

		var fetched int
		old := newResolveDoer
		t.Cleanup(func() { newResolveDoer = old })
		newResolveDoer = func([]string) (egress.Doer, error) {
			return srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
				fetched++
				return srctest.Reply{Status: 404}, true
			}), nil
		}

		_, stderr := mustCode(t, 1, "watchlist", "discover", "--url", "https://throttled.example/careers", "--resolve", "--allow-host")
		if !strings.Contains(strings.ToLower(stderr), "cooldown") && !strings.Contains(strings.ToLower(stderr), "rate") {
			t.Errorf("stderr = %q, want rate-limit/cooldown refusal", stderr)
		}
		if fetched != 0 {
			t.Errorf("cooled host was fetched %d times, want 0", fetched)
		}
	})

	t.Run("reuses RobotsCache across same-host redirect hop", func(t *testing.T) {
		setup(t)
		mustCode(t, 0, "init")

		var robotsFetches int
		old := newResolveDoer
		t.Cleanup(func() { newResolveDoer = old })
		newResolveDoer = func([]string) (egress.Doer, error) {
			return srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				switch r.URL {
				case "https://apply.workable.com/robots.txt":
					robotsFetches++
					return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}, true
				case "https://apply.workable.com/j/CACHE1":
					return srctest.Reply{
						Status: http.StatusFound,
						Header: http.Header{"Location": {"https://apply.workable.com/cached-co/j/CACHE1"}},
					}, true
				case "https://apply.workable.com/cached-co/j/CACHE1":
					return srctest.Reply{
						Status: 200,
						Header: http.Header{"Content-Type": {"text/html"}},
						Body:   []byte(`<html><head><title>Cached Co</title></head></html>`),
					}, true
				}
				return srctest.Reply{Status: 404}, true
			}), nil
		}

		stdout, _ := mustCode(t, 0, "watchlist", "discover", "--url", "https://apply.workable.com/j/CACHE1", "--resolve", "--allow-host", "--json")
		if !strings.Contains(stdout, `"token":"cached-co"`) {
			t.Fatalf("stdout = %s, want cached-co", stdout)
		}
		if robotsFetches != 1 {
			t.Errorf("robots.txt fetched %d times, want 1 via RobotsCache", robotsFetches)
		}
	})
}
