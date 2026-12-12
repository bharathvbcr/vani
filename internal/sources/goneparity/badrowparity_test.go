package goneparity

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/apple"
	"github.com/bharathvbcr/Vani/internal/sources/ashby"
	"github.com/bharathvbcr/Vani/internal/sources/avature"
	"github.com/bharathvbcr/Vani/internal/sources/bamboohr"
	"github.com/bharathvbcr/Vani/internal/sources/eightfold"
	"github.com/bharathvbcr/Vani/internal/sources/jobvite"
	"github.com/bharathvbcr/Vani/internal/sources/meta"
	"github.com/bharathvbcr/Vani/internal/sources/oraclehcm"
	"github.com/bharathvbcr/Vani/internal/sources/rippling"
	"github.com/bharathvbcr/Vani/internal/sources/smartrecruiters"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
	"github.com/bharathvbcr/Vani/internal/sources/talentbrew"
	"github.com/bharathvbcr/Vani/internal/sources/workable"
	"github.com/bharathvbcr/Vani/internal/sources/workday"
)

type badReport struct {
	mu    sync.Mutex
	calls []badCall
}

type badCall struct {
	listed int
	bad    int
}

func (r *badReport) add(listed, bad int) {
	r.mu.Lock()
	r.calls = append(r.calls, badCall{listed: listed, bad: bad})
	r.mu.Unlock()
}

func (r *badReport) last() (badCall, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) == 0 {
		return badCall{}, false
	}
	return r.calls[len(r.calls)-1], true
}

// badFake builds one bounded-detail adapter's board of n postings, replacing
// each detail response in override[i], and returns a malformed detail reply
// specific to that adapter's parser.
type badFake struct {
	name      string
	malformed srctest.Reply
	build     func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport)
}

func allBoundedDetailFakes() []badFake {
	return []badFake{
		appleBadFake(),
		ashbyBadFake(),
		avatureBadFake(),
		bamboohrBadFake(),
		eightfoldBadFake(),
		jobviteBadFake(),
		metaBadFake(),
		oracleBadFake(),
		ripplingBadFake(),
		smartrecruitersBadFake(),
		talentbrewBadFake(),
		workableBadFake(),
		workdayBadFake(),
	}
}

