package tiktok

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/rowstest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestBadRows(t *testing.T) {
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			s, _, _ := newSource(t, func(searchBody) srctest.Reply { return ok(payload) })
			return s.List(ctx, board)
		},
		Payload: func(n int, bad map[int]string) string {
			rows := make([]string, n)
			for i := range rows {
				rows[i] = rowJSON(fmt.Sprint(1000+i), "Role", "CT_223")
				if raw, ok := bad[i]; ok {
					rows[i] = raw
				}
			}
			return answerJSON(n, rows...)
		},
		// Ids are numbers the site uses twice nowhere: each bad row needs its own,
		// because a repeated id is the paging looping.
		BadRows: map[string]string{
			"empty title":        rowJSON("900"+rowstest.Index, "  ", "CT_223"),
			"city_info a string": `{"id":"910` + rowstest.Index + `","title":"Role","city_info":"Seattle"}`,
		},
	})
}

func TestBadRowDeduplicationAcrossPagesAndTerms(t *testing.T) {
	const badCompact = `{"id":"9999","title":"Role","city_info":"Seattle"}`
	const badSpaced = `{ "id" : "9999" , "title" : "Role" , "city_info" : "Seattle" }`

	t.Run("repeated malformed row across pages counted once", func(t *testing.T) {
		page1 := make([]string, pageSize)
		for i := 0; i < pageSize-1; i++ {
			page1[i] = rowJSON(fmt.Sprint(1000+i), "Role", "CT_223")
		}
		page1[pageSize-1] = badCompact

		// Page 2 drifts and repeats the malformed row with extra whitespace plus 5 new valid rows.
		// Total unique rows = pageSize + 5 = 105 (104 valid + 1 malformed).
		page2 := []string{badSpaced}
		for i := 0; i < 5; i++ {
			page2 = append(page2, rowJSON(fmt.Sprint(2000+i), "Role", "CT_223"))
		}
		const total = pageSize + 5

		s, _, _ := newSource(t, func(body searchBody) srctest.Reply {
			switch body.Offset {
			case 0:
				return ok(answerJSON(total, page1...))
			case pageSize:
				return ok(answerJSON(total, page2...))
			default:
				t.Errorf("unexpected offset %d", body.Offset)
				return ok(answerJSON(total))
			}
		})
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		got, err := s.List(ctx, board)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != total-1 {
			t.Fatalf("got %d postings, want %d", len(got), total-1)
		}
		if skipped != 1 {
			t.Errorf("skipped = %d, want 1", skipped)
		}
	})

	t.Run("repeated malformed row across overlapping search terms counted once", func(t *testing.T) {
		b := board
		b.Search = ""
		b.Searches = []string{"ml", "ai"}
		s, _, _ := newSource(t, func(body searchBody) srctest.Reply {
			switch body.Keyword {
			case "ml":
				return ok(answerJSON(10,
					rowJSON("1001", "Role 1", "CT_223"), rowJSON("1002", "Role 2", "CT_223"),
					rowJSON("1003", "Role 3", "CT_223"), rowJSON("1004", "Role 4", "CT_223"),
					rowJSON("1005", "Role 5", "CT_223"), rowJSON("1006", "Role 6", "CT_223"),
					rowJSON("1007", "Role 7", "CT_223"), rowJSON("1008", "Role 8", "CT_223"),
					rowJSON("1009", "Role 9", "CT_223"), badCompact,
				))
			case "ai":
				return ok(answerJSON(10,
					rowJSON("2001", "Role 1", "CT_223"), rowJSON("2002", "Role 2", "CT_223"),
					rowJSON("2003", "Role 3", "CT_223"), rowJSON("2004", "Role 4", "CT_223"),
					rowJSON("2005", "Role 5", "CT_223"), rowJSON("2006", "Role 6", "CT_223"),
					rowJSON("2007", "Role 7", "CT_223"), rowJSON("2008", "Role 8", "CT_223"),
					rowJSON("2009", "Role 9", "CT_223"), badSpaced,
				))
			default:
				t.Errorf("unexpected keyword %q", body.Keyword)
				return ok(answerJSON(0))
			}
		})
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		got, err := s.List(ctx, b)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 18 {
			t.Fatalf("got %d postings, want 18", len(got))
		}
		if skipped != 1 {
			t.Errorf("skipped = %d, want 1", skipped)
		}
	})

	t.Run("valid duplicate id within same query still fails with ErrShape", func(t *testing.T) {
		s, _, _ := newSource(t, func(searchBody) srctest.Reply {
			return ok(answerJSON(2, rowJSON("1001", "Role", "CT_223"), rowJSON("1001", "Role", "CT_223")))
		})
		ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) {})
		if _, err := s.List(ctx, board); !errors.Is(err, ErrShape) {
			t.Fatalf("err = %v, want ErrShape", err)
		}
	})
}
