package ziprecruiter

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestBadRowDeduplicationAcrossPagesAndTerms(t *testing.T) {
	const badCompact = `{"listing_key":"bad1","salary":"lots"}`
	const badSpaced = `{ "listing_key" : "bad1" , "salary" : "lots" }`

	t.Run("repeated malformed row across pages counted once", func(t *testing.T) {
		f := &fake{
			t: t,
			call: func(args map[string]any) srctest.Reply {
				offVal, _ := args["offset"].(float64)
				off := int(offVal)
				switch off {
				case 0:
					return result(page("OK", 10, []string{
						zrRow(key("k0"), "Role 0"),
						zrRow(key("k1"), "Role 1"),
						zrRow(key("k2"), "Role 2"),
						zrRow(key("k3"), "Role 3"),
						badCompact,
					}))
				case 5:
					// Repeats the malformed row (with different whitespace) + 4 new valid rows -> added=4 < PageSize(5), ends cleanly.
					return result(page("OK", 10, []string{
						badSpaced,
						zrRow(key("k4"), "Role 4"),
						zrRow(key("k5"), "Role 5"),
						zrRow(key("k6"), "Role 6"),
						zrRow(key("k7"), "Role 7"),
					}))
				default:
					t.Errorf("unexpected offset %d (duplicate malformed row advanced added to PageSize)", off)
					return result(page("NO_RESULTS", 10, nil))
				}
			},
		}
		s := &source{d: f.doer(), now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		got, err := s.List(ctx, board)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 8 {
			t.Fatalf("got %d postings, want 8", len(got))
		}
		if skipped != 1 {
			t.Errorf("skipped = %d, want 1", skipped)
		}
	})

	t.Run("repeated malformed row across overlapping search terms counted once", func(t *testing.T) {
		b := board
		b.Search = ""
		b.Searches = []string{"ml", "ai"}
		f := &fake{
			t: t,
			call: func(args map[string]any) srctest.Reply {
				role, _ := args["job_role"].(string)
				offVal, _ := args["offset"].(float64)
				off := int(offVal)
				if off != 0 {
					return result(page("NO_RESULTS", 4, nil))
				}
				bad := badCompact
				if role == "ai" {
					bad = badSpaced
				}
				return result(page("OK", 4, []string{
					zrRow(key(fmt.Sprintf("%s-0", role)), "Role 0"),
					zrRow(key(fmt.Sprintf("%s-1", role)), "Role 1"),
					zrRow(key(fmt.Sprintf("%s-2", role)), "Role 2"),
					bad,
				}))
			},
		}
		s := &source{d: f.doer(), now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		got, err := s.List(ctx, b)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 6 {
			t.Fatalf("got %d postings, want 6", len(got))
		}
		if skipped != 1 {
			t.Errorf("skipped = %d, want 1", skipped)
		}
	})
}
