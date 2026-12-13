package amazon

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestMalformedRowDeduplicatedAcrossPagesAndTerms(t *testing.T) {
	validJob := func(id int) string {
		return fmt.Sprintf(`{"id_icims":"%d","title":"Engineer %d","job_path":"/en/jobs/%d/engineer-%d","normalized_location":"Seattle, Washington, USA","posted_date":"October 1, 2026","description":"desc"}`, id, id, id, id)
	}
	badObj := `{"id_icims":"999999","title":42}`

	// Term "a": hits=11. Page 0 has 9 valid + badObj (10 unique rows).
	// Page 1 (offset 10) repeats badObj + 1 new valid row -> only 1 new row added, reaching 11.
	// Term "b": hits=2. Repeats badObj (reordered keys) + 1 valid row already in term "a".
	var p0 []string
	p0 = append(p0, badObj)
	for i := 1; i <= 9; i++ {
		p0 = append(p0, validJob(1000+i))
	}
	p1 := []string{badObj, validJob(1010)}
	pb := []string{`{"title":42,"id_icims":"999999"}`, validJob(1001)}

	s, _ := newSource(func(r srctest.Request) (srctest.Reply, bool) {
		u, _ := url.Parse(r.URL)
		term := u.Query().Get("base_query")
		off := u.Query().Get("offset")
		switch {
		case term == "a" && off == "0":
			return srctest.Reply{Status: 200, Body: []byte(`{"error":null,"hits":11,"jobs":[` + strings.Join(p0, ",") + `]}`)}, true
		case term == "a" && off == "10":
			return srctest.Reply{Status: 200, Body: []byte(`{"error":null,"hits":11,"jobs":[` + strings.Join(p1, ",") + `]}`)}, true
		case term == "b" && off == "0":
			return srctest.Reply{Status: 200, Body: []byte(`{"error":null,"hits":2,"jobs":[` + strings.Join(pb, ",") + `]}`)}, true
		}
		t.Errorf("unexpected request %s", r.URL)
		return srctest.Reply{}, false
	})

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		skipped += n
	})
	ctx, counted := srcutil.CountBadRows(ctx)
	got, err := s.List(ctx, board("a", "b"))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 10 {
		t.Fatalf("got %d postings, want 10", len(got))
	}
	if skipped != 1 {
		t.Fatalf("sink skipped = %d, want 1 (repeated malformed row deduplicated)", skipped)
	}
	if lc := counted(); lc.Total != 11 || lc.Skipped != 1 {
		t.Fatalf("CountBadRows = %+v, want Total=11 Skipped=1", lc)
	}
}
