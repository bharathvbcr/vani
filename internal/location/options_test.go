package location

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// PlaceOptions is exported and jobview builds Places from stored rows, so it
// bounds its own input: an oversized or hostile place is read in bounded time
// and never yields more options than maxOptionParts.
func TestPlaceOptionsBounded(t *testing.T) {
	for _, p := range []Place{
		{Area: strings.Repeat("Austin, ", 5000) + "Houston"},
		{Area: strings.Repeat("-", 200000)},
		{Area: strings.Repeat("not ", 50000) + "US"},
		{Area: strings.Repeat("San Francisco ", 100000)},
		{Region: strings.Repeat("Ontario, Canada, US, ", 20000)},
		{Area: strings.Repeat("\x00�", 100000)},
		{Area: "Austin", State: strings.Repeat("TX", 1000)},
	} {
		start := time.Now()
		opts := PlaceOptions(p)
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("place of %d bytes took %v", len(p.Area)+len(p.Region), d)
		}
		if len(opts) > maxOptionParts+1 {
			t.Errorf("place of %d bytes gave %d options; at most %d", len(p.Area)+len(p.Region), len(opts), maxOptionParts+1)
		}
		for _, o := range opts {
			if len(o.State) > 2 {
				t.Errorf("option state %q is not a USPS code", o.State)
			}
		}
	}
}

func TestPlaceOptionsZeroAndEmpty(t *testing.T) {
	if got := PlaceOptions(Place{}); got != nil {
		t.Errorf("zero place: %+v, want none", got)
	}
	if got := PlaceOptions(Place{Area: " , ,, "}); got != nil {
		t.Errorf("only separators: %+v, want none", got)
	}
	// Only office words: a place, but nothing to judge.
	got := PlaceOptions(Place{Area: "HQ"})
	if len(got) != 1 || got[0].Verdict != VerdictAmbiguous {
		t.Errorf("HQ: %+v, want one ambiguous option", got)
	}
	if PlaceInUS(Place{}) || AmbiguousPlace(Place{}) {
		t.Error("the zero place is neither US nor ambiguous")
	}
}

// A state code the place itself carries is trusted only when it is one.
func TestPlaceOptionsForeignShapedState(t *testing.T) {
	if !PlaceInUS(Place{Area: "Austin", State: "TX"}) {
		t.Error("Austin, TX not US")
	}
	if PlaceInUS(Place{Area: "Toronto", State: "ONTARIO"}) {
		t.Error("a state that is not a USPS code read as US")
	}
}

// Unicode names read as names: case-less scripts are places, not notes.
func TestPlaceOptionsUnicode(t *testing.T) {
	for _, c := range []struct {
		in   string
		want Verdict
	}{
		{"東京", VerdictNotUS},
		{"Москва", VerdictNotUS},
		{"São Paulo", VerdictNotUS},
		{"Zürich", VerdictNotUS},
		{"San Francisco", VerdictUS},
	} {
		opts := PlaceOptions(Place{Area: c.in})
		if len(opts) != 1 || opts[0].Verdict != c.want {
			t.Errorf("%q: %+v, want one %v option", c.in, opts, c.want)
		}
	}
}

