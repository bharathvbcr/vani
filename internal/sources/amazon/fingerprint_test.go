package amazon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestAmazonDeduplicatesMalformedRowsAcrossShiftedPagesAndTerms(t *testing.T) {
	base := fixtureJobs(t)[0]
	good := func(id int) string {
		j := map[string]any{}
		for k, v := range base {
			j[k] = v
		}
		s := fmt.Sprint(30000000 + id)
		j["id_icims"], j["job_path"] = s, "/en/jobs/"+s+"/role"
		raw, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	malformed := `{"id_icims":"bad","locations":"not-an-array"}`

	s, _ := newSource(func(r srctest.Request) (srctest.Reply, bool) {
		u, _ := url.Parse(r.URL)
		q := u.Query()
		term := q.Get("base_query")
		offset := q.Get("offset")
		switch term {
		case "t1":
			if offset == "0" {
				rows := []string{malformed}
				for i := 0; i < 9; i++ {
					rows = append(rows, good(i))
				}
				return srctest.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"error":null,"hits":12,"facets":{},"jobs":[%s]}`, strings.Join(rows, ",")))}, true
			}
			// Page 2 shifts and repeats malformed + 2 new valid rows.
			rows := []string{malformed, good(9), good(10)}
			return srctest.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"error":null,"hits":12,"facets":{},"jobs":[%s]}`, strings.Join(rows, ",")))}, true
		case "t2":
			// Overlapping term repeats malformed + 9 valid rows (5 overlap, 4 new).
			rows := []string{malformed}
			for i := 6; i < 15; i++ {
				rows = append(rows, good(i))
			}
			return srctest.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"error":null,"hits":10,"facets":{},"jobs":[%s]}`, strings.Join(rows, ",")))}, true
		}
		return srctest.Reply{}, false
	})

	var sinkTotal int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkTotal += skipped
	})
	b := sources.Board{ATS: posting.Amazon, Token: "amazon", Company: "Amazon", Search: "t1", Searches: []string{"t2"}}
	got, err := s.List(ctx, b)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 15 {
		t.Fatalf("got %d postings, want 15", len(got))
	}
	if sinkTotal != 1 {
		t.Fatalf("sinkTotal = %d, want 1", sinkTotal)
	}
}
