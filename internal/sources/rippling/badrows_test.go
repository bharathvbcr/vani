package rippling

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
	allIDs := make([]string, 10)
	for i := range allIDs {
		allIDs[i] = fmt.Sprintf("job%02d", i)
	}

	makeBounded := func(badCount int, transportErrID string) (*source, *[]Stats) {
		r := replies(allIDs...)
		for i := range badCount {
			id := allIDs[i]
			r[detailURL(id)] = srctest.Reply{
				Status: 200,
				Body:   []byte(fmt.Sprintf(`{"uuid":%q,"name":"Engineer","url":"https://jobs.example/%s","createdOn":"not-a-date"}`, id, id)),
			}
		}
		if transportErrID != "" {
			r[detailURL(transportErrID)] = srctest.Reply{Err: errors.New("transport boom")}
		}
		var reps []Stats
		s, err := NewWith(srctest.New(r), Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { reps = append(reps, st) },
		})
		if err != nil {
			t.Fatal(err)
		}
		src := s.(*source)
		src.now = func() time.Time { return fixedNow }
		return src, &reps
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		src, reps := makeBounded(1, "")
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
		src, _ := makeBounded(1, "")
		if _, err := src.List(context.Background(), board); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		src, _ := makeBounded(2, "")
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
		src, _ := makeBounded(0, allIDs[0])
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
