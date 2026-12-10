package posting

import (
	"reflect"
	"testing"
)

func TestSourceOf(t *testing.T) {
	cases := map[Key]string{
		"hm:himalayas:acme:engineer":                   "Himalayas",
		"ro:remoteok:1":                                "Remote OK",
		"zr:ziprecruiter:30182699":                     "ZipRecruiter",
		"dc:dice:46f0d513-ff59-4049-b4ab-9b45d8002fbe": "Dice",
		"ad:us:5012345678":                             "Adzuna",
		// All 17 aggregator domains (apex and subdomains).
		"pg:linkedin-com-scrape:abc":              "LinkedIn",
		"pg:www-linkedin-com-scrape:abc":          "LinkedIn",
		"pg:in-linkedin-com-scrape:abc":           "LinkedIn",
		"pg:indeed-com-scrape:abc":                "Indeed",
		"pg:www-indeed-com-scrape:abc":            "Indeed",
		"pg:uk-indeed-com-scrape:abc":             "Indeed",
		"pg:glassdoor-com-scrape:abc":             "Glassdoor",
		"pg:www-glassdoor-com-scrape:abc":         "Glassdoor",
		"pg:ziprecruiter-com-scrape:abc":          "ZipRecruiter",
		"pg:www-ziprecruiter-com-scrape:abc":      "ZipRecruiter",
		"pg:wellfound-com-scrape:abc":             "Wellfound",
		"pg:www-wellfound-com-scrape:abc":         "Wellfound",
		"pg:dice-com-scrape:abc":                  "Dice",
		"pg:www-dice-com-scrape:abc":              "Dice",
		"pg:monster-com-scrape:abc":               "Monster",
		"pg:www-monster-com-scrape:abc":           "Monster",
		"pg:simplyhired-com-scrape:abc":           "SimplyHired",
		"pg:www-simplyhired-com-scrape:abc":       "SimplyHired",
		"pg:naukri-com-scrape:abc":                "Naukri",
		"pg:www-naukri-com-scrape:abc":            "Naukri",
		"pg:glassdoor-co-in-scrape:abc":           "Glassdoor",
		"pg:www-glassdoor-co-in-scrape:abc":       "Glassdoor",
		"pg:glassdoor-co-uk-scrape:abc":           "Glassdoor",
		"pg:www-glassdoor-co-uk-scrape:abc":       "Glassdoor",
		"pg:glassdoor-ca-scrape:abc":              "Glassdoor",
		"pg:www-glassdoor-ca-scrape:abc":          "Glassdoor",
		"pg:glassdoor-com-au-scrape:abc":          "Glassdoor",
		"pg:www-glassdoor-com-au-scrape:abc":      "Glassdoor",
		"pg:glassdoor-sg-scrape:abc":              "Glassdoor",
		"pg:www-glassdoor-sg-scrape:abc":          "Glassdoor",
		"pg:glassdoor-de-scrape:abc":              "Glassdoor",
		"pg:www-glassdoor-de-scrape:abc":          "Glassdoor",
		"pg:glassdoor-fr-scrape:abc":              "Glassdoor",
		"pg:www-glassdoor-fr-scrape:abc":          "Glassdoor",
		"pg:glassdoor-ie-scrape:abc":              "Glassdoor",
		"pg:www-glassdoor-ie-scrape:abc":          "Glassdoor",
		// Non-matching lookalike slugs, missing suffix, company scrapes, employer ATS.
		"pg:notindeed-com-scrape:abc":             "",
		"pg:notlinkedin-com-scrape:abc":           "",
		"pg:myglassdoor-com-scrape:abc":           "",
		"pg:naukrigulf-com-scrape:abc":            "",
		"pg:linkedin-com-evil-io-scrape:abc":      "",
		"pg:-linkedin-com-scrape:abc":             "",
		"pg:-scrape:abc":                          "",
		"pg:www-linkedin-com:abc":                 "",
		"pg:careers-acme-com-scrape:abc":          "",
		"pg:jobs-example-org-scrape:abc":          "",
		"pg:acme:abc":                             "",
		"gh:acme:1":                               "",
		"":                                        "",
		"zz:x:1":                                  "",
	}
	for k, want := range cases {
		if got := SourceOf(k).Name; got != want {
			t.Errorf("SourceOf(%q).Name = %q, want %q", k, got, want)
		}
	}
	if SourceOf("dc:dice:x").Note == "" || SourceOf("ad:us:1").Note == "" || SourceOf("hm:himalayas:a:b").Note != "" {
		t.Fatal("notes are not where the terms ask for them")
	}
	if SourceOf("pg:www-dice-com-scrape:abc").Note != "" {
		t.Fatal("scraped Dice page should not carry Dice AI-server note")
	}
}

func TestIsAggregatorHostAndSlug(t *testing.T) {
	if len(aggregators) != 17 {
		t.Fatalf("aggregators count = %d, want 17", len(aggregators))
	}
	for _, a := range aggregators {
		if !IsAggregatorHost(a.domain) {
			t.Errorf("IsAggregatorHost(%q) = false", a.domain)
		}
		if !IsAggregatorHost("www." + a.domain) {
			t.Errorf("IsAggregatorHost(www.%s) = false", a.domain)
		}
		if !IsAggregatorHost("SUB." + a.domain + ".") {
			t.Errorf("IsAggregatorHost(SUB.%s.) = false", a.domain)
		}
		if !IsAggregatorSlug(a.slug) {
			t.Errorf("IsAggregatorSlug(%q) = false", a.slug)
		}
		if !IsAggregatorSlug("www-" + a.slug) {
			t.Errorf("IsAggregatorSlug(www-%s) = false", a.slug)
		}
	}
	for _, host := range []string{"", " ", ".linkedin.com", "notlinkedin.com", "linkedin.com.evil.io", "naukrigulf.com", "myglassdoor.com", "careers.acme.com", "boards.greenhouse.io"} {
		if IsAggregatorHost(host) {
			t.Errorf("IsAggregatorHost(%q) = true", host)
		}
	}
	for _, slug := range []string{"", " ", "-linkedin-com", "notlinkedin-com", "linkedin-com-evil-io", "naukrigulf-com", "myglassdoor-com", "careers-acme-com"} {
		if IsAggregatorSlug(slug) {
			t.Errorf("IsAggregatorSlug(%q) = true", slug)
		}
	}
}

func TestSourceNotesAreDistinctAndOrdered(t *testing.T) {
	keys := []Key{"ad:us:1", "gh:acme:1", "dc:dice:a", "ad:gb:2", "dc:dice:b"}
	got := SourceNotes(keys)
	want := []string{SourceOf("dc:dice:a").Note, SourceOf("ad:us:1").Note}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("notes = %q", got)
	}
	if SourceNotes(nil) != nil || SourceNotes([]Key{"gh:a:1"}) != nil {
		t.Fatal("notes for no job-board rows")
	}
}
