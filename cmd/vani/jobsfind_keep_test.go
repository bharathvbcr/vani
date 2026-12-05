package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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

// askServedWith is askServed with more find flags (--fresh); with parity the
// reply must be the command's with the same flags, and the command's without
// them.
func askServedWith(t *testing.T, s *jobsServer, e *env, page string, parity bool, flags ...string) jobFindJSON {
	t.Helper()
	args := append([]string{"--url", page}, flags...)
	resp := s.runOp("f", serveOps["find"], args)
	if !resp.OK {
		t.Fatalf("%s %v: %+v", page, flags, resp.Error)
	}
	if parity {
		want := cliReply(t, e, (*env).jobsFind, args...)
		if plain := cliReply(t, e, (*env).jobsFind, "--url", page); plain != want {
			t.Fatalf("%s: the command answers %v differently:\n%s\n%s", page, flags, want, plain)
		}
		if string(resp.Result) != want {
			t.Fatalf("%s %v:\nserve: %s\nfind:  %s", page, flags, resp.Result, want)
		}
	}
	var out jobFindJSON
	decodeJSON(t, resp.Result, &out)
	return out
}

// settle waits for the find view's refresh in flight, if any.
func settle(res *jobsResident) {
	res.mu.Lock()
	f := res.refresh
	res.mu.Unlock()
	if f != nil {
		<-f.done
	}
}

// counts is the resident's refreshes started and find views built.
func counts(res *jobsResident) (refreshes, builds int) {
	res.mu.Lock()
	defer res.mu.Unlock()
	return res.refreshes, res.findBuilds
}

