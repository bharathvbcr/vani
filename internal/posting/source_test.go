package posting

import (
	"reflect"
	"strings"
	"testing"
)

func TestSourceOf(t *testing.T) {
	cases := map[Key]string{
		"hm:himalayas:acme:engineer":                   "Himalayas",
		"ro:remoteok:1":                                "Remote OK",
		"zr:ziprecruiter:30182699":                     "ZipRecruiter",
		"dc:dice:46f0d513-ff59-4049-b4ab-9b45d8002fbe": "Dice",
		"ad:us:5012345678":                             "Adzuna",
		// All 17 scraped aggregator domains and representative subdomains.
		"pg:linkedin-com-scrape:abc":         "LinkedIn",
		"pg:www-linkedin-com-scrape:abc":     "LinkedIn",
		"pg:in-linkedin-com-scrape:abc":      "LinkedIn",
		"pg:indeed-com-scrape:abc":           "Indeed",
		"pg:www-indeed-com-scrape:abc":       "Indeed",
		"pg:uk-indeed-com-scrape:abc":        "Indeed",
		"pg:glassdoor-com-scrape:abc":        "Glassdoor",
		"pg:www-glassdoor-com-scrape:abc":    "Glassdoor",
		"pg:glassdoor-co-in-scrape:abc":      "Glassdoor",
		"pg:www-glassdoor-co-in-scrape:abc":  "Glassdoor",
		"pg:glassdoor-co-uk-scrape:abc":      "Glassdoor",
		"pg:www-glassdoor-co-uk-scrape:abc":  "Glassdoor",
		"pg:glassdoor-ca-scrape:abc":         "Glassdoor",
		"pg:www-glassdoor-ca-scrape:abc":     "Glassdoor",
		"pg:glassdoor-com-au-scrape:abc":     "Glassdoor",
		"pg:www-glassdoor-com-au-scrape:abc": "Glassdoor",
		"pg:glassdoor-sg-scrape:abc":         "Glassdoor",
		"pg:www-glassdoor-sg-scrape:abc":     "Glassdoor",
		"pg:glassdoor-de-scrape:abc":         "Glassdoor",
		"pg:www-glassdoor-de-scrape:abc":     "Glassdoor",
		"pg:glassdoor-fr-scrape:abc":         "Glassdoor",
		"pg:www-glassdoor-fr-scrape:abc":     "Glassdoor",
		"pg:glassdoor-ie-scrape:abc":         "Glassdoor",
		"pg:www-glassdoor-ie-scrape:abc":     "Glassdoor",
		"pg:ziprecruiter-com-scrape:abc":     "ZipRecruiter",
		"pg:www-ziprecruiter-com-scrape:abc": "ZipRecruiter",
		"pg:wellfound-com-scrape:abc":        "Wellfound",
		"pg:www-wellfound-com-scrape:abc":    "Wellfound",
		"pg:dice-com-scrape:abc":             "Dice",
		"pg:www-dice-com-scrape:abc":         "Dice",
		"pg:monster-com-scrape:abc":          "Monster",
		"pg:www-monster-com-scrape:abc":      "Monster",
		"pg:simplyhired-com-scrape:abc":      "SimplyHired",
		"pg:www-simplyhired-com-scrape:abc":  "SimplyHired",
		"pg:naukri-com-scrape:abc":           "Naukri",
		"pg:www-naukri-com-scrape:abc":       "Naukri",
		// Non-aggregator scrapes and employer boards stay empty.
		"pg:notindeed-com-scrape:abc":    "",
		"pg:notnaukri-com-scrape:abc":    "",
		"pg:naukrigulf-com-scrape:abc":   "",
		"pg:myglassdoor-com-scrape:abc":  "",
		"pg:careers-acme-com-scrape:abc": "",
		"pg:acme:abc":                    "",
		"gh:acme:1":                      "",
		"":                               "",
		"zz:x:1":                         "",
	}
	for k, want := range cases {
		if got := SourceOf(k).Name; got != want {
			t.Errorf("SourceOf(%q).Name = %q, want %q", k, got, want)
		}
	}
	if SourceOf("dc:dice:x").Note == "" || SourceOf("ad:us:1").Note == "" || SourceOf("hm:himalayas:a:b").Note != "" {
		t.Fatal("notes are not where the terms ask for them")
	}
	// Browser-scraped Dice/LinkedIn/Glassdoor rows carry no API-terms note.
	for _, k := range []Key{"pg:www-dice-com-scrape:1", "pg:www-linkedin-com-scrape:1", "pg:www-glassdoor-com-scrape:1"} {
		if note := SourceOf(k).Note; note != "" {
			t.Errorf("SourceOf(%q).Note = %q, want empty", k, note)
		}
	}
}

