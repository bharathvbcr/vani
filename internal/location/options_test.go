package location

import (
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

func TestPlaceOptionsNeedsCountry(t *testing.T) {
	parsed := func(raw string) []Option {
		loc := Parse(raw, false)
		var out []Option
		for _, p := range loc.Places {
			out = append(out, PlaceOptions(p)...)
		}
		return out
	}

	for _, tc := range []struct {
		name             string
		opts             []Option
		wantNeedsCountry bool
		wantVerdict      Verdict
	}{
		// Country-dependent: bare cities, 2-letter codes, colliding state/country names, regions without country.
		{"bare foreign city London", parsed("London"), true, VerdictNotUS},
		{"bare foreign city Dublin", parsed("Dublin"), true, VerdictNotUS},
		{"bare foreign city Toronto", parsed("Toronto"), true, VerdictNotUS},
		{"bare unknown city Smalltown", parsed("Smalltown"), true, VerdictNotUS},
		{"bare US city Austin", parsed("Austin"), true, VerdictUS},
		{"bare ambiguous city Cambridge", parsed("Cambridge"), true, VerdictAmbiguous},
		{"colliding ISO/USPS code Mysore IN", parsed("Mysore, IN"), true, VerdictUS},
		{"colliding subdivision/USPS code Madrid MD", parsed("Madrid, MD"), true, VerdictUS},
		{"colliding state code Athens GA", parsed("Athens, GA"), true, VerdictUS},
		{"2-letter USPS code Austin TX", parsed("Austin, TX"), true, VerdictUS},
		{"resolved colliding code Berlin DE", parsed("Berlin, DE"), true, VerdictNotUS},
		{"resolved colliding code Bangalore IN", parsed("Bangalore, IN"), true, VerdictNotUS},
		{"resolved colliding state name Tbilisi Georgia", parsed("Tbilisi, Georgia"), true, VerdictNotUS},
		{"colliding full state name Smallville Georgia", PlaceOptions(Place{Area: "Smallville", Region: "Georgia"}), true, VerdictUS},
		{"region without country Europe", parsed("Europe"), true, VerdictNotUS},
		{"city with region without country Munich Europe", parsed("Munich, Europe"), true, VerdictNotUS},

		// Country-stable: unambiguous foreign regions, explicit countries, explicit US tokens, non-colliding strong US state names.
		{"foreign region Toronto Ontario", parsed("Toronto, Ontario"), false, VerdictNotUS},
		{"foreign region Karachi Sindh", parsed("Karachi, Sindh"), false, VerdictNotUS},
		{"Canadian province code Toronto ON", parsed("Toronto, ON"), false, VerdictNotUS},
		{"foreign region Hyderabad Telangana", parsed("Hyderabad, Telangana"), false, VerdictNotUS},
		{"foreign region Munich Bavaria", parsed("Munich, Bavaria"), false, VerdictNotUS},
		{"explicit country London UK", parsed("London, United Kingdom"), false, VerdictNotUS},
		{"explicit ISO code Paris FR", parsed("Paris, FR"), false, VerdictNotUS},
		{"explicit ISO3 code Pune IND", parsed("Pune, IND"), false, VerdictNotUS},
		{"explicit country Georgia (Country)", parsed("Georgia (Country)"), false, VerdictNotUS},
		{"explicit US token Austin United States", parsed("Austin, United States"), false, VerdictUS},
		{"explicit US token Seattle US", parsed("Seattle, US"), false, VerdictUS},
		{"explicit US token United States", parsed("United States"), false, VerdictUS},
		{"non-colliding strong US state name Austin Texas", PlaceOptions(Place{Area: "Austin", Region: "Texas"}), false, VerdictUS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.opts) != 1 {
				t.Fatalf("got %d options (%+v), want 1", len(tc.opts), tc.opts)
			}
			got := tc.opts[0]
			if got.NeedsCountry != tc.wantNeedsCountry {
				t.Errorf("NeedsCountry = %v, want %v (option: %+v)", got.NeedsCountry, tc.wantNeedsCountry, got)
			}
			if got.Verdict != tc.wantVerdict {
				t.Errorf("Verdict = %v, want %v (option: %+v)", got.Verdict, tc.wantVerdict, got)
			}
		})
	}
}

// Property test: whenever an option has NeedsCountry == false, appending a
// trailing country (", United States", ", India", ", United Kingdom") must not
// flip that option's Verdict between VerdictNotUS and VerdictUS.
func TestNeedsCountryFalseVerdictStable(t *testing.T) {
	inputs := []string{
		"Toronto, Ontario",
		"Karachi, Sindh",
		"Toronto, ON",
		"Vancouver, BC",
		"Montreal, Quebec",
		"Hyderabad, Telangana",
		"Bengaluru, Karnataka",
		"Munich, Bavaria",
		"Edinburgh, Scotland",
		"London, United Kingdom",
		"London, UK",
		"Paris, FR",
		"Paris, Île-de-France",
		"Pune, IND",
		"Berlin, Germany",
		"Tokyo, Japan",
		"Sydney, New South Wales",
		"Dublin, County Dublin",
		"Austin, United States",
		"New York, US",
		"United States",
		"London",
		"Dublin",
		"Smalltown",
		"Mysore, IN",
		"Madrid, MD",
		"Tbilisi, Georgia",
		"Berlin, DE",
		"Austin, TX",
		"Athens, GA",
	}
	suffixes := []string{", United States", ", India", ", United Kingdom"}

	firstOption := func(raw string) (Option, bool) {
		loc := Parse(raw, false)
		for _, p := range loc.Places {
			if opts := PlaceOptions(p); len(opts) > 0 {
				return opts[0], true
			}
		}
		return Option{}, false
	}

	stableCount := 0
	for _, in := range inputs {
		base, ok := firstOption(in)
		if !ok || base.NeedsCountry {
			continue
		}
		stableCount++
		for _, suf := range suffixes {
			withCountry, ok := firstOption(in + suf)
			if !ok {
				t.Fatalf("%q + %q produced no option", in, suf)
			}
			flipped := (base.Verdict == VerdictNotUS && withCountry.Verdict == VerdictUS) ||
				(base.Verdict == VerdictUS && withCountry.Verdict == VerdictNotUS)
			if flipped {
				t.Errorf("NeedsCountry==false option %q (%v) flipped verdict with %q to %v (option: %+v)",
					in, base.Verdict, suf, withCountry.Verdict, withCountry)
			}
		}
	}
	if stableCount == 0 {
		t.Fatal("expected at least one NeedsCountry==false test case")
	}
}

