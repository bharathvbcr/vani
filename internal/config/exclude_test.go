package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestExcludeMatchTitles(t *testing.T) {
	x := Exclude{Titles: []string{"intern", "Internship", "co-op", "coop"}, TitleUnless: []string{"internal tools"}}
	for title, want := range map[string]string{
		"Software Engineer Intern":               `title matches "intern"`,
		"SWE INTERN (Summer 2027)":               `title matches "intern"`,
		"Machine Learning Internship":            `title matches "Internship"`,
		"Co-Op, Firmware":                        `title matches "co-op"`,
		"Engineering Coop":                       `title matches "coop"`,
		"Intern,  Internal Tools":                "", // unless lifts the title exclusion
		"Internal Platform Engineer":             "", // whole words: "intern" is not "Internal"
		"Internationalization Engineer":          "",
		"Senior Engineer, Co-Operative Programs": "", // "co-op" is not "co-operative"
		"":                                       "",
		"   ":                                    "",
	} {
		why, ok := x.Match(posting.Posting{Title: title})
		if why != want || ok != (want != "") {
			t.Errorf("%q: (%q, %v), want %q", title, why, ok, want)
		}
	}
}

// ReadsDescriptions is the promise the Jobs views rely on to match a posting
// held without its description: with no description rule, every rule answers
// the same with and without the text; with one, the text decides.
func TestExcludeReadsDescriptions(t *testing.T) {
	rules := []Exclude{
		{Titles: []string{"intern"}, TitleUnless: []string{"internal tools"}},
		{Companies: []string{"Acme Corp"}},
		{Locations: []string{"London", "TX"}},
		{OnlyLocations: []string{"United States", "remote"}},
		{Titles: []string{"staff"}, Companies: []string{"Initech"}, Locations: []string{"India"}, OnlyLocations: []string{"Canada"}},
	}
	posts := []posting.Posting{
		{Title: "Software Engineer Intern", Company: "Acme Corp", Location: "London, UK", Description: "intern acme london security clearance required"},
		{Title: "Staff Engineer", Company: "Initech", Location: "Austin, TX", Remote: true, Description: "staff initech texas"},
		{Title: "ML Engineer", Company: "Globex", Location: "Remote - India", Remote: true, Description: "remote india"},
		{Title: "Platform Engineer", Company: "Umbrella", Location: "Toronto, ON", Description: "canada toronto"},
		{Title: "", Company: "", Location: "", Description: "only a description"},
	}
	for i, x := range rules {
		if x.ReadsDescriptions() {
			t.Fatalf("rule %d: has no description rule but reads descriptions", i)
		}
		for _, p := range posts {
			bare := p
			bare.Description = ""
			w1, ok1 := x.Match(p)
			w2, ok2 := x.Match(bare)
			if w1 != w2 || ok1 != ok2 {
				t.Errorf("rule %d, %q: (%q, %v) with its text, (%q, %v) without", i, p.Title, w1, ok1, w2, ok2)
			}
		}
	}
	x := Exclude{Descriptions: []string{"security clearance"}}
	if !x.ReadsDescriptions() {
		t.Fatal("a description rule does not read descriptions")
	}
	p := posts[0]
	if _, ok := x.Match(p); !ok {
		t.Fatal("the description rule did not match its text")
	}
	p.Description = ""
	if _, ok := x.Match(p); ok {
		t.Fatal("the description rule matched without the text")
	}
}

func TestExcludeMatchCompanies(t *testing.T) {
	x := Exclude{Companies: []string{"Acme  Corp"}}
	for company, want := range map[string]bool{"acme corp": true, " ACME Corp ": true, "Acme": false, "Acme Corp Labs": false, "": false} {
		if _, ok := x.Match(posting.Posting{Company: company}); ok != want {
			t.Errorf("%q: %v, want %v", company, ok, want)
		}
	}
}

