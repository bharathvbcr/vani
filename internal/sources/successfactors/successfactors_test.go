package successfactors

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
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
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
		return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nDisallow: /services/\nAllow: /\n")}, true
	}
	return srctest.Reply{}, false
}

// TestSeagateRedirectAndLabelledHTML exercises Seagate's SuccessFactors CSB
// pattern: /sitemap.xml lists /job/{city-title}/{id}/, which redirects to
// /job/{...}/{req}-en_US/, and the detail page has labelled HTML fields with
// no JSON-LD and no location field. Also verifies /services/ is never touched.
func TestSeagateRedirectAndLabelledHTML(t *testing.T) {
	const host = "seagatecareers.sf-test.example"
	const jobURL = "https://" + host + "/job/Fremont-Staff-Firmware-Engineer/1234567800/"
	const finalURL = "https://" + host + "/job/Fremont-CA-94538/1234567800-en_US/"

	base := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if strings.Contains(r.URL, "/services/") {
			t.Errorf("adapter must never request disallowed /services/ endpoint: %s", r.URL)
		}
		if rep, ok := allowRobots(r); ok {
			return rep, true
		}
		if r.URL == "https://"+host+"/sitemap.xml" {
			return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>https://` + host + `/</loc></url>
  <url><loc>https://` + host + `/search/</loc></url>
  <url><loc>` + jobURL + `</loc></url>
</urlset>`)}, true
		}
		if r.URL == jobURL {
			return srctest.Reply{
				Status: 200,
				Body: []byte(`<!doctype html><html><head><title>Staff Firmware Engineer - Seagate</title></head><body>
<div class="jobDisplay">
  <h1 data-careersite-propertyid="title">Staff Firmware Engineer</h1>
  <p class="jobDate"><strong>Date:</strong> <span data-careersite-propertyid="date">Dec 04, 2026</span></p>
  <p><strong>Requisition ID:</strong> <span>1234567800</span></p>
  <div class="jobdescription" data-careersite-propertyid="description">
    <p>Build high-reliability storage firmware for hyperscale HAMR drives in C and Rust.</p>
  </div>
</div>
</body></html>`),
			}, true
		}
		return srctest.Reply{Status: 404}, true
	})
	d := &redirectDoer{base: base, redirects: map[string]string{jobURL: finalURL}}

	s, err := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		Wait:   noWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	b := sources.Board{ATS: posting.SuccessFactors, Token: "seagate", Company: "Seagate", Host: host}
	got, err := s.List(context.Background(), b)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d postings, want 1", len(got))
	}
	p := got[0]
	if p.Key != "sf:seagate:1234567800" {
		t.Errorf("Key = %q, want sf:seagate:1234567800", p.Key)
	}
	if p.ATS != posting.SuccessFactors || p.Company != "Seagate" || p.Title != "Staff Firmware Engineer" {
		t.Errorf("unexpected posting metadata: %+v", p)
	}
	if p.Location != "" {
		t.Errorf("Location = %q, want empty when omitted on page", p.Location)
	}
	if p.PostedAt.Year() != 2026 || p.PostedAt.Month() != time.December || p.PostedAt.Day() != 4 {
		t.Errorf("PostedAt = %v, want 2026-12-04", p.PostedAt)
	}
	if !strings.Contains(p.Description, "HAMR drives") {
		t.Errorf("Description = %q", p.Description)
	}
	for _, u := range base.URLs() {
		if strings.Contains(u, "/services/") {
			t.Errorf("disallowed URL requested: %s", u)
		}
	}
}

// TestJSONLDAndSitemapIndex verifies 1-level <sitemapindex> support and
// schema.org JobPosting JSON-LD parsing when present.
func TestJSONLDAndSitemapIndex(t *testing.T) {
	const host = "jsonld.sf-test.example"
	const jobURL = "https://" + host + "/en_US/job/San-Jose-ML-Engineer/99887766/"

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if rep, ok := allowRobots(r); ok {
			return rep, true
		}
		switch r.URL {
		case "https://" + host + "/sitemap.xml":
			return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><sitemap><loc>https://` + host + `/sitemap-jobs.xml</loc></sitemap></sitemapindex>`)}, true
		case "https://" + host + "/sitemap-jobs.xml":
			return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>` + jobURL + `</loc></url></urlset>`)}, true
		case jobURL:
			return srctest.Reply{Status: 200, Body: []byte(`<!doctype html><html><head><script type="application/ld+json">{
				"@context":"https://schema.org","@type":"JobPosting",
				"title":"ML Engineer","description":"<p>Train foundation models.</p>",
				"datePosted":"2026-12-02",
				"hiringOrganization":{"@type":"Organization","name":"Acme Semiconductors"},
				"jobLocation":[{"@type":"Place","address":{"addressLocality":"San Jose","addressRegion":"CA","addressCountry":"US"}}]
			}</script></head><body></body></html>`)}, true
		}
		return srctest.Reply{Status: 404}, true
	})

	s, _ := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		Wait:   noWait,
	})
	got, err := s.List(context.Background(), sources.Board{ATS: posting.SuccessFactors, Token: "acme", Host: host})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 || got[0].Title != "ML Engineer" || got[0].Company != "Acme Semiconductors" || got[0].Location != "San Jose, CA, US" {
		t.Fatalf("got = %+v", got)
	}
}

// TestBoundedDetailsReuseAndDropListed verifies MaxDetails deferral, stored
// posting reuse, rolling refresh, and pre-detail DropListed filtering.
func TestBoundedDetailsReuseAndDropListed(t *testing.T) {
	const host = "bounded.sf-test.example"
	total := MaxDetails + 5
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	for i := 1; i <= total; i++ {
		titleSlug := fmt.Sprintf("Fremont-Engineer-%d", i)
		if i == 1 {
			titleSlug = "Fremont-Intern-Role"
		}
		fmt.Fprintf(&sb, `<url><loc>https://%s/job/%s/%d/</loc></url>`, host, titleSlug, 1000+i)
	}
	sb.WriteString(`</urlset>`)
	sitemapXML := sb.String()

	storedKey, _ := posting.SuccessFactorsKey("seagate", "1002")
	storedPosting := posting.Posting{
		Key:         storedKey,
		ATS:         posting.SuccessFactors,
		Company:     "Seagate",
		Title:       "Stored Engineer 2",
		URL:         fmt.Sprintf("https://%s/job/Fremont-Engineer-2/1002/", host),
		Description: "Already stored description.",
		SeenAt:      time.Now().UTC(),
	}

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if rep, ok := allowRobots(r); ok {
			return rep, true
		}
		if strings.HasSuffix(r.URL, "/sitemap.xml") {
			return srctest.Reply{Status: 200, Body: []byte(sitemapXML)}, true
		}
		return srctest.Reply{Status: 200, Body: []byte(`<html><body><h1 data-careersite-propertyid="title">Engineer</h1><div class="jobdescription">Build storage systems.</div></body></html>`)}, true
	})

	var stats Stats
	s, _ := NewWith(d, Options{
		Stored:     func(sources.Board) []posting.Posting { return []posting.Posting{storedPosting} },
		DropListed: func(p posting.Posting) bool { return strings.Contains(strings.ToLower(p.Title), "intern") },
		Report:     func(_ sources.Board, st Stats) { stats = st },
		Wait:       noWait,
	})
	got, err := s.List(context.Background(), sources.Board{ATS: posting.SuccessFactors, Token: "seagate", Company: "Seagate", Host: host})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if stats.Listed != total || stats.Prefiltered != 1 || stats.Reused != 1 || stats.Fetched != MaxDetails || stats.Deferred != total-MaxDetails-2 {
		t.Fatalf("stats = %+v", stats)
	}
	if len(got) != MaxDetails+1 {
		t.Fatalf("len(got) = %d, want %d (1 reused + %d fetched)", len(got), MaxDetails+1, MaxDetails)
	}
}

