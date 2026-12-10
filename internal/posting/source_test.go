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
		"pg:www-indeed-com-scrape:abc":                 "Indeed",
		"pg:uk-indeed-com-scrape:abc":                  "Indeed",
		"pg:indeed-com-scrape:abc":                     "Indeed",
		"pg:notindeed-com-scrape:abc":                  "",
		"pg:careers-acme-com-scrape:abc":               "",
		"pg:acme:abc":                                  "",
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
	if len(want) != 17 || len(aggregators) != 17 {
		t.Fatalf("expected 17 aggregators, got table=%d want=%d", len(aggregators), len(want))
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
		if got := AggregatorScrapeName(slug); got != "" {
			t.Errorf("AggregatorScrapeName(%q) = %q, want empty", slug, got)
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