func TestPlaceOptionsCollidingISOCodes(t *testing.T) {
	for _, tc := range []struct {
		raw         string
		wantState   string
		wantInUS    bool
		wantCountry string
		wantOpts    int
	}{
		{"Halifax, Nova Scotia, CA", "", false, "Canada", 1},
		{"Halifax, NS, CA", "", false, "Canada", 1},
		{"Halifax, Nova Scotia, CA (HQ)", "", false, "Canada", 1},
		{"Jaipur, Rajasthan, IN", "", false, "India", 1},
		{"Dresden, Saxony, DE", "", false, "Germany", 1},
		{"CA-NS-Halifax", "", false, "Canada", 1},
		{"CA-Nova Scotia-Halifax", "", false, "Canada", 1},
		{"DE-Saxony-Dresden", "", false, "Germany", 1},
		{"IN-Rajasthan-Jaipur", "", false, "India", 1},
		{"Ontario, CA", "CA", true, "United States", 1},
		{"Ontario, CA (HQ)", "", true, "United States", 1},
		{"Smallville, DE", "DE", true, "United States", 1},
		{"Berlin, DE, USA", "DE", true, "United States", 1},
		{"Halifax, Nova Scotia, CA, USA", "CA", true, "United States", 1},
		{"Lebanon, NH", "NH", true, "United States", 1},
		{"Peru, IN", "IN", true, "United States", 1},
		{"Victoria, TX", "TX", true, "United States", 1},
		{"San Francisco, CA, Canada", "", true, "United States", 2},
		{"San Francisco, CA (Remote - Canada OK)", "", true, "United States", 2},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			loc := Parse(tc.raw, false)
			if len(loc.Places) != 1 {
				t.Fatalf("Parse(%q) = %+v, want 1 place", tc.raw, loc.Places)
			}
			p := loc.Places[0]
			if p.State != tc.wantState {
				t.Errorf("Parse(%q).Places[0].State = %q, want %q", tc.raw, p.State, tc.wantState)
			}
			if got := PlaceInUS(p); got != tc.wantInUS {
				t.Errorf("PlaceInUS(%+v) = %v, want %v", p, got, tc.wantInUS)
			}
			opts := PlaceOptions(p)
			if len(opts) != tc.wantOpts {
				t.Errorf("PlaceOptions(%+v) = %+v, want %d options", p, opts, tc.wantOpts)
			}
			if len(opts) > 0 && opts[0].Country != tc.wantCountry {
				t.Errorf("PlaceOptions(%+v)[0].Country = %q, want %q", p, opts[0].Country, tc.wantCountry)
			}
		})
	}
	// Stored Place rebuilt from ledger with Region carrying region + colliding code.
	stored := Place{Area: "Halifax", Region: "Nova Scotia, CA"}
	opts := PlaceOptions(stored)
	if len(opts) != 1 || opts[0].Verdict != VerdictNotUS || opts[0].Country != "Canada" {
		t.Errorf("PlaceOptions(%+v) = %+v, want single Canada option", stored, opts)
	}
}

// Ports #485's US-side cases under #473's design: a multi-part US place ending
// in a colliding code keeps its state, and a US city or token before the code
// is not flipped by a trailing country.
func TestCollidingCodeKeepsMultiPartUSPlaces(t *testing.T) {
	for _, tc := range []struct{ raw, state string }{
		{"Downtown, San Jose, CA", "CA"},
		{"Building 5, Newark, DE", "DE"},
		{"Downtown, San Jose, CA, USA", "CA"},
		{"Downtown, San Jose, California", "CA"},
		{"Ontario, CA", "CA"},
		{"Smallville, DE", "DE"},
		// Parse leaves State empty here (main's behaviour); PlaceOptions reads US.
		{"San Francisco, CA, Canada", ""},
		{"San Francisco, CA (Remote - Canada OK)", ""},
		{"US, CA, Ontario", "CA"},
	} {
		loc := Parse(tc.raw, false)
		if len(loc.Places) != 1 {
			t.Fatalf("Parse(%q) = %+v, want 1 place", tc.raw, loc.Places)
		}
		if !PlaceInUS(loc.Places[0]) {
			t.Errorf("PlaceInUS(%q) = false, want true", tc.raw)
		}
		if tc.state == "" {
			continue
		}
		if got := loc.States(); !slices.Equal(got, []string{tc.state}) {
			t.Errorf("States(%q) = %v, want [%s]", tc.raw, got, tc.state)
		}
	}
}

