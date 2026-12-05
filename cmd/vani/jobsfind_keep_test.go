package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// fakeClock is a resident clock (jobsResident.clock) that moves when told to,
// and by step after every reading.
type fakeClock struct {
	mu   sync.Mutex
	t    time.Time
	step time.Duration
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.t
	c.t = c.t.Add(c.step)
	return t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// keptFindServer is a server over a resident of e on a fake clock.
func keptFindServer(t *testing.T, e *env) (*jobsServer, *jobsResident, *fakeClock) {
	t.Helper()
	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Close() })
	clk := &fakeClock{t: jobsT0}
	res.clock = clk.now
	return newJobsServer(e, res, io.Discard), res, clk
}

// askServed is a find under s; with parity, the reply must be the command's.
func askServed(t *testing.T, s *jobsServer, e *env, page string, parity bool) jobFindJSON {
	t.Helper()
	resp := s.runOp("f", serveOps["find"], []string{"--url", page})
	if !resp.OK {
		t.Fatalf("%s: %+v", page, resp.Error)
	}
	if parity {
		if want := cliReply(t, e, (*env).jobsFind, "--url", page); string(resp.Result) != want {
			t.Fatalf("%s:\nserve: %s\nfind:  %s", page, resp.Result, want)
		}
	}
	var out jobFindJSON
	decodeJSON(t, resp.Result, &out)
	return out
}

