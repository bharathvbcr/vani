package dice

import (
	"context"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestMalformedRowDeduplicatedAcrossPagesAndTerms(t *testing.T) {
	gs := guids(0, 20)
	badGUID := guidOf(999)
	badRow := map[string]any{"guid": badGUID, "title": 12345}

	f := newFake(t, map[string][]string{"a": gs})
	f.search = func(args map[string]any) (answer, bool) {
		kw, _ := args["keyword"].(string)
		pg := int(args["page_number"].(float64))
		switch {
		case kw == "a" && pg == 1:
			data := []any{badRow}
			for _, g := range gs[:19] {
				data = append(data, rowObject(g))
			}
			return answer{sc: map[string]any{
				"data":     data,
				"metadata": map[string]any{"page": 1, "pageSize": pageSize, "total": 21, "totalPages": 2},
			}}, true
		case kw == "a" && pg == 2:
			// Repeats badRow + 1 new valid row -> Added=1, Repeated=1.
			return answer{sc: map[string]any{
				"data":     []any{badRow, rowObject(gs[19])},
				"metadata": map[string]any{"page": 2, "pageSize": pageSize, "total": 21, "totalPages": 2},
			}}, true
		case kw == "b" && pg == 1:
			// Repeats badRow and gs[0] across terms -> BoardNew=0, no second skip!
			return answer{sc: map[string]any{
				"data":     []any{badRow, rowObject(gs[0])},
				"metadata": map[string]any{"page": 1, "pageSize": pageSize, "total": 2, "totalPages": 1},
			}}, true
		}
		return answer{}, false
	}

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		skipped += n
	})
	ctx, counted := srcutil.CountBadRows(ctx)
	got, err := src(f.doer(), nil).List(ctx, diceBoard("a", "b"))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 20 {
		t.Fatalf("got %d postings, want 20", len(got))
	}
	if skipped != 1 {
		t.Fatalf("sink skipped = %d, want 1", skipped)
	}
	// Total must be 21 (not doubled by DetailStep!).
	if lc := counted(); lc.Total != 21 || lc.Skipped != 1 {
		t.Fatalf("CountBadRows = %+v, want Total=21 Skipped=1", lc)
	}
}

func TestDiceFailsClosedAboveCombinedTenPercentSkips(t *testing.T) {
	// 100 listed rows: 6 bad in search + 4 bad in detail = 10/100 (at bound) -> succeeds.
	// 100 listed rows: 6 bad in search + 5 bad in detail = 11/100 (over bound) -> fails closed!
	runCase := func(t *testing.T, searchBad, detailBad int) (int, int, srcutil.ListingCount, error) {
		t.Helper()
		gs := guids(0, 100)
		badSearch := make(map[string]bool)
		for i := range searchBad {
			badSearch[gs[i]] = true
		}
		badDetail := make(map[string]bool)
		for i := searchBad; i < searchBad+detailBad; i++ {
			badDetail[gs[i]] = true
		}
		f := newFake(t, map[string][]string{"ml": gs})
		f.edit = func(g string, row map[string]any) {
			if badSearch[g] {
				row["title"] = "" // fails jobRow.check -> bad.Bad
			}
		}
		f.detail = func(g string) (answer, bool) {
			if badDetail[g] {
				// Missing description -> MarkBadRow -> DetailStep bad.Bad
				return answer{sc: map[string]any{"skills": []any{}}}, true
			}
			return answer{}, false
		}
		var skipped int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
			skipped += n
		})
		ctx, counted := srcutil.CountBadRows(ctx)
		got, err := src(f.doer(), nil).List(ctx, diceBoard("ml"))
		return len(got), skipped, counted(), err
	}

	got, skipped, lc, err := runCase(t, 6, 4)
	if err != nil {
		t.Fatalf("6 search + 4 detail = 10 of 100 failed: %v", err)
	}
	if got != 90 || skipped != 10 || lc.Total != 100 || lc.Skipped != 10 {
		t.Fatalf("at bound: got=%d skipped=%d lc=%+v, want got=90 skipped=10 Total=100 Skipped=10", got, skipped, lc)
	}

	_, skippedOver, lcOver, err := runCase(t, 6, 5)
	if err == nil {
		t.Fatal("6 search + 5 detail = 11 of 100 did not fail closed")
	}
	if skippedOver != 0 {
		t.Fatalf("failed board reported %d skipped to sink, want 0", skippedOver)
	}
	if lcOver.Total != 100 {
		t.Fatalf("CountBadRows Total = %d, want 100 (no double-counting)", lcOver.Total)
	}
}
