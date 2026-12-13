package himalayas

import (
	"context"
	"net/url"
	"strconv"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestBadRowDeduplicationAcrossPagesAndTerms(t *testing.T) {
	const badCompact = `{"title":"Bad","pubDate":"not-a-number"}`
	const badSpaced = `{ "title" : "Bad" , "pubDate" : "not-a-number" }`

	t.Run("repeated malformed row across pages counted once", func(t *testing.T) {
		p1 := make([]string, pageSize)
		for i := 0; i < pageSize-1; i++ {
			p1[i] = row(strconv.Itoa(i))
		}
		p1[pageSize-1] = badCompact

		p2 := []string{badSpaced}
		for i := 0; i < 5; i++ {
			p2 = append(p2, row(strconv.Itoa(100+i)))
		}
		const total = pageSize + 5

		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			switch u.Query().Get("page") {
			case "1":
				return srctest.Reply{Status: 200, Body: []byte(page(total, p1))}, true
			case "2":
				return srctest.Reply{Status: 200, Body: []byte(page(total, p2))}, true
			default:
				t.Errorf("unexpected page %s", u.Query().Get("page"))
				return srctest.Reply{}, false
			}
		})
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		got, err := withDoer(d).List(ctx, board)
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
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			q := u.Query().Get("q")
			rows := make([]string, 10)
			for i := 0; i < 9; i++ {
				rows[i] = row(q + "-" + strconv.Itoa(i))
			}
			if q == "ml" {
				rows[9] = badCompact
			} else {
				rows[9] = badSpaced
			}
			return srctest.Reply{Status: 200, Body: []byte(page(10, rows))}, true
		})
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		got, err := withDoer(d).List(ctx, b)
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
}
