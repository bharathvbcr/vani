package config

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestOnlyLocationsUSReadsTheGazetteer: an entry naming the US keeps every
// place location.PlaceInUS reads as the US, not only places whose state Parse
// found. Before, "San Francisco" and "US, CA, Santa Clara" were dropped.
func TestOnlyLocationsUSReadsTheGazetteer(t *testing.T) {
	x := Exclude{OnlyLocations: []string{"United States"}}
	for _, c := range []struct {
		loc    string
		remote bool
		drop   bool
	}{
		{"San Francisco", false, false},
		{"SF Office", true, false},
		{"New York City", false, false},
		{"US, CA, Santa Clara; US, TX, Austin", false, false},
		{"California - Palo Alto", false, false},
		{"Mountain View, California (HQ)", false, false},
		{"Watertown, MA USA", false, false},
		{"New York, London, Singapore", false, false},
		{"US locations", false, false},
		{"Remote - US", true, false},
		{"Remote (world)", false, false},
		{"Remote - Anywhere", true, false},
		{"Remote - North America", true, false},
		{"BLANK,BLANK,Multiple Locations", false, false},
		{"Remote - EMEA", true, true},
		{"London", false, true},
		{"Remote - India", true, true},
		{"San Jose, Costa Rica", true, true},
		{"Madrid, MD, Spain", false, true},
		{"Vancouver, BC", false, true},
		{"Cambridge, UK", false, true},
	} {
		_, got := x.Match(posting.Posting{Location: c.loc, Remote: c.remote})
		if got != c.drop {
			t.Errorf("only_locations [United States] on %q (remote %v): dropped %v, want %v", c.loc, c.remote, got, c.drop)
		}
	}
}

// TestOnlyLocationsAmbiguous: a bare name as likely US as foreign, or a region
// that takes in the US, is kept and counted as not judged (location_unreadable),
// never dropped. A place beside it that matches decides as before.
func TestOnlyLocationsAmbiguous(t *testing.T) {
	x := Exclude{OnlyLocations: []string{"United States"}}
	for _, loc := range []string{"Cambridge", "Portland", "Vancouver", "North America", "Americas or APAC"} {
		p := posting.Posting{Location: loc}
		if _, dropped := x.Match(p); dropped {
			t.Errorf("%q dropped; an ambiguous place is kept", loc)
		}
		if !x.LocationUnreadable(p) {
			t.Errorf("%q kept but not counted as unread", loc)
		}
	}
	p := posting.Posting{Location: "Cambridge; Austin, TX"}
	if _, dropped := x.Match(p); dropped || x.LocationUnreadable(p) {
		t.Errorf("Cambridge beside Austin: dropped %v, unread %v; want kept and judged", dropped, x.LocationUnreadable(p))
	}
	// exclude.locations is untouched by ambiguity: it drops only when every
	// option matches, and an ambiguous place matches no entry.
	l := Exclude{Locations: []string{"United Kingdom"}}
	if _, dropped := l.Match(posting.Posting{Location: "Cambridge"}); dropped {
		t.Error("exclude.locations [United Kingdom] dropped a bare Cambridge")
	}
}

// TestExcludeLocationsUSAgreesWithOnly: exclude.locations ["United States"]
// reads the same US places as only_locations does, so the two lists cannot
// disagree about a place.
func TestExcludeLocationsUSAgreesWithOnly(t *testing.T) {
	ex := Exclude{Locations: []string{"United States"}}
	for _, loc := range []string{"San Francisco", "US, CA, Santa Clara", "California - Palo Alto"} {
		if _, dropped := ex.Match(posting.Posting{Location: loc}); !dropped {
			t.Errorf("exclude.locations [United States] kept %q, a US place", loc)
		}
	}
	if _, dropped := ex.Match(posting.Posting{Location: "San Francisco; London"}); dropped {
		t.Error("exclude.locations [United States] dropped a role also listed in London")
	}
	if _, dropped := ex.Match(posting.Posting{Location: "Remote - Anywhere", Remote: true}); dropped {
		t.Error("exclude.locations [United States] dropped a worldwide remote role")
	}
}

