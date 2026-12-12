// Package goneparity holds one table that puts Workday, Eightfold, Apple,
// SmartRecruiters, Avature, Oracle HCM, TalentBrew, Rippling and Dice side by
// side on the same question: what does a detail that answers 404 (Dice's "Job
// not found" tool error, which is its 404) or fails otherwise do to a board of
// n listed postings. tenantparity_test.go
// does the same for the per-tenant boards (Recruitee, Pinpoint, BambooHR,
// Personio, Breezy, Teamtailor, HireHive and HiBob), on the questions that apply to a board
// read in one request.
package goneparity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/apple"
	"github.com/bharathvbcr/Vani/internal/sources/avature"
	"github.com/bharathvbcr/Vani/internal/sources/bamboohr"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
	"github.com/bharathvbcr/Vani/internal/sources/eightfold"
	"github.com/bharathvbcr/Vani/internal/sources/oraclehcm"
	"github.com/bharathvbcr/Vani/internal/sources/rippling"
	"github.com/bharathvbcr/Vani/internal/sources/smartrecruiters"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
	"github.com/bharathvbcr/Vani/internal/sources/talentbrew"
	"github.com/bharathvbcr/Vani/internal/sources/workday"
)

// fake is one adapter's board of n postings. bad[i] replaces posting i's
// detail reply; searchReply, when set, replaces every listing reply.
type fake struct {
	name string
	// build returns the source, its board, and a pointer to the reports seen
	// (listed, gone) in call order.
	build func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports)
}

type reports struct {
	mu    sync.Mutex
	calls [][2]int // listed, gone
}

func (r *reports) add(listed, gone int) {
	r.mu.Lock()
	r.calls = append(r.calls, [2]int{listed, gone})
	r.mu.Unlock()
}

func ok(body string) srctest.Reply { return srctest.Reply{Status: 200, Body: []byte(body)} }

func read(t *testing.T, p string) []byte {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// ---- workday ----

const wdHost = "nvidia.wd5.myworkdayjobs.com"

func workdayFake() fake {
	return fake{"workday", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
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
			if rep, hit := bad[i]; hit {
				return rep, true
			}
			return ok(fmt.Sprintf(`{"jobPostingInfo":{"jobReqId":"JR%s","title":"T%s","location":"Loc","jobDescription":"<p>d</p>"}}`, id, id)), true
		})
		s, err := workday.NewWith(d, workday.Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st workday.Stats) { rep.add(st.Listed, st.Gone) },
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, b, rep
	}}
}

// ---- eightfold ----

func eightfoldFake() fake {
	return fake{"eightfold", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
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
			case "/robots.txt": // read once per board, before the first pcsx request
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
				if rp, hit := bad[i]; hit {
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
		s := eightfold.NewWith(d, eightfold.Options{Report: func(_ sources.Board, st eightfold.Stats) { rep.add(st.Listed, st.Gone) }, Wait: noWait})
		return s, sources.Board{ATS: posting.Eightfold, Token: "microsoft.com", Company: "Microsoft", Host: host, Searches: []string{"t"}}, rep
	}}
}

// ---- apple ----

func appleFake() fake {
	return fake{"apple", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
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
			// /en-us/details/{id}-0001/role-{i}
			parts := strings.Split(u.Path, "/")
			i := 0
			fmt.Sscan(strings.TrimPrefix(parts[len(parts)-1], "role-"), &i)
			if rp, hit := bad[i]; hit {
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
		s := apple.NewWith(d, apple.Options{Report: func(_ sources.Board, st apple.Stats) { rep.add(st.Listed, st.Gone) }})
		return s, sources.Board{ATS: posting.Apple, Token: "apple", Company: "Apple", Searches: []string{"t"}}, rep
	}}
}

// ---- smartrecruiters ----

func smartrecruitersFake() fake {
	return fake{"smartrecruiters", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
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
				if rp, hit := bad[i-base]; hit {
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
			Report: func(_ sources.Board, st smartrecruiters.Stats) { rep.add(st.Listed, st.Gone) },
			Wait:   noWait,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.SmartRecruiters, Token: "ServiceNow", Company: "ServiceNow"}, rep
	}}
}

// ---- oracle hcm ----

func oracleFake() fake {
	return fake{"oraclehcm", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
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
				if rp, hit := bad[i]; hit {
					return rp, true
				}
				return ok(fmt.Sprintf(`{"items":[{"Id":"%s","Title":"T%d","ExternalDescriptionStr":"<p>d</p>"}]}`, id, i)), true
			}
			return srctest.Reply{}, false
		})
		s, err := oraclehcm.NewWith(d, oraclehcm.Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st oraclehcm.Stats) { rep.add(st.Listed, st.Gone) },
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.OracleHCM, Token: "jpmc/CX_1001", Company: "JPMorgan Chase", Host: host}, rep
	}}
}

