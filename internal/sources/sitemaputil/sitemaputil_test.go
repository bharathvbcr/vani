package sitemaputil

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func noWait(context.Context, time.Duration) error { return nil }

func TestCheckRobotsPolicies(t *testing.T) {
	t.Run("allows and raises pacer interval within 10s", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nCrawl-delay: 5\nAllow: /\n")}, true
		})
		pace := &srcutil.Pacer{Every: 2 * time.Second, Sleep: noWait}
		pol, err := CheckRobots(context.Background(), d, pace, "delay5.sitemaputil.test", "/sitemap.xml", "/job/")
		if err != nil {
			t.Fatalf("CheckRobots: %v", err)
		}
		if !pol.Allows("/job/123") {
			t.Error("expected /job/123 to be allowed")
		}
		if pace.Every != 5*time.Second {
			t.Errorf("pace.Every = %v, want 5s", pace.Every)
		}
	})

	t.Run("fails closed on Crawl-delay above 10s", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nCrawl-delay: 15\nAllow: /\n")}, true
		})
		pace := &srcutil.Pacer{Every: 2 * time.Second, Sleep: noWait}
		_, err := CheckRobots(context.Background(), d, pace, "delay15.sitemaputil.test", "/sitemap.xml")
		if err == nil || !errors.Is(err, page.ErrCrawlDelayTooLong) {
			t.Fatalf("CheckRobots err = %v, want ErrCrawlDelayTooLong", err)
		}
	})

	t.Run("fails closed on disallowed path for Vani agent", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 200, Body: []byte("User-agent: Vani\nDisallow: /job/\n\nUser-agent: *\nAllow: /\n")}, true
		})
		pace := &srcutil.Pacer{Every: 2 * time.Second, Sleep: noWait}
		_, err := CheckRobots(context.Background(), d, pace, "disallowed.sitemaputil.test", "/sitemap.xml", "/job/")
		if err == nil || !strings.Contains(err.Error(), "disallows /job/") {
			t.Fatalf("CheckRobots err = %v, want disallow error", err)
		}
	})

	t.Run("fails closed on unreadable robots.txt 500", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 500, Body: []byte("internal error")}, true
		})
		pace := &srcutil.Pacer{Every: 2 * time.Second, Sleep: noWait}
		_, err := CheckRobots(context.Background(), d, pace, "err500.sitemaputil.test", "/sitemap.xml")
		if err == nil {
			t.Fatal("expected error on HTTP 500 robots.txt")
		}
	})

	t.Run("404 robots.txt permits crawling", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 404, Body: []byte("not found")}, true
		})
		pace := &srcutil.Pacer{Every: 2 * time.Second, Sleep: noWait}
		pol, err := CheckRobots(context.Background(), d, pace, "missing404.sitemaputil.test", "/sitemap.xml")
		if err != nil {
			t.Fatalf("CheckRobots 404: %v", err)
		}
		if !pol.Allows("/sitemap.xml") {
			t.Error("expected 404 robots.txt to allow paths")
		}
	})
}

