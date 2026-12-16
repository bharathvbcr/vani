package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/discover/freehire"
	dhimalayas "github.com/bharathvbcr/Vani/internal/discover/himalayas"
	dremoteok "github.com/bharathvbcr/Vani/internal/discover/remoteok"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/inbox"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/resolve"
	"github.com/bharathvbcr/Vani/internal/sources/site"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// discoverFixture is a real freehire.me search page (2026-10-28), reduced to
// the fields Vani reads.
func discoverFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../../internal/discover/freehire/testdata/search_ml_engineer.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeFreehire replaces the discover egress client with a fake that answers
// every search with body (status 200) and records the requests.
func fakeFreehire(t *testing.T, status int, body []byte, header http.Header) *srctest.Doer {
	t.Helper()
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		u, err := url.Parse(r.URL)
		if err != nil || u.Host != freehire.Host || u.Path != "/api/v1/jobs/search" {
			return srctest.Reply{}, false
		}
		return srctest.Reply{Status: status, Body: body, Header: header}, true
	})
	oldDoer, oldSleep := newDiscoverDoer, discoverSleep
	newDiscoverDoer = func() (egress.Doer, error) { return d, nil }
	discoverSleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { newDiscoverDoer, discoverSleep = oldDoer, oldSleep })
	return d
}

func discoverJSONOf(t *testing.T, out string) discoverJSON {
	t.Helper()
	var doc discoverJSON
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("not the discover JSON: %v\n%s", err, out)
	}
	return doc
}

func boardIn(doc discoverJSON, ats, token string) (discoverBoardJSON, bool) {
	for _, b := range doc.Boards {
		if b.ATS == ats && strings.EqualFold(b.Token, token) {
			return b, true
		}
	}
	return discoverBoardJSON{}, false
}

// freehire.me is a third-party host the owner opts into: without it in
// allowed_hosts the command refuses, names the host and the flag, and asks nothing.
func TestDiscoverRefusesWhenTheHostIsNotAllowed(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	d := fakeFreehire(t, 200, discoverFixture(t), nil)
	_, e := mustCode(t, 1, "watchlist", "discover", "--search", "ml engineer")
	if !strings.Contains(e, "freehire.me") || !strings.Contains(e, "allowed_hosts") || !strings.Contains(e, "--allow-host") {
		t.Errorf("refusal %q", e)
	}
	if n := len(d.URLs()); n != 0 {
		t.Errorf("%d requests before the host was allowed", n)
	}
	if slices.Contains(watchlistOf(t, cfgPath).AllowedHosts, freehire.Host) {
		t.Error("a refused discover added the host")
	}
}

func TestDiscoverAllowHostAddsItTheWayWatchlistAddDoes(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	d := fakeFreehire(t, 200, discoverFixture(t), nil)
	o, e := mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer", "--allow-host")
	if !strings.Contains(e, "added freehire.me to allowed_hosts") || !strings.Contains(o, "read 100 of 1340 matches") {
		t.Errorf("stdout %q stderr %q", o, e)
	}
	cfg := watchlistOf(t, cfgPath)
	if n := countOf(cfg.AllowedHosts, freehire.Host); n != 1 {
		t.Errorf("allowed_hosts %v holds the host %d times", cfg.AllowedHosts, n)
	}
	if len(d.URLs()) != 1 {
		t.Errorf("%d requests, want one", len(d.URLs()))
	}
	// Once allowed it needs no flag, and the flag does not add it twice.
	mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer")
	_, e = mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer", "--allow-host")
	if strings.Contains(e, "added") || countOf(watchlistOf(t, cfgPath).AllowedHosts, freehire.Host) != 1 {
		t.Errorf("second --allow-host: %q", e)
	}
}

func TestDiscoverJSONShapeAndWatchedMarking(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	mustCode(t, 0, "watchlist", "add", "--ats", "gh", "--token", "Noetik", "--company", "Noetik", "--allow-host")
	fakeFreehire(t, 200, discoverFixture(t), nil)
	before := watchlistOf(t, cfgPath)
	o, _ := mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer", "--country", "us", "--work-mode", "remote",
		"--allow-host", "--json")

	// Stdout is the one JSON document, nothing else.
	doc := discoverJSONOf(t, o)
	if doc.Search.Search != "ml engineer" || doc.Search.Country != "us" || doc.Search.WorkMode != "remote" || doc.Search.Pages != 1 {
		t.Errorf("search %+v", doc.Search)
	}
	m := doc.Meta
	if m.Total != 1340 || m.Fetched != 100 || m.Pages != 1 || !m.Capped || m.Skipped != 0 || m.Repeated != 0 || m.Stopped != "" {
		t.Errorf("meta %+v", m)
	}

	// A board already on the watchlist is marked, ignoring case, and has no add command.
	noetik, ok := boardIn(doc, "gh", "noetik")
	if !ok || !noetik.Watched || noetik.AddCommand != "" || noetik.Postings != 1 {
		t.Errorf("noetik %+v", noetik)
	}
	// The rest are new, ranked most postings first, each with the exact command.
	prolific, ok := boardIn(doc, "gh", "prolificacademicltd")
	if !ok || prolific.Watched || prolific.Postings != 21 || doc.Boards[0].Token != "prolificacademicltd" {
		t.Errorf("prolific %+v, first board %+v", prolific, doc.Boards[0])
	}
	if want := "vani watchlist add --ats gh --token prolificacademicltd --company 'Prolific Academic Ltd'"; prolific.AddCommand != want {
		t.Errorf("add command %q, want %q", prolific.AddCommand, want)
	}
	wd, ok := boardIn(doc, "wd", "r1rcm/R1RCM")
	if want := "vani watchlist add --ats wd --token r1rcm/R1RCM --company r1rcm --host r1rcm.wd1.myworkdayjobs.com --search 'ml engineer' --allow-host"; !ok || wd.AddCommand != want || wd.Host == "" || wd.Search != "ml engineer" {
		t.Errorf("workday %+v, want command %q", wd, want)
	}
	ab, ok := boardIn(doc, "ab", "vibrant-planet")
	if want := "vani watchlist add --ats ab --token vibrant-planet --company 'Vibrant Planet' --board-name 'vibrant planet' --allow-host"; !ok || ab.AddCommand != want {
		t.Errorf("ashby %+v, want command %q", ab, want)
	}
	for i := 1; i < len(doc.Boards); i++ {
		if doc.Boards[i-1].Postings < doc.Boards[i].Postings {
			t.Fatalf("boards out of order at %d", i)
		}
	}

	// Results Vani cannot read are listed by name and count, so nothing is dropped.
	total := 0
	for _, b := range doc.Boards {
		total += b.Postings
	}
	for _, u := range doc.Unreadable {
		total += u.Count
		if u.Source == "" || u.Reason == "" {
			t.Errorf("unreadable %+v", u)
		}
	}
	if total != 100 {
		t.Errorf("boards and unreadable account for %d of 100 results", total)
	}
	if !slices.Contains(doc.Unreadable, unreadableJSON{Source: "aijobs", Reason: freehire.ReasonNoAdapter, Count: 6}) {
		t.Errorf("unreadable %+v", doc.Unreadable)
	}

	// The command only reads: the watchlist is what it was.
	after := watchlistOf(t, cfgPath)
	if len(after.Watchlist) != len(before.Watchlist) || len(after.Watchlist) != 1 {
		t.Errorf("watchlist %d -> %d boards", len(before.Watchlist), len(after.Watchlist))
	}
}

