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

func TestOptions(t *testing.T) {
	remoteScopes := func(opts []Option) (places []Option, remotes []string) {
		for _, o := range opts {
			if o.Remote {
				remotes = append(remotes, o.Scope)
			} else {
				places = append(places, o)
			}
		}
		return places, remotes
	}
	equalStrings := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}

	cases := []struct {
		raw         string
		boardRemote bool
		wantPlaces  int
		wantRemotes []string
	}{
		// Physical office + standalone unscoped Remote.
		{"Denver, CO; Remote", false, 1, []string{""}},
		{"New York, NY / Remote", false, 1, []string{""}},
		{"Mountain View, California, United States; Remote", false, 1, []string{""}},
		{"San Francisco, California; Remote; Seattle, Washington", true, 2, []string{""}},
		// Place-bound remote roles emit no standalone remote option.
		{"Bangalore, India", true, 1, nil},
		{"Remote - India", false, 1, nil},
		// Mixed scoped and unscoped remote segments stay distinct.
		{"Denver, CO; Remote (US); Remote", false, 1, []string{"US", ""}},
		// No parsed remote segments with boardRemote=true and no places -> single unscoped remote option.
		{"", true, 0, []string{""}},
		{"N/A", true, 0, []string{""}},
		{"2 Locations", true, 0, []string{""}},
		// Narrowed remote scopes drop the wider scope.
		{"Remote - LATAM / Americas", false, 0, []string{"LATAM"}},
		{"Remote - Americas (LATAM only)", false, 0, []string{"LATAM"}},
		// Scoped remote with a place keeps both.
		{"Remote - Texas", false, 1, []string{"US"}},
		{"United States", true, 1, []string{"US"}},
		// Non-remote and empty inputs.
		{"Denver, CO", false, 1, nil},
		{"", false, 0, nil},
	}
	for _, c := range cases {
		loc := Parse(c.raw, c.boardRemote)
		opts := Options(loc)
		places, remotes := remoteScopes(opts)
		if len(places) != c.wantPlaces || !equalStrings(remotes, c.wantRemotes) {
			t.Errorf("Options(Parse(%q, %v)): places=%d (%+v), remotes=%q; want places=%d, remotes=%q",
				c.raw, c.boardRemote, len(places), places, remotes, c.wantPlaces, c.wantRemotes)
		}
		// PlaceOptions must remain strictly place-only.
		for _, pl := range loc.Places {
			for _, po := range PlaceOptions(pl) {
				if po.Remote || po.Scope != "" {
					t.Errorf("PlaceOptions(%+v) returned remote option %+v", pl, po)
				}
			}
		}
	}
}

func TestOptionsBounded(t *testing.T) {
	huge := strings.Repeat("Denver, CO; Remote; Remote (US); Remote (Europe); ", 2000)
	start := time.Now()
	loc := Parse(huge, false)
	opts := Options(loc)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("huge input took %v", d)
	}
	remoteCount := 0
	for _, o := range opts {
		if o.Remote {
			remoteCount++
		}
	}
	if remoteCount > maxSegments {
		t.Errorf("got %d remote options; want at most %d", remoteCount, maxSegments)
	}
	if remoteCount == 0 {
		t.Error("expected remote options from repeated remote segments")
	}
}
