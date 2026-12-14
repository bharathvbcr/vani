package sitemap

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func noWait(context.Context, time.Duration) error { return nil }

type redirectDoer struct {
	base      *srctest.Doer
	redirects map[string]string
}

func (rd *redirectDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	resp, err := rd.base.Do(ctx, req)
	if err != nil {
		return nil, err
	}
	if target, ok := rd.redirects[req.URL.String()]; ok {
		if u, err := req.URL.Parse(target); err == nil {
			cloned := req.Clone(ctx)
			cloned.URL = u
			resp.Request = cloned
		}
	}
	return resp, nil
}

func allowRobots(r srctest.Request) (srctest.Reply, bool) {
	if strings.HasSuffix(r.URL, "/robots.txt") {
		return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}, true
	}
	return srctest.Reply{}, false
}

// TestJSONLDAndSitemapIndex verifies 1-level <sitemapindex>, link_pattern
// filtering, and schema.org JobPosting JSON-LD extraction.
func TestJSONLDAndSitemapIndex(t *testing.T) {
	const host = "careers.sm-jsonld.example"
	const jobURL = "https://" + host + "/en/jobs/7440001/distributed-systems-engineer/"

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if rep, ok := allowRobots(r); ok {
			return rep, true
		}
		switch r.URL {
		case "https://" + host + "/sitemap.xml":
			return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><sitemap><loc>https://` + host + `/sitemap-jobs.xml</loc></sitemap></sitemapindex>`)}, true
		case "https://" + host + "/sitemap-jobs.xml":
			return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
				<url><loc>https://` + host + `/about</loc></url>
				<url><loc>` + jobURL + `</loc></url>
				<url><loc>https://other.example/en/jobs/999/ignored/</loc></url>
			</urlset>`)}, true
		case jobURL:
			return srctest.Reply{Status: 200, Body: []byte(`<!doctype html><html><head><script type="application/ld+json">{
				"@context":"https://schema.org","@type":"JobPosting",
				"title":"Distributed Systems Engineer",
				"description":"<p>Build fault-tolerant consensus protocols.</p>",
				"datePosted":"2026-12-03",
				"hiringOrganization":{"@type":"Organization","name":"Acme Cloud"},
				"jobLocation":[{"@type":"Place","address":{"addressLocality":"Seattle","addressRegion":"WA","addressCountry":"US"}}]
			}</script></head><body></body></html>`)}, true
		}
		return srctest.Reply{Status: 404}, true
	})

	s, _ := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		Wait:   noWait,
	})
	b := sources.Board{
		ATS:         posting.Sitemap,
		Token:       "acme-cloud",
		Host:        host,
		LinkPattern: `/en/jobs/\d+/`,
	}
	got, err := s.List(context.Background(), b)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d postings, want 1", len(got))
	}
	p := got[0]
	if p.ATS != posting.Sitemap || !strings.HasPrefix(string(p.Key), "sm:acme-cloud:") {
		t.Errorf("Key/ATS = %q / %q", p.Key, p.ATS)
	}
	if p.Title != "Distributed Systems Engineer" || p.Company != "Acme Cloud" || p.Location != "Seattle, WA, US" {
		t.Errorf("unexpected posting: %+v", p)
	}
}

// TestCustomSitemapURLAndExtractRules verifies custom same-host sitemap URL
// and explicit PageExtract selectors on HTML pages without JSON-LD.
func TestCustomSitemapURLAndExtractRules(t *testing.T) {
	const host = "jobs.sm-html.example"
	const sitemapURL = "https://" + host + "/sitemaps/openings.xml"
	const jobURL = "https://" + host + "/openings/kernel-engineer-42"

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if rep, ok := allowRobots(r); ok {
			return rep, true
		}
		switch r.URL {
		case sitemapURL:
			return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><urlset><url><loc>` + jobURL + `</loc></url></urlset>`)}, true
		case jobURL:
			return srctest.Reply{Status: 200, Body: []byte(`<!doctype html><html><body>
				<h1 class="role-heading">Kernel Engineer</h1>
				<span class="role-loc">Austin, TX</span>
				<article id="role-body"><p>Develop Linux storage drivers and performance telemetry.</p></article>
			</body></html>`)}, true
		}
		return srctest.Reply{Status: 404}, true
	})

	s, _ := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		Wait:   noWait,
	})
	b := sources.Board{
		ATS:         posting.Sitemap,
		Token:       "globex",
		Company:     "Globex",
		Host:        host,
		URL:         sitemapURL,
		LinkPattern: `/openings/`,
		Extract: &sources.PageExtract{
			Title:       ".role-heading",
			Location:    ".role-loc",
			Description: "#role-body",
		},
	}
	got, err := s.List(context.Background(), b)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 || got[0].Title != "Kernel Engineer" || got[0].Location != "Austin, TX" || !strings.Contains(got[0].Description, "Linux storage drivers") {
		t.Fatalf("got = %+v", got)
	}
}

