package jsonld

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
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

func TestParseDateReadsZonelessISO8601AsUTC(t *testing.T) {
	got, err := ParseDate("2026-10-27T14:30:45")
	want := time.Date(2026, 10, 27, 14, 30, 45, 0, time.UTC)
	if err != nil || !got.Equal(want) || got.Location() != time.UTC {
		t.Fatalf("got %v (loc %v), %v; want %v UTC", got, got.Location(), err, want)
	}
}

func TestCountryUnmarshalsStringAndObject(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want Country
	}{
		"plain string":   {`"US"`, "US"},
		"country object": {`{"@type":"Country","name":"United States"}`, "United States"},
		"object no name": {`{"@type":"Country"}`, ""},
		"null":           {`null`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var c Country
			if err := json.Unmarshal([]byte(tc.raw), &c); err != nil || c != tc.want {
				t.Fatalf("Unmarshal(%s) = %q, %v; want %q", tc.raw, c, err, tc.want)
			}
		})
	}
	for _, bad := range []string{`123`, `["US"]`, `true`, `{"name":42}`} {
		var c Country
		if err := json.Unmarshal([]byte(bad), &c); err == nil {
			t.Errorf("Unmarshal(%s) succeeded with %q, want error", bad, c)
		}
	}

	var pl PlaceList
	raw := `{"@type":"Place","address":{"addressLocality":"Austin","addressRegion":"TX","addressCountry":{"@type":"Country","name":"US"}}}`
	if err := json.Unmarshal([]byte(raw), &pl); err != nil {
		t.Fatalf("PlaceList unmarshal: %v", err)
	}
	if got := Locations(pl, 5); got != "Austin, TX, US" {
		t.Fatalf("Locations = %q, want %q", got, "Austin, TX, US")
	}
}

func TestIsJobPostingStripsSchemaPrefixesAndIgnoresCase(t *testing.T) {
	for _, good := range []StringList{
		{"JobPosting"},
		{"jobposting"},
		{"JOBPOSTING"},
		{"https://schema.org/JobPosting"},
		{"http://schema.org/JobPosting"},
		{"https://www.schema.org/JobPosting"},
		{"http://www.schema.org/JobPosting"},
		{"schema:JobPosting"},
		{"HTTPS://SCHEMA.ORG/jobposting"},
		{"SCHEMA:JobPosting"},
		{"Thing", "https://schema.org/JobPosting"},
	} {
		if !IsJobPosting(good) {
			t.Errorf("IsJobPosting(%v) = false, want true", good)
		}
	}
	for _, bad := range []StringList{
		{},
		{""},
		{"Organization"},
		{"https://evil.example/JobPosting"},
		{"https://schema.org/JobPostingExtra"},
	} {
		if IsJobPosting(bad) {
			t.Errorf("IsJobPosting(%v) = true, want false", bad)
		}
	}
}

func TestJobPostingCandidates(t *testing.T) {
	t.Run("flat object with raw tab", func(t *testing.T) {
		cands, err := JobPostingCandidates(`{"@type":"JobPosting","title":"Eng","description":"a` + "\t" + `b"}`)
		if err != nil || len(cands) != 1 {
			t.Fatalf("got %d cands, err=%v", len(cands), err)
		}
		var v struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		}
		if err := json.Unmarshal(cands[0], &v); err != nil || v.Title != "Eng" || v.Description != "a b" {
			t.Fatalf("decoded %+v, err=%v", v, err)
		}
	})

	t.Run("top-level array", func(t *testing.T) {
		block := `[{"@type":"Organization","name":"Acme"},{"@type":"https://schema.org/JobPosting","title":"SWE"}]`
		cands, err := JobPostingCandidates(block)
		if err != nil || len(cands) != 1 {
			t.Fatalf("got %d cands, err=%v", len(cands), err)
		}
	})

	t.Run("@graph wrapper skips @context", func(t *testing.T) {
		block := `{
			"@context": {"@graph": [{"@type": "JobPosting", "title": "FakeFromContext"}]},
			"@graph": [
				{"@type": "WebSite", "name": "Careers"},
				{"@type": "schema:JobPosting", "title": "RealRole"}
			]
		}`
		cands, err := JobPostingCandidates(block)
		if err != nil || len(cands) != 1 {
			t.Fatalf("got %d cands, err=%v", len(cands), err)
		}
		var v struct {
			Title string `json:"title"`
		}
		if err := json.Unmarshal(cands[0], &v); err != nil || v.Title != "RealRole" {
			t.Fatalf("got %+v, err=%v", v, err)
		}
	})

	t.Run("depth cap bounds recursion", func(t *testing.T) {
		deep := strings.Repeat("[", MaxDepth+3) + `{"@type":"JobPosting","title":"TooDeep"}` + strings.Repeat("]", MaxDepth+3)
		cands, err := JobPostingCandidates(deep)
		if err != nil || len(cands) != 0 {
			t.Fatalf("got %d cands, err=%v; want 0 beyond MaxDepth", len(cands), err)
		}
	})

	t.Run("malformed JSON returns error", func(t *testing.T) {
		if _, err := JobPostingCandidates(`{"@type":"JobPosting",`); err == nil {
			t.Fatal("expected error for malformed JSON")
		}
		if _, err := JobPostingCandidates(`   `); err == nil {
			t.Fatal("expected error for empty block")
		}
	})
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
	doc := strings.Repeat(`<script type="application/ld+json">{}</script>`, MaxBlocks+3)
	if got := len(Blocks(doc)); got != MaxBlocks {
		t.Fatalf("%d blocks, want %d", got, MaxBlocks)
	}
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