// With nothing to report the arrays are empty lists, not null.
func TestDiscoverJSONOfNothing(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")
	fakeFreehire(t, 200, []byte(`{"data":[],"meta":{"limit":100,"offset":0,"total":0}}`), nil)
	o, _ := mustCode(t, 0, "watchlist", "discover", "--search", "zzz", "--allow-host", "--json")
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(o), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["boards"]) != "[]" || string(raw["unreadable"]) != "[]" {
		t.Errorf("boards %s unreadable %s", raw["boards"], raw["unreadable"])
	}
	for _, k := range []string{"search", "meta", "boards", "unreadable"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("no %q key", k)
		}
	}
	o, _ = mustCode(t, 0, "watchlist", "discover", "--search", "zzz")
	if !strings.Contains(o, "read 0 of 0 matches") || strings.Contains(o, "cannot add a board") {
		t.Errorf("text %q", o)
	}
}

func TestDiscoverTextOutput(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")
	mustCode(t, 0, "watchlist", "add", "--ats", "lv", "--token", "entefy", "--company", "Entefy", "--allow-host")
	fakeFreehire(t, 200, discoverFixture(t), nil)
	o, _ := mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer", "--allow-host")
	for _, want := range []string{
		`freehire.me: read 100 of 1340 matches for "ml engineer" (1 page)`,
		"not every match was read: --pages N reads more, at most 3",
		"  21  gh  prolificacademicltd  Prolific Academic Ltd  [new]",
		"      vani watchlist add --ats gh --token prolificacademicltd --company 'Prolific Academic Ltd' --allow-host",
		"lv  entefy  Entefy  [watched]",
		"results Vani cannot add a board for",
		"aijobs",
		freehire.ReasonNoAdapter,
	} {
		if !strings.Contains(o, want) {
			t.Errorf("output lacks %q:\n%s", want, o)
		}
	}
	if strings.Contains(o, "--token entefy") {
		t.Errorf("a watched board got an add command:\n%s", o)
	}
}

func TestDiscoverSendsTheFlagsAndAsksForOnePageByDefault(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")
	d := fakeFreehire(t, 200, discoverFixture(t), nil)
	mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer", "--country", "US,CA", "--work-mode", "remote",
		"--seniority", "senior", "--allow-host", "--json")
	urls := d.URLs()
	if len(urls) != 1 {
		t.Fatalf("%d requests, want 1: %v", len(urls), urls)
	}
	u, _ := url.Parse(urls[0])
	want := url.Values{"q": {"ml engineer"}, "countries": {"US,CA"}, "work_mode": {"remote"}, "seniority": {"senior"}, "limit": {"100"}, "offset": {"0"}}
	if u.Query().Encode() != want.Encode() {
		t.Errorf("request %s", urls[0])
	}
	// --pages 3 reads three pages, spaced, and the result says it was capped.
	d2 := fakeFreehire(t, 200, discoverFixture(t), nil)
	o, _ := mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer", "--pages", "3", "--json")
	if n := len(d2.URLs()); n != 3 {
		t.Errorf("%d requests, want 3", n)
	}
	// The fake answers every page alike, so pages 2 and 3 are repeats.
	if doc := discoverJSONOf(t, o); doc.Meta.Pages != 3 || doc.Meta.Fetched != 300 || doc.Meta.Repeated != 200 || !doc.Meta.Capped || doc.Search.Pages != 3 {
		t.Errorf("meta %+v search %+v", doc.Meta, doc.Search)
	}
}

func TestDiscoverUsageErrors(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")
	d := fakeFreehire(t, 200, discoverFixture(t), nil)
	for _, args := range [][]string{
		{"watchlist", "discover"},
		{"watchlist", "discover", "--search", "  "},
		{"watchlist", "discover", "--search", "x", "--pages", "0"},
		{"watchlist", "discover", "--search", "x", "--pages", "4"},
		{"watchlist", "discover", "--search", "x", "--pages", "-1"},
		{"watchlist", "discover", "--search", "x", "--country", "USA"},
		{"watchlist", "discover", "--search", "x", "--work-mode", "anywhere"},
		{"watchlist", "discover", "--search", "x", "--seniority", "boss"},
		{"watchlist", "discover", "--search", "x\x00y"},
		{"watchlist", "discover", "--search", "x", "extra"},
		{"watchlist", "discover", "--nope"},
	} {
		if code, _, e := do(t, append(args, "--allow-host")...); code != 2 {
			t.Errorf("vani %v: exit %d, want 2 (stderr %q)", args, code, e)
		}
	}
	if n := len(d.URLs()); n != 0 {
		t.Errorf("%d requests for refused flags", n)
	}
}

func TestDiscoverFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		header http.Header
		want   string
	}{
		"429":       {429, ``, http.Header{"Retry-After": {"3600"}}, "rate limited"},
		"500":       {500, ``, nil, "HTTP 500"},
		"404":       {404, ``, nil, "search endpoint was not found"},
		"malformed": {200, `<html>`, nil, "not the search envelope"},
		"redirect":  {302, ``, http.Header{"Location": {"https://evil.test/"}}, "HTTP 302"},
	} {
		t.Run(name, func(t *testing.T) {
			cfgPath, _ := setup(t)
			mustCode(t, 0, "init")
			fakeFreehire(t, tc.status, []byte(tc.body), tc.header)
			o, e := mustCode(t, 1, "watchlist", "discover", "--search", "x", "--allow-host", "--json")
			if !strings.Contains(e, tc.want) {
				t.Errorf("stderr %q lacks %q", e, tc.want)
			}
			// The failure is the error envelope and nothing else: no partial result.
			var r errorReply
			dec := json.NewDecoder(strings.NewReader(o))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&r); err != nil || r.Code != codeRuntime || !strings.Contains(r.Error, tc.want) || dec.More() {
				t.Errorf("stdout %q on a failed search, want only {\"error\",\"code\":%q}", o, codeRuntime)
			}
			if len(watchlistOf(t, cfgPath).Watchlist) != 0 {
				t.Error("a failed search changed the watchlist")
			}
		})
	}
}

