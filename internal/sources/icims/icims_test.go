package icims

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestMain(m *testing.M) {
	os.Exit(srcutil.RunWithoutWaits(m))
}

var (
	board   = sources.Board{ATS: posting.ICIMS, Token: "careers-simventions", Company: "SimVentions, Inc"}
	noWait  = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	okText  = func(s string) srctest.Reply { return srctest.Reply{Status: 200, Body: []byte(s)} }
	sitemap = `<?xml version="1.0" encoding="utf-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>https://careers-simventions.icims.com/jobs/search</loc></url>
  <url><loc>https://careers-simventions.icims.com/jobs/1670/mid-level-devsecops-engineer/job</loc></url>
  <url><loc>https://careers-simventions.icims.com/jobs/1767/.net-developer/job</loc></url>
</urlset>`
	robotsOK = "User-agent: *\nDisallow: /jobs/login\nSitemap: https://careers-simventions.icims.com/sitemap.xml\n"
)

func detailHTML(title, desc, date, locType, city, state string) string {
	return fmt.Sprintf(`<!doctype html><html><head><script type="application/ld+json">{
		"@context": "http://schema.org",
		"@type": "JobPosting",
		"title": %q,
		"description": %q,
		"datePosted": %q,
		"employmentType": "FULL_TIME",
		"occupationalCategory": "Software",
		"jobLocationType": %q,
		"hiringOrganization": {"@type": "Organization", "name": "SimVentions, Inc"},
		"jobLocation": [{"@type": "Place", "address": {"addressLocality": %q, "addressRegion": %q, "addressCountry": "US"}}]
	}</script></head><body></body></html>`, title, desc, date, locType, city, state)
}

func TestListBasic(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://careers-simventions.icims.com/robots.txt":  okText(robotsOK),
		"https://careers-simventions.icims.com/sitemap.xml": okText(sitemap),
		"https://careers-simventions.icims.com/jobs/1670/mid-level-devsecops-engineer/job?in_iframe=1": okText(
			detailHTML("Mid-Level DevSecOps Engineer", "<p>Build CI/CD pipelines.</p>", "2026-11-16T05:00:00.000Z", "TELECOMMUTE", "Dahlgren", "VA")),
		"https://careers-simventions.icims.com/jobs/1767/.net-developer/job?in_iframe=1": okText(
			detailHTML(".NET Developer", "<p>Write C# services.</p>", "2026-12-07", "", "Fredericksburg", "VA")),
	})
	s := &source{d: d, now: func() time.Time { return time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) }, wait: noWait}
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d postings, want 2", len(got))
	}
	p0 := got[0]
	if p0.Key != "ic:careers-simventions:1670" || p0.ATS != posting.ICIMS || p0.Title != "Mid-Level DevSecOps Engineer" ||
		p0.Company != "SimVentions, Inc" || !p0.Remote || p0.Department != "Software" ||
		p0.URL != "https://careers-simventions.icims.com/jobs/1670/mid-level-devsecops-engineer/job" ||
		!strings.Contains(p0.Description, "Build CI/CD pipelines.") {
		t.Errorf("p0 = %+v", p0)
	}
	if got[1].Key != "ic:careers-simventions:1767" || got[1].Remote || got[1].Location != "Fredericksburg, VA, US" {
		t.Errorf("p1 = %+v", got[1])
	}
}

func TestSitemapIndex(t *testing.T) {
	idx := `<?xml version="1.0" encoding="utf-8"?>
<sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <sitemap><loc>https://careers-simventions.icims.com/sitemap-1.xml</loc></sitemap>
</sitemapindex>`
	child := `<?xml version="1.0" encoding="utf-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>https://careers-simventions.icims.com/jobs/100/ml-engineer/job</loc></url>
</urlset>`
	d := srctest.New(map[string]srctest.Reply{
		"https://careers-simventions.icims.com/robots.txt":                           okText(robotsOK),
		"https://careers-simventions.icims.com/sitemap.xml":                          okText(idx),
		"https://careers-simventions.icims.com/sitemap-1.xml":                        okText(child),
		"https://careers-simventions.icims.com/jobs/100/ml-engineer/job?in_iframe=1": okText(detailHTML("ML Engineer", "<p>Train models.</p>", "2026-12-01", "", "Remote", "US")),
	})
	s := &source{d: d, now: time.Now, wait: noWait}
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 1 || got[0].Key != "ic:careers-simventions:100" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestNewWithReuseDropListedAndGone(t *testing.T) {
	sm := `<?xml version="1.0" encoding="utf-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
		<url><loc>https://careers-simventions.icims.com/jobs/1/stored-role/job</loc></url>
		<url><loc>https://careers-simventions.icims.com/jobs/2/sales-intern/job</loc></url>
		<url><loc>https://careers-simventions.icims.com/jobs/3/closed-role/job</loc></url>
		<url><loc>https://careers-simventions.icims.com/jobs/4/new-engineer/job</loc></url>
	</urlset>`
	d := srctest.New(map[string]srctest.Reply{
		"https://careers-simventions.icims.com/robots.txt":                          okText(robotsOK),
		"https://careers-simventions.icims.com/sitemap.xml":                         okText(sm),
		"https://careers-simventions.icims.com/jobs/3/closed-role/job?in_iframe=1":  {Status: http.StatusGone, Body: []byte("Gone")},
		"https://careers-simventions.icims.com/jobs/4/new-engineer/job?in_iframe=1": okText(detailHTML("New Engineer", "<p>Desc</p>", "2026-12-01", "", "Austin", "TX")),
	})
	var reported Stats
	s, err := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting {
			return []posting.Posting{{Key: "ic:careers-simventions:1", ATS: posting.ICIMS, Title: "Stored Role", Description: "Cached"}}
		},
		DropListed: func(p posting.Posting) bool {
			return strings.Contains(strings.ToLower(p.Title), "intern")
		},
		Report: func(_ sources.Board, st Stats) { reported = st },
		Wait:   noWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.List(context.Background(), board)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d postings, want 2 (1 reused + 1 fetched)", len(got))
	}
	if reported.Listed != 4 || reported.Reused != 1 || reported.Prefiltered != 1 || reported.Gone != 1 || reported.Fetched != 1 {
		t.Errorf("stats = %+v", reported)
	}
}