// TestGoneHandling verifies 404, 410, and home-page redirects are treated as
// gone within srcutil.MaxGone, and fail the board when exceeding MaxGone.
func TestGoneHandling(t *testing.T) {
	t.Run("within MaxGone skips gone jobs", func(t *testing.T) {
		const host = "gone-ok.sf-test.example"
		base := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if rep, ok := allowRobots(r); ok {
				return rep, true
			}
			if strings.HasSuffix(r.URL, "/sitemap.xml") {
				var sb strings.Builder
				sb.WriteString(`<?xml version="1.0"?><urlset>`)
				for i := 1; i <= 30; i++ {
					fmt.Fprintf(&sb, `<url><loc>https://%s/job/Role-%d/%d/</loc></url>`, host, i, 100+i)
				}
				sb.WriteString(`</urlset>`)
				return srctest.Reply{Status: 200, Body: []byte(sb.String())}, true
			}
			switch {
			case strings.Contains(r.URL, "/101/"):
				return srctest.Reply{Status: 404}, true
			case strings.Contains(r.URL, "/102/"):
				return srctest.Reply{Status: 410}, true
			case strings.Contains(r.URL, "/103/"):
				return srctest.Reply{Status: 200, Body: []byte("<html>search</html>")}, true
			default:
				return srctest.Reply{Status: 200, Body: []byte(`<html><body><h1>Live Role</h1><div class="jobdescription">Open role.</div></body></html>`)}, true
			}
		})
		d := &redirectDoer{
			base:      base,
			redirects: map[string]string{"https://" + host + "/job/Role-3/103/": "https://" + host + "/search/"},
		}
		var stats Stats
		s, _ := NewWith(d, Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { stats = st },
			Wait:   noWait,
		})
		got, err := s.List(context.Background(), sources.Board{ATS: posting.SuccessFactors, Token: "acme", Company: "Acme", Host: host})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 27 || stats.Gone != 3 {
			t.Fatalf("got %d postings, stats=%+v", len(got), stats)
		}
	})

	t.Run("exceeding MaxGone fails board", func(t *testing.T) {
		const host = "gone-many.sf-test.example"
		n := srcutil.MaxGone(10) + 2
		var sb strings.Builder
		sb.WriteString(`<?xml version="1.0"?><urlset>`)
		for i := 1; i <= n; i++ {
			fmt.Fprintf(&sb, `<url><loc>https://%s/job/Role-%d/%d/</loc></url>`, host, i, 200+i)
		}
		sb.WriteString(`</urlset>`)
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if rep, ok := allowRobots(r); ok {
				return rep, true
			}
			if strings.HasSuffix(r.URL, "/sitemap.xml") {
				return srctest.Reply{Status: 200, Body: []byte(sb.String())}, true
			}
			return srctest.Reply{Status: 404}, true
		})
		s, _ := NewWith(d, Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Wait:   noWait,
		})
		_, err := s.List(context.Background(), sources.Board{ATS: posting.SuccessFactors, Token: "acme", Company: "Acme", Host: host})
		if err == nil || !strings.Contains(err.Error(), "gone") {
			t.Fatalf("expected gone failure, got %v", err)
		}
	})
}