// A page after the first that fails keeps the first page's boards and says so.
func TestDiscoverReportsAnEarlyStop(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")
	calls := 0
	d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		calls++
		if calls == 1 {
			return srctest.Reply{Status: 200, Body: discoverFixture(t)}, true
		}
		return srctest.Reply{Status: 500}, true
	})
	oldDoer, oldSleep := newDiscoverDoer, discoverSleep
	newDiscoverDoer = func() (egress.Doer, error) { return d, nil }
	discoverSleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { newDiscoverDoer, discoverSleep = oldDoer, oldSleep })

	o, _ := mustCode(t, 0, "watchlist", "discover", "--search", "x", "--pages", "2", "--allow-host")
	if !strings.Contains(o, "stopped early: page 2 was not read") || !strings.Contains(o, "read 100 of 1340") {
		t.Errorf("text %q", o)
	}
	calls = 0
	o, _ = mustCode(t, 0, "watchlist", "discover", "--search", "x", "--pages", "2", "--json")
	if doc := discoverJSONOf(t, o); !strings.HasPrefix(doc.Meta.Stopped, "page 2 was not read") || doc.Meta.Pages != 1 || !doc.Meta.Capped || len(doc.Boards) == 0 {
		t.Errorf("meta %+v", doc.Meta)
	}
}

// The real client may reach freehire.me and nothing else, whatever allowed_hosts holds.
func TestDiscoverDoerReachesOnlyFreehire(t *testing.T) {
	d, err := newDiscoverDoer()
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://example.com/api/v1/jobs/search", nil)
	if resp, err := d.Do(context.Background(), req); err == nil {
		resp.Body.Close()
		t.Fatal("the discover client reached example.com")
	} else if !strings.Contains(err.Error(), "allowlist") {
		t.Errorf("err = %v", err)
	}
}

func TestAddCommandWidensEgressOnlyByWhatTheBoardNeeds(t *testing.T) {
	gh := sources.Board{ATS: "gh", Token: "acme", Company: "Acme"}
	if got, want := addCommand(gh, nil), "vani watchlist add --ats gh --token acme --company Acme --allow-host"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := addCommand(gh, []string{"boards-api.greenhouse.io"}), "vani watchlist add --ats gh --token acme --company Acme"; got != want {
		t.Errorf("host already allowed: got %q, want %q", got, want)
	}
	if got := addCommand(gh, []string{"*.greenhouse.io"}); strings.Contains(got, "--allow-host") {
		t.Errorf("wildcard-allowed host: %q", got)
	}
	ab := sources.Board{ATS: "ab", Token: "acme", Company: "Acme"}
	if got := addCommand(ab, []string{"api.ashbyhq.com"}); !strings.Contains(got, "--allow-host") {
		t.Errorf("ashby also reads jobs.ashbyhq.com: %q", got)
	}
	lv := sources.Board{ATS: "lv", Token: "acme", Company: "Acme", Region: "eu"}
	if got := addCommand(lv, []string{"api.eu.lever.co", "api.lever.co"}); !strings.Contains(got, "--region eu") {
		t.Errorf("region: %q", got)
	}
}

// Company names come from a third-party site and land in a command the owner
// pastes into a shell: whatever they hold, the shell must read them as one word.
func TestShellQuoteKeepsHostileNamesInert(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh to check the quoting with")
	}
	for _, s := range []string{
		"Acme", "Acme Corp", "O'Brien & Sons", "it's", "'", "''", `a"b`, "$(touch /tmp/pwned)", "`id`", "${HOME}", "a;b|c&d>e<f",
		"-rf", "~", "*", "a\\b", "a\\'b", "", "Müller 数据", "a#b", "!history", "a=b",
	} {
		quoted := shellQuote(s)
		cmd := exec.Command(sh, "-c", "printf %s "+quoted)
		cmd.Dir = t.TempDir()
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			t.Errorf("%q: %v", s, err)
			continue
		}
		if out.String() != s {
			t.Errorf("%q quoted as %s reads back as %q", s, quoted, out.String())
		}
	}
	for s, want := range map[string]string{"acme": "acme", "tenant/Site": "tenant/Site", "a b": "'a b'", "": "''", "it's": `'it'\''s'`} {
		if got := shellQuote(s); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", s, got, want)
		}
	}
}

// A hostile company name in a result reaches the printed command only as quoted text.
func TestDiscoverQuotesHostileCompanyNames(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")
	fakeFreehire(t, 200, []byte(`{"meta":{"total":1},"data":[{"source":"lever","external_id":"acme:1","url":"https://jobs.lever.co/acme/1",
		"company":"Acme'; touch /tmp/pwned; echo '$(id)\u001b[2J"}]}`), nil)
	o, _ := mustCode(t, 0, "watchlist", "discover", "--search", "x", "--allow-host")
	if strings.ContainsRune(o, 0x1b) {
		t.Errorf("an escape sequence reached the terminal: %q", o)
	}
	if !strings.Contains(o, `--company 'Acme'\''; touch /tmp/pwned; echo '\''$(id)[2J'`) {
		t.Errorf("command not quoted:\n%s", o)
	}
}

// jobs ingest derives saved-search capability from the unified adapter registry:
// Workable, Rippling, and per-tenant (Recruitee, Pinpoint, BambooHR, Personio,
// Breezy, Teamtailor, HireHive, HiBob) pages map to their native adapters
// rather than falling back to Lightpanda page boards.
func TestDeriveBoardMapsWorkableRipplingAndPerTenantPagesToNativeBoards(t *testing.T) {
	for _, tc := range []struct {
		page string
		ats  posting.ATS
	}{
		{"https://apply.workable.com/acme/", posting.Workable},
		{"https://ats.rippling.com/acme/jobs", posting.Rippling},
		{"https://acme.recruitee.com/", posting.Recruitee},
		{"https://acme.pinpointhq.com/", posting.Pinpoint},
		{"https://acme.bamboohr.com/careers", posting.BambooHR},
		{"https://acme.jobs.personio.com/", posting.Personio},
		{"https://acme.breezy.hr/", posting.Breezy},
		{"https://acme.teamtailor.com/jobs", posting.Teamtailor},
		{"https://acme.hirehive.com/", posting.HireHive},
		{"https://acme.careers.hibob.com/jobs", posting.HiBob},
	} {
		host := strings.Split(strings.TrimPrefix(tc.page, "https://"), "/")[0]
		jobs := []inbox.Job{
			{Title: "Engineer", URL: "https://" + host + "/jobs/1"},
			{Title: "Engineer", URL: "https://" + host + "/jobs/2"},
		}
		b, res := deriveBoard(tc.page, jobs, "Acme", nil)
		if res.Status != "" || b.ATS != tc.ats || b.Token != "acme" {
			t.Errorf("%s: board %+v result %+v, want %s/acme", tc.page, b, res, tc.ats)
		}
	}
}