func TestTooManyGoneFailsBoard(t *testing.T) {
	sm := `<?xml version="1.0" encoding="utf-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
		<url><loc>https://careers-simventions.icims.com/jobs/1/a/job</loc></url>
		<url><loc>https://careers-simventions.icims.com/jobs/2/b/job</loc></url>
	</urlset>`
	d := srctest.New(map[string]srctest.Reply{
		"https://careers-simventions.icims.com/robots.txt":               okText(robotsOK),
		"https://careers-simventions.icims.com/sitemap.xml":              okText(sm),
		"https://careers-simventions.icims.com/jobs/1/a/job?in_iframe=1": {Status: 404},
		"https://careers-simventions.icims.com/jobs/2/b/job?in_iframe=1": {Status: 410},
	})
	s := &source{d: d, now: time.Now, wait: noWait}
	_, err := s.List(context.Background(), board)
	if err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("err = %v, want gone failure", err)
	}
}

func TestRobotsEnforcement(t *testing.T) {
	const robotsURL = "https://careers-simventions.icims.com/robots.txt"
	for name, tc := range map[string]struct {
		reply   srctest.Reply
		wantErr error
	}{
		"disallows jobs":        {reply: okText("User-agent: *\nDisallow: /jobs/\n")},
		"disallows sitemap":     {reply: okText("User-agent: *\nDisallow: /sitemap.xml\n")},
		"crawl delay > 10s":     {reply: okText("User-agent: *\nCrawl-delay: 20\n"), wantErr: page.ErrCrawlDelayTooLong},
		"malformed crawl delay": {reply: okText("User-agent: *\nCrawl-delay: soon\n")},
		"unreadable 500":        {reply: srctest.Reply{Status: 500, Body: []byte("err")}},
	} {
		t.Run(name, func(t *testing.T) {
			// Populate sitemap and detail replies so the test can only pass by
			// failing closed at robots.txt, not on an unmocked follow-up URL.
			d := srctest.New(map[string]srctest.Reply{
				robotsURL: okText(""),
				"https://careers-simventions.icims.com/sitemap.xml": okText(sitemap),
				"https://careers-simventions.icims.com/jobs/1670/mid-level-devsecops-engineer/job?in_iframe=1": okText(
					detailHTML("Mid-Level DevSecOps Engineer", "<p>Build CI/CD pipelines.</p>", "2026-11-16T05:00:00.000Z", "TELECOMMUTE", "Dahlgren", "VA")),
				"https://careers-simventions.icims.com/jobs/1767/.net-developer/job?in_iframe=1": okText(
					detailHTML(".NET Developer", "<p>Write C# services.</p>", "2026-12-07", "", "Fredericksburg", "VA")),
			})
			d.Replies[robotsURL] = tc.reply
			s := &source{d: d, now: time.Now, wait: noWait}
			_, err := s.List(srcutil.WithRetryBudget(context.Background(), 0), board)
			if err == nil {
				t.Fatalf("%s: expected error, got nil", name)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("%s: err = %v, want %v", name, err, tc.wantErr)
			}
			if urls := d.URLs(); len(urls) != 1 || urls[0] != robotsURL {
				t.Fatalf("%s: requested %v, want only [%s]", name, urls, robotsURL)
			}
		})
	}
}

