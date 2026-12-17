package successfactors

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

var (
	csbBoard = sources.Board{ATS: posting.SuccessFactors, Token: "seagate", Company: "Seagate", Host: "seagatecareers.com"}
	rcmBoard = sources.Board{ATS: posting.SuccessFactors, Token: "AcmeCorp", Company: "Acme", Host: "career4.successfactors.com"}
)

func noWait(context.Context, time.Duration) error { return nil }

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newFastSource(t *testing.T, d *srctest.Doer) sources.Source {
	t.Helper()
	s, err := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		Wait:   noWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCSBSeagateNoJSONLDAndJSONLD(t *testing.T) {
	seagateHTML := readFixture(t, "csb_seagate.html")
	jsonldHTML := readFixture(t, "csb_jsonld.html")
	sitemap := `<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>https://seagatecareers.com/</loc></url>
  <url><loc>https://seagatecareers.com/search/</loc></url>
  <url><loc>https://seagatecareers.com/job/Fremont-Staff-Firmware-Engineer/123456789/</loc></url>
  <url><loc>https://seagatecareers.com/job/Austin-Principal-Systems-Engineer/250124-en_US/</loc></url>
</urlset>`

	var requested []string
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		requested = append(requested, r.URL)
		u, _ := url.Parse(r.URL)
		switch u.Path {
		case "/robots.txt":
			return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nDisallow: /services/\nAllow: /\n")}, true
		case "/sitemap.xml":
			return srctest.Reply{Status: 200, Body: []byte(sitemap)}, true
		case "/job/Fremont-Staff-Firmware-Engineer/123456789/":
			return srctest.Reply{Status: 200, Body: seagateHTML}, true
		case "/job/Austin-Principal-Systems-Engineer/250124-en_US/":
			return srctest.Reply{Status: 200, Body: jsonldHTML}, true
		}
		return srctest.Reply{}, false
	})

	var stats Stats
	s, err := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		Report: func(_ sources.Board, st Stats) { stats = st },
		Wait:   noWait,
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.List(context.Background(), csbBoard)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d postings, want 2", len(got))
	}
	if stats.Listed != 2 || stats.Fetched != 2 {
		t.Errorf("stats = %+v, want Listed=2 Fetched=2", stats)
	}
	for _, u := range requested {
		if strings.Contains(u, "/services/") {
			t.Errorf("unexpected request to disallowed /services/ path: %s", u)
		}
	}

	// Verify Seagate-style no-JSON-LD posting:
	p0 := got[0]
	if p0.Key != "sf:seagate:123456789" || p0.ATS != posting.SuccessFactors || p0.Company != "Seagate" {
		t.Errorf("p0 identity = %+v", p0)
	}
	if p0.Title != "Staff Firmware Engineer" {
		t.Errorf("p0.Title = %q, want Staff Firmware Engineer", p0.Title)
	}
	if p0.Location != "Fremont" {
		t.Errorf("p0.Location = %q, want Fremont (from URL slug)", p0.Location)
	}
	wantDate := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	if !p0.PostedAt.Equal(wantDate) {
		t.Errorf("p0.PostedAt = %v, want %v", p0.PostedAt, wantDate)
	}
	if !strings.Contains(p0.Description, "Requisition ID: 250123") || !strings.Contains(p0.Description, "hyperscale drives") {
		t.Errorf("p0.Description missing expected content: %q", p0.Description)
	}

	// Verify JSON-LD posting:
	p1 := got[1]
	if p1.Key != "sf:seagate:250124-en_us" || p1.Title != "Principal Systems Engineer" || p1.Location != "Austin, TX, US" {
		t.Errorf("p1 = %+v", p1)
	}
	if !strings.Contains(p1.Description, "distributed telemetry") {
		t.Errorf("p1.Description = %q", p1.Description)
	}
}

func TestHostedRCMAllFourHostFamilies(t *testing.T) {
	listHTML := readFixture(t, "rcm_list.html")
	detailHTML := readFixture(t, "rcm_detail.html")
	jsonldHTML := readFixture(t, "csb_jsonld.html")

	hosts := []string{
		"career4.successfactors.com",
		"career5.successfactors.eu",
		"career8.sapsf.com",
		"career2.sapsf.eu",
	}
	for _, host := range hosts {
		t.Run(host, func(t *testing.T) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				if !strings.EqualFold(u.Hostname(), host) {
					t.Errorf("request left host %s: %s", host, r.URL)
				}
				switch u.Path {
				case "/robots.txt":
					return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nDisallow: /services/\n")}, true
				case "/career":
					if u.Query().Get("career_job_req_id") == "41001" {
						return srctest.Reply{Status: 200, Body: detailHTML}, true
					}
					return srctest.Reply{Status: 200, Body: listHTML}, true
				case "/sfcareer/jobreqcareer":
					if u.Query().Get("jobId") == "41002" {
						return srctest.Reply{Status: 200, Body: jsonldHTML}, true
					}
				}
				return srctest.Reply{}, false
			})
			s := newFastSource(t, d)
			b := sources.Board{ATS: posting.SuccessFactors, Token: "AcmeCorp", Company: "Acme", Host: host}
			got, err := s.List(context.Background(), b)
			if err != nil {
				t.Fatalf("List(%s): %v", host, err)
			}
			if len(got) != 2 {
				t.Fatalf("got %d postings, want 2", len(got))
			}
			if got[0].Key != "sf:acmecorp:41001" || got[0].Title != "Senior Backend Engineer" || got[0].Location != "San Jose, CA, US" {
				t.Errorf("got[0] = %+v", got[0])
			}
			if got[1].Key != "sf:acmecorp:41002" || got[1].Title != "Principal Systems Engineer" {
				t.Errorf("got[1] = %+v", got[1])
			}
		})
	}
}