func TestDiscoverMultiProviderDeduplicationAndReporting(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")

	fhDoer := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: 200, Body: []byte(`{
			"meta": {"total": 20},
			"data": [
				{"source": "greenhouse", "external_id": "acme:1", "url": "https://boards.greenhouse.io/acme/jobs/1", "company": "Acme"},
				{"source": "jazzhr", "external_id": "z:1", "url": "https://z.applytojob.com/apply/1", "company": "Z"}
			]
		}`)}, true
	})
	hmDoer := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: 200, Body: []byte(`{
			"totalCount": 2,
			"jobs": [
				{"guid": "g1", "companyName": "Acme Corp", "applicationLink": "https://job-boards.eu.greenhouse.io/Acme/jobs/2"},
				{"guid": "g2", "companyName": "Beta", "applicationLink": "https://jobs.ashbyhq.com/beta/1"}
			]
		}`)}, true
	})
	roDoer := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: 200, Body: []byte(`[
			{"legal": "Remote OK terms"},
			{"id": "1", "company": "Gamma", "position": "Senior ML Engineer", "apply_url": "https://jobs.lever.co/gamma/1"}
		]`)}, true
	})

	oldProv, oldSleep := newProviderDoer, discoverSleep
	newProviderDoer = func(host string, _ int64) (egress.Doer, error) {
		switch host {
		case freehire.Host:
			return fhDoer, nil
		case dhimalayas.Host:
			return hmDoer, nil
		case dremoteok.Host:
			return roDoer, nil
		default:
			t.Fatalf("unexpected provider host %q", host)
			return nil, nil
		}
	}
	discoverSleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { newProviderDoer, discoverSleep = oldProv, oldSleep })

	// Without --allow-host, missing provider hosts are refused.
	_, stderr := mustCode(t, 1, "watchlist", "discover", "--search", "ml engineer", "--providers", "freehire,himalayas,remoteok")
	if !strings.Contains(stderr, "allowed_hosts") || !strings.Contains(stderr, "--allow-host") {
		t.Fatalf("expected allow-host refusal, got %q", stderr)
	}

	// With --allow-host, all three providers run and deduplicate greenhouse/acme.
	out, _ := mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer", "--providers", "all", "--allow-host", "--json")
	doc := discoverJSONOf(t, out)
	if len(doc.Providers) != 3 {
		t.Fatalf("providers = %+v, want 3", doc.Providers)
	}
	acme, ok := boardIn(doc, "gh", "acme")
	if !ok || acme.Postings != 2 || !slices.Equal(acme.Providers, []string{"freehire", "himalayas"}) {
		t.Errorf("deduplicated acme = %+v, want postings=2 providers=[freehire himalayas]", acme)
	}
	if _, ok := boardIn(doc, "ab", "beta"); !ok {
		t.Errorf("missing himalayas board ashby/beta: %+v", doc.Boards)
	}
	if _, ok := boardIn(doc, "lv", "gamma"); !ok {
		t.Errorf("missing remoteok board lever/gamma: %+v", doc.Boards)
	}
	cfg := watchlistOf(t, cfgPath)
	for _, h := range []string{freehire.Host, dhimalayas.Host, dremoteok.Host} {
		if !slices.Contains(cfg.AllowedHosts, h) {
			t.Errorf("allowed_hosts missing %s: %v", h, cfg.AllowedHosts)
		}
	}

	// Text output reports per-provider summaries and attribution.
	textOut, _ := mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer", "--providers", "all")
	for _, want := range []string{"freehire (freehire.me)", "himalayas (himalayas.app)", "remoteok (remoteok.com)", "Himalayas", "Remote OK", "(via freehire, himalayas)"} {
		if !strings.Contains(textOut, want) {
			t.Errorf("text output missing %q:\n%s", want, textOut)
		}
	}
}

func TestDiscoverMultiProviderPartialFailureKeepsSucceededBoards(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")

	fhDoer := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: 429, Body: []byte(`{"error":"rate limited"}`)}, true
	})
	hmDoer := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: 200, Body: []byte(`{
			"totalCount": 1,
			"jobs": [
				{"guid": "g1", "companyName": "Beta", "applicationLink": "https://jobs.ashbyhq.com/beta/1"}
			]
		}`)}, true
	})
	oldProv, oldSleep := newProviderDoer, discoverSleep
	newProviderDoer = func(host string, _ int64) (egress.Doer, error) {
		if host == freehire.Host {
			return fhDoer, nil
		}
		return hmDoer, nil
	}
	discoverSleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { newProviderDoer, discoverSleep = oldProv, oldSleep })

	out, _ := mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer", "--providers", "freehire,himalayas", "--allow-host", "--json")
	doc := discoverJSONOf(t, out)
	if len(doc.Providers) != 2 || doc.Providers[0].Error == "" || doc.Providers[1].Error != "" {
		t.Fatalf("expected freehire error and himalayas success: %+v", doc.Providers)
	}
	if _, ok := boardIn(doc, "ab", "beta"); !ok {
		t.Errorf("expected ashby/beta from himalayas: %+v", doc.Boards)
	}
}

func TestDiscoverURLDeterministicAndActiveResolution(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")

	// Deterministic resolution works without any network or allowed_hosts.
	out, _ := mustCode(t, 0, "watchlist", "discover", "--url", "https://job-boards.eu.greenhouse.io/prolificacademicltd/jobs/1", "--json")
	var doc urlDiscoverJSON
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode json: %v\n%s", err, out)
	}
	if doc.Method != "deterministic" || len(doc.Boards) != 1 || doc.Boards[0].ATS != "gh" || doc.Boards[0].Token != "prolificacademicltd" {
		t.Fatalf("unexpected deterministic result: %+v", doc)
	}

	// Active resolution of a Workable shortlink requires --allow-host first.
	_, stderr := mustCode(t, 1, "watchlist", "discover", "--url", "https://apply.workable.com/j/ABC123", "--resolve")
	if !strings.Contains(stderr, "apply.workable.com") || !strings.Contains(stderr, "--allow-host") {
		t.Fatalf("expected allow-host refusal, got %q", stderr)
	}

	oldResolve := newResolveDoer
	newResolveDoer = func(allowed []string) (egress.Doer, error) {
		return srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			switch r.URL {
			case "https://apply.workable.com/robots.txt":
				return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}, true
			case "https://apply.workable.com/j/ABC123":
				return srctest.Reply{
					Status: 200,
					Header: http.Header{"Content-Type": {"text/html"}},
					Body:   []byte(`<html><head><link rel="canonical" href="https://apply.workable.com/acme/j/ABC123/"></head></html>`),
				}, true
			default:
				return srctest.Reply{}, false
			}
		}), nil
	}
	t.Cleanup(func() { newResolveDoer = oldResolve })

	out, _ = mustCode(t, 0, "watchlist", "discover", "--url", "https://apply.workable.com/j/ABC123", "--resolve", "--allow-host", "--json")
	doc = urlDiscoverJSON{}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode active json: %v\n%s", err, out)
	}
	if doc.Method != "active" || len(doc.Boards) != 1 || doc.Boards[0].ATS != "wk" || doc.Boards[0].Token != "acme" {
		t.Fatalf("unexpected active result: %+v", doc)
	}
}

