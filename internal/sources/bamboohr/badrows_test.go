package bamboohr

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/rowstest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func bambooDetailBody(id string) string {
	return fmt.Sprintf(`{"result":{"jobOpening":{
		"jobOpeningShareUrl":"https://sortitt.bamboohr.com/careers/%s",
		"jobOpeningName":"Job %s",
		"jobOpeningStatus":"Open",
		"departmentLabel":"Eng",
		"employmentStatusLabel":"Full-Time",
		"description":"<p>Build systems %s.</p>",
		"datePosted":"2026-10-20",
		"locationType":"0",
		"location":{"city":"Berlin","state":null,"addressCountry":"Germany"}
	}}}`, id, id, id)
}

func TestBadRows(t *testing.T) {
	goodRow := func(i int) string {
		id := fmt.Sprintf("%d", 100+i)
		return fmt.Sprintf(`{"id":%q,"jobOpeningName":"Job %s","departmentLabel":"Eng","employmentStatusLabel":"Full-Time","isRemote":null,"locationType":"0","location":{"city":"Berlin","state":null}}`, id, id)
	}
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				if r.URL == listEndpoint {
					return ok(payload), true
				}
				rest, found := strings.CutPrefix(r.URL, detailBase)
				id, found2 := strings.CutSuffix(rest, "/detail")
				if found && found2 {
					return ok(bambooDetailBody(id)), true
				}
				return srctest.Reply{}, false
			})
			s, _ := newSource(d)
			return s.List(ctx, board)
		},
		Payload: func(n int, bad map[int]string) string {
			parts := make([]string, n)
			for i := range n {
				if raw, ok := bad[i]; ok {
					parts[i] = raw
				} else {
					parts[i] = goodRow(i)
				}
			}
			return fmt.Sprintf(`{"meta":{"totalCount":%d},"result":[%s]}`, n, strings.Join(parts, ","))
		},
		BadRows: map[string]string{
			"empty id":          `{"id":"","jobOpeningName":"Job ` + rowstest.Index + `"}`,
			"wrong type id":     `{"id":12345,"jobOpeningName":"Job ` + rowstest.Index + `"}`,
			"wrong type remote": `{"id":"99` + rowstest.Index + `","jobOpeningName":"Job","isRemote":"yes"}`,
		},
	})
}

func TestBadRowsDuplicateAndCombinedCap(t *testing.T) {
	// 20 rows: row 1 duplicates row 0's id ("100"); detail for row 2 ("102") has invalid datePosted -> 2/20 combined.
	parts := make([]string, 20)
	for i := range 20 {
		id := fmt.Sprintf("%d", 100+i)
		if i == 1 {
			id = "100"
		}
		parts[i] = fmt.Sprintf(`{"id":%q,"jobOpeningName":"Job %s","departmentLabel":"Eng","employmentStatusLabel":"Full-Time","isRemote":null,"locationType":"0","location":{"city":"Berlin","state":null}}`, id, id)
	}
	listBody := fmt.Sprintf(`{"meta":{"totalCount":20},"result":[%s]}`, strings.Join(parts, ","))
	badDetails := map[string]bool{"102": true}
	makeDoer := func() *srctest.Doer {
		return srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if r.URL == listEndpoint {
				return ok(listBody), true
			}
			rest, found := strings.CutPrefix(r.URL, detailBase)
			id, found2 := strings.CutSuffix(rest, "/detail")
			if found && found2 {
				if badDetails[id] {
					return ok(strings.Replace(bambooDetailBody(id), `"2026-10-20"`, `"not-a-date"`, 1)), true
				}
				return ok(bambooDetailBody(id)), true
			}
			return srctest.Reply{}, false
		})
	}

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
	ctx, counted := srcutil.CountBadRows(ctx)
	s, _ := newSource(makeDoer())
	got, err := s.List(ctx, board)
	if err != nil {
		t.Fatalf("2/20 combined bad rows failed: %v", err)
	}
	if len(got) != 18 || skipped != 2 {
		t.Fatalf("got %d postings, skipped %d; want 18 and 2", len(got), skipped)
	}
	if c := counted(); c != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
		t.Fatalf("CountBadRows = %+v, want Total:20 Skipped:2 Used:true", c)
	}

	badDetails["103"] = true
	var calls2 int
	ctx2 := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls2++ })
	s2, _ := newSource(makeDoer())
	if _, err := s2.List(ctx2, board); err == nil {
		t.Fatal("3/20 combined bad rows succeeded, want failure")
	}
	if calls2 != 0 {
		t.Fatalf("failed board reported %d times to sink, want 0", calls2)
	}
}
