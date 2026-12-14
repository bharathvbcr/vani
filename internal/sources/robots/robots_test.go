package robots

import (
	"slices"
	"strings"
	"testing"
)

func TestParseSitemaps(t *testing.T) {
	body := strings.Join([]string{
		"\xef\xbb\xbfSitemap: https://acme.com/top.xml # top-level",
		"User-agent: vani",
		"Sitemap: https://acme.com/mid-group.xml",
		"User-agent: *",
		"Disallow: /private/",
		"Sitemap:   ",
		"SITEMAP: https://evil.example/other.xml",
		"Sitemap: https://acme.com/top.xml",
	}, "\r\n")

	pol := Parse([]byte(body), "vani")
	// RFC 9309 §2.2.3: Sitemap between User-agent lines does not split the group.
	if pol.Allowed("/private/x") {
		t.Fatal("Sitemap split User-agent group: /private/x was allowed")
	}
	want := []string{
		"https://acme.com/top.xml",
		"https://acme.com/mid-group.xml",
		"https://evil.example/other.xml",
		"https://acme.com/top.xml",
	}
	got := pol.Sitemaps()
	if !slices.Equal(got, want) {
		t.Fatalf("Sitemaps() = %q, want %q", got, want)
	}
	// Mutating the returned slice must not mutate the Policy.
	got[0] = "mutated"
	if pol.Sitemaps()[0] != want[0] {
		t.Fatal("Sitemaps() did not return a defensive copy")
	}
}

func TestParseDelayMaxLengthCap(t *testing.T) {
	over := strings.Repeat("0", MaxDelayText+1)
	body := []byte("User-agent: *\nCrawl-delay: " + over + "\n")
	if secs, err := ParseCrawlDelay(body, "vani"); err == nil {
		t.Fatalf("ParseCrawlDelay accepted %d-byte delay: %v", len(over), secs)
	}
	pol := Parse(body, "vani")
	if secs, err := pol.CrawlDelay(); err == nil {
		t.Fatalf("Policy.CrawlDelay accepted %d-byte delay: %v", len(over), secs)
	}
	// At the exact cap is still valid decimal seconds.
	atCap := strings.Repeat("0", MaxDelayText-1) + "5"
	if secs, err := ParseCrawlDelay([]byte("User-agent: *\nCrawl-delay: "+atCap+"\n"), "vani"); err != nil || secs != 5 {
		t.Fatalf("at-cap delay = %v, %v; want 5, nil", secs, err)
	}
}

func TestProductToken(t *testing.T) {
	for in, want := range map[string]string{
		"Vani/0.1 (+personal job-listing reader)": "vani",
		"Googlebot-News/2.0":                      "googlebot-news",
		"my_bot 1.0":                              "my_bot",
		"*":                                       "",
		"":                                        "",
	} {
		if got := ProductToken(in); got != want {
			t.Errorf("ProductToken(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestZeroPolicy(t *testing.T) {
	var p Policy
	if !p.Allowed("/anything") {
		t.Error("zero Policy disallowed /anything")
	}
	if secs, err := p.CrawlDelay(); err != nil || secs != 0 {
		t.Errorf("zero Policy CrawlDelay = %v, %v; want 0, nil", secs, err)
	}
	if got := p.Sitemaps(); got != nil {
		t.Errorf("zero Policy Sitemaps = %v, want nil", got)
	}
}
