package posting

import (
	"encoding/json"
	"os"
	"path/filepath"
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
	for _, host := range []string{"", "notindeed.com", "naukri.com.evil.io", "naukrigulf.com", "myglassdoor.com", "careers.acme.com", "my-dice.com", "indeed.co.uk.evil.test"} {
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

type aggregatorVector struct {
	Sites []struct {
		ID      string   `json:"id"`
		Name    string   `json:"name"`
		Domains []string `json:"domains"`
	} `json:"sites"`
	Reject []string `json:"reject"`
}

func TestSourceOfAllAggregatorsMatchesSharedVector(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "extension", "test", "vectors", "aggregator-hosts.json"))
	if err != nil {
		t.Fatalf("read shared vector: %v", err)
	}
	var vec aggregatorVector
	if err := json.Unmarshal(raw, &vec); err != nil {
		t.Fatalf("parse shared vector: %v", err)
	}
	want := map[string]struct {
		id   BoardID
		name string
	}{}
	for _, site := range vec.Sites {
		for _, domain := range site.Domains {
			if _, dup := want[domain]; dup {
				t.Fatalf("duplicate domain %q in shared vector", domain)
			}
			want[domain] = struct {
				id   BoardID
				name string
			}{id: BoardID(site.ID), name: site.Name}
		}
	}
	gotTable := map[string]struct {
		id   BoardID
		name string
	}{}
	for _, a := range aggregatorHosts {
		if _, dup := gotTable[a.domain]; dup {
			t.Fatalf("duplicate domain %q in aggregatorHosts", a.domain)
		}
		gotTable[a.domain] = struct {
			id   BoardID
			name string
		}{id: a.id, name: a.name}
	}
	if !reflect.DeepEqual(gotTable, want) {
		t.Fatalf("Go aggregatorHosts drifted from extension/test/vectors/aggregator-hosts.json: got %d domains, want %d", len(gotTable), len(want))
	}
	for domain, entry := range want {
		for _, host := range []string{domain, "www." + domain, "WWW." + domain + "."} {
			if !IsAggregatorHost(host) {
				t.Errorf("IsAggregatorHost(%q) = false, want true", host)
			}
			if got := AggregatorSourceOfHost(host); got.ID != entry.id || got.Name != entry.name || got.Note != "" {
				t.Errorf("AggregatorSourceOfHost(%q) = %+v, want ID=%q Name=%q", host, got, entry.id, entry.name)
			}
		}
		slug := strings.ReplaceAll(domain, ".", "-")
		for _, token := range []string{slug + "-scrape", "www-" + slug + "-scrape"} {
			k := Key("pg:" + token + ":1")
			if got := SourceOf(k); got.ID != entry.id || got.Name != entry.name || got.Note != "" {
				t.Errorf("SourceOf(%q) = %+v, want ID=%q Name=%q Note=%q", k, got, entry.id, entry.name, "")
			}
		}
	}
	for _, host := range vec.Reject {
		if IsAggregatorHost(host) {
			t.Errorf("IsAggregatorHost(%q) = true, want false", host)
		}
		if got := AggregatorSourceOfHost(host).Name; got != "" {
			t.Errorf("AggregatorSourceOfHost(%q).Name = %q, want empty", host, got)
		}
	}
	for _, slug := range []string{"", "notlinkedin-com", "careers-acme-com", "linkedin-com-evil-io"} {
		if got := aggregatorScrapeSource(slug).Name; got != "" {
			t.Errorf("aggregatorScrapeSource(%q).Name = %q, want empty", slug, got)
		}
	}
}

