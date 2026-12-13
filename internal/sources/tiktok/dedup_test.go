package tiktok

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestTikTokIntraTermMalformedDuplicateFailsStrictly(t *testing.T) {
	badRow := `"corrupt-tiktok-row"`
	// Page 1 (offset 0, 50 rows) has badRow + 49 valid rows; Page 2 (offset 50)
	// repeats badRow -> TikTok's DupFail policy must reject with ErrShape wrapping ErrDuplicateRow.
	s, _, _ := newSource(t, func(b searchBody) srctest.Reply {
		if b.Offset == 0 {
			rows := make([]string, 0, pageSize)
			rows = append(rows, badRow)
			for i := 0; i < pageSize-1; i++ {
				rows = append(rows, rowJSON(fmt.Sprint(2000+i), fmt.Sprintf("Role %d", i), "CT_223"))
			}
			return ok(answerJSON(pageSize+2, rows...))
		}
		return ok(answerJSON(pageSize+2, badRow, rowJSON("2999", "Role extra", "CT_223")))
	})

	ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) {})
	b := board
	b.Searches = []string{"go"}
	_, err := s.List(ctx, b)
	if !errors.Is(err, ErrShape) || !errors.Is(err, srcutil.ErrDuplicateRow) {
		t.Fatalf("err = %v, want ErrShape wrapping srcutil.ErrDuplicateRow", err)
	}
}

func TestTikTokOverlappingTermsMalformedDedup(t *testing.T) {
	badRow := `"corrupt-tiktok-row"`
	s, _, _ := newSource(t, func(b searchBody) srctest.Reply {
		switch b.Keyword {
		case "a":
			rows := []string{badRow}
			for i := 0; i < 9; i++ {
				rows = append(rows, rowJSON(fmt.Sprint(3000+i), fmt.Sprintf("Role %d", i), "CT_223"))
			}
			return ok(answerJSON(10, rows...))
		case "b":
			return ok(answerJSON(3, badRow, rowJSON("3000", "Role 0", "CT_223"), rowJSON("3099", "Role 99", "CT_223")))
		}
		return ok(answerJSON(0))
	})

	var sinkSkipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		sinkSkipped += n
	})
	b := board
	b.Searches = []string{"a", "b"}
	got, err := s.List(ctx, b)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(got) != 10 {
		t.Fatalf("len(got) = %d, want 10 unique valid postings", len(got))
	}
	if sinkSkipped != 1 {
		t.Fatalf("sinkSkipped = %d, want 1 (malformed row charged once across overlapping terms)", sinkSkipped)
	}
}