func TestBoundedDetailBadRowContract(t *testing.T) {
	const n = 10
	limit := srcutil.MaxGone(n)
	if limit < 1 {
		t.Fatalf("expected MaxGone(%d) >= 1, got %d", n, limit)
	}

	for _, f := range allBoundedDetailFakes() {
		t.Run(f.name, func(t *testing.T) {
			t.Run("single_malformed_isolated_with_sink", func(t *testing.T) {
				src, b, rep := f.build(t, n, map[int]srctest.Reply{0: f.malformed})
				var (
					mu        sync.Mutex
					sinkCalls int
					sinkSkip  int
				)
				ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
					mu.Lock()
					sinkCalls++
					sinkSkip = skipped
					mu.Unlock()
				})
				posts, err := src.List(ctx, b)
				if err != nil {
					t.Fatalf("List failed on single malformed row with sink: %v", err)
				}
				if len(posts) != n-1 {
					t.Fatalf("len(posts) = %d, want %d", len(posts), n-1)
				}
				call, ok := rep.last()
				if !ok || call.bad != 1 {
					t.Fatalf("report = %+v (ok=%v), want Bad=1", call, ok)
				}
				mu.Lock()
				calls, skipped := sinkCalls, sinkSkip
				mu.Unlock()
				if calls != 1 || skipped != 1 {
					t.Fatalf("sink calls=%d skipped=%d, want 1/1", calls, skipped)
				}
			})

			t.Run("threshold_exceeded_fails_board", func(t *testing.T) {
				bad := map[int]srctest.Reply{}
				for i := 0; i <= limit; i++ {
					bad[i] = f.malformed
				}
				src, b, _ := f.build(t, n, bad)
				var (
					mu        sync.Mutex
					sinkCalls int
				)
				ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, _ int, _ string) {
					mu.Lock()
					sinkCalls++
					mu.Unlock()
				})
				if _, err := src.List(ctx, b); err == nil {
					t.Fatalf("List succeeded with %d malformed rows (limit %d)", limit+1, limit)
				}
				mu.Lock()
				calls := sinkCalls
				mu.Unlock()
				if calls != 0 {
					t.Fatalf("sink was invoked %d times when threshold failed board", calls)
				}
			})

			t.Run("transport_500_propagates_not_bad_row", func(t *testing.T) {
				src, b, rep := f.build(t, n, map[int]srctest.Reply{0: {Status: http.StatusInternalServerError, Body: []byte("boom")}})
				var (
					mu        sync.Mutex
					sinkCalls int
				)
				ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, _ int, _ string) {
					mu.Lock()
					sinkCalls++
					mu.Unlock()
				})
				if _, err := src.List(ctx, b); err == nil {
					t.Fatal("List succeeded despite HTTP 500 detail response")
				}
				if call, ok := rep.last(); ok && call.bad != 0 {
					t.Fatalf("report.bad = %d on HTTP 500, want 0", call.bad)
				}
				mu.Lock()
				calls := sinkCalls
				mu.Unlock()
				if calls != 0 {
					t.Fatalf("sink was invoked %d times on HTTP 500", calls)
				}
			})

			t.Run("without_sink_single_malformed_fails_fast", func(t *testing.T) {
				src, b, _ := f.build(t, n, map[int]srctest.Reply{0: f.malformed})
				if _, err := src.List(context.Background(), b); err == nil {
					t.Fatal("List succeeded on malformed row without BadRowSink")
				}
			})
		})
	}
}

func appleBadFake() badFake {
	return badFake{
		name:      "apple",
		malformed: ok(`<html><body>no hydration data</body></html>`),
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
			var jd map[string]any
			if err := json.Unmarshal(read(t, "../apple/testdata/jobsdata.json"), &jd); err != nil {
				t.Fatal(err)
			}
			page := func(jd map[string]any) string {
				doc, _ := json.Marshal(map[string]any{"loaderData": map[string]any{"root": map[string]any{"locale": "en-us"}, "jobDetails": map[string]any{"jobsData": jd}}})
				lit, _ := json.Marshal(string(doc))
				return `<html><head><script>window.__staticRouterHydrationData = JSON.parse(` + string(lit) + `);</script></head><body>x</body></html>`
			}
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				if u.Path == "/en-us/search" {
					var b strings.Builder
					fmt.Fprintf(&b, `<html><body><p id="search-result-count">%d Result(s)</p><ul>`, n)
					p := 1
					fmt.Sscan(u.Query().Get("page"), &p)
					for i := (p - 1) * 20; i < n && i < p*20; i++ {
						fmt.Fprintf(&b, `<li><a href="/en-us/details/%d-0001/role-%d">T</a></li>`, 400000000+i, i)
					}
					return ok(b.String() + `</ul></body></html>`), true
				}
				parts := strings.Split(u.Path, "/")
				i := 0
				fmt.Sscan(strings.TrimPrefix(parts[len(parts)-1], "role-"), &i)
				if rp, hit := override[i]; hit {
					return rp, true
				}
				id := fmt.Sprint(400000000 + i)
				c := map[string]any{}
				for k, v := range jd {
					c[k] = v
				}
				c["positionId"], c["jobNumber"], c["postingTitle"] = id, id+"-0001", "Role "+id
				return ok(page(c)), true
			})
			s := apple.NewWith(d, apple.Options{Report: func(_ sources.Board, st apple.Stats) { rep.add(st.Listed, st.Bad) }})
			return s, sources.Board{ATS: posting.Apple, Token: "apple", Company: "Apple", Searches: []string{"t"}}, rep
		},
	}
}