func TestAggregatorRegistryHelpers(t *testing.T) {
	if len(aggregatorHosts) != 17 {
		t.Fatalf("aggregatorHosts has %d entries, want 17", len(aggregatorHosts))
	}
	for _, a := range aggregatorHosts {
		for _, host := range []string{a.domain, "www." + a.domain, "jobs." + a.domain, "WWW." + a.domain} {
			if !IsAggregatorHost(host) {
				t.Errorf("IsAggregatorHost(%q) = false, want true", host)
			}
		}
		for _, slug := range []string{a.slug, "www-" + a.slug, "jobs-" + a.slug} {
			if !IsAggregatorScrapeSlug(slug) {
				t.Errorf("IsAggregatorScrapeSlug(%q) = false, want true", slug)
			}
		}
	}
	for _, host := range []string{"", "notindeed.com", "naukri.com.evil.io", "naukrigulf.com", "myglassdoor.com", "careers.acme.com"} {
		if IsAggregatorHost(host) {
			t.Errorf("IsAggregatorHost(%q) = true, want false", host)
		}
	}
	for _, slug := range []string{"", "notindeed-com", "naukrigulf-com", "myglassdoor-com", "careers-acme-com"} {
		if IsAggregatorScrapeSlug(slug) {
			t.Errorf("IsAggregatorScrapeSlug(%q) = true, want false", slug)
		}
	}
	for k, want := range map[Key]bool{
		"pg:www-linkedin-com-scrape:1": true,
		"pg:careers-acme-com-scrape:1": true,
		"pg:acme:1":                    false,
		"gh:acme:1":                    false,
		"pg:www-linkedin-com-scrape":   false,
		"":                             false,
	} {
		if got := IsScrapeKey(k); got != want {
			t.Errorf("IsScrapeKey(%q) = %v, want %v", k, got, want)
		}
	}
}

