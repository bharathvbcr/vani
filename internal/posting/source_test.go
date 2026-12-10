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
	wantByHost := map[string]string{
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
	if len(wantByHost) != 17 {
		t.Fatalf("expected 17 aggregators, got %d", len(wantByHost))
	}
	for host, want := range wantByHost {
		for _, h := range []string{host, "www." + host, "jobs." + host} {
			if !IsAggregatorHost(h) {
				t.Errorf("IsAggregatorHost(%q) = false, want true", h)
			}
			slug := hostToSlug(h)
			if !IsAggregatorSlug(slug) {
				t.Errorf("IsAggregatorSlug(%q) = false, want true", slug)
			}
			k := Key("pg:" + slug + "-scrape:abc")
			src := SourceOf(k)
			if src.Name != want {
				t.Errorf("SourceOf(%q).Name = %q, want %q", k, src.Name, want)
			}
			if src.Note != "" {
				t.Errorf("SourceOf(%q).Note = %q, want empty for browser scrape", k, src.Note)
			}
		}
	}

	nonAgg := []string{
		"", "notindeed.com", "indeed.com.evil.io", "naukri.com.evil.io",
		"naukrigulf.com", "myglassdoor.com", "careers.acme.com", "boards.greenhouse.io",
	}
	for _, h := range nonAgg {
		if IsAggregatorHost(h) {
			t.Errorf("IsAggregatorHost(%q) = true, want false", h)
		}
		if h == "" {
			continue
		}
		slug := hostToSlug(h)
		if IsAggregatorSlug(slug) {
			t.Errorf("IsAggregatorSlug(%q) = true, want false", slug)
		}
		k := Key("pg:" + slug + "-scrape:abc")
		if got := SourceOf(k).Name; got != "" {
			t.Errorf("SourceOf(%q).Name = %q, want empty", k, got)
		}
	}
}

func hostToSlug(host string) string {
	out := make([]byte, len(host))
	for i := range len(host) {
		if host[i] == '.' {
			out[i] = '-'
		} else {
			out[i] = host[i]
		}
	}
	return string(out)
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
