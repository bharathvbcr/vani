package srcutil

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestRowsSubStageCombinedCapAndSingleTotal(t *testing.T) {
	b := sources.Board{Token: "dice-substage"}
	var sinkCalls, sinkSkipped int
	sink := func(_ sources.Board, skipped int, _ string) {
		sinkCalls++
		sinkSkipped += skipped
	}
	ctx := WithBadRowSink(context.Background(), sink)
	ctx, counted := CountBadRows(ctx)

	// Parent stage sees 100 rows and skips 6 (within MaxGone(100) = 10).
	parent := NewRows(ctx, b, 0)
	parent.Add(100)
	for i := 0; i < 6; i++ {
		if err := parent.Bad(errors.New("search bad")); err != nil {
			t.Fatalf("parent bad %d: %v", i+1, err)
		}
	}

	// Child stage runs on 94 remaining rows. It must share the parent's counter
	// without adding 94 to listingCounter.total, and enforce the combined 10% cap.
	child := parent.SubStage(94)
	for i := 0; i < 4; i++ {
		if err := child.Bad(errors.New("detail bad")); err != nil {
			t.Fatalf("child bad %d: %v", i+1, err)
		}
	}
	if err := child.Done(); err != nil {
		t.Fatalf("child.Done at exact 10%% combined cap: %v", err)
	}
	if err := parent.Done(); err != nil {
		t.Fatalf("parent.Done: %v", err)
	}

	// Sink receives child skips (4) and parent skips (6) separately -> exact sum 10.
	if sinkCalls != 2 || sinkSkipped != 10 {
		t.Fatalf("sink = (%d calls, %d skipped), want (2 calls, 10 skipped)", sinkCalls, sinkSkipped)
	}
	// CountBadRows reports the single parent total (100), not 194, and combined skips (10).
	got := counted()
	if got != (ListingCount{Total: 100, Skipped: 10, Used: true}) {
		t.Fatalf("CountBadRows = %+v, want {Total:100 Skipped:10 Used:true}", got)
	}

	// An 11th combined skip trips MaxGone(100) = 10 in the child stage.
	ctx2, counted2 := CountBadRows(WithBadRowSink(context.Background(), func(sources.Board, int, string) {}))
	p2 := NewRows(ctx2, b, 100)
	for i := 0; i < 6; i++ {
		if err := p2.Bad(errors.New("search bad")); err != nil {
			t.Fatalf("p2 bad %d: %v", i+1, err)
		}
	}
	c2 := p2.SubStage(94)
	for i := 0; i < 4; i++ {
		if err := c2.Bad(errors.New("detail bad")); err != nil {
			t.Fatalf("c2 bad %d: %v", i+1, err)
		}
	}
	if err := c2.Bad(errors.New("detail bad 5")); err == nil {
		t.Fatal("11th combined bad row of 100 did not trip MaxGone")
	}
	if got := counted2(); got.Total != 100 || got.Skipped != 11 {
		t.Fatalf("CountBadRows after overflow = %+v, want Total=100 Skipped=11", got)
	}
}

func TestRowsSubStageSmallStageTotalUsesParentListingTotal(t *testing.T) {
	b := sources.Board{Token: "small-child"}
	var sinkSkipped int
	ctx := WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { sinkSkipped += n })
	ctx, counted := CountBadRows(ctx)

	// 100 rows in listing, 6 bad in search, only 15 fetched in detail (79 reused).
	parent := NewRows(ctx, b, 100)
	for i := 0; i < 6; i++ {
		if err := parent.Bad(errors.New("search bad")); err != nil {
			t.Fatalf("parent bad %d: %v", i+1, err)
		}
	}
	child := parent.SubStage(15)
	if err := child.Bad(errors.New("detail bad")); err != nil {
		t.Fatalf("child bad with 7/100 combined should pass: %v", err)
	}
	if err := child.Done(); err != nil {
		t.Fatalf("child.Done: %v", err)
	}
	if err := parent.Done(); err != nil {
		t.Fatalf("parent.Done: %v", err)
	}
	if sinkSkipped != 7 {
		t.Fatalf("sinkSkipped = %d, want 7", sinkSkipped)
	}
	if got := counted(); got.Total != 100 || got.Skipped != 7 {
		t.Fatalf("counted = %+v, want Total=100 Skipped=7", got)
	}
}