// TestBoundedDetailsReuseAndDropListed verifies MaxDetails deferral, stored
// posting reuse, and pre-detail DropListed filtering.
func TestBoundedDetailsReuseAndDropListed(t *testing.T) {
	const host = "bounded.sm-test.example"
	total := MaxDetails + 4
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0"?><urlset>`)
	for i := 1; i <= total; i++ {
		slug := fmt.Sprintf("backend-engineer-%d", i)
		if i == 1 {
			slug = "summer-intern-1"
		}
		fmt.Fprintf(&sb, `<url><loc>https://%s/jobs/%s</loc></url>`, host, slug)
	}
	sb.WriteString(`</urlset>`)
	sitemapXML := sb.String()

	storedURL := fmt.Sprintf("https://%s/jobs/backend-engineer-2", host)
	storedKey, _ := posting.SitemapKey("acme", storedURL)
	storedPosting := posting.Posting{
		Key:         storedKey,
		ATS:         posting.Sitemap,
		Company:     "Acme",
		Title:       "Backend Engineer 2",
		URL:         storedURL,
		Description: "Stored backend description.",
		SeenAt:      time.Now().UTC(),
	}

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if rep, ok := allowRobots(r); ok {
			return rep, true
		}
		if strings.HasSuffix(r.URL, "/sitemap.xml") {
			return srctest.Reply{Status: 200, Body: []byte(sitemapXML)}, true
		}
		return srctest.Reply{Status: 200, Body: []byte(`<html><body><h1>Backend Engineer</h1><main><p>Build Go services.</p></main></body></html>`)}, true
	})

	var stats Stats
	s, _ := NewWith(d, Options{
		Stored:     func(sources.Board) []posting.Posting { return []posting.Posting{storedPosting} },
		DropListed: func(p posting.Posting) bool { return strings.Contains(strings.ToLower(p.Title), "intern") },
		Report:     func(_ sources.Board, st Stats) { stats = st },
		Wait:       noWait,
	})
	got, err := s.List(context.Background(), sources.Board{
		ATS:         posting.Sitemap,
		Token:       "acme",
		Company:     "Acme",
		Host:        host,
		LinkPattern: `/jobs/`,
	})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if stats.Listed != total || stats.Prefiltered != 1 || stats.Reused != 1 || stats.Fetched != MaxDetails || stats.Deferred != total-MaxDetails-2 {
		t.Fatalf("stats = %+v", stats)
	}
	if len(got) != MaxDetails+1 {
		t.Fatalf("len(got) = %d, want %d", len(got), MaxDetails+1)
	}
}

