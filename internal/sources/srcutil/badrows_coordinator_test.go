package srcutil

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestCoordinatorPreventsDoubleCountingAcrossSearchDetailAndStorable(t *testing.T) {
	b := sources.Board{ATS: posting.Dice, Token: "dice"}
	var s sunk
	ctx := sinkCtx(&s)
	ctx, counted := CountBadRows(ctx)

	// Stage 1: Search counts 100 rows and skips 6.
	searchRows := NewRows(ctx, b, 0)
	searchRows.Add(100)
	for i := range 6 {
		if err := searchRows.Bad(fmt.Errorf("search bad %d", i)); err != nil {
			t.Fatalf("search bad %d: %v", i, err)
		}
	}

	// Stage 2: DetailStep.Run processes the remaining 94 rows and skips 4.
	// Combined skips = 6 + 4 = 10 == MaxGone(100) -> succeeds!
	// Coordinator total must remain 100 (NOT 194).
	errBadDetail := MarkBadRow(errors.New("missing description"))
	d, _ := stepOf(94, 94, 0, map[int]error{
		0: errBadDetail, 1: errBadDetail, 2: errBadDetail, 3: errBadDetail,
	})
	d.Board = b
	res, err := d.Run(ctx)
	if err != nil {
		t.Fatalf("detail stage at combined bound (6+4=10 of 100) failed: %v", err)
	}
	if res.Bad != 4 || res.Fetched != 90 {
		t.Fatalf("detail res = %+v, want Bad=4 Fetched=90", res)
	}
	if err := searchRows.Done(); err != nil {
		t.Fatalf("searchRows.Done: %v", err)
	}

	lc := counted()
	if lc.Total != 100 || lc.Skipped != 10 || !lc.Used {
		t.Fatalf("CountBadRows = %+v, want Total=100 Skipped=10 Used=true", lc)
	}
	// Sink received 4 from detail + 6 from search = 10 total.
	if s.skipped != 10 || s.calls != 2 {
		t.Fatalf("sink = %+v, want 10 skipped in 2 calls", s)
	}

	// Stage 3: storableListing joins the same coordinator with NewRowsAfter.
	// 0 unstorable rows -> succeeds at 10/100; 1 unstorable row -> fails at 11/100!
	storableClean := NewRowsAfter(ctx, b, max(lc.Total, 90+lc.Skipped), lc.Skipped)
	if err := storableClean.Done(); err != nil {
		t.Fatalf("storable clean Done: %v", err)
	}
	if lc2 := counted(); lc2.Total != 100 || lc2.Skipped != 10 {
		t.Fatalf("after storable clean CountBadRows = %+v, want Total=100 Skipped=10", lc2)
	}

	storableOver := NewRowsAfter(ctx, b, max(lc.Total, 90+lc.Skipped), lc.Skipped)
	if err := storableOver.Bad(errors.New("row 1: empty title")); err == nil {
		t.Fatal("storable stage 11th combined bad row of 100 did not fail")
	}
}

func TestCoordinatorDetailStepFailsClosedAboveCombinedTenPercent(t *testing.T) {
	b := sources.Board{ATS: posting.Dice, Token: "dice"}
	var s sunk
	ctx := sinkCtx(&s)
	ctx, counted := CountBadRows(ctx)

	// Stage 1: Search counts 100 rows and skips 6.
	searchRows := NewRows(ctx, b, 100)
	for i := range 6 {
		if err := searchRows.Bad(fmt.Errorf("search bad %d", i)); err != nil {
			t.Fatalf("search bad %d: %v", i, err)
		}
	}

	// Stage 2: DetailStep.Run has 94 rows (local MaxGone(94)=9), skips 5.
	// Locally 5 <= 9, but combined 6 + 5 = 11 > MaxGone(100) = 10 -> MUST FAIL!
	errBadDetail := MarkBadRow(errors.New("missing description"))
	d, _ := stepOf(94, 94, 0, map[int]error{
		0: errBadDetail, 1: errBadDetail, 2: errBadDetail, 3: errBadDetail, 4: errBadDetail,
	})
	d.Board = b
	_, err := d.Run(ctx)
	if err == nil {
		t.Fatal("DetailStep with 6 prior + 5 detail = 11 bad of 100 did not fail")
	}
	// Neither detail nor search called Done, so sink must have 0 reports.
	if s.calls != 0 || s.skipped != 0 {
		t.Fatalf("failed listing reported to sink: %+v", s)
	}
	if lc := counted(); lc.Total != 100 {
		t.Fatalf("CountBadRows Total = %d, want 100 (no double-count)", lc.Total)
	}
}

func TestCoordinatorConcurrentDetailStepAndIsolation(t *testing.T) {
	var wg sync.WaitGroup
	errBad := MarkBadRow(errors.New("bad detail"))

	// Run 8 isolated listings concurrently, each with concurrent DetailStep workers.
	for id := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			b := sources.Board{ATS: posting.Dice, Token: fmt.Sprintf("b%d", id)}
			var mu sync.Mutex
			var sunkTotal int
			ctx := WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
				mu.Lock()
				sunkTotal += n
				mu.Unlock()
			})
			ctx, counted := CountBadRows(ctx)

			searchRows := NewRows(ctx, b, 50)
			if err := searchRows.Bad(errors.New("search bad 1")); err != nil {
				t.Errorf("board %d search bad 1: %v", id, err)
				return
			}
			if err := searchRows.Bad(errors.New("search bad 2")); err != nil {
				t.Errorf("board %d search bad 2: %v", id, err)
				return
			}

			d, _ := stepOf(48, 48, 0, map[int]error{1: errBad, 5: errBad, 10: errBad})
			d.Board = b
			d.Concurrency = 4
			if _, err := d.Run(ctx); err != nil {
				t.Errorf("board %d detail run (2+3=5 of 50): %v", id, err)
				return
			}
			if err := searchRows.Done(); err != nil {
				t.Errorf("board %d searchRows.Done: %v", id, err)
				return
			}
			lc := counted()
			if lc.Total != 50 || lc.Skipped != 5 || !lc.Used {
				t.Errorf("board %d CountBadRows = %+v, want Total=50 Skipped=5 Used=true", id, lc)
			}
			mu.Lock()
			got := sunkTotal
			mu.Unlock()
			if got != 5 {
				t.Errorf("board %d sunk = %d, want 5", id, got)
			}
		}(id)
	}
	wg.Wait()
}
