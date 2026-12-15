package smartrecruiters

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/rowstest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func srDetailReply(id string) srctest.Reply {
	body := fmt.Sprintf(`{
		"id": %q,
		"name": "Engineer %s",
		"releasedDate": "2026-10-27T23:38:56.725Z",
		"postingUrl": "https://jobs.smartrecruiters.com/ServiceNow/%s-engineer",
		"location": {"city":"Santa Clara","region":"California","country":"us","fullLocation":"Santa Clara, California, United States"},
		"company": {"name":"ServiceNow","identifier":"ServiceNow"},
		"jobAd": {"sections": {"jobDescription": {"title":"Job Description","text":"<p>Build systems.</p>"}}}
	}`, id, id, id)
	return srctest.Reply{Status: 200, Body: []byte(body)}
}

func TestBadRows(t *testing.T) {
	const baseURL = "https://api.smartrecruiters.com/v1/companies/ServiceNow/postings"
	goodRow := func(i int) string {
		id := fmt.Sprintf("74400015817%04d", i)
		return fmt.Sprintf(`{"id":%q,"name":"Engineer %d","releasedDate":"2026-10-27T23:38:56.725Z","location":{"city":"Santa Clara","country":"us"},"company":{"name":"ServiceNow"}}`, id, i)
	}
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				if strings.HasPrefix(r.URL, baseURL+"?") {
					return srctest.Reply{Status: 200, Body: []byte(payload)}, true
				}
				if id, ok := strings.CutPrefix(r.URL, baseURL+"/"); ok {
					return srDetailReply(id), true
				}
				return srctest.Reply{}, false
			})
			return src(t, d, nil).List(ctx, srBoard())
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
			return fmt.Sprintf(`{"totalFound":%d,"content":[%s]}`, n, strings.Join(parts, ","))
		},
		BadRows: map[string]string{
			"invalid id":       `{"id":"bad id ` + rowstest.Index + `","name":"Eng","releasedDate":"2026-10-27T23:38:56.725Z"}`,
			"bad releasedDate": `{"id":"74400099999` + rowstest.Index + `","name":"Eng","releasedDate":"not-a-date"}`,
			"wrong type id":    `{"id":12345,"name":"Eng","releasedDate":"2026-10-27T23:38:56.725Z"}`,
		},
	})
}

func TestBadRowsCountSingleTotalAndCombinedCap(t *testing.T) {
	const baseURL = "https://api.smartrecruiters.com/v1/companies/ServiceNow/postings"
	// 20 rows: row 0 has bad listing ID; detail for row 1 has bad releasedDate -> 2/20 combined == MaxGone(20).
	parts := make([]string, 20)
	for i := range 20 {
		id := fmt.Sprintf("74400015817%04d", i)
		if i == 0 {
			parts[i] = `{"id":"bad id","name":"Eng","releasedDate":"2026-10-27T23:38:56.725Z"}`
		} else {
			parts[i] = fmt.Sprintf(`{"id":%q,"name":"Engineer %d","releasedDate":"2026-10-27T23:38:56.725Z","location":{"city":"Santa Clara","country":"us"},"company":{"name":"ServiceNow"}}`, id, i)
		}
	}
	listBody := fmt.Sprintf(`{"totalFound":20,"content":[%s]}`, strings.Join(parts, ","))
	badDetails := map[string]bool{"744000158170001": true}
	makeDoer := func() *srctest.Doer {
		return srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if strings.HasPrefix(r.URL, baseURL+"?") {
				return srctest.Reply{Status: 200, Body: []byte(listBody)}, true
			}
			if id, ok := strings.CutPrefix(r.URL, baseURL+"/"); ok {
				if badDetails[id] {
					var m map[string]any
					_ = json.Unmarshal(srDetailReply(id).Body, &m)
					m["releasedDate"] = "not-a-date"
					raw, _ := json.Marshal(m)
					return srctest.Reply{Status: 200, Body: raw}, true
				}
				return srDetailReply(id), true
			}
			return srctest.Reply{}, false
		})
	}

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
	ctx, counted := srcutil.CountBadRows(ctx)
	got, err := src(t, makeDoer(), nil).List(ctx, srBoard())
	if err != nil {
		t.Fatalf("2/20 combined bad rows failed: %v", err)
	}
	if len(got) != 18 || skipped != 2 {
		t.Fatalf("got %d postings, skipped %d; want 18 and 2", len(got), skipped)
	}
	if c := counted(); c != (srcutil.ListingCount{Total: 20, Skipped: 2, Used: true}) {
		t.Fatalf("CountBadRows = %+v, want Total:20 Skipped:2 Used:true", c)
	}

	// Adding a second bad detail (3/20 combined > MaxGone(20)=2) fails the board with zero sink reports.
	badDetails["744000158170002"] = true
	var calls2 int
	ctx2 := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls2++ })
	if _, err := src(t, makeDoer(), nil).List(ctx2, srBoard()); err == nil {
		t.Fatal("3/20 combined bad rows succeeded, want failure")
	}
	if calls2 != 0 {
		t.Fatalf("failed board reported %d times to sink, want 0", calls2)
	}
}