func ashbyBadFake() badFake {
	malformed := ok(`{"data":{"jobPosting":{"id":"","title":"","descriptionHtml":"<p>d</p>"}}}`)
	return badFake{
		name:      "ashby",
		malformed: malformed,
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				if r.Method == http.MethodGet {
					return srctest.Reply{Status: http.StatusNotFound}, true
				}
				switch u.Query().Get("op") {
				case "ApiJobBoardWithTeams":
					var rows []map[string]any
					for i := 0; i < n; i++ {
						title := fmt.Sprintf("Role %d", i)
						if rp, hit := override[i]; hit && rp.Status == 200 {
							title = ""
						}
						rows = append(rows, map[string]any{
							"id":            fmt.Sprintf("j%d", i),
							"title":         title,
							"locationName":  "San Francisco, CA",
							"workplaceType": "Hybrid",
							"teamId":        "t1",
						})
					}
					raw, _ := json.Marshal(map[string]any{
						"data": map[string]any{
							"jobBoard": map[string]any{
								"teams":       []map[string]any{{"id": "t1", "name": "Eng"}},
								"jobPostings": rows,
							},
						},
					})
					return srctest.Reply{Status: 200, Body: raw}, true
				case "ApiJobPosting":
					var req struct {
						Variables struct {
							JobPostingID string `json:"jobPostingId"`
						} `json:"variables"`
					}
					if json.Unmarshal(r.Body, &req) != nil {
						return srctest.Reply{}, false
					}
					var i int
					if _, err := fmt.Sscanf(req.Variables.JobPostingID, "j%d", &i); err != nil {
						return srctest.Reply{}, false
					}
					if rp, hit := override[i]; hit {
						return rp, true
					}
					raw, _ := json.Marshal(map[string]any{
						"data": map[string]any{
							"jobPosting": map[string]any{
								"id":              req.Variables.JobPostingID,
								"title":           fmt.Sprintf("Role %d", i),
								"departmentName":  "Eng",
								"locationName":    "San Francisco, CA",
								"workplaceType":   "Hybrid",
								"descriptionHtml": "<p>Build systems.</p>",
								"isListed":        true,
							},
						},
					})
					return srctest.Reply{Status: 200, Body: raw}, true
				}
				return srctest.Reply{}, false
			})
			s, err := ashby.NewWithForms(d, ashby.FormOptions{
				Known:        func(posting.Key) (posting.Posting, bool) { return posting.Posting{}, false },
				Stored:       func(sources.Board) []posting.Posting { return nil },
				DetailReport: func(_ sources.Board, st srcutil.DetailStats) { rep.add(st.Listed, st.Bad) },
			})
			if err != nil {
				t.Fatal(err)
			}
			return s, sources.Board{ATS: posting.Ashby, Token: "acme", Company: "Acme"}, rep
		},
	}
}

func avatureBadFake() badFake {
	return badFake{
		name:      "avature",
		malformed: ok(`<html><body><p>no job detail markup</p></body></html>`),
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
			const host = "careers.twosigma.com"
			detail := string(read(t, "../avature/testdata/detail.html"))
			empty := read(t, "../avature/testdata/list-empty.html")
			idOf := func(i int) string { return fmt.Sprint(14000 + i) }
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				switch {
				case u.Path == "/robots.txt":
					return ok("User-agent: *\nAllow: /\n"), true
				case u.Path == "/careers/OpenRoles/":
					off := 0
					fmt.Sscan(u.Query().Get("jobOffset"), &off)
					if off >= n {
						return srctest.Reply{Status: 200, Body: empty}, true
					}
					var b strings.Builder
					b.WriteString(`<div class="results__panel">`)
					for i := off; i < n && i < off+10; i++ {
						link := "https://" + host + "/careers/JobDetail/Role-" + idOf(i) + "/" + idOf(i)
						fmt.Fprintf(&b, `<article class="article article--result"><h3><a class="link" href="%s">Role %d</a></h3><span class="paragraph_inner-span">United States - NY New York</span></article>`, link, i)
					}
					return ok(b.String() + `</div>`), true
				}
				parts := strings.Split(u.Path, "/")
				i := 0
				fmt.Sscan(parts[len(parts)-1], &i)
				i -= 14000
				if rp, hit := override[i]; hit {
					return rp, true
				}
				return ok(strings.Replace(detail, "/13045\"", "/"+idOf(i)+"\"", 1)), true
			})
			s := avature.NewWith(d, avature.Options{Report: func(_ sources.Board, st avature.Stats) { rep.add(st.Listed, st.Bad) }, Wait: noWait})
			return s, sources.Board{ATS: posting.Avature, Token: "twosigma", Company: "Two Sigma", Host: host, URL: "https://" + host + "/careers/OpenRoles"}, rep
		},
	}
}

