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
	"github.com/bharathvbcr/Vani/internal/sources/ashby"
	"github.com/bharathvbcr/Vani/internal/sources/avature"
	"github.com/bharathvbcr/Vani/internal/sources/bamboohr"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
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

// fake is one adapter's board of n postings. bad[i] replaces posting i's
// detail reply; searchReply, when set, replaces every listing reply.
type fake struct {
	name string
	// build returns the source, its board, and a pointer to the reports seen
	// (listed, gone, bad) in call order.
	build func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports)
	// badRow returns a valid-envelope detail reply with a malformed per-row
	// field for posting i (triggers srcutil.BadRow).
	badRow func(t *testing.T, i int) srctest.Reply
}

type reports struct {
	mu    sync.Mutex
	calls [][3]int // listed, gone, bad
}

func (r *reports) add(listed, gone, bad int) {
	r.mu.Lock()
	r.calls = append(r.calls, [3]int{listed, gone, bad})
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
			Report: func(_ sources.Board, st workday.Stats) { rep.add(st.Listed, st.Gone, st.Bad) },
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, b, rep
	}, func(_ *testing.T, i int) srctest.Reply {
		return ok(fmt.Sprintf(`{"jobPostingInfo":{"jobReqId":"JR%d","title":"T%d","location":"Loc","externalUrl":"javascript:alert(1)","jobDescription":"<p>d</p>"}}`, i, i))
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
		s := eightfold.NewWith(d, eightfold.Options{Report: func(_ sources.Board, st eightfold.Stats) { rep.add(st.Listed, st.Gone, st.Bad) }, Wait: noWait})
		return s, sources.Board{ATS: posting.Eightfold, Token: "microsoft.com", Company: "Microsoft", Host: host, Searches: []string{"t"}}, rep
	}, func(_ *testing.T, i int) srctest.Reply {
		id := fmt.Sprint(7000000000 + i)
		return ok(fmt.Sprintf(`{"status":200,"error":{},"data":{"id":%s,"name":"","publicUrl":"javascript:alert(1)"}}`, id))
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
		s := apple.NewWith(d, apple.Options{Report: func(_ sources.Board, st apple.Stats) { rep.add(st.Listed, st.Gone, st.Bad) }})
		return s, sources.Board{ATS: posting.Apple, Token: "apple", Company: "Apple", Searches: []string{"t"}}, rep
	}, func(t *testing.T, i int) srctest.Reply {
		var jd map[string]any
		if err := json.Unmarshal(read(t, "../apple/testdata/jobsdata.json"), &jd); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprint(400000000 + i)
		jd["positionId"], jd["jobNumber"], jd["postingTitle"] = id, id+"-0001", ""
		doc, _ := json.Marshal(map[string]any{"loaderData": map[string]any{"root": map[string]any{"locale": "en-us"}, "jobDetails": map[string]any{"jobsData": jd}}})
		lit, _ := json.Marshal(string(doc))
		return ok(`<html><head><script>window.__staticRouterHydrationData = JSON.parse(` + string(lit) + `);</script></head><body>x</body></html>`)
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
			Report: func(_ sources.Board, st smartrecruiters.Stats) { rep.add(st.Listed, st.Gone, st.Bad) },
			Wait:   noWait,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.SmartRecruiters, Token: "ServiceNow", Company: "ServiceNow"}, rep
	}, func(_ *testing.T, i int) srctest.Reply {
		id := fmt.Sprint(744000000000 + i)
		return ok(fmt.Sprintf(`{"id":"%s","name":"","releasedDate":"not-a-date",`+
			`"postingUrl":"https://jobs.smartrecruiters.com/ServiceNow/%s-r","company":{"identifier":"ServiceNow","name":"ServiceNow"},`+
			`"jobAd":{"sections":{"jobDescription":{"title":"Job Description","text":"<p>d</p>"}}}}`, id, id))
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
			Report: func(_ sources.Board, st oraclehcm.Stats) { rep.add(st.Listed, st.Gone, st.Bad) },
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.OracleHCM, Token: "jpmc/CX_1001", Company: "JPMorgan Chase", Host: host}, rep
	}, func(_ *testing.T, _ int) srctest.Reply {
		return ok(`{"items":[{"Id":"999999999","Title":"T","ExternalDescriptionStr":"<p>d</p>"}]}`)
	}}
}

