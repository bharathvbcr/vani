package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/inbox"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
	"github.com/bharathvbcr/Vani/internal/track"
)

type ij = map[string]any

// No ingest test may reach a Workday or careers-page host: a test that saves a
// Workday or careers-page search installs its own answer with stubWorkdaySize
// or stubPageRobots, and one that forgets fails here.
func init() {
	checkWorkdaySize = func(_ context.Context, b sources.Board) error {
		return fmt.Errorf("test reached the network for %s", b.Token)
	}
	checkPageRobots = func(_ context.Context, host, path string) (bool, error) {
		return false, fmt.Errorf("test reached the network for %s%s", host, path)
	}
}

// stubWorkdaySize makes the Workday size check answer err, and counts its calls.
func stubWorkdaySize(t *testing.T, err error) *[]sources.Board {
	t.Helper()
	old := checkWorkdaySize
	t.Cleanup(func() { checkWorkdaySize = old })
	var asked []sources.Board
	checkWorkdaySize = func(_ context.Context, b sources.Board) error {
		asked = append(asked, b)
		return err
	}
	return &asked
}

// stubPageRobots makes the page robots.txt check answer (allowed, err), and
// records the host+path pairs asked for.
func stubPageRobots(t *testing.T, allowed bool, err error) *[]string {
	t.Helper()
	old := checkPageRobots
	t.Cleanup(func() { checkPageRobots = old })
	var asked []string
	checkPageRobots = func(_ context.Context, host, path string) (bool, error) {
		asked = append(asked, host+path)
		return allowed, err
	}
	return &asked
}

func ingestJobs(host string, n int) []ij {
	var out []ij
	for i := 1; i <= n; i++ {
		out = append(out, ij{"title": fmt.Sprintf("Engineer %d", i), "company": "Acme", "location": "Remote",
			"url": fmt.Sprintf("https://%s/careers/jobs/%d", host, i)})
	}
	return out
}

func ingestPayload(t *testing.T, page string, save bool, jobs []ij) string {
	t.Helper()
	b, err := json.Marshal(ij{"page": ij{"url": page, "title": "Jobs at Acme"}, "save_search": save, "jobs": jobs})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ingestCLI runs `vani jobs ingest --json` with payload on stdin.
func ingestCLI(t *testing.T, want int, payload string) (out ingestJSON, stdout, stderr string) {
	t.Helper()
	old := ingestInput
	t.Cleanup(func() { ingestInput = old })
	ingestInput = strings.NewReader(payload)
	stdout, stderr = mustCode(t, want, "jobs", "ingest", "--json")
	if want == 0 {
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatalf("stdout is not the contract's JSON: %v\n%s", err, stdout)
		}
	}
	return out, stdout, stderr
}

