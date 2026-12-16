package location

import (
	"bufio"
	"os"
	"strings"
	"testing"
)

// TestCityTableSet holds the US city table to testdata/us_citytable.tsv:
// every sampled table name read bare is the US, every distractor that puts a
// table name beside a foreign country or region, or inside a longer foreign
// name, is not, and one beside a US state is.
func TestCityTableSet(t *testing.T) {
	f, err := os.Open("testdata/us_citytable.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Split(line, "\t")
		if len(c) != 5 {
			t.Fatalf("line has %d columns: %q", len(c), line)
		}
		n++
		l := Parse(c[2], c[1] == "true")
		want := c[0] == "U"
		if got := InUS(l); got != want {
			t.Errorf("%s %q (%s): InUS %v, want %v (parsed %q)", c[0], c[2], c[3], got, want, l.String())
		}
		if c[0] == "U" {
			for _, p := range l.Places {
				for _, o := range PlaceOptions(p) {
					if o.Verdict != VerdictUS {
						t.Errorf("%q: option %q is %v; every option is US", c[2], o.Text, o.Verdict)
					}
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if n < 50 {
		t.Fatalf("%d rows; want at least 50", n)
	}
}

// TestUSCityNamesNoCollisions ensures no bare US city name in usCityNames
// collides with foreignCities, ambiguousNames, countryAliases, foreignRegions,
// scopes, workModeWords, weakWords, or negWords.
func TestUSCityNamesNoCollisions(t *testing.T) {
	for name := range usCityNames {
		if country, ok := foreignCities[name]; ok {
			t.Errorf("usCityNames entry %q collides with foreignCities (%s)", name, country)
		}
		if ambiguousNames[name] {
			t.Errorf("usCityNames entry %q collides with ambiguousNames", name)
		}
		if country, ok := countryAliases[name]; ok {
			t.Errorf("usCityNames entry %q collides with countryAliases (%s)", name, country)
		}
		if country, ok := foreignRegions[name]; ok {
			t.Errorf("usCityNames entry %q collides with foreignRegions (%s)", name, country)
		}
		if scope, ok := scopes[name]; ok {
			t.Errorf("usCityNames entry %q collides with scopes (%s)", name, scope)
		}
		if workModeWords[name] {
			t.Errorf("usCityNames entry %q collides with workModeWords", name)
		}
		if weakWords[name] {
			t.Errorf("usCityNames entry %q collides with weakWords", name)
		}
		if negWords[name] {
			t.Errorf("usCityNames entry %q collides with negWords", name)
		}
	}
}

// TestExpandedUSTechSuburbs verifies that high-frequency bare US tech suburbs
// resolve as VerdictUS without being marked Unrecognised.
func TestExpandedUSTechSuburbs(t *testing.T) {
	suburbs := []string{
		"San Ramon", "Walnut Creek", "Naperville", "La Jolla", "Draper", "Issaquah",
		"Los Altos", "San Rafael", "Burbank", "Glendale", "Torrance", "Carlsbad",
		"Sorrento Valley", "Newport Beach", "Santa Barbara", "Goleta", "Renton",
		"Sammamish", "South Jordan", "Orem", "Evanston", "Oak Brook", "Downers Grove",
		"Deerfield", "Addison", "Carrollton", "McKinney", "Sugar Land", "Watertown",
		"Needham", "Wellesley", "Natick", "Woburn", "Brookline", "Hopkinton",
		"Tysons Corner", "Falls Church", "Manassas", "Parsippany", "Morristown",
		"Basking Ridge", "Short Hills", "Greenwood Village", "Marietta", "Sandy Springs",
		"Eden Prairie", "Minnetonka", "Coral Gables", "Bentonville", "Madison",
	}
	for _, s := range suburbs {
		l := Parse(s, false)
		if !InUS(l) {
			t.Errorf("InUS(Parse(%q, false)) = false, want true", s)
		}
		if len(l.Places) != 1 {
			t.Errorf("Parse(%q, false).Places = %+v, want 1 place", s, l.Places)
			continue
		}
		opts := PlaceOptions(l.Places[0])
		if len(opts) != 1 || opts[0].Verdict != VerdictUS || opts[0].Unrecognised {
			t.Errorf("PlaceOptions(%q) = %+v, want single VerdictUS with Unrecognised=false", s, opts)
		}
	}
}
