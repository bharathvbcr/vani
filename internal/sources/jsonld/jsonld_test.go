package jsonld

import (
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
	for i := 0; i < MaxBlocks; i++ {
		b.WriteString(`<script type="application/ld+json">{"i":`)
		b.WriteString(strings.Repeat("1", i+1))
		b.WriteString(`}</script>`)
	}
	got20, truncated := BlocksStatus(b.String())
	if truncated != "" {
		t.Fatalf("complete 20-block doc reported truncated=%q", truncated)
	}
	if len(got20) != MaxBlocks {
		t.Fatalf("%d blocks, want %d", len(got20), MaxBlocks)
	}
	for i, blk := range got20 {
		want := `{"i":` + strings.Repeat("1", i+1) + `}`
		if blk != want {
			t.Fatalf("block[%d] = %q, want %q", i, blk, want)
		}
	}

	doc := strings.Repeat(`<script type="application/ld+json">{}</script>`, MaxBlocks+3)
	if got := len(Blocks(doc)); got != MaxBlocks {
		t.Fatalf("%d blocks, want %d", got, MaxBlocks)
	}
}

func TestBlocksSharedTokenizerEdgeCases(t *testing.T) {
	t.Run("long script tags over 1024 bytes do not abort scan", func(t *testing.T) {
		longAttr := strings.Repeat("x", 2048)
		doc := `<script data-track="` + longAttr + `">window.t=1;</script>` +
			`<script data-meta="` + longAttr + `" type="application/ld+json">{"ok":true}</script>`
		blocks, truncated := BlocksStatus(doc)
		if truncated != "" {
			t.Fatalf("unexpected truncated=%q", truncated)
		}
		if len(blocks) != 1 || blocks[0] != `{"ok":true}` {
			t.Fatalf("got %q, want [{\"ok\":true}]", blocks)
		}
	})

	t.Run("commented JSON-LD ignored and does not count toward MaxBlocks", func(t *testing.T) {
		commented := strings.Repeat(`<!-- <script type="application/ld+json">{"fake":true}</script> -->`, MaxBlocks+5)
		doc := commented + `<script type="application/ld+json">{"real":true}</script>`
		blocks, truncated := BlocksStatus(doc)
		if truncated != "" {
			t.Fatalf("unexpected truncated=%q", truncated)
		}
		if len(blocks) != 1 || blocks[0] != `{"real":true}` {
			t.Fatalf("got %q, want [{\"real\":true}]", blocks)
		}
	})

	t.Run("quoted angle brackets inside attributes do not end tag early", func(t *testing.T) {
		doc := `<script data-expr="a>b" data-single='c>d' type="application/ld+json">{"quoted":1}</script>` +
			`<div data-x="<script type='application/ld+json'>{\"fake\":2}</script>"></div>` +
			`<script type='  Application/LD+JSON  ' data-expr="x>y">{"quoted":2}</script>`
		blocks, truncated := BlocksStatus(doc)
		if truncated != "" {
			t.Fatalf("unexpected truncated=%q", truncated)
		}
		if len(blocks) != 2 || blocks[0] != `{"quoted":1}` || blocks[1] != `{"quoted":2}` {
			t.Fatalf("got %q", blocks)
		}
	})

	t.Run("type attribute matched exactly", func(t *testing.T) {
		doc := `<script data-type="application/ld+json">{"wrong":1}</script>` +
			`<script type="text/application/ld+json">{"wrong":2}</script>` +
			`<script type="application/ld+json; charset=utf-8">{"wrong":3}</script>` +
			`<script type="  APPLICATION/LD+JSON ">{"right":1}</script>`
		blocks, truncated := BlocksStatus(doc)
		if truncated != "" {
			t.Fatalf("unexpected truncated=%q", truncated)
		}
		if len(blocks) != 1 || blocks[0] != `{"right":1}` {
			t.Fatalf("got %q, want [{\"right\":1}]", blocks)
		}
	})

	t.Run("BlocksStatus reports truncation on unterminated constructs", func(t *testing.T) {
		for name, doc := range map[string]string{
			"unterminated comment": `<html><!-- cut`,
			"unterminated tag":     `<html><script type="application/ld+json"`,
			"unterminated quote":   `<html><script data-x="cut`,
			"unterminated script":  `<html><script type="application/ld+json">{"a":1}`,
		} {
			t.Run(name, func(t *testing.T) {
				blocks, truncated := BlocksStatus(doc)
				if truncated == "" {
					t.Fatalf("BlocksStatus(%q) returned empty truncated (blocks=%q)", doc, blocks)
				}
			})
		}
	})
}

// Ported from #618 (its golang.org/x/net tokenizer was declined): HTML5 edge
// cases the shared stdlib scanner must also read the same way.
func TestBlocksStatusHTML5EdgeCases(t *testing.T) {
	for name, tc := range map[string]struct {
		doc  string
		want []string
	}{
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
		"blocks kept in document order past the cap": {
			doc:  strings.Repeat(`<script type="application/ld+json">{"a":1}</script>`, 2) + strings.Repeat(`<script type="application/ld+json">{"b":2}</script>`, MaxBlocks),
			want: append([]string{`{"a":1}`, `{"a":1}`}, slicesRepeat(`{"b":2}`, MaxBlocks-2)...),
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, truncated := BlocksStatus(tc.doc)
			if truncated != "" {
				t.Fatalf("truncated = %q, want a complete scan", truncated)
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

	t.Run("complete block kept before an unterminated one", func(t *testing.T) {
		got, truncated := BlocksStatus(`<script type="application/ld+json">{"id":1}</script><script type="application/ld+json">{"id":2`)
		if truncated == "" || len(got) != 1 || got[0] != `{"id":1}` {
			t.Fatalf("got (%q, %q), want one block and a truncation", got, truncated)
		}
	})
}

func slicesRepeat(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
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