func TestPlaceOptionsHyphenatedUSStates(t *testing.T) {
	for _, tc := range []struct {
		raw       string
		wantState string
	}{
		{"US-OR-Portland (HQ)", "OR"},
		{"US-OH-Columbus-1", "OH"},
		{"US-IL-Springfield (HQ)", "IL"},
		{"US-NC-Winston-Salem (HQ)", "NC"},
		{"USA-Colorado-Fort Collins", "CO"},
		{"USA-Colorado-Fort Collins-4380 Ziegler Road", "CO"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			loc := Parse(tc.raw, false)
			if len(loc.Places) != 1 {
				t.Fatalf("Parse(%q) = %+v, want 1 place", tc.raw, loc.Places)
			}
			for _, p := range []Place{loc.Places[0], {Area: tc.raw}} {
				opts := PlaceOptions(p)
				if len(opts) != 1 {
					t.Fatalf("PlaceOptions(%+v) = %+v, want 1 option", p, opts)
				}
				if opts[0].Verdict != VerdictUS || opts[0].Country != "United States" || opts[0].State != tc.wantState {
					t.Errorf("PlaceOptions(%+v) = %+v, want VerdictUS / United States / %q", p, opts[0], tc.wantState)
				}
			}
		})
	}

	// Non-state suffixes after US- fall through to namesUS as kindUS with empty State.
	for _, raw := range []string{"US-Remote", "US-San Francisco", "US-REM"} {
		t.Run("non-state/"+raw, func(t *testing.T) {
			opts := PlaceOptions(Place{Area: raw})
			if len(opts) != 1 || opts[0].Verdict != VerdictUS || opts[0].Country != "United States" || opts[0].State != "" {
				t.Errorf("PlaceOptions(%q) = %+v, want VerdictUS / United States / empty state", raw, opts)
			}
		})
	}

	// US-GA- beside a foreign place keeps US backing and is not downgraded to VerdictAmbiguous.
	for _, raw := range []string{
		"London, US-GA-Atlanta (HQ)",
		"London, UK, US-GA-Columbus-1",
		"Tbilisi, US-GA-Atlanta (HQ)",
	} {
		t.Run("ga-backed/"+raw, func(t *testing.T) {
			opts := PlaceOptions(Place{Area: raw})
			if len(opts) != 2 {
				t.Fatalf("PlaceOptions(%q) = %+v, want 2 options", raw, opts)
			}
			if opts[0].Verdict != VerdictNotUS {
				t.Errorf("PlaceOptions(%q)[0] = %+v, want VerdictNotUS", raw, opts[0])
			}
			if opts[1].Verdict != VerdictUS || opts[1].Country != "United States" || opts[1].State != "GA" {
				t.Errorf("PlaceOptions(%q)[1] = %+v, want VerdictUS / United States / GA", raw, opts[1])
			}
		})
	}
}

// A hyphenated state that names its own city is that city's place, not a
// qualifier of the city before it; one that names no city still qualifies it.
func TestPlaceOptionsHyphenatedStateNamingAnotherCity(t *testing.T) {
	for _, tc := range []struct {
		raw    string
		states []string // each option's State, in order
	}{
		{"Seattle, US-OR-Portland", []string{"", "OR"}},
		{"Seattle, Chicago-IL-W Adams Street", []string{"", "IL"}},
		{"Portland, US-OR-Portland", []string{"OR"}},
		{"Seattle, US-OR", []string{"OR"}},
		// A hyphenated city name is the whole city, not its first word (PR
		// #636 round 3): Winston-Salem's own form attaches NC to it.
		{"Winston-Salem, US-NC-Winston-Salem", []string{"NC"}},
		{"Winston-Salem, US-NC-Winston-Salem (HQ)", []string{"NC"}},
		{"Winston-Salem, Winston-Salem-NC", []string{"NC"}},
		{"Seattle, US-NC-Winston-Salem", []string{"", "NC"}},
		{"Seattle, Winston-Salem-NC", []string{"", "NC"}},
		{"Columbus, US-OH-Columbus-1", []string{"OH"}},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			opts := PlaceOptions(Place{Area: tc.raw})
			var got []string
			for _, o := range opts {
				got = append(got, o.State)
				if o.Verdict != VerdictUS {
					t.Errorf("option %+v: verdict %v, want US", o, o.Verdict)
				}
			}
			if !slices.Equal(got, tc.states) {
				t.Fatalf("PlaceOptions(%q) = %+v, want states %q", tc.raw, opts, tc.states)
			}
		})
	}
}

