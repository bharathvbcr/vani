package oraclehcm

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDetailBadRowIsolation(t *testing.T) {
	allIDs := ids(10)
	badDetail := func(id string) []byte {
		raw, _ := json.Marshal(map[string]any{"items": []any{map[string]any{
			"Id": "999999999", "Title": "Role " + id, "ExternalDescriptionStr": "<p>desc</p>",
			"ExternalPostedStartDate": "2026-10-21T08:36:47+00:00",
			"PrimaryLocation":         "Plano, TX, United States",
		}}})
		return raw
	}

	makeFake := func(badIDs map[string]bool, transportErrID string) *fake {
		return &fake{
			ids: allIDs,
			detail: func(id string) (srctest.Reply, bool) {
				if id == transportErrID {
					return srctest.Reply{Err: errors.New("transport boom")}, true
				}
				if badIDs[id] {
					return ok(badDetail(id)), true
				}
				return srctest.Reply{}, false
			},
		}
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		f := makeFake(map[string]bool{allIDs[0]: true}, "")
		var reps []Stats
		s := withStored(t, f.doer(), func(sources.Board) []posting.Posting { return nil }, func(_ sources.Board, st Stats) {
			reps = append(reps, st)
		})
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := s.List(ctx, jpmc())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 9 {
			t.Fatalf("got %d postings, want 9", len(got))
		}
		if reported != 1 {
			t.Fatalf("sink reported %d bad rows, want 1", reported)
		}
		if len(reps) != 1 || reps[0].Bad != 1 {
			t.Fatalf("Stats = %+v, want Bad=1", reps)
		}
	})

	t.Run("without sink bad row fails the board", func(t *testing.T) {
		f := makeFake(map[string]bool{allIDs[0]: true}, "")
		s := withStored(t, f.doer(), func(sources.Board) []posting.Posting { return nil }, nil)
		if _, err := s.List(context.Background(), jpmc()); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		f := makeFake(map[string]bool{allIDs[0]: true, allIDs[1]: true}, "")
		s := withStored(t, f.doer(), func(sources.Board) []posting.Posting { return nil }, nil)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := s.List(ctx, jpmc()); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("transport error fails the board even with sink", func(t *testing.T) {
		f := makeFake(nil, allIDs[0])
		s := withStored(t, f.doer(), func(sources.Board) []posting.Posting { return nil }, nil)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := s.List(ctx, jpmc()); err == nil {
			t.Fatal("expected transport error to fail the board")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on transport error, got %d", reported)
		}
	})
}
