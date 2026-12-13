package meta

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDetailBadRowIsolation(t *testing.T) {
	ids := idsN(10)
	badPage := ok(strings.ReplaceAll(fixture(t, "job.html"), "Hardware Engineer, PCB Layout", ""))

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		d := site(t, ids, map[string]srctest.Reply{ids[0]: badPage})
		src, reps := newBounded(t, d, nil)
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
		d := site(t, ids, map[string]srctest.Reply{ids[0]: badPage})
		src, _ := newBounded(t, d, nil)
		if _, err := src.List(context.Background(), board); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		d := site(t, ids, map[string]srctest.Reply{ids[0]: badPage, ids[1]: badPage})
		src, _ := newBounded(t, d, nil)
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
		d := site(t, ids, map[string]srctest.Reply{ids[0]: {Err: errors.New("transport boom")}})
		src, _ := newBounded(t, d, nil)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board); err == nil {
			t.Fatal("expected transport error to fail the board")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on transport error, got %d", reported)
		}
	})

	t.Run("unreadable jsonld isolated as bad row with sink", func(t *testing.T) {
		broken := ok(`<html><head><script type="application/ld+json">{"@type":"Organization","name":"Meta"}</script></head></html>`)
		d := site(t, ids, map[string]srctest.Reply{ids[0]: broken})
		src, reps := newBounded(t, d, nil)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := src.List(ctx, board)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 9 || reported != 1 || len(*reps) != 1 || (*reps)[0].Bad != 1 {
			t.Fatalf("got=%d reported=%d stats=%+v", len(got), reported, *reps)
		}
	})
}