func TestRobotsTxtEnforcement(t *testing.T) {
	t.Run("CSB disallow sitemap", func(t *testing.T) {
		var sitemapHits atomic.Int32
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if strings.HasSuffix(r.URL, "/robots.txt") {
				return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nDisallow: /sitemap.xml\n")}, true
			}
			sitemapHits.Add(1)
			return srctest.Reply{Status: 200}, true
		})
		if _, err := newFastSource(t, d).List(context.Background(), csbBoard); err == nil || !strings.Contains(err.Error(), "disallows /sitemap.xml") {
			t.Fatalf("err = %v, want robots disallow /sitemap.xml", err)
		}
		if sitemapHits.Load() != 0 {
			t.Fatalf("sitemap was fetched despite robots.txt disallow")
		}
	})

	t.Run("CSB disallow /job/", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if strings.HasSuffix(r.URL, "/robots.txt") {
				return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nDisallow: /job/\n")}, true
			}
			return srctest.Reply{Status: 200}, true
		})
		if _, err := newFastSource(t, d).List(context.Background(), csbBoard); err == nil || !strings.Contains(err.Error(), "disallows /job/") {
			t.Fatalf("err = %v, want robots disallow /job/", err)
		}
	})

	t.Run("RCM disallow /career", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if strings.HasSuffix(r.URL, "/robots.txt") {
				return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nDisallow: /career\n")}, true
			}
			return srctest.Reply{Status: 200}, true
		})
		if _, err := newFastSource(t, d).List(context.Background(), rcmBoard); err == nil || !strings.Contains(err.Error(), "disallows /career") {
			t.Fatalf("err = %v, want robots disallow /career", err)
		}
	})
}

func TestUnexpectedHTMLReturnsErrShape(t *testing.T) {
	t.Run("CSB detail without JSON-LD or job fields", func(t *testing.T) {
		sitemap := `<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>https://seagatecareers.com/job/Engineer/1001/</loc></url></urlset>`
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			switch u.Path {
			case "/robots.txt":
				return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}, true
			case "/sitemap.xml":
				return srctest.Reply{Status: 200, Body: []byte(sitemap)}, true
			default:
				return srctest.Reply{Status: 200, Body: []byte("<html><body><h1>Maintenance</h1><p>Please check back later.</p></body></html>")}, true
			}
		})
		_, err := newFastSource(t, d).List(context.Background(), csbBoard)
		if !errors.Is(err, ErrShape) {
			t.Fatalf("err = %v, want ErrShape", err)
		}
	})

	t.Run("RCM unexpected HTML listing", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if strings.HasSuffix(r.URL, "/robots.txt") {
				return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}, true
			}
			return srctest.Reply{Status: 200, Body: []byte("<html><body><h1>Sign in required</h1></body></html>")}, true
		})
		_, err := newFastSource(t, d).List(context.Background(), rcmBoard)
		if !errors.Is(err, ErrShape) {
			t.Fatalf("err = %v, want ErrShape", err)
		}
	})

	t.Run("RCM empty listing returns empty slice", func(t *testing.T) {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if strings.HasSuffix(r.URL, "/robots.txt") {
				return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}, true
			}
			return srctest.Reply{Status: 200, Body: []byte(`<html><body><div id="career_ns">0 jobs found</div></body></html>`)}, true
		})
		got, err := newFastSource(t, d).List(context.Background(), rcmBoard)
		if err != nil {
			t.Fatalf("List empty RCM: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("got %d postings, want 0", len(got))
		}
	})
}

type homeRedirectDoer struct {
	inner     *srctest.Doer
	matchPath string
	targetURL string
}

func (h homeRedirectDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	resp, err := h.inner.Do(ctx, req)
	if err != nil {
		return nil, err
	}
	if req.URL.Path == h.matchPath {
		u, _ := url.Parse(h.targetURL)
		cp := *req
		cp.URL = u
		resp.Request = &cp
	}
	return resp, nil
}

