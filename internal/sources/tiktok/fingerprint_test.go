package tiktok

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestTikTokMalformedRowIntraTermDuplicateFailsWithErrShape(t *testing.T) {
	malformed := `{"id":"9101","title":"Role","city_info":"Seattle"}`
	// Single term returning the same malformed JSON row twice must fail with ErrShape.
	s, _, _ := newSource(t, func(body searchBody) srctest.Reply {
		rows := make([]string, 0, 20)
		rows = append(rows, malformed, malformed)
		for i := 0; i < 18; i++ {
			rows = append(rows, rowJSON(fmt.Sprint(1000+i), "Role", "CT_223"))
		}
		return ok(answerJSON(20, rows...))
	})
	ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) {})
	_, err := s.List(ctx, board)
	if !errors.Is(err, ErrShape) {
		t.Fatalf("duplicate malformed row in one term: got err=%v, want ErrShape", err)
	}
}

func TestTikTokMalformedRowAcrossTwoTermsSkipsWithoutDoubleCharging(t *testing.T) {
	malformed := `{"id":"9101","title":"Role","city_info":"Seattle"}`
	s, _, _ := newSource(t, func(body searchBody) srctest.Reply {
		rows := []string{malformed}
		base := 1000
		if body.Keyword == "t2" {
			base = 2000
		}
		for i := 0; i < 9; i++ {
			rows = append(rows, rowJSON(fmt.Sprint(base+i), "Role", "CT_223"))
		}
		return ok(answerJSON(10, rows...))
	})
	var sinkTotal int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkTotal += skipped
	})
	b := sources.Board{ATS: posting.TikTok, Token: "tiktok", Company: "TikTok", Search: "t1", Searches: []string{"t2"}}
	got, err := s.List(ctx, b)
	if err != nil {
		t.Fatalf("same malformed row across two terms failed: %v", err)
	}
	if len(got) != 18 {
		t.Fatalf("got %d postings, want 18", len(got))
	}
	if sinkTotal != 1 {
		t.Fatalf("sinkTotal = %d, want 1 (must not burn Rows.Bad twice)", sinkTotal)
	}
}
