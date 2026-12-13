package ibm

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestIBMShiftedPageAndOverlappingTermsMalformedDedup(t *testing.T) {
	badRow := "corrupt-ibm-hit"

	// Term "a" has total=11 across 2 pages:
	// - from=0: badRow + 9 valid hits (10 rows, 10 distinct)
	// - from=10: badRow (shifted repeat) + 1 new valid hit (2 rows, 11 distinct total)
	// Term "b" overlaps with "a":
	// - from=0: badRow + valid[0] + 1 new valid hit (total=3)
	s := &source{
		d: srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			var req searchReq
			if err := json.Unmarshal(r.Body, &req); err != nil {
				t.Fatalf("bad request body: %v", err)
			}
			term := req.Query.Bool.Must[0].SQS.Query
			var hits []any
			var total int
			switch term {
			case "a":
				total = 11
				if req.From == 0 {
					hits = append(hits, badRow)
					for i := 0; i < 9; i++ {
						hits = append(hits, numbered(t, 90000+i, fmt.Sprintf("IBM Role %d", i)))
					}
				} else {
					hits = append(hits, badRow, numbered(t, 90009, "IBM Role 9"))
				}
			case "b":
				total = 3
				hits = []any{
					badRow,
					numbered(t, 90000, "IBM Role 0"),
					numbered(t, 90010, "IBM Role 10"),
				}
			}
			raw, _ := json.Marshal(map[string]any{
				"took": 3, "timed_out": false,
				"hits": map[string]any{
					"total": map[string]any{"value": total, "relation": "eq"},
					"hits":  hits,
				},
			})
			return srctest.Reply{Status: 200, Body: raw}, true
		}),
		now: func() time.Time { return fixedNow },
	}

	var sinkSkipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		sinkSkipped += n
	})
	got, err := s.List(ctx, ibmBoard("a", "b"))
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
