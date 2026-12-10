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
		"pg:www-indeed-com-scrape:abc":                 "Indeed",
		"pg:uk-indeed-com-scrape:abc":                  "Indeed",
		"pg:indeed-com-scrape:abc":                     "Indeed",
		"pg:www-linkedin-com-scrape:1":                 "LinkedIn",
		"pg:linkedin-com-scrape:1":                     "LinkedIn",
		"pg:www-glassdoor-com-scrape:1":                "Glassdoor",
		"pg:glassdoor-com-scrape:1":                    "Glassdoor",
		"pg:www-glassdoor-co-in-scrape:1":              "Glassdoor",
		"pg:www-glassdoor-co-uk-scrape:1":              "Glassdoor",
		"pg:www-glassdoor-ca-scrape:1":                 "Glassdoor",
		"pg:www-glassdoor-com-au-scrape:1":             "Glassdoor",
		"pg:www-glassdoor-sg-scrape:1":                 "Glassdoor",
		"pg:www-glassdoor-de-scrape:1":                 "Glassdoor",
		"pg:www-glassdoor-fr-scrape:1":                 "Glassdoor",
		"pg:www-glassdoor-ie-scrape:1":                 "Glassdoor",
		"pg:www-ziprecruiter-com-scrape:1":             "ZipRecruiter",
		"pg:wellfound-com-scrape:1":                    "Wellfound",
		"pg:www-dice-com-scrape:1":                     "Dice",
		"pg:www-monster-com-scrape:1":                  "Monster",
		"pg:www-simplyhired-com-scrape:1":              "SimplyHired",
		"pg:www-naukri-com-scrape:1":                   "Naukri",
		"pg:notindeed-com-scrape:abc":                  "",
		"pg:notlinkedin-com-scrape:1":                  "",
		"pg:linkedin-com-evil-io-scrape:1":             "",
		"pg:myglassdoor-com-scrape:1":                  "",
		"pg:careers-acme-com-scrape:abc":               "",
		"pg:acme:abc":                                  "",
		"pg:-scrape:1":                                 "",
		"pg:www-linkedin-com-scrape":                   "",
		"gh:acme:1":                                    "",
		"":                                             "",
		"zz:x:1":                                       "",
	}
	for k, want := range cases {
		if got := SourceOf(k).Name; got != want {
			t.Errorf("SourceOf(%q).Name = %q, want %q", k, got, want)
		}
	}
	if SourceOf("dc:dice:x").Note == "" || SourceOf("ad:us:1").Note == "" || SourceOf("hm:himalayas:a:b").Note != "" {
		t.Fatal("notes are not where the terms ask for them")
	}
	// Browser-scraped aggregator copies never carry API/AI-server disclosure notes.
	for _, k := range []Key{
		"pg:www-dice-com-scrape:1",
		"pg:www-linkedin-com-scrape:1",
		"pg:www-ziprecruiter-com-scrape:1",
		"pg:www-glassdoor-com-scrape:1",
	} {
		if got := SourceOf(k).Note; got != "" {
			t.Errorf("SourceOf(%q).Note = %q, want empty", k, got)
		}
	}
}

func TestIsAggregatorHostAndSlug(t *testing.T) {
	if len(aggregators) != 17 {
		t.Fatalf("len(aggregators) = %d, want 17", len(aggregators))
	}
	for _, a := range aggregators {
		for _, host := range []string{a.domain, "www." + a.domain, "WWW." + a.domain + "."} {
			if !IsAggregatorHost(host) {
				t.Errorf("IsAggregatorHost(%q) = false, want true", host)
			}
		}
		for _, slug := range []string{a.slug, "www-" + a.slug, "uk-" + a.slug} {
			if !IsAggregatorSlug(slug) {
				t.Errorf("IsAggregatorSlug(%q) = false, want true", slug)
			}
		}
		if got := SourceOf(Key("pg:www-" + a.slug + "-scrape:1")); got.Name != a.name || got.Note != "" {
			t.Errorf("SourceOf(pg:www-%s-scrape:1) = %+v, want {Name:%q Note:\"\"}", a.slug, got, a.name)
		}
	}
	for _, host := range []string{"", " ", ".", "notlinkedin.com", "notindeed.com", "linkedin.com.evil.io", "myglassdoor.com", "careers.acme.com"} {
		if IsAggregatorHost(host) {
			t.Errorf("IsAggregatorHost(%q) = true, want false", host)
		}
	}
	for _, slug := range []string{"", " ", "notlinkedin-com", "notindeed-com", "linkedin-com-evil-io", "myglassdoor-com", "careers-acme-com"} {
		if IsAggregatorSlug(slug) {
			t.Errorf("IsAggregatorSlug(%q) = true, want false", slug)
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
