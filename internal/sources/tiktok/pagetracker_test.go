package tiktok

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestMalformedRowDeduplicatedAcrossTermsAndStrictValidDupPreserved(t *testing.T) {
	// Term "a" and Term "b" both return the same malformed row (a valid ID with
	// a mistyped field) plus the same non-object malformed row (null), alongside
	// 18 valid rows. Each malformed row must be counted only once.
	badObj := `{"id":"7999999999999999999","title":12345}`
	var rowsA, rowsB []string
	rowsA = append(rowsA, badObj, `null`)
	for i := 1; i <= 18; i++ {
		rowsA = append(rowsA, rowJSON(fmt.Sprintf("70000000000000000%02d", i), fmt.Sprintf("Role A%d", i), "CT_1"))
	}
	rowsB = append(rowsB, badObj, `null`)
	for i := 1; i <= 18; i++ {
		rowsB = append(rowsB, rowJSON(fmt.Sprintf("70000000000000000%02d", i), fmt.Sprintf("Role A%d", i), "CT_1"))
	}

	s, _, _ := newSource(t, func(b searchBody) srctest.Reply {
		if b.Keyword == "a" {
			return ok(answerJSON(len(rowsA), rowsA...))
		}
		return ok(answerJSON(len(rowsB), rowsB...))
	})

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		skipped += n
	})
	ctx, counted := srcutil.CountBadRows(ctx)
	b := board
	b.Searches = []string{"a", "b"}
	got, err := s.List(ctx, b)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 18 {
		t.Fatalf("got %d postings, want 18", len(got))
	}
	if skipped != 2 {
		t.Fatalf("sink skipped = %d, want 2 (malformed rows deduplicated across terms)", skipped)
	}
	if lc := counted(); lc.Total != 20 || lc.Skipped != 2 {
		t.Fatalf("CountBadRows = %+v, want Total=20 Skipped=2", lc)
	}

	// Strict duplicate valid ID within one term must still fail with ErrShape.
	sDup, _, _ := newSource(t, func(b searchBody) srctest.Reply {
		return ok(answerJSON(2,
			rowJSON("7000000000000000001", "Role 1", "CT_1"),
			rowJSON("7000000000000000001", "Role 1", "CT_1"),
		))
	})
	_, err = sDup.List(context.Background(), board)
	if !errors.Is(err, ErrShape) || !strings.Contains(err.Error(), "read twice") {
		t.Fatalf("strict duplicate valid ID err = %v, want ErrShape mentioning read twice", err)
	}
}
