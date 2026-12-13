package amazon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestAmazonShiftedPageAndOverlappingTermsMalformedDedup(t *testing.T) {
	base := fixtureJobs(t)[0]
	mk := func(i int) map[string]any {
		j := map[string]any{}
		for k, v := range base {
			j[k] = v
		}
		id := fmt.Sprint(30000000 + i)
		j["id_icims"], j["job_path"] = id, "/en/jobs/"+id+"/role"
		return j
	}
	badRow := "corrupt-amazon-row"

	// Term "a" has hits=11 across 2 pages:
	// - offset 0: badRow + 9 valid rows (10 distinct)
	// - offset 10: badRow (shifted repeat) + 1 new valid row (11 distinct)
	// Term "b" overlaps with "a":
	// - offset 0: badRow + valid[0] + 1 new valid row (hits=3)
	s, _ := newSource(func(r srctest.Request) (srctest.Reply, bool) {
		u, _ := url.Parse(r.URL)
		q := u.Query()
		term := q.Get("base_query")
		off := 0
		fmt.Sscan(q.Get("offset"), &off)
		var jobs []any
		var hits int
		switch term {
		case "a":
			hits = 11
			if off == 0 {
				jobs = append(jobs, badRow)
				for i := 0; i < 9; i++ {
					jobs = append(jobs, mk(i))
				}
			} else {
				jobs = append(jobs, badRow, mk(9))
			}
		case "b":
			hits = 3
			jobs = []any{badRow, mk(0), mk(10)}
		}
		raw, _ := json.Marshal(map[string]any{"error": nil, "hits": hits, "facets": map[string]any{}, "jobs": jobs})
		return srctest.Reply{Status: 200, Body: raw}, true
	})

	var sinkSkipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		sinkSkipped += n
	})
	got, err := s.List(ctx, board("a", "b"))
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(got) != 11 {
		t.Fatalf("len(got) = %d, want 11 unique valid postings", len(got))
	}
	if sinkSkipped != 1 {
		t.Fatalf("sinkSkipped = %d, want 1 (malformed row charged once)", sinkSkipped)
	}
}