// A posting is excluded by location only when every option it gives (each
// place, and remote when it is remote) is excluded.
func TestExcludeMatchLocations(t *testing.T) {
	x := Exclude{Locations: []string{"India", "London", "TX", "Washington"}}
	for _, c := range []struct {
		loc    string
		remote bool
		want   string
	}{
		{"Bangalore, India", false, "India"},
		{"Bengaluru, Karnataka, India", false, "India"},
		{"London, United Kingdom", false, "London"},
		{"Austin, TX", false, "TX"},
		{"Austin, Texas, United States", false, "TX"},
		{"Bangalore, India; London, UK", false, "India"},
		{"Bangalore, India; San Francisco, CA", false, ""}, // San Francisco is acceptable
		{"Bangalore, India", true, "India"},                // board-flagged remote with no scope: remote within the place
		{"Remote (India)", false, "India"},
		{"India - Remote", false, "India"},
		{"Remote - US", false, ""},
		{"Mountain View, CA / Remote (Continental US + Hawaii + Canada Only)", false, ""},
		{"Seattle, WA", false, "Washington"},
		{"Washington, DC", false, ""},       // the state entry is not the District
		{"New London, CT", false, "London"}, // entries match whole words of the area
		{"Londonderry, NH", false, ""},      // ...never part of a word
		{"Remote - Texas", false, ""},       // the remote option says US, which is acceptable
		{"", false, ""},
		{"TBD", false, ""},
	} {
		why, ok := x.Match(posting.Posting{Location: c.loc, Remote: c.remote})
		want := ""
		if c.want != "" {
			want = `location matches "` + c.want + `"`
		}
		if why != want || ok != (want != "") {
			t.Errorf("%q remote=%v: (%q, %v), want %q", c.loc, c.remote, why, ok, want)
		}
	}
}

func TestExcludeMatchRemoteAndCountry(t *testing.T) {
	remote := Exclude{Locations: []string{"Remote"}}
	if _, ok := remote.Match(posting.Posting{Location: "Remote - US"}); !ok {
		t.Error(`"remote" kept a remote-only role`)
	}
	if _, ok := remote.Match(posting.Posting{Location: "New York, NY; Remote"}); ok {
		t.Error(`"remote" dropped a role that also lists New York`)
	}
	if _, ok := remote.Match(posting.Posting{Location: "New York, NY"}); ok {
		t.Error(`"remote" dropped an on-site role`)
	}
	if _, ok := remote.Match(posting.Posting{Location: "Remote"}); !ok {
		t.Error(`"remote" kept a bare remote role`)
	}
	us := Exclude{Locations: []string{"United States"}}
	for _, loc := range []string{"Austin, TX", "Remote (US)"} {
		if _, ok := us.Match(posting.Posting{Location: loc}); !ok {
			t.Errorf(`"United States" kept %q`, loc)
		}
	}
	// A scope of several places needs each excluded.
	if _, ok := us.Match(posting.Posting{Location: "Remote (US, Canada)"}); ok {
		t.Error(`"United States" dropped a role also open in Canada`)
	}
	both := Exclude{Locations: []string{"USA", "Canada"}}
	if _, ok := both.Match(posting.Posting{Location: "Remote (US, Canada)"}); !ok {
		t.Error(`"USA" and "Canada" kept "Remote (US, Canada)"`)
	}
	if _, ok := us.Match(posting.Posting{Location: "Toronto, Ontario, Canada"}); ok {
		t.Error(`"United States" dropped a Canadian role`)
	}
}

