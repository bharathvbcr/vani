package location

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestParse(t *testing.T) {
	cases := []struct {
		raw         string
		boardRemote bool
		places      []Place
		remote      bool
		scope       string
		show        string
	}{
		{raw: "", show: ""},
		{raw: "El Paso, TX", places: []Place{{Area: "El Paso", State: "TX"}}, show: "El Paso, TX"},
		{raw: "El Paso TX", places: []Place{{Area: "El Paso", State: "TX"}}, show: "El Paso, TX"},
		{raw: "Las Cruces, New Mexico", places: []Place{{Area: "Las Cruces", State: "NM"}}, show: "Las Cruces, NM"},
		{raw: "Austin, Texas, United States", places: []Place{{Area: "Austin", State: "TX"}}, show: "Austin, TX"},
		{raw: "Texas", places: []Place{{State: "TX"}}, show: "TX"},
		{raw: "Washington, DC", places: []Place{{Area: "Washington", State: "DC"}}, show: "Washington, DC"},
		{raw: "Washington DC", places: []Place{{Area: "Washington", State: "DC"}}, show: "Washington, DC"},
		{raw: "Seattle, Washington", places: []Place{{Area: "Seattle", State: "WA"}}, show: "Seattle, WA"},
		{raw: "Winston-Salem, NC", places: []Place{{Area: "Winston-Salem", State: "NC"}}, show: "Winston-Salem, NC"},
		// Lowercase two-letter words are never states.
		{raw: "Bloomington, in", places: []Place{{Area: "Bloomington", Region: "in"}}, show: "Bloomington, in"},
		{raw: "Toronto, ON", places: []Place{{Area: "Toronto", Region: "ON"}}, show: "Toronto, ON"},
		{raw: "Toronto, ON, Canada", places: []Place{{Area: "Toronto", Region: "ON, Canada"}}, show: "Toronto, ON, Canada"},
		{raw: "London, United Kingdom", places: []Place{{Area: "London", Region: "United Kingdom"}}, show: "London, United Kingdom"},
		{raw: "Ciudad Juárez, Chihuahua, Mexico", places: []Place{{Area: "Ciudad Juárez", Region: "Chihuahua, Mexico"}}, show: "Ciudad Juárez, Chihuahua, Mexico"},
		{raw: "Belgium; Canada", places: []Place{{Area: "Belgium"}, {Region: "Canada"}}, show: "Belgium; Canada"},
		{raw: "San Francisco, CA; New York, NY", places: []Place{{Area: "San Francisco", State: "CA"}, {Area: "New York", State: "NY"}},
			show: "San Francisco, CA; New York, NY"},
		{raw: "San Francisco, CA | San Francisco, CA", places: []Place{{Area: "San Francisco", State: "CA"}}, show: "San Francisco, CA"},
		// Remote, with and without a scope.
		{raw: "Remote", remote: true, show: "Remote"},
		{raw: "Remote - US", remote: true, scope: "US", show: "Remote (US)"},
		{raw: "US-Remote", remote: true, scope: "US", show: "Remote (US)"},
		{raw: "Remote (Canada)", remote: true, scope: "Canada", show: "Remote (Canada)"},
		{raw: "Remote (Anywhere)", remote: true, scope: "Anywhere", show: "Remote (Anywhere)"},
		{raw: "Remote within the US", remote: true, scope: "US", show: "Remote (US)"},
		{raw: "100% Remote, USA only", remote: true, scope: "US", show: "Remote (US)"},
		{raw: "Remote - Texas", remote: true, scope: "US", places: []Place{{State: "TX"}}, show: "TX · Remote (US)"},
		{raw: "New York, NY / Remote", remote: true, places: []Place{{Area: "New York", State: "NY"}}, show: "New York, NY · Remote"},
		{raw: "Work from home", remote: true, show: "Remote"},
		// The board's flag counts; a country-only location scopes it.
		{raw: "United States", boardRemote: true, remote: true, scope: "US", places: []Place{{Region: "United States"}}, show: "United States · Remote (US)"},
		{raw: "Austin, TX", boardRemote: true, remote: true, places: []Place{{Area: "Austin", State: "TX"}}, show: "Austin, TX · Remote"},
		{raw: "", boardRemote: true, remote: true, show: "Remote"},
		// Hybrid and negations are not remote.
		{raw: "Hybrid - Austin, TX", places: []Place{{Area: "Austin", State: "TX"}}, show: "Austin, TX"},
		{raw: "Hybrid in Boston, MA", places: []Place{{Area: "Boston", State: "MA"}}, show: "Boston, MA"},
		{raw: "Non-remote, Austin, TX", places: []Place{{Area: "Austin", State: "TX"}}, show: "Austin, TX"},
		// "or" offers both, so remote is allowed.
		{raw: "Remote or hybrid, Denver, CO", remote: true, places: []Place{{Area: "Denver", State: "CO"}}, show: "Denver, CO · Remote"},
		// A trailing code in capitals is the state even when it spells a
		// work-mode or weak word ("or", "in"); in the middle it stays the word.
		{raw: "Portland, OR", places: []Place{{Area: "Portland", State: "OR"}}, show: "Portland, OR"},
		{raw: "Portland OR", places: []Place{{Area: "Portland", State: "OR"}}, show: "Portland, OR"},
		{raw: "Hybrid - Portland, OR", places: []Place{{Area: "Portland", State: "OR"}}, show: "Portland, OR"},
		{raw: "Evansville IN", places: []Place{{Area: "Evansville", State: "IN"}}, show: "Evansville, IN"},
		{raw: "Office in Austin, TX", places: []Place{{Area: "Austin", State: "TX"}}, show: "Austin, TX"},
		{raw: "Remote OR Denver, CO", remote: true, scope: "US", places: []Place{{Area: "Denver", State: "CO"}}, show: "Denver, CO · Remote (US)"},
		{raw: "On-site, Austin, TX", places: []Place{{Area: "Austin", State: "TX"}}, show: "Austin, TX"},
		{raw: "In office - Chicago, IL", places: []Place{{Area: "Chicago", State: "IL"}}, show: "Chicago, IL"},
		// Shapes seen on real boards (2026-10-18 nonprofit run).
		{raw: "Mountain View, CA / Remote (Continental US + Hawaii + Canada Only)", remote: true, scope: "US, Canada",
			places: []Place{{Area: "Mountain View", State: "CA"}}, show: "Mountain View, CA · Remote (US, Canada)"},
		{raw: "San Mateo, CA/ Remote (Continental US + Hawaii + Canada only)", remote: true, scope: "US, Canada",
			places: []Place{{Area: "San Mateo", State: "CA"}}, show: "San Mateo, CA · Remote (US, Canada)"},
		{raw: "Remote (US-Based), some travel required", remote: true, scope: "US", show: "Remote (US)"},
		{raw: "Remote (in the U.S.)", remote: true, scope: "US", show: "Remote (US)"},
		{raw: "Remote, Lower 48 States", remote: true, scope: "US", show: "Remote (US)"},
		{raw: "Washington D.C.", places: []Place{{Area: "Washington", State: "DC"}}, show: "Washington, DC"},
		{raw: "Chicago, IL (Onsite)", places: []Place{{Area: "Chicago", State: "IL"}}, show: "Chicago, IL"},
		{raw: "United States", places: []Place{{Region: "United States"}}, show: "United States"},
		// Placeholders name no place.
		{raw: "2 Locations", show: ""},
		{raw: "Multiple Locations", show: ""},
		{raw: "Various", show: ""},
		// Slash-joined places share what follows the last one; ';' groups do not.
		{raw: "Dallas/Fort Worth, TX", places: []Place{{Area: "Dallas", State: "TX"}, {Area: "Fort Worth", State: "TX"}},
			show: "Dallas, TX; Fort Worth, TX"},
		{raw: "Toronto/Vancouver, Canada", places: []Place{{Area: "Toronto", Region: "Canada"}, {Area: "Vancouver", Region: "Canada"}},
			show: "Toronto, Canada; Vancouver, Canada"},
		{raw: "Austin, TX/Berlin", places: []Place{{Area: "Austin", State: "TX"}, {Area: "Berlin"}}, show: "Austin, TX; Berlin"},
		{raw: "Berlin; Austin, TX", places: []Place{{Area: "Berlin"}, {Area: "Austin", State: "TX"}}, show: "Berlin; Austin, TX"},
		{raw: "New York/San Francisco", places: []Place{{Area: "New York", State: "NY"}, {Area: "San Francisco"}}, show: "New York, NY; San Francisco"},
		{raw: "New York", places: []Place{{Area: "New York", State: "NY"}}, show: "New York, NY"},
		{raw: "Buffalo, New York", places: []Place{{Area: "Buffalo", State: "NY"}}, show: "Buffalo, NY"},
		{raw: "N/A", show: ""},
		{raw: "n/a", boardRemote: true, remote: true, show: "Remote"},
		{raw: "TBD", show: ""},
		{raw: " — ", show: ""},
		// Georgia the country: one of its own cities says so. A US token in the
		// same location wins, and with neither it is the state.
		{raw: "Tbilisi, Georgia", places: []Place{{Area: "Tbilisi", Region: "Georgia"}}, show: "Tbilisi, Georgia"},
		{raw: "Batumi, GEORGIA", places: []Place{{Area: "Batumi", Region: "GEORGIA"}}, show: "Batumi, GEORGIA"},
		{raw: "Tbilisi/Kutaisi, Georgia", places: []Place{{Area: "Tbilisi", Region: "Georgia"}, {Area: "Kutaisi", Region: "Georgia"}},
			show: "Tbilisi, Georgia; Kutaisi, Georgia"},
		{raw: "Tbilisi, Georgia; Atlanta, GA", places: []Place{{Area: "Tbilisi", Region: "Georgia"}, {Area: "Atlanta", State: "GA"}},
			show: "Tbilisi, Georgia; Atlanta, GA"},
		{raw: "Remote - Tbilisi, Georgia", remote: true, places: []Place{{Area: "Tbilisi", Region: "Georgia"}}, show: "Tbilisi, Georgia · Remote"},
		{raw: "Tbilisi, Georgia, USA", places: []Place{{Area: "Tbilisi", State: "GA"}}, show: "Tbilisi, GA"},
		{raw: "Tbilisi, GA", places: []Place{{Area: "Tbilisi", State: "GA"}}, show: "Tbilisi, GA"},
		{raw: "Atlanta, Georgia", places: []Place{{Area: "Atlanta", State: "GA"}}, show: "Atlanta, GA"},
		{raw: "Alpharetta, Georgia", places: []Place{{Area: "Alpharetta", State: "GA"}}, show: "Alpharetta, GA"},
		{raw: "Atlanta, Georgia, United States", places: []Place{{Area: "Atlanta", State: "GA"}}, show: "Atlanta, GA"},
		{raw: "Georgia", places: []Place{{State: "GA"}}, show: "GA"},
		{raw: "Remote - Georgia", remote: true, scope: "US", places: []Place{{State: "GA"}}, show: "GA · Remote (US)"},
		// Two-letter codes that are both USPS and ISO 3166 (D13).
		{raw: "Berlin, DE", places: []Place{{Area: "Berlin", Region: "DE"}}, show: "Berlin, DE"},
		{raw: "Munich, Bavaria, DE", places: []Place{{Area: "Munich", Region: "Bavaria, DE"}}, show: "Munich, Bavaria, DE"},
		{raw: "Bangalore, IN", places: []Place{{Area: "Bangalore", Region: "IN"}}, show: "Bangalore, IN"},
		{raw: "Bengaluru IN", places: []Place{{Area: "Bengaluru", Region: "IN"}}, show: "Bengaluru, IN"},
		{raw: "Toronto, CA", places: []Place{{Area: "Toronto", Region: "CA"}}, show: "Toronto, CA"},
		{raw: "Tel Aviv, IL", places: []Place{{Area: "Tel Aviv", Region: "IL"}}, show: "Tel Aviv, IL"},
		{raw: "Remote - Montréal, CA", remote: true, places: []Place{{Area: "Montréal", Region: "CA"}}, show: "Montréal, CA · Remote"},
		{raw: "Berlin, DE, USA", places: []Place{{Area: "Berlin", State: "DE"}}, show: "Berlin, DE"},
		{raw: "Toronto, CA, United States", places: []Place{{Area: "Toronto", State: "CA"}}, show: "Toronto, CA"},
		{raw: "Smallville, DE", places: []Place{{Area: "Smallville", State: "DE"}}, show: "Smallville, DE"},
		{raw: "Wilmington, DE", places: []Place{{Area: "Wilmington", State: "DE"}}, show: "Wilmington, DE"},
		{raw: "Indianapolis, IN", places: []Place{{Area: "Indianapolis", State: "IN"}}, show: "Indianapolis, IN"},
		{raw: "Chicago, IL", places: []Place{{Area: "Chicago", State: "IL"}}, show: "Chicago, IL"},
		{raw: "Berlin, Delaware", places: []Place{{Area: "Berlin", State: "DE"}}, show: "Berlin, DE"},
		{raw: "Libreville, GA", places: []Place{{Area: "Libreville", State: "GA"}}, show: "Libreville, GA"},
		{raw: "Berlin, DE; Austin, TX", places: []Place{{Area: "Berlin", Region: "DE"}, {Area: "Austin", State: "TX"}},
			show: "Berlin, DE; Austin, TX"},
		// Colliding ISO-2 codes disambiguated by an intermediate foreign region
		// or Canadian province code, while preserving US precedence and two-part
		// US town names that share a foreign region name.
		{raw: "Halifax, Nova Scotia, CA", places: []Place{{Area: "Halifax", Region: "Nova Scotia, CA"}}, show: "Halifax, Nova Scotia, CA"},
		{raw: "Halifax, NS, CA", places: []Place{{Area: "Halifax", Region: "NS, CA"}}, show: "Halifax, NS, CA"},
		{raw: "Halifax, Nova Scotia, CA (HQ)", places: []Place{{Area: "Halifax", Region: "Nova Scotia, CA, HQ"}}, show: "Halifax, Nova Scotia, CA, HQ"},
		{raw: "Jaipur, Rajasthan, IN", places: []Place{{Area: "Jaipur", Region: "Rajasthan, IN"}}, show: "Jaipur, Rajasthan, IN"},
		{raw: "Dresden, Saxony, DE", places: []Place{{Area: "Dresden", Region: "Saxony, DE"}}, show: "Dresden, Saxony, DE"},
		{raw: "Halifax, Nova Scotia, CA, USA", places: []Place{{Area: "Halifax, Nova Scotia", State: "CA"}}, show: "Halifax, Nova Scotia, CA"},
		{raw: "Halifax, Nova Scotia, California", places: []Place{{Area: "Halifax, Nova Scotia", State: "CA"}}, show: "Halifax, Nova Scotia, CA"},
		{raw: "Ontario, CA", places: []Place{{Area: "Ontario", State: "CA"}}, show: "Ontario, CA"},
		{raw: "Lebanon, NH", places: []Place{{Area: "Lebanon", State: "NH"}}, show: "Lebanon, NH"},
		{raw: "Peru, IN", places: []Place{{Area: "Peru", State: "IN"}}, show: "Peru, IN"},
		{raw: "Victoria, TX", places: []Place{{Area: "Victoria", State: "TX"}}, show: "Victoria, TX"},
		// No other state name is a country's: Jersey is not New Jersey.
		{raw: "St Helier, Jersey", places: []Place{{Area: "St Helier", Region: "Jersey"}}, show: "St Helier, Jersey"},
		{raw: "Jersey City, New Jersey", places: []Place{{Area: "Jersey City", State: "NJ"}}, show: "Jersey City, NJ"},
	}
	for _, c := range cases {
		got := Parse(c.raw, c.boardRemote)
		if !reflect.DeepEqual(got.Places, c.places) || got.Remote != c.remote || got.RemoteScope != c.scope {
			t.Errorf("Parse(%q, %v) = %+v, want places %+v remote %v scope %q", c.raw, c.boardRemote, got, c.places, c.remote, c.scope)
		}
		if s := got.String(); s != c.show {
			t.Errorf("Parse(%q).String() = %q, want %q", c.raw, s, c.show)
		}
	}
}

