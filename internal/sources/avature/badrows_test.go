package avature

import (
	"context"
	"net/url"
	"strconv"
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
	detailTmpl := readFile(t, "detail.html")
	emptyPage := listPage(`<article class="article article--result">` + noJobs + `</article>`)
	rowstest.Check(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				if u.Path == "/robots.txt" {
					return srctest.Reply{Status: 200, Body: []byte(robotsTxt)}, true
				}
				if strings.HasPrefix(u.Path, "/careers/OpenRoles") {
					if u.Query().Get("jobOffset") == "0" {
						return srctest.Reply{Status: 200, Body: []byte(payload)}, true
					}
					return srctest.Reply{Status: 200, Body: []byte(emptyPage)}, true
				}
				if strings.HasPrefix(u.Path, "/careers/JobDetail/") {
					parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
					id := parts[len(parts)-1]
					body := strings.ReplaceAll(detailTmpl, fixtureDetailID, id)
					return srctest.Reply{Status: 200, Body: []byte(body)}, true
				}
				return srctest.Reply{}, false
			})
			s := &source{d: d, now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}
			return s.List(ctx, board())
		},
		Payload: func(n int, bad map[int]string) string {
			cards := make([]string, n)
			for i := range n {
				if raw, ok := bad[i]; ok {
					cards[i] = raw
				} else {
					id := strconv.Itoa(14000 + i)
					cards[i] = card(id, "Role "+id, "New York, NY")
				}
			}
			return listPage(cards...)
		},
		BadRows: map[string]string{
			"no job link": `<article class="article article--result"><p>No link here ` + rowstest.Index + `</p></article>`,
			"two job ids": `<article class="article article--result">` +
				`<a href="https://` + host + `/careers/JobDetail/Role-A/990` + rowstest.Index + `">Role A</a>` +
				`<a href="https://` + host + `/careers/JobDetail/Role-B/991` + rowstest.Index + `">View role</a>` +
				`</article>`,
			"missing title link": `<article class="article article--result">` +
				`<a href="https://` + host + `/careers/JobDetail/Role-C/992` + rowstest.Index + `">View role</a>` +
				`</article>`,
		},
	})
}

func TestBadRowsCountSingleTotalAndCombinedCap(t *testing.T) {
	detailTmpl := readFile(t, "detail.html")
	emptyPage := listPage(`<article class="article article--result">` + noJobs + `</article>`)
	// 20 cards: card 0 has no job link; detail for card 1 (14001) has empty description/title -> 2/20 combined.
	cards := make([]string, 20)
	for i := range 20 {
		if i == 0 {
			cards[i] = `<article class="article article--result"><p>No link</p></article>`
		} else {
			id := strconv.Itoa(14000 + i)
			cards[i] = card(id, "Role "+id, "New York, NY")
		}
	}
	page0 := listPage(cards...)
	badDetails := map[string]bool{"14001": true}
	makeSource := func() *source {
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			if u.Path == "/robots.txt" {
				return srctest.Reply{Status: 200, Body: []byte(robotsTxt)}, true
			}
			if strings.HasPrefix(u.Path, "/careers/OpenRoles") {
				if u.Query().Get("jobOffset") == "0" {
					return srctest.Reply{Status: 200, Body: []byte(page0)}, true
				}
				return srctest.Reply{Status: 200, Body: []byte(emptyPage)}, true
			}
			if strings.HasPrefix(u.Path, "/careers/JobDetail/") {
				parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
				id := parts[len(parts)-1]
				if badDetails[id] {
					return srctest.Reply{Status: 200, Body: []byte(`<html><head><link rel="canonical" href="https://` + host + `/careers/JobDetail/Role/999999"></head><body></body></html>`)}, true
				}
				body := strings.ReplaceAll(detailTmpl, fixtureDetailID, id)
				return srctest.Reply{Status: 200, Body: []byte(body)}, true
			}
			return srctest.Reply{}, false
		})
		return &source{d: d, now: func() time.Time { return fixedNow }, wait: func(context.Context, time.Duration) error { return nil }}
	}

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
	ctx, counted := srcutil.CountBadRows(ctx)
	got, err := makeSource().List(ctx, board())
	if err != nil {
		t.Fatalf("2/20 combined bad rows failed: %v", err)
	}
	if len(got) != 18 || skipped != 2 {
		t.Fatalf("got %d postings, skipped %d; want 18 and 2", len(got), skipped)
	}
	if c := counted(); c != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
		t.Fatalf("CountBadRows = %+v, want Total:20 Skipped:2 Used:true", c)
	}

	badDetails["14002"] = true
	var calls2 int
	ctx2 := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls2++ })
	if _, err := makeSource().List(ctx2, board()); err == nil {
		t.Fatal("3/20 combined bad rows succeeded, want failure")
	}
	if calls2 != 0 {
		t.Fatalf("failed board reported %d times to sink, want 0", calls2)
	}
}