func bamboohrBadFake() badFake {
	return badFake{
		name:      "bamboohr",
		malformed: ok(`{"result":{"jobOpening":{"jobOpeningShareUrl":"javascript:alert(1)","jobOpeningName":"Role 0","description":"<p>d</p>"}}}`),
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				if u.Path == "/careers/list" {
					var rows []string
					for i := 0; i < n; i++ {
						rows = append(rows, fmt.Sprintf(`{"id":"%d","jobOpeningName":"Role %d","location":{"city":"Lehi","state":"Utah"}}`, i, i))
					}
					return ok(fmt.Sprintf(`{"meta":{"totalCount":%d},"result":[%s]}`, n, strings.Join(rows, ","))), true
				}
				if strings.HasPrefix(u.Path, "/careers/") && strings.HasSuffix(u.Path, "/detail") {
					mid := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/careers/"), "/detail")
					var i int
					fmt.Sscan(mid, &i)
					if rp, hit := override[i]; hit {
						return rp, true
					}
					return ok(fmt.Sprintf(`{"result":{"jobOpening":{"jobOpeningShareUrl":"https://acme.bamboohr.com/careers/%d","jobOpeningName":"Role %d","jobOpeningStatus":"Open","description":"<p>Build Go services.</p>","datePosted":"2026-12-01","location":{"city":"Lehi","state":"Utah","addressCountry":"United States"}}}}`, i, i)), true
				}
				return srctest.Reply{}, false
			})
			s := bamboohr.NewWith(d, bamboohr.Options{
				Stored: func(sources.Board) []posting.Posting { return nil },
				Report: func(_ sources.Board, st srcutil.DetailStats) { rep.add(st.Listed, st.Bad) },
				Wait:   noWait,
			})
			return s, sources.Board{ATS: posting.BambooHR, Token: "acme", Company: "Acme"}, rep
		},
	}
}

