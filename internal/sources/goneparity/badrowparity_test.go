package goneparity

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/bamboohr"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
	"github.com/bharathvbcr/Vani/internal/sources/oraclehcm"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type badRowCase struct {
	name string
	ats  posting.ATS
	// build returns a board of n postings where each index in badRows answers
	// a 200 detail payload with a malformed row field (empty title, invalid URL,
	// invalid date, or missing description).
	build func(t *testing.T, n int, badRows map[int]bool) (sources.Source, sources.Board)
	// transportFail returns a board of n postings where row 5 answers rep
	// (HTTP 500/410, malformed JSON, oversized body).
	transportFail func(t *testing.T, n int, rep srctest.Reply) (sources.Source, sources.Board)
}

func badRowCases() []badRowCase {
	wd := workdayFake()
	ef := eightfoldFake()
	sr := smartrecruitersFake()
	oc := oracleFake()
	dc := diceFake()
	ap := appleFake()
	av := avatureFake()
	rp := ripplingFake()
	tb := talentbrewFake()
	sf := successfactorsFake()
	ic := icimsFake()
	jh := jazzhrFake()

	fromFake := func(f fake, badReply func(i int) srctest.Reply) func(t *testing.T, n int, badRows map[int]bool) (sources.Source, sources.Board) {
		return func(t *testing.T, n int, badRows map[int]bool) (sources.Source, sources.Board) {
			m := make(map[int]srctest.Reply, len(badRows))
			for i := range badRows {
				m[i] = badReply(i)
			}
			s, b, _ := f.build(t, n, m)
			return s, b
		}
	}
	transportFromFake := func(f fake) func(t *testing.T, n int, rep srctest.Reply) (sources.Source, sources.Board) {
		return func(t *testing.T, n int, rep srctest.Reply) (sources.Source, sources.Board) {
			s, b, _ := f.build(t, n, map[int]srctest.Reply{5: rep})
			return s, b
		}
	}

	bamboohrBuild := func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board) {
		const tok = "acme"
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			if u.Path == "/careers/list" {
				var rows []string
				for i := 0; i < n; i++ {
					rows = append(rows, fmt.Sprintf(`{"id":"%d","jobOpeningName":"Role %d","locationType":"0"}`, i+1, i+1))
				}
				return ok(fmt.Sprintf(`{"meta":{"totalCount":%d},"result":[%s]}`, n, strings.Join(rows, ","))), true
			}
			var id int
			if _, err := fmt.Sscanf(u.Path, "/careers/%d/detail", &id); err != nil || id < 1 || id > n {
				return srctest.Reply{}, false
			}
			if rep, hit := bad[id-1]; hit {
				return rep, true
			}
			return ok(fmt.Sprintf(`{"result":{"jobOpening":{"jobOpeningShareUrl":"https://%s.bamboohr.com/careers/%d","jobOpeningName":"Role %d","jobOpeningStatus":"Open","description":"<p>d</p>"}}}`, tok, id, id)), true
		})
		s := bamboohr.NewWith(d, bamboohr.Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Wait:   noWait,
		})
		return s, sources.Board{ATS: posting.BambooHR, Token: tok, Company: "Acme"}
	}

	// Oracle HCM falls back to the listing row's Title when the detail Title is
	// empty, so a bad-title row has an empty title in both list and detail.
	oracleBadRow := func(t *testing.T, n int, badRows map[int]bool) (sources.Source, sources.Board) {
		const host = "jpmc.fa.oraclecloud.com"
		idOf := func(i int) string { return fmt.Sprint(210000000 + i) }
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			finder := u.Query().Get("finder")
			switch {
			case strings.HasSuffix(u.Path, "/recruitingCEJobRequisitions"):
				var offset int
				fmt.Sscan(finder[strings.Index(finder, "offset=")+len("offset="):], &offset)
				var rows []string
				for i := offset; i < n && i < offset+200; i++ {
					title := fmt.Sprintf("T%d", i)
					if badRows[i] {
						title = ""
					}
					rows = append(rows, fmt.Sprintf(`{"Id":"%s","Title":%q,"PrimaryLocation":"L"}`, idOf(i), title))
				}
				return ok(fmt.Sprintf(`{"items":[{"TotalJobsCount":%d,"requisitionList":[%s]}]}`, n, strings.Join(rows, ","))), true
			case strings.HasSuffix(u.Path, "/recruitingCEJobRequisitionDetails"):
				id := strings.Split(finder, `"`)[1]
				var i int
				fmt.Sscan(id, &i)
				i -= 210000000
				title := fmt.Sprintf("T%d", i)
				if badRows[i] {
					title = " "
				}
				return ok(fmt.Sprintf(`{"items":[{"Id":"%s","Title":%q,"ExternalDescriptionStr":"<p>d</p>"}]}`, id, title)), true
			}
			return srctest.Reply{}, false
		})
		s, err := oraclehcm.NewWith(d, oraclehcm.Options{Stored: func(sources.Board) []posting.Posting { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.OracleHCM, Token: "jpmc/CX_1001", Company: "JPMorgan Chase", Host: host}
	}

	// Dice's get_job_details answers JSON-RPC over SSE; a malformed detail row
	// is a valid isError:false response omitting description.
	diceBadRow := func(t *testing.T, n int, badRows map[int]bool) (sources.Source, sources.Board) {
		var initMsg map[string]any
		for _, line := range strings.Split(string(read(t, "../dice/testdata/initialize.sse")), "\n") {
			if data, hit := strings.CutPrefix(line, "data: "); hit {
				if err := json.Unmarshal([]byte(data), &initMsg); err != nil {
					t.Fatal(err)
				}
				break
			}
		}
		guidOf := func(i int) string { return fmt.Sprintf("%08x-0000-4000-8000-%012x", 0x1000+i, i) }
		sse := func(id json.RawMessage, result any) srctest.Reply {
			raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
			return srctest.Reply{Status: 200, Body: []byte("event: message\ndata: " + string(raw) + "\n\n"),
				Header: http.Header{"Content-Type": {"text/event-stream"}}}
		}
		tool := func(id json.RawMessage, sc any) srctest.Reply {
			return sse(id, map[string]any{"content": []any{map[string]any{"type": "text", "text": "(same as structuredContent)"}}, "structuredContent": sc, "isError": false})
		}
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if r.Method != http.MethodPost || r.URL != dice.Endpoint {
				return srctest.Reply{}, false
			}
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params struct {
					Name      string         `json:"name"`
					Arguments map[string]any `json:"arguments"`
				} `json:"params"`
			}
			if json.Unmarshal(r.Body, &msg) != nil {
				return srctest.Reply{}, false
			}
			switch msg.Method {
			case "initialize":
				return sse(msg.ID, initMsg["result"]), true
			case "notifications/initialized":
				return srctest.Reply{Status: http.StatusAccepted}, true
			case "tools/call":
			default:
				return srctest.Reply{}, false
			}
			switch msg.Params.Name {
			case "search_jobs":
				rows := []any{}
				for i := 0; i < n; i++ {
					g := guidOf(i)
					rows = append(rows, map[string]any{
						"guid": g, "title": fmt.Sprintf("R%d", i), "companyName": "Example Corp",
						"postedDate": "2026-11-20T10:00:00Z", "modifiedDate": "2026-11-23T10:00:00Z",
						"jobLocation": map[string]any{"displayName": "Austin, Texas, USA"}, "detailsPageUrl": "https://www.dice.com/job-detail/" + g,
					})
				}
				return tool(msg.ID, map[string]any{"data": rows, "metadata": map[string]any{"page": 1, "pageSize": 100, "total": n, "totalPages": 1}}), true
			case "get_job_details":
				g, _ := msg.Params.Arguments["job_id"].(string)
				var i int64
				if len(g) != 36 {
					return srctest.Reply{}, false
				}
				if _, err := fmt.Sscanf(g[24:], "%x", &i); err != nil || guidOf(int(i)) != g || int(i) >= n {
					return srctest.Reply{}, false
				}
				if badRows[int(i)] {
					return tool(msg.ID, map[string]any{"skills": []any{map[string]any{"name": "Go"}}}), true
				}
				return tool(msg.ID, map[string]any{"description": "<p>d</p>", "skills": []any{map[string]any{"name": "Go"}}}), true
			}
			return srctest.Reply{}, false
		})
		s, err := dice.NewWith(d, dice.Options{Stored: func(sources.Board) []posting.Posting { return nil }, Wait: noWait})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.Dice, Token: dice.Token, Company: "Dice", Search: "machine learning engineer"}
	}

	return []badRowCase{
		{
			name: "workday", ats: posting.Workday,
			build: fromFake(wd, func(i int) srctest.Reply {
				return ok(fmt.Sprintf(`{"jobPostingInfo":{"jobReqId":"JR%d","title":"T%d","externalUrl":"javascript:alert(1)","location":"Loc","jobDescription":"<p>d</p>"}}`, i, i))
			}),
			transportFail: transportFromFake(wd),
		},
		{
			name: "eightfold", ats: posting.Eightfold,
			build: fromFake(ef, func(i int) srctest.Reply {
				id := fmt.Sprint(7000000000 + i)
				return ok(fmt.Sprintf(`{"status":200,"error":{},"data":{"id":%s,"name":"","publicUrl":"https://apply.careers.microsoft.com/careers/job/%s"}}`, id, id))
			}),
			transportFail: transportFromFake(ef),
		},
		{
			name: "oraclehcm", ats: posting.OracleHCM,
			build:         oracleBadRow,
			transportFail: transportFromFake(oc),
		},
		{
			name: "smartrecruiters", ats: posting.SmartRecruiters,
			build: fromFake(sr, func(i int) srctest.Reply {
				id := fmt.Sprint(744000000000 + i)
				return ok(fmt.Sprintf(`{"id":"%s","name":"R%s","releasedDate":"2026-10-01T10:00:00.000Z","postingUrl":"javascript:alert(1)","company":{"identifier":"ServiceNow","name":"ServiceNow"}}`, id, id))
			}),
			transportFail: transportFromFake(sr),
		},
		{
			name: "dice", ats: posting.Dice,
			build:         diceBadRow,
			transportFail: transportFromFake(dc),
		},
		{
			name: "bamboohr", ats: posting.BambooHR,
			build: func(t *testing.T, n int, badRows map[int]bool) (sources.Source, sources.Board) {
				m := make(map[int]srctest.Reply, len(badRows))
				for i := range badRows {
					m[i] = ok(`{"result":{"jobOpening":{"jobOpeningShareUrl":"javascript:alert(1)","jobOpeningName":"Role","jobOpeningStatus":"Open","description":"<p>d</p>"}}}`)
				}
				return bamboohrBuild(t, n, m)
			},
			transportFail: func(t *testing.T, n int, rep srctest.Reply) (sources.Source, sources.Board) {
				return bamboohrBuild(t, n, map[int]srctest.Reply{5: rep})
			},
		},
		// Adapters whose transport cases are covered by the 404/failure table above.
		{
			name: "apple", ats: posting.Apple,
			build: fromFake(ap, func(i int) srctest.Reply {
				id := fmt.Sprint(400000000 + i)
				doc, _ := json.Marshal(map[string]any{"loaderData": map[string]any{"root": map[string]any{"locale": "en-us"}, "jobDetails": map[string]any{"jobsData": map[string]any{
					"positionId": id, "jobNumber": id + "-0001", "postingTitle": "", "postDateInGMT": "2026-10-01T00:00:00Z",
				}}}})
				lit, _ := json.Marshal(string(doc))
				return ok(`<html><head><script>window.__staticRouterHydrationData = JSON.parse(` + string(lit) + `);</script></head><body>x</body></html>`)
			}),
		},
		{
			name: "avature", ats: posting.Avature,
			// A bad row is a detail page whose canonical link names another
			// posting (testdata's 13045 is never a listed id here). A page with no
			// main column is a layout change, not a bad row: see
			// TestBadRowLayoutChangeStillFailsTheBoard.
			build: func(t *testing.T, n int, badRows map[int]bool) (sources.Source, sources.Board) {
				detail := read(t, "../avature/testdata/detail.html")
				m := make(map[int]srctest.Reply, len(badRows))
				for i := range badRows {
					m[i] = srctest.Reply{Status: 200, Body: detail}
				}
				s, b, _ := av.build(t, n, m)
				return s, b
			},
		},
		{
			name: "rippling", ats: posting.Rippling,
			build: fromFake(rp, func(i int) srctest.Reply {
				return ok(fmt.Sprintf(`{"uuid":"j%d","name":"R%d","url":"https://jobs.example/j%d","createdOn":"not-a-date","companyName":"Acme","description":{"role":"<p>d</p>"}}`, i, i, i))
			}),
		},
		{
			name: "talentbrew", ats: posting.TalentBrew,
			build: fromFake(tb, func(i int) srctest.Reply {
				loc := fmt.Sprintf("https://jobs.intuit.com/job/mountain-view/role-%d/27595/%d", i, 102000000000+i)
				return ok(fmt.Sprintf(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"","datePosted":"not-a-date","description":"<p>d</p>","url":%q}</script></head></html>`, loc))
			}),
		},
		{
			name: "successfactors", ats: posting.SuccessFactors,
			build: fromFake(sf, func(i int) srctest.Reply {
				return ok(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"","datePosted":"not-a-date","description":"<p>d</p>"}</script></head></html>`)
			}),
			transportFail: transportFromFake(sf),
		},
		{
			name: "icims", ats: posting.ICIMS,
			build: fromFake(ic, func(i int) srctest.Reply {
				return ok(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"","description":"<p>d</p>","datePosted":"2026-12-01","hiringOrganization":{"name":"Acme"}}</script></head></html>`)
			}),
			transportFail: transportFromFake(ic),
		},
		{
			name: "jazzhr", ats: posting.JazzHR,
			// JazzHR falls back to the listing title when jp.Title is empty, so
			// use an invalid datePosted to trigger a per-row validation error.
			build: fromFake(jh, func(i int) srctest.Reply {
				return ok(fmt.Sprintf(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"R%d","description":"<p>d</p>","datePosted":"not-a-date","hiringOrganization":{"name":"Acme"}}</script></head></html>`, i))
			}),
			transportFail: transportFromFake(jh),
		},
	}
}

