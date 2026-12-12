package main

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/inbox"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// A batch from a job site's search (the extension on LinkedIn, or
// skills/indeed-to-vani) is not engagement with each company it lists; a
// batch from an employer's own page is.
func TestScrapedKeyCountsEmployerPagesNotJobSites(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"www.indeed.com", false},
		{"indeed.com", false},
		{"uk.indeed.com", false},
		{"www.indeed.co.uk", false},
		{"indeed.de", false},
		{"www.linkedin.com", false},
		{"www.glassdoor.co.uk", false},
		{"www.ziprecruiter.com", false},
		{"www.ziprecruiter.co.uk", false},
		{"www.monster.de", false},
		{"www.simplyhired.ca", false},
		{"www.naukrigulf.com", false},
		{"careers.acme.com", true},
		{"jobs.example.org", true},
		{"notindeed.com", true}, // a different site, not a subdomain
		{"my-dice.com", true},   // hyphenated employer host, not dice.com
		{"www.my-dice.com", true},
		{"my-indeed.co.uk", true},
		{"xn--dice.com", true}, // punycode "--" collapsed inside single label
	}
	for _, tc := range cases {
		tok := scrapeToken(tc.host)
		if !inbox.ValidToken(tok) {
			t.Errorf("scrapeToken(%q) = %q is not a valid inbox token", tc.host, tok)
		}
		k, err := posting.PageKey(tok, "https://"+tc.host+"/job/1")
		if err != nil {
			t.Fatal(err)
		}
		if got := isScrapedKey(k); got != tc.want {
			t.Errorf("%s (%s): isScrapedKey = %v, want %v", tc.host, k, got, tc.want)
		}
	}
	// Not a scrape at all.
	for _, k := range []posting.Key{"pg:acme:abc", "gh:acme:1", "pg", "pg:www-indeed-com"} {
		if isScrapedKey(k) {
			t.Errorf("isScrapedKey(%q) = true", k)
		}
	}
}

func TestScrapeTokenDotBoundaryAndPunycode(t *testing.T) {
	for host, want := range map[string]string{
		"www.indeed.co.uk":        "www--indeed--co--uk-scrape",
		"my-dice.com":             "my-dice--com-scrape",
		"my--dice.com":            "my-dice--com-scrape",
		"xn--bcher-kva.dice.com":  "xn-bcher-kva--dice--com-scrape",
		"xn--dice.com":            "xn-dice--com-scrape",
		"WWW.My-Dice.COM.":        "www--my-dice--com-scrape",
		"":                        "page-scrape",
	} {
		got := scrapeToken(host)
		if got != want {
			t.Errorf("scrapeToken(%q) = %q, want %q", host, got, want)
		}
		if !inbox.ValidToken(got) {
			t.Errorf("scrapeToken(%q) = %q fails inbox.ValidToken", host, got)
		}
	}
}

func TestSourceLineNamesJobBoards(t *testing.T) {
	if got := sourceLine("dc:dice:46f0d513-ff59-4049-b4ab-9b45d8002fbe"); got != "Source: Dice. "+posting.SourceOf("dc:dice:x").Note {
		t.Fatalf("dice: %q", got)
	}
	if got := sourceLine("hm:himalayas:a:b"); got != "Source: Himalayas" {
		t.Fatalf("himalayas: %q", got)
	}
	if got := sourceLine("pg:www-linkedin-com-scrape:abc"); got != "Source: LinkedIn" {
		t.Fatalf("linkedin scrape: %q", got)
	}
	if got := sourceLine("pg:www-glassdoor-co-in-scrape:abc"); got != "Source: Glassdoor" {
		t.Fatalf("glassdoor scrape: %q", got)
	}
	if got := sourceLine("pg:www--indeed--co--uk-scrape:abc"); got != "Source: Indeed" {
		t.Fatalf("indeed uk scrape: %q", got)
	}
	if got := sourceLine("pg:my-dice--com-scrape:abc"); got != "" {
		t.Fatalf("hyphenated employer scrape: %q", got)
	}
	if got := sourceLine("pg:careers-acme-com-scrape:abc"); got != "" {
		t.Fatalf("careers scrape: %q", got)
	}
	if got := sourceLine("gh:acme:1"); got != "" {
		t.Fatalf("employer board: %q", got)
	}
}

func TestAggregatorReasonPointsAtTheWayIn(t *testing.T) {
	for host, want := range map[string]string{
		"www.dice.com":           "--ats dc",
		"www.ziprecruiter.com":   "--ats zr",
		"www.ziprecruiter.co.uk": "--ats zr",
		"www.indeed.com":         "skills/indeed-to-vani",
		"uk.indeed.com":          "skills/indeed-to-vani",
		"www.indeed.co.uk":       "skills/indeed-to-vani",
		"indeed.de":              "skills/indeed-to-vani",
		"www.linkedin.com":       "needs a signed-in browser",
		"www.monster.co.uk":      "needs a signed-in browser",
		"www.naukrigulf.com":     "needs a signed-in browser",
		"notdice.com":            "needs a signed-in browser",
		"my-dice.com":            "needs a signed-in browser",
	} {
		if got := aggregatorReason(host); !strings.Contains(got, want) {
			t.Errorf("%s: %q, want it to contain %q", host, got, want)
		}
	}
}
