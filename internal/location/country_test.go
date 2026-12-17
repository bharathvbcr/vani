package location

import (
	"slices"
	"strings"
	"testing"
)

func TestCountries(t *testing.T) {
	cases := []struct {
		raw, want string
		remote    bool
	}{
		{raw: "El Paso, TX", want: "United States"},
		{raw: "Austin, Texas, United States", want: "United States"},
		{raw: "San Francisco", want: "United States"},
		{raw: "Remote - US", want: "United States"},
		{raw: "Remote (Anywhere)", want: ""},
		{raw: "Remote - Europe", want: ""},
		{raw: "Remote (Canada)", want: "Canada"},
		{raw: "London, United Kingdom", want: "United Kingdom"},
		{raw: "Toronto, ON", want: "Canada"},
		{raw: "Toronto, ON, Canada", want: "Canada"},
		{raw: "Toronto, CA", want: "Canada"},
		{raw: "Berlin, DE", want: "Germany"},
		{raw: "Munich, Bavaria, DE", want: "Germany"},
		{raw: "Halifax, Nova Scotia, CA", want: "Canada"},
		{raw: "Halifax, NS, CA", want: "Canada"},
		{raw: "Halifax, Nova Scotia, CA (HQ)", want: "Canada"},
		{raw: "Jaipur, Rajasthan, IN", want: "India"},
		{raw: "Dresden, Saxony, DE", want: "Germany"},
		{raw: "CA-NS-Halifax", want: "Canada"},
		{raw: "CA-Nova Scotia-Halifax", want: "Canada"},
		{raw: "Ontario, CA", want: "United States"},
		{raw: "Berlin, DE, USA", want: "United States"},
		{raw: "Halifax, Nova Scotia, CA, USA", want: "United States"},
		{raw: "Berlin, Germany", want: "Germany"},
		{raw: "Remote - Germany", want: "Germany"},
		{raw: "Smallville, DE", want: "United States"},
		{raw: "Bangalore, IN", want: "India"},
		{raw: "Indianapolis, IN", want: "United States"},
		{raw: "Bloomington, in", want: ""},
		{raw: "Tbilisi, Georgia", want: "Georgia"},
		{raw: "Atlanta, Georgia", want: "United States"},
		{raw: "Georgia", want: "United States"},
		{raw: "Paris, France", want: "France"},
		{raw: "Paris, FR", want: "France"},
		{raw: "Belgium; Canada", want: "Belgium, Canada"},
		{raw: "Berlin, DE; Austin, TX", want: "Germany, United States"},
		{raw: "Perth, WA", want: "Australia"},
		{raw: "Perth WA", want: "Australia"},
		{raw: "Perth, WA, Australia", want: "Australia"},
		{raw: "Adelaide, SA", want: "Australia"},
		{raw: "Adelaide, SA, Australia", want: "Australia"},
		{raw: "Seattle, WA", want: "United States"},
		{raw: "Perth, Washington", want: "United States"},
		{raw: "Perth, WA, USA", want: "United States"},
		{raw: "Perth, NY", want: "United States"},
		{raw: "Riyadh, SA", want: "Saudi Arabia"},
		{raw: "Remote - SA", want: "Saudi Arabia"},
		{raw: "Perth, WA; Seattle, WA", want: "Australia, United States"},
		// A trailing office tag keeps Parse from taking the state, so
		// PlaceOptions reads it: a full state name after a foreign city with
		// only tags after it qualifies that city (PR #707 review).
		{raw: "Perth, Washington (HQ)", want: "United States"},
		{raw: "Perth, Washington, USA (HQ)", want: "United States"},
		{raw: "Dublin, Ohio (HQ)", want: "United States"},
		{raw: "London, Ohio (HQ)", want: "United States"},
		{raw: "Perth, WA (HQ)", want: "Australia"},
		{raw: "Perth, Western Australia (HQ)", want: "Australia"},
		{raw: "Perth, Washington (HQ), London", want: "Australia, United States, United Kingdom"},
		// Australian evidence for SA or WA comes from the code's own place,
		// not from another item of the list (PR #707 review).
		{raw: "Riyadh, SA, Adelaide, Australia", want: "Saudi Arabia, Australia"},
		{raw: "Riyadh, SA, Adelaide", want: "Saudi Arabia, Australia"},
		{raw: "Adelaide, SA (HQ)", want: "Australia"},
		{raw: "Walla Walla, WA, Perth, Australia", want: "United States, Australia"},
		{raw: "Perth, WA, Sydney, Australia", want: "Australia"},
		// NL, SK, and NT disambiguation and multi-place span isolation.
		{raw: "Amsterdam, NL", want: "Netherlands"},
		{raw: "Amsterdam, NL, Netherlands", want: "Netherlands"},
		{raw: "Rotterdam, NL", want: "Netherlands"},
		{raw: "Remote - NL", want: "Netherlands"},
		{raw: "Bratislava, SK", want: "Slovakia"},
		{raw: "Remote - SK", want: "Slovakia"},
		{raw: "St. John's, NL", want: "Canada"},
		{raw: "St. John's, NL, CA", want: "Canada"},
		{raw: "Gander, NL, CA", want: "Canada"},
		{raw: "Gander, NL, Canada", want: "Canada"},
		{raw: "Saskatoon, SK", want: "Canada"},
		{raw: "Regina, SK", want: "Canada"},
		{raw: "Moose Jaw, SK, CA", want: "Canada"},
		{raw: "Darwin, NT", want: "Australia"},
		{raw: "Darwin, NT, Australia", want: "Australia"},
		{raw: "Alice Springs, NT", want: "Australia"},
		{raw: "Yellowknife, NT", want: "Canada"},
		{raw: "Yellowknife, NT, Darwin, Australia", want: "Canada, Australia"},
		{raw: "Amsterdam, NL, Toronto, ON", want: "Netherlands, Canada"},
		{raw: "NL, SK", want: "Netherlands, Slovakia"},
		{raw: "Mountain View, CA / Remote (Continental US + Hawaii + Canada Only)", want: "United States, Canada"},
		{raw: "2 Locations", want: ""},
		{raw: "United States", want: "United States"},
		{raw: "", want: ""},
	}
	for _, c := range cases {
		got := Countries(Parse(c.raw, c.remote))
		if !slices.Equal(got, wantCountries(c.want)) {
			t.Errorf("Countries(Parse(%q)) = %q, want %q", c.raw, got, wantCountries(c.want))
		}
	}
}

func TestCanonicalCountry(t *testing.T) {
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"Germany", "Germany", true},
		{"germany", "Germany", true},
		{"DE", "Germany", true},
		{"de", "Germany", true},
		{"usa", "United States", true},
		{"United States", "United States", true},
		{"UK", "United Kingdom", true},
		{"Georgia", "Georgia", true},
		{"CA", "Canada", true},
		{"IN", "India", true},
		{"SA", "Saudi Arabia", true},
		{"NL", "Netherlands", true},
		{"SK", "Slovakia", true},
		{"WA", "", false},
		{"Texas", "", false},
		{"California", "", false},
		{"Europe", "", false},
		{"Anywhere", "", false},
		{"XX", "", false},
		{"", "", false},
		{"  ", "", false},
	} {
		got, ok := CanonicalCountry(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("CanonicalCountry(%q) = %q, %v, want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func wantCountries(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ", ")
}