// "Atlanta-GA-USA" after a foreign city is still Atlanta in the US: the USA
// token backs the state, so the foreign city does not make GA the country.
func TestPlaceOptionsHyphenatedStateWithTrailingUSA(t *testing.T) {
	opts := PlaceOptions(Place{Area: "Tbilisi, Atlanta-GA-USA"})
	var us bool
	for _, o := range opts {
		if o.Verdict == VerdictUS && o.State == "GA" && o.Country == "United States" {
			us = true
		}
	}
	if !us {
		t.Fatalf("PlaceOptions = %+v, want an Atlanta, GA, US option", opts)
	}
}

func TestPlaceOptionsAustralianWASA(t *testing.T) {
	for _, tc := range []struct {
		raw         string
		wantState   string
		wantInUS    bool
		wantCountry string
		wantOpts    int
	}{
		{"Perth, WA", "", false, "Australia", 1},
		{"Perth WA", "", false, "Australia", 1},
		{"Perth, WA, Australia", "", false, "Australia", 1},
		{"Perth, WA (HQ)", "", false, "Australia", 1},
		{"Subiaco, Western Australia, WA", "", false, "Australia", 1},
		{"Adelaide, SA", "", false, "Australia", 1},
		{"Adelaide SA", "", false, "Australia", 1},
		{"Adelaide, SA, Australia", "", false, "Australia", 1},
		{"Adelaide, SA (HQ)", "", false, "Australia", 1},
		{"Seattle, WA", "WA", true, "United States", 1},
		{"Perth, Washington", "WA", true, "United States", 1},
		{"Perth, WA, USA", "WA", true, "United States", 1},
		{"Perth, NY", "NY", true, "United States", 1},
		{"Riyadh, SA", "", false, "Saudi Arabia", 1},
		{"Remote - SA", "", false, "Saudi Arabia", 1},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			loc := Parse(tc.raw, false)
			if len(loc.Places) != 1 {
				t.Fatalf("Parse(%q) = %+v, want 1 place", tc.raw, loc.Places)
			}
			p := loc.Places[0]
			if p.State != tc.wantState {
				t.Errorf("Parse(%q).Places[0].State = %q, want %q", tc.raw, p.State, tc.wantState)
			}
			if got := PlaceInUS(p); got != tc.wantInUS {
				t.Errorf("PlaceInUS(%+v) = %v, want %v", p, got, tc.wantInUS)
			}
			opts := PlaceOptions(p)
			if len(opts) != tc.wantOpts {
				t.Errorf("PlaceOptions(%+v) = %+v, want %d options", p, opts, tc.wantOpts)
			}
			if len(opts) > 0 && opts[0].Country != tc.wantCountry {
				t.Errorf("PlaceOptions(%+v)[0].Country = %q, want %q", p, opts[0].Country, tc.wantCountry)
			}
			if got := Countries(loc); !slices.Equal(got, []string{tc.wantCountry}) {
				t.Errorf("Countries(Parse(%q)) = %q, want [%q]", tc.raw, got, tc.wantCountry)
			}
		})
	}

	// Stored Places rebuilt from ledger preserve disambiguation and US overrides.
	for _, tc := range []struct {
		name        string
		place       Place
		wantVerdict Verdict
		wantCountry string
		wantState   string
	}{
		{"stored Perth WA", Place{Area: "Perth", Region: "WA"}, VerdictNotUS, "Australia", ""},
		{"stored Perth WA USA", Place{Area: "Perth", Region: "WA, USA"}, VerdictUS, "United States", "WA"},
		{"stored Adelaide SA", Place{Area: "Adelaide", Region: "SA"}, VerdictNotUS, "Australia", ""},
		{"stored Adelaide SA Australia", Place{Area: "Adelaide", Region: "SA, Australia"}, VerdictNotUS, "Australia", ""},
		{"stored Riyadh SA", Place{Area: "Riyadh", Region: "SA"}, VerdictNotUS, "Saudi Arabia", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := PlaceOptions(tc.place)
			if len(opts) != 1 || opts[0].Verdict != tc.wantVerdict || opts[0].Country != tc.wantCountry || opts[0].State != tc.wantState {
				t.Errorf("PlaceOptions(%+v) = %+v, want single (%v, %q, %q)", tc.place, opts, tc.wantVerdict, tc.wantCountry, tc.wantState)
			}
		})
	}
}

