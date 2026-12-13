package adzuna

import (
	"context"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestAdzunaShiftedPageAndOverlappingTermsMalformedDedup(t *testing.T) {
	badRow := `"corrupt-adzuna-row"`

	// Term "a" has count=11 across 2 pages:
	// - page 1: badRow + 9 valid rows (10 distinct)
	// - page 2: badRow (shifted repeat) + 1 new valid row (11 distinct)
	// Term "b" overlaps with "a":
	// - page 1: badRow + valid[0] + 1 new valid row (count=3)
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		_, p, q := wire(t, r)
		term := q.Get("what")
		switch term {
		case "a":
			if p == 1 {
				rows := []string{badRow}
				for i := 0; i < 9; i++ {
					rows = append(rows, rowJSON(fmt.Sprint(500000+i)))
				}
				return srctest.Reply{Status: 200, Body: pageBody(11, rows)}, true
			}
			return srctest.Reply{Status: 200, Body: pageBody(11, []string{badRow, rowJSON("500009")})}, true
		case "b":
			return srctest.Reply{Status: 200, Body: pageBody(3, []string{badRow, rowJSON("500000"), rowJSON("500010")})}, true
		}
		t.Fatalf("unexpected term %q page %d", term, p)
		return srctest.Reply{}, false
	})

	s := newSource(t, d, Options{})
	var sinkSkipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		sinkSkipped += n
	})
	b := board
	b.Search = ""
	b.Searches = []string{"a", "b"}
	got, err := s.List(ctx, b)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(got) != 11 {
		t.Fatalf("len(got) = %d, want 11 unique valid postings", len(got))
	}
	if sinkSkipped != 1 {
		t.Fatalf("sinkSkipped = %d, want 1 (malformed row charged once across shifted page and overlapping term)", sinkSkipped)
	}
}
