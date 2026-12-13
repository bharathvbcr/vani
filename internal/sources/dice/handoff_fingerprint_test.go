package dice

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDiceCombinedSearchAndDetailBadRowBound(t *testing.T) {
	// 100 search rows: 6 bad search rows (empty title) + 6 bad detail rows (no description).
	// Combined 12% > MaxGone(100)=10 must fail immediately with a MaxGone error.
	all := guids(0, 100)
	badSearch := map[string]bool{}
	for i := 0; i < 6; i++ {
		badSearch[all[i]] = true
	}
	badDetail := map[string]bool{}
	for i := 6; i < 12; i++ {
		badDetail[all[i]] = true
	}

	f := newFake(t, map[string][]string{"ml": all})
	f.edit = func(g string, row map[string]any) {
		if badSearch[g] {
			row["title"] = "   "
		}
	}
	f.detail = func(g string) (answer, bool) {
		if badDetail[g] {
			return answer{sc: map[string]any{"skills": []any{}}}, true
		}
		return answer{}, false
	}

	var sinkCalls []int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkCalls = append(sinkCalls, skipped)
	})
	ctx, count := srcutil.CountBadRows(ctx)

	_, err := src(f.doer(), nil).List(ctx, diceBoard("ml"))
	if err == nil || !strings.Contains(err.Error(), "11 bad rows of 100") {
		t.Fatalf("6%% search + 6%% detail: got err=%v, want 11 bad rows of 100", err)
	}
	if len(sinkCalls) != 0 {
		t.Fatalf("failed board reported to sink: %v", sinkCalls)
	}
	if lc := count(); lc.Total != 100 {
		t.Fatalf("CountBadRows.Total = %d, want 100 (no double counting)", lc.Total)
	}
}

func TestDiceCountBadRowsExactAcrossSearchAndDetail(t *testing.T) {
	// 100 search rows: 5 bad search rows + 3 bad detail rows -> succeeds with 92 postings,
	// CountBadRows.Total == 100 (not 195), CountBadRows.Skipped == 8.
	all := guids(0, 100)
	badSearch := map[string]bool{}
	for i := 0; i < 5; i++ {
		badSearch[all[i]] = true
	}
	badDetail := map[string]bool{}
	for i := 5; i < 8; i++ {
		badDetail[all[i]] = true
	}

	f := newFake(t, map[string][]string{"ml": all})
	f.edit = func(g string, row map[string]any) {
		if badSearch[g] {
			row["title"] = "  "
		}
	}
	f.detail = func(g string) (answer, bool) {
		if badDetail[g] {
			return answer{sc: map[string]any{"skills": []any{}}}, true
		}
		return answer{}, false
	}

	var sinkTotal int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkTotal += skipped
	})
	ctx, count := srcutil.CountBadRows(ctx)

	got, err := src(f.doer(), nil).List(ctx, diceBoard("ml"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 92 {
		t.Fatalf("listed %d postings, want 92", len(got))
	}
	if sinkTotal != 8 {
		t.Fatalf("sink total = %d, want 8", sinkTotal)
	}
	if lc := count(); lc.Total != 100 || lc.Skipped != 8 || !lc.Used {
		t.Fatalf("CountBadRows = %+v, want Total=100 Skipped=8 Used=true", lc)
	}
}

func TestDiceDeduplicatesMalformedAndInvalidGUIDRowsAcrossPagesAndTerms(t *testing.T) {
	// Shifted page 1->2 repeats both a malformed JSON row and an invalid-GUID row;
	// overlapping second term also returns both bad rows.
	// Each bad row must increment Stats.Read (ApproxPager) once per term and Rows.Bad once overall.
	malformedRow := map[string]any{"guid": guidOf(999), "title": 12345} // title wrong type -> DecodedRow.Err
	invalidGUIDRow := rowObject(guidOf(998))
	invalidGUIDRow["guid"] = "not-a-uuid"

	f := newFake(t, nil)
	f.search = func(args map[string]any) (answer, bool) {
		kw, _ := args["keyword"].(string)
		page := int(args["page_number"].(float64))
		per := int(args["jobs_per_page"].(float64))
		switch kw {
		case "term1":
			if page == 1 {
				data := []any{malformedRow, invalidGUIDRow}
				for i := 0; i < 18; i++ {
					data = append(data, rowObject(guidOf(i)))
				}
				return answer{sc: map[string]any{
					"data":     data,
					"metadata": map[string]any{"page": 1, "pageSize": per, "total": 25, "totalPages": 2},
				}}, true
			}
			// Page 2 shifts and repeats malformedRow and invalidGUIDRow plus 5 new valid rows.
			data := []any{malformedRow, invalidGUIDRow}
			for i := 18; i < 23; i++ {
				data = append(data, rowObject(guidOf(i)))
			}
			return answer{sc: map[string]any{
				"data":     data,
				"metadata": map[string]any{"page": 2, "pageSize": per, "total": 25, "totalPages": 2},
			}}, true
		case "term2":
			// Overlapping term returns the same two bad rows plus 18 valid rows (10 overlap, 8 new).
			data := []any{malformedRow, invalidGUIDRow}
			for i := 15; i < 33; i++ {
				data = append(data, rowObject(guidOf(i)))
			}
			return answer{sc: map[string]any{
				"data":     data,
				"metadata": map[string]any{"page": 1, "pageSize": per, "total": 20, "totalPages": 1},
			}}, true
		}
		return answer{}, false
	}

	var sinkTotal int
	var reported Stats
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkTotal += skipped
	})
	ctx, count := srcutil.CountBadRows(ctx)

	got, err := src(f.doer(), &Options{Report: func(_ sources.Board, st Stats) { reported = st }}).List(ctx, diceBoard("term1", "term2"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Unique valid jobs: guidOf(0..32) = 33 postings.
	if len(got) != 33 {
		t.Fatalf("listed %d postings, want 33", len(got))
	}
	// Each bad row was charged to Rows.Bad exactly once (total 2, not 6).
	if sinkTotal != 2 {
		t.Fatalf("sinkTotal = %d, want 2", sinkTotal)
	}
	if lc := count(); lc.Skipped != 2 {
		t.Fatalf("CountBadRows.Skipped = %d, want 2", lc.Skipped)
	}
	// term1 read 25 (2 bad + 23 valid; 2 shifted bad rows counted as Repeated), term2 read 20 -> total Read 45, Repeated 2.
	if reported.Read != 45 || reported.Repeated != 2 {
		t.Fatalf("Stats Read=%d Repeated=%d, want Read=45 Repeated=2", reported.Read, reported.Repeated)
	}
}