func all() []fake {
	return []fake{workdayFake(), eightfoldFake(), appleFake(), smartrecruitersFake(), avatureFake(), oracleFake(), talentbrewFake(), ripplingFake(), diceFake()}
}

// ---- rippling ----

func ripplingFake() fake {
	return fake{"rippling", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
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
				if rp, hit := bad[i]; hit {
					return rp, true
				}
				return ok(fmt.Sprintf(`{"uuid":%q,"name":"R%d","url":"https://jobs.example/%s","createdOn":"2026-10-01T10:00:00Z","companyName":"Acme","workLocations":["Austin, TX"],"department":{"name":"Eng"},"description":{"role":"<p>d</p>"}}`, id, i, id)), true
			}
			return srctest.Reply{}, false
		})
		s, err := rippling.NewWith(d, rippling.Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st rippling.Stats) { rep.add(st.Listed, st.Gone) },
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.Rippling, Token: "acme", Company: "Acme"}, rep
	}}
}

// ---- talentbrew ----

func talentbrewFake() fake {
	return fake{"talentbrew", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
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
			if rp, hit := bad[i]; hit {
				return rp, true
			}
			return ok(fmt.Sprintf(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"R%d","datePosted":"2026-10-27",`+
				`"description":"<p>d</p>","url":%q}</script></head></html>`, i, loc(i))), true
		})
		s, err := talentbrew.NewWith(d, talentbrew.Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st talentbrew.Stats) { rep.add(st.Listed, st.Gone) },
			Wait:   noWait,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.TalentBrew, Token: "intuit", Company: "Intuit", Host: host}, rep
	}}
}

// ---- avature ----

func avatureFake() fake {
	return fake{"avature", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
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
			if rp, hit := bad[i]; hit {
				return rp, true
			}
			return ok(strings.Replace(detail, "/13045\"", "/"+idOf(i)+"\"", 1)), true
		})
		s := avature.NewWith(d, avature.Options{Report: func(_ sources.Board, st avature.Stats) { rep.add(st.Listed, st.Gone) }, Wait: noWait})
		return s, sources.Board{ATS: posting.Avature, Token: "twosigma", Company: "Two Sigma", Host: host, URL: "https://" + host + "/careers/OpenRoles"}, rep
	}}
}

// ---- dice ----

// diceFake is Dice's MCP endpoint (every call a JSON-RPC POST answered as an
// event stream): initialize, the initialized notification, one search_jobs
// page of n rows, and get_job_details per row. Dice has no per-posting 404: a
// closed job answers get_job_details with the "Job not found" tool error
// (../dice/testdata/notfound.sse), so bad[i] == notFound() is served as that
// error for posting i, and any other bad[i] as the HTTP reply it is.
func diceFake() fake {
	return fake{"dice", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		if n > dice.MaxDetails {
			t.Fatalf("n=%d is over dice.MaxDetails (%d): the board would fail before any detail", n, dice.MaxDetails)
		}
		rep := &reports{}
		capture := func(name string) map[string]any {
			for _, line := range strings.Split(string(read(t, "../dice/testdata/"+name)), "\n") {
				if data, hit := strings.CutPrefix(line, "data: "); hit {
					var msg map[string]any
					if err := json.Unmarshal([]byte(data), &msg); err != nil {
						t.Fatal(err)
					}
					return msg
				}
			}
			t.Fatalf("../dice/testdata/%s has no data line", name)
			return nil
		}
		initMsg, goneMsg := capture("initialize.sse"), capture("notfound.sse")
		goneText := goneMsg["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
		const zero = "00000000-0000-0000-0000-000000000000"
		if !strings.HasSuffix(goneText, zero) {
			t.Fatalf("notfound.sse text %q does not end in the zero guid", goneText)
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
				if page, _ := msg.Params.Arguments["page_number"].(float64); page != 1 {
					return srctest.Reply{}, false // one page holds every row
				}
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
				if rp, hit := bad[int(i)]; hit {
					if rp.Status == http.StatusNotFound {
						text := strings.TrimSuffix(goneText, zero) + g
						return sse(msg.ID, map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "isError": true}), true
					}
					return rp, true
				}
				return tool(msg.ID, map[string]any{"description": "<p>d</p>", "skills": []any{map[string]any{"name": "Go"}}}), true
			}
			return srctest.Reply{}, false
		})
		s, err := dice.NewWith(d, dice.Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st dice.Stats) { rep.add(st.Listed, st.Gone) },
			Wait:   noWait,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.Dice, Token: dice.Token, Company: "Dice", Search: "machine learning engineer"}, rep
	}}
}

func notFound() srctest.Reply { return srctest.Reply{Status: http.StatusNotFound, Body: []byte("{}")} }

func goneSet(k int) map[int]srctest.Reply {
	m := map[int]srctest.Reply{}
	for i := 0; i < k; i++ {
		m[i] = notFound()
	}
	return m
}

// wantFail is the contract every adapter here shares: more than max(1, n/10)
// gone, or every posting gone, fails the board.
func wantFail(n, k int) bool { return k > max(1, n/10) || k == n }

// The bound table, run on every adapter: n at every integer-division
// edge, gone at the bound, one over, and all.
func TestGoneBoundParity(t *testing.T) {
	for _, f := range all() {
		for _, n := range []int{1, 2, 9, 10, 11, 19, 20, 21, 100} {
			bound := max(1, n/10)
			seenK := map[int]bool{}
			for _, k := range []int{1, bound, bound + 1, n} {
				if k > n || k < 1 || seenK[k] {
					continue
				}
				seenK[k] = true
				t.Run(fmt.Sprintf("%s/n=%d/gone=%d", f.name, n, k), func(t *testing.T) {
					s, b, rep := f.build(t, n, goneSet(k))
					ps, err := s.List(context.Background(), b)
					if wantFail(n, k) {
						if err == nil {
							t.Fatalf("got %d postings, want failure (n=%d gone=%d)", len(ps), n, k)
						}
						if errors.Is(err, srcutil.ErrBoardNotFound) {
							t.Fatalf("detail 404s read as board-not-found: %v", err)
						}
					} else if err != nil || len(ps) != n-k {
						t.Fatalf("got %d postings, err %v; want %d, nil", len(ps), err, n-k)
					}
					rep.mu.Lock()
					defer rep.mu.Unlock()
					if f.name == "workday" && wantFail(n, k) {
						// Divergence: Workday's Report is success-only (see
						// TestReportOnDetailFailureDivergence).
						return
					}
					if len(rep.calls) != 1 {
						t.Fatalf("Report called %d times, want once: %v", len(rep.calls), rep.calls)
					}
					c := rep.calls[0]
					if c[0] != n || c[1] > c[0] {
						t.Errorf("report listed=%d gone=%d for n=%d", c[0], c[1], n)
					}
					if !wantFail(n, k) && c[1] != k {
						t.Errorf("report gone=%d, want %d", c[1], k)
					}
				})
			}
		}
	}
}

// Non-404 failures are never gone, on any adapter. (A TalentBrew job page
// redirected to its site's home page is gone; that is a followed redirect, not
// a status answered at the job's address, and talentbrew's senthome_test.go
// pins it.)
func TestNotGoneParity(t *testing.T) {
	for _, f := range all() {
		for name, rep := range map[string]srctest.Reply{
			"410":       {Status: 410, Body: []byte("{}")},
			"429":       {Status: 429, Header: http.Header{"Retry-After": {"0"}}},
			"500":       {Status: 500, Body: []byte("{}")},
			"malformed": ok("{not json <html>"),
			"oversized": ok(strings.Repeat("x", srcutil.MaxBody+1)),
			"htmlpage":  ok("<html><body>404 Page Not Found</body></html>"),
		} {
			t.Run(f.name+"/"+name, func(t *testing.T) {
				s, b, r := f.build(t, 20, map[int]srctest.Reply{5: rep})
				ps, err := s.List(context.Background(), b)
				switch {
				case name == "429":
					// A rate-limited detail ends the detail requests
					// (srcutil.DetailStep): the board keeps what it read and
					// leaves the rest for a later run, or, where a row may not
					// be left out, fails rate limited. Neither lists every row.
					if err != nil && !errors.Is(err, srcutil.ErrRateLimited) {
						t.Fatalf("err = %v, want the rate limit or a kept listing", err)
					}
					if err == nil && len(ps) >= 20 {
						t.Fatalf("got all %d postings past a rate-limited detail", len(ps))
					}
				case err == nil:
					t.Fatalf("got %d postings, want the board to fail", len(ps))
				}
				if err != nil && (errors.Is(err, srcutil.ErrBoardNotFound) || strings.Contains(err.Error(), "are gone")) {
					t.Errorf("read as gone/not-found: %v", err)
				}
				r.mu.Lock()
				defer r.mu.Unlock()
				for _, c := range r.calls {
					if c[1] != 0 {
						t.Errorf("counted gone %v for a non-404", c)
					}
				}
			})
		}
	}
}

// Report on a failed board: how each adapter behaves when the board fails
// from a non-404 detail error. Workday reports only on success; the new
// adapters report on failure too. Logged, not asserted, since the contract
// of Workday's Report is the reference.
func TestReportOnDetailFailureDivergence(t *testing.T) {
	for _, f := range all() {
		s, b, r := f.build(t, 20, map[int]srctest.Reply{5: {Status: 500, Body: []byte("{}")}})
		if _, err := s.List(context.Background(), b); err == nil {
			t.Fatalf("%s: want error", f.name)
		}
		t.Logf("%s: Report calls after a 500 detail failure: %v", f.name, r.calls)
	}
}

// noWait stands in for the board's request spacing, so these tests do not wait in real time.
func noWait(ctx context.Context, _ time.Duration) error { return ctx.Err() }

// failsBoardOnBadRowFromBoardsGo parses var failsBoardOnBadRow in
// cmd/vani/boards.go so TestBadRowParity checks every DetailStep adapter's
// live BadRow behavior against the real exception set with no duplicated copy.
func failsBoardOnBadRowFromBoardsGo(t *testing.T) map[posting.ATS]bool {
	t.Helper()
	fset := gotoken.NewFileSet()
	f, err := parser.ParseFile(fset, "../../../cmd/vani/boards.go", nil, 0)
	if err != nil {
		t.Fatalf("parse cmd/vani/boards.go: %v", err)
	}
	known := map[string]posting.ATS{
		"Workable":        posting.Workable,
		"BambooHR":        posting.BambooHR,
		"Apple":           posting.Apple,
		"Eightfold":       posting.Eightfold,
		"Avature":         posting.Avature,
		"Workday":         posting.Workday,
		"SmartRecruiters": posting.SmartRecruiters,
		"OracleHCM":       posting.OracleHCM,
		"Rippling":        posting.Rippling,
		"TalentBrew":      posting.TalentBrew,
		"Meta":            posting.Meta,
		"Jobvite":         posting.Jobvite,
		"Page":            posting.Page,
		"Dice":            posting.Dice,
		"Ashby":           posting.Ashby,
	}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != gotoken.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "failsBoardOnBadRow" {
				continue
			}
			cl, ok := vs.Values[0].(*ast.CompositeLit)
			if !ok {
				t.Fatalf("failsBoardOnBadRow is not a composite literal")
			}
			out := make(map[posting.ATS]bool, len(cl.Elts))
			for _, elt := range cl.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					t.Fatalf("failsBoardOnBadRow entry is not key:value")
				}
				sel, ok := kv.Key.(*ast.SelectorExpr)
				if !ok {
					t.Fatalf("failsBoardOnBadRow key is not posting.<ATS>")
				}
				val, ok := kv.Value.(*ast.Ident)
				if !ok || val.Name != "true" {
					continue
				}
				ats, hit := known[sel.Sel.Name]
				if !hit {
					t.Fatalf("unknown ATS %q in failsBoardOnBadRow; add it to known map in TestBadRowParity", sel.Sel.Name)
				}
				out[ats] = true
			}
			return out
		}
	}
	t.Fatalf("failsBoardOnBadRow not found in cmd/vani/boards.go")
	return nil
}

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
		// Wave 2 adapters (still in failsBoardOnBadRow; must fail on bad rows until migrated):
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
			build: fromFake(av, func(int) srctest.Reply {
				return ok(`<html><body><div class="article__content"></div></body></html>`)
			}),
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
	}
}

// TestBadRowParity is the contract gate between DetailStep.BadRow adoption and
// failsBoardOnBadRow in cmd/vani/boards.go:
//   - Every adapter NOT in failsBoardOnBadRow must skip up to srcutil.MaxGone
//     malformed detail rows when a BadRowSink is active, fail over the bound,
//     fail when all fetched rows are bad with nothing reused, fail closed
//     without a sink, and never treat HTTP/JSON/oversized errors as bad rows.
//   - Every adapter IN failsBoardOnBadRow must keep failing on a malformed
//     detail row even with a BadRowSink, so wiring BadRow without removing the
//     ATS from failsBoardOnBadRow (or vice versa) fails immediately.
func TestBadRowParity(t *testing.T) {
	failsMap := failsBoardOnBadRowFromBoardsGo(t)
	for _, tc := range badRowCases() {
		t.Run(tc.name, func(t *testing.T) {
			failsBoard := failsMap[tc.ats]
			if failsBoard {
				var calls, skipped int
				ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) {
					calls++
					skipped += n
				})
				s, b := tc.build(t, 20, map[int]bool{3: true})
				ps, err := s.List(ctx, b)
				if err == nil {
					t.Fatalf("%s is in failsBoardOnBadRow, but skipped a malformed detail row (got %d postings, sink calls=%d skipped=%d); remove it from failsBoardOnBadRow",
						tc.name, len(ps), calls, skipped)
				}
				if calls != 0 {
					t.Errorf("failed board reported %d calls to BadRowSink", calls)
				}
				return
			}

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
						t.Fatalf("%s is not in failsBoardOnBadRow, want %d bad row(s) skipped with BadRowSink, got err: %v", tc.name, k, err)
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
						if tc.name == "bamboohr" && kind == "410" {
							return // BambooHR treats HTTP 410 as detail gone (isGoneStatus).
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
