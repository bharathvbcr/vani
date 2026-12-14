package page

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func sitemapBoard() sources.Board {
	return sources.Board{
		ATS:         posting.Page,
		Token:       "ServiceNow",
		Company:     "ServiceNow",
		URL:         "https://careers.example.com/jobs",
		SitemapURL:  "https://careers.example.com/sitemap.xml",
		LinkPattern: `^https://careers\.example\.com/jobs/[a-z0-9-]+$`,
	}
}

func buildURLSetXML(locs ...string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	for _, loc := range locs {
		b.WriteString("<url><loc>")
		b.WriteString(loc)
		b.WriteString("</loc></url>")
	}
	b.WriteString(`</urlset>`)
	return b.String()
}

func TestSitemapBoundedMultiRunExceedsMaxLinks(t *testing.T) {
	const total = 120 // > MaxLinks (50) and > MaxDetails (50)
	locs := make([]string, 0, total+2)
	locs = append(locs, "https://careers.example.com/about", "https://other.example.org/jobs/offsite-1")
	pages := make(map[string]string, total)
	for i := range total {
		u := fmt.Sprintf("https://careers.example.com/jobs/role-%03d", i+1)
		locs = append(locs, u)
		pages[u] = ldPage(
			fmt.Sprintf("Role %03d", i+1),
			fmt.Sprintf(`{"@type":"JobPosting","title":"Engineer %03d","description":"Build platform %03d","jobLocation":{"@type":"Place","address":{"@type":"PostalAddress","addressLocality":"Austin","addressRegion":"TX"}}}`, i+1, i+1),
		)
	}
	// Duplicate entry + http default-port entry should deduplicate cleanly.
	locs = append(locs, "http://careers.example.com/jobs/role-001")

	var gotUA string
	d := srctest.NewFunc(func(req srctest.Request) (srctest.Reply, bool) {
		switch req.URL {
		case "https://careers.example.com/robots.txt":
			return srctest.Reply{Status: http.StatusOK, Body: []byte("User-agent: *\nAllow: /\nCrawl-delay: 2\n")}, true
		case "https://careers.example.com/sitemap.xml":
			gotUA = req.Header.Get("User-Agent")
			return srctest.Reply{Status: http.StatusOK, Body: []byte(buildURLSetXML(locs...))}, true
		default:
			return srctest.Reply{Status: http.StatusNotFound}, true
		}
	})

	stored := map[posting.Key]posting.Posting{}
	storedFn := func(sources.Board) []posting.Posting {
		out := make([]posting.Posting, 0, len(stored))
		for _, p := range stored {
			out = append(out, p)
		}
		return out
	}

	var reports []Stats
	browser := &fakeBrowser{pages: pages}
	src := NewWith(browser, ProxyInfo{Addr: testAddr, Token: testTok}, Options{
		Doer:   d,
		Stored: storedFn,
		Report: func(_ sources.Board, st Stats) { reports = append(reports, st) },
	}).(*source).withNow(fixedNow)

	// Run 1: fetches MaxDetails (50), defers 70, does not fail MaxLinks.
	got1, err := src.List(context.Background(), sitemapBoard())
	if err != nil {
		t.Fatalf("run 1 failed: %v", err)
	}
	if gotUA != UserAgent {
		t.Fatalf("sitemap User-Agent = %q, want %q", gotUA, UserAgent)
	}
	if len(got1) != MaxDetails {
		t.Fatalf("run 1 listed %d postings, want %d", len(got1), MaxDetails)
	}
	if len(reports) != 1 || reports[0].Listed != total || reports[0].Fetched != MaxDetails || reports[0].Deferred != total-MaxDetails || reports[0].Reused != 0 {
		t.Fatalf("run 1 stats = %+v", reports)
	}
	if browser.resetCount() != 1 {
		t.Fatalf("run 1 resets = %d, want 1", browser.resetCount())
	}
	for _, p := range got1 {
		stored[p.Key] = p
	}

	// Run 2: reuses 50 stored postings, fetches next 50, defers 20.
	browser.calls = nil
	got2, err := src.List(context.Background(), sitemapBoard())
	if err != nil {
		t.Fatalf("run 2 failed: %v", err)
	}
	if len(got2) != 100 {
		t.Fatalf("run 2 listed %d postings, want 100", len(got2))
	}
	if len(browser.calls) != MaxDetails {
		t.Fatalf("run 2 browser calls = %d, want %d", len(browser.calls), MaxDetails)
	}
	if reports[1].Reused != 50 || reports[1].Fetched != 50 || reports[1].Deferred != 20 {
		t.Fatalf("run 2 stats = %+v", reports[1])
	}
	for _, p := range got2 {
		stored[p.Key] = p
	}

	// Run 3: reuses stored rows (refreshing any due on fixedNow within budget), fetches final 20, defers 0.
	browser.calls = nil
	got3, err := src.List(context.Background(), sitemapBoard())
	if err != nil {
		t.Fatalf("run 3 failed: %v", err)
	}
	if len(got3) != total {
		t.Fatalf("run 3 listed %d postings, want %d", len(got3), total)
	}
	if reports[2].Fetched != 20 || reports[2].Deferred != 0 || reports[2].Reused+reports[2].Refreshed != 100 {
		t.Fatalf("run 3 stats = %+v", reports[2])
	}
	if len(browser.calls) != reports[2].Fetched+reports[2].Refreshed || len(browser.calls) > MaxDetails {
		t.Fatalf("run 3 browser calls = %d, stats = %+v", len(browser.calls), reports[2])
	}
	for _, p := range got3 {
		stored[p.Key] = p
	}

	// Run 4: all 120 stored -> zero new fetches, reuses non-due stored postings, stays bounded.
	browser.calls = nil
	got4, err := src.List(context.Background(), sitemapBoard())
	if err != nil {
		t.Fatalf("run 4 failed: %v", err)
	}
	if len(got4) != total || reports[3].Fetched != 0 || reports[3].Deferred != 0 || reports[3].Reused+reports[3].Refreshed != total || reports[3].Reused < 100 {
		t.Fatalf("run 4: listed=%d stats=%+v", len(got4), reports[3])
	}
	if len(browser.calls) != reports[3].Refreshed {
		t.Fatalf("run 4 browser calls = %d, want %d (refreshed only)", len(browser.calls), reports[3].Refreshed)
	}
}

