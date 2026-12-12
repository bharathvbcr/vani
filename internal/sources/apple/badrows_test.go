package apple

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDetailBadRowIsolation(t *testing.T) {
	jd := fixture(t)
	slug := jd["transformedPostingTitle"].(string)

	makePages := func(badCount int, transportErrID string) map[string]srctest.Reply {
		var rows [][3]string
		replies := map[string]srctest.Reply{}
		for i := range 10 {
			id := fmt.Sprintf("2006779%02d", i)
			rows = append(rows, [3]string{id, "3760", slug})
			u := detailURL(id, "3760", slug)
			switch {
			case id == transportErrID:
				replies[u] = srctest.Reply{Err: errors.New("transport boom")}
			case i < badCount:
				replies[u] = srctest.Reply{Status: 200, Body: []byte(detailsPage(t, with(jd, "positionId", id, "postingTitle", "")))}
			default:
				replies[u] = srctest.Reply{Status: 200, Body: []byte(detailsPage(t, with(jd, "positionId", id)))}
			}
		}
		replies[pageURL("ML", nil, 1)] = srctest.Reply{Status: 200, Body: []byte(searchPage("10", rows...))}
		return replies
	}

	newBounded := func(replies map[string]srctest.Reply) (*source, *[]Stats) {
		var reps []Stats
		s := NewWith(srctest.New(replies), Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { reps = append(reps, st) },
		})
		src := s.(*source)
		src.now = func() time.Time { return fixedNow }
		return src, &reps
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		src, reps := newBounded(makePages(1, ""))
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := src.List(ctx, board("ML"))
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
		src, _ := newBounded(makePages(1, ""))
		if _, err := src.List(context.Background(), board("ML")); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		src, _ := newBounded(makePages(2, ""))
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board("ML")); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("transport error fails the board even with sink", func(t *testing.T) {
		src, _ := newBounded(makePages(0, "200677900"))
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board("ML")); err == nil {
			t.Fatal("expected transport error to fail the board")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on transport error, got %d", reported)
		}
	})
}