func TestExcludeUSAliasesSymmetry(t *testing.T) {
	aliases := []string{
		"U.S.",
		"U.S.A.",
		"United States of America",
		"America",
		"US",
		"USA",
		"United States",
	}
	for _, alias := range aliases {
		t.Run(alias, func(t *testing.T) {
			only := Exclude{OnlyLocations: []string{alias}}
			for _, tc := range []struct {
				loc    string
				remote bool
				drop   bool
			}{
				{"San Francisco", false, false},
				{"Austin, TX", false, false},
				{"Remote (US)", true, false},
				{"Remote - Anywhere", true, false},
				{"Remote - North America", true, false},
				{"Remote - Americas", true, false},
				{"London, UK", false, true},
				{"Remote (UK)", true, true},
				{"Remote (Canada)", true, true},
			} {
				p := posting.Posting{Location: tc.loc, Remote: tc.remote}
				if _, dropped := only.Match(p); dropped != tc.drop {
					t.Errorf("only_locations [%s] on %q (remote=%v): dropped %v, want %v", alias, tc.loc, tc.remote, dropped, tc.drop)
				}
				if !tc.drop && only.LocationUnreadable(p) {
					t.Errorf("only_locations [%s] on %q (remote=%v): marked unreadable, want judged", alias, tc.loc, tc.remote)
				}
			}

			ex := Exclude{Locations: []string{alias}}
			for _, tc := range []struct {
				loc    string
				remote bool
				drop   bool
			}{
				{"San Francisco", false, true},
				{"Austin, TX", false, true},
				{"Remote (US)", true, true},
				{"Remote - Anywhere", true, false},
				{"Remote - North America", true, false},
				{"Remote - Americas", true, false},
				{"Remote (US, Canada)", true, false},
				{"London, UK", false, false},
			} {
				p := posting.Posting{Location: tc.loc, Remote: tc.remote}
				if _, dropped := ex.Match(p); dropped != tc.drop {
					t.Errorf("exclude.locations [%s] on %q (remote=%v): dropped %v, want %v", alias, tc.loc, tc.remote, dropped, tc.drop)
				}
			}
		})
	}
}

func TestExcludeUKAliasesSymmetry(t *testing.T) {
	aliases := []string{
		"UK",
		"U.K.",
		"United Kingdom",
		"The UK",
		"The United Kingdom",
		"Great Britain",
		"Britain",
		"GB",
	}
	for _, alias := range aliases {
		t.Run(alias, func(t *testing.T) {
			only := Exclude{OnlyLocations: []string{alias}}
			for _, tc := range []struct {
				loc    string
				remote bool
				drop   bool
			}{
				{"London, United Kingdom", false, false},
				{"London, UK", false, false},
				{"London", false, false},
				{"Edinburgh, Scotland", false, false},
				{"Remote (UK)", true, false},
				{"Remote - United Kingdom", true, false},
				{"Remote - Great Britain", true, false},
				{"Remote (US, UK)", true, false},
				{"Austin, TX", false, true},
				{"Remote (US)", true, true},
				{"Remote (Canada)", true, true},
			} {
				p := posting.Posting{Location: tc.loc, Remote: tc.remote}
				if _, dropped := only.Match(p); dropped != tc.drop {
					t.Errorf("only_locations [%s] on %q (remote=%v): dropped %v, want %v", alias, tc.loc, tc.remote, dropped, tc.drop)
				}
			}

			ex := Exclude{Locations: []string{alias}}
			for _, tc := range []struct {
				loc    string
				remote bool
				drop   bool
			}{
				{"London, United Kingdom", false, true},
				{"London, UK", false, true},
				{"London", false, true},
				{"Edinburgh, Scotland", false, true},
				{"Remote (UK)", true, true},
				{"Remote - United Kingdom", true, true},
				{"Remote - Great Britain", true, true},
				{"Remote (US, UK)", true, false},
				{"Austin, TX", false, false},
				{"Remote (US)", true, false},
			} {
				p := posting.Posting{Location: tc.loc, Remote: tc.remote}
				if _, dropped := ex.Match(p); dropped != tc.drop {
					t.Errorf("exclude.locations [%s] on %q (remote=%v): dropped %v, want %v", alias, tc.loc, tc.remote, dropped, tc.drop)
				}
			}
		})
	}

	// "England" is excluded from namesUK so it does not match Scotland.
	engOnly := Exclude{OnlyLocations: []string{"England"}}
	if _, dropped := engOnly.Match(posting.Posting{Location: "Edinburgh, Scotland"}); !dropped {
		t.Error(`only_locations ["England"] kept "Edinburgh, Scotland"`)
	}
	engEx := Exclude{Locations: []string{"England"}}
	if _, dropped := engEx.Match(posting.Posting{Location: "Edinburgh, Scotland"}); dropped {
		t.Error(`exclude.locations ["England"] dropped "Edinburgh, Scotland"`)
	}
	// UK aliases do not match "New England".
	ukEx := Exclude{Locations: []string{"UK"}}
	if _, dropped := ukEx.Match(posting.Posting{Location: "New England"}); dropped {
		t.Error(`exclude.locations ["UK"] dropped "New England"`)
	}
}