func ledgerRecords(t *testing.T, stateDir string) []ledger.Record {
	t.Helper()
	snap, err := ledger.ReadSnapshot(filepath.Join(stateDir, "ledger"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return snap.Records
}

func spooled(t *testing.T, stateDir string) int {
	t.Helper()
	n, err := inbox.Pending(filepath.Join(stateDir, inbox.Dir))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func watchlistOf(t *testing.T, cfgPath string) config.Config {
	t.Helper()
	cfg, _, err := config.LoadWithDeprecations(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestIngestFoldsWhenLedgerIsFree(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	jobs := ingestJobs("careers.acme.com", 3)
	jobs = append(jobs, ij{"title": "", "url": "https://careers.acme.com/careers/jobs/9"})               // rejected
	jobs = append(jobs, ij{"title": "dup", "url": "https://CAREERS.acme.com/careers/jobs/1/?utm_x=1#f"}) // duplicate of #1
	out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/careers/search?q=eng", false, jobs))
	if out.Queued != 3 || out.Duplicates != 1 || len(out.Rejected) != 1 || out.Rejected[0].Index != 3 {
		t.Fatalf("output %+v", out)
	}
	if out.Search.Status != searchNotRequested || out.Analysis != analysisNextRun {
		t.Fatalf("search %+v, analysis %q", out.Search, out.Analysis)
	}
	recs := ledgerRecords(t, stateDir)
	if len(recs) != 3 {
		t.Fatalf("%d records, want 3", len(recs))
	}
	for _, r := range recs {
		if r.Status != posting.Live || !strings.HasPrefix(string(r.Key), "pg:careers-acme-com-scrape:") || r.Posting.Company != "Acme" {
			t.Errorf("record %s %s %+v", r.Key, r.Status, r.Posting)
		}
	}
	if n := spooled(t, stateDir); n != 0 {
		t.Errorf("%d files left in the inbox after the drain", n)
	}

	// The same page again: idempotent.
	out, _, _ = ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/careers/search?q=eng", false, jobs))
	if out.Queued != 3 || len(ledgerRecords(t, stateDir)) != 3 {
		t.Fatalf("repeat ingest: %+v, %d records", out, len(ledgerRecords(t, stateDir)))
	}
}

// With the ledger locked (a daemon), the batch is spooled and not folded, and
// the output says the daemon will analyse it.
func TestIngestWhileDaemonHoldsTheLedger(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	held, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search", false, ingestJobs("careers.acme.com", 2)))
	if out.Analysis != analysisDaemon || out.Queued != 2 {
		t.Fatalf("output %+v", out)
	}
	if n := spooled(t, stateDir); n != 1 {
		t.Fatalf("%d spooled files, want 1", n)
	}
	if len(held.All()) != 0 {
		t.Fatal("the CLI wrote the ledger it did not own")
	}

	// The owner drains it, as the daemon's poll does.
	res, err := drainInbox(t.Context(), held, stateDir, nil, func(posting.Key) bool { return false })
	if err != nil || res.Report.Folded != 1 || len(res.Live) != 2 || res.New != 2 {
		t.Fatalf("drain: %+v, %v", res, err)
	}
	if n := spooled(t, stateDir); n != 0 {
		t.Errorf("%d spooled files after the drain", n)
	}
	_ = held.Close()
}

func TestIngestRefusals(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	before, _ := os.ReadFile(cfgPath)
	good := ingestJobs("careers.acme.com", 2)
	for name, payload := range map[string]string{
		"empty":         "",
		"not json":      "<html>",
		"no jobs":       ingestPayload(t, "https://careers.acme.com/", false, nil),
		"too many jobs": ingestPayload(t, "https://careers.acme.com/", false, ingestJobs("careers.acme.com", inbox.MaxJobs+1)),
		"oversize":      ingestPayload(t, "https://careers.acme.com/", false, []ij{{"title": "t", "url": "https://a.example/1", "snippet": strings.Repeat("x", inbox.MaxStdinBytes)}}),
		"save on http":  ingestPayload(t, "http://careers.acme.com/", true, good),
		"long page url": ingestPayload(t, "https://careers.acme.com/"+strings.Repeat("a", inbox.MaxPageURL), false, good),
	} {
		_, stdout, stderr := ingestCLI(t, 2, payload)
		if !strings.Contains(stdout, `"error"`) {
			t.Errorf("%s: stdout %q has no error object", name, stdout)
		}
		if strings.Contains(stdout+stderr, "careers.acme.com") {
			t.Errorf("%s: the page URL was echoed:\n%s\n%s", name, stdout, stderr)
		}
	}
	if n := spooled(t, stateDir); n != 0 {
		t.Errorf("%d files spooled by refused requests", n)
	}
	if after, _ := os.ReadFile(cfgPath); !bytes.Equal(before, after) {
		t.Error("a refused request changed the config")
	}
}

func TestIngestNoValidJobExitsTwoButReportsWhy(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	jobs := []ij{{"title": "", "url": "https://a.example/1"}, {"title": "t", "url": "ftp://a.example/2"}}
	_, stdout, _ := ingestCLI(t, 2, ingestPayload(t, "https://a.example/", false, jobs))
	var out ingestJSON
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("stdout %q: %v", stdout, err)
	}
	if out.Queued != 0 || len(out.Rejected) != 2 || out.Rejected[1].Reason != "url is not http(s)" {
		t.Fatalf("output %+v", out)
	}
	if spooled(t, stateDir) != 0 {
		t.Error("a batch with no valid job was spooled")
	}
}

// A search that cannot be saved (here: no readable config) is reported in the
// reply; the jobs were validated and queueing needs no config, so they still
// reach the ledger (or the inbox when it is held).
func TestIngestSaveSearchFailureStillSpools(t *testing.T) {
	_, stateDir := setup(t) // no init: no config file
	out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search", true, ingestJobs("careers.acme.com", 2)))
	if out.Search.Status != "error" || out.Search.Reason == "" {
		t.Errorf("search %+v, want status error with a reason", out.Search)
	}
	if n := len(ledgerRecords(t, stateDir)) + spooled(t, stateDir); out.Queued != 2 || n == 0 {
		t.Errorf("jobs were dropped: queued %d, ledger+inbox %d", out.Queued, n)
	}
}

func TestScrubPageURLDropsCredentials(t *testing.T) {
	const base = "https://x.example/s?"
	for _, drop := range []string{"access_token", "accessToken", "auth", "Authorization", "jsessionid", "JSESSIONID", "email", "user_email",
		"key", "api_key", "apiKey", "apikey", "access_key", "secret_key", "private_key", "secret", "client-secret", "session", "sessionid", "sid", "id_token", "token",
		"PHPSESSID", "password", "passwd", "pwd", "jwt", "bearer", "signature", "sig", "x-amz-signature", "csrf", "xsrfToken", "otp", "credential", "credentials"} {
		got := scrubPageURL(base + "q=go&" + drop + "=v&location=Remote")
		if got != base+"location=Remote&q=go" {
			t.Errorf("scrubPageURL kept %q: %s", drop, got)
		}
	}
	for _, keep := range []string{"q", "location", "department", "keyword", "keywords", "search", "team", "author", "remote", "page",
		"state", "code", "jobkey", "jobKey", "sortKey", "categoryKey", "department_key", "monkey", "turkey", "hockey"} {
		in := base + keep + "=v"
		if got := scrubPageURL(in); got != in {
			t.Errorf("scrubPageURL(%q) = %q, want the parameter kept", in, got)
		}
	}
}

func TestIngestSaveSearch(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")

	// Greenhouse: board gh/acme, its API host allowed.
	out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://boards.greenhouse.io/acme?gh_src=x", true, ingestJobs("boards.greenhouse.io", 2)))
	if s := out.Search; s.Status != searchAdded || s.ATS != posting.Greenhouse || s.Token != "acme" || s.Company != "Acme" {
		t.Fatalf("greenhouse: %+v", s)
	}
	cfg := watchlistOf(t, cfgPath)
	if len(cfg.Watchlist) != 1 || !slices.Contains(cfg.AllowedHosts, "boards-api.greenhouse.io") {
		t.Fatalf("config %+v", cfg)
	}
	// Jobs of a non-pg board fold under the host slug, not the ATS.
	for _, r := range ledgerRecords(t, stateDir) {
		if !strings.HasPrefix(string(r.Key), "pg:boards-greenhouse-io-scrape:") {
			t.Errorf("key %s", r.Key)
		}
	}
	out, _, _ = ingestCLI(t, 0, ingestPayload(t, "https://job-boards.greenhouse.io/ACME", true, ingestJobs("boards.greenhouse.io", 2)))
	if out.Search.Status != searchExists {
		t.Fatalf("again: %+v", out.Search)
	}

	// Lever EU, Ashby.
	out, _, _ = ingestCLI(t, 0, ingestPayload(t, "https://jobs.eu.lever.co/globex", true, ingestJobs("jobs.eu.lever.co", 2)))
	if out.Search.Status != searchAdded || out.Search.ATS != posting.Lever {
		t.Fatalf("lever: %+v", out.Search)
	}
	out, _, _ = ingestCLI(t, 0, ingestPayload(t, "https://jobs.ashbyhq.com/initech", true, ingestJobs("jobs.ashbyhq.com", 2)))
	if out.Search.Status != searchAdded || out.Search.ATS != posting.Ashby {
		t.Fatalf("ashby: %+v", out.Search)
	}
	cfg = watchlistOf(t, cfgPath)
	if b := cfg.Watchlist[1]; b.Region != "eu" || b.Token != "globex" {
		t.Errorf("lever board %+v", b)
	}

	// Workday, with the locale skipped and the search taken from q.
	asked := stubWorkdaySize(t, nil)
	out, _, _ = ingestCLI(t, 0, ingestPayload(t, "https://acme.wd5.myworkdayjobs.com/en-US/External?q=platform+engineer", true, ingestJobs("acme.wd5.myworkdayjobs.com", 2)))
	if out.Search.Status != searchAdded || out.Search.Token != "acme/External" {
		t.Fatalf("workday: %+v", out.Search)
	}
	cfg = watchlistOf(t, cfgPath)
	if b := cfg.Watchlist[3]; b.Host != "acme.wd5.myworkdayjobs.com" || b.Search != "platform engineer" {
		t.Errorf("workday board %+v", b)
	}
	if len(*asked) != 1 || (*asked)[0].Token != "acme/External" {
		t.Errorf("size check asked %+v, want the saved board once", *asked)
	}

	// Previously excluded ATSs (Workable, Rippling, per-tenant subdomain ATSs)
	// plus newly added JazzHR and classic iCIMS now map to native adapters via
	// the unified registry instead of falling back to Lightpanda `pg`.
	for _, tc := range []struct {
		pageURL string
		ats     posting.ATS
		token   string
		host    string
	}{
		{"https://apply.workable.com/huggingface/", posting.Workable, "huggingface", "apply.workable.com"},
		{"https://ats.rippling.com/aalo/jobs", posting.Rippling, "aalo", "api.rippling.com"},
		{"https://syrve.recruitee.com/", posting.Recruitee, "syrve", "syrve.recruitee.com"},
		{"https://brightvisiontechnologies.applytojob.com/apply", posting.JazzHR, "brightvisiontechnologies", "brightvisiontechnologies.applytojob.com"},
		{"https://careers-simventions.icims.com/jobs/search", posting.ICIMS, "careers-simventions", "careers-simventions.icims.com"},
	} {
		out, _, _ = ingestCLI(t, 0, ingestPayload(t, tc.pageURL, true, ingestJobs("careers.example.com", 2)))
		if out.Search.Status != searchAdded || out.Search.ATS != tc.ats || out.Search.Token != tc.token {
			t.Fatalf("%s: got %+v, want added %s/%s", tc.pageURL, out.Search, tc.ats, tc.token)
		}
		cfg = watchlistOf(t, cfgPath)
		if !slices.Contains(cfg.AllowedHosts, tc.host) {
			t.Errorf("%s: allowed_hosts %v missing %q", tc.pageURL, cfg.AllowedHosts, tc.host)
		}
	}

	// An aggregator is unsupported, and its jobs are still queued.
	n := len(cfg.Watchlist)
	out, _, _ = ingestCLI(t, 0, ingestPayload(t, "https://www.linkedin.com/jobs/search?keywords=go", true, ingestJobs("www.linkedin.com", 2)))
	if out.Search.Status != searchUnsupported || !strings.Contains(out.Search.Reason, "needs a signed-in browser") || out.Queued != 2 {
		t.Fatalf("aggregator: %+v queued %d", out.Search, out.Queued)
	}
	if len(watchlistOf(t, cfgPath).Watchlist) != n {
		t.Error("an unsupported page changed the watchlist")
	}
	mustCode(t, 0, "config", "check")
}

func TestIngestSavesAPageBoard(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	asked := stubPageRobots(t, true, nil)
	page := "https://careers.acme.com/search?q=engineer&location=Remote&utm_source=x&gclid=1&session_id=2"
	out, _, _ := ingestCLI(t, 0, ingestPayload(t, page, true, ingestJobs("careers.acme.com", 3)))
	s := out.Search
	if s.Status != searchAdded || s.ATS != posting.Page || s.Token != "careers-acme-com" || s.Company != "Acme" {
		t.Fatalf("search %+v", s)
	}
	if len(*asked) != 1 || (*asked)[0] != "careers.acme.com/search" {
		t.Errorf("robots check asked %v, want [careers.acme.com/search]", *asked)
	}
	if s.URL != "https://careers.acme.com/search?location=Remote&q=engineer" {
		t.Errorf("url %q: tracking parameters not scrubbed, or the search lost", s.URL)
	}
	cfg := watchlistOf(t, cfgPath)
	b := cfg.Watchlist[0]
	if b.URL != s.URL || b.LinkPattern != `^https://careers\.acme\.com/careers/jobs/` || !slices.Contains(cfg.AllowedHosts, "careers.acme.com") {
		t.Fatalf("board %+v, hosts %v", b, cfg.AllowedHosts)
	}
	for _, r := range ledgerRecords(t, stateDir) {
		if !strings.HasPrefix(string(r.Key), "pg:careers-acme-com:") {
			t.Errorf("key %s is not under the saved board", r.Key)
		}
	}

	// Same search, tracking noise differs: it already exists, same token.
	out, _, _ = ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?location=Remote&q=engineer&utm_campaign=y", true, ingestJobs("careers.acme.com", 3)))
	if out.Search.Status != searchExists || out.Search.Token != "careers-acme-com" {
		t.Fatalf("again: %+v", out.Search)
	}

	// Another search on the same host gets its own token, with a path hash.
	out, _, _ = ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=designer", true, ingestJobs("careers.acme.com", 3)))
	if out.Search.Status != searchAdded || out.Search.Token == "careers-acme-com" || !strings.HasPrefix(out.Search.Token, "careers-acme-com-") {
		t.Fatalf("second search: %+v", out.Search)
	}
	if got := len(watchlistOf(t, cfgPath).Watchlist); got != 2 {
		t.Fatalf("%d boards, want 2", got)
	}
	mustCode(t, 0, "config", "check")
}

func TestIngestPageBoardNeedsUsableJobLinks(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	cases := map[string][]ij{
		"one job":     ingestJobs("careers.acme.com", 1),
		"two hosts":   {{"title": "a", "url": "https://careers.acme.com/jobs/1"}, {"title": "b", "url": "https://jobs.acme.com/jobs/2"}},
		"http link":   {{"title": "a", "url": "http://careers.acme.com/jobs/1"}, {"title": "b", "url": "http://careers.acme.com/jobs/2"}},
		"long prefix": {{"title": "a", "url": "https://careers.acme.com/" + strings.Repeat("p/", 150) + "1"}, {"title": "b", "url": "https://careers.acme.com/" + strings.Repeat("p/", 150) + "2"}},
	}
	for name, jobs := range cases {
		out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search", true, jobs))
		if out.Search.Status != searchInvalid || out.Search.Reason == "" || out.Queued != len(jobs) {
			t.Errorf("%s: search %+v queued %d", name, out.Search, out.Queued)
		}
	}
	if got := len(watchlistOf(t, cfgPath).Watchlist); got != 0 {
		t.Errorf("%d boards saved from unusable pages", got)
	}
}

func TestLinkPattern(t *testing.T) {
	mk := func(urls ...string) []inbox.Job {
		var out []inbox.Job
		for _, u := range urls {
			out = append(out, inbox.Job{Title: "t", URL: u})
		}
		return out
	}
	const page = "https://h.example/careers"
	for _, tc := range []struct {
		name    string
		pageURL string
		jobs    []inbox.Job
		pattern string
		reason  bool
	}{
		{"segment boundary", page, mk("https://h.example/jobs/123", "https://h.example/jobs/124"), `^https://h\.example/jobs/`, false},
		{"same-site subdomain", page, mk("https://jobs.h.example/roles/1", "https://jobs.h.example/roles/2"), `^https://jobs\.h\.example/roles/`, false},
		{"recognized ATS host", page, mk("https://boards.greenhouse.io/acme/jobs/1", "https://boards.greenhouse.io/acme/jobs/2"), `^https://boards\.greenhouse\.io/acme/jobs/`, false},
		{"foreign host refused", page, mk("https://evil.example/jobs/1", "https://evil.example/jobs/2"), "", true},
		{"ATS lookalike refused", page, mk("https://greenhouse.io.evil.example/jobs/1", "https://greenhouse.io.evil.example/jobs/2"), "", true},
		{"deeper prefix", page, mk("https://h.example/en/jobs/a/1", "https://h.example/en/jobs/a/2", "https://h.example/en/jobs/b/3"), `^https://h\.example/en/jobs/`, false},
		{"flat links", page, mk("https://h.example/123", "https://h.example/456"), "", true},
		{"job under a job", page, mk("https://h.example/jobs/1", "https://h.example/jobs/1/apply"), `^https://h\.example/jobs/`, false},
		{"metacharacters", page, mk("https://h.example/a+b(c)/1", "https://h.example/a+b(c)/2"), `^https://h\.example/a\+b\(c\)/`, false},
		{"one link", page, mk("https://h.example/jobs/1"), "", true},
		{"none", page, nil, "", true},
		{"two hosts", page, mk("https://h.example/jobs/1", "https://g.example/jobs/2"), "", true},
		{"http", page, mk("http://h.example/jobs/1", "http://h.example/jobs/2"), "", true},
	} {
		p, reason := linkPattern(tc.pageURL, tc.jobs)
		if (reason != "") != tc.reason || p != tc.pattern {
			t.Errorf("%s: pattern %q reason %q", tc.name, p, reason)
		}
	}
}

func TestSaveSearchRefusesForeignJobLinkHostAndLeavesConfigUnchanged(t *testing.T) {
	stubPageRobots(t, true, nil)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	stateDir := filepath.Join(dir, "state")
	initConfig := config.Default()
	if err := config.Save(cfgPath, initConfig); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{configPath: cfgPath, stateDir: stateDir, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	foreignJobs := []inbox.Job{
		{Title: "Engineer 1", Company: "Acme", URL: "https://evil.example/jobs/1"},
		{Title: "Engineer 2", Company: "Acme", URL: "https://evil.example/jobs/2"},
	}
	res, board, err := e.saveSearch(inbox.Page{URL: "https://careers.acme.com/openings", Title: "Acme Careers"}, foreignJobs, "Acme")
	if err != nil {
		t.Fatalf("saveSearch unexpected error: %v", err)
	}
	if res.Status != searchInvalid || board.ATS != "" {
		t.Fatalf("saveSearch foreign links = (%+v, %+v), want status=invalid and empty board", res, board)
	}
	if strings.Contains(res.Reason, "evil.example") {
		t.Errorf("reason must not quote foreign host: %q", res.Reason)
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("config.json changed after refused saveSearch:\nbefore: %s\nafter: %s", before, after)
	}

	// End-to-end CLI ingest with foreign job URLs rejects all jobs and leaves config.json unchanged.
	cfgPath2, _ := setup(t)
	mustCode(t, 0, "init")
	_, stdout2, _ := ingestCLI(t, 2, ingestPayload(t, "https://careers.acme.com/openings", true, ingestJobs("evil.example", 2)))
	var out ingestJSON
	if err := json.Unmarshal([]byte(stdout2), &out); err != nil {
		t.Fatalf("unmarshal exit-2 reply: %v\n%s", err, stdout2)
	}
	if out.Queued != 0 || len(out.Rejected) != 2 {
		t.Fatalf("CLI foreign jobs = queued %d rejected %+v, want 0 and 2", out.Queued, out.Rejected)
	}
	if got := len(watchlistOf(t, cfgPath2).Watchlist); got != 0 {
		t.Fatalf("watchlist grew to %d boards on foreign job URLs", got)
	}
	// Recognized ATS job links on a company careers page remain accepted.
	outATS, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/openings", true, ingestJobs("boards.greenhouse.io", 2)))
	if outATS.Queued != 2 || outATS.Search.Status != searchAdded {
		t.Fatalf("CLI ATS jobs = queued %d search %+v, want 2 and added", outATS.Queued, outATS.Search)
	}
}

func TestScrubPageURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://x.example/s?q=a&utm_medium=m&trackingId=1&refid=2&ref=3&trk=4&sid=5&sessionToken=6&token=7&msclkid=8&fbclid=9&gclid=0&department=eng": "https://x.example/s?department=eng&q=a",
		"https://u:p@x.example/s?q=a#frag": "https://x.example/s?q=a",
		"https://x.example/s":              "https://x.example/s",
		"::not a url":                      "",
	} {
		if got := scrubPageURL(in); got != want {
			t.Errorf("scrubPageURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIngestCompanyAndSlug(t *testing.T) {
	jobs := []inbox.Job{{Company: "Beta"}, {Company: "Acme"}, {Company: "acme"}, {Company: ""}}
	if got := ingestCompany(inbox.Page{Title: "Page"}, jobs); got != "Acme" {
		t.Errorf("majority company = %q", got)
	}
	if got := ingestCompany(inbox.Page{Title: " Jobs at Acme "}, []inbox.Job{{Title: "t"}}); got != "Jobs at Acme" {
		t.Errorf("page title fallback = %q", got)
	}
	if got := ingestCompany(inbox.Page{URL: "https://careers.acme.com/x"}, []inbox.Job{{Title: "t"}}); got != "careers.acme.com" {
		t.Errorf("host fallback = %q", got)
	}
	if got := ingestCompany(inbox.Page{URL: "https://revolutpeople.com/biorce/public/careers", Title: "Careers home"}, []inbox.Job{{Title: "t", Company: "We have 68 open positions"}, {Title: "t2", Company: "Join our team"}}); got != "revolutpeople.com" {
		t.Errorf("generic company/title fallback = %q, want host", got)
	}
	if got := ingestCompany(inbox.Page{Title: strings.Repeat("é", 300)}, nil); len(got) > inbox.MaxCompany {
		t.Errorf("company is %d bytes", len(got))
	}
	for in, want := range map[string]string{"Careers.Acme.com": "careers-acme-com", "..x..": "x", "": "page", "a--b": "a-b"} {
		if got := hostSlug(in); got != want {
			t.Errorf("hostSlug(%q) = %q, want %q", in, got, want)
		}
	}
	if got := hostSlug(strings.Repeat("ab.", 100)); len(got) > inbox.MaxTokenLen || !inbox.ValidToken(got) {
		t.Errorf("long slug %q", got)
	}
}

func TestWatchlistListJSON(t *testing.T) {
	_, _ = setup(t)
	mustCode(t, 0, "init")
	o, _ := mustCode(t, 0, "watchlist", "list", "--json")
	if strings.TrimSpace(o) != "[]" {
		t.Fatalf("empty watchlist printed %q, want []", o)
	}
	mustCode(t, 0, "watchlist", "add", "--ats", "lv", "--token", "globex", "--company", "Globex", "--region", "eu", "--allow-host")
	mustCode(t, 0, "watchlist", "add", "--ats", "pg", "--token", "acme", "--company", "Acme", "--url", "https://careers.acme.com/s?q=x",
		"--link-pattern", `^https://careers\.acme\.com/jobs/`, "--allow-host")
	o, _ = mustCode(t, 0, "watchlist", "list", "--json")
	var got []map[string]any
	if err := json.Unmarshal([]byte(o), &got); err != nil || len(got) != 2 {
		t.Fatalf("%v: %q", err, o)
	}
	if got[0]["ats"] != "lv" || got[0]["region"] != "eu" || got[0]["company"] != "Globex" {
		t.Errorf("lever entry %v", got[0])
	}
	if got[1]["url"] != "https://careers.acme.com/s?q=x" || got[1]["link_pattern"] == "" {
		t.Errorf("page entry %v", got[1])
	}
	if _, has := got[0]["host"]; has {
		t.Errorf("empty host emitted: %v", got[0])
	}
}

// addBoard is what both `watchlist add` and `jobs ingest` use.
func TestAddBoard(t *testing.T) {
	cfg := config.Default()
	b := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	if err := addBoard(&cfg, sources.Board{ATS: "zz", Token: "x"}, true); err == nil || len(cfg.Watchlist) != 0 {
		t.Fatalf("an invalid board was added: %v", err)
	}
	if err := addBoard(&cfg, b, false); err != nil || slices.Contains(cfg.AllowedHosts, "boards-api.greenhouse.io") {
		t.Fatalf("without allowHost: %v, hosts %v", err, cfg.AllowedHosts)
	}
	if err := addBoard(&cfg, sources.Board{ATS: posting.Greenhouse, Token: "ACME", Company: "again"}, true); err == nil || len(cfg.Watchlist) != 1 {
		t.Fatalf("a duplicate was added: %v", err)
	}
	if err := addBoard(&cfg, sources.Board{ATS: posting.Ashby, Token: "x", Company: "X"}, true); err != nil ||
		!slices.Contains(cfg.AllowedHosts, "api.ashbyhq.com") || !slices.Contains(cfg.AllowedHosts, "jobs.ashbyhq.com") {
		t.Fatalf("with allowHost: %v, hosts %v", err, cfg.AllowedHosts)
	}
}

// The saved board's full listing ages what it does not list. A scrape of
// another search on the same host must not share its token, or the board's
// next Reconcile would kill the scraped jobs.
func TestUnsavedScrapeSurvivesTheSavedBoardsFullReconcile(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	stubPageRobots(t, true, nil)
	out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=engineer", true, ingestJobs("careers.acme.com", 2)))
	if out.Search.Status != searchAdded {
		t.Fatalf("%+v", out.Search)
	}
	sales := []ij{
		{"title": "Sales Lead", "company": "Acme", "url": "https://careers.acme.com/careers/jobs/s1"},
		{"title": "Sales Rep", "company": "Acme", "url": "https://careers.acme.com/careers/jobs/s2"},
	}
	ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=sales", false, sales))
	ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=support", true, sales[:1])) // one link: not saved

	board := watchlistOf(t, cfgPath).Watchlist[0]
	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close()
	rc := pipeline.NewReconciler(led)
	var listed []posting.Posting
	for _, r := range led.All() {
		if strings.HasPrefix(string(r.Key), board.KeyPrefix()) {
			listed = append(listed, r.Posting)
		}
	}
	if len(listed) != 2 {
		t.Fatalf("%d records under the saved board's token, want its own 2", len(listed))
	}
	for i := 0; i < pipeline.MissesToDead+1; i++ { // the board lists none of the sales jobs
		if _, err := rc.Reconcile(t.Context(), board, listed, now()); err != nil {
			t.Fatal(err)
		}
	}
	scraped := 0
	for _, r := range led.All() {
		if strings.Contains(string(r.Key), "-scrape:") {
			scraped++
			if r.Status != posting.Live || r.MissedRuns != 0 {
				t.Errorf("%s is %s, missed %d", r.Key, r.Status, r.MissedRuns)
			}
		}
	}
	if scraped != 2 {
		t.Errorf("%d scraped records, want 2", scraped)
	}
}

func TestIngestNoValidJobCarriesAnError(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")
	_, stdout, _ := ingestCLI(t, 2, ingestPayload(t, "https://a.example/", false, []ij{{"title": "t", "url": "ftp://a.example/2"}}))
	var out ingestJSON
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.Error != "no job in the batch was valid: job 0: url is not http(s)" || len(out.Rejected) != 1 {
		t.Fatalf("%+v", out)
	}
}

func TestIngestFlatJobLinksAreInvalid(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	jobs := []ij{{"title": "a", "url": "https://careers.acme.com/1"}, {"title": "b", "url": "https://careers.acme.com/2"}}
	out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search", true, jobs))
	want := "the job links share no path on careers.acme.com; add the board with `vani watchlist add --ats pg` and a link pattern"
	if out.Search.Status != searchInvalid || out.Search.Reason != want || out.Queued != 2 {
		t.Fatalf("%+v", out)
	}
	if len(watchlistOf(t, cfgPath).Watchlist) != 0 {
		t.Error("a board was saved")
	}
}

// hostIngestTimeout is JobsClient.ingestTimeout in macos/Sources/VaniApplyKit/
// JobIngest.swift: the Swift host kills `vani jobs ingest` after it. A size
// check that used all of it would get the CLI killed before it could reply with
// its reason, so the check keeps at least two thirds of the budget free.
const hostIngestTimeout = 30 * time.Second

func TestWorkdayCheckTimeoutLeavesRoomBeforeTheHostKillsTheCLI(t *testing.T) {
	if workdayCheckTimeout <= 0 || workdayCheckTimeout > hostIngestTimeout/3 {
		t.Fatalf("workdayCheckTimeout %v must be in (0, %v] so the CLI can still reply before the host's %v limit",
			workdayCheckTimeout, hostIngestTimeout/3, hostIngestTimeout)
	}
}

const nvidiaListing = "https://nvidia.wd5.myworkdayjobs.com/en-US/NVIDIAExternalCareerSite"

// A Workday search the adapter cannot list (over MaxPostings, or NVIDIA's
// capped 2000) is not saved, or the daemon would fail it every day. Its jobs
// are still queued, and the reason says how to narrow it.
func TestIngestRefusesAWorkdaySearchTooBigToList(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	before := watchlistOf(t, cfgPath)
	asked := stubWorkdaySize(t, fmt.Errorf("workday: %w: it lists 2000 postings, over the 200 limit", srcutil.ErrTooManyPostings))

	out, _, _ := ingestCLI(t, 0, ingestPayload(t, nvidiaListing, true, ingestJobs("nvidia.wd5.myworkdayjobs.com", 2)))
	if s := out.Search; s.Status != searchInvalid || !strings.Contains(s.Reason, "narrow") || !strings.Contains(s.Reason, "2000") || s.URL != nvidiaListing {
		t.Fatalf("search = %+v, want invalid with a narrowing reason", s)
	}
	if strings.Contains(out.Search.Reason, "facet") {
		t.Errorf("the adapter refuses facets, so the reason must not suggest one: %q", out.Search.Reason)
	}
	if len(*asked) != 1 {
		t.Errorf("size check ran %d times", len(*asked))
	}
	if out.Queued != 2 || spooled(t, stateDir)+len(ledgerRecords(t, stateDir)) == 0 {
		t.Errorf("the jobs must still be queued: %+v", out)
	}
	after := watchlistOf(t, cfgPath)
	if len(after.Watchlist) != len(before.Watchlist) || !slices.Equal(after.AllowedHosts, before.AllowedHosts) {
		t.Errorf("a refused search changed the config: %+v -> %+v", before, after)
	}
}

// A check that could not run is not a pass: the search is not saved, and the
// reason says it was unchecked rather than too big.
func TestIngestWorkdaySizeCheckFailureIsNotAPass(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	stubWorkdaySize(t, errors.New("HTTP 503"))

	out, _, _ := ingestCLI(t, 0, ingestPayload(t, nvidiaListing+"?q=intern", true, ingestJobs("nvidia.wd5.myworkdayjobs.com", 2)))
	if s := out.Search; s.Status != searchInvalid || !strings.Contains(s.Reason, "could not check") || !strings.Contains(s.Reason, "try again") {
		t.Fatalf("search = %+v", s)
	}
	if out.Queued != 2 || len(watchlistOf(t, cfgPath).Watchlist) != 0 {
		t.Errorf("queued %d, watchlist %+v", out.Queued, watchlistOf(t, cfgPath).Watchlist)
	}
}

// The check only gates a Workday save: a request without save_search and a
// board that already exists make no request to the Workday host.
func TestIngestWorkdaySizeCheckOnlyOnANewSave(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")
	asked := stubWorkdaySize(t, nil)
	jobs := ingestJobs("nvidia.wd5.myworkdayjobs.com", 2)

	if out, _, _ := ingestCLI(t, 0, ingestPayload(t, nvidiaListing, false, jobs)); out.Search.Status != searchNotRequested {
		t.Fatalf("search = %+v", out.Search)
	}
	if out, _, _ := ingestCLI(t, 0, ingestPayload(t, nvidiaListing, true, jobs)); out.Search.Status != searchAdded {
		t.Fatalf("search = %+v", out.Search)
	}
	if out, _, _ := ingestCLI(t, 0, ingestPayload(t, nvidiaListing, true, jobs)); out.Search.Status != searchExists {
		t.Fatalf("search = %+v", out.Search)
	}
	if len(*asked) != 1 {
		t.Errorf("size check ran %d times, want only for the first save", len(*asked))
	}
}

func TestAddBoardRefusesTheScrapeSuffix(t *testing.T) {
	cfg := config.Default()
	b := sources.Board{ATS: posting.Page, Token: "careers-acme-com-scrape", Company: "Acme", URL: "https://careers.acme.com/s", LinkPattern: `^https://careers\.acme\.com/jobs/`}
	cfg.AllowedHosts = append(cfg.AllowedHosts, "careers.acme.com")
	if err := addBoard(&cfg, b, true); !errors.As(err, new(invalidBoardError)) || len(cfg.Watchlist) != 0 {
		t.Fatalf("err = %v", err)
	}
}

// A careers page with more than page.MaxLinks (50) jobs cannot be followed by
// the pg adapter (which caps at 50 posting links per board): the search is
// refused with a narrowing message while the scraped jobs still queue.
func TestIngestRefusesAPageBoardOverMaxLinks(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	asked := stubPageRobots(t, true, nil)
	jobs := ingestJobs("revolutpeople.com", page.MaxLinks+18) // 68 jobs, as on revolutpeople.com/biorce/public/careers

	out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://revolutpeople.com/biorce/public/careers", true, jobs))
	if s := out.Search; s.Status != searchInvalid || !strings.Contains(s.Reason, "68") || !strings.Contains(s.Reason, "50") || !strings.Contains(s.Reason, "narrow") {
		t.Fatalf("search = %+v, want invalid naming 68 and 50", s)
	}
	if len(*asked) != 0 {
		t.Errorf("robots check ran %d times on a page already over MaxLinks", len(*asked))
	}
	if out.Queued != page.MaxLinks+18 || spooled(t, stateDir)+len(ledgerRecords(t, stateDir)) == 0 {
		t.Errorf("the jobs must still be queued: %+v", out)
	}
	if len(watchlistOf(t, cfgPath).Watchlist) != 0 {
		t.Error("a page over MaxLinks was saved to the watchlist")
	}
}

// A careers page whose host's robots.txt disallows the listing path (as
// revolutpeople.com disallows /biorce/public/careers) fails every daily run
// with RobotsBlocked, so saveSearch refuses the board while queueing the jobs.
func TestIngestRefusesAPageBoardDisallowedByRobots(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	asked := stubPageRobots(t, false, nil)
	jobs := ingestJobs("revolutpeople.com", 5)

	out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://revolutpeople.com/biorce/public/careers", true, jobs))
	if s := out.Search; s.Status != searchInvalid || !strings.Contains(s.Reason, "robots.txt disallows /biorce/public/careers") {
		t.Fatalf("search = %+v, want invalid naming robots.txt disallow", s)
	}
	if len(*asked) != 1 || (*asked)[0] != "revolutpeople.com/biorce/public/careers" {
		t.Errorf("robots check asked %v", *asked)
	}
	if out.Queued != 5 || spooled(t, stateDir)+len(ledgerRecords(t, stateDir)) == 0 {
		t.Errorf("the jobs must still be queued: %+v", out)
	}
	if len(watchlistOf(t, cfgPath).Watchlist) != 0 {
		t.Error("a page disallowed by robots.txt was saved to the watchlist")
	}
}

// A robots.txt check that could not run is not a pass: the search is refused.
func TestIngestPageRobotsCheckFailureIsNotAPass(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	stubPageRobots(t, false, errors.New("HTTP 503"))

	out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search", true, ingestJobs("careers.acme.com", 3)))
	if s := out.Search; s.Status != searchInvalid || !strings.Contains(s.Reason, "could not check") || !strings.Contains(s.Reason, "try again") {
		t.Fatalf("search = %+v", s)
	}
	if out.Queued != 3 || len(watchlistOf(t, cfgPath).Watchlist) != 0 {
		t.Errorf("queued %d, watchlist %+v", out.Queued, watchlistOf(t, cfgPath).Watchlist)
	}
}

// A careers page whose host declares a Crawl-delay above Vani's 10s cap is
// refused at save time with a clear message while still queueing the jobs.
func TestIngestRefusesAPageBoardWithLongCrawlDelay(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	asked := stubPageRobots(t, false, fmt.Errorf("%w: slow.example.com asks 15s, the cap is 10s; its pages are not fetched", page.ErrCrawlDelayTooLong))

	out, _, _ := ingestCLI(t, 0, ingestPayload(t, "https://slow.example.com/careers", true, ingestJobs("slow.example.com", 4)))
	if s := out.Search; s.Status != searchInvalid || !strings.Contains(s.Reason, "Crawl-delay") || !strings.Contains(s.Reason, page.MaxInterval.String()) {
		t.Fatalf("search = %+v, want invalid naming Crawl-delay and %s cap", s, page.MaxInterval)
	}
	if len(*asked) != 1 || (*asked)[0] != "slow.example.com/careers" {
		t.Errorf("robots check asked %v", *asked)
	}
	if out.Queued != 4 || spooled(t, stateDir)+len(ledgerRecords(t, stateDir)) == 0 {
		t.Errorf("the jobs must still be queued: %+v", out)
	}
	if len(watchlistOf(t, cfgPath).Watchlist) != 0 {
		t.Error("a page with Crawl-delay > 10s was saved to the watchlist")
	}
}

// A careers-page URL that names a port, carries userinfo or an oversized path
// is refused, not saved as a page board (sources.ErrInvalidBoardURL; FOLLOWUPS
// #322). Before, BoardFromURL answered "unknown" and the URL fell through to a
// pg board.
func TestDeriveBoardRefusesMalformedPageURL(t *testing.T) {
	for _, u := range []string{
		"https://careers.example.com:8443/jobs",
		"https://user:pw@careers.example.com/jobs",
		"https://careers.example.com/" + strings.Repeat("a", sources.MaxBoardPathLen),
	} {
		b, res := deriveBoard(u, nil, "Co", nil)
		if res.Status != searchInvalid || b.ATS != "" {
			t.Errorf("%.60s: board %+v, status %q; want invalid and no board", u, b, res.Status)
		}
	}
}

func TestDeriveBoardJibeVendorHostOnly(t *testing.T) {
	b, res := deriveBoard("https://amd.jibeapply.com/jobs?keywords=gpu&location=Austin", nil, "AMD", nil)
	if res.Status != "" {
		t.Fatalf("vendor Jibe URL failed: %+v", res)
	}
	if b.ATS != posting.Jibe || b.Token != "amd" || b.Host != "amd.jibeapply.com" || b.Search != "gpu" || b.Company != "AMD" {
		t.Errorf("board = %+v", b)
	}
	if got := b.Filters["location"]; len(got) != 1 || got[0] != "Austin" {
		t.Errorf("filters[location] = %v, want [Austin]", got)
	}

	// Custom vanity domains are not guessed as Jibe boards; they fall through to pg.
	customJobs := []inbox.Job{
		{URL: "https://careers.amd.com/jobs/1001"},
		{URL: "https://careers.amd.com/jobs/1002"},
	}
	b, res = deriveBoard("https://careers.amd.com/jobs?keywords=gpu", customJobs, "AMD", nil)
	if res.Status != "" {
		t.Fatalf("custom-domain URL failed: %+v", res)
	}
	if b.ATS != posting.Page {
		t.Errorf("custom-domain board ATS = %s, want %s", b.ATS, posting.Page)
	}
}

// A second saved search for the same Jibe client with different filters must
// not collide with the first (both would be jb/amd and the second would be
// reported as already saved while the daily run kept the first's filters): it
// keeps the page-board route it had before Jibe URLs were matched natively.
// The identical search still resolves to the saved board (reported "exists").
func TestDeriveBoardJibeConflictingSearchKeepsPageBoard(t *testing.T) {
	saved := sources.Board{ATS: posting.Jibe, Token: "amd", Host: "amd.jibeapply.com", Search: "gpu",
		Filters: map[string][]string{"location": {"Austin"}}}
	jobs := []inbox.Job{
		{URL: "https://amd.jibeapply.com/jobs/1001"},
		{URL: "https://amd.jibeapply.com/jobs/1002"},
	}
	wl := []sources.Board{saved}

	b, res := deriveBoard("https://amd.jibeapply.com/jobs?keywords=gpu&location=Austin", jobs, "AMD", wl)
	if res.Status != "" || b.ATS != posting.Jibe || !sameBoard(b, saved) {
		t.Fatalf("identical search = %+v %+v, want the saved jb/amd board", b, res)
	}
	for _, u := range []string{
		"https://amd.jibeapply.com/jobs?keywords=gpu&location=Toronto",
		"https://amd.jibeapply.com/jobs?keywords=cpu&location=Austin",
		"https://amd.jibeapply.com/jobs?keywords=gpu",
	} {
		b, res := deriveBoard(u, jobs, "AMD", wl)
		if res.Status != "" {
			t.Fatalf("%s: %+v", u, res)
		}
		if b.ATS != posting.Page || slices.ContainsFunc(wl, func(x sources.Board) bool { return sameBoard(x, b) }) {
			t.Errorf("%s: board = %s/%s, want a distinct page board", u, b.ATS, b.Token)
		}
	}
	// A manually added Jibe board with no search conflicts with a search URL too.
	manual := []sources.Board{{ATS: posting.Jibe, Token: "amd", Host: "amd.jibeapply.com"}}
	if b, _ := deriveBoard("https://amd.jibeapply.com/jobs?keywords=gpu", jobs, "AMD", manual); b.ATS != posting.Page {
		t.Errorf("search URL over a manual jb/amd board = %s/%s, want a page board", b.ATS, b.Token)
	}
	if b, _ := deriveBoard("https://amd.jibeapply.com/jobs", jobs, "AMD", manual); b.ATS != posting.Jibe {
		t.Errorf("plain URL over a manual jb/amd board = %s/%s, want jb/amd", b.ATS, b.Token)
	}
}

func TestIngestScrubsOwnerIdentityAndContactsBeforeSpoolAndLedger(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")

	// 1. Configure letterhead in config.json.
	kbDir := t.TempDir()
	bankPath := filepath.Join(kbDir, "bank.json")
	if err := os.WriteFile(bankPath, []byte(`{"header":{"name":"ZqLetterheadOwner"},"sections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(kbDir, "base.json")
	if err := os.WriteFile(basePath, []byte(`{"header":{"name":"ZqLetterheadOwner"},"sections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KB.Bank = bankPath
	cfg.KB.BaseSelection = basePath
	cfg.KB.Selections = []string{basePath}
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	// 2. Configure tracking owner words in track.Dir(cfg, stateDir)/track.WordsFile.
	tracksDir := track.Dir(cfg, stateDir)
	if err := os.MkdirAll(tracksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tracksDir, track.WordsFile), []byte("ZqTrackOwner\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Stub Jarvis catalog with owner contact values.
	oldCat := openCatalog
	t.Cleanup(func() { openCatalog = oldCat })
	openCatalog = func() catalog {
		return ingestStubCatalog{values: map[string]string{
			"last_name": "Lovelace",
			"email":     "ada.lovelace@example.test",
			"phone":     "555-234-5678",
		}}
	}

	rawPayload, err := json.Marshal(ij{
		"page":        ij{"url": "https://careers.acme.com/search?q=eng", "title": "Jobs for ZqTrackOwner"},
		"save_search": false,
		"jobs": []ij{
			{
				"title":    "Staff Engineer - ZqLetterheadOwner",
				"company":  "Acme ada.lovelace@example.test",
				"location": "Remote 555-234-5678",
				"url":      "https://careers.acme.com/careers/jobs/1",
				"snippet":  "Build distributed systems at https://acme.com/eng\nSigned in as Lovelace\nCall 555-234-5678\nEmail someone@other.test\nGreat engineering culture",
				"posted":   "Posted for ZqTrackOwner",
			},
			{
				"title":    "Principal Engineer",
				"company":  "Acme",
				"location": "Remote",
				"url":      "https://careers.acme.com/careers/jobs/2",
				"snippet":  "Clean job description\nNo personal data here",
				"posted":   "2026-10-01T00:00:00Z",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// First test while ledger is locked so the spooled inbox file remains on disk to inspect.
	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	out, _, _ := ingestCLI(t, 0, string(rawPayload))
	if out.Queued != 2 || out.Analysis != analysisDaemon {
		t.Fatalf("locked ingest: %+v", out)
	}
	entries, err := os.ReadDir(filepath.Join(stateDir, inbox.Dir))
	if err != nil {
		t.Fatal(err)
	}
	foundSpooled := false
	for _, ent := range entries {
		if !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		foundSpooled = true
		body, err := os.ReadFile(filepath.Join(stateDir, inbox.Dir, ent.Name()))
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		for _, secret := range []string{"ZqTrackOwner", "ZqLetterheadOwner", "Lovelace", "ada.lovelace@example.test", "555-234-5678", "someone@other.test"} {
			if strings.Contains(text, secret) {
				t.Errorf("spooled inbox file leaked %q:\n%s", secret, text)
			}
		}
		if !strings.Contains(text, "Build distributed systems at https://acme.com/eng") || !strings.Contains(text, "Great engineering culture") {
			t.Errorf("spooled inbox file dropped clean snippet lines:\n%s", text)
		}
		if !strings.Contains(text, "[redacted]") {
			t.Errorf("expected redacted title in spooled inbox file:\n%s", text)
		}
	}
	if !foundSpooled {
		t.Fatal("expected a spooled batch file in inbox/")
	}
	led.Close()

	// Now ingest again with the ledger free so the batch folds into the ledger.
	out, _, _ = ingestCLI(t, 0, string(rawPayload))
	if out.Queued != 2 || out.Analysis != analysisNextRun {
		t.Fatalf("unlocked ingest: %+v", out)
	}
	recs := ledgerRecords(t, stateDir)
	if len(recs) != 2 {
		t.Fatalf("got %d ledger records, want 2", len(recs))
	}
	for _, r := range recs {
		blob, _ := json.Marshal(r.Posting)
		text := string(blob)
		for _, secret := range []string{"ZqTrackOwner", "ZqLetterheadOwner", "Lovelace", "ada.lovelace@example.test", "555-234-5678", "someone@other.test"} {
			if strings.Contains(text, secret) {
				t.Errorf("ledger record %s leaked %q:\n%s", r.Key, secret, text)
			}
		}
	}
}

func TestIngestFailsClosedWhenOwnerIdentityFails(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")

	// Broken Jarvis catalog must fail closed without spooling to inbox/ or writing the ledger.
	oldCat := openCatalog
	t.Cleanup(func() { openCatalog = oldCat })
	openCatalog = func() catalog {
		return ingestStubCatalog{listErr: errors.New("jarvis binary crashed")}
	}

	payload := ingestPayload(t, "https://careers.acme.com/search?q=eng", false, ingestJobs("careers.acme.com", 1))
	_, stdout, _ := ingestCLI(t, 1, payload)
	if !strings.Contains(stdout, "load owner identity") {
		t.Errorf("expected owner identity error in stdout, got: %s", stdout)
	}
	if n := spooled(t, stateDir); n != 0 {
		t.Errorf("spooled %d files despite owner identity failure", n)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "ledger", "events.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected no ledger events file after owner identity failure, got err=%v", err)
	}
}

type ingestStubCatalog struct {
	values  map[string]string
	listErr error
}

func (s ingestStubCatalog) List(context.Context) ([]string, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	keys := make([]string, 0, len(s.values))
	for k := range s.values {
		keys = append(keys, k)
	}
	return keys, nil
}

func (s ingestStubCatalog) Get(_ context.Context, key string) (string, error) {
	return s.values[key], nil
}

func (s ingestStubCatalog) Put(context.Context, string, string) error { return nil }

// A clean snippet is the posting's description: the scrub must hand it back
// byte for byte, or every re-ingest of a page reads as a changed posting. A
// leaking line goes, and the lines around it keep their own endings.
func TestScrubIngestBatchKeepsCleanTextByteIdentical(t *testing.T) {
	ident, err := loadOwnerIdentityWithJarvisStrings(config.Config{}, t.TempDir(), []string{"ZqOwnerName"})
	if err != nil {
		t.Fatal(err)
	}
	clean := "  Build systems\r\nRemote-first team  \n\nApply by Friday\n"
	leaky := "Build systems\r\nSigned in as ZqOwnerName\r\nGreat team\r\n"
	page, jobs := scrubIngestBatch(inbox.Page{URL: "https://careers.acme.com/s", Title: "Jobs at Acme"},
		[]inbox.Job{{Title: "Engineer", Company: "Acme", Location: "Remote", Snippet: clean}, {Title: "Engineer", Snippet: leaky}}, ident)
	if page.Title != "Jobs at Acme" {
		t.Errorf("page title = %q", page.Title)
	}
	if jobs[0].Snippet != clean {
		t.Errorf("clean snippet changed:\n got %q\nwant %q", jobs[0].Snippet, clean)
	}
	if want := "Build systems\r\nGreat team"; jobs[1].Snippet != want {
		t.Errorf("leaky snippet = %q, want %q", jobs[1].Snippet, want)
	}
	for _, s := range []string{"", "\n", "ZqOwnerName", "\r\nZqOwnerName\r\n"} {
		_, got := scrubIngestBatch(inbox.Page{}, []inbox.Job{{Title: "x", Snippet: s}}, ident)
		if strings.Contains(got[0].Snippet, "ZqOwnerName") {
			t.Errorf("snippet %q leaked: %q", s, got[0].Snippet)
		}
	}
}

// ingestOwnerWords writes one owner word to the tracking words file, so the
// ingest's owner identity names it.
func ingestOwnerWords(t *testing.T, cfgPath, stateDir, word string) {
	t.Helper()
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	dir := track.Dir(cfg, stateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, track.WordsFile), []byte(word+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Job and page URLs are scrubbed before anything is spooled (ports #705's URL
// scrub). A job URL is never rewritten where its key sees it: a credential
// parameter, or one whose value names the owner or holds an email, refuses
// the job at its own request index, as does a path that names the owner. A
// 10-digit job id is a job id, not a phone number; ad trackers and clean URLs
// are kept as they were.
func TestIngestScrubsJobAndPageURLs(t *testing.T) {
	const leakReason = "url names the owner or holds a contact" // ingestURLLeakReason
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	ingestOwnerWords(t, cfgPath, stateDir, "ZqTrackOwner")

	jobs := []ij{
		{"title": "Engineer 0", "company": "Acme", "url": "https://boards.acme.example/jobs/4567890123?gh_jid=4567890123&session_id=s1&first_name=Zq&ref=feed#apply"},
		{"title": "", "company": "Acme", "url": "https://boards.acme.example/jobs/1"},
		{"title": "Engineer 2", "company": "Acme", "url": "https://boards.acme.example/u/zqtrackowner/jobs/9"},
		{"title": "Engineer 3", "company": "Acme", "url": "https://boards.acme.example/jobs/4567890123?ref=feed&gh_jid=4567890123&email=someone@other.test"},
		{"title": "Engineer 4", "company": "Acme", "url": "https://boards.acme.example/jobs/77?note=ZqTrackOwner&dept=eng"},
		{"title": "Engineer 5", "company": "Acme", "url": "https://boards.acme.example/jobs/view/3987654321?trk=public_jobs"},
		{"title": "Engineer 6", "company": "Acme", "url": "https://boards.acme.example/jobs/88?contact=a.b@other.test"},
	}
	page := "https://boards.acme.example/search?q=eng&email=someone@other.test&mobile_number=5551234567"
	out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, page, false, jobs))
	if out.Queued != 1 || out.Duplicates != 0 {
		t.Fatalf("queued %d duplicates %d, want 1 and 0:\n%s", out.Queued, out.Duplicates, stdout)
	}
	// Index 0 carries session_id (a credential its key reads), 1 has no title,
	// and 2, 3, 4 and 6 name the owner or hold a contact.
	wantReason := map[int]string{0: ingestURLKeyReason, 2: leakReason, 3: leakReason, 4: leakReason, 6: leakReason}
	if len(out.Rejected) != 6 {
		t.Fatalf("rejected = %+v, want indexes 0, 1, 2, 3, 4 and 6", out.Rejected)
	}
	for _, r := range out.Rejected {
		if want, ok := wantReason[r.Index]; (ok && r.Reason != want) || (!ok && r.Index != 1) {
			t.Errorf("index %d rejected with %q", r.Index, r.Reason)
		}
	}
	for _, secret := range []string{"ZqTrackOwner", "zqtrackowner", "someone@other", "a.b@other", "session_id", "first_name", "5551234567"} {
		if strings.Contains(stdout, secret) {
			t.Errorf("reply holds %q:\n%s", secret, stdout)
		}
	}
	got := map[string]bool{}
	for _, r := range ledgerRecords(t, stateDir) {
		got[r.Posting.URL] = true
		blob, _ := json.Marshal(r)
		for _, secret := range []string{"ZqTrackOwner", "zqtrackowner", "someone@other", "a.b@other", "session_id", "first_name", "5551234567"} {
			if strings.Contains(string(blob), secret) {
				t.Errorf("ledger record %s holds %q", r.Key, secret)
			}
		}
	}
	if len(got) != 1 || !got["https://boards.acme.example/jobs/view/3987654321?trk=public_jobs"] {
		t.Errorf("ledger postings %v, want only the same-site 10-digit job link, tracker kept", got)
	}

	// A page URL whose path names the owner refuses the batch: nothing is spooled.
	cfgPath2, stateDir2 := setup(t)
	mustCode(t, 0, "init")
	ingestOwnerWords(t, cfgPath2, stateDir2, "ZqTrackOwner")
	_, stdout, _ = ingestCLI(t, 2, ingestPayload(t, "https://boards.acme.example/u/ZqTrackOwner/saved", false, ingestJobs("boards.acme.example", 1)))
	if !strings.Contains(stdout, leakReason) || strings.Contains(stdout, "ZqTrackOwner") {
		t.Errorf("leaking page URL reply = %s", stdout)
	}
	if n := spooled(t, stateDir2); n != 0 {
		t.Errorf("spooled %d batches for a page URL that names the owner", n)
	}
}

// spoolBytes is every byte under the inbox spool, bad files included.
func spoolBytes(t *testing.T, stateDir string) string {
	t.Helper()
	var sb strings.Builder
	err := filepath.WalkDir(filepath.Join(stateDir, inbox.Dir), func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, rerr := os.ReadFile(p)
		sb.Write(b)
		return rerr
	})
	if err != nil {
		t.Fatal(err)
	}
	return sb.String()
}

// A parameter name counts in its joined and its split forms: user_id, userId
// and e_mail are credentials like userid and email, f_name and cell_phone are
// personal like fname and cellphone. The job-naming parameters
// (joburl.IDParams) and plain filters are neither.
func TestSensitiveParamSplitForms(t *testing.T) {
	for _, k := range []string{"userid", "user_id", "userId", "userID", "UserId", "user-id", "user.id",
		"user_name", "e_mail", "pass_word", "api_key", "secret_key", "match_token"} {
		if !credentialParam(k) || personalParam(k) {
			t.Errorf("%q: credential %v personal %v, want a credential", k, credentialParam(k), personalParam(k))
		}
	}
	for _, k := range []string{"cell_phone", "f_name", "first_name", "lastName", "mobile_number", "candidate_type", "applicantSource", "phone"} {
		if credentialParam(k) || !personalParam(k) {
			t.Errorf("%q: credential %v personal %v, want personal", k, credentialParam(k), personalParam(k))
		}
	}
	for _, k := range []string{"job_id", "jobId", "jobid", "gh_jid", "jid", "req_id", "career_job_req_id", "currentJobId",
		"id", "user", "name", "mobile", "sort_key", "jobKey", "keywords", "assess_id", "process_id", "user_type", "for"} {
		if credentialParam(k) || personalParam(k) {
			t.Errorf("%q: credential %v personal %v, want neither", k, credentialParam(k), personalParam(k))
		}
	}
}

// The scrub never drops a parameter the posting identity reads (joburl
// IDParams, and for/token on a Greenhouse embedded form), however its name
// reads: two embedded forms on one board stay two postings. A job-naming
// parameter whose value names the owner refuses the job rather than re-key it,
// and a user id beside a job-naming parameter refuses the job too.
func TestIngestScrubKeepsPostingIdentityParams(t *testing.T) {
	const leakReason = "url names the owner or holds a contact" // ingestURLLeakReason
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	ingestOwnerWords(t, cfgPath, stateDir, "ZqTrackOwner")
	jobs := []ij{
		{"title": "Engineer 0", "company": "Acme", "url": "https://boards.greenhouse.io/embed/job_app?for=acme&token=4012345"},
		{"title": "Engineer 1", "company": "Acme", "url": "https://boards.greenhouse.io/embed/job_app?for=acme&token=4012346"},
		{"title": "Engineer 2", "company": "Acme", "url": "https://boards.acme.example/careers?gh_jid=4012347&user_id=99887766"},
		{"title": "Engineer 3", "company": "Acme", "url": "https://boards.acme.example/careers?jid=ZqTrackOwner"},
		{"title": "Engineer 4", "company": "Acme", "url": "https://boards.acme.example/careers?job_id=4012348&userId=99887766"},
	}
	out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, "", false, jobs))
	if out.Queued != 2 || out.Duplicates != 0 {
		t.Fatalf("queued %d duplicates %d, want 2 and 0:\n%s", out.Queued, out.Duplicates, stdout)
	}
	if len(out.Rejected) != 3 || out.Rejected[0].Index != 2 || out.Rejected[0].Reason != ingestURLKeyReason ||
		out.Rejected[1].Index != 3 || out.Rejected[1].Reason != leakReason ||
		out.Rejected[2].Index != 4 || out.Rejected[2].Reason != ingestURLKeyReason {
		t.Fatalf("rejected = %+v, want index 2 and 4 (%s) and 3 (%s)", out.Rejected, ingestURLKeyReason, leakReason)
	}
	got := map[string]bool{}
	for _, r := range ledgerRecords(t, stateDir) {
		got[r.Posting.URL] = true
	}
	for _, want := range []string{
		"https://boards.greenhouse.io/embed/job_app?for=acme&token=4012345",
		"https://boards.greenhouse.io/embed/job_app?for=acme&token=4012346",
	} {
		if !got[want] {
			t.Errorf("ledger has no posting at %s; got %v", want, got)
		}
	}
	for u := range got {
		if strings.Contains(u, "99887766") || strings.Contains(strings.ToLower(u), "zqtrackowner") {
			t.Errorf("ledger URL %s keeps a user id or the owner", u)
		}
	}
}

// A nonempty page URL that cannot be inspected (no host, does not parse, or a
// query url.ParseQuery refuses) refuses the batch: nothing reaches the spool,
// even with the ledger held. A job URL with an unparsable query pair keeps no
// part of that pair. A clean page query is spooled byte for byte.
func TestIngestRefusesUncheckablePageURL(t *testing.T) {
	for name, page := range map[string]string{
		"no host":           "/u/ZqTrackOwner?email=someone@other.test",
		"does not parse":    "https://boards.acme.example/%zz/ZqTrackOwner?email=someone@other.test",
		"semicolon query":   "https://boards.acme.example/search?email=someone@other.test;foo=bar",
		"bad escape query":  "https://boards.acme.example/search?q=eng&e=someone@other.test%zz",
		"port no host name": "https://:443/search?email=someone@other.test",
	} {
		t.Run(name, func(t *testing.T) {
			cfgPath, stateDir := setup(t)
			mustCode(t, 0, "init")
			ingestOwnerWords(t, cfgPath, stateDir, "ZqTrackOwner")
			held, err := ledger.Open(filepath.Join(stateDir, "ledger"))
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			_, stdout, _ := ingestCLI(t, 2, ingestPayload(t, page, false, ingestJobs("boards.acme.example", 1)))
			if !strings.Contains(stdout, "page.url") {
				t.Errorf("reply does not name the page URL: %s", stdout)
			}
			spool := spoolBytes(t, stateDir)
			for _, secret := range []string{"someone@other", "ZqTrackOwner", "zqtrackowner"} {
				if strings.Contains(stdout, secret) || strings.Contains(spool, secret) {
					t.Errorf("%q reached the reply or the spool:\n%s\n%s", secret, stdout, spool)
				}
			}
			if n := spooled(t, stateDir); n != 0 {
				t.Errorf("spooled %d batches", n)
			}
		})
	}

	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	held, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	const clean = "https://boards.acme.example/search?q=eng&location=Remote&page=2"
	jobs := []ij{{"title": "Engineer", "company": "Acme", "url": "https://boards.acme.example/jobs/5?email=someone@other.test;x=1&dept=eng"}}
	out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, clean, false, jobs))
	if out.Queued != 1 {
		t.Fatalf("queued %d, want 1:\n%s", out.Queued, stdout)
	}
	spool := spoolBytes(t, stateDir)
	if strings.Contains(spool, "someone@other") {
		t.Errorf("the job URL's unparsable pair reached the spool:\n%s", spool)
	}
	if !strings.Contains(spool, `"url":"https://boards.acme.example/search?q=eng\u0026location=Remote\u0026page=2"`) {
		t.Errorf("clean page URL not spooled byte for byte:\n%s", spool)
	}
}

// Save search refuses a search the scrub narrowed: a parameter dropped for its
// value (it named the owner) would make the scheduled board broader than the
// one the user chose. The jobs still queue and no board is saved.
func TestIngestSaveSearchRefusesAScrubRewrittenSearch(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	ingestOwnerWords(t, cfgPath, stateDir, "ZqTrackOwner")
	stubPageRobots(t, true, nil)
	page := "https://careers.acme.com/search?q=ZqTrackOwner&location=Remote"
	out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, page, true, ingestJobs("careers.acme.com", 3)))
	if out.Search.Status != searchInvalid || out.Search.Reason == "" {
		t.Fatalf("search %+v, want %s with a reason:\n%s", out.Search, searchInvalid, stdout)
	}
	if out.Queued != 3 {
		t.Errorf("queued %d, want 3", out.Queued)
	}
	if n := len(watchlistOf(t, cfgPath).Watchlist); n != 0 {
		t.Errorf("%d boards saved for a search the scrub rewrote", n)
	}
	if strings.Contains(strings.ToLower(stdout), "zqtrackowner") {
		t.Errorf("reply names the owner:\n%s", stdout)
	}
	for _, r := range ledgerRecords(t, stateDir) {
		if !strings.HasPrefix(string(r.Key), "pg:"+scrapeToken("careers.acme.com")+":") {
			t.Errorf("key %s is not under the scrape token", r.Key)
		}
	}

	// A search whose only drop is a credential name is the saved board as
	// before (trackingParam already dropped it from saved URLs).
	out, _, _ = ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=engineer&session_id=2", true, ingestJobs("careers.acme.com", 3)))
	if out.Search.Status != searchAdded {
		t.Fatalf("credential-only rewrite: search %+v, want %s", out.Search, searchAdded)
	}
}

// A job link is keyed by its URL as sent, or it is not queued: a link whose
// scrub would change its canonical URL (a credential-named parameter, or one
// whose value names the owner or holds a contact) is refused at its index, and
// the other jobs still queue. What the canonical URL drops anyway (userinfo,
// fragment, an owner-valued utm_*) is scrubbed and the job queues. A
// personal-named filter whose value holds no owner or contact data stays.
func TestIngestRefusesAJobLinkTheScrubWouldRekey(t *testing.T) {
	const host = "boards.acme.example"
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	ingestOwnerWords(t, cfgPath, stateDir, "ZqTrackOwner")
	jobs := []ij{
		{"title": "Engineer 0", "company": "Acme", "url": "https://" + host + "/careers/jobs/5?session_id=s1"},
		{"title": "Engineer 1", "company": "Acme", "url": "https://" + host + "/careers/jobs/6?utm_source=ZqTrackOwner&dept=eng#apply"},
		{"title": "Engineer 2", "company": "Acme", "url": "https://u:pw@" + host + "/careers/jobs/7"},
		{"title": "Engineer 3", "company": "Acme", "url": "https://" + host + "/careers/jobs/8?user_id=99887766"},
		{"title": "Engineer 4", "company": "Acme", "url": "https://" + host + "/careers/jobs/9?note=ZqTrackOwner"},
		{"title": "Engineer 5", "company": "Acme", "url": "https://" + host + "/careers/jobs/10?candidate_type=experienced"},
		{"title": "Engineer 6", "company": "Acme", "url": "https://" + host + "/careers/jobs/11?contact_number=512-555-0100"},
		{"title": "Engineer 7", "company": "Acme", "url": "https://" + host + "/careers/jobs/5"},
		{"title": "Engineer 8", "company": "Acme", "url": "https://:443/careers/jobs/12"},
	}
	out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, "", false, jobs))
	if out.Queued != 4 || out.Duplicates != 0 {
		t.Fatalf("queued %d duplicates %d, want 4 and 0:\n%s", out.Queued, out.Duplicates, stdout)
	}
	want := map[int]string{0: ingestURLKeyReason, 3: ingestURLKeyReason, 4: ingestURLLeakReason, 6: ingestURLLeakReason, 8: ingestURLUncheckedReason}
	if len(out.Rejected) != len(want) {
		t.Fatalf("rejected %+v, want indexes 0, 3, 4, 6 and 8", out.Rejected)
	}
	for _, r := range out.Rejected {
		if want[r.Index] != r.Reason {
			t.Errorf("index %d rejected with %q, want %q", r.Index, r.Reason, want[r.Index])
		}
	}
	got := map[string]bool{}
	for _, r := range ledgerRecords(t, stateDir) {
		got[r.Posting.URL] = true
		blob, _ := json.Marshal(r)
		for _, secret := range []string{"zqtrackowner", "session_id", "99887766", "512-555-0100", "pw@"} {
			if strings.Contains(strings.ToLower(string(blob)), secret) {
				t.Errorf("ledger record %s holds %q", r.Key, secret)
			}
		}
	}
	for _, u := range []string{
		"https://" + host + "/careers/jobs/6?dept=eng",
		"https://" + host + "/careers/jobs/7",
		"https://" + host + "/careers/jobs/10?candidate_type=experienced",
		"https://" + host + "/careers/jobs/5",
	} {
		if !got[u] {
			t.Errorf("ledger has no posting at %s; got %v", u, got)
		}
	}
	if strings.Contains(strings.ToLower(stdout), "zqtrackowner") || strings.Contains(stdout, "99887766") {
		t.Errorf("reply holds a scrubbed value:\n%s", stdout)
	}
}

// On a Greenhouse embedded form only the single token Normalize reads as the
// posting id is kept. A second token value, or a token that is not a posting
// id, is an opaque credential: the job is refused, not stored with it.
func TestIngestGreenhouseEmbedKeepsOnlyItsPostingToken(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	const embed = "https://boards.greenhouse.io/embed/job_app?for=acme&"
	jobs := []ij{
		{"title": "Engineer 0", "company": "Acme", "url": embed + "token=4012345"},
		{"title": "Engineer 1", "company": "Acme", "url": embed + "token=4012346&token=OpaqueSecretValue"},
		{"title": "Engineer 2", "company": "Acme", "url": embed + "token=NotAnIdValue"},
	}
	out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, "", false, jobs))
	if out.Queued != 1 || len(out.Rejected) != 2 || out.Rejected[0].Index != 1 || out.Rejected[1].Index != 2 ||
		out.Rejected[0].Reason != ingestURLKeyReason || out.Rejected[1].Reason != ingestURLKeyReason {
		t.Fatalf("queued %d rejected %+v, want 1 queued and indexes 1 and 2 refused:\n%s", out.Queued, out.Rejected, stdout)
	}
	recs := ledgerRecords(t, stateDir)
	if len(recs) != 1 || recs[0].Posting.URL != embed+"token=4012345" {
		t.Fatalf("ledger %+v, want the single-token embed only", recs)
	}
	for _, r := range recs {
		blob, _ := json.Marshal(r)
		if strings.Contains(string(blob), "OpaqueSecretValue") || strings.Contains(string(blob), "NotAnIdValue") {
			t.Errorf("ledger keeps an opaque token: %s", blob)
		}
	}
}

// The job URL bound applies to the link as sent: a link over inbox.MaxURL is
// refused even when the scrub or the canonical form would bring it under.
func TestIngestJobURLLengthIsCheckedAsSent(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")
	long := strings.Repeat("a", inbox.MaxURL)
	jobs := []ij{
		{"title": "Engineer 0", "company": "Acme", "url": "https://boards.acme.example/jobs/1#" + long},
		{"title": "Engineer 1", "company": "Acme", "url": "https://boards.acme.example/jobs/2?session_id=" + long},
		{"title": "Engineer 2", "company": "Acme", "url": "https://boards.acme.example/jobs/3"},
	}
	out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, "", false, jobs))
	if out.Queued != 1 || len(out.Rejected) != 2 {
		t.Fatalf("queued %d rejected %+v, want 1 and 2:\n%s", out.Queued, out.Rejected, stdout)
	}
	for _, r := range out.Rejected {
		if !strings.Contains(r.Reason, "exceeds") {
			t.Errorf("index %d rejected with %q, want the size bound", r.Index, r.Reason)
		}
	}
}

// A saved search is refused only when the scrub cut a parameter the saved
// board would keep. An owner-valued tracker, which the saved URL drops anyway,
// leaves the search as chosen: it is saved, and the owner value reaches
// neither the config nor the spool. A personal-named filter with no owner or
// contact value is part of the search and is saved; one holding a contact is
// cut, so the search is refused.
func TestIngestSaveSearchIgnoresADroppedTracker(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	ingestOwnerWords(t, cfgPath, stateDir, "ZqTrackOwner")
	stubPageRobots(t, true, nil)
	out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=engineer&utm_source=ZqTrackOwner", true, ingestJobs("careers.acme.com", 3)))
	if out.Search.Status != searchAdded || out.Search.URL != "https://careers.acme.com/search?q=engineer" {
		t.Fatalf("owner-valued tracker: search %+v, want %s at the q=engineer URL:\n%s", out.Search, searchAdded, stdout)
	}
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(cfgBytes)+spoolBytes(t, stateDir)+stdout), "zqtrackowner") {
		t.Error("the owner-valued tracker reached the config, the spool or the reply")
	}

	cfgPath, _ = setup(t)
	mustCode(t, 0, "init")
	stubPageRobots(t, true, nil)
	out, stdout, _ = ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=engineer&candidate_type=experienced", true, ingestJobs("careers.acme.com", 3)))
	if out.Search.Status != searchAdded || !strings.Contains(out.Search.URL, "candidate_type=experienced") {
		t.Fatalf("personal-named filter: search %+v, want %s keeping the filter:\n%s", out.Search, searchAdded, stdout)
	}
	if wl := watchlistOf(t, cfgPath).Watchlist; len(wl) != 1 || !strings.Contains(wl[0].URL, "candidate_type=experienced") {
		t.Errorf("saved boards %+v, want the filter kept", wl)
	}

	setup(t)
	mustCode(t, 0, "init")
	stubPageRobots(t, true, nil)
	out, stdout, _ = ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=engineer&contact_number=512-555-0100", true, ingestJobs("careers.acme.com", 3)))
	if out.Search.Status != searchInvalid || strings.Contains(stdout, "512-555-0100") {
		t.Fatalf("contact-valued filter: search %+v, want %s:\n%s", out.Search, searchInvalid, stdout)
	}
}

