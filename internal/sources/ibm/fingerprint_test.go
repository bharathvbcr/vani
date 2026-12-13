package ibm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestIBMDeduplicatesMalformedRowsAcrossShiftedPagesAndTerms(t *testing.T) {
	asJSON := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	malformed := `{"_source":{"field_text_01":"999","title":"Role","field_keyword_21":"not-an-array"}}`

	s, _ := newSource(func(r srctest.Request) (srctest.Reply, bool) {
		var body struct {
			From  int `json:"from"`
			Query struct {
				Bool struct {
					Must []struct {
						SimpleQueryString struct {
							Query string `json:"query"`
						} `json:"simple_query_string"`
					} `json:"must"`
				} `json:"bool"`
			} `json:"query"`
		}
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatalf("bad request body: %v", err)
		}
		term := ""
		if len(body.Query.Bool.Must) > 0 {
			term = body.Query.Bool.Must[0].SimpleQueryString.Query
		}
		switch term {
		case "t1":
			if body.From == 0 {
				hits := []string{malformed}
				for i := 0; i < 9; i++ {
					hits = append(hits, asJSON(numbered(t, 100+i, "Role")))
				}
				return srctest.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"took":1,"timed_out":false,"hits":{"total":{"value":12,"relation":"eq"},"hits":[%s]}}`, strings.Join(hits, ",")))}, true
			}
			// Page 2 shifts and repeats malformed + 2 new hits.
			hits := []string{malformed, asJSON(numbered(t, 109, "Role")), asJSON(numbered(t, 110, "Role"))}
			return srctest.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"took":1,"timed_out":false,"hits":{"total":{"value":12,"relation":"eq"},"hits":[%s]}}`, strings.Join(hits, ",")))}, true
		case "t2":
			hits := []string{malformed}
			for i := 6; i < 15; i++ {
				hits = append(hits, asJSON(numbered(t, 100+i, "Role")))
			}
			return srctest.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"took":1,"timed_out":false,"hits":{"total":{"value":10,"relation":"eq"},"hits":[%s]}}`, strings.Join(hits, ",")))}, true
		}
		return srctest.Reply{}, false
	})

	var sinkTotal int
	ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
		sinkTotal += skipped
	})
	b := sources.Board{ATS: posting.IBM, Token: TokenIBM, Company: "IBM", Search: "t1", Searches: []string{"t2"}}
	got, err := s.List(ctx, b)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 15 {
		t.Fatalf("got %d postings, want 15", len(got))
	}
	if sinkTotal != 1 {
		t.Fatalf("sinkTotal = %d, want 1", sinkTotal)
	}
}