func TestExcludeUSStateRemoteMatching(t *testing.T) {
	states := []string{"TX", "Texas", "CA", "California", "Washington"}
	for _, st := range states {
		t.Run(st, func(t *testing.T) {
			only := Exclude{OnlyLocations: []string{st}}
			for _, tc := range []struct {
				loc    string
				remote bool
				drop   bool
			}{
				{"Remote (US)", true, false},
				{"Remote - Anywhere", true, false},
				{"Remote - North America", true, false},
				{"Remote - Americas", true, false},
				{"Remote (US, Canada)", true, false},
				{"Remote (UK)", true, true},
				{"Remote (Europe)", true, true},
				{"Remote (EMEA)", true, true},
			} {
				p := posting.Posting{Location: tc.loc, Remote: tc.remote}
				if _, dropped := only.Match(p); dropped != tc.drop {
					t.Errorf("only_locations [%s] on %q (remote=%v): dropped %v, want %v", st, tc.loc, tc.remote, dropped, tc.drop)
				}
				if !tc.drop && only.LocationUnreadable(p) {
					t.Errorf("only_locations [%s] on %q (remote=%v): marked unreadable, want judged", st, tc.loc, tc.remote)
				}
			}

			// exclude.locations (all == true) must not drop US-wide or worldwide remote roles.
			ex := Exclude{Locations: []string{st}}
			for _, loc := range []string{"Remote (US)", "Remote - Anywhere", "Remote - North America"} {
				p := posting.Posting{Location: loc, Remote: true}
				if _, dropped := ex.Match(p); dropped {
					t.Errorf("exclude.locations [%s] dropped %q", st, loc)
				}
			}
		})
	}

	// onlyUnjudged marks "Austin; Remote (US)" as judged when only_locations is ["TX"].
	txOnly := Exclude{OnlyLocations: []string{"TX"}}
	p := posting.Posting{Location: "Austin; Remote (US)", Remote: true}
	if _, dropped := txOnly.Match(p); dropped {
		t.Error(`only_locations ["TX"] dropped "Austin; Remote (US)"`)
	}
	if txOnly.LocationUnreadable(p) {
		t.Error(`only_locations ["TX"] marked "Austin; Remote (US)" unreadable, want judged`)
	}

	// City-only entries stay unchanged on scoped remote roles.
	sfOnly := Exclude{OnlyLocations: []string{"San Francisco"}}
	for _, loc := range []string{"Remote (US)", "Remote - Anywhere", "Remote - North America"} {
		if _, dropped := sfOnly.Match(posting.Posting{Location: loc, Remote: true}); !dropped {
			t.Errorf(`only_locations ["San Francisco"] kept %q, want dropped`, loc)
		}
	}
}

