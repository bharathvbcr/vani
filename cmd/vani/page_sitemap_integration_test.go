package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

type stubPageBrowser struct {
	pages  map[string]string
	calls  []string
	resets int
}

func (b *stubPageBrowser) Load(_ context.Context, rawURL string) ([]byte, error) {
	b.calls = append(b.calls, rawURL)
	body, ok := b.pages[rawURL]
	if !ok {
		return nil, fmt.Errorf("stub browser: no page for %s", rawURL)
	}
	return []byte(body), nil
}

func (b *stubPageBrowser) Reset() error {
	b.resets++
	return nil
}

// TestPageFactoryWiresHooksAndDeferredJobsDoNotAge verifies end to end that:
// 1. SourceRegistry / assembleSources passes Doer, Stored, Unusable, DropListed,
//    and Report hooks into PageFactory;
// 2. A sitemap-seeded pg board fetches up to MaxDetails on Run 1 and records
//    Deferred > 0 via Report;
// 3. On Run 2, stored postings from Run 1 are reused, deferred postings are
//    fetched, and zero stored postings trigger absence aging in the reconciler.
func TestPageFactoryWiresHooksAndDeferredJobsDoNotAge(t *testing.T) {
	l := newTestLedger(t)
	cfg := config.Default()
	b := sources.Board{
		ATS:         posting.Page,
		Token:       "servicenow",
		Company:     "ServiceNow",
		URL:         "https://careers.servicenow.example/jobs/",
		SitemapURL:  "https://careers.servicenow.example/sitemap.xml",
		LinkPattern: `^https://careers\.servicenow\.example/jobs/[a-z0-9-]+$`,
		Preset:      page.PresetJSONLD,
	}
	cfg.Watchlist = []sources.Board{b}

	urls := []string{
		"https://careers.servicenow.example/jobs/staff-systems-engineer",
		"https://careers.servicenow.example/jobs/senior-platform-engineer",
		"https://careers.servicenow.example/jobs/principal-infra-engineer",
		"https://careers.servicenow.example/jobs/distributed-storage-engineer",
		"https://careers.servicenow.example/jobs/sales-intern-summer",
	}
	var sm strings.Builder
	sm.WriteString(`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	for _, u := range urls {
		sm.WriteString("<url><loc>" + u + "</loc></url>")
	}
	sm.WriteString(`</urlset>`)

	pages := map[string]string{}
	for i, u := range urls {
		pages[u] = fmt.Sprintf(
			`<html><head><title>Job %d</title><script type="application/ld+json">{"@type":"JobPosting","title":"Engineer %d","description":"Build cloud services %d","jobLocation":{"@type":"Place","address":{"@type":"PostalAddress","addressLocality":"Santa Clara","addressRegion":"CA"}}}</script></head><body>ok</body></html>`,
			i+1, i+1, i+1,
		)
	}

	d := srctest.NewFunc(func(req srctest.Request) (srctest.Reply, bool) {
		switch req.URL {
		case "https://careers.servicenow.example/robots.txt":
			return srctest.Reply{Status: http.StatusOK, Body: []byte("User-agent: *\nAllow: /\n")}, true
		case "https://careers.servicenow.example/sitemap.xml":
			return srctest.Reply{Status: http.StatusOK, Body: []byte(sm.String())}, true
		default:
			return srctest.Reply{Status: http.StatusNotFound}, true
		}
	})

	policy := pipeline.DropPolicy{
		Exclude: func(p posting.Posting) (string, bool) {
			if strings.Contains(strings.ToLower(p.Title), "intern") {
				return "title_exclude:intern", true
			}
			return "", false
		},
	}

	runPass := func(browser *stubPageBrowser) (*wired, page.Options) {
		var gotOpts page.Options
		w := &wired{cfg: cfg, stateDir: t.TempDir(), led: l, warn: &bytes.Buffer{}, live: &liveNote{}}
		w.watch(cfg.Watchlist, time.Now())
		deps := SourceDeps{
			Doer: d,
			PageFactory: func(_ context.Context, opts page.Options) (sources.Source, func(), error) {
				gotOpts = opts
				opts.MaxDetails = 2
				return page.NewWith(browser, page.ProxyInfo{Addr: "127.0.0.1:43210", Token: "0123456789abcdef0123456789abcdef"}, opts), func() {}, nil
			},
		}
		if _, err := w.readBoards(context.Background(), deps, policy, nil); err != nil {
			t.Fatalf("readBoards failed: %v", err)
		}
		return w, gotOpts
	}

	// Run 1: 5 sitemap URLs, 1 prefiltered ("intern"), 2 fetched, 2 deferred.
	browser1 := &stubPageBrowser{pages: pages}
	w1, opts1 := runPass(browser1)
	if opts1.Doer == nil || opts1.Stored == nil || opts1.Unusable == nil || opts1.DropListed == nil || opts1.Report == nil {
		t.Fatalf("PageFactory did not receive all hooks: %+v", opts1)
	}
	if len(browser1.calls) != 2 {
		t.Fatalf("run 1 browser calls = %d, want 2: %v", len(browser1.calls), browser1.calls)
	}
	if w1.boards == nil || len(w1.boards.Items) != 1 || w1.boards.Items[0].Outcome != boardRead {
		t.Fatalf("run 1 board report = %+v", w1.boards)
	}
	if w1.boards.Items[0].Deferred != 2 || w1.boards.Items[0].Prefiltered != 1 {
		t.Fatalf("run 1 fetch stats: deferred=%d prefiltered=%d, want 2, 1", w1.boards.Items[0].Deferred, w1.boards.Items[0].Prefiltered)
	}

	// Run 2: 2 stored postings reused, 2 deferred postings fetched, 0 deferred, 0 absent/dead.
	browser2 := &stubPageBrowser{pages: pages}
	w2, _ := runPass(browser2)
	if len(browser2.calls) != 2 {
		t.Fatalf("run 2 browser calls = %d, want 2: %v", len(browser2.calls), browser2.calls)
	}
	if w2.boards.Items[0].Deferred != 0 {
		t.Fatalf("run 2 deferred = %d, want 0", w2.boards.Items[0].Deferred)
	}
	if rec := w2.boards.Items[0].Reconcile; rec == nil || rec.Absent != 0 || rec.Dead != 0 {
		t.Fatalf("run 2 reconcile unexpectedly aged/closed postings: %+v", rec)
	}

	openCount := 0
	for _, r := range l.All() {
		if r.Status != posting.Dead && r.MissedRuns == 0 {
			openCount++
		}
	}
	if openCount != 4 {
		t.Fatalf("open ledger postings after 2 runs = %d, want 4", openCount)
	}
}