func TestFetchSitemapAndIndex(t *testing.T) {
	shapeErr := errors.New("test: shape")

	t.Run("urlset", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>https://a.test/job/1</loc></url><url><loc>https://a.test/job/2</loc></url></urlset>`)}, true
		})
		pace := &srcutil.Pacer{Every: time.Millisecond, Sleep: noWait}
		locs, err := FetchSitemap(context.Background(), d, pace, "a.test", FetchOptions{
			SitemapPath: "/sitemap.xml",
			AllowIndex:  true,
			ShapeErr:    shapeErr,
		})
		if err != nil {
			t.Fatalf("FetchSitemap: %v", err)
		}
		if len(locs) != 2 || locs[0] != "https://a.test/job/1" || locs[1] != "https://a.test/job/2" {
			t.Fatalf("locs = %v", locs)
		}
	})

	t.Run("1-level sitemapindex", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			switch r.URL {
			case "https://idx.test/sitemap.xml":
				return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><sitemap><loc>https://idx.test/sitemap-1.xml</loc></sitemap><sitemap><loc>https://idx.test/sitemap-2.xml</loc></sitemap></sitemapindex>`)}, true
			case "https://idx.test/sitemap-1.xml":
				return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><urlset><url><loc>https://idx.test/job/1</loc></url></urlset>`)}, true
			case "https://idx.test/sitemap-2.xml":
				return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><urlset><url><loc>https://idx.test/job/2</loc></url></urlset>`)}, true
			}
			return srctest.Reply{Status: 404}, true
		})
		pace := &srcutil.Pacer{Every: time.Millisecond, Sleep: noWait}
		locs, err := FetchSitemap(context.Background(), d, pace, "idx.test", FetchOptions{
			SitemapPath: "/sitemap.xml",
			AllowIndex:  true,
			ShapeErr:    shapeErr,
		})
		if err != nil {
			t.Fatalf("FetchSitemap index: %v", err)
		}
		if len(locs) != 2 {
			t.Fatalf("locs = %v, want 2", locs)
		}
	})

	t.Run("nested sitemapindex rejected", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if r.URL == "https://nested.test/sitemap.xml" {
				return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><sitemapindex><sitemap><loc>https://nested.test/child.xml</loc></sitemap></sitemapindex>`)}, true
			}
			return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><sitemapindex><sitemap><loc>https://nested.test/grandchild.xml</loc></sitemap></sitemapindex>`)}, true
		})
		pace := &srcutil.Pacer{Every: time.Millisecond, Sleep: noWait}
		_, err := FetchSitemap(context.Background(), d, pace, "nested.test", FetchOptions{
			SitemapPath: "/sitemap.xml",
			AllowIndex:  true,
			ShapeErr:    shapeErr,
		})
		if err == nil || !errors.Is(err, shapeErr) {
			t.Fatalf("nested sitemapindex err = %v, want shapeErr", err)
		}
	})

	t.Run("cross-host child sitemap rejected", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0"?><sitemapindex><sitemap><loc>https://evil.test/child.xml</loc></sitemap></sitemapindex>`)}, true
		})
		pace := &srcutil.Pacer{Every: time.Millisecond, Sleep: noWait}
		_, err := FetchSitemap(context.Background(), d, pace, "host.test", FetchOptions{
			SitemapPath: "/sitemap.xml",
			AllowIndex:  true,
			ShapeErr:    shapeErr,
		})
		if err == nil || !errors.Is(err, shapeErr) {
			t.Fatalf("cross-host child err = %v, want shapeErr", err)
		}
	})

	t.Run("gzip sitemap rejected", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 200, Body: []byte{0x1f, 0x8b, 0x08, 0x00}}, true
		})
		pace := &srcutil.Pacer{Every: time.Millisecond, Sleep: noWait}
		_, err := FetchSitemap(context.Background(), d, pace, "gz.test", FetchOptions{
			SitemapPath: "/sitemap.xml",
			AllowIndex:  true,
			ShapeErr:    shapeErr,
		})
		if err == nil || !errors.Is(err, shapeErr) {
			t.Fatalf("gzip err = %v, want shapeErr", err)
		}
	})

	t.Run("404 returns ErrBoardNotFound", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 404}, true
		})
		pace := &srcutil.Pacer{Every: time.Millisecond, Sleep: noWait}
		_, err := FetchSitemap(context.Background(), d, pace, "gone.test", FetchOptions{
			SitemapPath: "/sitemap.xml",
			ShapeErr:    shapeErr,
		})
		if !errors.Is(err, srcutil.ErrBoardNotFound) {
			t.Fatalf("404 err = %v, want ErrBoardNotFound", err)
		}
	})
}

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

