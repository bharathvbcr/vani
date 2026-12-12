package eightfold

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDetailBadRowIsolation(t *testing.T) {
	detailFixture := readJSON(t, "detail.json")["data"].(map[string]any)
	var allIDs []string
	for i := range 10 {
		allIDs = append(allIDs, fmt.Sprintf("197039355665%04d", i))
	}

	makeSource := func(badCount int, transportErrID string) (*source, *[]Stats) {
		overrides := map[string]func(map[string]any){}
		for i := range badCount {
			overrides[allIDs[i]] = func(d map[string]any) { d["name"] = "" }
		}
		f := &site{
			t:         t,
			positions: map[string][]string{"ml": allIDs},
			detail:    detailFixture,
			override:  overrides,
		}
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if transportErrID != "" {
				if u, err := url.Parse(r.URL); err == nil && u.Path == "/api/pcsx/position_details" && u.Query().Get("position_id") == transportErrID {
					return srctest.Reply{Err: errors.New("transport boom")}, true
				}
			}
			return f.handle(r)
		})
		var reps []Stats
		s := NewWith(d, Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { reps = append(reps, st) },
			Wait:   noWait,
		})
		src := s.(*source)
		src.now = func() time.Time { return fixedNow }
		return src, &reps
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		src, reps := makeSource(1, "")
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := src.List(ctx, board("ml"))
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
		src, _ := makeSource(1, "")
		if _, err := src.List(context.Background(), board("ml")); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		src, _ := makeSource(2, "")
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board("ml")); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("transport error fails the board even with sink", func(t *testing.T) {
		src, _ := makeSource(0, allIDs[0])
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board("ml")); err == nil {
			t.Fatal("expected transport error to fail the board")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on transport error, got %d", reported)
		}
	})
}