// An owner word split by an escape or a '+' is still the owner word: a path is
// checked whole and per escaped segment, as sent and decoded, and a query pair
// as sent as well as decoded ("ZqTrack+Owner" decodes to a space the owner
// matcher does not join). A clean escaped segment stays as sent.
func TestIngestOwnerWordSplitByAnEscapeIsRefused(t *testing.T) {
	const leakReason = "url names the owner or holds a contact" // ingestURLLeakReason
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	ingestOwnerWords(t, cfgPath, stateDir, "ZqTrackOwner")
	// The ledger is held so the batch stays in the spool to be read.
	held, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	jobs := []ij{
		{"title": "Engineer 0", "company": "Acme", "url": "https://boards.acme.example/u/ZqTrack%2FOwner/jobs/9"},
		{"title": "Engineer 1", "company": "Acme", "url": "https://boards.acme.example/u/zqtrack%2fowner/jobs/10"},
		{"title": "Engineer 2", "company": "Acme", "url": "https://boards.acme.example/jobs/11?note=ZqTrack+Owner"},
		{"title": "Engineer 3", "company": "Acme", "url": "https://boards.acme.example/jobs/12?ZqTrack+Owner=1"},
		{"title": "Engineer 4", "company": "Acme", "url": "https://boards.acme.example/jobs/13?note=ZqTrack%2DOwner"},
		{"title": "Engineer 5", "company": "Acme", "url": "https://zqtrack-owner.acme.example/jobs/14"},
		{"title": "Engineer 6", "company": "Acme", "url": "https://boards.acme.example/u/eng%2Fplatform/jobs/15?team=a+b"},
	}
	out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, "", false, jobs))
	if out.Queued != 1 {
		t.Errorf("queued %d, want 1 (only the clean escaped link):\n%s", out.Queued, stdout)
	}
	got := map[int]string{}
	for _, r := range out.Rejected {
		got[r.Index] = r.Reason
	}
	for i := 0; i <= 5; i++ {
		if got[i] != leakReason {
			t.Errorf("job %d: reason %q, want %q", i, got[i], leakReason)
		}
	}
	if strings.Contains(strings.ToLower(spoolBytes(t, stateDir)+stdout), "zqtrack") {
		t.Error("the owner word reached the spool or the reply")
	}
	if !strings.Contains(spoolBytes(t, stateDir), "eng%2Fplatform/jobs/15?team=a+b") {
		t.Errorf("the clean escaped link was not kept as sent:\n%s", spoolBytes(t, stateDir))
	}

	// A page whose path hides the owner word behind an escape refuses the
	// batch; a page whose query pair does is scrubbed of that pair.
	n := spooled(t, stateDir)
	_, stdout, _ = ingestCLI(t, 2, ingestPayload(t, "https://boards.acme.example/t/ZqTrack%2FOwner/search?q=eng", false, ingestJobs("boards.acme.example", 2)))
	if strings.Contains(strings.ToLower(stdout), "zqtrack") || spooled(t, stateDir) != n {
		t.Errorf("escaped path page: reply names the owner or a batch was spooled:\n%s", stdout)
	}
	ingestCLI(t, 0, ingestPayload(t, "https://boards.acme.example/search?q=ZqTrack+Owner&dept=eng", false, ingestJobs("boards.acme.example", 2)))
	if sp := spoolBytes(t, stateDir); strings.Contains(strings.ToLower(sp), "zqtrack") || !strings.Contains(sp, "/search?dept=eng\"") {
		t.Errorf("'+'-split page pair not dropped:\n%s", sp)
	}
}

