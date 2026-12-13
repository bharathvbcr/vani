package adzuna

import (
	"context"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestAdzunaDeduplicatesMalformedRowsAcrossShiftedPagesAndTerms(t *testing.T) {
	malformed := `{"id":"not-digits","title":"Bad"}`

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		_, page, q := wire(t, r)
		term := q.Get("what")
		switch term {
		case "t1":
			if page == 1 {
				rows := []string{malformed}
				for i := 0; i < 9; i++ {
					rows = append(rows, rowJSON(fmt.Sprint(1000+i)))
				}
				return srctest.Reply{Status: 200, Body: pageBody(12, rows)}, true
			}
			// Page 2 shifts and repeats malformed + 2 new valid rows.
			rows := []string{malformed, rowJSON("1009"), rowJSON("1010")}
			return srctest.Reply{Status: 200, Body: pageBody(12, rows)}, true
		case "t2":
			// Overlapping term repeats malformed + 9 valid rows (5 overlap, 4 new).
			rows := []string{malformed}
			for i := 6; i < 15; i++ {
				rows = append(rows, rowJSON(fmt.Sprint(1000+i)))
			}
			return srctest.Reply{Status: 200, Body: pageBody(10, rows)}, true
		}
		return srctest.Reply{}, false
	})

	var sinkTotal int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkTotal += skipped
	})
	b := sources.Board{ATS: posting.Adzuna, Token: "gb", Company: "Adzuna", Search: "t1", Searches: []string{"t2"}}
	got, err := newSource(t, d, Options{}).List(ctx, b)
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
