package config

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
)

func TestValidBoardPageSitemapAndPreset(t *testing.T) {
	base := sources.Board{
		ATS:         posting.Page,
		Token:       "servicenow",
		Company:     "ServiceNow",
		URL:         "https://careers.servicenow.com/jobs/",
		LinkPattern: `^https://careers\.servicenow\.com/jobs/[a-z0-9-]+$`,
	}

	t.Run("valid sitemap_url and presets", func(t *testing.T) {
		for _, preset := range append([]string{""}, page.PresetNames...) {
			b := base
			b.SitemapURL = "https://careers.servicenow.com/sitemap.xml"
			b.Preset = preset
			if err := ValidBoard(b); err != nil {
				t.Errorf("preset=%q: ValidBoard failed: %v", preset, err)
			}
		}
		// Explicit :443 matches default HTTPS port.
		b := base
		b.SitemapURL = "https://careers.servicenow.com:443/sitemap.xml"
		if err := ValidBoard(b); err != nil {
			t.Errorf("explicit :443 sitemap_url failed: %v", err)
		}
	})

	t.Run("invalid sitemap_url rejected", func(t *testing.T) {
		badURLs := []string{
			"http://careers.servicenow.com/sitemap.xml",
			"https://other.servicenow.com/sitemap.xml",
			"https://careers.servicenow.com:8443/sitemap.xml",
			"https://u:p@careers.servicenow.com/sitemap.xml",
			"https://careers.servicenow.com/sitemap.xml?x=1\n",
			"https://careers.servicenow.com/" + strings.Repeat("a", sources.MaxSitemapURLLen),
		}
		for _, u := range badURLs {
			b := base
			b.SitemapURL = u
			if err := ValidBoard(b); err == nil {
				t.Errorf("sitemap_url %q accepted, want error", u)
			}
		}
	})

	t.Run("invalid preset rejected", func(t *testing.T) {
		b := base
		b.Preset = "comeet"
		if err := ValidBoard(b); err == nil {
			t.Fatal("unknown preset accepted")
		}
	})

	t.Run("non-pg board rejects sitemap_url and preset", func(t *testing.T) {
		gh := sources.Board{ATS: posting.Greenhouse, Token: "stripe", Company: "Stripe", SitemapURL: "https://stripe.com/sitemap.xml"}
		if err := ValidBoard(gh); err == nil {
			t.Fatal("greenhouse board accepted sitemap_url")
		}
		gh = sources.Board{ATS: posting.Greenhouse, Token: "stripe", Company: "Stripe", Preset: page.PresetSuccessFactors}
		if err := ValidBoard(gh); err == nil {
			t.Fatal("greenhouse board accepted preset")
		}
	})
}