// only_locations keeps a posting when any option it lists is in the list,
// and keeps what it cannot read.
func TestExcludeOnlyLocations(t *testing.T) {
	x := Exclude{OnlyLocations: []string{"United States", "Canada"}}
	for _, c := range []struct {
		loc    string
		remote bool
		keep   bool
	}{
		{"Austin, TX", false, true},
		{"Toronto, Ontario, Canada", false, true},
		{"London, United Kingdom", false, false},
		{"Bangalore, India; Seattle, WA", false, true}, // Seattle is in the list
		{"Bangalore, India; London, UK", false, false},
		{"Remote (US)", false, true},
		{"Remote (US, Canada)", false, true},
		{"Remote (Europe)", false, false},
		{"Remote - India", false, false}, // remote within India
		{"Bangalore, India", true, false},
		{"Remote", false, true}, // no place, no scope: unknown, kept
		{"", false, true},
		{"TBD", false, true},
	} {
		why, ok := x.Match(posting.Posting{Location: c.loc, Remote: c.remote})
		if ok == c.keep || (ok && why != "location is outside only_locations") {
			t.Errorf("%q remote=%v: (%q, %v), want keep=%v", c.loc, c.remote, why, ok, c.keep)
		}
	}
	// "remote" keeps a role whose remote option stands on its own.
	r := Exclude{OnlyLocations: []string{"TX", "remote"}}
	for _, c := range []struct {
		loc    string
		remote bool
		keep   bool
	}{
		{"Remote (Europe)", false, true},
		{"Austin, TX", false, true},
		{"Denver, CO", false, false},
		{"Denver, CO; Remote (US)", false, true},
		{"Denver, CO; Remote", false, true},
		{"San Francisco, California; Remote; Seattle, Washington", false, true},
		{"Bangalore, India", true, false},
		{"Remote - India", false, false},
	} {
		if _, ok := r.Match(posting.Posting{Location: c.loc, Remote: c.remote}); ok == c.keep {
			t.Errorf("%q remote=%v: dropped=%v, want keep=%v", c.loc, c.remote, ok, c.keep)
		}
	}
	// Foreign offices paired with standalone unscoped Remote are still dropped
	// when only_locations does not include "remote".
	usOnly := Exclude{OnlyLocations: []string{"United States"}}
	if _, ok := usOnly.Match(posting.Posting{Location: "Sydney, Australia; Melbourne, Australia; Brisbane, Australia; Remote", Remote: true}); !ok {
		t.Error(`only_locations ["United States"] kept foreign offices with unscoped Remote`)
	}
	// Excluding a city or state keeps a posting that also offers standalone
	// unscoped Remote unless "remote" is excluded too.
	exclCO := Exclude{Locations: []string{"CO"}}
	if _, ok := exclCO.Match(posting.Posting{Location: "Denver, CO; Remote"}); ok {
		t.Error(`locations ["CO"] dropped "Denver, CO; Remote"`)
	}
	exclCORemote := Exclude{Locations: []string{"CO", "remote"}}
	if _, ok := exclCORemote.Match(posting.Posting{Location: "Denver, CO; Remote"}); !ok {
		t.Error(`locations ["CO", "remote"] kept "Denver, CO; Remote"`)
	}
	exclCA := Exclude{Locations: []string{"CA"}}
	if _, ok := exclCA.Match(posting.Posting{Location: "Mountain View, California, United States; Remote"}); ok {
		t.Error(`locations ["CA"] dropped "Mountain View, California, United States; Remote"`)
	}
	// MatchListed with zero caps preserves standalone unscoped remote parity.
	if _, ok := r.MatchListed(posting.Posting{Location: "Denver, CO; Remote"}, ListedLocationCaps{}); ok {
		t.Error(`MatchListed only_locations ["TX", "remote"] dropped "Denver, CO; Remote"`)
	}
	if _, ok := exclCO.MatchListed(posting.Posting{Location: "Denver, CO; Remote"}, ListedLocationCaps{}); ok {
		t.Error(`MatchListed locations ["CO"] dropped "Denver, CO; Remote"`)
	}
	// With locations, it narrows further: the US, but not Texas.
	both := Exclude{OnlyLocations: []string{"US"}, Locations: []string{"Texas"}}
	if _, ok := both.Match(posting.Posting{Location: "Austin, TX"}); !ok {
		t.Error("an excluded state inside only_locations was kept")
	}
	if _, ok := both.Match(posting.Posting{Location: "Denver, CO"}); ok {
		t.Error("a place in only_locations was dropped")
	}
	if (Exclude{OnlyLocations: []string{"US"}}).Empty() {
		t.Error("only_locations alone is not empty")
	}
}

// The ledger never learns which description phrase matched.
func TestExcludeMatchDescriptionHidesThePhrase(t *testing.T) {
	x := Exclude{Descriptions: []string{"security clearance"}}
	why, ok := x.Match(posting.Posting{Description: "Requires an active\nSecurity   Clearance."})
	if !ok || strings.Contains(strings.ToLower(why), "clearance") {
		t.Fatalf("(%q, %v)", why, ok)
	}
	if _, ok := x.Match(posting.Posting{Description: "No clearance needed"}); ok {
		t.Error("a partial phrase matched")
	}
}

// Title is checked first, so the reason names the title.
func TestExcludeMatchOrder(t *testing.T) {
	x := Exclude{Titles: []string{"intern"}, Companies: []string{"Acme"}}
	if why, _ := x.Match(posting.Posting{Title: "Intern", Company: "Acme"}); why != `title matches "intern"` {
		t.Errorf("reason %q", why)
	}
	if !(Exclude{TitleUnless: []string{"x"}}).Empty() || (Exclude{Locations: []string{"x"}}).Empty() {
		t.Error("Empty")
	}
}