// The page scrub removes a pair from the query as sent and keeps every other
// pair byte for byte, in order, so a scrubbed page is never longer than the
// page sent. A page the scrub would still grow past the page bound (a path
// url.URL re-escapes) is refused as page.url, with its reason, not by the spool.
func TestIngestPageScrubKeepsKeptPairsAsSent(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	// The ledger is held so the batch stays in the spool to be read.
	held, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	slashes := strings.Repeat("/", 900)
	page := "https://boards.acme.example/search?q=" + slashes + "&session_id=x"
	out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, page, false, ingestJobs("boards.acme.example", 2)))
	if out.Queued != 2 {
		t.Fatalf("queued %d, want 2:\n%s", out.Queued, stdout)
	}
	sp := spoolBytes(t, stateDir)
	if !strings.Contains(sp, "/search?q="+slashes+"\"") || strings.Contains(sp, "session_id") {
		t.Errorf("page not kept as sent less session_id:\n%.300s", sp)
	}

	n := spooled(t, stateDir)
	ingestCLI(t, 0, ingestPayload(t, "https://boards.acme.example/search?b=2&a=%7e&session_id=x&c=x+y&&d", false, ingestJobs("boards.acme.example", 2)))
	want := strings.ReplaceAll("/search?b=2&a=%7e&c=x+y&&d", "&", `\u0026`) + "\""
	if sp := spoolBytes(t, stateDir); !strings.Contains(sp, want) {
		t.Errorf("kept pairs re-encoded or reordered:\n%.400s", sp)
	}

	grown := "https://boards.acme.example/" + strings.Repeat("\u00e9", 700) + "?session_id=x"
	_, stdout, _ = ingestCLI(t, 2, ingestPayload(t, grown, false, ingestJobs("boards.acme.example", 2)))
	if !strings.Contains(stdout, "page.url") || !strings.Contains(stdout, "2048") {
		t.Errorf("reply does not name the page bound:\n%s", stdout)
	}
	if got := spooled(t, stateDir); got != n+1 {
		t.Errorf("%d batches spooled, want %d: a page over the bound was spooled", got, n+1)
	}
}

