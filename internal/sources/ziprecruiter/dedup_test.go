package ziprecruiter

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestZipRecruiterShiftedPageStopsOnRepeatedMalformedAndDedupesAcrossTerms(t *testing.T) {
	badRow := `"corrupt-ziprecruiter-row"`

	// Term "a":
	// - offset 0: badRow + 4 valid rows (5 distinct == PageSize -> continues)
	// - offset 5: badRow (shifted repeat!) + 4 new valid rows (added == 4 < PageSize -> stops!)
	//   If offset 10 were requested, the test fails because added < PageSize must stop pagination.
	// Term "b":
	// - offset 0: badRow + 2 overlapping valid rows + 2 new valid rows (5 distinct in term "b" == PageSize)
	// - offset 5: NO_RESULTS
	f := &fake{t: t}
	f.call = func(args map[string]any) srctest.Reply {
		term, _ := args["job_role"].(string)
		off := offsetOf(args)
		switch term {
		case "a":
			switch off {
			case 0:
				return result(page("OK", 20, []string{
					badRow,
					zrRow(key("a0"), "A 0"),
					zrRow(key("a1"), "A 1"),
					zrRow(key("a2"), "A 2"),
					zrRow(key("a3"), "A 3"),
				}))
			case 5:
				return result(page("OK", 20, []string{
					badRow,
					zrRow(key("a4"), "A 4"),
					zrRow(key("a5"), "A 5"),
					zrRow(key("a6"), "A 6"),
					zrRow(key("a7"), "A 7"),
				}))
			default:
				t.Errorf("term a paged past offset 5 to offset %d despite repeated malformed row (added < PageSize)", off)
				return result(page("NO_RESULTS", 20, nil))
			}
		case "b":
			if off == 0 {
				return result(page("OK", 5, []string{
					badRow,
					zrRow(key("a0"), "A 0"),
					zrRow(key("a1"), "A 1"),
					zrRow(key("b0"), "B 0"),
					zrRow(key("b1"), "B 1"),
				}))
			}
			return result(page("NO_RESULTS", 5, nil))
		}
		t.Errorf("unexpected call term=%q offset=%d", term, off)
		return result(page("NO_RESULTS", 0, nil))
	}

	var w waits
	s := &source{d: f.doer(), now: func() time.Time { return fixedNow }, wait: w.wait}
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
	if len(got) != 10 {
		t.Fatalf("len(got) = %d, want 10 unique valid postings", len(got))
	}
	if sinkSkipped != 1 {
		t.Fatalf("sinkSkipped = %d, want 1 (malformed row charged once across shifted page and overlapping term)", sinkSkipped)
	}
}
