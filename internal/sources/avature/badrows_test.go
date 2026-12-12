package avature

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDetailBadRowIsolation(t *testing.T) {
	newBounded := func(f *fake) (*source, *[]Stats) {
		var reps []Stats
		s := NewWith(srctest.NewFunc(f.handle), Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { reps = append(reps, st) },
			Wait:   noWait,
		})
		src := s.(*source)
		src.now = func() time.Time { return fixedNow }
		return src, &reps
	}

	makeFake := func(badIDs map[string]bool, transportErrID string) *fake {
		f := newFake(t, 10)
		f.detailFor = func(id string) (srctest.Reply, bool) {
			if id == transportErrID {
				return srctest.Reply{Err: errors.New("transport boom")}, true
			}
			if badIDs[id] {
				// Canonical URL carries a mismatched job ID.
				return ok(f.detailPage("99999")), true
			}
			return srctest.Reply{}, false
		}
		return f
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		f := makeFake(map[string]bool{"14000": true}, "")
		src, reps := newBounded(f)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := src.List(ctx, board())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 9 {
			t.Fatalf("got %d postings, want 9", len(got))
		}
		if reported != 1 {
			t.Fatalf("sink reported %d bad rows, want 1", reported)
		}
		if len(*reps) != 1 || (*reps)[0].Bad != 1 {
			t.Fatalf("Stats = %+v, want Bad=1", *reps)
		}
	})

	t.Run("without sink bad row fails the board", func(t *testing.T) {
		f := makeFake(map[string]bool{"14000": true}, "")
		src, _ := newBounded(f)
		if _, err := src.List(context.Background(), board()); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		f := makeFake(map[string]bool{"14000": true, "14001": true}, "")
		src, _ := newBounded(f)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board()); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("transport error fails the board even with sink", func(t *testing.T) {
		f := makeFake(nil, "14000")
		src, _ := newBounded(f)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board()); err == nil {
			t.Fatal("expected transport error to fail the board")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on transport error, got %d", reported)
		}
	})
}