func TestParseStandaloneRemote(t *testing.T) {
	cases := []struct {
		raw         string
		boardRemote bool
		want        bool
		show        string
	}{
		{raw: "Denver, CO; Remote", want: true, show: "Denver, CO · Remote"},
		{raw: "New York, NY / Remote", want: true, show: "New York, NY · Remote"},
		{raw: "Remote or hybrid, Denver, CO", want: true, show: "Denver, CO · Remote"},
		{raw: "San Francisco, California; Remote; Seattle, Washington", want: true, show: "San Francisco, CA; Seattle, WA · Remote"},
		{raw: "San Francisco, California; Remote; Seattle, Washington", boardRemote: true, want: true, show: "San Francisco, CA; Seattle, WA · Remote"},
		{raw: "Remote", want: true, show: "Remote"},
		{raw: "Work from home", want: true, show: "Remote"},
		{raw: "Bangalore, India", boardRemote: true, want: false, show: "Bangalore, India · Remote"},
		{raw: "Austin, TX", boardRemote: true, want: false, show: "Austin, TX · Remote"},
		{raw: "", boardRemote: true, want: false, show: "Remote"},
		{raw: "Remote - India", want: false, show: "India · Remote"},
		{raw: "Remote - Tbilisi, Georgia", want: false, show: "Tbilisi, Georgia · Remote"},
		{raw: "Denver, CO; Remote (US)", want: false, show: "Denver, CO · Remote (US)"},
		{raw: "Remote - US", want: false, show: "Remote (US)"},
		{raw: "Mountain View, California, United States; Remote", want: true, show: "Mountain View, CA · Remote"},
	}
	for _, c := range cases {
		got := Parse(c.raw, c.boardRemote)
		if got.StandaloneRemote != c.want {
			t.Errorf("Parse(%q, %v).StandaloneRemote = %v, want %v (full: %+v)", c.raw, c.boardRemote, got.StandaloneRemote, c.want, got)
		}
		if s := got.String(); s != c.show {
			t.Errorf("Parse(%q, %v).String() = %q, want %q", c.raw, c.boardRemote, s, c.show)
		}
	}
}

