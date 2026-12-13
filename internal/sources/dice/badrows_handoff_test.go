package dice

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestBadRowDeduplicationAcrossPagesAndTerms(t *testing.T) {
	badCompact := json.RawMessage(`{"guid":"bad-row","workplaceTypes":"On-Site"}`)
	badSpaced := json.RawMessage(`{ "guid" : "bad-row" , "workplaceTypes" : "On-Site" }`)

	t.Run("repeated malformed row across pages counted once", func(t *testing.T) {
		f := newFake(t, nil)
		f.search = func(args map[string]any) (answer, bool) {
			page := int(args["page_number"].(float64))
			per := int(args["jobs_per_page"].(float64))
			switch page {
			case 1:
				data := make([]any, 0, 10)
				for i := 0; i < 9; i++ {
					data = append(data, rowObject(guidOf(i)))
				}
				data = append(data, badCompact)
				return answer{sc: map[string]any{
					"data":     data,
					"metadata": map[string]any{"page": 1, "pageSize": per, "total": 15, "totalPages": 2, "totalJobCount": 15},
				}}, true
			case 2:
				data := []any{badSpaced}
				for i := 9; i < 14; i++ {
					data = append(data, rowObject(guidOf(i)))
				}
				return answer{sc: map[string]any{
					"data":     data,
					"metadata": map[string]any{"page": 2, "pageSize": per, "total": 15, "totalPages": 2, "totalJobCount": 15},
				}}, true
			default:
				t.Errorf("unexpected page %d", page)
				return answer{}, false
			}
		}
		var st Stats
		s := &source{d: f.doer(), now: func() time.Time { return fixedNow }, wait: noWait, opt: &Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, got Stats) { st = got },
		}}
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		b := sources.Board{ATS: posting.Dice, Token: Token, Search: "ml"}
		got, err := s.List(ctx, b)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 14 {
			t.Fatalf("got %d postings, want 14", len(got))
		}
		if skipped != 1 {
			t.Errorf("skipped = %d, want 1", skipped)
		}
		if st.Read != 15 || st.Repeated != 1 {
			t.Errorf("stats Read=%d Repeated=%d, want Read=15 Repeated=1", st.Read, st.Repeated)
		}
	})

	t.Run("repeated malformed row across overlapping search terms counted once", func(t *testing.T) {
		f := newFake(t, nil)
		f.search = func(args map[string]any) (answer, bool) {
			kw, _ := args["keyword"].(string)
			per := int(args["jobs_per_page"].(float64))
			base := 0
			bad := badCompact
			if kw == "ai" {
				base = 100
				bad = badSpaced
			}
			data := make([]any, 0, 10)
			for i := 0; i < 9; i++ {
				data = append(data, rowObject(guidOf(base+i)))
			}
			data = append(data, bad)
			return answer{sc: map[string]any{
				"data":     data,
				"metadata": map[string]any{"page": 1, "pageSize": per, "total": 10, "totalPages": 1, "totalJobCount": 10},
			}}, true
		}
		s := &source{d: f.doer(), now: func() time.Time { return fixedNow }, wait: noWait}
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		b := sources.Board{ATS: posting.Dice, Token: Token, Searches: []string{"ml", "ai"}}
		got, err := s.List(ctx, b)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 18 {
			t.Fatalf("got %d postings, want 18", len(got))
		}
		if skipped != 1 {
			t.Errorf("skipped = %d, want 1", skipped)
		}
	})
}

func TestDiceUnifiedBadRowBudgetAcrossSearchAndDetail(t *testing.T) {
	// 20 total rows listed by search: 1 bad in search (19 valid passed to detail).
	// MaxGone(20) = 2.
	// - 1 bad in detail -> combined 2 <= 2 -> succeeds, CountBadRows.Total == 20, Skipped == 2.
	// - 2 bad in detail -> combined 3 > 2 -> fails board, reports nothing to sink.
	makeFake := func(badDetails int) *fake {
		f := newFake(t, nil)
		f.search = func(args map[string]any) (answer, bool) {
			per := int(args["jobs_per_page"].(float64))
			data := make([]any, 0, 20)
			for i := 0; i < 19; i++ {
				data = append(data, rowObject(guidOf(i)))
			}
			data = append(data, json.RawMessage(`{"guid":"bad-search-row","workplaceTypes":"On-Site"}`))
			return answer{sc: map[string]any{
				"data":     data,
				"metadata": map[string]any{"page": 1, "pageSize": per, "total": 20, "totalPages": 1, "totalJobCount": 20},
			}}, true
		}
		badSet := map[string]bool{}
		for i := 0; i < badDetails; i++ {
			badSet[guidOf(i)] = true
		}
		f.detail = func(guid string) (answer, bool) {
			if badSet[guid] {
				// No description -> MarkBadRow in dice.detail.
				return answer{sc: map[string]any{"skills": []any{}}}, true
			}
			return answer{}, false
		}
		return f
	}

	b := sources.Board{ATS: posting.Dice, Token: Token, Search: "ml"}

	t.Run("combined search and detail skips within MaxGone succeed without inflating CountBadRows", func(t *testing.T) {
		f := makeFake(1)
		s := &source{d: f.doer(), now: func() time.Time { return fixedNow }, wait: noWait}
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		cctx, counted := srcutil.CountBadRows(ctx)

		got, err := s.List(cctx, b)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 18 {
			t.Fatalf("got %d postings, want 18", len(got))
		}
		if skipped != 2 {
			t.Errorf("sink skipped = %d, want 2", skipped)
		}
		if c := counted(); c != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
			t.Errorf("CountBadRows = %+v, want {Total:20 Skipped:2 Used:true}", c)
		}
	})

	t.Run("combined search and detail skips over MaxGone fail board", func(t *testing.T) {
		f := makeFake(2)
		s := &source{d: f.doer(), now: func() time.Time { return fixedNow }, wait: noWait}
		sinkCalls := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { sinkCalls++ })
		cctx, counted := srcutil.CountBadRows(ctx)

		if _, err := s.List(cctx, b); err == nil {
			t.Fatal("expected List to fail when combined search(1) + detail(2) = 3 skips exceed MaxGone(20)=2")
		}
		if c := counted(); c.Total != 20 {
			t.Errorf("CountBadRows.Total = %d, want 20 (no double counting)", c.Total)
		}
		if sinkCalls != 0 {
			t.Errorf("failed board reported %d times to sink, want 0", sinkCalls)
		}
	})
}
