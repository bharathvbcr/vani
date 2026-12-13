package ibm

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

func TestBadRows(t *testing.T) {
	asJSON := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	base := fixtureHits(t)[2]
	bad := func(set map[string]any) string {
		set["field_text_01"] = "700" + rowstest.Index // a numeric string: json.Number reads it
		set["url"] = "https://careers.ibm.com/careers/JobDetail?jobId=700" + rowstest.Index
		return asJSON(clone(base, set))
	}
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			s, _ := newSource(constant(200, payload))
			return s.List(ctx, ibmBoard("x"))
		},
		Payload: func(n int, badRows map[int]string) string {
			hits := make([]string, n)
			for i := range hits {
				hits[i] = asJSON(numbered(t, 100+i, "Role"))
				if raw, ok := badRows[i]; ok {
					hits[i] = raw
				}
			}
			return fmt.Sprintf(`{"took":3,"timed_out":false,"hits":{"total":{"value":%d,"relation":"eq"},"hits":[%s]}}`, n, strings.Join(hits, ","))
		},
		BadRows: map[string]string{
			"bad effective date": bad(map[string]any{"title": "Role", "effectivedate": "soon"}),
			"empty title":        bad(map[string]any{"title": "  "}),
			"cities a string":    bad(map[string]any{"title": "Role", "field_keyword_21": "Austin"}),
		},
	})
}

func TestBadRowDeduplicationAcrossPagesAndTerms(t *testing.T) {
	asJSON := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const badCompact = `{"_source":{"field_text_01":"7009","title":"Role","field_keyword_21":"Austin"}}`
	const badSpaced = `{ "_source" : { "field_text_01" : "7009" , "title" : "Role" , "field_keyword_21" : "Austin" } }`

	t.Run("repeated malformed row across pages counted once", func(t *testing.T) {
		p1 := []string{
			asJSON(numbered(t, 101, "Role 1")),
			asJSON(numbered(t, 102, "Role 2")),
			asJSON(numbered(t, 103, "Role 3")),
			asJSON(numbered(t, 104, "Role 4")),
			badCompact,
		}
		p2 := []string{
			badSpaced,
			asJSON(numbered(t, 201, "Role 5")),
			asJSON(numbered(t, 202, "Role 6")),
			asJSON(numbered(t, 203, "Role 7")),
			asJSON(numbered(t, 204, "Role 8")),
			asJSON(numbered(t, 205, "Role 9")),
		}
		const total = 10

		s, _ := newSource(func(r srctest.Request) (srctest.Reply, bool) {
			var req struct {
				From int `json:"from"`
			}
			_ = json.Unmarshal(r.Body, &req)
			var hits []string
			switch req.From {
			case 0:
				hits = p1
			case 5:
				hits = p2
			default:
				t.Errorf("unexpected from=%d", req.From)
				return srctest.Reply{}, false
			}
			body := fmt.Sprintf(`{"took":3,"timed_out":false,"hits":{"total":{"value":%d,"relation":"eq"},"hits":[%s]}}`, total, strings.Join(hits, ","))
			return srctest.Reply{Status: 200, Body: []byte(body)}, true
		})
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		got, err := s.List(ctx, ibmBoard("x"))
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 9 {
			t.Fatalf("got %d postings, want 9", len(got))
		}
		if skipped != 1 {
			t.Errorf("skipped = %d, want 1", skipped)
		}
	})

	t.Run("repeated malformed row across overlapping search terms counted once", func(t *testing.T) {
		b := ibmBoard("")
		b.Search = ""
		b.Searches = []string{"ml", "ai"}
		s, _ := newSource(func(r srctest.Request) (srctest.Reply, bool) {
			isAI := strings.Contains(string(r.Body), `"ai"`)
			baseID := 100
			bad := badCompact
			if isAI {
				baseID = 200
				bad = badSpaced
			}
			hits := make([]string, 10)
			for i := 0; i < 9; i++ {
				hits[i] = asJSON(numbered(t, baseID+i, "Role"))
			}
			hits[9] = bad
			body := fmt.Sprintf(`{"took":3,"timed_out":false,"hits":{"total":{"value":10,"relation":"eq"},"hits":[%s]}}`, strings.Join(hits, ","))
			return srctest.Reply{Status: 200, Body: []byte(body)}, true
		})
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		got, err := s.List(ctx, b)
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