func TestDiscoverURLPersistedHostThrottleCooldown(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	oldClock := boardsClock
	boardsClock = func() time.Time { return now }
	t.Cleanup(func() { boardsClock = oldClock })

	var doer *srctest.Doer
	oldResolve := newResolveDoer
	newResolveDoer = func(allowed []string) (egress.Doer, error) {
		return doer, nil
	}
	t.Cleanup(func() { newResolveDoer = oldResolve })

	// 1. A 429 with long Retry-After fails with rate limited and persists cooldown.json.
	doer = srctest.New(map[string]srctest.Reply{
		"https://apply.workable.com/robots.txt": {Status: 404},
		"https://apply.workable.com/j/ABC123": {
			Status: http.StatusTooManyRequests,
			Header: http.Header{"Retry-After": {"3600"}},
		},
	})
	_, stderr := mustCode(t, 1, "watchlist", "discover", "--url", "https://apply.workable.com/j/ABC123", "--resolve", "--allow-host")
	if !strings.Contains(stderr, "rate limited") {
		t.Fatalf("expected rate limited error, got %q", stderr)
	}

	cooldownPath := filepath.Join(stateDir, "hosts", "cooldown.json")
	loaded, warn := srcutil.LoadCooldowns(cooldownPath, now)
	if warn != "" {
		t.Fatalf("LoadCooldowns warning: %s", warn)
	}
	if _, ok := loaded["apply.workable.com"]; !ok {
		t.Fatalf("cooldown.json missing apply.workable.com: %+v", loaded)
	}

	// 2. A subsequent run while the host is inside its persisted cooldown makes zero requests.
	doer = srctest.New(map[string]srctest.Reply{
		"https://apply.workable.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
		"https://apply.workable.com/j/ABC123":   {Status: 200, Body: []byte("<html></html>")},
	})
	_, stderr = mustCode(t, 1, "watchlist", "discover", "--url", "https://apply.workable.com/j/ABC123", "--resolve")
	if !strings.Contains(stderr, "rate limited") {
		t.Fatalf("expected persisted cooldown refusal, got %q", stderr)
	}
	if len(doer.URLs()) != 0 {
		t.Errorf("persisted cooldown still made requests: %v", doer.URLs())
	}
}

func TestDiscoverSearchPersistedHostThrottleCooldown(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	oldClock := boardsClock
	boardsClock = func() time.Time { return now }
	t.Cleanup(func() { boardsClock = oldClock })

	var hmDoer, rkDoer *srctest.Doer
	oldProv, oldSleep := newProviderDoer, discoverSleep
	newProviderDoer = func(host string, _ int64) (egress.Doer, error) {
		switch host {
		case dhimalayas.Host:
			return hmDoer, nil
		case dremoteok.Host:
			return rkDoer, nil
		default:
			t.Fatalf("unexpected provider host %q", host)
			return nil, nil
		}
	}
	discoverSleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { newProviderDoer, discoverSleep = oldProv, oldSleep })

	// 1. A 429 with long Retry-After on himalayas.app fails with rate limited and persists cooldown.json.
	hmDoer = srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{
			Status: http.StatusTooManyRequests,
			Header: http.Header{"Retry-After": {"3600"}},
		}, true
	})
	_, stderr := mustCode(t, 1, "watchlist", "discover", "--search", "ml engineer", "--providers", "himalayas", "--allow-host")
	if !strings.Contains(stderr, "rate limited") {
		t.Fatalf("expected rate limited error, got %q", stderr)
	}

	cooldownPath := filepath.Join(stateDir, "hosts", "cooldown.json")
	loaded, warn := srcutil.LoadCooldowns(cooldownPath, now)
	if warn != "" {
		t.Fatalf("LoadCooldowns warning: %s", warn)
	}
	if _, ok := loaded[dhimalayas.Host]; !ok {
		t.Fatalf("cooldown.json missing %s: %+v", dhimalayas.Host, loaded)
	}

	// 2. A second run during cooldown makes zero requests to himalayas.app while remoteok.com still returns boards.
	hmDoer = srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: http.StatusOK, Body: []byte(`{"totalCount":0,"jobs":[]}`)}, true
	})
	rkDoer = srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: http.StatusOK, Body: []byte(`[
			{"legal": "remoteok"},
			{"id": "1", "company": "Gamma", "position": "ML Engineer", "apply_url": "https://jobs.lever.co/gamma/123"}
		]`)}, true
	})
	out, _ := mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer", "--providers", "himalayas,remoteok", "--allow-host", "--json")
	if len(hmDoer.URLs()) != 0 {
		t.Errorf("persisted cooldown still made requests to %s: %v", dhimalayas.Host, hmDoer.URLs())
	}
	doc := discoverJSONOf(t, out)
	if _, ok := boardIn(doc, "lv", "gamma"); !ok {
		t.Errorf("expected healthy provider remoteok to return lv/gamma: %+v", doc.Boards)
	}
}

func TestDiscoverProfilePersistedHostThrottleCooldown(t *testing.T) {
	cfgPath := profileSetup(t, nil)
	stateDir := filepath.Join(filepath.Dir(cfgPath), "state")
	fakeStacks(t, profileTestStacks, nil)

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	oldClock := boardsClock
	boardsClock = func() time.Time { return now }
	t.Cleanup(func() { boardsClock = oldClock })

	// Dry-run must not open or create hosts/cooldown.json.
	mustCode(t, 0, "watchlist", "discover", "--profile", "--dry-run")
	cooldownPath := filepath.Join(stateDir, "hosts", "cooldown.json")
	if _, err := os.Stat(cooldownPath); !os.IsNotExist(err) {
		t.Fatalf("dry-run should not create cooldown.json, stat err = %v", err)
	}

	// 1. A 429 with long Retry-After stops on HTTP 429 and saves freehire.me to cooldown.json.
	f1 := fakeProfileFreehire(t, func(string) srctest.Reply {
		return srctest.Reply{
			Status: http.StatusTooManyRequests,
			Header: http.Header{"Retry-After": {"3600"}},
		}
	})
	_, stderr := mustCode(t, 1, "watchlist", "discover", "--profile", "--allow-host")
	if !strings.Contains(stderr, "rate limited") {
		t.Fatalf("expected rate limited error, got %q", stderr)
	}
	if len(f1.asked()) != 1 {
		t.Fatalf("expected profile discover to stop after first 429, asked: %v", f1.asked())
	}

	loaded, warn := srcutil.LoadCooldowns(cooldownPath, now)
	if warn != "" {
		t.Fatalf("LoadCooldowns warning: %s", warn)
	}
	if _, ok := loaded[freehire.Host]; !ok {
		t.Fatalf("cooldown.json missing %s: %+v", freehire.Host, loaded)
	}

	// 2. An immediate repeat run during cooldown makes zero requests to freehire.me.
	f2 := fakeProfileFreehire(t, func(string) srctest.Reply {
		return srctest.Reply{Status: http.StatusOK, Body: fhBody(0)}
	})
	_, stderr = mustCode(t, 1, "watchlist", "discover", "--profile")
	if !strings.Contains(stderr, "rate limited") {
		t.Fatalf("expected persisted cooldown refusal, got %q", stderr)
	}
	if len(f2.asked()) != 0 {
		t.Errorf("persisted cooldown still made requests: %v", f2.asked())
	}
}

