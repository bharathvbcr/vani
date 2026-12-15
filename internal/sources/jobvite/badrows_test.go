package jobvite

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/rowstest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDetailBadRowIsolation(t *testing.T) {
	ids := idsN(10)
	list := listOf(ids...)
	badPage := ok(`<html><body>` + descOpen + `>   ` + descEnd + `</body></html>`)

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		d := site(t, list, ids, map[string]srctest.Reply{ids[0]: badPage})
		src, reps := newBounded(t, d, nil, nil)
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
		d := site(t, list, ids, map[string]srctest.Reply{ids[0]: badPage})
		src, _ := newBounded(t, d, nil, nil)
		if _, err := src.List(context.Background(), board); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		d := site(t, list, ids, map[string]srctest.Reply{ids[0]: badPage, ids[1]: badPage})
		src, _ := newBounded(t, d, nil, nil)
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
		d := site(t, list, ids, map[string]srctest.Reply{ids[0]: {Err: errors.New("transport boom")}})
		src, _ := newBounded(t, d, nil, nil)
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

func TestBadRows(t *testing.T) {
	allIDs := idsN(30)
	rowstest.Check(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := site(t, payload, allIDs, nil)
			src, _ := newBounded(t, d, nil, nil)
			return src.List(ctx, board)
		},
		Payload: func(n int, bad map[int]string) string {
			var b strings.Builder
			b.WriteString(`<html><body><table class="jv-job-list"><tbody>`)
			for i := range n {
				if raw, ok := bad[i]; ok {
					b.WriteString(raw)
					continue
				}
				id := allIDs[i]
				fmt.Fprintf(&b, "<tr>\n<td class=\"jv-job-list-name\">\n<a href=\"/nutanix/job/%s\">Role %s</a>\n</td>\n<td class=\"jv-job-list-location\">\n San Jose,\n California\n</td>\n</tr>\n", id, id)
			}
			b.WriteString("</tbody></table></body></html>")
			return b.String()
		},
		BadRows: map[string]string{
			"unreadable cell": "<tr>\n<td class=\"jv-job-list-name\">\n<span>not a link " + rowstest.Index + "</span>\n</td>\n<td class=\"jv-job-list-location\">San Jose</td>\n</tr>\n",
			"foreign link":    "<tr>\n<td class=\"jv-job-list-name\">\n<a href=\"/otherco/job/x" + rowstest.Index + "abcdef\">Role</a>\n</td>\n<td class=\"jv-job-list-location\">San Jose</td>\n</tr>\n",
			"empty title":     "<tr>\n<td class=\"jv-job-list-name\">\n<a href=\"/nutanix/job/e" + rowstest.Index + "abcdef\">   </a>\n</td>\n<td class=\"jv-job-list-location\">San Jose</td>\n</tr>\n",
		},
	})
}

func TestCombinedListingAndDetailBadRowCap(t *testing.T) {
	allIDs := idsN(20)
	badPage := ok(`<html><body>` + descOpen + `>   ` + descEnd + `</body></html>`)

	build := func(detailBad int) *source {
		var b strings.Builder
		b.WriteString(`<html><body><table class="jv-job-list"><tbody>`)
		for i := range 20 {
			if i == 0 {
				b.WriteString("<tr>\n<td class=\"jv-job-list-name\">\n<span>unreadable</span>\n</td>\n<td class=\"jv-job-list-location\">San Jose</td>\n</tr>\n")
				continue
			}
			id := allIDs[i]
			fmt.Fprintf(&b, "<tr>\n<td class=\"jv-job-list-name\">\n<a href=\"/nutanix/job/%s\">Role %s</a>\n</td>\n<td class=\"jv-job-list-location\">San Jose</td>\n</tr>\n", id, id)
		}
		b.WriteString("</tbody></table></body></html>")
		badReplies := map[string]srctest.Reply{}
		for i := 1; i <= detailBad; i++ {
			badReplies[allIDs[i]] = badPage
		}
		d := site(t, b.String(), allIDs, badReplies)
		src, _ := newBounded(t, d, nil, nil)
		return src
	}

	t.Run("within combined cap reports single-counted total", func(t *testing.T) {
		var skipped int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		ctx, counted := srcutil.CountBadRows(ctx)
		got, err := build(1).List(ctx, board)
		if err != nil {
			t.Fatalf("unexpected error at 2/20 combined bad rows: %v", err)
		}
		if len(got) != 18 {
			t.Fatalf("len(got) = %d, want 18", len(got))
		}
		if skipped != 2 {
			t.Fatalf("sink skipped = %d, want 2", skipped)
		}
		if lc := counted(); lc != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
			t.Fatalf("CountBadRows = %+v, want {Total:20 Skipped:2 Used:true}", lc)
		}
	})

	t.Run("over combined cap fails closed with zero sink calls", func(t *testing.T) {
		var calls int
		ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls++ })
		ctx, counted := srcutil.CountBadRows(ctx)
		if _, err := build(2).List(ctx, board); err == nil {
			t.Fatal("expected failure at 3/20 combined bad rows")
		}
		if calls != 0 {
			t.Fatalf("sink calls = %d, want 0", calls)
		}
		if lc := counted(); lc.Total != 20 {
			t.Fatalf("CountBadRows.Total = %d, want 20", lc.Total)
		}
	})
}
