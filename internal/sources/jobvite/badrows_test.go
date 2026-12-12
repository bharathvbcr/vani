package jobvite

import (
	"context"
	"errors"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDetailBadRowIsolation(t *testing.T) {
	ids := idsN(10)
	list := listOf(ids...)
	badPage := ok(`<html><body>` + descOpen + `>   ` + descEnd + `</body></html>`)

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		d := site(t, list, ids, map[string]srctest.Reply{ids[0]: badPage})
		src, reps := newBounded(t, d, nil, nil)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := src.List(ctx, board)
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
		d := site(t, list, ids, map[string]srctest.Reply{ids[0]: badPage})
		src, _ := newBounded(t, d, nil, nil)
		if _, err := src.List(context.Background(), board); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		d := site(t, list, ids, map[string]srctest.Reply{ids[0]: badPage, ids[1]: badPage})
		src, _ := newBounded(t, d, nil, nil)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("transport error fails the board even with sink", func(t *testing.T) {
		d := site(t, list, ids, map[string]srctest.Reply{ids[0]: {Err: errors.New("transport boom")}})
		src, _ := newBounded(t, d, nil, nil)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board); err == nil {
			t.Fatal("expected transport error to fail the board")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on transport error, got %d", reported)
		}
	})
}
