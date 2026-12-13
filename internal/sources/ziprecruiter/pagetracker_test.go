package ziprecruiter

import (
	"context"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestMalformedRowDeduplicatedAcrossPagesAndTermsAndStopsBelowPageSize(t *testing.T) {
	badObj := fmt.Sprintf(`{"listing_key":%q,"title":12345}`, key("bad-row"))
	f := &fake{t: t, call: func(args map[string]any) srctest.Reply {
		term, _ := args["job_role"].(string)
		off := offsetOf(args)
		switch {
		case term == "a" && off == 0:
			return result(page("OK", 10, []string{
				badObj,
				zrRow(key("a1"), "A1"),
				zrRow(key("a2"), "A2"),
				zrRow(key("a3"), "A3"),
				zrRow(key("a4"), "A4"),
			}))
		case term == "a" && off == 5:
			// Repeats badObj + 4 new rows -> Added = 4 < PageSize (5), so term "a" must stop here!
			return result(page("OK", 10, []string{
				badObj,
				zrRow(key("a5"), "A5"),
				zrRow(key("a6"), "A6"),
				zrRow(key("a7"), "A7"),
				zrRow(key("a8"), "A8"),
			}))
		case term == "b" && off == 0:
			// Repeats badObj (reordered keys) + 1 existing row -> Added = 2 < PageSize, BoardNew = 0.
			return result(page("OK", 2, []string{
				fmt.Sprintf(`{"title":12345,"listing_key":%q}`, key("bad-row")),
				zrRow(key("a1"), "A1"),
			}))
		}
		t.Errorf("unexpected call term=%q off=%d (should have stopped at Added < PageSize)", term, off)
		return result(page("NO_RESULTS", 0, nil))
	}}

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		skipped += n
	})
	ctx, counted := srcutil.CountBadRows(ctx)
	b := board
	b.Search = ""
	b.Searches = []string{"a", "b"}
	got, err := newSource(t, f, nil, nil).List(ctx, b)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 8 {
		t.Fatalf("got %d postings, want 8", len(got))
	}
	if skipped != 1 {
		t.Fatalf("sink skipped = %d, want 1 (malformed row deduplicated)", skipped)
	}
	if lc := counted(); lc.Total != 9 || lc.Skipped != 1 {
		t.Fatalf("CountBadRows = %+v, want Total=9 Skipped=1", lc)
	}
}