func TestExcludeValidate(t *testing.T) {
	long := strings.Repeat("a", MaxExcludeEntryLen+1)
	many := make([]string, MaxExcludeEntries+1)
	for i := range many {
		many[i] = "w" + strings.Repeat("x", i)
	}
	for name, c := range map[string]struct {
		x    Exclude
		want string
	}{
		"empty entry":        {Exclude{Titles: []string{" "}}, "exclude.titles[0] is empty"},
		"punctuation place":  {Exclude{Locations: []string{"--"}}, "exclude.locations[0] is empty"},
		"too long":           {Exclude{Companies: []string{long}}, "exclude.companies[0] is over"},
		"control character":  {Exclude{Titles: []string{"in\x00tern"}}, "control character"},
		"bad utf-8":          {Exclude{Titles: []string{"\xff"}}, "not valid UTF-8"},
		"duplicate folded":   {Exclude{Titles: []string{"Intern", " intern"}}, `duplicate " intern"`},
		"too many":           {Exclude{Titles: many}, "exclude.titles has 129 entries"},
		"too many desc":      {Exclude{Descriptions: many[:MaxExcludeDescriptions+1]}, "exclude.descriptions has 33 entries"},
		"unless alone":       {Exclude{TitleUnless: []string{"internal"}}, "exclude.title_unless needs exclude.titles"},
		"duplicate location": {Exclude{Locations: []string{"New York", "new-york"}}, "duplicate"},
	} {
		c := c
		t.Run(name, func(t *testing.T) {
			cfg := Default()
			cfg.Exclude = c.x
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	cfg := Default()
	cfg.Exclude = Exclude{Titles: []string{"intern", "co-op"}, TitleUnless: []string{"internal"}, Companies: []string{"Acme"},
		Locations: []string{"India", "remote"}, Descriptions: []string{"clearance"}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("good exclusions refused: %v", err)
	}
}

// Empty lists leave the key out of the file; a full set round-trips; an
// unknown key inside exclude is refused.
func TestExcludeSaveAndParse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := Default()
	cfg.Exclude = Exclude{Titles: []string{}, Locations: []string{}}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"exclude"`) {
		t.Errorf("empty exclusions written:\n%s", data)
	}
	cfg.Exclude = Exclude{Titles: []string{"intern"}, Locations: []string{"India"}}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Exclude.Titles) != 1 || got.Exclude.Locations[0] != "India" {
		t.Errorf("round trip: %+v", got.Exclude)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	doc["exclude"] = map[string]any{"title": []string{"intern"}}
	bad, _ := json.Marshal(doc)
	if _, err := Parse(bad); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Errorf("unknown exclude key: %v", err)
	}
}

func TestExcludeClone(t *testing.T) {
	x := Exclude{Titles: []string{"intern"}, TitleUnless: []string{"a"}, Companies: []string{"b"}, Locations: []string{"c"}, Descriptions: []string{"d"}}
	y := x.Clone()
	y.Titles[0], y.TitleUnless[0], y.Companies[0], y.Locations[0], y.Descriptions[0] = "z", "z", "z", "z", "z"
	if x.Titles[0] != "intern" || x.TitleUnless[0] != "a" || x.Companies[0] != "b" || x.Locations[0] != "c" || x.Descriptions[0] != "d" {
		t.Errorf("clone shares a slice: %+v", x)
	}
}

func TestExcludeMatchListed(t *testing.T) {
	onlyUS := Exclude{
		Titles:        []string{"intern"},
		TitleUnless:   []string{"internal tools"},
		Companies:     []string{"Blocked Co"},
		OnlyLocations: []string{"United States"},
	}
	onlyUSNoRemote := Exclude{
		Locations:     []string{"remote"},
		OnlyLocations: []string{"United States"},
	}
	onlyUSAndRemote := Exclude{
		OnlyLocations: []string{"United States", "remote"},
	}
	exclLondon := Exclude{
		Locations: []string{"London"},
	}
	exclUK := Exclude{
		Locations: []string{"United Kingdom"},
	}
	exclUS := Exclude{
		Locations: []string{"United States"},
	}
	exclIN := Exclude{
		Locations: []string{"IN"},
	}
	exclLondonAndRemote := Exclude{
		Locations: []string{"London", " Remote "},
	}

	exclGeorgia := Exclude{
		Locations: []string{"Georgia"},
	}
	ambiguousState := posting.Posting{Title: "Software Engineer", Company: "Acme", Location: "Georgia"}
	knownForeign := posting.Posting{Title: "Software Engineer", Company: "Acme", Location: "London"}
	homonymousDublin := posting.Posting{Title: "Software Engineer", Company: "Acme", Location: "Dublin"}
	collidingMysoreIN := posting.Posting{Title: "Software Engineer", Company: "Acme", Location: "Mysore, IN"}
	unrecognised := posting.Posting{Title: "Software Engineer", Company: "Acme", Location: "Smalltown"}
	knownUS := posting.Posting{Title: "Software Engineer", Company: "Acme", Location: "Austin, TX"}
	internForeign := posting.Posting{Title: "Software Engineer Intern", Company: "Acme", Location: "London"}
	blockedCo := posting.Posting{Title: "Software Engineer", Company: "Blocked Co", Location: "London"}

	allCaps := ListedLocationCaps{MissingCountry: true, MayHaveExtraLocations: true, MayBeRemote: true}

	for name, tc := range map[string]struct {
		x    Exclude
		p    posting.Posting
		caps ListedLocationCaps
		want string
	}{
		// Zero caps matches full Exclude.Match, including unrecognised mark.
		"zero caps drops known foreign under only_locations": {
			onlyUS, knownForeign, ListedLocationCaps{},
			"location is outside only_locations",
		},
		"zero caps drops unrecognised under only_locations": {
			onlyUS, unrecognised, ListedLocationCaps{},
			"location is outside only_locations (" + UnrecognisedLocationMark + ")",
		},
		"zero caps keeps US under only_locations": {
			onlyUS, knownUS, ListedLocationCaps{},
			"",
		},

		// MissingCountry alone (e.g. BambooHR with known on-site locationType) abstains on all location rules.
		"MissingCountry abstains on unrecognised city-only": {
			onlyUS, unrecognised, ListedLocationCaps{MissingCountry: true},
			"",
		},
		"MissingCountry abstains on bare London under only_locations": {
			onlyUS, knownForeign, ListedLocationCaps{MissingCountry: true},
			"",
		},
		"MissingCountry abstains on bare Dublin under only_locations": {
			onlyUS, homonymousDublin, ListedLocationCaps{MissingCountry: true},
			"",
		},
		"MissingCountry abstains on bare London under locations United Kingdom": {
			exclUK, knownForeign, ListedLocationCaps{MissingCountry: true},
			"",
		},
		"MissingCountry abstains on known excluded city under locations": {
			exclLondon, knownForeign, ListedLocationCaps{MissingCountry: true},
			"",
		},
		"MissingCountry abstains on Mysore IN under locations United States": {
			exclUS, collidingMysoreIN, ListedLocationCaps{MissingCountry: true},
			"",
		},
		"MissingCountry abstains on Mysore IN under locations IN": {
			exclIN, collidingMysoreIN, ListedLocationCaps{MissingCountry: true},
			"",
		},
		// Ports #516: "Georgia" is a US state or a country until the detail says which.
		"MissingCountry abstains on Georgia under only_locations": {
			onlyUS, ambiguousState, ListedLocationCaps{MissingCountry: true},
			"",
		},
		"MissingCountry abstains on Georgia under locations": {
			exclGeorgia, ambiguousState, ListedLocationCaps{MissingCountry: true},
			"",
		},
		"MissingCountry+MayBeRemote abstains on Georgia even when remote excluded": {
			exclGeorgia, ambiguousState, ListedLocationCaps{MissingCountry: true, MayBeRemote: true},
			"",
		},
		"MissingCountry still drops matching title": {
			onlyUS, internForeign, ListedLocationCaps{MissingCountry: true},
			`title matches "intern"`,
		},
		"MissingCountry still drops matching company": {
			onlyUS, blockedCo, ListedLocationCaps{MissingCountry: true},
			`company is "Blocked Co"`,
		},
		"MissingCountry respects title_unless": {
			onlyUS, posting.Posting{Title: "Intern, Internal Tools", Company: "Acme", Location: "London"}, ListedLocationCaps{MissingCountry: true},
			"",
		},

		// MayHaveExtraLocations abstains on all location rules.
		"MayHaveExtraLocations abstains under only_locations": {
			onlyUS, knownForeign, ListedLocationCaps{MayHaveExtraLocations: true},
			"",
		},
		"MayHaveExtraLocations abstains under locations": {
			exclLondon, knownForeign, ListedLocationCaps{MayHaveExtraLocations: true},
			"",
		},
		"MayHaveExtraLocations abstains even when remote is excluded": {
			exclLondonAndRemote, knownForeign, ListedLocationCaps{MayHaveExtraLocations: true},
			"",
		},
		"MayHaveExtraLocations abstains under only_locations + excluded remote": {
			onlyUSNoRemote, knownForeign, ListedLocationCaps{MayHaveExtraLocations: true},
			"",
		},

		// MayBeRemote abstains when remote is allowed, drops when remote is excluded.
		"MayBeRemote abstains under only_locations when remote allowed": {
			onlyUS, knownForeign, ListedLocationCaps{MayBeRemote: true},
			"",
		},
		"MayBeRemote abstains under only_locations with remote entry": {
			onlyUSAndRemote, knownForeign, ListedLocationCaps{MayBeRemote: true},
			"",
		},
		"MayBeRemote abstains under locations when remote not excluded": {
			exclLondon, knownForeign, ListedLocationCaps{MayBeRemote: true},
			"",
		},
		"MayBeRemote still drops under locations when remote is excluded": {
			exclLondonAndRemote, knownForeign, ListedLocationCaps{MayBeRemote: true},
			`location matches "London"`,
		},
		"MayBeRemote still drops known foreign under only_locations when remote is excluded": {
			onlyUSNoRemote, knownForeign, ListedLocationCaps{MayBeRemote: true},
			"location is outside only_locations",
		},
		"MissingCountry+MayBeRemote abstains on unrecognised even when remote excluded": {
			onlyUSNoRemote, unrecognised, ListedLocationCaps{MissingCountry: true, MayBeRemote: true},
			"",
		},
		"MissingCountry+MayBeRemote abstains on known foreign even when remote excluded": {
			onlyUSNoRemote, knownForeign, ListedLocationCaps{MissingCountry: true, MayBeRemote: true},
			"",
		},
		"MissingCountry+MayBeRemote abstains on known foreign when remote allowed": {
			onlyUS, knownForeign, ListedLocationCaps{MissingCountry: true, MayBeRemote: true},
			"",
		},

		// Title and company rules still drop under all capability combinations.
		"all caps still drops matching title": {
			onlyUS, internForeign, allCaps,
			`title matches "intern"`,
		},
		"all caps still drops matching company": {
			onlyUS, blockedCo, allCaps,
			`company is "Blocked Co"`,
		},
		"all caps respects title_unless": {
			onlyUS, posting.Posting{Title: "Intern, Internal Tools", Company: "Acme", Location: "London"}, allCaps,
			"",
		},
	} {
		t.Run(name, func(t *testing.T) {
			why, ok := tc.x.MatchListed(tc.p, tc.caps)
			if why != tc.want || ok != (tc.want != "") {
				t.Errorf("MatchListed(%+v, %+v) = (%q, %v), want (%q, %v)", tc.p, tc.caps, why, ok, tc.want, tc.want != "")
			}
			if tc.caps == (ListedLocationCaps{}) {
				mw, mok := tc.x.Match(tc.p)
				if mw != why || mok != ok {
					t.Errorf("Match(%+v) = (%q, %v), want parity with MatchListed zero caps (%q, %v)", tc.p, mw, mok, why, ok)
				}
			}
		})
	}
}

// Ports #496's cases that hold under #491's design (one remote option per
// posting); "Denver, CO; Remote (US); Remote" under ["CO", "US"] is left out:
// the scoped and unscoped remote segments fold into one option scoped "US".
func TestExcludeMultiOptionRemote(t *testing.T) {
	onlyTXRemote := Exclude{OnlyLocations: []string{"TX", "remote"}}
	for _, c := range []struct {
		loc    string
		remote bool
		keep   bool
	}{
		{"Denver, CO; Remote", false, true},
		{"New York, NY / Remote", false, true},
		{"Mountain View, California, United States; Remote", false, true},
		{"San Francisco, California; Remote; Seattle, Washington", true, true},
		{"Bangalore, India", true, false},
		{"Remote - India", false, false},
	} {
		p := posting.Posting{Location: c.loc, Remote: c.remote}
		why, dropped := onlyTXRemote.Match(p)
		if dropped == c.keep {
			t.Errorf("OnlyLocations[TX, remote].Match(%q, remote=%v) = (%q, %v), want keep=%v", c.loc, c.remote, why, dropped, c.keep)
		}
		if mw, md := onlyTXRemote.MatchListed(p, ListedLocationCaps{}); mw != why || md != dropped {
			t.Errorf("MatchListed parity failed for %q: (%q, %v) vs (%q, %v)", c.loc, mw, md, why, dropped)
		}
	}

	// only_locations without "remote" still drops foreign offices + unscoped Remote,
	// while keeping pure unscoped Remote.
	onlyUS := Exclude{OnlyLocations: []string{"United States"}}
	if _, dropped := onlyUS.Match(posting.Posting{Location: "Sydney, Australia; Melbourne, Australia; Brisbane, Australia; Remote", Remote: true}); !dropped {
		t.Error(`only_locations ["United States"] kept foreign offices with unscoped Remote`)
	}
	if _, dropped := onlyUS.Match(posting.Posting{Location: "", Remote: true}); dropped {
		t.Error(`only_locations ["United States"] dropped empty text with boardRemote=true`)
	}

	// exclude.locations keeps mixed scoped+unscoped remote when only CO and US are excluded,
	// and drops Denver + Remote when CO and remote are excluded.
	exclCOUS := Exclude{Locations: []string{"CO", "US"}}
	if _, dropped := exclCOUS.Match(posting.Posting{Location: "Denver, CO; Remote"}); dropped {
		t.Error(`exclude.locations ["CO", "US"] dropped "Denver, CO; Remote"`)
	}
	if _, dropped := exclCOUS.Match(posting.Posting{Location: "Denver, CO; Remote (US)"}); !dropped {
		t.Error(`exclude.locations ["CO", "US"] kept "Denver, CO; Remote (US)"`)
	}

	exclCORemote := Exclude{Locations: []string{"CO", "remote"}}
	if _, dropped := exclCORemote.Match(posting.Posting{Location: "Denver, CO; Remote"}); !dropped {
		t.Error(`exclude.locations ["CO", "remote"] kept "Denver, CO; Remote"`)
	}
	if _, dropped := exclCORemote.Match(posting.Posting{Location: "Denver, CO; Remote (US); Remote"}); !dropped {
		t.Error(`exclude.locations ["CO", "remote"] kept "Denver, CO; Remote (US); Remote"`)
	}

	exclIndia := Exclude{Locations: []string{"India"}}
	if _, dropped := exclIndia.Match(posting.Posting{Location: "Bangalore, India", Remote: true}); !dropped {
		t.Error(`exclude.locations ["India"] kept "Bangalore, India" (boardRemote=true)`)
	}
	if _, dropped := exclIndia.Match(posting.Posting{Location: "Remote - India"}); !dropped {
		t.Error(`exclude.locations ["India"] kept "Remote - India"`)
	}

	// LocationUnreadable checks for multi-option remote postings.
	if onlyTXRemote.LocationUnreadable(posting.Posting{Location: "Denver, CO; Remote"}) {
		t.Error(`"Denver, CO; Remote" should be readable`)
	}
	if !onlyUS.LocationUnreadable(posting.Posting{Location: "", Remote: true}) {
		t.Error(`empty text with boardRemote=true should be unreadable under only_locations`)
	}
	if onlyTXRemote.LocationUnreadable(posting.Posting{Location: "Cambridge; Remote"}) {
		t.Error(`"Cambridge; Remote" matched "remote" and should be readable`)
	}
	if !onlyUS.LocationUnreadable(posting.Posting{Location: "Cambridge; Remote"}) {
		t.Error(`"Cambridge; Remote" under only_locations ["United States"] is kept only because Cambridge is ambiguous`)
	}
}

func TestExcludeDistributedAndExpandedUSSuburbs(t *testing.T) {
	onlyUS := Exclude{OnlyLocations: []string{"United States"}}

	// Standalone "Distributed" parses as unscoped remote work and is kept unchecked.
	dist := posting.Posting{Title: "Software Engineer", Location: "Distributed"}
	if why, dropped := onlyUS.Match(dist); dropped {
		t.Errorf(`only_locations ["United States"] dropped "Distributed": %q`, why)
	}
	if !onlyUS.LocationUnreadable(dist) {
		t.Error(`"Distributed" should be kept unchecked (LocationUnreadable == true) under only_locations ["United States"]`)
	}

	// Expanded bare US tech suburbs pass only_locations ["United States"].
	for _, suburb := range []string{
		"San Ramon", "Walnut Creek", "Naperville", "La Jolla", "Draper", "Issaquah",
		"Los Altos", "Burbank", "Carlsbad", "Renton", "Evanston", "Oak Brook",
		"Addison", "Needham", "Parsippany", "Morristown", "Marietta", "Sandy Springs",
		"Eden Prairie", "Minnetonka", "Bentonville", "Madison", "Tysons Corner", "Falls Church",
	} {
		p := posting.Posting{Title: "Software Engineer", Location: suburb}
		if why, dropped := onlyUS.Match(p); dropped {
			t.Errorf("only_locations [United States] dropped bare US suburb %q: %q", suburb, why)
		}
	}

	// Unknown names still drop as unrecognised, at listing time (zero caps)
	// exactly as after detail: the table, not deferral, is what keeps a US place.
	for _, unknown := range []string{"Zzyzxville", "Quuxton", "Frobisher Hollow"} {
		p := posting.Posting{Title: "Software Engineer", Location: unknown}
		why, dropped := onlyUS.Match(p)
		if !dropped || !strings.Contains(why, UnrecognisedLocationMark) {
			t.Errorf("Match(%q) = (%q, %v), want drop with %q", unknown, why, dropped, UnrecognisedLocationMark)
		}
		if lwhy, ldropped := onlyUS.MatchListed(p, ListedLocationCaps{}); lwhy != why || ldropped != dropped {
			t.Errorf("MatchListed(%q, zero caps) = (%q, %v), want parity with Match (%q, %v)", unknown, lwhy, ldropped, why, dropped)
		}
	}
}

func TestExcludeStateCodesDoNotMatchForeignLocations(t *testing.T) {
	// Two-letter US state codes must never fall through to word matching on
	// foreign places whose text contains matching tokens (ISO country codes,
	// Australian states, or prepositions like "de" / "in").
	for _, tc := range []struct {
		state string
		loc   string
	}{
		{"DE", "Berlin, DE"},
		{"DE", "Rio de Janeiro, Brazil"},
		{"CA", "Toronto, CA"},
		{"WA", "Perth, WA"},
		{"IN", "Mumbai, IN"},
		{"IN", "Bengaluru, IN"},
		{"CO", "Bogota, CO"},
		{"GA", "Tbilisi, Georgia"},
	} {
		t.Run("locations/"+tc.state+"/"+tc.loc, func(t *testing.T) {
			x := Exclude{Locations: []string{tc.state}}
			if why, dropped := x.Match(posting.Posting{Location: tc.loc}); dropped {
				t.Errorf("Exclude{Locations: [%q]}.Match(%q) = (%q, true), want no match", tc.state, tc.loc, why)
			}
		})
		t.Run("only_locations/"+tc.state+"/"+tc.loc, func(t *testing.T) {
			x := Exclude{OnlyLocations: []string{tc.state}}
			if why, dropped := x.Match(posting.Posting{Location: tc.loc}); !dropped {
				t.Errorf("Exclude{OnlyLocations: [%q]}.Match(%q) = (%q, false), want drop", tc.state, tc.loc, why)
			}
		})
	}

	// Full country name "Georgia" still matches non-US Georgia ("Tbilisi, Georgia")
	// as well as the US state ("Atlanta, GA"), while bare ambiguous "Georgia"
	// does not match under exclude.locations.
	exclGeorgia := Exclude{Locations: []string{"Georgia"}}
	if why, dropped := exclGeorgia.Match(posting.Posting{Location: "Tbilisi, Georgia"}); !dropped || why != `location matches "Georgia"` {
		t.Errorf("Exclude{Locations: [Georgia]}.Match(Tbilisi, Georgia) = (%q, %v), want match", why, dropped)
	}
	if why, dropped := exclGeorgia.Match(posting.Posting{Location: "Atlanta, GA"}); !dropped || why != `location matches "Georgia"` {
		t.Errorf("Exclude{Locations: [Georgia]}.Match(Atlanta, GA) = (%q, %v), want match", why, dropped)
	}
	onlyGeorgia := Exclude{OnlyLocations: []string{"Georgia"}}
	if why, dropped := onlyGeorgia.Match(posting.Posting{Location: "Tbilisi, Georgia"}); dropped {
		t.Errorf("Exclude{OnlyLocations: [Georgia]}.Match(Tbilisi, Georgia) = (%q, true), want keep", why)
	}
}