func eightfoldBadFake() badFake {
	return badFake{
		name:      "eightfold",
		malformed: ok(`{"status":200,"error":{},"data":{"id":7000000000,"name":"","publicUrl":"javascript:alert(1)"}}`),
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
			var detail map[string]any
			dec := json.NewDecoder(strings.NewReader(string(read(t, "../eightfold/testdata/detail.json"))))
			dec.UseNumber()
			var whole map[string]any
			if err := dec.Decode(&whole); err != nil {
				t.Fatal(err)
			}
			detail = whole["data"].(map[string]any)
			const host = "apply.careers.microsoft.com"
			idOf := func(i int) string { return fmt.Sprint(7000000000 + i) }
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				q := u.Query()
				var data any
				switch u.Path {
				case "/robots.txt":
					return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nDisallow: /\nAllow: /api/pcsx\n")}, true
				case "/api/pcsx/search":
					start := 0
					fmt.Sscan(q.Get("start"), &start)
					var page []map[string]any
					for i := start; i < n && i < start+10; i++ {
						page = append(page, map[string]any{"id": json.Number(idOf(i)), "name": "R"})
					}
					data = map[string]any{"count": n, "positions": page}
				case "/api/pcsx/position_details":
					id := q.Get("position_id")
					var i int
					fmt.Sscan(id, &i)
					i -= 7000000000
					if rp, hit := override[i]; hit {
						return rp, true
					}
					dd := map[string]any{}
					for k, v := range detail {
						dd[k] = v
					}
					dd["id"], dd["publicUrl"] = json.Number(id), "https://"+host+"/careers/job/"+id
					data = dd
				default:
					return srctest.Reply{}, false
				}
				raw, _ := json.Marshal(map[string]any{"status": 200, "error": map[string]any{}, "data": data})
				return srctest.Reply{Status: 200, Body: raw}, true
			})
			s := eightfold.NewWith(d, eightfold.Options{Report: func(_ sources.Board, st eightfold.Stats) { rep.add(st.Listed, st.Bad) }, Wait: noWait})
			return s, sources.Board{ATS: posting.Eightfold, Token: "microsoft.com", Company: "Microsoft", Host: host, Searches: []string{"t"}}, rep
		},
	}
}

func jobviteBadFake() badFake {
	return badFake{
		name:      "jobvite",
		malformed: ok(`<html><body><p>no description block</p></body></html>`),
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				switch {
				case u.Path == "/robots.txt":
					return ok("User-agent: *\nAllow: /\n"), true
				case u.Path == "/acme/jobs":
					var b strings.Builder
					b.WriteString(`<html><body><table>`)
					for i := 0; i < n; i++ {
						fmt.Fprintf(&b, `<tr><td class="jv-job-list-name"><a href="/acme/job/o%d">Role %d</a></td><td class="jv-job-list-location">San Jose, CA</td></tr>`, i, i)
					}
					b.WriteString(`</table></body></html>`)
					return ok(b.String()), true
				case strings.HasPrefix(u.Path, "/acme/job/o"):
					var i int
					fmt.Sscan(strings.TrimPrefix(u.Path, "/acme/job/o"), &i)
					if rp, hit := override[i]; hit {
						return rp, true
					}
					return ok(fmt.Sprintf(`<html><body><h2 class="jv-header">Role %d</h2><div class="jv-job-detail-description"><p>Build services.</p></div><div class="jv-job-detail-bottom-actions"></div></body></html>`, i)), true
				}
				return srctest.Reply{}, false
			})
			s, err := jobvite.NewWith(d, jobvite.Options{
				Stored: func(sources.Board) []posting.Posting { return nil },
				Report: func(_ sources.Board, st jobvite.Stats) { rep.add(st.Listed, st.Bad) },
				Wait:   noWait,
			})
			if err != nil {
				t.Fatal(err)
			}
			return s, sources.Board{ATS: posting.Jobvite, Token: "acme", Company: "Acme"}, rep
		},
	}
}

