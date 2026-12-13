package ibm

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestMalformedRowDeduplicatedAcrossPagesAndTerms(t *testing.T) {
	badHit := map[string]any{
		"_id": "bad-1",
		"_source": map[string]any{
			"field_text_01": "999999",
			"title":         12345, // wrong type -> decode error, ID still extracted
		},
	}

	var p0 []map[string]any
	p0 = append(p0, badHit)
	for i := 1; i <= 9; i++ {
		p0 = append(p0, numbered(t, 1000+i, fmt.Sprintf("IBM Role %d", i)))
	}
	// Page 1 (from=10) repeats badHit + 1 new valid row -> total 11.
	p1 := []map[string]any{badHit, numbered(t, 1010, "IBM Role 10")}
	// Term "b" repeats badHit + 1 existing valid row.
	pb := []map[string]any{badHit, numbered(t, 1001, "IBM Role 1")}

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		var req request
		if err := json.Unmarshal(r.Body, &req); err != nil {
			t.Errorf("bad request: %v", err)
			return srctest.Reply{}, false
		}
		term := req.Query.Bool.Must[0]["simple_query_string"].(map[string]any)["query"].(string)
		switch {
		case term == "a" && req.From == 0:
			return srctest.Reply{Status: 200, Body: []byte(reply(11, "eq", p0))}, true
		case term == "a" && req.From == 10:
			return srctest.Reply{Status: 200, Body: []byte(reply(11, "eq", p1))}, true
		case term == "b" && req.From == 0:
			return srctest.Reply{Status: 200, Body: []byte(reply(2, "eq", pb))}, true
		}
		t.Errorf("unexpected request term=%q from=%d", term, req.From)
		return srctest.Reply{}, false
	})
	s := &source{d: d, now: func() time.Time { return fixedNow }}

	var skipped int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
		skipped += n
	})
	ctx, counted := srcutil.CountBadRows(ctx)
	got, err := s.List(ctx, ibmBoard("a", "b"))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 10 {
		t.Fatalf("got %d postings, want 10", len(got))
	}
	if skipped != 1 {
		t.Fatalf("sink skipped = %d, want 1 (malformed row deduplicated)", skipped)
	}
	if lc := counted(); lc.Total != 11 || lc.Skipped != 1 {
		t.Fatalf("CountBadRows = %+v, want Total=11 Skipped=1", lc)
	}
}
