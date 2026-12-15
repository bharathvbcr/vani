package jsonld

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// talentbrew's jsonld_test.go covers Blocks, PayLine and the place shapes
// through that package's names; these pin what the shared package adds or
// what Meta's pages need.

func TestParseDateReadsAnOffsetTimeAsUTC(t *testing.T) {
	got, err := ParseDate("2026-10-01T17:10:09-07:00")
	if err != nil || !got.Equal(time.Date(2026, 10, 2, 0, 10, 9, 0, time.UTC)) || got.Location() != time.UTC {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{"yesterday", "2026-13-01", "17:10"} {
		if _, err := ParseDate(bad); err == nil {
			t.Errorf("%q read as a date", bad)
		}
	}
}

func TestDecodeReadsABlockWithARawTab(t *testing.T) {
	var v struct {
		Type        StringList `json:"@type"`
		Description string     `json:"description"`
	}
	if err := Decode("\n {\"@type\":\"JobPosting\",\"description\":\"a\tb\"} \n", &v); err != nil {
		t.Fatal(err)
	}
	if !IsJobPosting(v.Type) || v.Description != "a b" {
		t.Fatalf("%+v", v)
	}
	if err := Decode(`{"@type":"JobPosting",`, &v); err == nil {
		t.Fatal("a cut block decoded")
	}
}

func TestBlocksStopsAtMaxBlocks(t *testing.T) {
	if MaxBlocks != 20 {
		t.Fatalf("MaxBlocks = %d, want 20", MaxBlocks)
	}
	var b strings.Builder
	for i := 0; i < MaxBlocks+3; i++ {
		fmt.Fprintf(&b, `<script type="application/ld+json">{"n":%d}</script>`, i)
	}
	got := Blocks(b.String())
	if len(got) != MaxBlocks {
		t.Fatalf("%d blocks, want %d", len(got), MaxBlocks)
	}
	for i, blk := range got {
		want := fmt.Sprintf(`{"n":%d}`, i)
		if blk != want {
			t.Fatalf("block[%d] = %q, want %q", i, blk, want)
		}
	}
}

func TestBlocksHTML5EdgeCases(t *testing.T) {
	longAttr := strings.Repeat("x", 2048)
	for name, tc := range map[string]struct {
		doc  string
		want []string
	}{
		"long opening script tag over 1024 bytes": {
			doc:  `<script data-pad="` + longAttr + `" type="application/ld+json">{"id":1}</script>`,
			want: []string{`{"id":1}`},
		},
		"block after long non-ld script tag": {
			doc:  `<script data-pad="` + longAttr + `">var x = 1;</script><script type="application/ld+json">{"id":2}</script>`,
			want: []string{`{"id":2}`},
		},
		"commented jsonld script skipped": {
			doc:  `<!-- <script type="application/ld+json">{"id":0}</script> --><script type="application/ld+json">{"id":3}</script>`,
			want: []string{`{"id":3}`},
		},
		"quoted > inside double-quoted attribute": {
			doc:  `<script data-expr="a > b" type="application/ld+json">{"id":4}</script>`,
			want: []string{`{"id":4}`},
		},
		"quoted > inside single-quoted attribute": {
			doc:  `<script data-expr='a > b' type='application/ld+json'>{"id":5}</script>`,
			want: []string{`{"id":5}`},
		},
		"trimmed case-insensitive type": {
			doc:  `<script type="  Application/LD+JSON  ">{"id":6}</script>`,
			want: []string{`{"id":6}`},
		},
		"duplicate type attribute keeps first per HTML5": {
			doc:  `<script type="text/javascript" type="application/ld+json">{"id":0}</script><script type="application/ld+json" type="text/javascript">{"id":7}</script>`,
			want: []string{`{"id":7}`},
		},
		"raw entities inside script preserved": {
			doc:  `<script type="application/ld+json">{"description":"a&nbsp;b &amp; c"}</script>`,
			want: []string{`{"description":"a&nbsp;b &amp; c"}`},
		},
		"empty jsonld script": {
			doc:  `<script type="application/ld+json"></script>`,
			want: []string{``},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ScanBlocks(tc.doc)
			if err != nil {
				t.Fatalf("ScanBlocks err = %v, want nil", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d blocks (%q), want %d (%q)", len(got), got, len(tc.want), tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("block[%d] = %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestScanBlocksTruncation(t *testing.T) {
	t.Run("unterminated ld+json script", func(t *testing.T) {
		got, err := ScanBlocks(`<html><head><script type="application/ld+json">{"@type":"JobPosting"`)
		if !errors.Is(err, ErrTruncated) {
			t.Fatalf("err = %v, want ErrTruncated", err)
		}
		if len(got) != 0 {
			t.Fatalf("got %q, want no partial block", got)
		}
	})

	t.Run("unterminated non-ld script", func(t *testing.T) {
		got, err := ScanBlocks(`<html><head><script>var x = 1;`)
		if !errors.Is(err, ErrTruncated) {
			t.Fatalf("err = %v, want ErrTruncated", err)
		}
		if len(got) != 0 {
			t.Fatalf("got %q, want none", got)
		}
	})

	t.Run("complete block before unterminated script", func(t *testing.T) {
		doc := `<script type="application/ld+json">{"id":1}</script><script type="application/ld+json">{"id":2`
		got, err := ScanBlocks(doc)
		if !errors.Is(err, ErrTruncated) {
			t.Fatalf("err = %v, want ErrTruncated", err)
		}
		if len(got) != 1 || got[0] != `{"id":1}` {
			t.Fatalf("got %q, want [%q]", got, `{"id":1}`)
		}
	})

	t.Run("HTML5 recovery on unterminated comment and opening tag yields no error", func(t *testing.T) {
		for _, doc := range []string{
			`<html><!-- <script type="application/ld+json">{"id":1}</script>`,
			`<html><script type="application/ld+json"`,
		} {
			got, err := ScanBlocks(doc)
			if err != nil || len(got) != 0 {
				t.Fatalf("ScanBlocks(%q) = (%q, %v), want (nil, nil)", doc, got, err)
			}
		}
	})
}

func TestStringListTakesOneOrMany(t *testing.T) {
	var l StringList
	if err := l.UnmarshalJSON([]byte(`"JobPosting"`)); err != nil || len(l) != 1 {
		t.Fatalf("%v %v", l, err)
	}
	if err := l.UnmarshalJSON([]byte(`["Thing","JobPosting"]`)); err != nil || !IsJobPosting(l) {
		t.Fatalf("%v %v", l, err)
	}
	if err := l.UnmarshalJSON([]byte(`7`)); err == nil {
		t.Fatal("a number read as a string list")
	}
}

func TestParseDateKindSupportsZonelessISO8601(t *testing.T) {
	got, dateOnly, err := ParseDateKind("2026-10-27T14:30:00")
	want := time.Date(2026, 10, 27, 14, 30, 0, 0, time.UTC)
	if err != nil || dateOnly || !got.Equal(want) || got.Location() != time.UTC {
		t.Fatalf("zoneless = (%v, %v, %v), want (%v, false, nil)", got, dateOnly, err, want)
	}
	got, dateOnly, err = ParseDateKind("2026-10-27")
	wantDate := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	if err != nil || !dateOnly || !got.Equal(wantDate) {
		t.Fatalf("dateOnly = (%v, %v, %v), want (%v, true, nil)", got, dateOnly, err, wantDate)
	}
	if got, err := ParseDate("2026-10-27T14:30:00"); err != nil || !got.Equal(want) {
		t.Fatalf("ParseDate(zoneless) = (%v, %v), want %v", got, err, want)
	}
}

func TestExtractSchemaOrgVariants(t *testing.T) {
	t.Run("graph wrapper, Country object, prefixed type, single jobLocation, zoneless date, control chars", func(t *testing.T) {
		doc := `<script type="application/ld+json">{
			"@context": "https://schema.org",
			"@graph": [
				{"@type": "Organization", "name": "Acme"},
				{
					"@type": "https://schema.org/JobPosting",
					"title": "Systems Engineer",
					"description": "<p>Build` + "\t" + `fast` + "\n" + `systems.</p>",
					"datePosted": "2026-10-27T14:30:00",
					"validThrough": "2026-12-31",
					"hiringOrganization": {"@type": "Organization", "name": "Acme Corp"},
					"jobLocation": {
						"@type": "Place",
						"address": {
							"@type": "PostalAddress",
							"addressLocality": "Austin",
							"addressRegion": "TX",
							"addressCountry": {"@type": "Country", "name": "US"}
						}
					},
					"jobLocationType": ["TELECOMMUTE"],
					"employmentType": "FULL_TIME",
					"occupationalCategory": "Engineering",
					"url": "https://careers.acme.test/jobs/1"
				}
			]
		}</script>`
		posts := Extract(doc)
		if len(posts) != 1 {
			t.Fatalf("got %d postings, want 1", len(posts))
		}
		jp := posts[0]
		if jp.Title != "Systems Engineer" || jp.HiringOrganization != "Acme Corp" ||
			!strings.Contains(jp.Description, "Build fast systems.") ||
			jp.DatePosted != "2026-10-27T14:30:00" || jp.ValidThrough != "2026-12-31" ||
			!jp.IsRemote() || jp.String("occupationalCategory") != "Engineering" {
			t.Fatalf("unexpected posting: %+v", jp)
		}
		if len(jp.Locations) != 1 || jp.Locations[0].Address.Locality != "Austin" ||
			jp.Locations[0].Address.Region != "TX" || jp.Locations[0].Address.Country != "US" {
			t.Fatalf("unexpected locations: %+v", jp.Locations)
		}
		if len(jp.URL) != 1 || jp.URL[0] != "https://careers.acme.test/jobs/1" {
			t.Fatalf("unexpected URLs: %+v", jp.URL)
		}
	})

	t.Run("top-level array and schema prefix preserve document order", func(t *testing.T) {
		doc := `<script type="application/ld+json">[
			{"@type": "schema:JobPosting", "title": "First"},
			{"@type": ["Thing", "http://schema.org/JobPosting"], "title": "Second"}
		]</script>`
		posts := Extract(doc)
		if len(posts) != 2 || posts[0].Title != "First" || posts[1].Title != "Second" {
			t.Fatalf("got %+v", posts)
		}
	})

	t.Run("leading nul outside string rejected", func(t *testing.T) {
		posts := ExtractBlocks([]string{"\x00" + `{"@type":"JobPosting","title":"No"}`})
		if len(posts) != 0 {
			t.Fatalf("expected leading NUL outside string to be rejected, got %+v", posts)
		}
	})

	t.Run("recursion caps enforced", func(t *testing.T) {
		deep := strings.Repeat(`{"a":`, MaxParseDepth+5) + `{"@type":"JobPosting","title":"Deep"}` + strings.Repeat(`}`, MaxParseDepth+5)
		if posts := ExtractBlocks([]string{deep}); len(posts) != 0 {
			t.Fatalf("expected parse depth cap to reject block, got %+v", posts)
		}
		walkDeep := strings.Repeat(`{"a":`, MaxDepth+1) + `{"@type":"JobPosting","title":"WalkDeep"}` + strings.Repeat(`}`, MaxDepth+1)
		if posts := ExtractBlocks([]string{walkDeep}); len(posts) != 0 {
			t.Fatalf("expected walk depth cap to skip node, got %+v", posts)
		}
	})
}

// Ported from #397: the type check strips schema.org IRI/CURIE prefixes and
// ignores case, and does not accept another vocabulary's JobPosting.
func TestIsJobPostingStripsSchemaPrefixesAndIgnoresCase(t *testing.T) {
	for _, good := range []StringList{
		{"JobPosting"}, {"jobposting"}, {"JOBPOSTING"},
		{"https://schema.org/JobPosting"}, {"http://schema.org/JobPosting"},
		{"https://www.schema.org/JobPosting"}, {"http://www.schema.org/JobPosting"},
		{"schema:JobPosting"}, {"HTTPS://SCHEMA.ORG/jobposting"}, {"SCHEMA:JobPosting"},
		{"Thing", "https://schema.org/JobPosting"},
	} {
		if !IsJobPosting(good) {
			t.Errorf("IsJobPosting(%v) = false, want true", good)
		}
	}
	for _, bad := range []StringList{
		{}, {""}, {"Organization"}, {"https://evil.example/JobPosting"},
		{"https://schema.org/JobPostingExtra"}, {"schema:"},
	} {
		if IsJobPosting(bad) {
			t.Errorf("IsJobPosting(%v) = true, want false", bad)
		}
	}
}

// Ported from #397: a JobPosting inside @context is not read, one past
// MaxDepth is not read, a Country object names the country, and a malformed
// block is passed over.
func TestExtractSkipsContextDepthAndMalformed(t *testing.T) {
	ctxOnly := `{"@context":{"@graph":[{"@type":"JobPosting","title":"FromContext"}]},"@graph":[{"@type":"WebSite"},{"@type":"schema:JobPosting","title":"Real","jobLocation":{"@type":"Place","address":{"addressLocality":"Austin","addressRegion":"TX","addressCountry":{"@type":"Country","name":"US"}}}}]}`
	got := ExtractBlocks([]string{ctxOnly})
	if len(got) != 1 || got[0].Title != "Real" {
		t.Fatalf("got %+v, want the one @graph JobPosting", got)
	}
	if loc := Locations(got[0].Locations, 5); loc != "Austin, TX, US" {
		t.Fatalf("Locations = %q, want %q", loc, "Austin, TX, US")
	}
	deep := strings.Repeat("[", MaxDepth+3) + `{"@type":"JobPosting","title":"TooDeep"}` + strings.Repeat("]", MaxDepth+3)
	if got := ExtractBlocks([]string{deep}); len(got) != 0 {
		t.Fatalf("got %+v past MaxDepth, want none", got)
	}
	tooNested := strings.Repeat("[", MaxParseDepth+5) + strings.Repeat("]", MaxParseDepth+5)
	for _, bad := range []string{`{"@type":"JobPosting",`, "   ", tooNested, `{"@type":"JobPosting"} {}`} {
		if got := ExtractBlocks([]string{bad}); len(got) != 0 {
			t.Errorf("ExtractBlocks(%.40q) = %+v, want none", bad, got)
		}
	}
}

func TestFormatPlace(t *testing.T) {
	mkAddr := func(loc, reg, cty string) Place {
		var p Place
		p.Address.Locality, p.Address.Region, p.Address.Country = loc, reg, cty
		return p
	}
	for name, tc := range map[string]struct {
		in   Place
		want string
	}{
		"structured address": {
			in:   mkAddr("Austin", "TX", "US"),
			want: "Austin, TX, US",
		},
		"comma segment dedup country in locality": {
			in:   mkAddr("London, United Kingdom", "", "United Kingdom"),
			want: "London, United Kingdom",
		},
		"comma segment dedup case insensitive": {
			in:   mkAddr("New York, NY", "ny", "US"),
			want: "New York, NY, US",
		},
		"structured takes precedence over text and name": {
			in: Place{
				Name:        "HQ",
				AddressText: "Plain",
				Address: struct {
					Locality string `json:"addressLocality"`
					Region   string `json:"addressRegion"`
					Country  string `json:"addressCountry"`
				}{Locality: "Berlin", Country: "DE"},
			},
			want: "Berlin, DE",
		},
		"address text fallback": {
			in:   Place{AddressText: "Paris, France", Name: "Paris Office"},
			want: "Paris, France",
		},
		"name fallback when address text empty": {
			in:   Place{Name: "San Francisco HQ"},
			want: "San Francisco HQ",
		},
		"name fallback when address text whitespace only": {
			in:   Place{AddressText: "  \t\n ", Name: "San Francisco HQ"},
			want: "San Francisco HQ",
		},
		"entities decoded once and whitespace collapsed": {
			in:   mkAddr("St&#39;s\t\n  Bay", "A&amp;lt;B", "US"),
			want: "St's Bay, A&lt;B, US",
		},
		"control characters stripped": {
			in:   Place{AddressText: "Zurich\x00,\x07 Switzerland"},
			want: "Zurich, Switzerland",
		},
		"empty place": {
			in:   Place{},
			want: "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := FormatPlace(tc.in); got != tc.want {
				t.Fatalf("FormatPlace(%+v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	t.Run("oversized single field capped at MaxTitle", func(t *testing.T) {
		got := FormatPlace(Place{AddressText: strings.Repeat("a", srcutil.MaxTitle+100)})
		if len(got) != srcutil.MaxTitle {
			t.Fatalf("len(FormatPlace) = %d, want %d", len(got), srcutil.MaxTitle)
		}
	})

	t.Run("oversized combined structured fields capped at MaxTitle", func(t *testing.T) {
		got := FormatPlace(mkAddr(
			strings.Repeat("a", 200),
			strings.Repeat("b", 200),
			strings.Repeat("c", 200),
		))
		if len(got) > srcutil.MaxTitle {
			t.Fatalf("len(FormatPlace) = %d, want <= %d", len(got), srcutil.MaxTitle)
		}
	})
}

func TestLocations(t *testing.T) {
	mkAddr := func(loc, reg, cty string) Place {
		var p Place
		p.Address.Locality, p.Address.Region, p.Address.Country = loc, reg, cty
		return p
	}
	places := []Place{
		{},
		mkAddr("Austin", "TX", "US"),
		mkAddr("austin", "tx", "us"),
		{AddressText: "Paris, France"},
		{AddressText: "paris, france"},
		{Name: "Tokyo HQ"},
		{Name: "Extra City"},
	}
	if got := Locations(places, 3); got != "Austin, TX, US; Paris, France; Tokyo HQ" {
		t.Fatalf("Locations(..., 3) = %q, want %q", got, "Austin, TX, US; Paris, France; Tokyo HQ")
	}
	if got := Locations(places, 0); got != "" {
		t.Fatalf("Locations(..., 0) = %q, want empty", got)
	}
	if got := Locations(places, -1); got != "" {
		t.Fatalf("Locations(..., -1) = %q, want empty", got)
	}
}

func TestParsePlacesFallbacks(t *testing.T) {
	doc := `{"@type":"JobPosting","title":"Engineer","jobLocation":[
		"Remote - US",
		{"@type":"Place","address":"Paris, France"},
		{"@type":"Place","name":"Berlin Campus"},
		{"@type":"Place","name":"Tokyo Office","address":{"@type":"PostalAddress"}},
		{"@type":"Place","name":"Ignored Name","address":{"@type":"PostalAddress","addressLocality":"London, United Kingdom","addressCountry":{"@type":"Country","name":"United Kingdom"}}}
	]}`
	posts := ExtractBlocks([]string{doc})
	if len(posts) != 1 {
		t.Fatalf("got %d postings, want 1", len(posts))
	}
	got := posts[0].Locations
	if len(got) != 5 {
		t.Fatalf("got %d places, want 5: %+v", len(got), got)
	}
	if got[0].AddressText != "Remote - US" {
		t.Errorf("place[0] = %+v", got[0])
	}
	if got[1].AddressText != "Paris, France" {
		t.Errorf("place[1] = %+v", got[1])
	}
	if got[2].Name != "Berlin Campus" {
		t.Errorf("place[2] = %+v", got[2])
	}
	if got[3].Name != "Tokyo Office" {
		t.Errorf("place[3] (empty address map) = %+v, want Name=%q", got[3], "Tokyo Office")
	}
	wantLoc := "Remote - US; Paris, France; Berlin Campus; Tokyo Office; London, United Kingdom"
	if loc := Locations(got, 10); loc != wantLoc {
		t.Fatalf("Locations = %q, want %q", loc, wantLoc)
	}
}