func TestParseIsBounded(t *testing.T) {
	huge := strings.Repeat("Austin, TX; ", 5000)
	got := Parse(huge, false)
	if len(got.Places) != 1 {
		t.Fatalf("repeated place not deduplicated: %d places", len(got.Places))
	}
	var many []string
	for i := range 200 {
		many = append(many, "City"+strings.Repeat("x", i%7)+string(rune('A'+i%26))+", TX")
	}
	if got := Parse(strings.Join(many, "; "), false); len(got.Places) > MaxPlaces {
		t.Fatalf("%d places, more than %d", len(got.Places), MaxPlaces)
	}
	long := strings.Repeat("Ω", 5000) + ", TX"
	for _, p := range Parse(long, false).Places {
		if utf8.RuneCountInString(p.Area) > maxPartRunes+1 || utf8.RuneCountInString(p.Region) > maxPartRunes+1 {
			t.Fatalf("unbounded part: %d runes", utf8.RuneCountInString(p.Area))
		}
	}
}

func TestParseUntrustedText(t *testing.T) {
	for _, raw := range []string{
		"El Paso,\x00 TX", "El Paso\r\nAustin, TX", "\xff\xfe, TX", ",,,;;;|||", "()[]--::", "Remote‮ - US",
		"<script>alert(1)</script>, TX", strings.Repeat(",", 3000),
	} {
		got := Parse(raw, false)
		s := got.String()
		if !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 }) {
			t.Errorf("Parse(%q).String() = %q: invalid or control characters", raw, s)
		}
	}
	if got := Parse("El Paso\nAustin, TX", false); len(got.Places) != 2 {
		t.Errorf("a newline separates locations: %+v", got.Places)
	}
}