func TestFetchDetailGoneAndBotChallenge(t *testing.T) {
	pace := &srcutil.Pacer{Every: time.Millisecond, Sleep: noWait}

	for _, status := range []int{404, 410} {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: status}, true
		})
		_, _, err := FetchDetail(context.Background(), d, pace, "https://a.test/job/1", "a.test")
		if !errors.Is(err, ErrDetailGone) {
			t.Errorf("status %d: err = %v, want ErrDetailGone", status, err)
		}
	}

	t.Run("home redirect is gone", func(t *testing.T) {
		d := &redirectDoer{
			base: srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				return srctest.Reply{Status: 200, Body: []byte("<html>home</html>")}, true
			}),
			redirects: map[string]string{"https://a.test/job/1": "https://a.test/"},
		}
		_, _, err := FetchDetail(context.Background(), d, pace, "https://a.test/job/1", "a.test")
		if !errors.Is(err, ErrDetailGone) {
			t.Fatalf("home redirect err = %v, want ErrDetailGone", err)
		}
	})

	t.Run("same-host job redirect succeeds", func(t *testing.T) {
		d := &redirectDoer{
			base: srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				return srctest.Reply{Status: 200, Body: []byte("<html>ok</html>")}, true
			}),
			redirects: map[string]string{"https://a.test/job/Fremont/123/": "https://a.test/job/Fremont-CA/123-en_US/"},
		}
		body, finalURL, err := FetchDetail(context.Background(), d, pace, "https://a.test/job/Fremont/123/", "a.test")
		if err != nil || string(body) != "<html>ok</html>" || finalURL == nil || finalURL.String() != "https://a.test/job/Fremont-CA/123-en_US/" {
			t.Fatalf("got body=%q final=%v err=%v", body, finalURL, err)
		}
	})

	t.Run("HTTP 403 fails closed with ErrBotChallenge", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{Status: 403, Body: []byte("Forbidden")}, true
		})
		_, _, err := FetchDetail(context.Background(), d, pace, "https://a.test/job/1", "a.test")
		if !errors.Is(err, ErrBotChallenge) {
			t.Fatalf("403 err = %v, want ErrBotChallenge", err)
		}
	})

	t.Run("cf-mitigated challenge fails closed with ErrBotChallenge", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			return srctest.Reply{
				Status: 200,
				Header: http.Header{"Cf-Mitigated": []string{"challenge"}},
				Body:   []byte("<html>Just a moment...</html>"),
			}, true
		})
		_, _, err := FetchDetail(context.Background(), d, pace, "https://a.test/job/1", "a.test")
		if !errors.Is(err, ErrBotChallenge) {
			t.Fatalf("cf-mitigated err = %v, want ErrBotChallenge", err)
		}
	})
}

func TestExtractHTMLFieldsAndFlexibleDate(t *testing.T) {
	doc := `<!doctype html><html><body>
		<h1 data-careersite-propertyid="title">Staff Firmware Engineer</h1>
		<dl>
			<dt>Date</dt><dd>Dec 04, 2026</dd>
			<dt>Requisition ID</dt><dd>REQ-42</dd>
			<dt>Department</dt><dd>Storage Firmware</dd>
		</dl>
		<div class="jobdescription"><p>Design embedded NVMe firmware in C and Rust.</p></div>
	</body></html>`
	f := ExtractHTMLFields(doc, nil)
	if f.Title != "Staff Firmware Engineer" {
		t.Errorf("Title = %q", f.Title)
	}
	if f.DatePosted != "Dec 04, 2026" {
		t.Errorf("DatePosted = %q", f.DatePosted)
	}
	if f.RequisitionID != "REQ-42" {
		t.Errorf("RequisitionID = %q", f.RequisitionID)
	}
	if f.Department != "Storage Firmware" {
		t.Errorf("Department = %q", f.Department)
	}
	if !strings.Contains(f.Description, "NVMe firmware") {
		t.Errorf("Description = %q", f.Description)
	}
	tm, ok := ParseFlexibleDate(f.DatePosted)
	if !ok || tm.Year() != 2026 || tm.Month() != time.December || tm.Day() != 4 {
		t.Errorf("ParseFlexibleDate(%q) = %v, %v", f.DatePosted, tm, ok)
	}

	// Custom PageExtract overrides.
	customDoc := `<html><body>
		<div class="custom-title">Principal Systems Architect</div>
		<div class="custom-loc">Seattle, WA</div>
		<div class="custom-co">Acme Corp</div>
		<section id="jd"><p>Lead distributed storage architecture.</p></section>
	</body></html>`
	f2 := ExtractHTMLFields(customDoc, &sources.PageExtract{
		Title:       ".custom-title",
		Location:    ".custom-loc",
		Company:     ".custom-co",
		Description: "#jd",
	})
	if f2.Title != "Principal Systems Architect" || f2.Location != "Seattle, WA" || f2.Company != "Acme Corp" || !strings.Contains(f2.Description, "distributed storage") {
		t.Fatalf("custom extract = %+v", f2)
	}
}