func TestSourceOfAllAggregators(t *testing.T) {
	want := map[string]string{
		"linkedin.com":     "LinkedIn",
		"indeed.com":       "Indeed",
		"glassdoor.com":    "Glassdoor",
		"ziprecruiter.com": "ZipRecruiter",
		"wellfound.com":    "Wellfound",
		"dice.com":         "Dice",
		"monster.com":      "Monster",
		"simplyhired.com":  "SimplyHired",
		"naukri.com":       "Naukri",
		"glassdoor.co.in":  "Glassdoor",
		"glassdoor.co.uk":  "Glassdoor",
		"glassdoor.ca":     "Glassdoor",
		"glassdoor.com.au": "Glassdoor",
		"glassdoor.sg":     "Glassdoor",
		"glassdoor.de":     "Glassdoor",
		"glassdoor.fr":     "Glassdoor",
		"glassdoor.ie":     "Glassdoor",
	}
	if len(want) != 17 || len(aggregatorHosts) != 17 {
		t.Fatalf("expected 17 aggregators, got table=%d want=%d", len(aggregatorHosts), len(want))
	}
	for domain, name := range want {
		if !IsAggregatorHost(domain) || !IsAggregatorHost("www."+domain) || !IsAggregatorHost("WWW."+domain+".") {
			t.Errorf("IsAggregatorHost(%q) failed", domain)
		}
		slug := strings.ReplaceAll(domain, ".", "-")
		for _, token := range []string{slug + "-scrape", "www-" + slug + "-scrape"} {
			k := Key("pg:" + token + ":1")
			if got := SourceOf(k); got.Name != name || got.Note != "" {
				t.Errorf("SourceOf(%q) = %+v, want Name=%q Note=%q", k, got, name, "")
			}
		}
	}
	for _, host := range []string{"", "notlinkedin.com", "linkedin.com.evil.io", "naukrigulf.com", "myglassdoor.com", "boards.greenhouse.io"} {
		if IsAggregatorHost(host) {
			t.Errorf("IsAggregatorHost(%q) = true, want false", host)
		}
	}
	for _, slug := range []string{"", "notlinkedin-com", "careers-acme-com", "linkedin-com-evil-io"} {
		if got := aggregatorScrapeSource(slug).Name; got != "" {
			t.Errorf("aggregatorScrapeSource(%q).Name = %q, want empty", slug, got)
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

func TestSourceOfPostingExactHostAttribution(t *testing.T) {
	// Employer domains ending in -dice.com or -monster.com stay employer tier
	// when explicit SourceHost is set, even if a legacy hyphenated key slug
	// ends in -dice-com or -monster-com.
	for _, tc := range []struct {
		name       string
		p          Posting
		wantSource string
		wantOrigin OriginTier
	}{
		{
			name:       "explicit employer host ending in -dice.com",
			p:          Posting{Key: "pg:acme-dice-com-scrape:abc", URL: "https://acme-dice.com/jobs/1", SourceHost: "acme-dice.com"},
			wantSource: "",
			wantOrigin: OriginEmployer,
		},
		{
			name:       "explicit employer host ending in -monster.com",
			p:          Posting{Key: "pg:careers-red-monster-com-scrape:abc", URL: "https://careers.red-monster.com/jobs/1", SourceHost: "careers.red-monster.com"},
			wantSource: "",
			wantOrigin: OriginEmployer,
		},
		{
			name:       "explicit aggregator host www.dice.com",
			p:          Posting{Key: "pg:www-dice-com-scrape:abc", URL: "https://www.dice.com/job-detail/1", SourceHost: "www.dice.com"},
			wantSource: "Dice",
			wantOrigin: OriginJobBoard,
		},
		{
			name:       "explicit aggregator host jobs.monster.com",
			p:          Posting{Key: "pg:jobs-monster-com-scrape:abc", URL: "https://jobs.monster.com/job/1", SourceHost: "jobs.monster.com"},
			wantSource: "Monster",
			wantOrigin: OriginJobBoard,
		},
		{
			name:       "legacy record without SourceHost whose URL is employer -dice.com",
			p:          Posting{Key: "pg:acme-dice-com-scrape:abc", URL: "https://acme-dice.com/jobs/1"},
			wantSource: "",
			wantOrigin: OriginEmployer,
		},
		{
			name:       "legacy record without SourceHost whose URL is employer -monster.com",
			p:          Posting{Key: "pg:red-monster-com-scrape:abc", URL: "https://red-monster.com/jobs/1"},
			wantSource: "",
			wantOrigin: OriginEmployer,
		},
		{
			name:       "legacy aggregator scrape key without SourceHost or URL",
			p:          Posting{Key: "pg:www-indeed-com-scrape:abc"},
			wantSource: "Indeed",
			wantOrigin: OriginJobBoard,
		},
		{
			name:       "legacy aggregator scrape key with aggregator URL",
			p:          Posting{Key: "pg:www-linkedin-com-scrape:abc", URL: "https://www.linkedin.com/jobs/view/123"},
			wantSource: "LinkedIn",
			wantOrigin: OriginJobBoard,
		},
		{
			name:       "non-scrape ATS job board",
			p:          Posting{Key: "hm:himalayas:acme:eng"},
			wantSource: "Himalayas",
			wantOrigin: OriginJobBoard,
		},
		{
			name:       "non-scrape employer ATS",
			p:          Posting{Key: "gh:acme:123"},
			wantSource: "",
			wantOrigin: OriginEmployer,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SourceOfPosting(tc.p).Name; got != tc.wantSource {
				t.Errorf("SourceOfPosting(%+v).Name = %q, want %q", tc.p, got, tc.wantSource)
			}
			if got := OriginOfPosting(tc.p); got != tc.wantOrigin {
				t.Errorf("OriginOfPosting(%+v) = %d, want %d", tc.p, got, tc.wantOrigin)
			}
		})
	}
	for _, host := range []string{"acme-dice.com", "red-monster.com", "my-indeed.com", "sub.acme-dice.com"} {
		if IsAggregatorHost(host) || AggregatorSourceForHost(host).Name != "" {
			t.Errorf("host %q misclassified as aggregator", host)
		}
	}
}