// TestGoneAndFailClosed verifies 404/410/home-redirect gone handling, robots
// enforcement, and bot-challenge fail-closed behavior.
func TestGoneAndFailClosed(t *testing.T) {
	t.Run("404 410 home redirect within MaxGone", func(t *testing.T) {
		const host = "gone.sm-test.example"
		base := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if rep, ok := allowRobots(r); ok {
				return rep, true
			}
			if strings.HasSuffix(r.URL, "/sitemap.xml") {
				var sb strings.Builder
				sb.WriteString(`<?xml version="1.0"?><urlset>`)
				for i := 1; i <= 30; i++ {
					fmt.Fprintf(&sb, `<url><loc>https://%s/jobs/%d</loc></url>`, host, i)
				}
				sb.WriteString(`</urlset>`)
				return srctest.Reply{Status: 200, Body: []byte(sb.String())}, true
			}
			switch {
			case strings.HasSuffix(r.URL, "/jobs/1"):
				return srctest.Reply{Status: 404}, true
			case strings.HasSuffix(r.URL, "/jobs/2"):
				return srctest.Reply{Status: 410}, true
			case strings.HasSuffix(r.URL, "/jobs/3"):
				return srctest.Reply{Status: 200, Body: []byte("<html>home</html>")}, true
			default:
				return srctest.Reply{Status: 200, Body: []byte(`<html><body><h1>Open Role</h1><main><p>Details here.</p></main></body></html>`)}, true
			}
		})
		d := &redirectDoer{
			base:      base,
			redirects: map[string]string{"https://" + host + "/jobs/3": "https://" + host + "/"},
		}
		var stats Stats
		s, _ := NewWith(d, Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { stats = st },
			Wait:   noWait,
		})
		got, err := s.List(context.Background(), sources.Board{ATS: posting.Sitemap, Token: "acme", Company: "Acme", Host: host, LinkPattern: `/jobs/\d+$`})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 27 || stats.Gone != 3 {
			t.Fatalf("got=%d stats=%+v", len(got), stats)
		}
	})

	t.Run("robots disallows matched detail path", func(t *testing.T) {
		const host = "disallow.sm-test.example"
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if strings.HasSuffix(r.URL, "/robots.txt") {
				return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nDisallow: /jobs/\n")}, true
			}
			return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><urlset><url><loc>https://` + host + `/jobs/1</loc></url></urlset>`)}, true
		})
		s, _ := NewWith(d, Options{Stored: func(sources.Board) []posting.Posting { return nil }, Wait: noWait})
		_, err := s.List(context.Background(), sources.Board{ATS: posting.Sitemap, Token: "acme", Host: host, LinkPattern: `/jobs/\d+$`})
		if err == nil || !strings.Contains(err.Error(), "disallows /jobs/1") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("robots crawl-delay > 10s fails closed", func(t *testing.T) {
		const host = "slow.sm-test.example"
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nCrawl-delay: 12\n")}, true
		})
		s, _ := NewWith(d, Options{Stored: func(sources.Board) []posting.Posting { return nil }, Wait: noWait})
		_, err := s.List(context.Background(), sources.Board{ATS: posting.Sitemap, Token: "acme", Host: host, LinkPattern: `/jobs/`})
		if !errors.Is(err, page.ErrCrawlDelayTooLong) {
			t.Fatalf("err = %v, want ErrCrawlDelayTooLong", err)
		}
	})

	t.Run("bot challenge HTTP 403 and cf-mitigated fail closed", func(t *testing.T) {
		const host = "bot.sm-test.example"
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if rep, ok := allowRobots(r); ok {
				return rep, true
			}
			if strings.HasSuffix(r.URL, "/sitemap.xml") {
				return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><urlset><url><loc>https://` + host + `/jobs/1</loc></url></urlset>`)}, true
			}
			return srctest.Reply{Status: 200, Header: http.Header{"Cf-Mitigated": []string{"challenge"}}, Body: []byte("<html>Just a moment...</html>")}, true
		})
		s, _ := NewWith(d, Options{Stored: func(sources.Board) []posting.Posting { return nil }, Wait: noWait})
		_, err := s.List(context.Background(), sources.Board{ATS: posting.Sitemap, Token: "acme", Host: host, LinkPattern: `/jobs/`})
		if !errors.Is(err, ErrBotChallenge) {
			t.Fatalf("err = %v, want ErrBotChallenge", err)
		}
	})
}

func TestValidation(t *testing.T) {
	s := New(srctest.New(nil))
	if s.ATS() != posting.Sitemap {
		t.Fatalf("ATS() = %q", s.ATS())
	}
	if _, err := NewWith(srctest.New(nil), Options{}); err == nil {
		t.Fatal("NewWith without Stored should fail")
	}
	for _, b := range []sources.Board{
		{ATS: posting.Greenhouse, Token: "acme", Host: "careers.acme.com", LinkPattern: `/jobs/`},
		{ATS: posting.Sitemap, Token: "BadToken", Host: "careers.acme.com", LinkPattern: `/jobs/`},
		{ATS: posting.Sitemap, Token: "acme", Host: "", LinkPattern: `/jobs/`},
		{ATS: posting.Sitemap, Token: "acme", Host: "careers.acme.com", LinkPattern: ""},
		{ATS: posting.Sitemap, Token: "acme", Host: "careers.acme.com", LinkPattern: "("},
		{ATS: posting.Sitemap, Token: "acme", Host: "careers.acme.com", LinkPattern: `/jobs/`, URL: "https://evil.example/sitemap.xml"},
		{ATS: posting.Sitemap, Token: "acme", Host: "careers.acme.com", LinkPattern: `/jobs/`, ScrollSteps: 2},
	} {
		if _, err := s.List(context.Background(), b); err == nil {
			t.Errorf("List(%+v) succeeded, want validation error", b)
		}
	}
}