// A find under serve answers by the find view's age: up to findRefreshAfter
// as it is; past it, up to findStaleMax, as it is while a refresh runs in the
// background, whose view the next find reads; with no view, past
// findStaleMax, behind a view's read or with a clock gone back, after a
// refresh it waits for; with --fresh, after a refresh whatever the age. A
// moved link is followed under both bounds.
func TestServeFindAnswersByTheViewsAge(t *testing.T) {
	e, l := findFixture(t)
	s, res, clk := keptFindServer(t, e)
	appendCase := func(c findCase) {
		t.Helper()
		if err := l.Append(context.Background(), findFixtureEvent(c, jobsT0)); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what string, refreshes, builds int) {
		t.Helper()
		if r, b := counts(res); r != refreshes || b != builds {
			t.Fatalf("%s: %d refreshes, %d views built; want %d, %d", what, r, b, refreshes, builds)
		}
	}
	const page = "https://boards.greenhouse.io/acme/jobs/1"
	if out := askServed(t, s, e, page, true); out.Job == nil {
		t.Fatalf("first find: %+v", out)
	}
	want("no view yet: a refresh waited for", 1, 1)

	moved := findFixtureCases[0]
	moved.url = "https://boards.greenhouse.io/acme/jobs/1-moved"
	appendCase(moved)
	clk.add(findRefreshAfter)
	if out := askServed(t, s, e, page, false); out.Job == nil || out.Job.Key != posting.Key(moved.key) {
		t.Fatalf("at findRefreshAfter, the view before the move: the old link should still find it: %+v", out)
	}
	want("a view findRefreshAfter old", 1, 1)

	clk.add(time.Millisecond)
	if out := askServed(t, s, e, page, false); out.Job == nil {
		t.Fatalf("past findRefreshAfter, the find waited for the refresh: %+v", out)
	}
	settle(res)
	want("past findRefreshAfter: one background refresh, one view", 2, 2)
	if out := askServed(t, s, e, page, true); out.Job != nil || out.Matches != 0 {
		t.Fatalf("after the background refresh, the old link still finds the moved posting: %+v", out)
	}
	if out := askServed(t, s, e, moved.url, true); out.Job == nil || out.Job.Key != posting.Key(moved.key) {
		t.Fatalf("after the background refresh, the moved link does not find it: %+v", out)
	}

	clk.add(findRefreshAfter + time.Second)
	askServed(t, s, e, moved.url, true)
	settle(res)
	want("a refresh of an unchanged ledger renews the view and builds none", 3, 2)

	back := moved
	back.url = findFixtureCases[0].url
	appendCase(back)
	clk.add(findStaleMax + time.Second)
	if out := askServed(t, s, e, moved.url, true); out.Job != nil {
		t.Fatalf("past findStaleMax, the find answered from the old view: %+v", out.Job)
	}
	want("past findStaleMax: a refresh waited for", 4, 3)

	late := findCase{key: "gh:acme:late", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/late", desc: "Appended between finds."}
	appendCase(late)
	if _, _, err := res.read(); err != nil { // what a list, show or mark reads first
		t.Fatal(err)
	}
	if out := askServed(t, s, e, late.url, true); out.Job == nil || out.Job.Key != posting.Key(late.key) {
		t.Fatalf("a view's read saw the posting, but the next find did not: %+v", out)
	}
	want("behind a view's read: a refresh waited for", 5, 4)

	gone := late
	gone.key, gone.url = "gh:acme:back", "https://boards.greenhouse.io/acme/jobs/back"
	appendCase(gone)
	clk.add(-time.Hour)
	if out := askServed(t, s, e, gone.url, true); out.Job == nil {
		t.Fatalf("after the clock went back, a find trusted the old view: %+v", out)
	}
	want("a clock gone back: a refresh waited for", 6, 5)

	ingested := late
	ingested.key, ingested.url = "gh:acme:ingested", "https://boards.greenhouse.io/acme/jobs/ingested"
	appendCase(ingested)
	if out := askServed(t, s, e, ingested.url, false); out.Job != nil {
		t.Fatalf("a fresh view found a posting appended after it: %+v", out.Job)
	}
	if out := askServedWith(t, s, e, ingested.url, true, "--fresh"); out.Job == nil || out.Job.Key != posting.Key(ingested.key) {
		t.Fatalf("--fresh does not find a posting appended a moment before: %+v", out)
	}
	want("--fresh: a refresh waited for", 7, 6)
}

// One refresh runs at a time: concurrent finds past findRefreshAfter are all
// answered from the view they have while a single background refresh runs,
// and concurrent finds past findStaleMax all wait for a single one. A --fresh
// find arriving while a refresh runs waits for one started after it.
func TestServeFindRefreshesOneAtATime(t *testing.T) {
	e, l := findFixture(t)
	s, res, clk := keptFindServer(t, e)
	gate := make(chan struct{})
	var block atomic.Bool
	res.refreshHook = func() error {
		if block.Load() {
			<-gate
		}
		return nil
	}
	const page = "https://boards.greenhouse.io/acme/jobs/1"
	askServed(t, s, e, page, true)
	block.Store(true)
	clk.add(findRefreshAfter + time.Second)
	const n = 8
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r := s.runOp("f", serveOps["find"], []string{"--url", page}); !r.OK {
				t.Errorf("a find while a refresh runs: %+v", r.Error)
			}
		}()
	}
	wg.Wait() // none waits for the blocked refresh
	if r, _ := counts(res); r != 2 {
		t.Fatalf("%d concurrent finds past findRefreshAfter started %d refreshes in all, want 2", n, r)
	}

	late := findCase{key: "gh:acme:late", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/late", desc: "Appended during a refresh."}
	if err := l.Append(context.Background(), findFixtureEvent(late, jobsT0)); err != nil {
		t.Fatal(err)
	}
	clk.add(findStaleMax)
	found := make(chan jobFindJSON, n+1)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := s.runOp("f", serveOps["find"], []string{"--url", late.url})
			var out jobFindJSON
			if !r.OK || json.Unmarshal(r.Result, &out) != nil {
				t.Errorf("a find past findStaleMax: %+v", r.Error)
			}
			found <- out
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		r := s.runOp("f", serveOps["find"], []string{"--url", late.url, "--fresh"})
		var out jobFindJSON
		if !r.OK || json.Unmarshal(r.Result, &out) != nil {
			t.Errorf("a --fresh find during a refresh: %+v", r.Error)
		}
		found <- out
	}()
	// Every find is waiting on the one refresh in flight (blocked since
	// before the append): let it through.
	for {
		res.mu.Lock()
		f := res.refresh
		res.mu.Unlock()
		if f != nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if r, _ := counts(res); r != 2 {
		t.Fatalf("finds past findStaleMax started a refresh beside the one in flight (%d in all)", r)
	}
	block.Store(false)
	close(gate)
	wg.Wait()
	close(found)
	for out := range found {
		if out.Job == nil || out.Job.Key != posting.Key(late.key) {
			t.Errorf("a find that waited for the refresh: %+v", out)
		}
	}
	if r, _ := counts(res); r != 3 {
		t.Fatalf("%d refreshes in all, want 3: the blocked one, and one the --fresh find started after it", r)
	}
}

