package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestSuccessFactorsAndSitemapBoards(t *testing.T) {
	sf := sources.Board{
		ATS:     posting.SuccessFactors,
		Token:   "seagate",
		Company: "Seagate",
		Host:    "seagatecareers.com",
	}
	sm := sources.Board{
		ATS:         posting.Sitemap,
		Token:       "acme",
		Company:     "Acme",
		Host:        "careers.acme.com",
		URL:         "https://careers.acme.com/sitemaps/jobs.xml",
		LinkPattern: `/jobs/\d+$`,
		Extract: &sources.PageExtract{
			Title:       "h1.job-title",
			Description: ".job-description",
			Location:    "Location",
		},
	}
	smDefault := sources.Board{
		ATS:         posting.Sitemap,
		Token:       "globex",
		Company:     "Globex",
		Host:        "jobs.globex.com",
		LinkPattern: `/careers/`,
	}

	for _, b := range []sources.Board{sf, sm, smDefault} {
		if err := ValidBoard(b); err != nil {
			t.Fatalf("ValidBoard(%s/%s): %v", b.ATS, b.Token, err)
		}
	}

	c := valid()
	c.Watchlist = append(c.Watchlist, sf, sm, smDefault)
	c.AllowedHosts = append(c.AllowedHosts, "seagatecareers.com", "careers.acme.com", "jobs.globex.com")
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate with sf and sm boards: %v", err)
	}
	req := c.RequiredHosts()
	for _, h := range []string{"seagatecareers.com", "careers.acme.com", "jobs.globex.com"} {
		if !slices.Contains(req, h) {
			t.Errorf("RequiredHosts missing %s: %v", h, req)
		}
	}

	modSF := func(fn func(*sources.Board)) sources.Board { b := sf; fn(&b); return b }
	modSM := func(fn func(*sources.Board)) sources.Board { b := sm; fn(&b); return b }
	for name, tc := range map[string]struct {
		b    sources.Board
		want string
	}{
		"sf missing host":         {modSF(func(b *sources.Board) { b.Host = "" }), "needs host"},
		"sf ip host":              {modSF(func(b *sources.Board) { b.Host = "10.0.0.1" }), "needs host"},
		"sf uppercase token":      {modSF(func(b *sources.Board) { b.Token = "Seagate" }), "lower-case slug"},
		"sf url rejected":         {modSF(func(b *sources.Board) { b.URL = "https://seagatecareers.com/sitemap.xml" }), "url applies"},
		"sf link_pattern":         {modSF(func(b *sources.Board) { b.LinkPattern = `/job/` }), "link_pattern"},
		"sf extract rejected":     {modSF(func(b *sources.Board) { b.Extract = &sources.PageExtract{Title: "h1"} }), "extract to pg and sm"},
		"sf search rejected":      {modSF(func(b *sources.Board) { b.Search = "firmware" }), "search applies"},
		"sm missing host":         {modSM(func(b *sources.Board) { b.Host = "" }), "needs host"},
		"sm uppercase token":      {modSM(func(b *sources.Board) { b.Token = "Acme" }), "lower-case slug"},
		"sm missing link_pattern": {modSM(func(b *sources.Board) { b.LinkPattern = "" }), "needs a link_pattern"},
		"sm bad link_pattern":     {modSM(func(b *sources.Board) { b.LinkPattern = "(" }), "link_pattern"},
		"sm http sitemap url":     {modSM(func(b *sources.Board) { b.URL = "http://careers.acme.com/sitemap.xml" }), "https"},
		"sm cross-host url":       {modSM(func(b *sources.Board) { b.URL = "https://evil.example/sitemap.xml" }), "host"},
		"sm next_pattern":         {modSM(func(b *sources.Board) { b.NextPattern = `page=\d+` }), "pg boards only"},
		"sm scroll_steps":         {modSM(func(b *sources.Board) { b.ScrollSteps = 2 }), "pg boards only"},
		"sm wait_selector":        {modSM(func(b *sources.Board) { b.WaitSelector = ".job" }), "pg boards only"},
		"sm empty extract":        {modSM(func(b *sources.Board) { b.Extract = &sources.PageExtract{} }), "at least one selector"},
		"sm search rejected":      {modSM(func(b *sources.Board) { b.Search = "go" }), "search applies"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidBoard(tc.b); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidBoard = %v, want substring %q", err, tc.want)
			}
		})
	}
}
