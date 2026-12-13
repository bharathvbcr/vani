package himalayas

import (
	"context"
	"fmt"
	"net/url"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestMalformedRowDeduplicatedAcrossPagesAndTerms(t *testing.T) {
	badObj := `{"guid":"https://himalayas.app/companies/acme/jobs/bad-1","title":999}`
	var p1 []string
	p1 = append(p1, badObj)
	for i := 1; i <= 19; i++ {
		p1 = append(p1, row(fmt.Sprintf("%d", i)))
	}
	// Page 2 repeats badObj plus 1 new valid row -> Added=1, total 21 reached.
	p2 := []string{badObj, row("20")}
	// Term 2 repeats badObj (different key order) plus valid row 1.
	tb := []string{`{"title":999,"guid":"https://himalayas.app/companies/acme/jobs/bad-1"}`, row("1")}

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		u, _ := url.Parse(r.URL)
		q := u.Query().Get("q")
		pg := u.Query().Get("page")
		switch {
		case q == "a" && pg == "1":
			return srctest.Reply{Status: 200, Body: []byte(page(21, p1))}, true
		case q == "a" && pg == "2":
			return srctest.Reply{Status: 200, Body: []byte(page(21, p2))}, true
		case q == "b" && pg == "1":
			return srctest.Reply{Status: 200, Body: []byte(page(2, tb))}, true
		}
		t.Errorf("unexpected request %s", r.URL)
		return srctest.Reply{}, false
	})

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		skipped += n
	})
	ctx, counted := srcutil.CountBadRows(ctx)
	b := board
	b.Search = ""
	b.Searches = []string{"a", "b"}
	got, err := withDoer(d).List(ctx, b)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 20 {
		t.Fatalf("got %d postings, want 20", len(got))
	}
	if skipped != 1 {
		t.Fatalf("sink skipped = %d, want 1 (repeated malformed row deduplicated)", skipped)
	}
	if lc := counted(); lc.Total != 21 || lc.Skipped != 1 {
		t.Fatalf("CountBadRows = %+v, want Total=21 Skipped=1", lc)
	}
}