// A Save Search repeat of a page already saved as a pg board keeps the board's
// token when the scrub now changes the page (a new owner word in its search, a
// parameter newly read as a credential): the jobs fold under the saved board,
// as their first sighting did, and nothing new is saved. A page that is more
// than one saved board refuses the batch rather than pick one or fold under the
// scrape token.
func TestIngestSaveSearchKeepsTheRawPagesBoard(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	stubPageRobots(t, true, nil)
	page := "https://careers.acme.com/search?q=ZqNewOwner&location=Remote"
	out, _, _ := ingestCLI(t, 0, ingestPayload(t, page, true, ingestJobs("careers.acme.com", 3)))
	if out.Search.Status != searchAdded || out.Search.Token != "careers-acme-com" {
		t.Fatalf("first save: %+v", out.Search)
	}
	before := len(ledgerRecords(t, stateDir))

	ingestOwnerWords(t, cfgPath, stateDir, "ZqNewOwner")
	out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, page, true, ingestJobs("careers.acme.com", 3)))
	if out.Search.Status != searchExists || out.Search.Token != "careers-acme-com" || out.Queued != 3 {
		t.Fatalf("repeat after the owner word: queued %d, search %+v:\n%s", out.Queued, out.Search, stdout)
	}
	if strings.Contains(strings.ToLower(stdout), "zqnewowner") {
		t.Errorf("reply names the owner:\n%s", stdout)
	}
	recs := ledgerRecords(t, stateDir)
	if len(recs) != before {
		t.Errorf("%d records, want %d: the repeat keyed its jobs apart", len(recs), before)
	}
	for _, r := range recs {
		if !strings.HasPrefix(string(r.Key), "pg:careers-acme-com:") {
			t.Errorf("key %s is not under the saved board", r.Key)
		}
	}
	if n := len(watchlistOf(t, cfgPath).Watchlist); n != 1 {
		t.Errorf("%d boards, want 1", n)
	}

	// A parameter newly read as a credential: the saved URL kept user_id.
	cfgPath, stateDir = setup(t)
	mustCode(t, 0, "init")
	stubPageRobots(t, true, nil)
	ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=engineer", true, ingestJobs("careers.acme.com", 2)))
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Watchlist[0].URL = "https://careers.acme.com/search?q=engineer&user_id=7"
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	out, stdout, _ = ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=engineer&user_id=7", true, ingestJobs("careers.acme.com", 2)))
	if out.Search.Status != searchExists || out.Search.Token != "careers-acme-com" {
		t.Fatalf("credential-cut repeat: search %+v:\n%s", out.Search, stdout)
	}
	if n := len(watchlistOf(t, cfgPath).Watchlist); n != 1 {
		t.Errorf("%d boards after the credential-cut repeat, want 1", n)
	}
	for _, r := range ledgerRecords(t, stateDir) {
		if !strings.HasPrefix(string(r.Key), "pg:careers-acme-com:") {
			t.Errorf("key %s is not under the saved board", r.Key)
		}
	}

	// Two saved boards the page as sent is: refused, nothing queued.
	cfgPath, stateDir = setup(t)
	mustCode(t, 0, "init")
	stubPageRobots(t, true, nil)
	ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=engineer", true, ingestJobs("careers.acme.com", 2)))
	ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=designer", true, ingestJobs("careers.acme.com", 2)))
	cfg, err = config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Watchlist[0].URL = "https://careers.acme.com/search?q=engineer&user_id=1"
	cfg.Watchlist[1].URL = "https://careers.acme.com/search?q=engineer&session_id=9"
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	n0 := len(ledgerRecords(t, stateDir))
	heldLed, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	s0 := spooled(t, stateDir)
	_, stdout, _ = ingestCLI(t, 2, ingestPayload(t, "https://careers.acme.com/search?q=engineer&user_id=1&session_id=9", true, ingestJobs("careers.acme.com", 3)))
	if !strings.Contains(stdout, "more than one saved") {
		t.Errorf("reply does not say why:\n%s", stdout)
	}
	if s := spooled(t, stateDir); s != s0 {
		t.Errorf("%d batches spooled, want %d: an ambiguous page spooled", s, s0)
	}
	heldLed.Close()
	if n := len(ledgerRecords(t, stateDir)); n != n0 {
		t.Errorf("%d records, want %d: an ambiguous page queued", n, n0)
	}
	if n := len(watchlistOf(t, cfgPath).Watchlist); n != 2 {
		t.Errorf("%d boards, want 2", n)
	}

	// A page with no saved board behaves as before: the cut search is not
	// saved and the jobs queue under the scrape token
	// (TestIngestSaveSearchRefusesAScrubRewrittenSearch).
}