func all() []fake {
	return []fake{workdayFake(), eightfoldFake(), appleFake(), smartrecruitersFake(), avatureFake(), oracleFake(), talentbrewFake(), ripplingFake(), diceFake()}
}

func allDetailStep() []fake {
	return append(all(), ashbyFake(), bamboohrFake(), jobviteFake(), metaFake(), workableFake())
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
			Report: func(_ sources.Board, st rippling.Stats) { rep.add(st.Listed, st.Gone, st.Bad) },
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.Rippling, Token: "acme", Company: "Acme"}, rep
	}, func(_ *testing.T, i int) srctest.Reply {
		id := fmt.Sprintf("j%d", i)
		return ok(fmt.Sprintf(`{"uuid":%q,"name":"","url":"javascript:alert(1)","createdOn":"2026-10-01T10:00:00Z","companyName":"Acme","workLocations":["Austin, TX"],"department":{"name":"Eng"},"description":{"role":"<p>d</p>"}}`, id))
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
			Report: func(_ sources.Board, st talentbrew.Stats) { rep.add(st.Listed, st.Gone, st.Bad) },
			Wait:   noWait,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.TalentBrew, Token: "intuit", Company: "Intuit", Host: host}, rep
	}, func(_ *testing.T, i int) srctest.Reply {
		u := fmt.Sprintf("https://jobs.intuit.com/job/mountain-view/role-%d/27595/%d", i, 102000000000+i)
		return ok(fmt.Sprintf(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"","datePosted":"2026-10-27","description":"<p>d</p>","url":%q}</script></head></html>`, u))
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
		s := avature.NewWith(d, avature.Options{Report: func(_ sources.Board, st avature.Stats) { rep.add(st.Listed, st.Gone, st.Bad) }, Wait: noWait})
		return s, sources.Board{ATS: posting.Avature, Token: "twosigma", Company: "Two Sigma", Host: host, URL: "https://" + host + "/careers/OpenRoles"}, rep
	}, func(t *testing.T, _ int) srctest.Reply {
		// Unchanged detail.html keeps canonical /13045, mismatching 14000+i.
		return ok(string(read(t, "../avature/testdata/detail.html")))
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
					if rp.Header != nil && rp.Header.Get("X-Test-Bad-Row") == "1" {
						return tool(msg.ID, map[string]any{"skills": []any{}}), true
					}
					return rp, true
				}
				return tool(msg.ID, map[string]any{"description": "<p>d</p>", "skills": []any{map[string]any{"name": "Go"}}}), true
			}
			return srctest.Reply{}, false
		})
		s, err := dice.NewWith(d, dice.Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st dice.Stats) { rep.add(st.Listed, st.Gone, st.Bad) },
			Wait:   noWait,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.Dice, Token: dice.Token, Company: "Dice", Search: "machine learning engineer"}, rep
	}, func(_ *testing.T, _ int) srctest.Reply {
		return srctest.Reply{Status: 200, Header: http.Header{"X-Test-Bad-Row": {"1"}}}
	}}
}

// ---- ashby (job-board fallback) ----

func ashbyFake() fake {
	return fake{"ashby", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if r.Method == http.MethodGet {
				// Force job-board GraphQL fallback via 404 on posting API.
				return srctest.Reply{Status: http.StatusNotFound, Body: []byte(`{"error":"not found"}`)}, true
			}
			var req struct {
				OperationName string         `json:"operationName"`
				Variables     map[string]any `json:"variables"`
			}
			if json.Unmarshal(r.Body, &req) != nil {
				return srctest.Reply{}, false
			}
			switch req.OperationName {
			case "ApiJobBoardWithTeams":
				var jobs []map[string]any
				for i := 0; i < n; i++ {
					jobs = append(jobs, map[string]any{
						"id": fmt.Sprintf("job-%d", i), "title": fmt.Sprintf("Role %d", i),
						"locationName": "Remote", "workplaceType": "Remote",
					})
				}
				raw, _ := json.Marshal(map[string]any{"data": map[string]any{"jobBoard": map[string]any{"teams": []any{}, "jobPostings": jobs}}})
				return srctest.Reply{Status: 200, Body: raw}, true
			case "ApiJobPosting":
				id, _ := req.Variables["jobPostingId"].(string)
				var i int
				if _, err := fmt.Sscanf(id, "job-%d", &i); err != nil {
					return srctest.Reply{}, false
				}
				if rp, hit := bad[i]; hit {
					return rp, true
				}
				raw, _ := json.Marshal(map[string]any{"data": map[string]any{"jobPosting": map[string]any{
					"id": id, "title": fmt.Sprintf("Role %d", i), "isListed": true,
					"publishedDate": "2026-10-01", "descriptionPlain": "desc",
					"locationName": "Remote", "workplaceType": "Remote",
				}}})
				return srctest.Reply{Status: 200, Body: raw}, true
			}
			return srctest.Reply{}, false
		})
		s, err := ashby.NewWithForms(d, ashby.FormOptions{
			Known:        func(posting.Key) (posting.Posting, bool) { return posting.Posting{}, false },
			Stored:       func(sources.Board) []posting.Posting { return nil },
			DetailReport: func(_ sources.Board, st srcutil.DetailStats) { rep.add(st.Listed, st.Gone, st.Bad) },
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.Ashby, Token: "acme", Company: "Acme"}, rep
	}, func(_ *testing.T, _ int) srctest.Reply {
		raw, _ := json.Marshal(map[string]any{"data": map[string]any{"jobPosting": map[string]any{
			"id": "wrong-id", "title": "Role", "isListed": true,
			"publishedDate": "2026-10-01", "descriptionPlain": "desc",
		}}})
		return srctest.Reply{Status: 200, Body: raw}
	}}
}

// ---- bamboohr ----

func bamboohrFake() fake {
	return fake{"bamboohr", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			if u.Path == "/careers/list" {
				var rows []string
				for i := 0; i < n; i++ {
					rows = append(rows, fmt.Sprintf(`{"id":"%d","jobOpeningName":"R%d"}`, 100+i, i))
				}
				return ok(fmt.Sprintf(`{"meta":{"totalCount":%d},"result":[%s]}`, n, strings.Join(rows, ","))), true
			}
			if strings.HasPrefix(u.Path, "/careers/") && strings.HasSuffix(u.Path, "/detail") {
				idStr := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/careers/"), "/detail")
				var id int
				fmt.Sscan(idStr, &id)
				i := id - 100
				if rp, hit := bad[i]; hit {
					return rp, true
				}
				return ok(fmt.Sprintf(`{"result":{"jobOpening":{"jobOpeningShareUrl":"https://acme.bamboohr.com/careers/%d","jobOpeningName":"R%d","description":"<p>d</p>","datePosted":"2026-10-01"}}}`, id, i)), true
			}
			return srctest.Reply{}, false
		})
		s := bamboohr.NewWith(d, bamboohr.Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st srcutil.DetailStats) { rep.add(st.Listed, st.Gone, st.Bad) },
			Wait:   noWait,
		})
		return s, sources.Board{ATS: posting.BambooHR, Token: "acme", Company: "Acme"}, rep
	}, func(_ *testing.T, i int) srctest.Reply {
		return ok(fmt.Sprintf(`{"result":{"jobOpening":{"jobOpeningShareUrl":"https://acme.bamboohr.com/careers/%d","jobOpeningName":"R","description":"<p>d</p>","datePosted":"not-a-date"}}}`, 100+i))
	}}
}

// ---- jobvite ----

func jobviteFake() fake {
	return fake{"jobvite", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			switch {
			case u.Path == "/robots.txt":
				return ok("User-agent: *\nAllow: /\n"), true
			case u.Path == "/acme/jobs":
				var b strings.Builder
				b.WriteString("<html><body><table>")
				for i := 0; i < n; i++ {
					fmt.Fprintf(&b, `<tr><td class="jv-job-list-name"><a href="/acme/job/j%d">R%d</a></td><td class="jv-job-list-location">Remote</td></tr>`, i, i)
				}
				b.WriteString("</table></body></html>")
				return ok(b.String()), true
			case strings.HasPrefix(u.Path, "/acme/job/j"):
				var i int
				fmt.Sscan(strings.TrimPrefix(u.Path, "/acme/job/j"), &i)
				if rp, hit := bad[i]; hit {
					return rp, true
				}
				return ok(fmt.Sprintf(`<html><body><h2 class="jv-header">R%d</h2><p class="jv-job-detail-meta">Eng<span class='jv-inline-separator'></span>Remote</p><div class="jv-job-detail-description"><p>d</p></div><div class="jv-job-detail-bottom-actions"></div></body></html>`, i)), true
			}
			return srctest.Reply{}, false
		})
		s, err := jobvite.NewWith(d, jobvite.Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st jobvite.Stats) { rep.add(st.Listed, st.Gone, st.Bad) },
			Wait:   noWait,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.Jobvite, Token: "acme", Company: "Acme"}, rep
	}, func(_ *testing.T, _ int) srctest.Reply {
		return ok(`<html><body><h2 class="jv-header">R</h2><div class="jv-job-detail-description">   </div><div class="jv-job-detail-bottom-actions"></div></body></html>`)
	}}
}

// ---- meta ----

func metaFake() fake {
	return fake{"meta", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
		const base = 1000000000
		var site strings.Builder
		site.WriteString(`<?xml version="1.0" encoding="utf-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
		for i := 0; i < n; i++ {
			fmt.Fprintf(&site, `<url><loc>https://%s/profile/job_details/%d/</loc></url>`, meta.Host, base+i)
		}
		site.WriteString("</urlset>")
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			switch u.Path {
			case "/robots.txt":
				return ok("User-agent: *\nAllow: /\n"), true
			case "/jobsearch/sitemap.xml":
				return ok(site.String()), true
			}
			idStr := strings.Trim(strings.TrimPrefix(u.Path, "/profile/job_details/"), "/")
			var id int
			fmt.Sscan(idStr, &id)
			i := id - base
			if i < 0 || i >= n {
				return srctest.Reply{}, false
			}
			if rp, hit := bad[i]; hit {
				return rp, true
			}
			return ok(fmt.Sprintf(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"R%d","datePosted":"2026-10-01T00:00:00Z","description":"<p>d</p>"}</script></head></html>`, i)), true
		})
		s, err := meta.NewWith(d, meta.Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st meta.Stats) { rep.add(st.Listed, st.Gone, st.Bad) },
			Wait:   noWait,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.Meta, Token: "meta", Company: "Meta"}, rep
	}, func(_ *testing.T, _ int) srctest.Reply {
		return ok(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"","datePosted":"not-a-date","description":"<p>d</p>"}</script></head></html>`)
	}}
}

