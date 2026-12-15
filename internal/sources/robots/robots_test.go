package robots

import (
	"errors"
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

	pol, err := Parse([]byte(body), "vani")
	if err != nil {
		t.Fatalf("Parse() unexpected error: %v", err)
	}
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
	pol, err := Parse(body, "vani")
	if err != nil {
		t.Fatalf("Parse() unexpected error: %v", err)
	}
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

func TestParseRejectsHTMLAndBinary(t *testing.T) {
	cases := []struct {
		name string
		body []byte
	}{
		{"doctype html", []byte("<!DOCTYPE html><html><head><title>Just a moment...</title></head><body>Checking your browser</body></html>")},
		{"bom doctype html", []byte("\xef\xbb\xbf<!doctype html>\n<html><body>Access Denied</body></html>")},
		{"leading whitespace html", []byte("  \n\t<html><body>Challenge</body></html>")},
		{"leading div tag", []byte("<div class=\"challenge\">Please enable JavaScript</div>")},
		{"leading xml tag", []byte("<?xml version=\"1.0\"?><error>blocked</error>")},
		{"leading html comment", []byte("<!-- cloudflare -->\n<html><body>Blocked</body></html>")},
		{"preamble with html markers", []byte("Access denied\n<html><body>Please verify you are human</body></html>")},
		{"preamble with script marker", []byte("notice: challenge\n<script>window.location='/'</script>")},
		{"binary nul byte only", []byte("\x00")},
		{"binary nul with html", []byte("\x00\xff\xfe:::\n<html><body>Request blocked</body></html>")},
		{"binary nul mixed with directive", []byte("User-agent: *\nDisallow: /private\x00\n")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse(tc.body, "vani"); !errors.Is(err, ErrInvalidBody) {
				t.Errorf("Parse(%q) err = %v, want ErrInvalidBody", tc.body, err)
			}
			if _, err := ParseCrawlDelay(tc.body, "vani"); !errors.Is(err, ErrInvalidBody) {
				t.Errorf("ParseCrawlDelay(%q) err = %v, want ErrInvalidBody", tc.body, err)
			}
		})
	}
}

func TestParseAcceptsValidEdgeCases(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"empty", ""},
		{"whitespace only", " \t\r\n "},
		{"bom only", "\xef\xbb\xbf"},
		{"comments only", "# robots.txt for example.com\n# no rules\n"},
		{"comment mentioning html", "# Do not crawl <html> pages\n"},
		{"unknown vendor directive", "Content-Signal: search=yes, ai-train=no, use=reference\n"},
		{"remoteok style with content-signal", "User-agent: *\nAllow: /\nCrawl-delay: 1\nContent-Signal: search=yes, ai-train=no, use=reference\n"},
		{"directive with angle bracket path", "User-agent: *\nDisallow: /<script>\n"},
		{"plain lines without colons", "User-agent *\nCrawl-delay 4\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(tc.body), "vani"); err != nil {
				t.Errorf("Parse(%q) unexpected error: %v", tc.body, err)
			}
			if _, err := ParseCrawlDelay([]byte(tc.body), "vani"); err != nil {
				t.Errorf("ParseCrawlDelay(%q) unexpected error: %v", tc.body, err)
			}
		})
	}
}