func TestSitemapIndexAndPrefilterAndUnusable(t *testing.T) {
	indexXML := `<?xml version="1.0" encoding="UTF-8"?>
<sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <sitemap><loc>https://careers.example.com/sitemap-1.xml</loc></sitemap>
  <sitemap><loc>https://careers.example.com/sitemap-2.xml</loc></sitemap>
</sitemapindex>`
	sm1 := buildURLSetXML(
		"https://careers.example.com/jobs/senior-engineer",
		"https://careers.example.com/jobs/sales-intern",
	)
	sm2 := buildURLSetXML(
		"https://careers.example.com/jobs/staff-engineer",
	)
	d := srctest.NewFunc(func(req srctest.Request) (srctest.Reply, bool) {
		switch req.URL {
		case "https://careers.example.com/robots.txt":
			return srctest.Reply{Status: http.StatusNotFound}, true
		case "https://careers.example.com/sitemap.xml":
			return srctest.Reply{Status: http.StatusOK, Body: []byte(indexXML)}, true
		case "https://careers.example.com/sitemap-1.xml":
			return srctest.Reply{Status: http.StatusOK, Body: []byte(sm1)}, true
		case "https://careers.example.com/sitemap-2.xml":
			return srctest.Reply{Status: http.StatusOK, Body: []byte(sm2)}, true
		default:
			return srctest.Reply{Status: http.StatusNotFound}, true
		}
	})

	u1 := "https://careers.example.com/jobs/senior-engineer"
	u3 := "https://careers.example.com/jobs/staff-engineer"
	k1, _ := posting.PageKey("ServiceNow", u1)

	browser := &fakeBrowser{pages: map[string]string{
		u1: ldPage("Senior", `{"@type":"JobPosting","title":"Senior Engineer Refreshed","description":"Fresh JD"}`),
		u3: ldPage("Staff", `{"@type":"JobPosting","title":"Staff Engineer","description":"Staff JD"}`),
	}}
	var st Stats
	src := NewWith(browser, ProxyInfo{Addr: testAddr, Token: testTok}, Options{
		Doer: d,
		Stored: func(sources.Board) []posting.Posting {
			return []posting.Posting{{Key: k1, ATS: posting.Page, URL: u1, Title: "Old"}}
		},
		Unusable: func(k posting.Key) bool { return k == k1 },
		DropListed: func(p posting.Posting) bool {
			return strings.Contains(strings.ToLower(p.Title), "intern")
		},
		Report: func(_ sources.Board, s Stats) { st = s },
	}).(*source).withNow(fixedNow)

	got, err := src.List(context.Background(), sitemapBoard())
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d postings, want 2: %+v", len(got), got)
	}
	if st.Listed != 3 || st.Prefiltered != 1 || st.Fetched != 1 || st.Refreshed != 1 {
		t.Fatalf("stats = %+v, want Listed=3 Prefiltered=1 Fetched=1 Refreshed=1", st)
	}
	if got[0].Title != "Senior Engineer Refreshed" {
		t.Fatalf("unusable stored posting was not re-read: %+v", got[0])
	}
}

