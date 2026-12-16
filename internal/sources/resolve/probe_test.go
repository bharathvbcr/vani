package resolve

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestProbeCustomDomainJibe(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://careers.amd.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
		"https://careers.amd.com/jobs": {
			Status: 200,
			Header: http.Header{"Content-Type": {"text/html"}},
			Body:   []byte(`<html><body>Jobs at AMD</body></html>`),
		},
		"https://careers.amd.com/api/jobs?limit=1": {
			Status: 200,
			Header: http.Header{"Content-Type": {"application/json"}},
			Body:   []byte(`{"totalCount": 1200, "jobs": [{"data": {"req_id": "12345", "client_code": "amd", "title": "Engineer"}}]}`),
		},
	})
	u, _ := url.Parse("https://careers.amd.com/jobs?keywords=gpu")
	res, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Matched || res.Source != "probe:jibe" {
		t.Fatalf("got %+v", res)
	}
	if res.Board.ATS != posting.Jibe || res.Board.Token != "amd" || res.Board.Host != "careers.amd.com" || res.Board.Search != "gpu" {
		t.Errorf("board = %+v", res.Board)
	}
}

func TestProbeCustomDomainJibeRespectsRobotsDisallow(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://careers.amd.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nDisallow: /api/jobs\n")},
		"https://careers.amd.com/jobs":       {Status: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: []byte(`<html><body>Jobs</body></html>`)},
		"https://careers.amd.com/api/jobs?limit=1": {
			Status: 200,
			Header: http.Header{"Content-Type": {"application/json"}},
			Body:   []byte(`{"totalCount": 10, "jobs": [{"data": {"client_code": "amd"}}]}`),
		},
	})
	u, _ := url.Parse("https://careers.amd.com/jobs")
	res, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Matched {
		t.Fatalf("expected no match when /api/jobs disallowed, got %+v", res)
	}
	for _, asked := range d.URLs() {
		if strings.Contains(asked, "/api/jobs") {
			t.Errorf("probed disallowed path: %s", asked)
		}
	}
}

func TestProbeCustomDomainTalentBrew(t *testing.T) {
	t.Run("via observed job URLs", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://jobs.intuit.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nDisallow: /search-jobs/\n")},
		})
		u, _ := url.Parse("https://jobs.intuit.com/search-jobs")
		res, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{
			JobURLs: []string{
				"https://jobs.intuit.com/job/san-diego/staff-software-engineer/27595/102521439872",
				"https://jobs.intuit.com/job/mountain-view/ml-engineer/27595/102521439873",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Matched || res.Source != "probe:talentbrew" || res.Board.ATS != posting.TalentBrew || res.Board.Token != "jobs-intuit-com" || res.Board.Host != "jobs.intuit.com" {
			t.Fatalf("got %+v", res)
		}
		// Only robots.txt was requested (zero extra page/sitemap fetches).
		if len(d.URLs()) != 1 {
			t.Errorf("unexpected requests: %v", d.URLs())
		}
	})

	t.Run("via sitemap.xml", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://jobs.citi.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nDisallow: /search-jobs/\n")},
			"https://jobs.citi.com/sitemap.xml": {
				Status: 200,
				Header: http.Header{"Content-Type": {"application/xml"}},
				Body:   []byte(`<?xml version="1.0"?><urlset><url><loc>https://jobs.citi.com/job/new-york/software-engineer/287/999888777</loc></url></urlset>`),
			},
		})
		u, _ := url.Parse("https://jobs.citi.com/search-jobs")
		res, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Matched || res.Source != "probe:talentbrew" || res.Board.ATS != posting.TalentBrew || res.Board.Token != "jobs-citi-com" {
			t.Fatalf("got %+v", res)
		}
	})

	t.Run("respects robots disallow on sitemap", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://jobs.citi.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nDisallow: /sitemap.xml\n")},
			"https://jobs.citi.com/sitemap.xml": {
				Status: 200,
				Body:   []byte(`<?xml version="1.0"?><urlset><url><loc>https://jobs.citi.com/job/new-york/software-engineer/287/999888777</loc></url></urlset>`),
			},
		})
		u, _ := url.Parse("https://jobs.citi.com/search-jobs")
		res, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Matched {
			t.Fatalf("expected no match when /sitemap.xml disallowed, got %+v", res)
		}
		for _, asked := range d.URLs() {
			if strings.Contains(asked, "/sitemap.xml") {
				t.Errorf("fetched disallowed sitemap: %s", asked)
			}
		}
	})
}

