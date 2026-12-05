package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// findCase is one synthetic posting of the find fixture.
type findCase struct {
	key, company, url, apply, desc string
	status                         posting.Status
}

// findFixtureCases claim pages on every matching tier, on url and on
// apply_url, alone and shared (ambiguous), across three companies and a
// posting with no company. All text is synthetic.
var findFixtureCases = []findCase{
	{key: "gh:acme:1", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/1", desc: "Go services on Kubernetes."},
	{key: "gh:acme:2", company: "Acme", url: "https://jobs.lever.co/acme/uuid-2", apply: "https://jobs.lever.co/acme/uuid-2/apply", desc: "Rust storage engine."},
	{key: "gh:acme:3", company: "Acme", url: "https://jobs.ashbyhq.com/acme/uuid-3/application", desc: "Platform tooling in Go."},
	{key: "wd:acme:4", company: "Acme", url: "https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Engineer_JR4",
		apply: "https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Engineer_JR4/apply", desc: "Kubernetes operators."},
	{key: "gh:acme:5", company: "Acme", url: "https://careers.example.com/jobs?gh_jid=55", desc: "Shared page one."},
	{key: "gh:beta:5", company: "Beta", url: "https://careers.example.com/jobs?gh_jid=55", desc: "Shared page two."},
	{key: "gh:beta:6", company: "Beta", url: "https://careers.example.com/open/6", apply: "https://careers.example.com/open/6-apply", desc: "Shared apply one."},
	{key: "gh:gamma:7", company: "Gamma", url: "https://careers.example.com/open/7", apply: "https://careers.example.com/open/6-apply", desc: "Shared apply two."},
	{key: "gh:beta:8", company: "Beta", url: "https://careers.example.com/open/8", desc: "Terraform and go every day."},
	{key: "gh:gamma:8dup", company: "Gamma", url: "https://careers.example.com/open/8", desc: "A duplicate.", status: posting.Duplicate},
	{key: "wd:beta:9", company: "Beta", url: "https://beta.wd1.myworkdayjobs.com/careers/job/Austin/Engineer_JR9", desc: "Fold one."},
	{key: "wd:gamma:9", company: "Gamma", url: "https://beta.wd1.myworkdayjobs.com/en-US/careers/job/Remote/Engineer_JR9", desc: "Fold two."},
	{key: "lv:beta:10", company: "Beta", url: "https://jobs.lever.co/beta/same", desc: "Base one."},
	{key: "lv:gamma:10", company: "Gamma", url: "https://jobs.lever.co/beta/same/apply", desc: "Base two."},
	{key: "gh:none:11", company: "", url: "https://example.org/jobs/11", desc: "No company named."},
	{key: "gh:acme:12", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/12", desc: "We write terraform and go every day."},
}

// findFixturePages are the pages the parity tests ask about: every stored
// link, sub-pages of them, other Workday routes, and pages no posting claims.
var findFixturePages = []string{
	"https://boards.greenhouse.io/acme/jobs/1",
	"https://boards.greenhouse.io/acme/jobs/1?gh_src=x#app",
	"https://boards.greenhouse.io/acme/jobs/1/apply",
	"https://jobs.lever.co/acme/uuid-2",
	"https://jobs.lever.co/acme/uuid-2/apply",
	"https://jobs.lever.co/acme/uuid-2/application",
	"https://jobs.ashbyhq.com/acme/uuid-3/application",
	"https://jobs.ashbyhq.com/acme/uuid-3",
	"https://jobs.ashbyhq.com/acme/uuid-3/application/thanks",
	"https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Engineer_JR4",
	"https://acme.wd5.myworkdayjobs.com/careers/job/Austin/Engineer_JR4/apply",
	"https://acme.wd5.myworkdayjobs.com/en-US/careers/details/Engineer_JR4",
	"https://acme.wd5.myworkdayjobs.com/fr-FR/careers/job/Remote%2C-US/Engineer_JR4/apply/applyManually",
	"https://careers.example.com/jobs?gh_jid=55",
	"https://careers.example.com/open/6-apply",
	"https://careers.example.com/open/6",
	"https://careers.example.com/open/7",
	"https://careers.example.com/open/8",
	"https://beta.wd1.myworkdayjobs.com/de-DE/careers/details/Engineer_JR9",
	"https://beta.wd1.myworkdayjobs.com/careers/job/Austin/Engineer_JR9",
	"https://jobs.lever.co/beta/same/application",
	"https://jobs.lever.co/beta/same",
	"https://jobs.lever.co/beta/same/apply",
	"https://example.org/jobs/11",
	"https://boards.greenhouse.io/acme/jobs/12",
	"https://boards.greenhouse.io/acme/jobs/999",
	"https://acme.wd5.myworkdayjobs.com/en-US/careers/details/Engineer_JR404",
	"https://nothing.example/x",
}

func decodeJSON(t *testing.T, b []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("reply %q: %v", b, err)
	}
}

func findJSONArgs(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func serveFindID(i int) string { return fmt.Sprintf("f%d", i) }

// serveFindLine is the request line asking serve to find page.
func serveFindLine(t *testing.T, i int, page string) string {
	t.Helper()
	b, err := json.Marshal(serveRequest{ID: serveFindID(i), Op: "find", Params: findJSONArgs(t, serveArgs{Args: []string{"--url", page}})})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func findFixtureEvent(c findCase, at time.Time) ledger.Event {
	st := c.status
	if st == "" {
		st = posting.Digested
	}
	p := posting.Posting{Key: posting.Key(c.key), ATS: posting.Key(c.key).ATS(), Company: c.company, Title: "Engineer " + c.key,
		URL: c.url, ApplyURL: c.apply, Description: c.desc, SeenAt: at}
	return ledger.Event{V: ledger.SchemaVersion, At: at, Key: p.Key, Status: st, Posting: &p,
		Annotations: map[string]string{ledger.AnnTriagePrefix + "role_fit": "strong_fit",
			ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixReading: "answered"}}
}

// findFixture writes the find fixture's ledger and config, marks one posting
// applied, and returns the env and the ledger, left open for a test to append to.
func findFixture(t *testing.T) (*env, *ledger.File) {
	t.Helper()
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	fixedNow(t)
	dir := t.TempDir()
	e := &env{stateDir: filepath.Join(dir, "state"), configPath: filepath.Join(dir, "config.json"), stdout: io.Discard, stderr: io.Discard}
	cfg := config.Default()
	cfg.TargetSummary = "Platform engineering in Go and Rust."
	cfg.Exclude = config.Exclude{Descriptions: []string{"terraform and go every day"}}
	cfg.Watchlist = []sources.Board{
		{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"},
		{ATS: posting.Greenhouse, Token: "beta", Company: "Beta"},
	}
	cfg.AllowedHosts = append(cfg.AllowedHosts, "boards-api.greenhouse.io")
	if err := config.Save(e.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	l, err := ledger.Open(filepath.Join(e.stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	for i, c := range findFixtureCases {
		if err := l.Append(context.Background(), findFixtureEvent(c, jobsT0.Add(-time.Duration(i)*24*time.Hour))); err != nil {
			t.Fatal(err)
		}
	}
	runJSON(t, e, e.jobsMark, "gh:acme:2", "applied")
	runJSON(t, e, e.jobsMark, "gh:beta:6", "saved")
	return e, l
}

// One-shot find is a read: it loads the jobs checkpoint but never saves one,
// even when the ledger has grown past the save threshold since it was taken.
func TestOneShotFindSavesNoCheckpoint(t *testing.T) {
	old := jobsCheckpointAfter
	jobsCheckpointAfter = 1
	t.Cleanup(func() { jobsCheckpointAfter = old })
	e, l := findFixture(t)
	ck := filepath.Join(e.stateDir, "readmodel", "ledger.ckpt")
	runJSON(t, e, e.jobsShow, "gh:acme:1") // a view read saves one
	past := jobsT0.Add(-48 * time.Hour)
	if err := os.Chtimes(ck, past, past); err != nil {
		t.Fatalf("no checkpoint after a jobs read: %v", err)
	}
	before, err := os.Stat(ck)
	if err != nil {
		t.Fatal(err)
	}
	add := findCase{key: "gh:acme:new", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/new", desc: "Appended after the checkpoint."}
	if err := l.Append(context.Background(), findFixtureEvent(add, jobsT0)); err != nil {
		t.Fatal(err)
	}
	var got jobFindJSON
	decodeJSON(t, runJSON(t, e, e.jobsFind, "--url", add.url), &got)
	if got.Job == nil || got.Job.Key != posting.Key(add.key) {
		t.Fatalf("find did not see the appended posting: %+v", got)
	}
	after, err := os.Stat(ck)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Fatalf("one-shot find rewrote the checkpoint: %v %d -> %v %d", before.ModTime(), before.Size(), after.ModTime(), after.Size())
	}
	// Not vacuous: a view read over the same grown ledger does save.
	runJSON(t, e, e.jobsShow, "gh:acme:1")
	if st, err := os.Stat(ck); err != nil || st.ModTime().Equal(before.ModTime()) {
		t.Fatalf("a view read did not save the checkpoint either (%v), so the test proves nothing", err)
	}
}

// serve answers find with exactly the bytes one-shot `jobs find --json` prints.
func TestServeFindAnswersAsTheCommand(t *testing.T) {
	t.Run("an exclusion reads descriptions", func(t *testing.T) {
		e, _ := findFixture(t)
		serveFindsAsTheCommand(t, e)
	})
	// Without one, a find under serve reads the company's records lean, their
	// facts from the resident's store (only records it has none for are read
	// whole), as the list views do; the one-shot find reads every one whole.
	t.Run("no exclusion reads a description", func(t *testing.T) {
		e, _ := findFixture(t)
		cfg, err := e.loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		cfg.Exclude = config.Exclude{Companies: []string{"Gamma"}}
		if err := config.Save(e.configPath, cfg); err != nil {
			t.Fatal(err)
		}
		serveFindsAsTheCommand(t, e)
	})
}

// serveFindsAsTheCommand asks one server every fixture page and compares each
// reply with the command's.
func serveFindsAsTheCommand(t *testing.T, e *env) {
	t.Helper()
	var lines []string
	for i, page := range findFixturePages {
		lines = append(lines, serveFindLine(t, i, page))
	}
	got, _ := jobsServeOnce(t, e, lines...)
	seen := map[string]int{}
	for i, page := range findFixturePages {
		r := got[serveFindID(i)]
		want := cliReply(t, e, (*env).jobsFind, "--url", page)
		if !r.OK || string(r.Result) != want {
			t.Errorf("%s:\nserve: %+v %s\nfind:  %s", page, r.Error, r.Result, want)
		}
		var out jobFindJSON
		decodeJSON(t, r.Result, &out)
		switch {
		case out.Ambiguous:
			seen["ambiguous"]++
		case out.Job == nil:
			seen["none"]++
		case out.Job.Row == nil:
			t.Errorf("%s: matched with no row: %s", page, r.Result)
		default:
			seen[out.Job.MatchedOn]++
			if out.Job.Status == posting.Dropped {
				seen["excluded"]++
			}
			if out.Job.Company == "" {
				seen["no company"]++
			}
			if out.Job.Mark != "" {
				seen["marked"]++
			}
		}
	}
	for _, k := range []string{matchedURL, matchedApplyURL, matchedBase, matchedPosting, "ambiguous", "none", "excluded", "no company", "marked"} {
		if seen[k] == 0 {
			t.Errorf("no page answered %q, so parity is not shown for it (%v)", k, seen)
		}
	}
}

// Serve find equals one-shot find for every posting of the row-scope
// fixtures: one where an exclusion that reads descriptions drops postings and
// marks change the company context, and one with postings that name no
// company (whose row learns from every record).
func TestServeFindAnswersAsTheCommandOnTheRowScopeFixtures(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) (*env, ledger.Snapshot){"scoped": scopedFixtureEnv, "adv": advScopedEnv} {
		t.Run(name, func(t *testing.T) {
			e, snap := mk(t)
			for _, i := range []int{1, 3, len(snap.Records) - 1} {
				runJSON(t, e, e.jobsMark, string(snap.Records[i].Key), []string{"saved", "applied", "hidden"}[i%3])
			}
			res, err := e.openJobsResident()
			if err != nil {
				t.Fatal(err)
			}
			defer res.Close()
			s := newJobsServer(e, res, io.Discard)
			for _, r := range snap.Records {
				resp := s.runOp("f", serveOps["find"], []string{"--url", r.Posting.URL})
				want := cliReply(t, e, (*env).jobsFind, "--url", r.Posting.URL)
				if !resp.OK || string(resp.Result) != want {
					t.Errorf("%s:\nserve: %+v %s\nfind:  %s", r.Key, resp.Error, resp.Result, want)
				}
			}
			if res.findBuilds != 1 {
				t.Errorf("%d find views built for one unchanged ledger, want 1", res.findBuilds)
			}
		})
	}
}

// The find view is built once per generation: not again while the ledger is
// unchanged, and again once it grows, so a posting appended after a find is
// found by the next. A mark written after a find shows in the next find
// (marks are read per find); neither waits for anything.
func TestServeFindFollowsTheLedgerAndTheMarks(t *testing.T) {
	e, l := findFixture(t)
	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	clk := &fakeClock{t: jobsT0}
	res.clock = clk.now
	s := newJobsServer(e, res, io.Discard)
	find := func(page string) jobFindJSON {
		t.Helper()
		resp := s.runOp("f", serveOps["find"], []string{"--url", page})
		if !resp.OK {
			t.Fatalf("%s: %+v", page, resp.Error)
		}
		if want := cliReply(t, e, (*env).jobsFind, "--url", page); string(resp.Result) != want {
			t.Fatalf("%s:\nserve: %s\nfind:  %s", page, resp.Result, want)
		}
		var out jobFindJSON
		decodeJSON(t, resp.Result, &out)
		return out
	}
	const page = "https://boards.greenhouse.io/acme/jobs/1"
	if out := find(page); out.Job == nil || out.Job.Mark != "" {
		t.Fatalf("first find: %+v", out.Job)
	}
	find("https://nothing.example/x")
	find(page)
	if res.findBuilds != 1 {
		t.Fatalf("%d find views built while nothing changed, want 1", res.findBuilds)
	}
	runJSON(t, e, e.jobsMark, "gh:acme:1", "applied")
	if out := find(page); out.Job == nil || out.Job.Mark != marks.Applied {
		t.Fatalf("a mark made after the first find does not show: %+v", out.Job)
	}
	if res.findBuilds != 1 {
		t.Fatalf("a mark rebuilt the find view (%d builds): it reads no mark", res.findBuilds)
	}
	add := findCase{key: "gh:acme:late", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/late", desc: "Appended after the first find."}
	if err := l.Append(context.Background(), findFixtureEvent(add, jobsT0)); err != nil {
		t.Fatal(err)
	}
	clk.add(findStaleMax + time.Second) // TestServeFindAnswersByTheViewsAge covers the finds before
	out := find(add.url)
	if out.Job == nil || out.Job.Key != posting.Key(add.key) || out.Records != len(findFixtureCases)+1 {
		t.Fatalf("a posting appended after the first find is not found: %+v", out)
	}
	if res.findBuilds != 2 {
		t.Fatalf("%d find views built after one append, want 2", res.findBuilds)
	}
	// An event that changes a posting's links moves it in the next find.
	moved := findFixtureCases[0]
	moved.url = "https://boards.greenhouse.io/acme/jobs/1-moved"
	if err := l.Append(context.Background(), findFixtureEvent(moved, jobsT0)); err != nil {
		t.Fatal(err)
	}
	clk.add(findStaleMax + time.Second)
	if out := find(page); out.Job != nil || out.Matches != 0 {
		t.Fatalf("the old link still finds the moved posting: %+v", out)
	}
	if out := find(moved.url); out.Job == nil || out.Job.Key != posting.Key(moved.key) {
		t.Fatalf("the new link does not find it: %+v", out)
	}
	if res.findBuilds != 3 {
		t.Fatalf("%d find views built after two appends, want 3", res.findBuilds)
	}
	// A config edit (an exclusion) shows in the next find, with no rebuild:
	// the config is read per find.
	const excluded = "https://jobs.ashbyhq.com/acme/uuid-3/application"
	if out := find(excluded); out.Job == nil || out.Job.Status != posting.Digested {
		t.Fatalf("before the exclusion: %+v", out.Job)
	}
	cfg, err := e.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Exclude.Descriptions = append(cfg.Exclude.Descriptions, "platform tooling")
	if err := config.Save(e.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	if out := find(excluded); out.Job == nil || out.Job.Status != posting.Dropped {
		t.Fatalf("an exclusion added after a find does not show: %+v", out.Job)
	}
	if res.findBuilds != 3 {
		t.Fatalf("a config edit rebuilt the find view (%d builds): it reads no config", res.findBuilds)
	}
}

// Finds share one resident with the views (list, stats, show), whose kept
// lookups, groups, manual readings and Blends a find's row insight reads: in
// any order and at once (run with -race), every reply is the command's, and
// a find does not replace the Blends a list kept (its insight files them
// under the same key, and ranks its one row at index -1, never reading them).
func TestServeFindAmongTheViews(t *testing.T) {
	e, _ := findFixture(t)
	type ask struct {
		op   string
		args []string
	}
	asks := []ask{
		{"list", []string{"--view", "all"}},
		{"find", []string{"--url", findFixturePages[0]}},
		{"list", []string{"--view", "all"}},
		{"show", []string{"gh:acme:1"}},
		{"find", []string{"--url", "https://jobs.lever.co/acme/uuid-2/apply"}},
		{"find", []string{"--url", "https://example.org/jobs/11"}},
		{"stats", []string{"--view", "new"}},
		{"list", []string{"--view", "new", "--sort", "company"}},
		{"find", []string{"--url", "https://nothing.example/x"}},
	}
	want := make([]string, len(asks))
	for i, a := range asks {
		want[i] = cliReply(t, e, serveOps[a.op], a.args...)
	}
	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	s := newJobsServer(e, res, io.Discard)
	var missesAfterList int64
	for i, a := range asks {
		r := s.runOp("seq", serveOps[a.op], a.args)
		if !r.OK || string(r.Result) != want[i] {
			t.Fatalf("%s %v: %+v\nserve: %s\ncmd:   %s", a.op, a.args, r.Error, r.Result, want[i])
		}
		switch i {
		case 0:
			missesAfterList = res.blends.misses.Load()
		case 2:
			if m := res.blends.misses.Load(); m != missesAfterList {
				t.Errorf("the list after a find computed %d Blends again: the find replaced the kept ones", m-missesAfterList)
			}
		}
	}
	var wg sync.WaitGroup
	errs := make(chan string, 3*len(asks))
	for round := range 3 {
		for i, a := range asks {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := s.runOp(fmt.Sprintf("%d-%d", round, i), serveOps[a.op], a.args)
				if !r.OK || string(r.Result) != want[i] {
					errs <- fmt.Sprintf("%s %v: %+v %s", a.op, a.args, r.Error, firstDiff(string(r.Result), want[i]))
				}
			}()
		}
		wg.Wait()
	}
	close(errs)
	for m := range errs {
		t.Error(m)
	}
}

// Page text is untrusted: an empty, oversized or malformed URL is refused as
// a bad request (the command's usage error), and the session lives on.
func TestServeFindRefusesBadURLs(t *testing.T) {
	e, _ := findFixture(t)
	bad := []string{"", "   ", "javascript:alert(1)", "file:///etc/passwd", "/relative", "https://example.com/a b",
		"https://example.com/a\x1b[2J", "https://example.com/" + strings.Repeat("a", joburl.MaxBytes), "http://[::1", "https:///no-host"}
	var lines []string
	for i, u := range bad {
		lines = append(lines, serveFindLine(t, i, u))
	}
	lines = append(lines, serveFindLine(t, len(bad), findFixturePages[0]))
	got, _ := jobsServeOnce(t, e, lines...)
	for i, u := range bad {
		r := got[serveFindID(i)]
		if r.OK || r.Error == nil || r.Error.Code != serveErrBadRequest {
			t.Errorf("%.40q: %+v", u, r)
		}
		if r.Error != nil && strings.Contains(r.Error.Message, strings.Repeat("a", 100)) {
			t.Errorf("an oversized URL was echoed back")
		}
	}
	if r := got[serveFindID(len(bad))]; !r.OK {
		t.Fatalf("the session did not answer a good find after bad ones: %+v", r)
	}
}

// Concurrent finds on one resident each answer as the command does (run with
// -race): the find view is shared, and each find's row is its own copy.
func TestServeConcurrentFinds(t *testing.T) {
	e, _ := findFixture(t)
	want := map[string]string{}
	for _, p := range findFixturePages {
		want[p] = cliReply(t, e, (*env).jobsFind, "--url", p)
	}
	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	s := newJobsServer(e, res, io.Discard)
	var wg sync.WaitGroup
	errs := make(chan string, 8*len(findFixturePages))
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range findFixturePages {
				p := findFixturePages[(i+g)%len(findFixturePages)]
				r := s.runOp("c", serveOps["find"], []string{"--url", p})
				if !r.OK || string(r.Result) != want[p] {
					errs <- fmt.Sprintf("%s: %+v %s", p, r.Error, r.Result)
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for m := range errs {
		t.Error(m)
	}
	if res.findBuilds != 1 {
		t.Errorf("%d find views built by concurrent finds of one generation, want 1", res.findBuilds)
	}
}

// Finds while the Reader advances (new postings, and annotation events for
// the posting being found) each answer from one generation, never fail, and
// share nothing an Advance writes (run with -race: one find's Advance runs
// while another finishes the row it copied). Once the writes stop, the answer
// is the command's.
func TestServeFindWhileTheReaderAdvances(t *testing.T) {
	e, l := findFixture(t)
	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	// Every reading of the clock is past findRefreshAfter, so each find starts
	// a background refresh or finds one running, and finds arriving while one
	// runs long enough pass findStaleMax and wait for it.
	clk := &fakeClock{t: jobsT0, step: findRefreshAfter + time.Second}
	res.clock = clk.now
	s := newJobsServer(e, res, io.Discard)
	const page = "https://boards.greenhouse.io/acme/jobs/1"
	// One find before the writes, so the view is built before them however
	// fast they run.
	if r := s.runOp("w", serveOps["find"], []string{"--url", page}); !r.OK {
		t.Fatalf("before the writes: %+v", r.Error)
	}
	done := make(chan struct{})
	writeErr := make(chan error, 1)
	go func() {
		defer close(done)
		for i := range 40 {
			ev := ledger.Event{V: ledger.SchemaVersion, At: jobsT0.Add(time.Duration(i) * time.Minute), Key: "gh:acme:1", Status: posting.Digested,
				Annotations: map[string]string{ledger.AnnTriagePrefix + "role_fit": []string{"strong_fit", "partial_fit"}[i%2], "note": fmt.Sprint(i)}}
			if i%5 == 0 {
				c := findCase{key: fmt.Sprintf("gh:acme:w%02d", i), company: "Acme", url: fmt.Sprintf("https://boards.greenhouse.io/acme/jobs/w%02d", i), desc: "Written during finds."}
				ev = findFixtureEvent(c, jobsT0)
			}
			if err := l.Append(context.Background(), ev); err != nil {
				writeErr <- err
				return
			}
		}
	}()
	// Several finders, so one find's Advance runs while another reads the
	// row it copied from the generation before.
	var wg sync.WaitGroup
	var mu sync.Mutex
	n := 0
	var failed []string
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-done:
					if i >= 5 {
						return
					}
				default:
				}
				r := s.runOp("w", serveOps["find"], []string{"--url", page})
				var out jobFindJSON
				mu.Lock()
				n++
				if !r.OK || json.Unmarshal(r.Result, &out) != nil || out.Job == nil || out.Job.Key != "gh:acme:1" || out.Job.Row == nil {
					failed = append(failed, fmt.Sprintf("%+v %s", r.Error, r.Result))
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	for _, f := range failed {
		t.Errorf("a find during writes: %s", f)
	}
	select {
	case err := <-writeErr:
		t.Fatal(err)
	default:
	}
	r := s.runOp("w", serveOps["find"], []string{"--url", page, "--fresh"})
	if want := cliReply(t, e, (*env).jobsFind, "--url", page); !r.OK || string(r.Result) != want {
		t.Fatalf("after the writes:\nserve: %s\nfind:  %s", r.Result, want)
	}
	if _, builds := counts(res); builds < 2 {
		t.Fatalf("the find view was never rebuilt during %d finds over 40 writes", n)
	}
}

// A find-only resident sets its heap limit after its first find; a first view
// still sets it again (its heap is the larger), and nothing sets it after that.
func TestServeLimitAfterTheFirstFind(t *testing.T) {
	e, _ := findFixture(t)
	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	s := newJobsServer(e, res, io.Discard)
	n := 0
	s.limit = func() { n++ }
	run := func(op string, args ...string) {
		t.Helper()
		call := &serveCall{id: op, done: make(chan struct{})}
		s.mu.Lock()
		s.running++
		s.mu.Unlock()
		s.pending.Add(1)
		s.compute(call, op, serveOps[op], serveArgs{Args: args})
	}
	run("find", "--url", "")
	if n != 0 {
		t.Fatal("a refused find set the limit")
	}
	run("find", "--url", findFixturePages[0])
	if n != 1 {
		t.Fatalf("a find-only resident set the limit %d times, want once", n)
	}
	run("find", "--url", findFixturePages[1])
	if n != 1 {
		t.Fatalf("a second find set the limit again (%d)", n)
	}
	run("list", "--view", "new")
	if n != 2 {
		t.Fatalf("the first view did not set the limit after the find's (%d)", n)
	}
	run("find", "--url", findFixturePages[0])
	run("stats", "--view", "new")
	if n != 2 {
		t.Fatalf("the limit was set %d times, want twice", n)
	}
}
