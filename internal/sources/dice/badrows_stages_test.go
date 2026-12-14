package dice

import (
	"context"
	"errors"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// Ported from #459 (srcutil.Rows.SubStage) and #395 (one counter across
// Dice's search and detail stages).

func TestDiceCombinedSearchDetailAndStorableBadRowCap(t *testing.T) {
	b := diceBoard("go")

	// 20 search rows: MaxGone(20) = 2.
	// Case 1: 1 bad in search + 1 bad in detail = 2/20 -> succeeds, and
	// CountBadRows reports single-counted Total=20, Skipped=2.
	t.Run("within combined 10% cap reports single total", func(t *testing.T) {
		gs := guids(0, 20)
		f := newFake(t, map[string][]string{"go": gs})
		f.edit = func(g string, row map[string]any) {
			if g == gs[0] {
				row["title"] = "" // bad in search
			}
		}
		f.detail = func(g string) (answer, bool) {
			if g == gs[1] {
				return answer{sc: map[string]any{"skills": []any{}}}, true // no description -> bad in detail
			}
			return answer{}, false
		}
		var sinkSkipped int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
			sinkSkipped += n
		})
		ctx, counted := srcutil.CountBadRows(ctx)

		got, err := src(f.doer(), nil).List(ctx, b)
		if err != nil {
			t.Fatalf("unexpected error at 2/20 combined bad rows: %v", err)
		}
		if len(got) != 18 {
			t.Fatalf("len(got) = %d, want 18", len(got))
		}
		lc := counted()
		if lc != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
			t.Fatalf("CountBadRows = %+v, want {Total:20 Skipped:2 Used:true}", lc)
		}
		if sinkSkipped != 2 {
			t.Fatalf("sinkSkipped = %d, want 2", sinkSkipped)
		}

		// Simulate storableListing evaluating one more bad row against the
		// single-counted listing total: 2 prior + 1 storable = 3 > MaxGone(20) = 2.
		storableTotal := max(lc.Total, len(got)+lc.Skipped)
		storableRows := srcutil.NewRowsAfter(ctx, b, storableTotal, lc.Skipped)
		if err := storableRows.Bad(errors.New("unstorable posting")); err == nil {
			t.Fatal("storableListing did not fail closed on 3rd combined bad row of 20")
		}
	})

	// Case 2: 1 bad in search + 2 bad in detail = 3/20 > MaxGone(20)=2 -> fails closed.
	t.Run("over combined 10% cap fails closed", func(t *testing.T) {
		gs := guids(0, 20)
		f := newFake(t, map[string][]string{"go": gs})
		f.edit = func(g string, row map[string]any) {
			if g == gs[0] {
				row["title"] = "" // 1 bad in search
			}
		}
		f.detail = func(g string) (answer, bool) {
			if g == gs[1] || g == gs[2] {
				return answer{sc: map[string]any{"skills": []any{}}}, true // 2 bad in detail
			}
			return answer{}, false
		}
		var sinkCalls int
		ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) {
			sinkCalls++
		})
		ctx, counted := srcutil.CountBadRows(ctx)

		if _, err := src(f.doer(), nil).List(ctx, b); err == nil {
			t.Fatal("expected failure when combined search + detail bad rows (3/20) exceed 10%")
		}
		if lc := counted(); lc.Total != 20 {
			t.Fatalf("CountBadRows.Total = %d, want 20 (single-counted)", lc.Total)
		}
		if sinkCalls != 0 {
			t.Fatalf("sinkCalls = %d, want 0 on failed board", sinkCalls)
		}
	})
}

func TestBadRowsSharedAcrossSearchAndDetail(t *testing.T) {
	// 100 search rows: 6 bad search rows (empty title) + 4 bad detail rows (no
	// description) = 10 total bad rows, exactly at MaxGone(100) = 10.
	gs := guids(0, 100)
	searchBad := map[string]bool{}
	for _, g := range gs[:6] {
		searchBad[g] = true
	}
	detailBad := map[string]bool{}
	for _, g := range gs[6:10] {
		detailBad[g] = true
	}
	makeFake := func() *fake {
		f := newFake(t, map[string][]string{"ml": gs})
		f.edit = func(g string, row map[string]any) {
			if searchBad[g] {
				row["title"] = "  "
			}
		}
		f.detail = func(g string) (answer, bool) {
			if detailBad[g] {
				return answer{sc: map[string]any{"skills": []any{}}}, true
			}
			return answer{}, false
		}
		return f
	}

	var sinkCalls []int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		sinkCalls = append(sinkCalls, n)
	})
	ctx, count := srcutil.CountBadRows(ctx)
	var st Stats
	got, err := src(makeFake().doer(), &Options{Report: func(_ sources.Board, x Stats) { st = x }}).List(ctx, diceBoard("ml"))
	if err != nil {
		t.Fatalf("6 search + 4 detail bad of 100: %v", err)
	}
	if len(got) != 90 || st.Bad != 4 {
		t.Fatalf("got %d postings, stats %+v; want 90 postings, Bad=4", len(got), st)
	}
	// The search stage and the detail step each report their own skips.
	if len(sinkCalls) != 2 || sinkCalls[0]+sinkCalls[1] != 10 {
		t.Fatalf("sink got %v, want two reports summing to 10", sinkCalls)
	}
	if lc := count(); lc.Total != 100 || lc.Skipped != 10 || !lc.Used {
		t.Fatalf("CountBadRows = %+v, want Total=100 Skipped=10 Used=true", lc)
	}

	// Adding 1 more bad detail row (6 search + 5 detail = 11 > MaxGone(100)=10)
	// must fail the board and report nothing to BadRowSink.
	detailBad[gs[10]] = true
	sinkCalls = nil
	ctx = srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		sinkCalls = append(sinkCalls, n)
	})
	ctx, count = srcutil.CountBadRows(ctx)
	if _, err := src(makeFake().doer(), &Options{}).List(ctx, diceBoard("ml")); !errors.Is(err, ErrShape) {
		t.Fatalf("6 search + 5 detail bad of 100: err = %v, want ErrShape", err)
	}
	if len(sinkCalls) != 0 {
		t.Fatalf("failed board reported %v to BadRowSink, want nothing", sinkCalls)
	}
	if lc := count(); lc.Total != 100 {
		t.Fatalf("CountBadRows.Total = %d, want 100 (no double-count)", lc.Total)
	}

	// Detail-only bound: 100 search rows (0 bad), 90 reused, 10 fetched.
	// 2 bad detail rows exceed MaxGone(10)=1 and must fail the board even though
	// 2 <= MaxGone(100)=10, reporting nothing to BadRowSink.
	reused := notOnTurn(0, 90)
	fetched := notOnTurn(90, 10)
	all := append(append([]string{}, reused...), fetched...)
	f := newFake(t, map[string][]string{"ml": all})
	f.detail = func(g string) (answer, bool) {
		if g == fetched[0] || g == fetched[1] {
			return answer{sc: map[string]any{"skills": []any{}}}, true
		}
		return answer{}, false
	}
	sinkCalls = nil
	ctx = srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		sinkCalls = append(sinkCalls, n)
	})
	if _, err := src(f.doer(), &Options{Stored: storedOf(t, reused...)}).List(ctx, diceBoard("ml")); !errors.Is(err, ErrShape) {
		t.Fatalf("2 bad of 10 fetched (90 reused): err = %v, want ErrShape", err)
	}
	if len(sinkCalls) != 0 {
		t.Fatalf("failed board reported %v to BadRowSink, want nothing", sinkCalls)
	}
}
