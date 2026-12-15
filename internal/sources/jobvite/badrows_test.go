package jobvite

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/rowstest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestBadRows(t *testing.T) {
	rowstest.Check(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				switch r.URL {
				case robotsURL:
					return srctest.Reply{Status: 404, Body: []byte("not found")}, true
				case listURL:
					return ok(payload), true
				}
				if id, found := strings.CutPrefix(r.URL, "https://jobs.jobvite.com/nutanix/job/"); found {
					return ok(jobPage(t, id)), true
				}
				return srctest.Reply{}, false
			})
			s := &source{d: d, now: func() time.Time { return fixedNow }, wait: noWait}
			return s.List(ctx, board)
		},
		Payload: func(n int, bad map[int]string) string {
			var b strings.Builder
			b.WriteString(`<html><body><table class="jv-job-list"><tbody>`)
			for i := range n {
				if raw, ok := bad[i]; ok {
					b.WriteString(raw)
					continue
				}
				id := fmt.Sprintf("j%07d", i)
				fmt.Fprintf(&b, "<tr>\n<td class=\"jv-job-list-name\">\n<a href=\"/nutanix/job/%s\">Role %s</a>\n</td>\n<td class=\"jv-job-list-location\">\n San Jose, California\n</td>\n</tr>\n", id, id)
			}
			b.WriteString("</tbody></table></body></html>")
			return b.String()
		},
		BadRows: map[string]string{
			"unreadable cell": `<tr><td class="jv-job-list-name">Broken cell ` + rowstest.Index + `</td><td class="jv-job-list-location">San Jose</td></tr>`,
			"foreign company": `<tr><td class="jv-job-list-name"><a href="/otherco/job/f0000` + rowstest.Index + `">Role</a></td><td class="jv-job-list-location">San Jose</td></tr>`,
			"empty title":     `<tr><td class="jv-job-list-name"><a href="/nutanix/job/e0000` + rowstest.Index + `">   </a></td><td class="jv-job-list-location">San Jose</td></tr>`,
		},
	})
}

func TestBadRowsCountSingleTotalAndCombinedCap(t *testing.T) {
	// 20 rows: row 0 is an unreadable cell; detail for row 1 (j0000001) has empty description -> 2/20 combined.
	var b strings.Builder
	b.WriteString(`<html><body><table class="jv-job-list"><tbody>`)
	for i := range 20 {
		if i == 0 {
			b.WriteString(`<tr><td class="jv-job-list-name">Unreadable</td><td class="jv-job-list-location">San Jose</td></tr>`)
			continue
		}
		id := fmt.Sprintf("j%07d", i)
		fmt.Fprintf(&b, "<tr>\n<td class=\"jv-job-list-name\">\n<a href=\"/nutanix/job/%s\">Role %s</a>\n</td>\n<td class=\"jv-job-list-location\">\n San Jose, California\n</td>\n</tr>\n", id, id)
	}
	b.WriteString("</tbody></table></body></html>")
	listHTML := b.String()

	badDetails := map[string]bool{"j0000001": true}
	makeSource := func() *source {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			switch r.URL {
			case robotsURL:
				return srctest.Reply{Status: 404, Body: []byte("not found")}, true
			case listURL:
				return ok(listHTML), true
			}
			if id, found := strings.CutPrefix(r.URL, "https://jobs.jobvite.com/nutanix/job/"); found {
				if badDetails[id] {
					return ok(`<html><body><h2 class="jv-header">Role</h2><div class="jv-job-detail-description">   </div><div class="jv-job-detail-bottom-actions"></div></body></html>`), true
				}
				return ok(jobPage(t, id)), true
			}
			return srctest.Reply{}, false
		})
		return &source{d: d, now: func() time.Time { return fixedNow }, wait: noWait}
	}

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
	ctx, counted := srcutil.CountBadRows(ctx)
	got, err := makeSource().List(ctx, board)
	if err != nil {
		t.Fatalf("2/20 combined bad rows failed: %v", err)
	}
	if len(got) != 18 || skipped != 2 {
		t.Fatalf("got %d postings, skipped %d; want 18 and 2", len(got), skipped)
	}
	if c := counted(); c != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
		t.Fatalf("CountBadRows = %+v, want Total:20 Skipped:2 Used:true", c)
	}

	badDetails["j0000002"] = true
	var calls2 int
	ctx2 := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls2++ })
	if _, err := makeSource().List(ctx2, board); err == nil {
		t.Fatal("3/20 combined bad rows succeeded, want failure")
	}
	if calls2 != 0 {
		t.Fatalf("failed board reported %d times to sink, want 0", calls2)
	}
}