func metaBadFake() badFake {
	return badFake{
		name:      "meta",
		malformed: ok(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"","datePosted":"not-a-date"}</script></head></html>`),
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
			const base = 1000000
			var site strings.Builder
			site.WriteString(`<?xml version="1.0" encoding="utf-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
			for i := 0; i < n; i++ {
				fmt.Fprintf(&site, `<url><loc>https://%s/profile/job_details/%d/</loc></url>`, meta.Host, base+i)
			}
			site.WriteString(`</urlset>`)
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				switch u.Path {
				case "/robots.txt":
					return ok("User-agent: *\nAllow: /\n"), true
				case "/jobsearch/sitemap.xml":
					return ok(site.String()), true
				}
				trimmed := strings.Trim(u.Path, "/")
				parts := strings.Split(trimmed, "/")
				var id int
				fmt.Sscan(parts[len(parts)-1], &id)
				i := id - base
				if i < 0 || i >= n {
					return srctest.Reply{}, false
				}
				if rp, hit := override[i]; hit {
					return rp, true
				}
				return ok(fmt.Sprintf(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"Role %d","datePosted":"2026-10-27","description":"Build infra."}</script></head></html>`, i)), true
			})
			s, err := meta.NewWith(d, meta.Options{
				Stored: func(sources.Board) []posting.Posting { return nil },
				Report: func(_ sources.Board, st meta.Stats) { rep.add(st.Listed, st.Bad) },
				Wait:   noWait,
			})
			if err != nil {
				t.Fatal(err)
			}
			return s, sources.Board{ATS: posting.Meta, Token: "meta", Company: "Meta"}, rep
		},
	}
}

func oracleBadFake() badFake {
	return badFake{
		name:      "oraclehcm",
		malformed: ok(`{"items":[{"Id":"999999999","Title":"Wrong ID"}]}`),
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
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
						rows = append(rows, fmt.Sprintf(`{"Id":"%s","Title":"T%d","PrimaryLocation":"L"}`, idOf(i), i))
					}
					return ok(fmt.Sprintf(`{"items":[{"TotalJobsCount":%d,"requisitionList":[%s]}]}`, n, strings.Join(rows, ","))), true
				case strings.HasSuffix(u.Path, "/recruitingCEJobRequisitionDetails"):
					id := strings.Split(finder, `"`)[1]
					var i int
					fmt.Sscan(id, &i)
					i -= 210000000
					if rp, hit := override[i]; hit {
						return rp, true
					}
					return ok(fmt.Sprintf(`{"items":[{"Id":"%s","Title":"T%d","ExternalDescriptionStr":"<p>d</p>"}]}`, id, i)), true
				}
				return srctest.Reply{}, false
			})
			s, err := oraclehcm.NewWith(d, oraclehcm.Options{
				Stored: func(sources.Board) []posting.Posting { return nil },
				Report: func(_ sources.Board, st oraclehcm.Stats) { rep.add(st.Listed, st.Bad) },
			})
			if err != nil {
				t.Fatal(err)
			}
			return s, sources.Board{ATS: posting.OracleHCM, Token: "jpmc/CX_1001", Company: "JPMorgan Chase", Host: host}, rep
		},
	}
}

func ripplingBadFake() badFake {
	return badFake{
		name:      "rippling",
		malformed: ok(`{"uuid":"j0","name":"","url":"javascript:alert(1)"}`),
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
			const listPath = "/platform/api/ats/v1/board/acme/jobs"
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				switch {
				case u.Path == listPath:
					var rows []string
					for i := 0; i < n; i++ {
						rows = append(rows, fmt.Sprintf(`{"uuid":"j%d","name":"R%d","url":"https://jobs.example/j%d","department":{"label":"Eng"},"workLocation":{"label":"Austin, TX"}}`, i, i, i))
					}
					return ok("[" + strings.Join(rows, ",") + "]"), true
				case strings.HasPrefix(u.Path, listPath+"/"):
					id := strings.TrimPrefix(u.Path, listPath+"/")
					var i int
					if _, err := fmt.Sscanf(id, "j%d", &i); err != nil || i < 0 || i >= n {
						return srctest.Reply{}, false
					}
					if rp, hit := override[i]; hit {
						return rp, true
					}
					return ok(fmt.Sprintf(`{"uuid":%q,"name":"R%d","url":"https://jobs.example/%s","createdOn":"2026-10-01T10:00:00Z","companyName":"Acme","workLocations":["Austin, TX"],"department":{"name":"Eng"},"description":{"role":"<p>d</p>"}}`, id, i, id)), true
				}
				return srctest.Reply{}, false
			})
			s, err := rippling.NewWith(d, rippling.Options{
				Stored: func(sources.Board) []posting.Posting { return nil },
				Report: func(_ sources.Board, st rippling.Stats) { rep.add(st.Listed, st.Bad) },
			})
			if err != nil {
				t.Fatal(err)
			}
			return s, sources.Board{ATS: posting.Rippling, Token: "acme", Company: "Acme"}, rep
		},
	}
}