// ---- workable ----

func workableFake() fake {
	return fake{"workable", func(t *testing.T, n int, bad map[int]srctest.Reply) (sources.Source, sources.Board, *reports) {
		rep := &reports{}
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			if u.Path == "/api/v1/widget/accounts/acme" {
				var rows []string
				for i := 0; i < n; i++ {
					rows = append(rows, fmt.Sprintf(`{"title":"R%d","shortcode":"S%d","url":"https://apply.workable.com/acme/j/S%d/"}`, i, i, i))
				}
				return ok(fmt.Sprintf(`{"name":"Acme","jobs":[%s]}`, strings.Join(rows, ","))), true
			}
			if strings.HasPrefix(u.Path, "/api/v2/accounts/acme/jobs/S") {
				var i int
				fmt.Sscan(strings.TrimPrefix(u.Path, "/api/v2/accounts/acme/jobs/S"), &i)
				if rp, hit := bad[i]; hit {
					return rp, true
				}
				return ok(fmt.Sprintf(`{"shortcode":"S%d","title":"R%d","state":"published","published":"2026-10-01T00:00:00Z","description":"<p>d</p>"}`, i, i)), true
			}
			return srctest.Reply{}, false
		})
		s, err := workable.NewWith(d, workable.Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st workable.Stats) { rep.add(st.Listed, st.Gone, st.Bad) },
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, sources.Board{ATS: posting.Workable, Token: "acme", Company: "Acme"}, rep
	}, func(_ *testing.T, i int) srctest.Reply {
		return ok(fmt.Sprintf(`{"shortcode":"S%d","title":"R%d","state":"published","published":"not-a-date","description":"<p>d</p>"}`, i, i))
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

// TestBadRowParity verifies that every DetailStep adapter isolates malformed
// per-row detail fields via srcutil.ErrBadRow when a BadRowSink is installed,
// fails closed without a sink or over MaxGone, and never classifies HTTP 500,
// malformed JSON/HTML bodies, or oversized responses as bad rows.
func TestBadRowParity(t *testing.T) {
	const n = 20 // MaxGone(20) == 2
	for _, f := range allDetailStep() {
		t.Run(f.name, func(t *testing.T) {
			t.Run("no_sink_fails", func(t *testing.T) {
				s, b, rep := f.build(t, n, map[int]srctest.Reply{3: f.badRow(t, 3)})
				if _, err := s.List(context.Background(), b); err == nil {
					t.Fatal("1 bad row without BadRowSink must fail the board")
				}
				rep.mu.Lock()
				defer rep.mu.Unlock()
				for _, c := range rep.calls {
					if c[2] != 0 {
						t.Errorf("reported bad=%d without a sink, want 0", c[2])
					}
				}
			})

			t.Run("within_bound_skips", func(t *testing.T) {
				var mu sync.Mutex
				var sinkCalls, sinkSkipped int
				ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
					mu.Lock()
					sinkCalls++
					sinkSkipped += skipped
					mu.Unlock()
				})
				ctx, count := srcutil.CountBadRows(ctx)
				s, b, rep := f.build(t, n, map[int]srctest.Reply{
					2: f.badRow(t, 2),
					7: f.badRow(t, 7),
				})
				ps, err := s.List(ctx, b)
				if err != nil {
					t.Fatalf("2 bad rows of %d failed: %v", n, err)
				}
				if len(ps) != n-2 {
					t.Fatalf("got %d postings, want %d", len(ps), n-2)
				}
				if sinkCalls != 1 || sinkSkipped != 2 {
					t.Fatalf("sink calls=%d skipped=%d, want 1 and 2", sinkCalls, sinkSkipped)
				}
				if lc := count(); lc.Total < n || lc.Skipped != 2 || !lc.Used {
					t.Fatalf("CountBadRows = %+v, want Total>=%d Skipped=2 Used=true", lc, n)
				}
				rep.mu.Lock()
				defer rep.mu.Unlock()
				if len(rep.calls) != 1 || rep.calls[0][2] != 2 {
					t.Fatalf("Report calls = %v, want single call with bad=2", rep.calls)
				}
			})

			t.Run("over_bound_fails", func(t *testing.T) {
				var sinkCalls int
				ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, _ int, _ string) {
					sinkCalls++
				})
				s, b, _ := f.build(t, n, map[int]srctest.Reply{
					1: f.badRow(t, 1),
					4: f.badRow(t, 4),
					9: f.badRow(t, 9),
				})
				if _, err := s.List(ctx, b); err == nil {
					t.Fatal("3 bad rows of 20 (over MaxGone=2) must fail the board")
				}
				if sinkCalls != 0 {
					t.Fatalf("failed board called sink %d times, want 0", sinkCalls)
				}
			})

			malformed := ok("{not json <html>")
			if f.name == "meta" {
				// Meta treats a page with no JSON-LD script block as gone; a
				// malformed JSON-LD payload is a board failure.
				malformed = ok(`<html><head><script type="application/ld+json">{not json</script></head></html>`)
			}
			for errName, reply := range map[string]srctest.Reply{
				"http_500":       {Status: 500, Body: []byte("{}")},
				"malformed_body": malformed,
				"oversized_body": ok(strings.Repeat("x", srcutil.MaxBody+1)),
			} {
				t.Run("board_failure/"+errName, func(t *testing.T) {
					var sinkCalls int
					ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, _ int, _ string) {
						sinkCalls++
					})
					s, b, rep := f.build(t, n, map[int]srctest.Reply{5: reply})
					if _, err := s.List(ctx, b); err == nil {
						t.Fatalf("%s must fail the board even with a BadRowSink", errName)
					}
					if sinkCalls != 0 {
						t.Fatalf("%s called sink %d times, want 0", errName, sinkCalls)
					}
					rep.mu.Lock()
					defer rep.mu.Unlock()
					for _, c := range rep.calls {
						if c[2] != 0 {
							t.Errorf("%s counted bad=%d, want 0", errName, c[2])
						}
					}
				})
			}
		})
	}
}

// noWait stands in for the board's request spacing, so these tests do not wait in real time.
func noWait(ctx context.Context, _ time.Duration) error { return ctx.Err() }
