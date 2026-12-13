package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestListOneBoardMultiStageSharesSingleTotalAndTenPercentBudget(t *testing.T) {
	b := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}
	errDetailBad := srcutil.MarkBadRow(errors.New("detail missing description"))

	makeSource := func(searchBad, detailBad, storableBad int) sources.Source {
		return fakeSource{posting.Dice, func(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
			// Stage 1: Search counts 100 rows and skips searchBad.
			searchRows := srcutil.NewRows(ctx, b, 0)
			searchRows.Add(100)
			for i := range searchBad {
				if err := searchRows.Bad(fmt.Errorf("search bad %d", i)); err != nil {
					return nil, err
				}
			}

			// Stage 2: DetailStep processes the remaining 100-searchBad rows and skips detailBad.
			rem := 100 - searchBad
			dRows := make([]srcutil.DetailRow, rem)
			for i := range rem {
				dRows[i] = srcutil.DetailRow{ID: fmt.Sprintf("r-%d", i)}
			}
			pl := srcutil.PlanDetails(dRows, 1, rem)
			res, err := srcutil.DetailStep{
				Board: b, Rows: rem, Plan: pl,
				Fetch: func(_ context.Context, i int) (*posting.Posting, error) {
					if i < detailBad {
						return nil, errDetailBad
					}
					p := boardPostings(b, 1)[0]
					p.Key = posting.Key(fmt.Sprintf("%s%d", b.KeyPrefix(), i))
					return &p, nil
				},
				Reuse: func(i int) posting.Posting { return boardPostings(b, 1)[0] },
			}.Run(ctx)
			if err != nil {
				return nil, err
			}
			if err := searchRows.Done(); err != nil {
				return nil, err
			}
			out := srcutil.Postings(res.Slots)
			// Mark storableBad rows unstorable for Stage 3 (storableListing).
			for i := 0; i < storableBad && i < len(out); i++ {
				out[i].Title = ""
			}
			return out, nil
		}}
	}

	// 4 search + 4 detail + 2 storable = 10 of 100 (at bound) -> succeeds!
	var skOK w1aSink
	ctxOK := srcutil.WithBadRowSink(context.Background(), skOK.sink)
	got, err := listOneBoard(ctxOK, makeSource(4, 4, 2), b)
	if err != nil {
		t.Fatalf("4+4+2=10 of 100 failed: %v", err)
	}
	if len(got) != 90 {
		t.Fatalf("got %d postings, want 90", len(got))
	}
	if skOK.skipped["dice"] != 10 {
		t.Fatalf("sink skipped = %d, want 10", skOK.skipped["dice"])
	}

	// 4 search + 4 detail + 3 storable = 11 of 100 (over bound) -> fails closed!
	var skOver w1aSink
	ctxOver := srcutil.WithBadRowSink(context.Background(), skOver.sink)
	if _, err := listOneBoard(ctxOver, makeSource(4, 4, 3), b); err == nil {
		t.Fatal("4+4+3=11 of 100 did not fail closed")
	}
}