// Watchlist reload after loadOwnerIdentity and re-verification before
// inbox.Write ensure a concurrent `watchlist remove --keep-postings` does not
// bind jobs to a removed board. A missing config file (first run) still works.
func TestIngestWatchlistReloadAndReverifyHeldBoard(t *testing.T) {
	const pageURL = "https://careers.acme.com/search?q=ZqNewOwner&location=Remote"

	// 1. Board removed during loadOwnerIdentity (before heldPageBoard).
	t.Run("removed during owner identity load", func(t *testing.T) {
		cfgPath, stateDir := setup(t)
		mustCode(t, 0, "init")
		stubPageRobots(t, true, nil)
		ingestCLI(t, 0, ingestPayload(t, pageURL, true, ingestJobs("careers.acme.com", 2)))
		ingestOwnerWords(t, cfgPath, stateDir, "ZqNewOwner")

		oldLoad := ingestLoadOwnerIdentity
		t.Cleanup(func() { ingestLoadOwnerIdentity = oldLoad })
		ingestLoadOwnerIdentity = func(ctx context.Context, cfg config.Config, dir string, cat contacts.Store) (*ownerIdentity, error) {
			ident, err := oldLoad(ctx, cfg, dir, cat)
			if err != nil {
				return nil, err
			}
			// Simulate concurrent `watchlist remove --keep-postings`.
			c, lerr := config.Load(cfgPath)
			if lerr != nil {
				return nil, lerr
			}
			c.Watchlist = nil
			if serr := config.Save(cfgPath, c); serr != nil {
				return nil, serr
			}
			return ident, nil
		}

		out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, pageURL, true, ingestJobs("careers.acme.com", 2)))
		if out.Search.Status != searchInvalid {
			t.Fatalf("search %+v, want %s after concurrent removal:\n%s", out.Search, searchInvalid, stdout)
		}
		wantPrefix := "pg:" + scrapeToken("careers.acme.com") + ":"
		foundScrape := false
		for _, r := range ledgerRecords(t, stateDir) {
			if strings.HasPrefix(string(r.Key), wantPrefix) {
				foundScrape = true
			}
		}
		if !foundScrape {
			t.Errorf("jobs did not fold under scrape token %s after concurrent removal", wantPrefix)
		}
	})

	// 2. Board removed after heldPageBoard matched, right before inbox.Write.
	t.Run("removed before inbox write", func(t *testing.T) {
		cfgPath, stateDir := setup(t)
		mustCode(t, 0, "init")
		stubPageRobots(t, true, nil)
		ingestCLI(t, 0, ingestPayload(t, pageURL, true, ingestJobs("careers.acme.com", 2)))
		ingestOwnerWords(t, cfgPath, stateDir, "ZqNewOwner")

		oldHook := ingestBeforeInboxWrite
		t.Cleanup(func() { ingestBeforeInboxWrite = oldHook })
		ingestBeforeInboxWrite = func() {
			c, err := config.Load(cfgPath)
			if err != nil {
				t.Errorf("load config in hook: %v", err)
				return
			}
			c.Watchlist = nil
			if err := config.Save(cfgPath, c); err != nil {
				t.Errorf("save config in hook: %v", err)
			}
		}

		out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, pageURL, true, ingestJobs("careers.acme.com", 2)))
		if out.Search.Status != searchInvalid {
			t.Fatalf("search %+v, want %s after pre-write removal:\n%s", out.Search, searchInvalid, stdout)
		}
		wantPrefix := "pg:" + scrapeToken("careers.acme.com") + ":"
		foundScrape := false
		for _, r := range ledgerRecords(t, stateDir) {
			if strings.HasPrefix(string(r.Key), wantPrefix) {
				foundScrape = true
			}
		}
		if !foundScrape {
			t.Errorf("jobs did not fold under scrape token %s after pre-write removal", wantPrefix)
		}
	})

	// 3. Missing config file (os.ErrNotExist) on first run still queues cleanly.
	t.Run("missing config file", func(t *testing.T) {
		_, stateDir := setup(t)
		// Do not call `init`: config file does not exist.
		out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=engineer", true, ingestJobs("careers.acme.com", 2)))
		if out.Queued != 2 {
			t.Fatalf("queued %d, want 2 on missing config:\n%s", out.Queued, stdout)
		}
		if len(ledgerRecords(t, stateDir)) != 2 {
			t.Errorf("got %d ledger records, want 2", len(ledgerRecords(t, stateDir)))
		}
	})
}