func TestDiscoverSitePersistedHostThrottleCooldown(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	oldClock := boardsClock
	boardsClock = func() time.Time { return now }
	t.Cleanup(func() { boardsClock = oldClock })

	var doer *srctest.Doer
	oldSite := newSiteDiscoverDoer
	newSiteDiscoverDoer = func(string) (egress.Doer, error) { return doer, nil }
	t.Cleanup(func() { newSiteDiscoverDoer = oldSite })

	// 1. A 429 with long Retry-After persists acme.com in hosts/cooldown.json.
	doer = srctest.New(map[string]srctest.Reply{
		"https://acme.com/robots.txt":  {Status: http.StatusNotFound},
		"https://acme.com/sitemap.xml": {Status: http.StatusNotFound},
		"https://acme.com/": {
			Status: http.StatusTooManyRequests,
			Header: http.Header{"Retry-After": {"3600"}},
		},
	})
	_, stderr := mustCode(t, 1, "watchlist", "discover", "--site", "acme.com", "--allow-host")
	if !strings.Contains(stderr, "rate limited") {
		t.Fatalf("expected rate limited error, got %q", stderr)
	}

	cooldownPath := filepath.Join(stateDir, "hosts", "cooldown.json")
	loaded, warn := srcutil.LoadCooldowns(cooldownPath, now)
	if warn != "" {
		t.Fatalf("LoadCooldowns warning: %s", warn)
	}
	if _, ok := loaded["acme.com"]; !ok {
		t.Fatalf("cooldown.json missing acme.com: %+v", loaded)
	}

	// 2. A follow-up --site run during cooldown makes zero HTTP requests.
	doer = srctest.New(map[string]srctest.Reply{
		"https://acme.com/robots.txt": {Status: http.StatusOK, Body: []byte("User-agent: *\nAllow: /\n")},
		"https://acme.com/":           {Status: http.StatusOK, Body: []byte("<html></html>")},
	})
	_, stderr = mustCode(t, 1, "watchlist", "discover", "--site", "acme.com")
	if !strings.Contains(stderr, "rate limited") {
		t.Fatalf("expected persisted cooldown refusal, got %q", stderr)
	}
	if len(doer.URLs()) != 0 {
		t.Errorf("persisted cooldown still made requests: %v", doer.URLs())
	}
}

// PR #636 round 3: the --site client must not follow redirects itself, or a
// hop to a path robots.txt disallows is requested before site.Discover can
// check it.
func TestSiteDiscoverEgressConfigFollowsNoRedirects(t *testing.T) {
	cfg := siteDiscoverEgressConfig("acme.com")
	if !cfg.NoRedirects {
		t.Fatal("siteDiscoverEgressConfig.NoRedirects = false, want true")
	}
	if !slices.Equal(cfg.AllowedHosts, []string{"acme.com"}) || cfg.MaxBodyBytes != site.MaxSitemapBytes+1 {
		t.Fatalf("siteDiscoverEgressConfig = %+v", cfg)
	}
}

func TestResolveEgressConfigAndClient(t *testing.T) {
	allowed := []string{"vanity.example"}
	cfg := resolveEgressConfig(allowed)
	if !cfg.NoRedirects {
		t.Fatal("resolveEgressConfig.NoRedirects = false, want true")
	}
	if cfg.MaxBodyBytes != site.MaxSitemapBytes+1 {
		t.Fatalf("resolveEgressConfig.MaxBodyBytes = %d, want %d", cfg.MaxBodyBytes, site.MaxSitemapBytes+1)
	}
	if !slices.Equal(cfg.AllowedHosts, allowed) {
		t.Fatalf("resolveEgressConfig.AllowedHosts = %v, want %v", cfg.AllowedHosts, allowed)
	}
	// Verify newResolveDoer builds a real egress.Client enforcing AllowedHosts.
	d, err := newResolveDoer(allowed)
	if err != nil {
		t.Fatalf("newResolveDoer: %v", err)
	}
	req, err := http.NewRequest(http.MethodGet, "https://other.example/robots.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Do(context.Background(), req); !errors.Is(err, egress.ErrNotAllowed) {
		t.Fatalf("real newResolveDoer disallowed host err = %v, want egress.ErrNotAllowed", err)
	}
}

type cappedBodyDoer struct {
	base     egress.Doer
	maxBytes int64
}