func smartrecruitersBadFake() badFake {
	return badFake{
		name:      "smartrecruiters",
		malformed: ok(`{"id":"744000000000","name":"","postingUrl":"javascript:alert(1)"}`),
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
			const base, listPath = 744000000000, "/v1/companies/ServiceNow/postings"
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				switch {
				case u.Path == listPath:
					offset := 0
					fmt.Sscan(u.Query().Get("offset"), &offset)
					var rows []string
					for i := offset; i < n && i < offset+100; i++ {
						rows = append(rows, fmt.Sprintf(`{"id":"%d","name":"R%d","releasedDate":"2026-10-01T10:00:00.000Z"}`, base+i, i))
					}
					return ok(fmt.Sprintf(`{"totalFound":%d,"content":[%s]}`, n, strings.Join(rows, ","))), true
				case strings.HasPrefix(u.Path, listPath+"/"):
					id := strings.TrimPrefix(u.Path, listPath+"/")
					i := 0
					fmt.Sscan(id, &i)
					if rp, hit := override[i-base]; hit {
						return rp, true
					}
					return ok(fmt.Sprintf(`{"id":"%s","name":"R%s","releasedDate":"2026-10-01T10:00:00.000Z",`+
						`"postingUrl":"https://jobs.smartrecruiters.com/ServiceNow/%s-r","company":{"identifier":"ServiceNow","name":"ServiceNow"},`+
						`"jobAd":{"sections":{"jobDescription":{"title":"Job Description","text":"<p>d</p>"}}}}`, id, id, id)), true
				}
				return srctest.Reply{}, false
			})
			s, err := smartrecruiters.NewWith(d, smartrecruiters.Options{
				Stored: func(sources.Board) []posting.Posting { return nil },
				Report: func(_ sources.Board, st smartrecruiters.Stats) { rep.add(st.Listed, st.Bad) },
				Wait:   noWait,
			})
			if err != nil {
				t.Fatal(err)
			}
			return s, sources.Board{ATS: posting.SmartRecruiters, Token: "ServiceNow", Company: "ServiceNow"}, rep
		},
	}
}

