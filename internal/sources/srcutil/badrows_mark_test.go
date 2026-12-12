package srcutil

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestMarkBadRowAndIsBadRow(t *testing.T) {
	if got := MarkBadRow(nil); got != nil {
		t.Fatalf("MarkBadRow(nil) = %v, want nil", got)
	}
	if IsBadRow(nil) {
		t.Fatal("IsBadRow(nil) = true, want false")
	}

	base := errors.New("empty title")
	if IsBadRow(base) {
		t.Fatal("IsBadRow(unmarked) = true, want false")
	}

	marked := MarkBadRow(base)
	if !IsBadRow(marked) {
		t.Fatal("IsBadRow(marked) = false, want true")
	}
	if !errors.Is(marked, base) {
		t.Fatal("errors.Is(marked, base) = false, want true")
	}
	if marked.Error() != base.Error() {
		t.Fatalf("marked.Error() = %q, want %q", marked.Error(), base.Error())
	}

	// Double-marking is idempotent and preserves unwrap chain.
	double := MarkBadRow(marked)
	if double != marked {
		t.Fatalf("MarkBadRow(marked) wrapped twice")
	}

	// Wrapping a marked error with fmt.Errorf("%w") stays recognizable.
	wrapped := fmt.Errorf("row 3: %w", marked)
	if !IsBadRow(wrapped) || !errors.Is(wrapped, base) {
		t.Fatalf("wrapped marked error lost bad-row mark or unwrap: %v", wrapped)
	}
}

func TestDetailStepDefaultIsBadRow(t *testing.T) {
	errBad := MarkBadRow(errors.New("empty title"))
	errTransport := errors.New("connection reset")

	t.Run("without sink fails fast on first marked bad row", func(t *testing.T) {
		d, _ := stepOf(20, 20, 0, map[int]error{2: errBad})
		res, err := d.Run(context.Background())
		if !errors.Is(err, errBad) || !strings.HasPrefix(err.Error(), "row 2: ") || res.Fetched != 2 || res.Bad != 0 {
			t.Fatalf("without sink: res=%+v err=%v", res, err)
		}
	})

	t.Run("with sink isolates marked bad rows within MaxGone", func(t *testing.T) {
		var sinkCalls []int
		var sinkFirst []string
		ctx := WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, first string) {
			sinkCalls = append(sinkCalls, skipped)
			sinkFirst = append(sinkFirst, first)
		})
		ctx, count := CountBadRows(ctx)
		// MaxGone(20) == 2
		d, _ := stepOf(20, 20, 0, map[int]error{1: errBad, 9: errBad})
		res, err := d.Run(ctx)
		if err != nil {
			t.Fatalf("within bound: %v", err)
		}
		if res.Bad != 2 || res.Fetched != 18 || len(Postings(res.Slots)) != 18 {
			t.Fatalf("within bound: %+v", res)
		}
		if len(sinkCalls) != 1 || sinkCalls[0] != 2 || sinkFirst[0] != "empty title" {
			t.Fatalf("sink got %v %q, want [2] %q", sinkCalls, sinkFirst, "empty title")
		}
		if lc := count(); lc.Total != 20 || lc.Skipped != 2 || lc.Held != 0 || !lc.Used {
			t.Fatalf("CountBadRows = %+v, want Total=20 Skipped=2 Held=0 Used=true", lc)
		}
	})

	t.Run("over MaxGone fails board and reports nothing to sink", func(t *testing.T) {
		var sinkCalls []int
		ctx := WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
			sinkCalls = append(sinkCalls, skipped)
		})
		// MaxGone(20) == 2, so 3 bad rows exceed the bound.
		d, _ := stepOf(20, 20, 0, map[int]error{0: errBad, 1: errBad, 2: errBad})
		_, err := d.Run(ctx)
		if !errors.Is(err, errBad) || !strings.HasPrefix(err.Error(), "row 2: ") || len(sinkCalls) != 0 {
			t.Fatalf("over bound: err=%v sink=%v", err, sinkCalls)
		}
	})

	t.Run("unmarked error fails board even with sink", func(t *testing.T) {
		var sinkCalls []int
		ctx := WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
			sinkCalls = append(sinkCalls, skipped)
		})
		d, _ := stepOf(20, 20, 0, map[int]error{0: errTransport})
		d.CanDefer = false
		_, err := d.Run(ctx)
		if !errors.Is(err, errTransport) || len(sinkCalls) != 0 {
			t.Fatalf("unmarked error: err=%v sink=%v", err, sinkCalls)
		}
	})

	t.Run("concurrent run with sink isolates marked bad rows without terminal cut", func(t *testing.T) {
		var sinkCalls []int
		ctx := WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
			sinkCalls = append(sinkCalls, skipped)
		})
		// MaxGone(20) == 2
		d, _ := stepOf(20, 20, 0, map[int]error{1: errBad, 9: errBad})
		d.Concurrency = 4
		res, err := d.Run(ctx)
		if err != nil {
			t.Fatalf("concurrent within bound: %v", err)
		}
		if res.Bad != 2 || res.Fetched != 18 || len(Postings(res.Slots)) != 18 {
			t.Fatalf("concurrent within bound: %+v", res)
		}
		if len(sinkCalls) != 1 || sinkCalls[0] != 2 {
			t.Fatalf("sink got %v, want [2]", sinkCalls)
		}
	})

	t.Run("custom BadRow hook overrides default IsBadRow", func(t *testing.T) {
		errCustom := errors.New("custom bad row")
		var sinkCalls []int
		ctx := WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
			sinkCalls = append(sinkCalls, skipped)
		})
		d, _ := stepOf(10, 10, 0, map[int]error{0: errCustom})
		d.BadRow = func(err error) bool { return errors.Is(err, errCustom) }
		res, err := d.Run(ctx)
		if err != nil {
			t.Fatalf("custom hook: %v", err)
		}
		if res.Bad != 1 || res.Fetched != 9 || len(sinkCalls) != 1 || sinkCalls[0] != 1 {
			t.Fatalf("custom hook: res=%+v sink=%v", res, sinkCalls)
		}
	})
}
