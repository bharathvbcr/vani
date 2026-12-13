package dice

import (
	"context"
	"errors"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDiceCombinedSearchDetailAndStorableBadRowCap(t *testing.T) {
	b := diceBoard("go")

	// 20 search rows: MaxGone(20) = 2.
	// Case 1: 1 bad in search + 1 bad in detail = 2/20 -> succeeds, and
	// CountBadRows reports single-counted Total=20, Skipped=2.
	t.Run("within combined 10% cap reports single total", func(t *testing.T) {
		gs := guids(0, 20)
		f := newFake(t, map[string][]string{"go": gs})
		f.edit = func(g string, row map[string]any) {
			if g == gs[0] {
				row["title"] = "" // bad in search
			}
		}
		f.detail = func(g string) (answer, bool) {
			if g == gs[1] {
				return answer{sc: map[string]any{"skills": []any{}}}, true // no description -> bad in detail
			}
			return answer{}, false
		}
		var sinkSkipped int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
			sinkSkipped += n
		})
		ctx, counted := srcutil.CountBadRows(ctx)

		got, err := src(f.doer(), nil).List(ctx, b)
		if err != nil {
			t.Fatalf("unexpected error at 2/20 combined bad rows: %v", err)
		}
		if len(got) != 18 {
			t.Fatalf("len(got) = %d, want 18", len(got))
		}
		lc := counted()
		if lc != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
			t.Fatalf("CountBadRows = %+v, want {Total:20 Skipped:2 Used:true}", lc)
		}
		if sinkSkipped != 2 {
			t.Fatalf("sinkSkipped = %d, want 2", sinkSkipped)
		}

		// Simulate storableListing evaluating one more bad row against the
		// single-counted listing total: 2 prior + 1 storable = 3 > MaxGone(20) = 2.
		storableTotal := max(lc.Total, len(got)+lc.Skipped)
		storableRows := srcutil.NewRowsAfter(ctx, b, storableTotal, lc.Skipped)
		if err := storableRows.Bad(errors.New("unstorable posting")); err == nil {
			t.Fatal("storableListing did not fail closed on 3rd combined bad row of 20")
		}
	})

	// Case 2: 1 bad in search + 2 bad in detail = 3/20 > MaxGone(20)=2 -> fails closed.
	t.Run("over combined 10% cap fails closed", func(t *testing.T) {
		gs := guids(0, 20)
		f := newFake(t, map[string][]string{"go": gs})
		f.edit = func(g string, row map[string]any) {
			if g == gs[0] {
				row["title"] = "" // 1 bad in search
			}
		}
		f.detail = func(g string) (answer, bool) {
			if g == gs[1] || g == gs[2] {
				return answer{sc: map[string]any{"skills": []any{}}}, true // 2 bad in detail
			}
			return answer{}, false
		}
		var sinkCalls int
		ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) {
			sinkCalls++
		})
		ctx, counted := srcutil.CountBadRows(ctx)

		if _, err := src(f.doer(), nil).List(ctx, b); err == nil {
			t.Fatal("expected failure when combined search + detail bad rows (3/20) exceed 10%")
		}
		if lc := counted(); lc.Total != 20 {
			t.Fatalf("CountBadRows.Total = %d, want 20 (single-counted)", lc.Total)
		}
		if sinkCalls != 0 {
			t.Fatalf("sinkCalls = %d, want 0 on failed board", sinkCalls)
		}
	})
}

func TestDiceShiftedPageAndOverlappingTermsMalformedDedup(t *testing.T) {
	// Term "a" spans 2 pages (pageSize=50, total=52). Page 1 has 1 decode-error
	// row ("not-an-object") and 49 valid rows. Page 2 shifts and repeats that
	// exact decode-error row plus 2 new valid rows (51 distinct valid + 1 bad = 52).
	// Term "b" overlaps with Term "a", returning the same decode-error row plus
	// 1 overlapping valid row and 1 new valid row.
	gs := guids(0, 55)
	badRow := "not-an-object"

	f := newFake(t, nil)
	f.search = func(args map[string]any) (answer, bool) {
		kw, _ := args["keyword"].(string)
		page := int(args["page_number"].(float64))
		switch kw {
		case "a":
			if page == 1 {
				data := make([]any, 0, 50)
				data = append(data, badRow)
				for i := 0; i < 49; i++ {
					data = append(data, rowObject(gs[i]))
				}
				return answer{sc: map[string]any{
					"data":     data,
					"metadata": map[string]any{"page": 1, "pageSize": pageSize, "total": 52, "totalPages": 2},
				}}, true
			}
			// Page 2 repeats badRow (shifted) + 2 new valid rows.
			data := []any{badRow, rowObject(gs[49]), rowObject(gs[50])}
			return answer{sc: map[string]any{
				"data":     data,
				"metadata": map[string]any{"page": 2, "pageSize": pageSize, "total": 52, "totalPages": 2},
			}}, true
		case "b":
			// Overlapping term repeats badRow and gs[0], plus 1 new valid row gs[51].
			data := []any{badRow, rowObject(gs[0]), rowObject(gs[51])}
			return answer{sc: map[string]any{
				"data":     data,
				"metadata": map[string]any{"page": 1, "pageSize": pageSize, "total": 3, "totalPages": 1},
			}}, true
		}
		return answer{}, false
	}

	var sinkSkipped int
	var stats Stats
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		sinkSkipped += n
	})
	got, err := src(f.doer(), &Options{Report: func(_ sources.Board, st Stats) { stats = st }}).List(ctx, diceBoard("a", "b"))
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(got) != 52 {
		t.Fatalf("len(got) = %d, want 52 unique valid postings", len(got))
	}
	if sinkSkipped != 1 {
		t.Fatalf("sinkSkipped = %d, want 1 (malformed row charged once across shifted page and overlapping term)", sinkSkipped)
	}
	if stats.Repeated != 1 {
		t.Fatalf("stats.Repeated = %d, want 1 (shifted malformed row counted as repeat)", stats.Repeated)
	}
}