func TestRobotsAndBotChallengeFailClosed(t *testing.T) {
	t.Run("robots disallows /job/", func(t *testing.T) {
		const host = "nojob.sf-test.example"
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nDisallow: /job/\n")}, true
		})
		s, _ := NewWith(d, Options{Stored: func(sources.Board) []posting.Posting { return nil }, Wait: noWait})
		_, err := s.List(context.Background(), sources.Board{ATS: posting.SuccessFactors, Token: "acme", Host: host})
		if err == nil || !strings.Contains(err.Error(), "disallows /job/") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("robots crawl-delay > 10s fails closed", func(t *testing.T) {
		const host = "slow.sf-test.example"
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nCrawl-delay: 20\nAllow: /\n")}, true
		})
		s, _ := NewWith(d, Options{Stored: func(sources.Board) []posting.Posting { return nil }, Wait: noWait})
		_, err := s.List(context.Background(), sources.Board{ATS: posting.SuccessFactors, Token: "acme", Host: host})
		if !errors.Is(err, page.ErrCrawlDelayTooLong) {
			t.Fatalf("err = %v, want ErrCrawlDelayTooLong", err)
		}
	})

	t.Run("HTTP 403 bot challenge fails closed", func(t *testing.T) {
		const host = "bot403.sf-test.example"
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if rep, ok := allowRobots(r); ok {
				return rep, true
			}
			if strings.HasSuffix(r.URL, "/sitemap.xml") {
				return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><urlset><url><loc>https://` + host + `/job/Role/101/</loc></url></urlset>`)}, true
			}
			return srctest.Reply{Status: 403, Body: []byte("Forbidden")}, true
		})
		s, _ := NewWith(d, Options{Stored: func(sources.Board) []posting.Posting { return nil }, Wait: noWait})
		_, err := s.List(context.Background(), sources.Board{ATS: posting.SuccessFactors, Token: "acme", Host: host})
		if !errors.Is(err, ErrBotChallenge) {
			t.Fatalf("err = %v, want ErrBotChallenge", err)
		}
	})

	t.Run("cf-mitigated challenge fails closed", func(t *testing.T) {
		const host = "botcf.sf-test.example"
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if rep, ok := allowRobots(r); ok {
				return rep, true
			}
			if strings.HasSuffix(r.URL, "/sitemap.xml") {
				return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><urlset><url><loc>https://` + host + `/job/Role/101/</loc></url></urlset>`)}, true
			}
			return srctest.Reply{Status: 200, Header: http.Header{"Cf-Mitigated": []string{"challenge"}}, Body: []byte("<html>Just a moment...</html>")}, true
		})
		s, _ := NewWith(d, Options{Stored: func(sources.Board) []posting.Posting { return nil }, Wait: noWait})
		_, err := s.List(context.Background(), sources.Board{ATS: posting.SuccessFactors, Token: "acme", Host: host})
		if !errors.Is(err, ErrBotChallenge) {
			t.Fatalf("err = %v, want ErrBotChallenge", err)
		}
	})
}

func TestValidation(t *testing.T) {
	s := New(srctest.New(nil))
	if s.ATS() != posting.SuccessFactors {
		t.Fatalf("ATS() = %q", s.ATS())
	}
	if _, err := NewWith(srctest.New(nil), Options{}); err == nil {
		t.Fatal("NewWith without Stored should fail")
	}
	for _, b := range []sources.Board{
		{ATS: posting.Greenhouse, Token: "seagate", Host: "seagatecareers.com"},
		{ATS: posting.SuccessFactors, Token: "BadToken", Host: "seagatecareers.com"},
		{ATS: posting.SuccessFactors, Token: "seagate", Host: ""},
		{ATS: posting.SuccessFactors, Token: "seagate", Host: "seagatecareers.com", URL: "https://seagatecareers.com/sitemap.xml"},
		{ATS: posting.SuccessFactors, Token: "seagate", Host: "seagatecareers.com", Search: "firmware"},
	} {
		if _, err := s.List(context.Background(), b); err == nil {
			t.Errorf("List(%+v) succeeded, want validation error", b)
		}
	}
}