// A find under serve reads the ledger no staler than findRefreshAfter: within
// the bound it serves the view it has (a link moved a moment ago still finds
// the posting, and the new one not yet), and the first find past it advances
// and answers from the moved link, the old one finding nothing. Past the bound
// with nothing appended, it advances and rebuilds nothing. A view's read
// advances the Reader too, and the next find, within its bound, reads what
// that read did; a clock that went back is not trusted to bound anything.
func TestServeFindStaysWithinItsStalenessBound(t *testing.T) {
	e, l := findFixture(t)
	s, res, clk := keptFindServer(t, e)
	const page = "https://boards.greenhouse.io/acme/jobs/1"
	if out := askServed(t, s, e, page, true); out.Job == nil {
		t.Fatalf("first find: %+v", out)
	}
	moved := findFixtureCases[0]
	moved.url = "https://boards.greenhouse.io/acme/jobs/1-moved"
	if err := l.Append(context.Background(), findFixtureEvent(moved, jobsT0)); err != nil {
		t.Fatal(err)
	}
	clk.add(findRefreshAfter - time.Millisecond)
	if out := askServed(t, s, e, page, false); out.Job == nil || out.Job.Key != posting.Key(moved.key) {
		t.Fatalf("within the bound, the view before the move: the old link should still find it: %+v", out)
	}
	if out := askServed(t, s, e, moved.url, false); out.Job != nil {
		t.Fatalf("within the bound, the moved link is found already: %+v", out.Job)
	}
	if res.findBuilds != 1 {
		t.Fatalf("%d find views built within the bound, want 1", res.findBuilds)
	}
	clk.add(time.Millisecond)
	if out := askServed(t, s, e, page, true); out.Job != nil || out.Matches != 0 {
		t.Fatalf("past the bound, the old link still finds the moved posting: %+v", out)
	}
	if out := askServed(t, s, e, moved.url, true); out.Job == nil || out.Job.Key != posting.Key(moved.key) {
		t.Fatalf("past the bound, the moved link does not find it: %+v", out)
	}
	if res.findBuilds != 2 {
		t.Fatalf("%d find views built after one move, want 2", res.findBuilds)
	}
	clk.add(3 * findRefreshAfter)
	askServed(t, s, e, moved.url, true)
	if res.findBuilds != 2 {
		t.Fatalf("a find past the bound rebuilt an unchanged view (%d builds)", res.findBuilds)
	}

	add := findCase{key: "gh:acme:late", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/late", desc: "Appended between finds."}
	if err := l.Append(context.Background(), findFixtureEvent(add, jobsT0)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := res.read(); err != nil { // what a list, show or mark reads first
		t.Fatal(err)
	}
	if out := askServed(t, s, e, add.url, true); out.Job == nil || out.Job.Key != posting.Key(add.key) {
		t.Fatalf("a view's read advanced the Reader, but the find within its bound missed it: %+v", out)
	}
	if res.findBuilds != 3 {
		t.Fatalf("%d find views built, want 3", res.findBuilds)
	}

	back := add
	back.key, back.url = "gh:acme:back", "https://boards.greenhouse.io/acme/jobs/back"
	if err := l.Append(context.Background(), findFixtureEvent(back, jobsT0)); err != nil {
		t.Fatal(err)
	}
	clk.add(-time.Hour)
	if out := askServed(t, s, e, back.url, true); out.Job == nil {
		t.Fatalf("after the clock went back, a find trusted the old view: %+v", out)
	}
}

// The learned keywords of a find's company come from the resident's facts
// store, the list views' own: derived once per record of the company the row
// insight reads (its text scope), and not again by the next find of that
// company or of the same page; a changed description is derived again, alone.
// Every reply is the command's, which derives them all from the text.
func TestServeFindReusesTheStoredFacts(t *testing.T) {
	e, l := findFixture(t)
	if err := os.Remove(e.jobsFactsPath()); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	s, res, clk := keptFindServer(t, e)
	acme := 0
	for _, c := range findFixtureCases {
		if c.company == "Acme" && c.status == "" {
			acme++
		}
	}
	const page = "https://boards.greenhouse.io/acme/jobs/1"
	c0 := res.store.Changes()
	askServed(t, s, e, page, true)
	c1 := res.store.Changes()
	if got := int(c1 - c0); got != acme {
		t.Fatalf("the first Acme find derived %d records' facts, want %d (one per record it reads)", got, acme)
	}
	askServed(t, s, e, page, true)
	askServed(t, s, e, "https://jobs.lever.co/acme/uuid-2/apply", true)
	askServed(t, s, e, "https://example.com/not-tracked", true)
	if c := res.store.Changes(); c != c1 {
		t.Fatalf("later Acme finds derived %d facts again, want none", c-c1)
	}
	askServed(t, s, e, "https://careers.example.com/open/8", true)
	c2 := res.store.Changes()
	if c2 == c1 {
		t.Fatal("a Beta find derived nothing: its records' facts were never derived")
	}
	changed := findFixtureCases[0]
	changed.desc = "Go services on Kubernetes, and now Rust as well."
	if err := l.Append(context.Background(), findFixtureEvent(changed, jobsT0)); err != nil {
		t.Fatal(err)
	}
	clk.add(findRefreshAfter)
	askServed(t, s, e, page, true)
	if got := res.store.Changes() - c2; got != 1 {
		t.Fatalf("one changed description: %d facts derived, want 1", got)
	}
	if res.store.Dirty() != true {
		t.Fatal("derived facts were saved by a find: saving is the views' (listFacts)")
	}

	// A posting outside the views' text scope (unmarked and dropped) is
	// answered from its text, and files no facts: one filed would be pruned
	// by the next list, and put back by the next find, voiding the facts the
	// list kept each time.
	gone := findCase{key: "gh:acme:gone", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/gone", desc: "Dropped by a rule.", status: posting.Dropped}
	if err := l.Append(context.Background(), findFixtureEvent(gone, jobsT0)); err != nil {
		t.Fatal(err)
	}
	clk.add(findRefreshAfter)
	c3 := res.store.Changes()
	for range 2 {
		if out := askServed(t, s, e, gone.url, true); out.Job == nil || out.Job.Status != posting.Dropped {
			t.Fatalf("the dropped posting: %+v", out.Job)
		}
	}
	if got := res.store.Changes() - c3; got != 0 {
		t.Fatalf("finds of a posting outside the text scope filed %d facts, want none", got)
	}
}

// A find under serve reads and validates the config once per edit of the
// file: not while its path, size and modification time stay as they were,
// and again on the find after any of them changes (an edit that keeps the
// size, a refused config, and its repair), each reply the command's.
func TestServeFindReadsTheConfigOncePerEdit(t *testing.T) {
	e, _ := findFixture(t)
	s, res, _ := keptFindServer(t, e)
	const page = "https://jobs.ashbyhq.com/acme/uuid-3/application"
	reads := func(want int, why string) {
		t.Helper()
		res.cfgMu.Lock()
		got := res.configReads
		res.cfgMu.Unlock()
		if got != want {
			t.Fatalf("%s: config read %d times, want %d", why, got, want)
		}
	}
	for range 3 {
		askServed(t, s, e, page, true)
	}
	askServed(t, s, e, "https://example.com/not-tracked", true)
	reads(1, "four finds of an unchanged config")

	cfg, err := e.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Exclude.Descriptions = append(cfg.Exclude.Descriptions, "platform tooling")
	if err := config.Save(e.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	if out := askServed(t, s, e, page, true); out.Job == nil || out.Job.Status != posting.Dropped {
		t.Fatalf("an exclusion added after a find does not show: %+v", out.Job)
	}
	reads(2, "an edit")

	fi, err := os.Stat(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	later := fi.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(e.configPath, later, later); err != nil {
		t.Fatal(err)
	}
	askServed(t, s, e, page, true)
	reads(3, "a touch that kept the size")

	good, err := os.ReadFile(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.configPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	askServed(t, s, e, page, true)
	askServed(t, s, e, page, true)
	reads(4, "a refused config, asked twice")
	if err := os.WriteFile(e.configPath, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := askServed(t, s, e, page, true); out.Job == nil || out.Job.Status != posting.Dropped {
		t.Fatalf("the repaired config does not show: %+v", out.Job)
	}
	reads(5, "the repair")

	if err := os.Rename(e.configPath, filepath.Join(filepath.Dir(e.configPath), "gone.json")); err != nil {
		t.Fatal(err)
	}
	askServed(t, s, e, page, true)
	askServed(t, s, e, page, true)
	reads(7, "a missing config, read (and refused) by every find")
}