func TestPlaceOptionsNLNTSK(t *testing.T) {
	for _, tc := range []struct {
		raw           string
		wantCountries []string
		wantOpts      int
	}{
		// Netherlands NL default
		{"Amsterdam, NL", []string{"Netherlands"}, 1},
		{"Amsterdam, NL, Netherlands", []string{"Netherlands"}, 1},
		{"Rotterdam, NL", []string{"Netherlands"}, 1},
		{"NL", []string{"Netherlands"}, 1},
		{"Remote - NL", []string{"Netherlands"}, 1},
		// Slovakia SK default
		{"Bratislava, SK", []string{"Slovakia"}, 1},
		{"SK", []string{"Slovakia"}, 1},
		{"Remote - SK", []string{"Slovakia"}, 1},
		// Canadian NL disambiguation
		{"St. John's, NL", []string{"Canada"}, 1},
		{"Saint John's, NL", []string{"Canada"}, 1},
		{"Corner Brook, NL", []string{"Canada"}, 1},
		{"Mount Pearl, NL", []string{"Canada"}, 1},
		{"St. John's, NL, CA", []string{"Canada"}, 1},
		{"Gander, NL, CA", []string{"Canada"}, 1},
		{"Gander, NL, Canada", []string{"Canada"}, 1},
		{"Gander, Newfoundland and Labrador, NL", []string{"Canada"}, 1},
		{"St. John's, NL (HQ)", []string{"Canada"}, 1},
		{"CA-NL-St. John's", []string{"Canada"}, 1},
		// Canadian SK disambiguation
		{"Saskatoon, SK", []string{"Canada"}, 1},
		{"Regina, SK", []string{"Canada"}, 1},
		{"Saskatoon, SK, CA", []string{"Canada"}, 1},
		{"Moose Jaw, SK, CA", []string{"Canada"}, 1},
		{"Moose Jaw, SK, Canada", []string{"Canada"}, 1},
		{"Moose Jaw, Saskatchewan, SK", []string{"Canada"}, 1},
		{"CA-SK-Saskatoon", []string{"Canada"}, 1},
		// Australian NT disambiguation
		{"Darwin, NT", []string{"Australia"}, 1},
		{"Darwin, NT, Australia", []string{"Australia"}, 1},
		{"Alice Springs, NT", []string{"Australia"}, 1},
		{"Palmerston, Northern Territory, NT", []string{"Australia"}, 1},
		{"Darwin, NT (HQ)", []string{"Australia"}, 1},
		// Canadian NT default
		{"Yellowknife, NT", []string{"Canada"}, 1},
		{"Yellowknife, NT, Canada", []string{"Canada"}, 1},
		{"NT", []string{"Canada"}, 1},
		// Multi-place span isolation and edge cases
		{"Yellowknife, NT, Darwin, Australia", []string{"Canada", "Australia"}, 2},
		{"Darwin, NT, Yellowknife, NT", []string{"Australia", "Canada"}, 2},
		{"Amsterdam, NL, Toronto, ON", []string{"Netherlands", "Canada"}, 2},
		{"Amsterdam, NL, Toronto, CA", []string{"Netherlands", "Canada"}, 2},
		{"NL, SK", []string{"Netherlands", "Slovakia"}, 2},
		{"Amsterdam, NL (Canada OK)", []string{"Netherlands", "Canada"}, 2},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			loc := Parse(tc.raw, false)
			if len(loc.Places) != 1 {
				t.Fatalf("Parse(%q) = %+v, want 1 place", tc.raw, loc.Places)
			}
			p := loc.Places[0]
			if p.State != "" {
				t.Errorf("Parse(%q).Places[0].State = %q, want empty", tc.raw, p.State)
			}
			if PlaceInUS(p) {
				t.Errorf("PlaceInUS(%+v) = true, want false", p)
			}
			opts := PlaceOptions(p)
			if len(opts) != tc.wantOpts {
				t.Errorf("PlaceOptions(%+v) = %+v, want %d options", p, opts, tc.wantOpts)
			}
			if got := Countries(loc); !slices.Equal(got, tc.wantCountries) {
				t.Errorf("Countries(Parse(%q)) = %q, want %q", tc.raw, got, tc.wantCountries)
			}
		})
	}

	// Stored Places rebuilt from ledger preserve NL, NT, and SK disambiguation.
	for _, tc := range []struct {
		name        string
		place       Place
		wantCountry string
	}{
		{"stored Amsterdam NL", Place{Area: "Amsterdam", Region: "NL"}, "Netherlands"},
		{"stored Rotterdam NL", Place{Area: "Rotterdam", Region: "NL"}, "Netherlands"},
		{"stored Bratislava SK", Place{Area: "Bratislava", Region: "SK"}, "Slovakia"},
		{"stored St. John's NL", Place{Area: "St. John's", Region: "NL"}, "Canada"},
		{"stored Gander NL CA", Place{Area: "Gander", Region: "NL, CA"}, "Canada"},
		{"stored Saskatoon SK", Place{Area: "Saskatoon", Region: "SK"}, "Canada"},
		{"stored Moose Jaw SK CA", Place{Area: "Moose Jaw", Region: "SK, CA"}, "Canada"},
		{"stored Darwin NT", Place{Area: "Darwin", Region: "NT"}, "Australia"},
		{"stored Darwin NT Australia", Place{Area: "Darwin", Region: "NT, Australia"}, "Australia"},
		{"stored Yellowknife NT", Place{Area: "Yellowknife", Region: "NT"}, "Canada"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := PlaceOptions(tc.place)
			if len(opts) != 1 || opts[0].Verdict != VerdictNotUS || opts[0].Country != tc.wantCountry || opts[0].State != "" {
				t.Errorf("PlaceOptions(%+v) = %+v, want single (not US, %q, \"\")", tc.place, opts, tc.wantCountry)
			}
		})
	}
}

