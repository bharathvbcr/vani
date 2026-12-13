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

func TestDeferredCollidingCodeClassification(t *testing.T) {
	t.Run("foreign regions with colliding ISO-2 codes", func(t *testing.T) {
		for _, tc := range []struct {
			raw     string
			country string
			show    string
		}{
			{"Halifax, Nova Scotia, CA", "Canada", "Halifax, Nova Scotia, CA"},
			{"Jaipur, Rajasthan, IN", "India", "Jaipur, Rajasthan, IN"},
			{"Dresden, Saxony, DE", "Germany", "Dresden, Saxony, DE"},
			{"Halifax, NS, CA", "Canada", "Halifax, NS, CA"},
			{"Halifax, Nova Scotia, CA (HQ)", "Canada", "Halifax, Nova Scotia, CA, HQ"},
		} {
			loc := Parse(tc.raw, false)
			if len(loc.Places) != 1 {
				t.Fatalf("Parse(%q): got %d places %+v, want 1", tc.raw, len(loc.Places), loc.Places)
			}
			p := loc.Places[0]
			if p.State != "" {
				t.Errorf("Parse(%q): Place.State = %q, want empty (deferred to PlaceOptions)", tc.raw, p.State)
			}
			if got := p.String(); got != tc.show {
				t.Errorf("Parse(%q).Places[0].String() = %q, want %q", tc.raw, got, tc.show)
			}
			opts := PlaceOptions(p)
			if len(opts) != 1 || opts[0].Verdict != VerdictNotUS || opts[0].Country != tc.country || opts[0].State != "" {
				t.Errorf("PlaceOptions(%q) = %+v, want 1 VerdictNotUS option with country %q", tc.raw, opts, tc.country)
			}
			if PlaceInUS(p) {
				t.Errorf("PlaceInUS(%q) = true, want false", tc.raw)
			}
			if got := Countries(loc); !slices.Equal(got, []string{tc.country}) {
				t.Errorf("Countries(%q) = %v, want [%s]", tc.raw, got, tc.country)
			}
			if got := loc.States(); len(got) != 0 {
				t.Errorf("States(%q) = %v, want empty", tc.raw, got)
			}
		}
	})

	t.Run("multi-part US places with colliding codes", func(t *testing.T) {
		for _, tc := range []struct {
			raw   string
			state string
			show  string
		}{
			{"Downtown, San Jose, CA", "CA", "Downtown, San Jose, CA"},
			{"Building 5, Newark, DE", "DE", "Building 5, Newark, DE"},
		} {
			loc := Parse(tc.raw, false)
			if len(loc.Places) != 1 {
				t.Fatalf("Parse(%q): got %d places %+v, want 1", tc.raw, len(loc.Places), loc.Places)
			}
			p := loc.Places[0]
			if p.State != "" {
				t.Errorf("Parse(%q): Place.State = %q, want empty (deferred to PlaceOptions)", tc.raw, p.State)
			}
			if got := p.String(); got != tc.show {
				t.Errorf("Parse(%q).Places[0].String() = %q, want %q", tc.raw, got, tc.show)
			}
			if !PlaceInUS(p) {
				t.Errorf("PlaceInUS(%q) = false, want true", tc.raw)
			}
			if got := Countries(loc); !slices.Equal(got, []string{"United States"}) {
				t.Errorf("Countries(%q) = %v, want [United States]", tc.raw, got)
			}
			if got := loc.States(); !slices.Equal(got, []string{tc.state}) {
				t.Errorf("States(%q) = %v, want [%s]", tc.raw, got, tc.state)
			}
		}
	})

	t.Run("two-part US places and explicit US scope preserved", func(t *testing.T) {
		for _, tc := range []struct {
			raw   string
			state string
		}{
			{"Ontario, CA", "CA"},
			{"Smallville, DE", "DE"},
			{"Downtown, San Jose, CA, USA", "CA"},
			{"Downtown, San Jose, California", "CA"},
		} {
			loc := Parse(tc.raw, false)
			if len(loc.Places) != 1 || loc.Places[0].State != tc.state {
				t.Errorf("Parse(%q) = %+v, want Place.State = %q", tc.raw, loc.Places, tc.state)
			}
			if !PlaceInUS(loc.Places[0]) {
				t.Errorf("PlaceInUS(%q) = false, want true", tc.raw)
			}
			if got := loc.States(); !slices.Equal(got, []string{tc.state}) {
				t.Errorf("States(%q) = %v, want [%s]", tc.raw, got, tc.state)
			}
		}
	})

	t.Run("US city or US token before colliding code not flipped by trailing country", func(t *testing.T) {
		for _, tc := range []struct {
			raw       string
			wantState string
		}{
			{"San Francisco, CA, Canada", "CA"},
			{"San Francisco, CA (Remote - Canada OK)", "CA"},
			{"US, CA, Ontario", "CA"},
		} {
			loc := Parse(tc.raw, false)
			if len(loc.Places) != 1 {
				t.Fatalf("Parse(%q) = %+v, want 1 place", tc.raw, loc.Places)
			}
			if !PlaceInUS(loc.Places[0]) {
				t.Errorf("PlaceInUS(%q) = false, want true", tc.raw)
			}
			if got := loc.States(); !slices.Equal(got, []string{tc.wantState}) {
				t.Errorf("States(%q) = %v, want [%s]", tc.raw, got, tc.wantState)
			}
		}
	})
}
