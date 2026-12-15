package icims

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
  <sitemap><loc>https://careers-simventions.icims.com/sitemap-pages.xml</loc></sitemap>
  <sitemap><loc>https://careers-simventions.icims.com/sitemap-1.xml</loc></sitemap>
</sitemapindex>`
	nonJobChild := `<?xml version="1.0" encoding="utf-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>https://careers-simventions.icims.com/jobs/search</loc></url>
</urlset>`
	child := `<?xml version="1.0" encoding="utf-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>https://careers-simventions.icims.com/jobs/100/ml-engineer/job</loc></url>
</urlset>`
	d := srctest.New(map[string]srctest.Reply{
		"https://careers-simventions.icims.com/robots.txt":                           okText(robotsOK),
		"https://careers-simventions.icims.com/sitemap.xml":                          okText(idx),
		"https://careers-simventions.icims.com/sitemap-pages.xml":                    okText(nonJobChild),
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

type followed struct {
	d  *srctest.Doer
	to map[string]string
}

func (f followed) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	resp, err := f.d.Do(ctx, req)
	if dest, hit := f.to[req.URL.String()]; hit && resp != nil {
		u, perr := url.Parse(dest)
		if perr != nil {
			return nil, perr
		}
		resp.Request = &http.Request{Method: req.Method, URL: u}
	}
	return resp, err
}

func TestDetailRedirectSameJobAndGone(t *testing.T) {
	sm := `<?xml version="1.0" encoding="utf-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
		<url><loc>https://careers-simventions.icims.com/jobs/1/old-slug/job</loc></url>
		<url><loc>https://careers-simventions.icims.com/jobs/2/closed-role/job</loc></url>
	</urlset>`
	job1URL := "https://careers-simventions.icims.com/jobs/1/old-slug/job?in_iframe=1"
	job2URL := "https://careers-simventions.icims.com/jobs/2/closed-role/job?in_iframe=1"
	d := followed{
		d: srctest.New(map[string]srctest.Reply{
			"https://careers-simventions.icims.com/robots.txt":  okText(robotsOK),
			"https://careers-simventions.icims.com/sitemap.xml": okText(sm),
			job1URL: okText(detailHTML("Renamed Role", "<p>Desc</p>", "2026-12-01", "", "Austin", "TX")),
			job2URL: okText("<html><body>search page</body></html>"),
		}),
		to: map[string]string{
			job1URL: "https://careers-simventions.icims.com/jobs/1/new-slug/job?in_iframe=1",
			job2URL: "https://careers-simventions.icims.com/jobs/search",
		},
	}
	var reported Stats
	s, err := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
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
	if len(got) != 1 || got[0].Key != "ic:careers-simventions:1" || reported.Gone != 1 || reported.Fetched != 1 {
		t.Fatalf("got=%+v stats=%+v", got, reported)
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

	// Malformed XML, empty/search-only sitemaps, unmatched /jobs/ paths, cross-host child sitemap.
	for name, sm := range map[string]string{
		"empty":                  "",
		"malformed xml":          "<urlset><url>",
		"wrong root":             "<html><body>nope</body></html>",
		"empty urlset":           `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"></urlset>`,
		"search only urlset":     `<urlset><url><loc>https://careers-simventions.icims.com/jobs/search</loc></url></urlset>`,
		"unmatched jobs path":    `<urlset><url><loc>https://careers-simventions.icims.com/jobs/1670/devsecops</loc></url></urlset>`,
		"non numeric job id":     `<urlset><url><loc>https://careers-simventions.icims.com/jobs/abc/devsecops/job</loc></url></urlset>`,
		"unexpected jobs suburl": `<urlset><url><loc>https://careers-simventions.icims.com/jobs/login</loc></url></urlset>`,
		"cross host child":       `<sitemapindex><sitemap><loc>https://evil.test/s.xml</loc></sitemap></sitemapindex>`,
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

	// Sitemapindex whose child sitemaps list zero jobs fails with ErrShape.
	t.Run("empty sitemapindex results", func(t *testing.T) {
		idx := `<sitemapindex><sitemap><loc>https://careers-simventions.icims.com/sitemap-1.xml</loc></sitemap></sitemapindex>`
		child := `<urlset><url><loc>https://careers-simventions.icims.com/jobs/search</loc></url></urlset>`
		d := srctest.New(map[string]srctest.Reply{
			"https://careers-simventions.icims.com/robots.txt":    {Status: 404},
			"https://careers-simventions.icims.com/sitemap.xml":   okText(idx),
			"https://careers-simventions.icims.com/sitemap-1.xml": okText(child),
		})
		s := &source{d: d, now: time.Now, wait: noWait}
		if _, err := s.List(context.Background(), board); !errors.Is(err, ErrShape) {
			t.Errorf("empty sitemapindex results: err = %v, want ErrShape", err)
		}
	})

	// Detail redirects to another job, another host, http, or non-job path fail with ErrShape.
	for name, dest := range map[string]string{
		"redirect another job":     "https://careers-simventions.icims.com/jobs/999/other/job?in_iframe=1",
		"redirect another host":    "https://other.icims.com/jobs/1/a/job?in_iframe=1",
		"redirect look-alike host": "https://careers-simventions.icims.com.evil.test/jobs/1/a/job?in_iframe=1",
		"redirect http":            "http://careers-simventions.icims.com/jobs/1/a/job?in_iframe=1",
		"redirect login":           "https://careers-simventions.icims.com/jobs/login",
	} {
		t.Run(name, func(t *testing.T) {
			jobURL := "https://careers-simventions.icims.com/jobs/1/a/job?in_iframe=1"
			d := followed{
				d: srctest.New(map[string]srctest.Reply{
					"https://careers-simventions.icims.com/robots.txt":  {Status: 404},
					"https://careers-simventions.icims.com/sitemap.xml": okText(`<urlset><url><loc>https://careers-simventions.icims.com/jobs/1/a/job</loc></url></urlset>`),
					jobURL: okText(detailHTML("Other Role", "<p>Desc</p>", "2026-12-01", "", "Austin", "TX")),
				}),
				to: map[string]string{jobURL: dest},
			}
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

func TestDetailBadRowIsolation(t *testing.T) {
	const n = 10
	var sm strings.Builder
	sm.WriteString(`<?xml version="1.0" encoding="utf-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	urls := make([]string, n)
	for i := 0; i < n; i++ {
		loc := fmt.Sprintf("https://careers-simventions.icims.com/jobs/%d/role-%d/job", 1000+i, i)
		urls[i] = loc + "?in_iframe=1"
		fmt.Fprintf(&sm, `<url><loc>%s</loc></url>`, loc)
	}
	sm.WriteString(`</urlset>`)

	makeSource := func(overrides map[int]srctest.Reply) (sources.Source, *[]Stats) {
		replies := map[string]srctest.Reply{
			"https://careers-simventions.icims.com/robots.txt":  okText(robotsOK),
			"https://careers-simventions.icims.com/sitemap.xml": okText(sm.String()),
		}
		for i, u := range urls {
			if rep, ok := overrides[i]; ok {
				replies[u] = rep
				continue
			}
			replies[u] = okText(detailHTML(fmt.Sprintf("Role %d", i), "<p>Desc</p>", "2026-12-01", "", "Austin", "TX"))
		}
		var reps []Stats
		s, err := NewWith(srctest.New(replies), Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { reps = append(reps, st) },
			Wait:   noWait,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, &reps
	}

	badTitle := okText(detailHTML("", "<p>Desc</p>", "2026-12-01", "", "Austin", "TX"))
	badDate := okText(detailHTML("Role", "<p>Desc</p>", "not-a-date", "", "Austin", "TX"))

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		s, reps := makeSource(map[int]srctest.Reply{0: badTitle})
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, count int, _ string) { reported += count })
		got, err := s.List(ctx, board)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != n-1 {
			t.Fatalf("got %d postings, want %d", len(got), n-1)
		}
		if reported != 1 {
			t.Fatalf("sink reported %d bad rows, want 1", reported)
		}
		if len(*reps) != 1 || (*reps)[0].Bad != 1 {
			t.Fatalf("Stats = %+v, want Bad=1", *reps)
		}
	})

	t.Run("without sink bad row fails closed", func(t *testing.T) {
		s, _ := makeSource(map[int]srctest.Reply{0: badDate})
		if _, err := s.List(context.Background(), board); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		s, _ := makeSource(map[int]srctest.Reply{0: badTitle, 1: badDate})
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, count int, _ string) { reported += count })
		if _, err := s.List(ctx, board); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("missing JobPosting fails the board even with sink", func(t *testing.T) {
		s, _ := makeSource(map[int]srctest.Reply{0: okText("<html><body>no jsonld</body></html>")})
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, count int, _ string) { reported += count })
		_, err := s.List(ctx, board)
		if !errors.Is(err, ErrShape) {
			t.Fatalf("err = %v, want ErrShape", err)
		}
		if srcutil.IsBadRow(err) {
			t.Fatalf("missing JobPosting must not be marked as a bad row: %v", err)
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on missing JobPosting, got %d", reported)
		}
	})
}

// A portal's own pages under /jobs/ (login, intro) are not job pages and do
// not fail the board; a /jobs/{digits}/... path that is not a job page does.
func TestSitemapPortalPagesIgnoredJobDriftFails(t *testing.T) {
	good := "https://careers-simventions.icims.com/jobs/7/role/job"
	run := func(t *testing.T, extra string) error {
		sm := `<urlset><url><loc>` + good + `</loc></url>` + extra + `</urlset>`
		d := srctest.New(map[string]srctest.Reply{
			"https://careers-simventions.icims.com/robots.txt":  {Status: 404},
			"https://careers-simventions.icims.com/sitemap.xml": okText(sm),
			good + "?in_iframe=1":                               okText(detailHTML("Role", "<p>Desc</p>", "2026-12-01", "", "Austin", "TX")),
		})
		s := &source{d: d, now: time.Now, wait: noWait}
		_, err := s.List(context.Background(), board)
		return err
	}
	if err := run(t, `<url><loc>https://careers-simventions.icims.com/jobs/login</loc></url><url><loc>https://careers-simventions.icims.com/jobs/intro?hashed=1</loc></url><url><loc>https://careers-simventions.icims.com/jobs/candidate/profile</loc></url>`); err != nil {
		t.Errorf("portal pages under /jobs/: err = %v, want nil", err)
	}
	if err := run(t, `<url><loc>https://careers-simventions.icims.com/jobs/8/role</loc></url>`); !errors.Is(err, ErrShape) {
		t.Errorf("drifted job path: err = %v, want ErrShape", err)
	}
}

// A detail page redirected to another job on the portal is that one row's
// fault: with a sink it is skipped within the bound, not the board's failure.
func TestDetailRedirectToAnotherJobIsBadRow(t *testing.T) {
	const n = 10
	var sm strings.Builder
	sm.WriteString(`<urlset>`)
	replies := map[string]srctest.Reply{"https://careers-simventions.icims.com/robots.txt": {Status: 404}}
	for i := 0; i < n; i++ {
		loc := fmt.Sprintf("https://careers-simventions.icims.com/jobs/%d/role/job", 100+i)
		fmt.Fprintf(&sm, `<url><loc>%s</loc></url>`, loc)
		replies[loc+"?in_iframe=1"] = okText(detailHTML(fmt.Sprintf("Role %d", i), "<p>Desc</p>", "2026-12-01", "", "Austin", "TX"))
	}
	sm.WriteString(`</urlset>`)
	replies["https://careers-simventions.icims.com/sitemap.xml"] = okText(sm.String())
	d := followed{d: srctest.New(replies), to: map[string]string{
		"https://careers-simventions.icims.com/jobs/100/role/job?in_iframe=1": "https://careers-simventions.icims.com/jobs/999/merged/job?in_iframe=1",
	}}
	var reported Stats
	s, err := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		Report: func(_ sources.Board, st Stats) { reported = st },
		Wait:   noWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, c int, _ string) { skipped += c })
	got, err := s.List(ctx, board)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != n-1 || skipped != 1 || reported.Bad != 1 {
		t.Fatalf("got %d postings, sink %d, stats %+v; want %d, 1, Bad=1", len(got), skipped, reported, n-1)
	}
	// Without a sink the same redirect still fails the board.
	s2 := &source{d: d, now: time.Now, wait: noWait}
	if _, err := s2.List(context.Background(), board); !errors.Is(err, ErrShape) {
		t.Fatalf("without sink: err = %v, want ErrShape", err)
	}
}

func TestSchemaOrgEdgeCases(t *testing.T) {
	graphHTML := `<!doctype html><html><head><script type="application/ld+json">{
		"@context": "https://schema.org",
		"@graph": [
			{"@type": "Organization", "name": "SimVentions, Inc"},
			{
				"@type": "https://schema.org/JobPosting",
				"title": "Graph Engineer",
				"description": "<p>Build` + "\t" + `graph` + "\n" + `tools.</p>",
				"datePosted": "2026-11-16T05:30:00",
				"occupationalCategory": "Platform",
				"jobLocation": {"@type": "Place", "address": {"addressLocality": "Dahlgren", "addressRegion": "VA", "addressCountry": {"@type": "Country", "name": "US"}}}
			}
		]
	}</script></head><body></body></html>`
	arrayHTML := `<!doctype html><html><head><script type="application/ld+json">[
		{"@type": "schema:JobPosting",
		 "title": "Array Engineer",
		 "description": "<p>Ship` + "\t" + `arrays.</p>",
		 "datePosted": "2026-12-07T08:15:00",
		 "jobLocation": {"@type": "Place", "address": {"addressLocality": "Austin", "addressRegion": "TX", "addressCountry": {"@type": "Country", "name": "US"}}}}
	]</script></head><body></body></html>`

	d := srctest.New(map[string]srctest.Reply{
		"https://careers-simventions.icims.com/robots.txt":                                             okText(robotsOK),
		"https://careers-simventions.icims.com/sitemap.xml":                                            okText(sitemap),
		"https://careers-simventions.icims.com/jobs/1670/mid-level-devsecops-engineer/job?in_iframe=1": okText(graphHTML),
		"https://careers-simventions.icims.com/jobs/1767/.net-developer/job?in_iframe=1":               okText(arrayHTML),
	})
	s := &source{d: d, now: func() time.Time { return time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) }, wait: noWait}
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 2 {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if got[0].Title != "Graph Engineer" || got[0].Department != "Platform" || got[0].Location != "Dahlgren, VA, US" ||
		!strings.Contains(got[0].Description, "Build graph tools.") ||
		!got[0].PostedAt.Equal(time.Date(2026, 11, 16, 5, 30, 0, 0, time.UTC)) {
		t.Errorf("p0 = %+v", got[0])
	}
	if got[1].Title != "Array Engineer" || got[1].Location != "Austin, TX, US" ||
		!strings.Contains(got[1].Description, "Ship arrays.") ||
		!got[1].PostedAt.Equal(time.Date(2026, 12, 7, 8, 15, 0, 0, time.UTC)) {
		t.Errorf("p1 = %+v", got[1])
	}
}

func TestLocationFallbacks(t *testing.T) {
	plainLocHTML := `<!doctype html><html><head><script type="application/ld+json">{
		"@type": "JobPosting",
		"title": "Plain Location Role",
		"description": "<p>Desc.</p>",
		"datePosted": "2026-12-01",
		"jobLocation": ["Reston, VA", {"@type": "Place", "name": "HQ Campus", "address": {"@type": "PostalAddress"}}]
	}</script></head><body></body></html>`
	namedLocHTML := `<!doctype html><html><head><script type="application/ld+json">{
		"@type": "JobPosting",
		"title": "Named Location Role",
		"description": "<p>Desc.</p>",
		"datePosted": "2026-12-02",
		"jobLocation": {"@type": "Place", "address": "Herndon, Virginia"}
	}</script></head><body></body></html>`

	d := srctest.New(map[string]srctest.Reply{
		"https://careers-simventions.icims.com/robots.txt":                                             okText(robotsOK),
		"https://careers-simventions.icims.com/sitemap.xml":                                            okText(sitemap),
		"https://careers-simventions.icims.com/jobs/1670/mid-level-devsecops-engineer/job?in_iframe=1": okText(plainLocHTML),
		"https://careers-simventions.icims.com/jobs/1767/.net-developer/job?in_iframe=1":               okText(namedLocHTML),
	})
	s := &source{d: d, now: func() time.Time { return time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) }, wait: noWait}
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 2 {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if got[0].Location != "Reston, VA; HQ Campus" {
		t.Errorf("p0.Location = %q, want %q", got[0].Location, "Reston, VA; HQ Campus")
	}
	if got[1].Location != "Herndon, Virginia" {
		t.Errorf("p1.Location = %q, want %q", got[1].Location, "Herndon, Virginia")
	}
}

func TestDetailHandlesLongScriptsCommentsAndQuotedAngles(t *testing.T) {
	page := `<!doctype html><html><head>` +
		`<script data-track="` + strings.Repeat("z", 2048) + `">var x=1;</script>` +
		`<!-- <script type="application/ld+json">{"@type":"JobPosting","title":"Commented"}</script> -->` +
		`<script data-expr="a>b" type="application/ld+json">{
			"@type": "JobPosting",
			"title": "Resilient iCIMS Role",
			"description": "<p>Build services.</p>",
			"datePosted": "2026-12-01",
			"jobLocation": [{"@type": "Place", "address": {"addressLocality": "Reston", "addressRegion": "VA", "addressCountry": "US"}}]
		}</script></head><body></body></html>`

	sm := `<?xml version="1.0" encoding="utf-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
		<url><loc>https://careers-simventions.icims.com/jobs/1670/mid-level-devsecops-engineer/job</loc></url>
	</urlset>`
	d := srctest.New(map[string]srctest.Reply{
		"https://careers-simventions.icims.com/robots.txt":                                             okText(robotsOK),
		"https://careers-simventions.icims.com/sitemap.xml":                                            okText(sm),
		"https://careers-simventions.icims.com/jobs/1670/mid-level-devsecops-engineer/job?in_iframe=1": okText(page),
	})
	s := &source{d: d, now: func() time.Time { return time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) }, wait: noWait}
	got, err := s.List(context.Background(), board)
	if err != nil || len(got) != 1 || got[0].Title != "Resilient iCIMS Role" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}