func TestGoneHomeRedirectAndBound(t *testing.T) {
	seagateHTML := readFixture(t, "csb_seagate.html")
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	for i := 0; i < 6; i++ {
		fmt.Fprintf(&sb, `<url><loc>https://seagatecareers.com/job/Fremont-Engineer/%d/</loc></url>`, 1000+i)
	}
	sb.WriteString(`</urlset>`)

	// Job 1000 redirects to home page "/"; others succeed.
	inner := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		u, _ := url.Parse(r.URL)
		switch u.Path {
		case "/robots.txt":
			return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}, true
		case "/sitemap.xml":
			return srctest.Reply{Status: 200, Body: []byte(sb.String())}, true
		case "/job/Fremont-Engineer/1000/":
			return srctest.Reply{Status: 200, Body: []byte("<html><body>Home</body></html>")}, true
		default:
			return srctest.Reply{Status: 200, Body: seagateHTML}, true
		}
	})
	d := homeRedirectDoer{
		inner:     inner,
		matchPath: "/job/Fremont-Engineer/1000/",
		targetURL: "https://seagatecareers.com/",
	}
	var stats Stats
	s, err := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		Report: func(_ sources.Board, st Stats) { stats = st },
		Wait:   noWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.List(context.Background(), csbBoard)
	if err != nil {
		t.Fatalf("List with 1 home redirect: %v", err)
	}
	if len(got) != 5 || stats.Gone != 1 {
		t.Fatalf("got %d postings, stats=%+v; want 5 postings, Gone=1", len(got), stats)
	}
}

func TestBoundedDetailsReuseAndDefer(t *testing.T) {
	seagateHTML := readFixture(t, "csb_seagate.html")
	total := MaxDetails + 5
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	for i := 0; i < total; i++ {
		fmt.Fprintf(&sb, `<url><loc>https://seagatecareers.com/job/Fremont-Engineer/%d/</loc></url>`, 2000+i)
	}
	sb.WriteString(`</urlset>`)

	var detailCalls atomic.Int32
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		u, _ := url.Parse(r.URL)
		switch u.Path {
		case "/robots.txt":
			return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}, true
		case "/sitemap.xml":
			return srctest.Reply{Status: 200, Body: []byte(sb.String())}, true
		default:
			detailCalls.Add(1)
			return srctest.Reply{Status: 200, Body: seagateHTML}, true
		}
	})

	// New() without Options fails over MaxDetails.
	rawSrc := &source{d: d, now: time.Now, wait: noWait}
	if _, err := rawSrc.List(context.Background(), csbBoard); !errors.Is(err, srcutil.ErrTooManyPostings) {
		t.Fatalf("unbounded List err = %v, want ErrTooManyPostings", err)
	}

	// NewWith() bounds detail calls to MaxDetails and defers the rest.
	var st Stats
	s, err := NewWith(d, Options{
		Stored: func(sources.Board) []posting.Posting { return nil },
		Report: func(_ sources.Board, got Stats) { st = got },
		Wait:   noWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.List(context.Background(), csbBoard)
	if err != nil {
		t.Fatalf("bounded List: %v", err)
	}
	if len(got) != MaxDetails || int(detailCalls.Load()) != MaxDetails || st.Deferred != 5 {
		t.Fatalf("len=%d calls=%d stats=%+v; want %d calls and Deferred=5", len(got), detailCalls.Load(), st, MaxDetails)
	}
}

func TestBoardValidation(t *testing.T) {
	if New(srctest.New(nil)).ATS() != posting.SuccessFactors {
		t.Fatalf("ATS() = %q, want sf", New(srctest.New(nil)).ATS())
	}
	bad := map[string]sources.Board{
		"empty token":        {ATS: posting.SuccessFactors, Token: "", Host: "seagatecareers.com"},
		"upper csb token":    {ATS: posting.SuccessFactors, Token: "Seagate", Host: "seagatecareers.com"},
		"dot dot rcm token":  {ATS: posting.SuccessFactors, Token: "a..b", Host: "career4.successfactors.com"},
		"no host":            {ATS: posting.SuccessFactors, Token: "seagate"},
		"port in host":       {ATS: posting.SuccessFactors, Token: "seagate", Host: "seagatecareers.com:443"},
		"ip host":            {ATS: posting.SuccessFactors, Token: "seagate", Host: "10.0.0.1"},
		"search unsupported": {ATS: posting.SuccessFactors, Token: "seagate", Host: "seagatecareers.com", Search: "go"},
		"region unsupported": {ATS: posting.SuccessFactors, Token: "seagate", Host: "seagatecareers.com", Region: "eu"},
		"url unsupported":    {ATS: posting.SuccessFactors, Token: "seagate", Host: "seagatecareers.com", URL: "https://seagatecareers.com"},
	}
	for name, b := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := New(srctest.New(nil)).List(context.Background(), b); err == nil {
				t.Errorf("List(%+v) succeeded, want error", b)
			}
		})
	}
}