// A background refresh that fails leaves the view it would have replaced,
// with its age: finds go on reading it up to findStaleMax, and the first after
// that waits for a refresh and answers its error, never the old view as if
// fresh. Once the ledger reads again, so does the find.
func TestServeFindAfterAFailedRefresh(t *testing.T) {
	e, _ := findFixture(t)
	s, res, clk := keptFindServer(t, e)
	var fail atomic.Bool
	res.refreshHook = func() error {
		if fail.Load() {
			return errors.New("jobs: read the ledger: the disk went away")
		}
		return nil
	}
	const page = "https://boards.greenhouse.io/acme/jobs/1"
	askServed(t, s, e, page, true)
	res.mu.Lock()
	at := res.finds.at
	res.mu.Unlock()
	fail.Store(true)
	clk.add(findRefreshAfter + time.Second)
	if out := askServed(t, s, e, page, false); out.Job == nil {
		t.Fatalf("within findStaleMax, the find did not answer from the view it has: %+v", out)
	}
	settle(res)
	res.mu.Lock()
	failed, still := res.refreshErr, res.finds.at
	res.mu.Unlock()
	if failed == nil || !still.Equal(at) {
		t.Fatalf("after a failed refresh: error %v, view taken %s (was %s)", failed, still, at)
	}
	clk.add(findStaleMax)
	r := s.runOp("f", serveOps["find"], []string{"--url", page})
	if r.OK || r.Error == nil || !strings.Contains(r.Error.Message, "the disk went away") {
		t.Fatalf("past findStaleMax with the refresh failing: %+v %s", r.Error, r.Result)
	}
	fail.Store(false)
	askServed(t, s, e, page, true)
}