// TestBadRowSkipAndCountParity puts every detail adapter that marks a
// malformed detail row with srcutil.MarkBadRow side by side (ported from
// PR #385's TestBadRowParity onto the base's MarkBadRow; the base marks rows in
// every DetailStep adapter, so the board-seam set failsBoardOnBadRow is a
// separate question and is not read here). With a BadRowSink, each adapter
// skips and counts up to srcutil.MaxGone malformed rows, fails over the bound,
// fails when every fetched row is bad, fails closed without a sink, and never
// treats an HTTP, JSON or oversized-body failure as a bad row.
func TestBadRowSkipAndCountParity(t *testing.T) {
	for _, tc := range badRowCases() {
		t.Run(tc.name, func(t *testing.T) {
			// Migrated adapter: verify skip-and-count within MaxGone, failure
			// over MaxGone, failure when all bad, fail-closed without sink, and
			// non-BadRow transport/JSON failures.
			const n = 20
			bound := srcutil.MaxGone(n) // 2

			for _, k := range []int{1, bound} {
				t.Run(fmt.Sprintf("with_sink/k=%d", k), func(t *testing.T) {
					badRows := make(map[int]bool, k)
					for i := 0; i < k; i++ {
						badRows[i] = true
					}
					var calls, skipped int
					ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, c int, _ string) {
						calls++
						skipped += c
					})
					s, b := tc.build(t, n, badRows)
					ps, err := s.List(ctx, b)
					if err != nil {
						t.Fatalf("%s: want %d bad row(s) skipped with BadRowSink, got err: %v", tc.name, k, err)
					}
					if len(ps) != n-k {
						t.Fatalf("got %d postings, want %d", len(ps), n-k)
					}
					if calls != 1 || skipped != k {
						t.Fatalf("BadRowSink saw calls=%d skipped=%d, want 1 and %d", calls, skipped, k)
					}
				})
			}

			t.Run("with_sink/over_bound", func(t *testing.T) {
				badRows := make(map[int]bool, bound+1)
				for i := 0; i < bound+1; i++ {
					badRows[i] = true
				}
				var calls int
				ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls++ })
				s, b := tc.build(t, n, badRows)
				if ps, err := s.List(ctx, b); err == nil {
					t.Fatalf("got %d postings with %d bad rows of %d (over MaxGone=%d), want failure", len(ps), bound+1, n, bound)
				}
				if calls != 0 {
					t.Errorf("failed board reported %d calls to BadRowSink", calls)
				}
			})

			t.Run("with_sink/all_bad", func(t *testing.T) {
				var calls int
				ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls++ })
				s, b := tc.build(t, 1, map[int]bool{0: true})
				if ps, err := s.List(ctx, b); err == nil {
					t.Fatalf("got %d postings when all fetched rows are bad, want failure", len(ps))
				}
				if calls != 0 {
					t.Errorf("failed board reported %d calls to BadRowSink", calls)
				}
			})

			t.Run("without_sink/fails_closed", func(t *testing.T) {
				s, b := tc.build(t, n, map[int]bool{3: true})
				if ps, err := s.List(context.Background(), b); err == nil {
					t.Fatalf("got %d postings without a BadRowSink, want fail-closed error", len(ps))
				}
			})

			if tc.transportFail != nil {
				for kind, rep := range map[string]srctest.Reply{
					"500":       {Status: 500, Body: []byte("{}")},
					"410":       {Status: 410, Body: []byte("{}")},
					"malformed": ok("{not json <html>"),
					"oversized": ok(strings.Repeat("x", srcutil.MaxBody+1)),
				} {
					t.Run("with_sink/transport_"+kind, func(t *testing.T) {
						if (tc.name == "bamboohr" || tc.name == "icims" || tc.name == "jazzhr") && kind == "410" {
							return // Treats HTTP 410 as detail gone (isGoneStatus).
						}
						var calls int
						ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls++ })
						s, b := tc.transportFail(t, n, rep)
						if ps, err := s.List(ctx, b); err == nil {
							t.Fatalf("%s/%s: got %d postings with BadRowSink, want board failure (never wrap transport/decode errors as BadRow)", tc.name, kind, len(ps))
						}
						if calls != 0 {
							t.Errorf("%s/%s: reported %d calls to BadRowSink", tc.name, kind, calls)
						}
					})
				}
			}
		})
	}
}

// TestBadRowLayoutChangeStillFailsTheBoard: a detail page with no main column
// means the careers site's layout moved, so it fails the board even with a
// BadRowSink installed and is never skipped and counted as one bad row.
func TestBadRowLayoutChangeStillFailsTheBoard(t *testing.T) {
	var calls int
	ctx := srcutil.WithBadRowSink(context.Background(), func(sources.Board, int, string) { calls++ })
	s, b, _ := avatureFake().build(t, 20, map[int]srctest.Reply{3: ok(`<html><body><div class="article__content"></div></body></html>`)})
	if ps, err := s.List(ctx, b); err == nil {
		t.Fatalf("got %d postings from a board whose detail page lost its main column, want a board failure", len(ps))
	}
	if calls != 0 {
		t.Errorf("failed board reported %d calls to BadRowSink", calls)
	}
}