func TestSourceOfPostingUsesSourceHost(t *testing.T) {
	// Real hostname prevents my-dice.com from being misclassified as Dice despite
	// its flattened scrape token ending in "-dice-com".
	if got := SourceOfPosting("pg:my-dice-com-scrape:1", "my-dice.com"); got.Name != "" {
		t.Errorf("SourceOfPosting(my-dice.com) = %+v, want empty", got)
	}
	// Regional aggregator host is classified by real hostname.
	if got := SourceOfPosting("pg:www-indeed-co-uk-scrape:1", "www.indeed.co.uk"); got.Name != "Indeed" {
		t.Errorf("SourceOfPosting(www.indeed.co.uk) = %+v, want Indeed", got)
	}
	// Spoofed aggregator suffix in SourceHost is rejected.
	if got := SourceOfPosting("pg:indeed-co-uk-evil-test-scrape:1", "indeed.co.uk.evil.test"); got.Name != "" {
		t.Errorf("SourceOfPosting(indeed.co.uk.evil.test) = %+v, want empty", got)
	}
	// Legacy record lacking SourceHost falls back safely to key-based SourceOf.
	if got := SourceOfPosting("pg:www-indeed-co-uk-scrape:1", ""); got.Name != "Indeed" {
		t.Errorf("legacy SourceOfPosting(www-indeed-co-uk-scrape, '') = %+v, want Indeed", got)
	}
	// Non-Page ATS keys always use ATS classification.
	if got := SourceOfPosting("dc:dice:123", ""); got.Name != "Dice" || got.Note == "" {
		t.Errorf("SourceOfPosting(dc:dice:123) = %+v, want Dice with note", got)
	}
	if got := SourceOfPosting("gh:acme:123", "www.indeed.com"); got.Name != "" {
		t.Errorf("SourceOfPosting(gh:acme:123) = %+v, want empty", got)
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

func TestBoardIdentity(t *testing.T) {
	// All 5 API job boards return distinct non-empty BoardIDs.
	apiBoards := []struct {
		key  Key
		want BoardID
	}{
		{"hm:himalayas:acme:engineer", BoardHimalayas},
		{"ro:remoteok:1", BoardRemoteOK},
		{"zr:ziprecruiter:30182699", BoardZipRecruiter},
		{"dc:dice:46f0d513-ff59-4049-b4ab-9b45d8002fbe", BoardDice},
		{"ad:us:5012345678", BoardAdzuna},
	}
	seenAPI := map[BoardID]bool{}
	for _, tc := range apiBoards {
		got := BoardIdentity(tc.key, "")
		if got != tc.want || got == "" {
			t.Errorf("BoardIdentity(%q, '') = %q, want %q", tc.key, got, tc.want)
		}
		if seenAPI[got] {
			t.Errorf("duplicate API BoardID %q", got)
		}
		seenAPI[got] = true
	}

	// All 9 scraped aggregator groups return distinct non-empty BoardIDs
	// via both SourceHost and legacy key-only fallback.
	scrapedBoards := []struct {
		key  Key
		host string
		want BoardID
	}{
		{"pg:www-linkedin-com-scrape:1", "www.linkedin.com", BoardLinkedIn},
		{"pg:www-glassdoor-com-scrape:1", "www.glassdoor.com", BoardGlassdoor},
		{"pg:www-naukri-com-scrape:1", "www.naukri.com", BoardNaukri},
		{"pg:www-indeed-com-scrape:1", "www.indeed.com", BoardIndeed},
		{"pg:www-monster-com-scrape:1", "www.monster.com", BoardMonster},
		{"pg:www-ziprecruiter-com-scrape:1", "www.ziprecruiter.com", BoardZipRecruiter},
		{"pg:www-wellfound-com-scrape:1", "wellfound.com", BoardWellfound},
		{"pg:www-dice-com-scrape:1", "www.dice.com", BoardDice},
		{"pg:www-simplyhired-com-scrape:1", "www.simplyhired.com", BoardSimplyHired},
	}
	seenScraped := map[BoardID]bool{}
	for _, tc := range scrapedBoards {
		if got := BoardIdentity(tc.key, tc.host); got != tc.want || got == "" {
			t.Errorf("BoardIdentity(%q, %q) = %q, want %q", tc.key, tc.host, got, tc.want)
		}
		if got := BoardIdentity(tc.key, ""); got != tc.want {
			t.Errorf("legacy BoardIdentity(%q, '') = %q, want %q", tc.key, got, tc.want)
		}
		if seenScraped[tc.want] {
			t.Errorf("duplicate scraped BoardID %q", tc.want)
		}
		seenScraped[tc.want] = true
	}

	// Regional hosts of the same aggregator resolve to the same BoardID.
	if BoardIdentity("pg:www-indeed-com-scrape:1", "www.indeed.com") != BoardIdentity("pg:uk-indeed-co-uk-scrape:2", "uk.indeed.co.uk") {
		t.Fatal("regional Indeed hosts did not resolve to the same BoardID")
	}

	// SourceHost precedence prevents lookalike scrape tokens from misclassifying,
	// and employer pages / ATS boards return "".
	for _, tc := range []struct {
		key  Key
		host string
	}{
		{"pg:my-dice-com-scrape:1", "my-dice.com"},
		{"pg:indeed-co-uk-evil-test-scrape:1", "indeed.co.uk.evil.test"},
		{"pg:careers-acme-com-scrape:1", "careers.acme.com"},
		{"pg:careers-acme-com-scrape:1", ""},
		{"pg:acme:1", ""},
		{"gh:acme:1", "www.indeed.com"},
		{"lv:acme:1", ""},
		{"x:abc", ""},
		{"", ""},
	} {
		if got := BoardIdentity(tc.key, tc.host); got != "" {
			t.Errorf("BoardIdentity(%q, %q) = %q, want empty", tc.key, tc.host, got)
		}
	}
}
