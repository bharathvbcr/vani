package bamboohr

import (
	"context"
	"fmt"
	"strconv"
	"strings"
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
			details := map[string]string{}
			for i := 1; i <= 30; i++ {
				id := strconv.Itoa(i)
				details[id] = detailJSON(id, "")
			}
			s, _ := newSource(site(payload, details, nil))
			return s.List(ctx, board)
		},
		Payload: func(n int, bad map[int]string) string {
			parts := make([]string, n)
			for i := range n {
				if raw, ok := bad[i]; ok {
					parts[i] = raw
				} else {
					id := strconv.Itoa(i + 1)
					parts[i] = fmt.Sprintf(`{"id":%q,"jobOpeningName":"Job %s","departmentLabel":"Eng","employmentStatusLabel":"Full-Time","isRemote":null,"locationType":"0","location":{"city":"Berlin","state":null}}`, id, id)
				}
			}
			return fmt.Sprintf(`{"meta":{"totalCount":%d},"result":[%s]}`, n, strings.Join(parts, ","))
		},
		BadRows: map[string]string{
			"empty id":            `{"id":"","jobOpeningName":"Job","location":{"city":"Berlin"}}`,
			"wrong type isRemote": `{"id":"9` + rowstest.Index + `","jobOpeningName":"Job","isRemote":"yes"}`,
		},
	})

	t.Run("duplicate key skipped with sink and fails without sink", func(t *testing.T) {
		ids := make([]string, 12)
		details := map[string]string{}
		for i := range 12 {
			id := strconv.Itoa(i + 1)
			ids[i] = id
			details[id] = detailJSON(id, "")
		}
		ids[3] = ids[0] // duplicate key
		payload := listJSON(12, ids...)
		var skipped int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		s, _ := newSource(site(payload, details, nil))
		got, err := s.List(ctx, board)
		if err != nil {
			t.Fatalf("duplicate key with sink failed: %v", err)
		}
		if len(got) != 11 || skipped != 1 {
			t.Fatalf("got %d postings, skipped %d; want 11 and 1", len(got), skipped)
		}
		s2, _ := newSource(site(payload, details, nil))
		if _, err := s2.List(context.Background(), board); err == nil {
			t.Fatal("duplicate key without sink should fail")
		}
	})
}

func TestCombinedListingAndDetailBadRowCap(t *testing.T) {
	build := func(detailBad int) *source {
		parts := make([]string, 20)
		details := map[string]string{}
		badDetails := map[string]srctest.Reply{}
		for i := range 20 {
			id := strconv.Itoa(i + 1)
			if i == 0 {
				parts[i] = `{"id":"","jobOpeningName":"Bad"}`
			} else {
				parts[i] = fmt.Sprintf(`{"id":%q,"jobOpeningName":"Job %s","departmentLabel":"Eng","employmentStatusLabel":"Full-Time","isRemote":null,"locationType":"0","location":{"city":"Berlin","state":null}}`, id, id)
				if i <= detailBad {
					badDetails[id] = ok(fmt.Sprintf(`{"result":{"jobOpening":{"jobOpeningShareUrl":"","jobOpeningName":"Job %s","jobOpeningStatus":"Open","description":"<p>Body</p>"}}}`, id))
				} else {
					details[id] = detailJSON(id, "")
				}
			}
		}
		payload := fmt.Sprintf(`{"meta":{"totalCount":20},"result":[%s]}`, strings.Join(parts, ","))
		s, _ := newSource(site(payload, details, badDetails))
		return s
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