func TestExcludeNormalizedAdversarial(t *testing.T) {
	// "Remote - outside US" must never match US aliases.
	for _, alias := range []string{"US", "U.S.", "U.S.A.", "United States of America", "America"} {
		p := posting.Posting{Location: "Remote - outside US", Remote: true}
		only := Exclude{OnlyLocations: []string{alias}}
		if _, dropped := only.Match(p); !dropped {
			t.Errorf("only_locations [%s] kept %q", alias, p.Location)
		}
		ex := Exclude{Locations: []string{alias}}
		if _, dropped := ex.Match(p); dropped {
			t.Errorf("exclude.locations [%s] dropped %q", alias, p.Location)
		}
	}

	// "Remote (Canada)" with ["CA"] must not treat "CA" (California) as Canada.
	caOnly := Exclude{OnlyLocations: []string{"CA"}}
	if _, dropped := caOnly.Match(posting.Posting{Location: "Remote (Canada)", Remote: true}); !dropped {
		t.Error(`only_locations ["CA"] kept "Remote (Canada)"`)
	}
	caEx := Exclude{Locations: []string{"CA"}}
	if _, dropped := caEx.Match(posting.Posting{Location: "Remote (Canada)", Remote: true}); dropped {
		t.Error(`exclude.locations ["CA"] dropped "Remote (Canada)"`)
	}

	// "Cambridge" ambiguity: kept and unreadable under only_locations, never dropped by exclude.locations.
	for _, alias := range []string{"U.S.", "America", "UK", "Great Britain", "GB"} {
		p := posting.Posting{Location: "Cambridge"}
		only := Exclude{OnlyLocations: []string{alias}}
		if _, dropped := only.Match(p); dropped {
			t.Errorf("only_locations [%s] dropped ambiguous %q", alias, p.Location)
		}
		if !only.LocationUnreadable(p) {
			t.Errorf("only_locations [%s] on %q: expected unreadable", alias, p.Location)
		}
		ex := Exclude{Locations: []string{alias}}
		if _, dropped := ex.Match(p); dropped {
			t.Errorf("exclude.locations [%s] dropped ambiguous %q", alias, p.Location)
		}
	}

	// Empty and whitespace inputs never panic and never falsely match.
	for _, entries := range [][]string{{""}, {"   "}, {"", "U.S."}, {"   ", "UK"}} {
		for _, loc := range []string{"", "   "} {
			p := posting.Posting{Location: loc}
			only := Exclude{OnlyLocations: entries}
			if _, dropped := only.Match(p); dropped {
				t.Errorf("only_locations %q dropped blank %q", entries, loc)
			}
			if !only.LocationUnreadable(p) {
				t.Errorf("only_locations %q on blank %q: expected unreadable", entries, loc)
			}
			ex := Exclude{Locations: entries}
			if _, dropped := ex.Match(p); dropped {
				t.Errorf("exclude.locations %q dropped blank %q", entries, loc)
			}
		}
	}

	// Duplicate folded entries are caught by validation and behave stably in Match.
	for _, dup := range [][]string{{"U.S.", "u s"}, {"U.K.", "u k"}, {"TX", " tx "}} {
		cfg := Default()
		cfg.Exclude = Exclude{OnlyLocations: dup}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Errorf("Validate(%q) = %v, want duplicate error", dup, err)
		}
		if _, dropped := cfg.Exclude.Match(posting.Posting{Location: "Remote (US)", Remote: true}); dup[0] == "U.K." && !dropped {
			t.Errorf("only_locations %q kept Remote (US)", dup)
		}
	}

	// Oversized location strings remain bounded and deterministic.
	bigUS := strings.Repeat("Remote (US); ", 1000)
	bigUK := strings.Repeat("London, UK; ", 1000)
	if _, dropped := (Exclude{OnlyLocations: []string{"TX"}}).Match(posting.Posting{Location: bigUS, Remote: true}); dropped {
		t.Error(`only_locations ["TX"] dropped oversized Remote (US) string`)
	}
	if _, dropped := (Exclude{OnlyLocations: []string{"Great Britain"}}).Match(posting.Posting{Location: bigUK}); dropped {
		t.Error(`only_locations ["Great Britain"] dropped oversized London, UK string`)
	}
}