func TestStateCode(t *testing.T) {
	for in, want := range map[string]string{
		"TX": "TX", "tx": "TX", " Texas ": "TX", "new mexico": "NM", "District of Columbia": "DC", "dc": "DC", "PR": "PR",
	} {
		if got, ok := StateCode(in); !ok || got != want {
			t.Errorf("StateCode(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "XX", "Tex", "Ontario", "none", strings.Repeat("a", 5000)} {
		if got, ok := StateCode(bad); ok {
			t.Errorf("StateCode(%q) = %q, want refusal", bad, got)
		}
	}
	if StateName("NM") != "New Mexico" || StateName("XX") != "" {
		t.Error("StateName")
	}
}

func TestStatesAndNormArea(t *testing.T) {
	l := Parse("El Paso, TX; Las Cruces, NM; Austin, TX", false)
	if got := l.States(); !reflect.DeepEqual(got, []string{"TX", "NM"}) {
		t.Errorf("States() = %v", got)
	}
	if NormArea("  El   Paso ") != NormArea("el paso") || NormArea("El Paso") == NormArea("Paso") {
		t.Error("NormArea")
	}
}

// Invariant: with no listed city of the country, a state name or code is the
// state, for every state ("Smallville, DE" is Delaware).
func TestNoCountrySignalIsTheState(t *testing.T) {
	for code, name := range stateNames {
		for _, raw := range []string{"Smallville, " + code, "Smallville " + code, "Smallville, " + name} {
			if got := Parse(raw, false).Places; len(got) != 1 || got[0].State != code || got[0].Region != "" {
				t.Errorf("Parse(%q) = %+v, want the state %s", raw, got, code)
			}
		}
	}
}

// Invariant: every listed city reads as its country, and a US token in the
// same location makes it the state whatever the city.
func TestCountryCitiesAndTheUSToken(t *testing.T) {
	check := func(code, written string, cities map[string]bool) {
		if len(cities) == 0 {
			t.Errorf("%s: empty city list", code)
		}
		for city := range cities {
			raw := city + ", " + written
			if got := Parse(raw, false).Places; len(got) != 1 || got[0].State != "" || got[0].Region != written {
				t.Errorf("Parse(%q) = %+v, want the country %s", raw, got, written)
			}
			for _, us := range []string{", USA", ", United States", " (US)"} {
				if got := Parse(raw+us, false).Places; len(got) != 1 || got[0].State != code {
					t.Errorf("Parse(%q) = %+v, want the state %s", raw+us, got, code)
				}
			}
		}
	}
	for code, cities := range countryByCode {
		if _, ok := stateNames[code]; !ok {
			t.Errorf("countryByCode %s is not a USPS code", code)
		}
		check(code, code, cities)
	}
	for code, cities := range countryByName {
		check(code, stateNames[code], cities)
	}
}

// Invariant: places split on ";" or "/" are read on their own, so a US place
// beside a country's city changes neither.
func TestSegmentsStayIndependent(t *testing.T) {
	for code, cities := range countryByCode {
		for city := range cities {
			for _, raw := range []string{city + ", " + code + "; Smallville, " + code, "Smallville, " + code + " / " + city + ", " + code} {
				got := Parse(raw, false).Places
				if len(got) != 2 {
					t.Errorf("Parse(%q) = %+v, want two places", raw, got)
					continue
				}
				for _, p := range got {
					if want := NormArea(p.Area) == "smallville"; (p.State == code) != want || (p.Region == code) == want {
						t.Errorf("Parse(%q): %+v read with its neighbour", raw, p)
					}
				}
			}
		}
	}
}

func TestParseReversedUSCountryStateCity(t *testing.T) {
	for _, tc := range []struct {
		raw    string
		places []Place
	}{
		{"United States - NY New York", []Place{{Area: "New York", State: "NY"}}},
		{"United States, NY, New York", []Place{{Area: "New York", State: "NY"}}},
		{"United States - New York, NY", []Place{{Area: "New York", State: "NY"}}},
		{"United States, Washington, Redmond", []Place{{Area: "Redmond", State: "WA"}}},
		{"US, CA, Santa Clara", []Place{{Area: "Santa Clara", State: "CA"}}},
		{"US-NY-New York", []Place{{Area: "New York", State: "NY"}}},
		{"US-NC-Winston-Salem", []Place{{Area: "Winston-Salem", State: "NC"}}},
		{"United States - Washington, DC", []Place{{Area: "Washington", State: "DC"}}},
		// Country-only, state-only, and multi-city locations stay unmerged.
		{"United States", []Place{{Region: "United States"}}},
		{"United States - CO", []Place{{State: "CO"}}},
		{"United States - Colorado", []Place{{State: "CO"}}},
		{"United States - NY New York; San Francisco, CA", []Place{{Area: "New York", State: "NY"}, {Area: "San Francisco", State: "CA"}}},
		{"United States - UnknownPlace", []Place{{Area: "UnknownPlace", Region: "United States"}}},
	} {
		got := Parse(tc.raw, false)
		if !reflect.DeepEqual(got.Places, tc.places) {
			t.Errorf("Parse(%q).Places = %+v, want %+v", tc.raw, got.Places, tc.places)
		}
	}
	if got := Parse("United States, CA, San Francisco, Los Angeles", false); len(got.Places) == 1 && got.Places[0].State == "CA" && got.Places[0].Area == "San Francisco" {
		t.Errorf("multi-city merged into single city: %+v", got.Places)
	}
}

func TestParseDistributed(t *testing.T) {
	got := Parse("Distributed", false)
	if !got.Remote || !got.StandaloneRemote || len(got.Places) != 0 || got.RemoteScope != "" {
		t.Errorf(`Parse("Distributed", false) = %+v, want Remote=true StandaloneRemote=true Places=nil RemoteScope=""`, got)
	}

	scoped := Parse("Distributed - US", false)
	if !scoped.Remote || len(scoped.Places) != 0 || scoped.RemoteScope != "US" {
		t.Errorf(`Parse("Distributed - US", false) = %+v, want Remote=true Places=nil RemoteScope="US"`, scoped)
	}

	multi := Parse("Denver, CO; Distributed", false)
	if !multi.Remote || !multi.StandaloneRemote || len(multi.Places) != 1 || multi.Places[0].State != "CO" {
		t.Errorf(`Parse("Denver, CO; Distributed", false) = %+v, want Denver CO + StandaloneRemote`, multi)
	}

	neg := Parse("Non-distributed", false)
	if neg.Remote || len(neg.Places) != 0 {
		t.Errorf(`Parse("Non-distributed", false) = %+v, want Remote=false Places=nil`, neg)
	}

	hyb := Parse("Hybrid - Distributed", false)
	if hyb.Remote || len(hyb.Places) != 0 {
		t.Errorf(`Parse("Hybrid - Distributed", false) = %+v, want Remote=false Places=nil`, hyb)
	}
}

func TestParseShareTailCrossCountry(t *testing.T) {
	cases := []struct {
		raw       string
		places    []Place
		countries []string
		inUS      bool
	}{
		{
			raw:       "San Francisco / Toronto, Canada",
			places:    []Place{{Area: "San Francisco"}, {Area: "Toronto", Region: "Canada"}},
			countries: []string{"United States", "Canada"},
			inUS:      true,
		},
		{
			raw:       "San Francisco / Canada",
			places:    []Place{{Area: "San Francisco"}, {Region: "Canada"}},
			countries: []string{"United States", "Canada"},
			inUS:      true,
		},
		{
			raw:       "Austin / London, UK",
			places:    []Place{{Area: "Austin"}, {Area: "London", Region: "UK"}},
			countries: []string{"United States", "United Kingdom"},
			inUS:      true,
		},
		{
			raw:       "London / Berlin, Germany",
			places:    []Place{{Area: "London"}, {Area: "Berlin", Region: "Germany"}},
			countries: []string{"United Kingdom", "Germany"},
			inUS:      false,
		},
		{
			raw:       "Germany / Austin, TX",
			places:    []Place{{Area: "Germany"}, {Area: "Austin", State: "TX"}},
			countries: []string{"Germany", "United States"},
			inUS:      true,
		},
		{
			raw:       "India / San Francisco, CA",
			places:    []Place{{Area: "India"}, {Area: "San Francisco", State: "CA"}},
			countries: []string{"India", "United States"},
			inUS:      true,
		},
		{
			raw:       "Germany / Berlin, Germany",
			places:    []Place{{Area: "Germany"}, {Area: "Berlin", Region: "Germany"}},
			countries: []string{"Germany"},
			inUS:      false,
		},
		// Same-country controls keep tail sharing.
		{
			raw:       "Dallas/Fort Worth, TX",
			places:    []Place{{Area: "Dallas", State: "TX"}, {Area: "Fort Worth", State: "TX"}},
			countries: []string{"United States"},
			inUS:      true,
		},
		{
			raw:       "Toronto/Vancouver, Canada",
			places:    []Place{{Area: "Toronto", Region: "Canada"}, {Area: "Vancouver", Region: "Canada"}},
			countries: []string{"Canada"},
			inUS:      false,
		},
		{
			raw:       "Tbilisi/Kutaisi, Georgia",
			places:    []Place{{Area: "Tbilisi", Region: "Georgia"}, {Area: "Kutaisi", Region: "Georgia"}},
			countries: []string{"Georgia"},
			inUS:      false,
		},
		// Ambiguous and unrecognized bare areas continue to inherit the tail.
		{
			raw:       "Cambridge / Boston, MA",
			places:    []Place{{Area: "Cambridge", State: "MA"}, {Area: "Boston", State: "MA"}},
			countries: []string{"United States"},
			inUS:      true,
		},
		{
			raw:       "Smallville / Austin, TX",
			places:    []Place{{Area: "Smallville", State: "TX"}, {Area: "Austin", State: "TX"}},
			countries: []string{"United States"},
			inUS:      true,
		},
	}
	for _, c := range cases {
		got := Parse(c.raw, false)
		if !reflect.DeepEqual(got.Places, c.places) {
			t.Errorf("Parse(%q).Places = %+v, want %+v", c.raw, got.Places, c.places)
		}
		if gotCountries := Countries(got); !reflect.DeepEqual(gotCountries, c.countries) {
			t.Errorf("Countries(Parse(%q)) = %v, want %v", c.raw, gotCountries, c.countries)
		}
		if gotInUS := InUS(got); gotInUS != c.inUS {
			t.Errorf("InUS(Parse(%q)) = %v, want %v", c.raw, gotInUS, c.inUS)
		}
	}
}

func TestParseCollidingTrailingStateMultiOffice(t *testing.T) {
	for _, tc := range []struct {
		raw    string
		places []Place
	}{
		{"Toronto, San Francisco, CA", []Place{{Area: "Toronto, San Francisco", State: "CA"}}},
		{"Toronto, ON, San Francisco, CA", []Place{{Area: "Toronto, ON, San Francisco", State: "CA"}}},
		{"Pune, MH, IN", []Place{{Area: "Pune", Region: "MH, IN"}}},
		{"Munich, Bavaria, DE", []Place{{Area: "Munich", Region: "Bavaria, DE"}}},
		{"Halifax, Nova Scotia, CA", []Place{{Area: "Halifax", Region: "Nova Scotia, CA"}}},
		{"Ontario, CA", []Place{{Area: "Ontario", State: "CA"}}},
		{"Downtown, San Jose, CA", []Place{{Area: "Downtown, San Jose", State: "CA"}}},
		{"Berlin, DE, USA", []Place{{Area: "Berlin", State: "DE"}}},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			got := Parse(tc.raw, false)
			if !reflect.DeepEqual(got.Places, tc.places) {
				t.Errorf("Parse(%q).Places = %+v, want %+v", tc.raw, got.Places, tc.places)
			}
		})
	}
}
