package talentbrew

import (
	"context"
	"errors"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDetailBadRowIsolation(t *testing.T) {
	locs := make([]string, 10)
	for i := range locs {
		locs[i] = jobAt("jobs.intuit.com", "27595", i)
	}
	badPage := func(addr string) srctest.Reply {
		return ok(ldPage(addr, ""))
	}

	makeBounded := func(bad map[string]srctest.Reply) (*source, *[]Stats) {
		d := siteDoer(locs, bad)
		src, reps, _ := newBounded(t, d, Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
		})
		return src, reps
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		src, reps := makeBounded(map[string]srctest.Reply{locs[0]: badPage(locs[0])})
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
		src, _ := makeBounded(map[string]srctest.Reply{locs[0]: badPage(locs[0])})
		if _, err := src.List(context.Background(), board); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		src, _ := makeBounded(map[string]srctest.Reply{
			locs[0]: badPage(locs[0]),
			locs[1]: badPage(locs[1]),
		})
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
		src, _ := makeBounded(map[string]srctest.Reply{locs[0]: {Err: errors.New("transport boom")}})
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board); err == nil {
			t.Fatal("expected transport error to fail the board")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on transport error, got %d", reported)
		}
	})

	t.Run("isolated JSON-LD decode failure skipped with sink", func(t *testing.T) {
		badDecode := ok(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"Broken","jobLocation":123}</script></head></html>`)
		src, reps := makeBounded(map[string]srctest.Reply{locs[0]: badDecode})
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := src.List(ctx, board)
		if err != nil || len(got) != 9 || reported != 1 || (*reps)[0].Bad != 1 {
			t.Fatalf("got=%d reported=%d reps=%+v err=%v", len(got), reported, *reps, err)
		}
	})

	t.Run("all fetched rows failing decode aborts board", func(t *testing.T) {
		oneLoc := []string{locs[0]}
		badDecode := ok(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"Broken","jobLocation":123}</script></head></html>`)
		d := siteDoer(oneLoc, map[string]srctest.Reply{locs[0]: badDecode})
		src, _, _ := newBounded(t, d, Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
		})
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, _ int, _ string) {})
		if _, err := src.List(ctx, board); err == nil {
			t.Fatal("expected error when all fetched rows fail")
		}
	})
}