func (c *cappedBodyDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	resp, err := c.base.Do(ctx, req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	resp.Body = &testLimitedReadCloser{rc: resp.Body, remaining: c.maxBytes}
	return resp, nil
}

type testLimitedReadCloser struct {
	rc        io.ReadCloser
	remaining int64
	over      bool
}

func (b *testLimitedReadCloser) Read(p []byte) (int, error) {
	if b.over {
		return 0, egress.ErrBodyTooLarge
	}
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining <= 0 {
		var one [1]byte
		n, err := b.rc.Read(one[:])
		if n > 0 {
			b.over = true
			return 0, egress.ErrBodyTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.rc.Read(p)
	b.remaining -= int64(n)
	return n, err
}

func (b *testLimitedReadCloser) Close() error { return b.rc.Close() }

func TestDiscoverURLResolveRedirectsLargeSitemapAndHTMLCap(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")

	largeSitemap := fmt.Sprintf(
		`<?xml version="1.0" encoding="UTF-8"?><urlset><!-- %s --><url><loc>https://jobs.ashbyhq.com/vanity-co/99</loc></url></urlset>`,
		strings.Repeat("x", 3<<20),
	)
	oversizedHTML := []byte("<html><body>" + strings.Repeat("a", int(resolve.MaxBodyBytes)+1024) + "</body></html>")

	oldResolve := newResolveDoer
	newResolveDoer = func(allowed []string) (egress.Doer, error) {
		cfg := resolveEgressConfig(allowed)
		base := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			switch r.URL {
			case "https://vanity.example/robots.txt":
				return srctest.Reply{Status: http.StatusMovedPermanently, Header: http.Header{"Location": {"/static/robots.txt"}}}, true
			case "https://vanity.example/static/robots.txt":
				return srctest.Reply{Status: http.StatusOK, Body: []byte("User-agent: *\nAllow: /\n")}, true
			case "https://vanity.example/careers":
				return srctest.Reply{Status: http.StatusPermanentRedirect, Header: http.Header{"Location": {"/careers/"}}}, true
			case "https://vanity.example/careers/":
				return srctest.Reply{
					Status: http.StatusOK,
					Header: http.Header{"Content-Type": {"text/html"}},
					Body:   []byte(`<html><head><title>Vanity Co</title></head><body>See roles</body></html>`),
				}, true
			case "https://vanity.example/sitemap.xml":
				return srctest.Reply{Status: http.StatusFound, Header: http.Header{"Location": {"/sitemaps/jobs.xml"}}}, true
			case "https://vanity.example/sitemaps/jobs.xml":
				return srctest.Reply{
					Status: http.StatusOK,
					Header: http.Header{"Content-Type": {"application/xml"}},
					Body:   []byte(largeSitemap),
				}, true
			case "https://vanity.example/":
				return srctest.Reply{Status: http.StatusTemporaryRedirect, Header: http.Header{"Location": {"/home"}}}, true
			case "https://vanity.example/home":
				return srctest.Reply{
					Status: http.StatusOK,
					Header: http.Header{"Content-Type": {"text/html"}},
					Body:   []byte(`<html><head><title>Vanity Co</title></head><body>Home</body></html>`),
				}, true
			case "https://vanity.example/huge":
				return srctest.Reply{
					Status: http.StatusOK,
					Header: http.Header{"Content-Type": {"text/html"}},
					Body:   oversizedHTML,
				}, true
			default:
				return srctest.Reply{}, false
			}
		})
		return &cappedBodyDoer{base: base, maxBytes: cfg.MaxBodyBytes}, nil
	}
	t.Cleanup(func() { newResolveDoer = oldResolve })

	// 1. Redirected robots + redirected vanity page + fallback 3 MiB sitemap succeeds.
	out, _ := mustCode(t, 0, "watchlist", "discover", "--url", "https://vanity.example/careers", "--resolve", "--allow-host", "--json")
	var doc urlDiscoverJSON
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode json: %v\n%s", err, out)
	}
	if doc.Method != "site" || len(doc.Boards) != 1 || doc.Boards[0].ATS != "ab" || doc.Boards[0].Token != "vanity-co" {
		t.Fatalf("unexpected resolve result: %+v", doc)
	}

	// 2. HTML page over 2 MiB is still rejected by resolve.fetchURL despite 8 MiB + 1 client cap.
	_, stderr := mustCode(t, 1, "watchlist", "discover", "--url", "https://vanity.example/huge", "--resolve")
	if !strings.Contains(stderr, "exceeds size limit") {
		t.Fatalf("expected body size limit error, got %q", stderr)
	}
}

func TestDiscoverSearchSendsHimalayasBearerTokenAndWarnsOnUnsupportedFilters(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")

	var authHeaders []string
	hmDoer := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		return srctest.Reply{Status: 200, Body: []byte(`{
			"totalCount": 1,
			"jobs": [
				{"guid": "g1", "title": "ML Engineer", "companyName": "Amazon", "applicationLink": "https://www.amazon.jobs/en/jobs/101/ml"}
			]
		}`)}, true
	})
	oldProv, oldSleep := newProviderDoer, discoverSleep
	newProviderDoer = func(host string, _ int64) (egress.Doer, error) {
		if host != dhimalayas.Host {
			t.Fatalf("unexpected host %q", host)
		}
		return hmDoer, nil
	}
	discoverSleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { newProviderDoer, discoverSleep = oldProv, oldSleep })

	// 1. With VANI_HIMALAYAS_API_KEY set, sends Bearer token and warns on --country.
	t.Setenv(himalayasAPIKeyEnv, "hml_cli_test_token")
	out, stderr := mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer", "--providers", "himalayas", "--country", "US", "--allow-host", "--json")
	if len(authHeaders) != 1 || authHeaders[0] != "Bearer hml_cli_test_token" {
		t.Fatalf("authHeaders = %v, want [Bearer hml_cli_test_token]", authHeaders)
	}
	if !strings.Contains(stderr, "--country") || !strings.Contains(stderr, "himalayas") {
		t.Errorf("expected unsupported filter warning on stderr, got %q", stderr)
	}
	doc := discoverJSONOf(t, out)
	if az, ok := boardIn(doc, "az", "amazon"); !ok || az.Search != "ml engineer" {
		t.Errorf("expected amazon board with search, got %+v", doc.Boards)
	}

	// 2. Without VANI_HIMALAYAS_API_KEY, falls back to keyless (no Authorization header).
	t.Setenv(himalayasAPIKeyEnv, "")
	authHeaders = nil
	mustCode(t, 0, "watchlist", "discover", "--search", "ml engineer", "--providers", "himalayas", "--json")
	if len(authHeaders) != 1 || authHeaders[0] != "" {
		t.Errorf("keyless authHeaders = %v, want empty", authHeaders)
	}
}

