package srcutil

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestRunTwoStageWiresParentRowsAndDoneOrder(t *testing.T) {
	b := sources.Board{ATS: posting.SmartRecruiters, Token: "acme"}
	var sinkCalls, sinkSkipped int
	var firstMsg string
	ctx := WithBadRowSink(context.Background(), func(_ sources.Board, n int, first string) {
		sinkCalls++
		sinkSkipped += n
		if firstMsg == "" {
			firstMsg = first
		}
	})
	ctx, counted := CountBadRows(ctx)

	// 20 total rows: 1 bad in listing, 1 bad in detail -> 2/20 combined == MaxGone(20).
	res, err := RunTwoStage(ctx, TwoStage{
		Board: b,
		List: func(_ context.Context, bad *Rows) (DetailStep, error) {
			bad.Add(20)
			if err := bad.Bad(errors.New("listing bad")); err != nil {
				return DetailStep{}, err
			}
			rows := make([]DetailRow, 19)
			for i := range rows {
				rows[i] = DetailRow{ID: fmt.Sprintf("r%d", i)}
			}
			return DetailStep{
				Rows: len(rows),
				Plan: PlanDetails(rows, 1, 100),
				Fetch: func(_ context.Context, i int) (*posting.Posting, error) {
					if i == 0 {
						return nil, MarkBadRow(errors.New("detail bad"))
					}
					return &posting.Posting{Title: fmt.Sprintf("ok %d", i)}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("RunTwoStage failed: %v", err)
	}
	if res.Fetched != 18 || res.Bad != 1 {
		t.Fatalf("res = Fetched:%d Bad:%d, want 18 and 1", res.Fetched, res.Bad)
	}
	if sinkCalls != 2 || sinkSkipped != 2 {
		t.Fatalf("sink = (%d calls, %d skipped), want (2 calls, 2 skipped)", sinkCalls, sinkSkipped)
	}
	if got := counted(); got != (ListingCount{Total: 20, Skipped: 2, Used: true}) {
		t.Fatalf("CountBadRows = %+v, want Total:20 Skipped:2 Used:true", got)
	}
}

func TestRunTwoStageSuppressesDoneOnDetailFailure(t *testing.T) {
	b := sources.Board{ATS: posting.SmartRecruiters, Token: "acme"}
	var sinkCalls int
	ctx := WithBadRowSink(context.Background(), func(sources.Board, int, string) {
		sinkCalls++
	})
	detailBoom := errors.New("detail HTTP 500")
	res, err := RunTwoStage(ctx, TwoStage{
		Board: b,
		List: func(_ context.Context, bad *Rows) (DetailStep, error) {
			bad.Add(12)
			if err := bad.Bad(errors.New("listing bad")); err != nil {
				return DetailStep{}, err
			}
			rows := make([]DetailRow, 11)
			for i := range rows {
				rows[i] = DetailRow{ID: fmt.Sprintf("r%d", i)}
			}
			return DetailStep{
				Rows: len(rows),
				Plan: PlanDetails(rows, 1, 100),
				Fetch: func(_ context.Context, i int) (*posting.Posting, error) {
					if i == 2 {
						return nil, detailBoom
					}
					return &posting.Posting{Title: "ok"}, nil
				},
			}, nil
		},
	})
	if !errors.Is(err, detailBoom) {
		t.Fatalf("err = %v, want %v", err, detailBoom)
	}
	if res.Fetched != 2 {
		t.Fatalf("partial res.Fetched = %d, want 2", res.Fetched)
	}
	if sinkCalls != 0 {
		t.Fatalf("sink called %d times on detail failure, want 0", sinkCalls)
	}
}

func TestRunTwoStageSuppressesDoneOnListFailure(t *testing.T) {
	b := sources.Board{ATS: posting.BambooHR, Token: "acme"}
	var sinkCalls int
	ctx := WithBadRowSink(context.Background(), func(sources.Board, int, string) {
		sinkCalls++
	})
	listBoom := errors.New("listing failed")
	_, err := RunTwoStage(ctx, TwoStage{
		Board: b,
		List: func(_ context.Context, bad *Rows) (DetailStep, error) {
			bad.Add(12)
			_ = bad.Bad(errors.New("row 0 bad"))
			return DetailStep{}, listBoom
		},
	})
	if !errors.Is(err, listBoom) {
		t.Fatalf("err = %v, want %v", err, listBoom)
	}
	if sinkCalls != 0 {
		t.Fatalf("sink called %d times on list failure, want 0", sinkCalls)
	}
}

func TestRunTwoStageEnforcesCombinedMaxGone(t *testing.T) {
	b := sources.Board{ATS: posting.Rippling, Token: "acme"}
	var sinkCalls int
	ctx := WithBadRowSink(context.Background(), func(sources.Board, int, string) {
		sinkCalls++
	})
	ctx, counted := CountBadRows(ctx)

	// 20 total rows: 1 bad in listing + 2 bad in detail = 3 > MaxGone(20)=2.
	_, err := RunTwoStage(ctx, TwoStage{
		Board: b,
		List: func(_ context.Context, bad *Rows) (DetailStep, error) {
			bad.Add(20)
			if err := bad.Bad(errors.New("listing bad")); err != nil {
				return DetailStep{}, err
			}
			rows := make([]DetailRow, 19)
			for i := range rows {
				rows[i] = DetailRow{ID: fmt.Sprintf("r%d", i)}
			}
			return DetailStep{
				Rows: len(rows),
				Plan: PlanDetails(rows, 1, 100),
				Fetch: func(_ context.Context, i int) (*posting.Posting, error) {
					if i < 2 {
						return nil, MarkBadRow(errors.New("detail bad"))
					}
					return &posting.Posting{Title: "ok"}, nil
				},
			}, nil
		},
	})
	if err == nil {
		t.Fatal("3/20 combined bad rows succeeded, want failure")
	}
	if sinkCalls != 0 {
		t.Fatalf("sink called %d times on combined-cap failure, want 0", sinkCalls)
	}
	if got := counted(); got.Total != 20 {
		t.Fatalf("CountBadRows.Total = %d, want 20 (single-counted)", got.Total)
	}
}

func TestEachDecodedHandlesDecodeAndValidationErrors(t *testing.T) {
	type item struct {
		ID string `json:"id"`
	}
	raw := `[null, "bad", {"id": 123}, {"id": ""}, {"id": "a"}, {"id": "b"}, {"id": "c"}, {"id": "d"}, {"id": "e"}, {"id": "f"}, {"id": "g"}, {"id": "h"}, {"id": "i"}, {"id": "j"}, {"id": "k"}, {"id": "l"}, {"id": "m"}, {"id": "n"}, {"id": "o"}, {"id": "p"}, {"id": "q"}, {"id": "r"}, {"id": "s"}, {"id": "t"}, {"id": "u"}, {"id": "v"}, {"id": "w"}, {"id": "x"}, {"id": "y"}, {"id": "z"}, {"id": "1"}, {"id": "2"}, {"id": "3"}, {"id": "4"}, {"id": "5"}, {"id": "6"}, {"id": "7"}, {"id": "8"}, {"id": "9"}, {"id": "10"}]`
	var ds DecodedSlice[item]
	if err := json.Unmarshal([]byte(raw), &ds); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(ds) != 40 {
		t.Fatalf("len(ds) = %d, want 40", len(ds))
	}

	b := sources.Board{ATS: posting.Workable, Token: "acme"}
	var skipped int
	ctx := WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
	bad := NewRows(ctx, b, 0)
	var kept []string
	badOnPage, err := EachDecoded(ds, bad, func(_ int, v item) error {
		if v.ID == "" {
			return MarkBadRow(errors.New("empty id"))
		}
		kept = append(kept, v.ID)
		return nil
	})
	if err != nil {
		t.Fatalf("EachDecoded failed: %v", err)
	}
	// 4 bad rows at the very start of 40 (MaxGone(40) = 4) pass because bad.Add(40) runs upfront.
	if badOnPage != 4 || len(kept) != 36 {
		t.Fatalf("badOnPage=%d kept=%d, want 4 and 36", badOnPage, len(kept))
	}
	if err := bad.Done(); err != nil {
		t.Fatalf("bad.Done: %v", err)
	}
	if skipped != 4 {
		t.Fatalf("sink skipped = %d, want 4", skipped)
	}

	// Without a sink, EachDecoded fails immediately on the first bad row.
	noSinkBad := NewRows(context.Background(), b, 0)
	if _, err := EachDecoded(ds, noSinkBad, func(int, item) error { return nil }); err == nil {
		t.Fatal("EachDecoded without sink succeeded, want error")
	}

	// Unmarked error from fn is a hard error even with a sink.
	hardErr := errors.New("hard structural error")
	bad2 := NewRows(ctx, b, 0)
	_, err = EachDecoded(DecodedSlice[item]{{Value: item{ID: "ok"}}}, bad2, func(int, item) error {
		return hardErr
	})
	if !errors.Is(err, hardErr) {
		t.Fatalf("err = %v, want %v", err, hardErr)
	}

	// ErrTooManyPostings in DecodedRow.Err is never swallowed as a bad row.
	bad3 := NewRows(ctx, b, 0)
	_, err = EachDecoded(DecodedSlice[item]{{Err: ErrTooManyPostings}}, bad3, func(int, item) error {
		return nil
	})
	if !errors.Is(err, ErrTooManyPostings) {
		t.Fatalf("err = %v, want ErrTooManyPostings", err)
	}
}

func TestRowsExpectAllowsEarlyBadRowsAndDoneEnforcesActualTotal(t *testing.T) {
	b := sources.Board{ATS: posting.Eightfold, Token: "acme"}
	var skipped int
	ctx := WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
	ctx, counted := CountBadRows(ctx)

	// Two pages of 10 rows each; page 1 reports expected total 20 and has 2 bad rows.
	r := NewRows(ctx, b, 0)
	r.Expect(20)
	r.Add(10)
	if err := r.Bad(errors.New("bad 1")); err != nil {
		t.Fatalf("bad 1: %v", err)
	}
	if err := r.Bad(errors.New("bad 2")); err != nil {
		t.Fatalf("bad 2 with Expect(20) failed prematurely: %v", err)
	}
	r.Add(10)
	if err := r.Done(); err != nil {
		t.Fatalf("Done after page 2 landed: %v", err)
	}
	if skipped != 2 {
		t.Fatalf("skipped = %d, want 2", skipped)
	}
	if got := counted(); got != (ListingCount{Total: 20, Skipped: 2, Used: true}) {
		t.Fatalf("CountBadRows = %+v, want Total:20 Skipped:2 Used:true", got)
	}

	// If page 2 never lands (actual total stays 10), Done still fails against actual total 10.
	r2 := NewRows(ctx, b, 0)
	r2.Expect(20)
	r2.Add(10)
	_ = r2.Bad(errors.New("bad 1"))
	_ = r2.Bad(errors.New("bad 2"))
	if err := r2.Done(); err == nil {
		t.Fatal("Done succeeded with 2 bad of 10 actual rows despite Expect(20)")
	}
}