// When both a clean board (?q=engineer) and a legacy board (?q=engineer&user_id=7)
// exist, repeating the legacy URL must count all raw matches and refuse as
// ambiguous regardless of watchlist order, rather than returning early on the
// exact scrubbed match.
func TestIngestHeldPageBoardLegacyPlusCleanAmbiguity(t *testing.T) {
	for _, cleanFirst := range []bool{true, false} {
		name := "legacy_first"
		if cleanFirst {
			name = "clean_first"
		}
		t.Run(name, func(t *testing.T) {
			cfgPath, stateDir := setup(t)
			mustCode(t, 0, "init")
			stubPageRobots(t, true, nil)
			ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=engineer", true, ingestJobs("careers.acme.com", 2)))
			ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=designer", true, ingestJobs("careers.acme.com", 2)))
			cfg, err := config.Load(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			if cleanFirst {
				cfg.Watchlist[0].URL = "https://careers.acme.com/search?q=engineer"
				cfg.Watchlist[1].URL = "https://careers.acme.com/search?q=engineer&user_id=7"
			} else {
				cfg.Watchlist[0].URL = "https://careers.acme.com/search?q=engineer&user_id=7"
				cfg.Watchlist[1].URL = "https://careers.acme.com/search?q=engineer"
			}
			if err := config.Save(cfgPath, cfg); err != nil {
				t.Fatal(err)
			}

			heldLed, err := ledger.Open(filepath.Join(stateDir, "ledger"))
			if err != nil {
				t.Fatal(err)
			}
			s0 := spooled(t, stateDir)
			_, stdout, _ := ingestCLI(t, 2, ingestPayload(t, "https://careers.acme.com/search?q=engineer&user_id=7", true, ingestJobs("careers.acme.com", 3)))
			if !strings.Contains(stdout, "more than one saved") {
				t.Errorf("reply does not report ambiguity:\n%s", stdout)
			}
			if s := spooled(t, stateDir); s != s0 {
				t.Errorf("%d batches spooled, want %d", s, s0)
			}
			heldLed.Close()

			// Repeating the clean URL itself matches only the clean board and succeeds.
			out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, "https://careers.acme.com/search?q=engineer", true, ingestJobs("careers.acme.com", 2)))
			if out.Search.Status != searchExists {
				t.Errorf("clean URL: search %+v, want %s:\n%s", out.Search, searchExists, stdout)
			}
		})
	}
}