func TestPlaceOptionsMultiOfficeCollisionScope(t *testing.T) {
	for _, tc := range []struct {
		raw           string
		wantInUS      bool
		wantCountries []string
	}{
		{"San Francisco, CA, Toronto, Canada", true, []string{"United States", "Canada"}},
		{"Toronto, San Francisco, CA", true, []string{"Canada", "United States"}},
		{"Toronto, ON, San Francisco, CA", true, []string{"Canada", "United States"}},
		{"Chicago, IL, Tel Aviv, Israel", true, []string{"United States", "Israel"}},
		{"Denver, CO, Bogota, Colombia", true, []string{"United States", "Colombia"}},
		{"Indianapolis, IN, Bangalore, India", true, []string{"United States", "India"}},
		{"Wilmington, DE, Berlin, Germany", true, []string{"United States", "Germany"}},
		{"San Francisco, CA, US, Toronto, Canada", true, []string{"United States", "Canada"}},
		// Single-place foreign and country-first forms still resolve to the foreign country.
		{"Munich, Bavaria, DE", false, []string{"Germany"}},
		{"Halifax, Nova Scotia, CA", false, []string{"Canada"}},
		{"Pune, MH, IN", false, []string{"India"}},
		{"Georgia, Tbilisi", false, []string{"Georgia"}},
		{"Georgia (Country)", false, []string{"Georgia"}},
		// Single-place US forms keep their US verdict.
		{"Ontario, CA", true, []string{"United States"}},
		{"Downtown, San Jose, CA", true, []string{"United States"}},
		{"Berlin, DE, USA", true, []string{"United States"}},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			loc := Parse(tc.raw, false)
			if got := InUS(loc); got != tc.wantInUS {
				t.Errorf("InUS(Parse(%q)) = %v, want %v (places=%+v)", tc.raw, got, tc.wantInUS, loc.Places)
			}
			if got := Countries(loc); !slices.Equal(got, tc.wantCountries) {
				t.Errorf("Countries(Parse(%q)) = %q, want %q (places=%+v)", tc.raw, got, tc.wantCountries, loc.Places)
			}
		})
	}
}