func TestDetailStepWithParentRowsEnforcesSingleCombinedCap(t *testing.T) {
	b := sources.Board{ATS: posting.Dice, Token: "dice"}
	var sinkSkipped int
	ctx := WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { sinkSkipped += n })
	ctx, counted := CountBadRows(ctx)

	// 20 total rows: 1 bad in listing stage, 19 remaining to fetch in detail stage.
	// MaxGone(20) = 2 -> 1 bad in detail is allowed; 2 bad in detail (3 total) must fail.
	parent := NewRows(ctx, b, 20)
	if err := parent.Bad(errors.New("search bad")); err != nil {
		t.Fatalf("parent.Bad: %v", err)
	}
	rows := make([]DetailRow, 19)
	for i := range rows {
		rows[i] = DetailRow{ID: string(rune('a' + i))}
	}
	plan := PlanDetails(rows, 1, 100)

	// 1 detail bad row -> 2/20 combined -> passes.
	res, err := DetailStep{
		Board: b, Rows: 19, Plan: plan, ParentRows: parent,
		Fetch: func(_ context.Context, i int) (*posting.Posting, error) {
			if i == 0 {
				return nil, MarkBadRow(errors.New("missing description"))
			}
			return &posting.Posting{Title: "ok"}, nil
		},
	}.Run(ctx)
	if err != nil {
		t.Fatalf("DetailStep at 2/20 combined failed: %v", err)
	}
	if res.Bad != 1 {
		t.Fatalf("res.Bad = %d, want 1", res.Bad)
	}
	if err := parent.Done(); err != nil {
		t.Fatalf("parent.Done: %v", err)
	}
	if got := counted(); got != (ListingCount{Total: 20, Skipped: 2, Used: true}) {
		t.Fatalf("CountBadRows = %+v, want Total=20 Skipped=2 Used=true", got)
	}
	if sinkSkipped != 2 {
		t.Fatalf("sinkSkipped = %d, want 2", sinkSkipped)
	}

	// Now 2 detail bad rows -> 3/20 combined -> fails closed.
	ctx2, counted2 := CountBadRows(WithBadRowSink(context.Background(), func(sources.Board, int, string) {}))
	parent2 := NewRows(ctx2, b, 20)
	_ = parent2.Bad(errors.New("search bad"))
	_, err = DetailStep{
		Board: b, Rows: 19, Plan: plan, ParentRows: parent2,
		Fetch: func(_ context.Context, i int) (*posting.Posting, error) {
			if i < 2 {
				return nil, MarkBadRow(errors.New("missing description"))
			}
			return &posting.Posting{Title: "ok"}, nil
		},
	}.Run(ctx2)
	if err == nil {
		t.Fatal("DetailStep with 3/20 combined bad rows succeeded, want failure")
	}
	if got := counted2(); got.Total != 20 {
		t.Fatalf("CountBadRows.Total = %d, want 20 (single-counted)", got.Total)
	}
}

// With ParentRows the step's own bound still holds: 100 listed rows, 90
// reused, 10 fetched; 2 bad of the 10 fetched is over MaxGone(10) = 1 though
// it is inside the listing's MaxGone(100) = 10. Without this the step could
// leave out most of a small fetch (review of #459; #395 kept both bounds).
func TestDetailStepWithParentRowsKeepsItsOwnBound(t *testing.T) {
	b := sources.Board{ATS: posting.Dice, Token: "dice"}
	var sinkCalls int
	ctx := WithBadRowSink(context.Background(), func(sources.Board, int, string) { sinkCalls++ })
	ctx, counted := CountBadRows(ctx)
	parent := NewRows(ctx, b, 100)
	rows := make([]DetailRow, 100)
	for i := range rows {
		rows[i] = DetailRow{ID: fmt.Sprintf("r%d", i), Stored: i >= 10}
	}
	plan := PlanDetails(rows, 1, 10)
	if len(plan.Fetch) != 10 {
		t.Fatalf("plan fetches %d rows, want 10", len(plan.Fetch))
	}
	_, err := DetailStep{
		Board: b, Rows: len(rows), Plan: plan, ParentRows: parent, CanDefer: true,
		Fetch: func(_ context.Context, i int) (*posting.Posting, error) {
			if i < 2 {
				return nil, MarkBadRow(errors.New("missing description"))
			}
			return &posting.Posting{Title: "ok"}, nil
		},
		Reuse: func(int) posting.Posting { return posting.Posting{Title: "stored"} },
	}.Run(ctx)
	if err == nil {
		t.Fatal("2 bad of 10 fetched passed with ParentRows; want the step's own bound to fail it")
	}
	if sinkCalls != 0 {
		t.Fatalf("failed step reported %d times to the sink", sinkCalls)
	}
	if got := counted(); got.Total != 100 {
		t.Fatalf("CountBadRows.Total = %d, want 100 (counted once, by the parent)", got.Total)
	}
}