func TestSitemapRobotsFailClosed(t *testing.T) {
	sm := buildURLSetXML("https://careers.example.com/jobs/role-1")
	cases := []struct {
		name      string
		robotsSt  int
		robotsTxt string
		wantErr   error
	}{
		{
			name:      "disallows sitemap path",
			robotsSt:  http.StatusOK,
			robotsTxt: "User-agent: vani\nDisallow: /sitemap.xml\n",
			wantErr:   ErrRobotsDisallowed,
		},
		{
			name:      "disallows job prefix",
			robotsSt:  http.StatusOK,
			robotsTxt: "User-agent: *\nDisallow: /jobs/\n",
			wantErr:   ErrRobotsDisallowed,
		},
		{
			name:      "crawl delay over 10s",
			robotsSt:  http.StatusOK,
			robotsTxt: "User-agent: Vani\nCrawl-delay: 11\n",
			wantErr:   ErrCrawlDelayTooLong,
		},
		{
			name:     "unreadable robots.txt 500",
			robotsSt: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := srctest.NewFunc(func(req srctest.Request) (srctest.Reply, bool) {
				switch req.URL {
				case "https://careers.example.com/robots.txt":
					return srctest.Reply{Status: tc.robotsSt, Body: []byte(tc.robotsTxt)}, true
				case "https://careers.example.com/sitemap.xml":
					return srctest.Reply{Status: http.StatusOK, Body: []byte(sm)}, true
				default:
					return srctest.Reply{Status: http.StatusNotFound}, true
				}
			})
			browser := &fakeBrowser{pages: map[string]string{
				"https://careers.example.com/jobs/role-1": ldPage("Role", `{"@type":"JobPosting","title":"Role"}`),
			}}
			src := NewWith(browser, ProxyInfo{Addr: testAddr, Token: testTok}, Options{
				Doer:   d,
				Stored: func(sources.Board) []posting.Posting { return nil },
			}).(*source).withNow(fixedNow)

			got, err := src.List(context.Background(), sitemapBoard())
			if err == nil || got != nil {
				t.Fatalf("expected error, got %+v, err=%v", got, err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if len(browser.calls) != 0 {
				t.Fatalf("Lightpanda was launched despite robots failure: %v", browser.calls)
			}
		})
	}
}

func TestSitemapFailClosedOnBotChallengeAndEmptyShell(t *testing.T) {
	noEmptyWait(t)
	sm := buildURLSetXML("https://careers.example.com/jobs/role-1")
	d := srctest.NewFunc(func(req srctest.Request) (srctest.Reply, bool) {
		switch req.URL {
		case "https://careers.example.com/robots.txt":
			return srctest.Reply{Status: http.StatusNotFound}, true
		case "https://careers.example.com/sitemap.xml":
			return srctest.Reply{Status: http.StatusOK, Body: []byte(sm)}, true
		default:
			return srctest.Reply{Status: http.StatusNotFound}, true
		}
	})

	t.Run("bot challenge", func(t *testing.T) {
		browser := &fakeBrowser{pages: map[string]string{
			"https://careers.example.com/jobs/role-1": `<html><head><title>Just a moment...</title></head><body><main><p>Verify you are human.</p></main></body></html>`,
		}}
		src := NewWith(browser, ProxyInfo{Addr: testAddr, Token: testTok}, Options{
			Doer:   d,
			Stored: func(sources.Board) []posting.Posting { return nil },
		}).(*source).withNow(fixedNow)
		got, err := src.List(context.Background(), sitemapBoard())
		if !errors.Is(err, ErrBotChallenge) || got != nil {
			t.Fatalf("got=%+v err=%v, want nil and ErrBotChallenge", got, err)
		}
	})

	t.Run("empty rendered shell", func(t *testing.T) {
		browser := &fakeBrowser{pages: map[string]string{
			"https://careers.example.com/jobs/role-1": "<!DOCTYPE html>",
		}}
		src := NewWith(browser, ProxyInfo{Addr: testAddr, Token: testTok}, Options{
			Doer:   d,
			Stored: func(sources.Board) []posting.Posting { return nil },
		}).(*source).withNow(fixedNow)
		got, err := src.List(context.Background(), sitemapBoard())
		if !errors.Is(err, ErrEmptyDocument) || got != nil {
			t.Fatalf("got=%+v err=%v, want nil and ErrEmptyDocument", got, err)
		}
	})

	t.Run("without Stored over MaxDetails fails closed", func(t *testing.T) {
		locs := make([]string, 5)
		for i := range locs {
			locs[i] = fmt.Sprintf("https://careers.example.com/jobs/role-%d", i+1)
		}
		d5 := srctest.NewFunc(func(req srctest.Request) (srctest.Reply, bool) {
			if req.URL == "https://careers.example.com/sitemap.xml" {
				return srctest.Reply{Status: http.StatusOK, Body: []byte(buildURLSetXML(locs...))}, true
			}
			return srctest.Reply{Status: http.StatusNotFound}, true
		})
		browser := &fakeBrowser{pages: map[string]string{}}
		src := NewWith(browser, ProxyInfo{Addr: testAddr, Token: testTok}, Options{
			Doer:       d5,
			MaxDetails: 2,
		}).(*source).withNow(fixedNow)
		if _, err := src.List(context.Background(), sitemapBoard()); !errors.Is(err, srcutil.ErrTooManyPostings) {
			t.Fatalf("err = %v, want ErrTooManyPostings", err)
		}
	})
}

func TestSitemapValidationErrors(t *testing.T) {
	b := sitemapBoard()
	b.SitemapURL = "https://other.example.org/sitemap.xml"
	browser := &fakeBrowser{}
	if _, err := NewWith(browser, ProxyInfo{Addr: testAddr, Token: testTok}, Options{}).List(context.Background(), b); err == nil {
		t.Fatal("cross-host sitemap_url accepted")
	}
	b.SitemapURL = "https://careers.example.com/sitemap.xml"
	if _, err := New(browser, ProxyInfo{Addr: testAddr, Token: testTok}).List(context.Background(), b); err == nil {
		t.Fatal("sitemap_url without egress doer accepted")
	}
	if len(browser.calls) != 0 {
		t.Fatalf("rejected sitemap board still called browser: %v", browser.calls)
	}
}