func TestProbeCustomDomainAvature(t *testing.T) {
	t.Run("listing page with result-article markers", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://careers.twosigma.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /careers\n")},
			"https://careers.twosigma.com/careers/OpenRoles": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><body><article class="article article--result"><a href="/careers/JobDetail/ML-Engineer/12345">ML</a></article></body></html>`),
			},
		})
		u, _ := url.Parse("https://careers.twosigma.com/careers/OpenRoles")
		res, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Matched || res.Source != "probe:avature" || res.Board.ATS != posting.Avature ||
			res.Board.Token != "careers-twosigma-com" || res.Board.URL != "https://careers.twosigma.com/careers/OpenRoles" {
			t.Fatalf("got %+v", res)
		}
	})

	t.Run("detail page discovers listing path", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://careers.twosigma.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /careers\n")},
			"https://careers.twosigma.com/careers/JobDetail/ML-Engineer/12345": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><body><a href="/careers/OpenRoles">Back to roles</a><div class="article__content__view__field__label">Location</div></body></html>`),
			},
		})
		u, _ := url.Parse("https://careers.twosigma.com/careers/JobDetail/ML-Engineer/12345")
		res, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Matched || res.Board.ATS != posting.Avature || res.Board.URL != "https://careers.twosigma.com/careers/OpenRoles" {
			t.Fatalf("got %+v", res)
		}
	})
}

func TestProbeCustomDomainEightfold(t *testing.T) {
	t.Run("HTML script domain metadata", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://careers.qualcomm.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://careers.qualcomm.com/careers?query=ml": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><head><script>window.efConfig = {"domain":"qualcomm.com","api":"/api/pcsx/search"};</script></head><body></body></html>`),
			},
		})
		u, _ := url.Parse("https://careers.qualcomm.com/careers?query=ml")
		res, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Matched || res.Source != "probe:eightfold" || res.Board.ATS != posting.Eightfold ||
			res.Board.Token != "qualcomm.com" || res.Board.Host != "careers.qualcomm.com" || res.Board.Search != "ml" {
			t.Fatalf("got %+v", res)
		}
	})

	t.Run("API probe when HTML omits metadata and PCSX is disallowed", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://explore.jobs.netflix.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nDisallow: /api/pcsx/\nAllow: /api/apply/v2/\n")},
			"https://explore.jobs.netflix.com/careers":    {Status: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: []byte(`<html><body><div id="root"></div></body></html>`)},
			"https://explore.jobs.netflix.com/api/apply/v2/jobs?domain=netflix.com&num=1&query=engineer&start=0": {
				Status: 200,
				Header: http.Header{"Content-Type": {"application/json"}},
				Body:   []byte(`{"count": 42, "positions": [{"id": 1, "name": "Engineer"}]}`),
			},
		})
		u, _ := url.Parse("https://explore.jobs.netflix.com/careers")
		res, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Matched || res.Board.ATS != posting.Eightfold || res.Board.Token != "netflix.com" || res.Board.Host != "explore.jobs.netflix.com" {
			t.Fatalf("got %+v", res)
		}
		for _, asked := range d.URLs() {
			if strings.Contains(asked, "/api/pcsx/") {
				t.Errorf("probed disallowed PCSX path: %s", asked)
			}
		}
	})

	t.Run("robots disallows both PCSX and v2", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://careers.qualcomm.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nDisallow: /api/pcsx/\nDisallow: /api/apply/v2/\n")},
			"https://careers.qualcomm.com/careers": {
				Status: 200,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   []byte(`<html><head><script>window.efConfig = {"domain":"qualcomm.com"};</script></head><body></body></html>`),
			},
		})
		u, _ := url.Parse("https://careers.qualcomm.com/careers")
		res, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Matched {
			t.Fatalf("expected no match when both Eightfold APIs disallowed, got %+v", res)
		}
	})
}

func TestProbeCustomDomainFailClosedAndGuards(t *testing.T) {
	t.Run("robots unreadable fails closed", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://careers.acme.com/robots.txt": {Status: 503},
		})
		u, _ := url.Parse("https://careers.acme.com/jobs")
		_, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{})
		if !errors.Is(err, ErrRobotsUnavailable) {
			t.Fatalf("err = %v, want ErrRobotsUnavailable", err)
		}
		for _, asked := range d.URLs() {
			if !strings.HasSuffix(asked, "/robots.txt") {
				t.Errorf("made non-robots request after robots failure: %s (all=%v)", asked, d.URLs())
			}
		}
	})

	t.Run("crawl-delay over 10s fails closed", func(t *testing.T) {
		d := srctest.New(map[string]srctest.Reply{
			"https://careers.acme.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nCrawl-delay: 15\nAllow: /\n")},
		})
		u, _ := url.Parse("https://careers.acme.com/jobs")
		_, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{})
		if !errors.Is(err, ErrCrawlDelayTooLong) {
			t.Fatalf("err = %v, want ErrCrawlDelayTooLong", err)
		}
	})

	t.Run("timeout enforced", func(t *testing.T) {
		d := &blockingDoer{}
		u, _ := url.Parse("https://careers.acme.com/jobs")
		_, err := ProbeCustomDomain(context.Background(), d, u, ProbeOptions{Timeout: 20 * time.Millisecond})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
	})
}