func TestDiscoverURLCanonicalWWWAndATSRedirect(t *testing.T) {
	makeAllowlistDoer := func(allowed []string, replies map[string]srctest.Reply, requested *[]string) egress.Doer {
		return srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			u, _ := url.Parse(r.URL)
			host := strings.ToLower(u.Hostname())
			if !egress.AllowsHost(allowed, host) {
				return srctest.Reply{Err: egress.ErrNotAllowed}, true
			}
			*requested = append(*requested, r.URL)
			rep, ok := replies[r.URL]
			return rep, ok
		})
	}

	t.Run("apex to www to ATS with --allow-host persists www and sets Domain", func(t *testing.T) {
		cfgPath, _ := setup(t)
		mustCode(t, 0, "init")

		replies := map[string]srctest.Reply{
			"https://acme.com/robots.txt":     {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://www.acme.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://acme.com/careers": {
				Status: http.StatusMovedPermanently,
				Header: http.Header{"Location": {"https://www.acme.com/careers"}},
			},
			"https://www.acme.com/careers": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"https://boards.greenhouse.io/acme"}},
			},
		}
		var requested []string
		oldResolve := newResolveDoer
		newResolveDoer = func(allowed []string) (egress.Doer, error) {
			return makeAllowlistDoer(allowed, replies, &requested), nil
		}
		t.Cleanup(func() { newResolveDoer = oldResolve })

		out, stderr := mustCode(t, 0, "watchlist", "discover", "--url", "https://acme.com/careers", "--resolve", "--allow-host", "--json")
		if !strings.Contains(stderr, "added www.acme.com to allowed_hosts") {
			t.Errorf("stderr = %q, want added www.acme.com notice", stderr)
		}
		var doc urlDiscoverJSON
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("decode json: %v\n%s", err, out)
		}
		if doc.InputURL != "https://acme.com/careers" || doc.FinalURL != "https://boards.greenhouse.io/acme" {
			t.Fatalf("unexpected URLs: %+v", doc)
		}
		if len(doc.Boards) != 1 || doc.Boards[0].ATS != "gh" || doc.Boards[0].Token != "acme" || doc.Boards[0].Domain != "www.acme.com" {
			t.Fatalf("unexpected boards: %+v", doc.Boards)
		}
		if !strings.Contains(doc.Boards[0].AddCommand, "--domain www.acme.com") {
			t.Errorf("AddCommand = %q, want --domain www.acme.com", doc.Boards[0].AddCommand)
		}
		cfg := watchlistOf(t, cfgPath)
		if !slices.Contains(cfg.AllowedHosts, "www.acme.com") {
			t.Errorf("allowed_hosts = %v, want www.acme.com persisted", cfg.AllowedHosts)
		}
		for _, u := range requested {
			if strings.Contains(u, "greenhouse.io") {
				t.Errorf("contacted ATS host: %v", requested)
			}
		}
	})

	t.Run("robots.txt apex to www redirect with --allow-host re-roots and resolves", func(t *testing.T) {
		cfgPath, _ := setup(t)
		mustCode(t, 0, "init")

		replies := map[string]srctest.Reply{
			"https://acme.com/robots.txt": {
				Status: http.StatusMovedPermanently,
				Header: http.Header{"Location": {"https://www.acme.com/robots.txt"}},
			},
			"https://www.acme.com/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://www.acme.com/careers": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"https://jobs.lever.co/acme"}},
			},
		}
		var requested []string
		oldResolve := newResolveDoer
		newResolveDoer = func(allowed []string) (egress.Doer, error) {
			return makeAllowlistDoer(allowed, replies, &requested), nil
		}
		t.Cleanup(func() { newResolveDoer = oldResolve })

		out, _ := mustCode(t, 0, "watchlist", "discover", "--url", "https://acme.com/careers", "--resolve", "--allow-host", "--json")
		var doc urlDiscoverJSON
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("decode json: %v\n%s", err, out)
		}
		if len(doc.Boards) != 1 || doc.Boards[0].ATS != "lv" || doc.Boards[0].Token != "acme" || doc.Boards[0].Domain != "www.acme.com" {
			t.Fatalf("unexpected boards: %+v", doc.Boards)
		}
		if !slices.Contains(watchlistOf(t, cfgPath).AllowedHosts, "www.acme.com") {
			t.Errorf("allowed_hosts missing www.acme.com")
		}
	})

	t.Run("robots.txt redirect to another policy path keeps the requested page", func(t *testing.T) {
		cfgPath, _ := setup(t)
		mustCode(t, 0, "init")

		replies := map[string]srctest.Reply{
			"https://acme.com/robots.txt": {
				Status: http.StatusMovedPermanently,
				Header: http.Header{"Location": {"https://www.acme.com/static/robots.txt"}},
			},
			"https://www.acme.com/robots.txt":        {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://www.acme.com/static/robots.txt": {Status: 200, Body: []byte("User-agent: *\nAllow: /\n")},
			"https://www.acme.com/careers?x=1": {
				Status: http.StatusFound,
				Header: http.Header{"Location": {"https://jobs.lever.co/acme"}},
			},
		}
		var requested []string
		oldResolve := newResolveDoer
		newResolveDoer = func(allowed []string) (egress.Doer, error) {
			return makeAllowlistDoer(allowed, replies, &requested), nil
		}
		t.Cleanup(func() { newResolveDoer = oldResolve })

		out, _ := mustCode(t, 0, "watchlist", "discover", "--url", "https://acme.com/careers?x=1", "--resolve", "--allow-host", "--json")
		var doc urlDiscoverJSON
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("decode json: %v\n%s", err, out)
		}
		if len(doc.Boards) != 1 || doc.Boards[0].ATS != "lv" || doc.Boards[0].Token != "acme" {
			t.Fatalf("unexpected boards: %+v (requested %v)", doc.Boards, requested)
		}
		if !slices.Contains(requested, "https://www.acme.com/careers?x=1") {
			t.Errorf("requested = %v, want the original page on www.acme.com", requested)
		}
		if !slices.Contains(watchlistOf(t, cfgPath).AllowedHosts, "www.acme.com") {
			t.Errorf("allowed_hosts missing www.acme.com")
		}
	})

	t.Run("without --allow-host fails closed on unallowed www redirect", func(t *testing.T) {
		cfgPath, _ := setup(t)
		mustCode(t, 0, "init")
		cfg := watchlistOf(t, cfgPath)
		cfg.AllowedHosts = append(cfg.AllowedHosts, "acme.com")
		writeConfig(t, cfgPath, cfg)

		replies := map[string]srctest.Reply{
			"https://acme.com/robots.txt": {Status: 404},
			"https://acme.com/careers": {
				Status: http.StatusMovedPermanently,
				Header: http.Header{"Location": {"https://www.acme.com/careers"}},
			},
		}
		var requested []string
		oldResolve := newResolveDoer
		newResolveDoer = func(allowed []string) (egress.Doer, error) {
			return makeAllowlistDoer(allowed, replies, &requested), nil
		}
		t.Cleanup(func() { newResolveDoer = oldResolve })

		_, stderr := mustCode(t, 1, "watchlist", "discover", "--url", "https://acme.com/careers", "--resolve")
		if !strings.Contains(stderr, "www.acme.com") || !strings.Contains(stderr, "--allow-host") {
			t.Errorf("stderr = %q, want www.acme.com and --allow-host", stderr)
		}
		for _, u := range requested {
			if strings.Contains(u, "www.acme.com") {
				t.Errorf("contacted unallowed www.acme.com: %v", requested)
			}
		}
		if slices.Contains(watchlistOf(t, cfgPath).AllowedHosts, "www.acme.com") {
			t.Errorf("modified allowed_hosts without --allow-host")
		}
	})

	t.Run("never auto-allows non-www off-host redirects", func(t *testing.T) {
		for _, target := range []string{"careers.acme.com", "other.example"} {
			t.Run(target, func(t *testing.T) {
				cfgPath, _ := setup(t)
				mustCode(t, 0, "init")

				replies := map[string]srctest.Reply{
					"https://acme.com/robots.txt": {Status: 404},
					"https://acme.com/careers": {
						Status: http.StatusMovedPermanently,
						Header: http.Header{"Location": {"https://" + target + "/careers"}},
					},
				}
				var requested []string
				oldResolve := newResolveDoer
				newResolveDoer = func(allowed []string) (egress.Doer, error) {
					return makeAllowlistDoer(allowed, replies, &requested), nil
				}
				t.Cleanup(func() { newResolveDoer = oldResolve })

				_, _ = mustCode(t, 1, "watchlist", "discover", "--url", "https://acme.com/careers", "--resolve", "--allow-host")
				for _, u := range requested {
					if strings.Contains(u, target) {
						t.Errorf("contacted non-www target %s: %v", target, requested)
					}
				}
				if slices.Contains(watchlistOf(t, cfgPath).AllowedHosts, target) {
					t.Errorf("auto-allowed non-www target %s", target)
				}
			})
		}
	})
}