func talentbrewBadFake() badFake {
	return badFake{
		name:      "talentbrew",
		malformed: ok(`<html><body>no json-ld</body></html>`),
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
			const host, base = "jobs.intuit.com", 102000000000
			loc := func(i int) string {
				return fmt.Sprintf("https://%s/job/mountain-view/role-%d/27595/%d", host, i, base+i)
			}
			var site strings.Builder
			site.WriteString(`<?xml version="1.0" encoding="utf-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>https://` + host + `</loc></url>`)
			for i := 0; i < n; i++ {
				fmt.Fprintf(&site, "<url><loc>%s</loc></url>", loc(i))
			}
			site.WriteString("</urlset>")
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				switch u.Path {
				case "/robots.txt":
					return ok("User-agent: *\nDisallow: /search-jobs/\n"), true
				case "/sitemap.xml":
					return ok(site.String()), true
				}
				i := 0
				fmt.Sscan(u.Path[strings.LastIndex(u.Path, "/")+1:], &i)
				i -= base
				if i < 0 || i >= n {
					return srctest.Reply{}, false
				}
				if rp, hit := override[i]; hit {
					return rp, true
				}
				return ok(fmt.Sprintf(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"R%d","datePosted":"2026-10-27",`+
					`"description":"<p>d</p>","url":%q}</script></head></html>`, i, loc(i))), true
			})
			s, err := talentbrew.NewWith(d, talentbrew.Options{
				Stored: func(sources.Board) []posting.Posting { return nil },
				Report: func(_ sources.Board, st talentbrew.Stats) { rep.add(st.Listed, st.Bad) },
				Wait:   noWait,
			})
			if err != nil {
				t.Fatal(err)
			}
			return s, sources.Board{ATS: posting.TalentBrew, Token: "intuit", Company: "Intuit", Host: host}, rep
		},
	}
}

func workableBadFake() badFake {
	return badFake{
		name:      "workable",
		malformed: ok(`{"shortcode":"SC0","title":"","state":"published","published":"not-a-date"}`),
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				u, _ := url.Parse(r.URL)
				switch {
				case strings.HasPrefix(u.Path, "/api/v1/widget/accounts/acme"):
					var rows []string
					for i := 0; i < n; i++ {
						rows = append(rows, fmt.Sprintf(`{"title":"Role %d","shortcode":"SC%d","url":"https://apply.workable.com/acme/j/SC%d/","city":"Austin","state":"TX","country":"United States"}`, i, i, i))
					}
					return ok(fmt.Sprintf(`{"name":"Acme","jobs":[%s]}`, strings.Join(rows, ","))), true
				case strings.HasPrefix(u.Path, "/api/v2/accounts/acme/jobs/SC"):
					code := strings.TrimPrefix(u.Path, "/api/v2/accounts/acme/jobs/SC")
					var i int
					fmt.Sscan(code, &i)
					if rp, hit := override[i]; hit {
						return rp, true
					}
					return ok(fmt.Sprintf(`{"shortcode":"SC%d","title":"Role %d","state":"published","published":"2026-10-01T00:00:00Z","description":"<p>Build services.</p>","location":{"city":"Austin","region":"TX","country":"United States"}}`, i, i)), true
				}
				return srctest.Reply{}, false
			})
			s, err := workable.NewWith(d, workable.Options{
				Stored: func(sources.Board) []posting.Posting { return nil },
				Report: func(_ sources.Board, st workable.Stats) { rep.add(st.Listed, st.Bad) },
			})
			if err != nil {
				t.Fatal(err)
			}
			return s, sources.Board{ATS: posting.Workable, Token: "acme", Company: "Acme"}, rep
		},
	}
}

func workdayBadFake() badFake {
	return badFake{
		name:      "workday",
		malformed: ok(`{"jobPostingInfo":{"jobReqId":"JR0","title":"T0","externalUrl":"javascript:alert(1)"}}`),
		build: func(t *testing.T, n int, override map[int]srctest.Reply) (sources.Source, sources.Board, *badReport) {
			rep := &badReport{}
			b := sources.Board{ATS: posting.Workday, Token: "nvidia/Site", Company: "NVIDIA", Host: wdHost}
			d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
				if r.Method == "POST" {
					var req struct{ Limit, Offset int }
					if json.Unmarshal(r.Body, &req) != nil {
						return srctest.Reply{}, false
					}
					var rows []string
					for i := req.Offset; i < n && i < req.Offset+req.Limit; i++ {
						rows = append(rows, fmt.Sprintf(`{"title":"T%d","externalPath":"/job/X/T%d_JR%d","locationsText":"L","postedOn":"Posted 3 Days Ago"}`, i, i, i))
					}
					return ok(fmt.Sprintf(`{"total":%d,"jobPostings":[%s]}`, n, strings.Join(rows, ","))), true
				}
				i := 0
				id := r.URL[strings.LastIndex(r.URL, "_JR")+3:]
				fmt.Sscan(id, &i)
				if rep, hit := override[i]; hit {
					return rep, true
				}
				return ok(fmt.Sprintf(`{"jobPostingInfo":{"jobReqId":"JR%s","title":"T%s","location":"Loc","jobDescription":"<p>d</p>"}}`, id, id)), true
			})
			s, err := workday.NewWith(d, workday.Options{
				Stored: func(sources.Board) []posting.Posting { return nil },
				Report: func(_ sources.Board, st workday.Stats) { rep.add(st.Listed, st.Bad) },
			})
			if err != nil {
				t.Fatal(err)
			}
			return s, b, rep
		},
	}
}