// pageIsBoard compares escaped paths (so %2F stays distinct from /) and
// compares ordered query value slices for non-tracking keys (order and
// multiplicity matter), while still allowing extra trackingParam keys.
func TestHeldPageBoardEscapedPathAndQueryOrder(t *testing.T) {
	wl := []sources.Board{
		{ATS: posting.Page, Token: "escaped", URL: "https://careers.acme.com/search/a%2Fb?q=ZqOwner"},
		{ATS: posting.Page, Token: "ordered", URL: "https://careers.acme.com/search?tag=a&tag=b&q=ZqOwner"},
		{ATS: posting.Page, Token: "dup", URL: "https://careers.acme.com/jobs?tag=a&tag=a&q=ZqOwner"},
	}

	// Decoded path /search/a/b must NOT match escaped /search/a%2Fb.
	if b, n := heldPageBoard(wl, "https://careers.acme.com/search/a/b?q=ZqOwner", "https://careers.acme.com/search/a/b"); n != 0 {
		t.Errorf("decoded path matched %+v (n=%d), want 0", b, n)
	}
	// Exact escaped path DOES match.
	if b, n := heldPageBoard(wl, "https://careers.acme.com/search/a%2Fb?q=ZqOwner", "https://careers.acme.com/search/a%2Fb"); n != 1 || b.Token != "escaped" {
		t.Errorf("escaped path: got (%+v, %d), want (escaped, 1)", b, n)
	}

	// Reversed repeated query values must NOT match.
	if b, n := heldPageBoard(wl, "https://careers.acme.com/search?tag=b&tag=a&q=ZqOwner", "https://careers.acme.com/search?tag=b&tag=a"); n != 0 {
		t.Errorf("reversed query values matched %+v (n=%d), want 0", b, n)
	}
	// Same order with extra trackingParam DOES match.
	if b, n := heldPageBoard(wl, "https://careers.acme.com/search?tag=a&tag=b&q=ZqOwner&utm_source=x", "https://careers.acme.com/search?tag=a&tag=b&utm_source=x"); n != 1 || b.Token != "ordered" {
		t.Errorf("ordered query with tracker: got (%+v, %d), want (ordered, 1)", b, n)
	}

	// Different multiplicity (1 vs 2) must NOT match in either direction.
	if b, n := heldPageBoard(wl, "https://careers.acme.com/jobs?tag=a&q=ZqOwner", "https://careers.acme.com/jobs?tag=a"); n != 0 {
		t.Errorf("fewer repeated values matched %+v (n=%d), want 0", b, n)
	}
	if b, n := heldPageBoard(wl, "https://careers.acme.com/jobs?tag=a&tag=a&tag=a&q=ZqOwner", "https://careers.acme.com/jobs?tag=a&tag=a&tag=a"); n != 0 {
		t.Errorf("more repeated values matched %+v (n=%d), want 0", b, n)
	}
	// Exact multiplicity DOES match.
	if b, n := heldPageBoard(wl, "https://careers.acme.com/jobs?tag=a&tag=a&q=ZqOwner", "https://careers.acme.com/jobs?tag=a&tag=a"); n != 1 || b.Token != "dup" {
		t.Errorf("exact multiplicity: got (%+v, %d), want (dup, 1)", b, n)
	}
}

// A malformed sibling query pair on a job URL (which url.ParseQuery and
// posting.CanonicalURL ignore) must not taint a clean pair with the same key
// and cause false rekeys rejection. A parseable leaking sibling is still
// rejected, and owner data never reaches the spool or ledger.
func TestIngestMalformedSiblingQueryPairDoesNotTaintCleanKey(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	ingestOwnerWords(t, cfgPath, stateDir, "ZqTrackOwner")
	held, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	jobs := []ij{
		{"title": "Engineer 0", "company": "Acme", "url": "https://boards.acme.example/jobs/1?team=eng&team=ZqTrackOwner%zz"},
		{"title": "Engineer 1", "company": "Acme", "url": "https://boards.acme.example/jobs/2?team=eng&team=ZqTrackOwner;x=1"},
		{"title": "Engineer 2", "company": "Acme", "url": "https://boards.acme.example/jobs/3?team=eng&team=ZqTrackOwner"},
	}
	out, stdout, _ := ingestCLI(t, 0, ingestPayload(t, "", false, jobs))
	if out.Queued != 2 || len(out.Rejected) != 1 || out.Rejected[0].Index != 2 || out.Rejected[0].Reason != ingestURLLeakReason {
		t.Fatalf("queued %d rejected %+v, want 2 queued and index 2 refused with leak reason:\n%s", out.Queued, out.Rejected, stdout)
	}
	sp := spoolBytes(t, stateDir)
	if strings.Contains(strings.ToLower(sp+stdout), "zqtrackowner") {
		t.Errorf("owner word reached the spool or reply:\n%s\n%s", stdout, sp)
	}
	for _, want := range []string{
		"https://boards.acme.example/jobs/1?team=eng",
		"https://boards.acme.example/jobs/2?team=eng",
	} {
		if !strings.Contains(sp, want) {
			t.Errorf("spool missing clean job URL %s:\n%s", want, sp)
		}
	}
}

// SaveSearch refusal on searchCut depends on whether the selected adapter
// keeps the cut parameter: Workday ignores location (allowed) but keeps q
// (refused); Jibe keeps location (refused) but ignores dept (allowed). Raw
// owner words never reach config, spool, stdout, or stderr.
func TestIngestSaveSearchCutIsAdapterAware(t *testing.T) {
	// 1. Workday ignores `location`: cutting it still saves the board.
	t.Run("workday ignores cut location", func(t *testing.T) {
		cfgPath, stateDir := setup(t)
		mustCode(t, 0, "init")
		ingestOwnerWords(t, cfgPath, stateDir, "ZqTrackOwner")
		stubWorkdaySize(t, nil)
		page := "https://acme.wd5.myworkdayjobs.com/en-US/Careers?q=engineer&location=ZqTrackOwner"
		out, stdout, stderr := ingestCLI(t, 0, ingestPayload(t, page, true, ingestJobs("acme.wd5.myworkdayjobs.com", 2)))
		if out.Search.Status != searchAdded || out.Search.ATS != posting.Workday {
			t.Fatalf("workday ignored param: search %+v, want %s (%s):\n%s\n%s", out.Search, searchAdded, posting.Workday, stdout, stderr)
		}
		wl := watchlistOf(t, cfgPath).Watchlist
		if len(wl) != 1 || wl[0].ATS != posting.Workday || wl[0].Search != "engineer" {
			t.Errorf("saved watchlist %+v, want Workday board with Search=engineer", wl)
		}
		cfgBytes, _ := os.ReadFile(cfgPath)
		if strings.Contains(strings.ToLower(string(cfgBytes)+spoolBytes(t, stateDir)+stdout+stderr), "zqtrackowner") {
			t.Error("owner word reached config, spool, stdout, or stderr")
		}
	})

	// 2. Workday keeps `q`: cutting it refuses SaveSearch.
	t.Run("workday refuses cut q", func(t *testing.T) {
		cfgPath, stateDir := setup(t)
		mustCode(t, 0, "init")
		ingestOwnerWords(t, cfgPath, stateDir, "ZqTrackOwner")
		stubWorkdaySize(t, nil)
		page := "https://acme.wd5.myworkdayjobs.com/en-US/Careers?q=ZqTrackOwner"
		out, stdout, stderr := ingestCLI(t, 0, ingestPayload(t, page, true, ingestJobs("acme.wd5.myworkdayjobs.com", 2)))
		if out.Search.Status != searchInvalid {
			t.Fatalf("workday cut q: search %+v, want %s:\n%s", out.Search, searchInvalid, stdout)
		}
		if n := len(watchlistOf(t, cfgPath).Watchlist); n != 0 {
			t.Errorf("%d boards saved, want 0", n)
		}
		cfgBytes, _ := os.ReadFile(cfgPath)
		if strings.Contains(strings.ToLower(string(cfgBytes)+spoolBytes(t, stateDir)+stdout+stderr), "zqtrackowner") {
			t.Error("owner word reached config, spool, stdout, or stderr")
		}
	})

	// 3. Jibe keeps `location`: cutting it refuses SaveSearch.
	t.Run("jibe refuses cut location", func(t *testing.T) {
		cfgPath, stateDir := setup(t)
		mustCode(t, 0, "init")
		ingestOwnerWords(t, cfgPath, stateDir, "ZqTrackOwner")
		page := "https://acme.jibeapply.com/jobs?keywords=engineer&location=ZqTrackOwner"
		out, stdout, stderr := ingestCLI(t, 0, ingestPayload(t, page, true, ingestJobs("acme.jibeapply.com", 2)))
		if out.Search.Status != searchInvalid {
			t.Fatalf("jibe cut location: search %+v, want %s:\n%s", out.Search, searchInvalid, stdout)
		}
		if n := len(watchlistOf(t, cfgPath).Watchlist); n != 0 {
			t.Errorf("%d boards saved, want 0", n)
		}
		cfgBytes, _ := os.ReadFile(cfgPath)
		if strings.Contains(strings.ToLower(string(cfgBytes)+spoolBytes(t, stateDir)+stdout+stderr), "zqtrackowner") {
			t.Error("owner word reached config, spool, stdout, or stderr")
		}
	})

	// 4. Jibe ignores `dept`: cutting it still saves the board.
	t.Run("jibe ignores cut dept", func(t *testing.T) {
		cfgPath, stateDir := setup(t)
		mustCode(t, 0, "init")
		ingestOwnerWords(t, cfgPath, stateDir, "ZqTrackOwner")
		page := "https://acme.jibeapply.com/jobs?keywords=engineer&dept=ZqTrackOwner"
		out, stdout, stderr := ingestCLI(t, 0, ingestPayload(t, page, true, ingestJobs("acme.jibeapply.com", 2)))
		if out.Search.Status != searchAdded || out.Search.ATS != posting.Jibe {
			t.Fatalf("jibe ignored dept: search %+v, want %s (%s):\n%s\n%s", out.Search, searchAdded, posting.Jibe, stdout, stderr)
		}
		wl := watchlistOf(t, cfgPath).Watchlist
		if len(wl) != 1 || wl[0].ATS != posting.Jibe || wl[0].Search != "engineer" {
			t.Errorf("saved watchlist %+v, want Jibe board with Search=engineer", wl)
		}
		cfgBytes, _ := os.ReadFile(cfgPath)
		if strings.Contains(strings.ToLower(string(cfgBytes)+spoolBytes(t, stateDir)+stdout+stderr), "zqtrackowner") {
			t.Error("owner word reached config, spool, stdout, or stderr")
		}
	})
}