func TestCrawlDelayPacing(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://careers-simventions.icims.com/robots.txt":  okText("User-agent: *\nCrawl-delay: 5\n"),
		"https://careers-simventions.icims.com/sitemap.xml": okText(sitemap),
		"https://careers-simventions.icims.com/jobs/1670/mid-level-devsecops-engineer/job?in_iframe=1": okText(
			detailHTML("Mid-Level DevSecOps Engineer", "<p>Build CI/CD pipelines.</p>", "2026-11-16T05:00:00.000Z", "TELECOMMUTE", "Dahlgren", "VA")),
		"https://careers-simventions.icims.com/jobs/1767/.net-developer/job?in_iframe=1": okText(
			detailHTML(".NET Developer", "<p>Write C# services.</p>", "2026-12-07", "", "Fredericksburg", "VA")),
	})
	var waits []time.Duration
	s := &source{
		d:   d,
		now: time.Now,
		wait: func(_ context.Context, dur time.Duration) error {
			waits = append(waits, dur)
			return nil
		},
	}
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %d postings, err %v", len(got), err)
	}
	// 4 requests (robots.txt, sitemap.xml, 2 details) -> 3 waits, each 5s.
	if len(waits) != 3 {
		t.Fatalf("got %d waits (%v), want 3", len(waits), waits)
	}
	for i, w := range waits {
		if w != 5*time.Second {
			t.Errorf("wait[%d] = %s, want 5s", i, w)
		}
	}
}

func TestSitemapIndexDisallowedChildFailsClosed(t *testing.T) {
	idx := `<?xml version="1.0" encoding="utf-8"?>
<sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <sitemap><loc>https://careers-simventions.icims.com/private/sitemap-1.xml</loc></sitemap>
</sitemapindex>`
	child := `<?xml version="1.0" encoding="utf-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>https://careers-simventions.icims.com/jobs/100/ml-engineer/job</loc></url>
</urlset>`
	d := srctest.New(map[string]srctest.Reply{
		"https://careers-simventions.icims.com/robots.txt":                           okText("User-agent: *\nDisallow: /private/\n"),
		"https://careers-simventions.icims.com/sitemap.xml":                          okText(idx),
		"https://careers-simventions.icims.com/private/sitemap-1.xml":                okText(child),
		"https://careers-simventions.icims.com/jobs/100/ml-engineer/job?in_iframe=1": okText(detailHTML("ML Engineer", "<p>Train models.</p>", "2026-12-01", "", "Remote", "US")),
	})
	s := &source{d: d, now: time.Now, wait: noWait}
	_, err := s.List(context.Background(), board)
	if err == nil || !strings.Contains(err.Error(), "disallows /private/sitemap-1.xml") {
		t.Fatalf("err = %v, want robots disallow for child sitemap", err)
	}
	wantURLs := []string{
		"https://careers-simventions.icims.com/robots.txt",
		"https://careers-simventions.icims.com/sitemap.xml",
	}
	gotURLs := d.URLs()
	if len(gotURLs) != len(wantURLs) || gotURLs[0] != wantURLs[0] || gotURLs[1] != wantURLs[1] {
		t.Fatalf("requested %v, want %v (single robots.txt read and no disallowed child fetch)", gotURLs, wantURLs)
	}
}

func TestAdversarialPayloadsAndValidation(t *testing.T) {
	if New(nil).ATS() != posting.ICIMS {
		t.Fatal("wrong ATS")
	}
	if _, err := NewWith(nil, Options{}); err == nil {
		t.Fatal("NewWith without Stored should fail")
	}
	for name, b := range map[string]sources.Board{
		"wrong ats":    {ATS: posting.Greenhouse, Token: "careers-x"},
		"empty token":  {ATS: posting.ICIMS},
		"dot in token": {ATS: posting.ICIMS, Token: "a.b"},
		"with search":  {ATS: posting.ICIMS, Token: "careers-x", Search: "ml"},
		"with host":    {ATS: posting.ICIMS, Token: "careers-x", Host: "evil.test"},
	} {
		if _, err := New(nil).List(context.Background(), b); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}

	// Cancelled context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(nil).List(ctx, board); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled ctx: %v", err)
	}

	// Malformed XML, empty sitemap, missing JobPosting, cross-host child sitemap.
	for name, sm := range map[string]string{
		"empty":            "",
		"malformed xml":    "<urlset><url>",
		"wrong root":       "<html><body>nope</body></html>",
		"cross host child": `<sitemapindex><sitemap><loc>https://evil.test/s.xml</loc></sitemap></sitemapindex>`,
	} {
		t.Run(name, func(t *testing.T) {
			d := srctest.New(map[string]srctest.Reply{
				"https://careers-simventions.icims.com/robots.txt":  {Status: 404},
				"https://careers-simventions.icims.com/sitemap.xml": okText(sm),
			})
			s := &source{d: d, now: time.Now, wait: noWait}
			if _, err := s.List(context.Background(), board); !errors.Is(err, ErrShape) {
				t.Errorf("%s: err = %v, want ErrShape", name, err)
			}
		})
	}

	// Detail page missing JobPosting fails with ErrShape.
	d := srctest.New(map[string]srctest.Reply{
		"https://careers-simventions.icims.com/robots.txt":               {Status: 404},
		"https://careers-simventions.icims.com/sitemap.xml":              okText(`<urlset><url><loc>https://careers-simventions.icims.com/jobs/1/a/job</loc></url></urlset>`),
		"https://careers-simventions.icims.com/jobs/1/a/job?in_iframe=1": okText("<html><body>no jsonld</body></html>"),
	})
	s := &source{d: d, now: time.Now, wait: noWait}
	if _, err := s.List(context.Background(), board); !errors.Is(err, ErrShape) {
		t.Errorf("missing jsonld: err = %v, want ErrShape", err)
	}
}
