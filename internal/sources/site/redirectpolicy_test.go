package site

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func disallowPrivate(t *testing.T) robotsPolicy {
	t.Helper()
	p, _, err := parseRobots([]byte("User-agent: *\nDisallow: /private/\n"), "acme.example")
	if err != nil {
		t.Fatal(err)
	}
	p.fetched = true
	return p
}

// A same-host redirect to a path robots.txt disallows is not fetched: the
// policy is checked on every hop, not only on the URL the reader asked for.
func TestRedirectToDisallowedPathIsNotFetched(t *testing.T) {
	t.Parallel()
	policy := disallowPrivate(t)

	t.Run("sitemap", func(t *testing.T) {
		t.Parallel()
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/sitemap.xml":      {Status: http.StatusFound, Header: http.Header{"Location": {"/private/jobs.xml"}}},
			"https://acme.example/private/jobs.xml": xmlReply(`<urlset><url><loc>https://acme.example/jobs/1</loc></url></urlset>`),
		})
		var disallowed []string
		res, err := readSitemaps(context.Background(), d, nil, "acme.example", time.Second, 4, policy, func(p string) { disallowed = append(disallowed, p) })
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(d.URLs(), "https://acme.example/private/jobs.xml") {
			t.Fatalf("requested %v, want the disallowed redirect target unfetched", d.URLs())
		}
		if len(res.urls) != 0 || !slices.Contains(disallowed, "/private/jobs.xml") {
			t.Fatalf("urls=%d disallowed=%v, want none read and /private/jobs.xml recorded", len(res.urls), disallowed)
		}
	})

	t.Run("homepage and career page", func(t *testing.T) {
		t.Parallel()
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/":             {Status: http.StatusFound, Header: http.Header{"Location": {"/private/home"}}},
			"https://acme.example/private/home": htmlReply(`<a href="https://acme.example/jobs">Jobs</a>`),
		})
		var disallowed []string
		res, err := scanSitePages(context.Background(), d, nil, "acme.example", time.Second, 2, policy, nil, func(p string) { disallowed = append(disallowed, p) })
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(d.URLs(), "https://acme.example/private/home") {
			t.Fatalf("requested %v, want the disallowed redirect target unfetched", d.URLs())
		}
		if res.pagesRead != 0 || !slices.Contains(disallowed, "/private/home") {
			t.Fatalf("pagesRead=%d disallowed=%v", res.pagesRead, disallowed)
		}
	})

	t.Run("allowed redirect target is still followed", func(t *testing.T) {
		t.Parallel()
		d := srctest.New(map[string]srctest.Reply{
			"https://acme.example/sitemap.xml":     {Status: http.StatusFound, Header: http.Header{"Location": {"/public/jobs.xml"}}},
			"https://acme.example/public/jobs.xml": xmlReply(`<urlset><url><loc>https://acme.example/jobs/1</loc></url></urlset>`),
		})
		res, err := readSitemaps(context.Background(), d, nil, "acme.example", time.Second, 4, policy, func(string) {})
		if err != nil || len(res.urls) != 1 {
			t.Fatalf("urls=%d err=%v notes=%v", len(res.urls), err, res.notes)
		}
	})
}

// Relative links on a redirected page resolve against the page that answered,
// not the URL that was asked for.
func TestRedirectedPageLinksResolveAgainstFinalURL(t *testing.T) {
	t.Parallel()
	d := srctest.New(map[string]srctest.Reply{
		"https://acme.example/":                {Status: http.StatusFound, Header: http.Header{"Location": {"/company/"}}},
		"https://acme.example/company/":        htmlReply(`<a href="careers">Careers</a><a href="openings">Open roles</a>`),
		"https://acme.example/company/careers": htmlReply(`<p>none</p>`),
	})
	res, err := scanSitePages(context.Background(), d, nil, "acme.example", time.Second, 1, robotsPolicy{}, nil, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	var raws []string
	for _, u := range res.urls {
		raws = append(raws, u.raw)
	}
	if !slices.Contains(raws, "https://acme.example/company/careers") || slices.Contains(raws, "https://acme.example/careers") {
		t.Fatalf("discovered %v, want links resolved under /company/", raws)
	}
	if !slices.Contains(d.URLs(), "https://acme.example/company/careers") {
		t.Fatalf("requested %v, want /company/careers followed", d.URLs())
	}
}

// A robots.txt read that is redirected keeps the host's throttle probe for the
// board's own request on every hop, the terminal one included.
func TestRedirectedRobotsKeepsHostProbe(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	th := srcutil.NewHostThrottle(map[string]srcutil.HostCooldown{
		"acme.example": {Runs: 2, Last: at.Add(-24 * time.Hour)},
	}, func() time.Time { return at })
	ctx := srcutil.WithHostThrottle(context.Background(), th)
	d := srctest.New(map[string]srctest.Reply{
		"https://acme.example/robots.txt":        {Status: http.StatusMovedPermanently, Header: http.Header{"Location": {"/static/robots.txt"}}},
		"https://acme.example/static/robots.txt": {Status: http.StatusOK, Header: http.Header{"Content-Type": {"text/plain"}}, Body: []byte("User-agent: *\nAllow: /\n")},
	})
	if _, _, err := fetchRobots(ctx, d, "acme.example", time.Second); err != nil {
		t.Fatal(err)
	}
	if c := th.Cooldowns()["acme.example"]; c.Runs != 2 {
		t.Fatalf("cooldowns after a redirected robots.txt = %+v, want Runs=2 kept", th.Cooldowns())
	}
}

// A redirect hop's body does not count against the document limit.
func TestRedirectBodyNotChargedToDocumentLimit(t *testing.T) {
	t.Parallel()
	d := srctest.New(map[string]srctest.Reply{
		"https://acme.example/sitemap.xml": {
			Status: http.StatusFound,
			Header: http.Header{"Location": {"/jobs.xml"}},
			Body:   []byte(strings.Repeat("x", MaxSitemapBytes+1)),
		},
		"https://acme.example/jobs.xml": xmlReply(`<urlset><url><loc>https://acme.example/jobs/1</loc></url></urlset>`),
	})
	res, err := readSitemaps(context.Background(), d, nil, "acme.example", time.Second, 4, robotsPolicy{}, func(string) {})
	if err != nil || len(res.urls) != 1 {
		t.Fatalf("urls=%d err=%v notes=%v", len(res.urls), err, res.notes)
	}
}
