package amazon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/rowstest"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestBadRows(t *testing.T) {
	base := fixtureJobs(t)[0]
	row := func(mut func(j map[string]any)) string {
		j := map[string]any{}
		for k, v := range base {
			j[k] = v
		}
		mut(j)
		raw, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	good := func(i int) string {
		return row(func(j map[string]any) {
			id := fmt.Sprint(30000000 + i)
			j["id_icims"], j["job_path"] = id, "/en/jobs/"+id+"/role"
		})
	}
	rowstest.CheckJSON(t, rowstest.Case{
		List: func(ctx context.Context, payload string) ([]posting.Posting, error) {
			s, _ := newSource(func(srctest.Request) (srctest.Reply, bool) {
				return srctest.Reply{Status: 200, Body: []byte(payload)}, true
			})
			return s.List(ctx, board("a"))
		},
		Payload: func(n int, bad map[int]string) string {
			rows := make([]string, n)
			for i := range rows {
				rows[i] = good(i)
				if raw, ok := bad[i]; ok {
					rows[i] = raw
				}
			}
			return fmt.Sprintf(`{"error":null,"hits":%d,"facets":{},"jobs":[%s]}`, n, strings.Join(rows, ","))
		},
		BadRows: map[string]string{
			"id not numeric": row(func(j map[string]any) { j["id_icims"] = "bad" + rowstest.Index }),
			"empty title": row(func(j map[string]any) {
				j["id_icims"], j["job_path"], j["title"] = "4000"+rowstest.Index, "/en/jobs/4000"+rowstest.Index+"/role", "  "
			}),
			"bad date": row(func(j map[string]any) {
				j["id_icims"], j["job_path"], j["posted_date"] = "5000"+rowstest.Index, "/en/jobs/5000"+rowstest.Index+"/role", "soon"
			}),
			"locations a string": row(func(j map[string]any) {
				j["id_icims"], j["job_path"], j["locations"] = "6000"+rowstest.Index, "/en/jobs/6000"+rowstest.Index+"/role", "Seattle"
			}),
		},
	})
}

func TestBadRowDeduplicationAcrossPagesAndTerms(t *testing.T) {
	base := fixtureJobs(t)[0]
	good := func(id int) string {
		j := map[string]any{}
		for k, v := range base {
			j[k] = v
		}
		sid := fmt.Sprint(id)
		j["id_icims"], j["job_path"] = sid, "/en/jobs/"+sid+"/role"
		raw, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const badCompact = `{"id_icims":"9999","locations":"Seattle"}`
	const badSpaced = `{ "id_icims" : "9999" , "locations" : "Seattle" }`

	t.Run("repeated malformed row across pages counted once", func(t *testing.T) {
		p1 := []string{good(1001), good(1002), good(1003), good(1004), badCompact}
		p2 := []string{badSpaced, good(2001), good(2002), good(2003), good(2004), good(2005)}
		const hits = 10 // 9 valid + 1 malformed

		s, _ := newSource(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			switch u.Query().Get("offset") {
			case "0":
				body := fmt.Sprintf(`{"error":null,"hits":%d,"facets":{},"jobs":[%s]}`, hits, strings.Join(p1, ","))
				return srctest.Reply{Status: 200, Body: []byte(body)}, true
			case "5":
				body := fmt.Sprintf(`{"error":null,"hits":%d,"facets":{},"jobs":[%s]}`, hits, strings.Join(p2, ","))
				return srctest.Reply{Status: 200, Body: []byte(body)}, true
			default:
				t.Errorf("unexpected offset %s", u.Query().Get("offset"))
				return srctest.Reply{}, false
			}
		})
		skipped := 0
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { skipped += n })
		got, err := s.List(ctx, board("a"))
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
		b := board("")
		b.Search = ""
		b.Searches = []string{"ml", "ai"}
		s, _ := newSource(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			term := u.Query().Get("base_query")
			rows := make([]string, 10)
			offset := 3000
			if term == "ai" {
				offset = 4000
			}
			for i := 0; i < 9; i++ {
				rows[i] = good(offset + i)
			}
			if term == "ml" {
				rows[9] = badCompact
			} else {
				rows[9] = badSpaced
			}
			body := fmt.Sprintf(`{"error":null,"hits":10,"facets":{},"jobs":[%s]}`, strings.Join(rows, ","))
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