// Close ends the find view's refreshes: one in flight is waited for, and
// finds the resident closed, installing nothing; one that outlives
// closeWait is reported, still installs nothing once it ends, and touches no
// closed Reader.
func TestServeFindRefreshAtShutdown(t *testing.T) {
	for _, outlives := range []bool{false, true} {
		t.Run(fmt.Sprint("outlives close: ", outlives), func(t *testing.T) {
			e, _ := findFixture(t)
			s, res, clk := keptFindServer(t, e)
			gate := make(chan struct{})
			entered := make(chan struct{}, 1)
			var block atomic.Bool
			res.refreshHook = func() error {
				if block.Load() {
					entered <- struct{}{}
					<-gate
				}
				return nil
			}
			res.closeWait = 50 * time.Millisecond
			const page = "https://boards.greenhouse.io/acme/jobs/1"
			askServed(t, s, e, page, true)
			block.Store(true)
			clk.add(findRefreshAfter + time.Second)
			askServed(t, s, e, page, false)
			<-entered
			res.mu.Lock()
			f := res.refresh
			_, builds := res.refreshes, res.findBuilds
			res.mu.Unlock()
			if f == nil {
				t.Fatal("no refresh in flight")
			}
			closed := make(chan error, 1)
			go func() { closed <- res.Close() }()
			if !outlives {
				time.Sleep(10 * time.Millisecond)
				close(gate)
			}
			err := <-closed
			if outlives {
				if err == nil {
					t.Fatal("Close did not report the refresh that outlived its wait")
				}
				close(gate)
			} else if err != nil {
				t.Fatal(err)
			}
			<-f.done
			if !errors.Is(f.err, errResidentClosed) {
				t.Fatalf("the refresh after Close: %v, want errResidentClosed", f.err)
			}
			if _, b := counts(res); b != builds {
				t.Fatalf("a refresh installed a view after Close (%d builds, was %d)", b, builds)
			}
		})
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
	clk.add(findStaleMax + time.Second)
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
	clk.add(findStaleMax + time.Second)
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
// file: not while its bytes stay as they were (a touch changes none), and
// again on the find after they change (an edit, a refused config, and its
// repair), each reply the command's. A missing file is read by every find.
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
	reads(2, "a touch: the same bytes")

	good, err := os.ReadFile(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.configPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	askServed(t, s, e, page, true)
	askServed(t, s, e, page, true)
	reads(3, "a refused config, asked twice")
	if err := os.WriteFile(e.configPath, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := askServed(t, s, e, page, true); out.Job == nil || out.Job.Status != posting.Dropped {
		t.Fatalf("the repaired config does not show: %+v", out.Job)
	}
	reads(4, "the repair")

	if err := os.Rename(e.configPath, filepath.Join(filepath.Dir(e.configPath), "gone.json")); err != nil {
		t.Fatal(err)
	}
	askServed(t, s, e, page, true)
	askServed(t, s, e, page, true)
	reads(6, "a missing config, read (and refused) by every find")
}

// Finds under serve match at once: the resident's lock is held only to pick
// the view, so two finds are inside their match together, and a view's read
// (list, show...) does not wait for a find that is still matching.
func TestServeFindsMatchAtOnce(t *testing.T) {
	e, _ := findFixture(t)
	s, res, _ := keptFindServer(t, e)
	const page = "https://boards.greenhouse.io/acme/jobs/1"
	want := askServed(t, s, e, page, true)
	var inside atomic.Int32
	both, release := make(chan struct{}), make(chan struct{})
	var once, freed sync.Once
	free := func() { freed.Do(func() { close(release) }) }
	defer free()
	res.mu.Lock()
	res.matchHook = func() {
		if inside.Add(1) == 2 {
			once.Do(func() { close(both) })
		}
		<-release
	}
	res.mu.Unlock()
	var wg sync.WaitGroup
	got := make(chan serveResponse, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got <- s.runOp("f", serveOps["find"], []string{"--url", page})
		}()
	}
	select {
	case <-both:
	case <-time.After(10 * time.Second):
		free()
		wg.Wait()
		t.Fatalf("two finds were never inside their match at once (%d entered)", inside.Load())
	}
	read := make(chan error, 1)
	go func() {
		_, _, err := res.read()
		read <- err
	}()
	select {
	case err := <-read:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		free()
		wg.Wait()
		t.Fatal("a view's read waited for finds that were matching")
	}
	free()
	wg.Wait()
	close(got)
	for r := range got {
		var out jobFindJSON
		if !r.OK || json.Unmarshal(r.Result, &out) != nil || out.Job == nil || out.Job.Key != want.Job.Key {
			t.Errorf("a find that matched beside another: %+v %s", r.Error, r.Result)
		}
	}
}

// writeFindLegacyConfig rewrites the config at path with the old decide key
// names (jev_model, jev_key_env), which load with a deprecation warning.
func writeFindLegacyConfig(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	d, _ := m["decide"].(map[string]any)
	if d == nil {
		d = map[string]any{}
	}
	delete(d, "openrouter_model")
	delete(d, "openrouter_key_env")
	d["jev_model"] = "openai/gpt-oss-20b"
	d["jev_key_env"] = "OPENROUTER_API_KEY"
	m["decide"] = d
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A server says a deprecated config key once over its finds, not on every
// matched page; again only when the set of old keys changes (the key fixed,
// then used again). A touch that re-reads the same set says nothing new.
func TestServeFindWarnsOfADeprecatedKeyOnce(t *testing.T) {
	e, _ := findFixture(t)
	var stderr bytes.Buffer
	e.stderr = &stderr
	writeFindLegacyConfig(t, e.configPath)
	s, _, _ := keptFindServer(t, e)
	const page = "https://boards.greenhouse.io/acme/jobs/1"
	warned := func(want int, why string) {
		t.Helper()
		if n := strings.Count(stderr.String(), "jev_model"); n != want {
			t.Fatalf("%s: warned %d times, want %d:\n%s", why, n, want, stderr.String())
		}
	}
	for range 4 {
		if out := askServed(t, s, e, page, false); out.Job == nil {
			t.Fatalf("a find under the old key names: %+v", out)
		}
	}
	askServed(t, s, e, "https://example.com/not-tracked", false)
	warned(1, "four matched finds")

	fi, err := os.Stat(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	later := fi.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(e.configPath, later, later); err != nil {
		t.Fatal(err)
	}
	askServed(t, s, e, page, false)
	warned(1, "the same old keys read again")

	cfg, err := config.Load(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Save(e.configPath, cfg); err != nil { // the new names
		t.Fatal(err)
	}
	askServed(t, s, e, page, false)
	warned(1, "the keys fixed")
	writeFindLegacyConfig(t, e.configPath)
	askServed(t, s, e, page, false)
	askServed(t, s, e, page, false)
	warned(2, "the old keys used again")
}
