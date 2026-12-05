package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/jobfacts"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// A find asked of a closed resident is refused as the server shutting down,
// whether or not the page matches, and reads nothing from the closed Reader.
func TestServeFindAfterClose(t *testing.T) {
	e, _ := findFixture(t)
	s, res, _ := keptFindServer(t, e)
	const page = "https://boards.greenhouse.io/acme/jobs/1"
	askServed(t, s, e, page, true) // a fresh view, which a find would serve
	if err := res.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{page, "https://example.com/not-tracked"} {
		if _, out, _, _, err := res.find(p, nil, false, false); !errors.Is(err, errResidentClosed) {
			t.Errorf("%s after Close: %+v, %v; want errResidentClosed", p, out, err)
		}
	}
}

// Close keeps its bound whatever holds the resident: the resident's lock (a
// refresh holds it through its advance and checkpoint save) or the Reader's
// (an advance, a save, a read of descriptions). It reports the overrun, and
// the Reader closes once the holder lets go.
func TestServeCloseKeepsItsBound(t *testing.T) {
	for _, held := range []string{"resident", "reader"} {
		t.Run(held, func(t *testing.T) {
			e, _ := findFixture(t)
			s, res, _ := keptFindServer(t, e)
			askServed(t, s, e, "https://boards.greenhouse.io/acme/jobs/1", false)
			res.closeWait = 50 * time.Millisecond
			release := make(chan struct{})
			hydrated := make(chan error, 1)
			switch held {
			case "resident":
				res.mu.Lock()
			case "reader":
				entered := make(chan struct{})
				go func() {
					// Hydrate holds the Reader's lock while keep runs.
					lean := []ledger.Record{{Key: "gh:acme:1", BodyEvicted: true}}
					hydrated <- res.rd.Hydrate(lean, func(ledger.Record) bool {
						close(entered)
						<-release
						return false
					})
				}()
				<-entered
			}
			closed := make(chan error, 1)
			go func() { closed <- res.Close() }()
			select {
			case err := <-closed:
				if err == nil {
					t.Error("Close reported no overrun while the " + held + " lock was held")
				}
			case <-time.After(5 * time.Second):
				t.Error("Close waited past its bound for the " + held + " lock")
			}
			if held == "resident" {
				res.mu.Unlock()
			}
			close(release)
			if held == "reader" {
				if err := <-hydrated; err != nil {
					t.Fatal(err)
				}
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				if _, err := res.rd.Advance(); errors.Is(err, ledger.ErrClosed) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the Reader was not closed after the holder let go")
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
}

// fileFacts files a record's facts only when the text it derived them from
// is the Reader's. The record here holds the state a read is in when another
// read's advance (a find's refresh, a list's read) lands between its Hydrate
// and its filing: the older text loaded, the Reader at the newer one. Its
// facts answer the read from its own text, unfiled; a read of the current
// text then files its own.
func TestFileFactsSkipsAnOlderText(t *testing.T) {
	e, l := findFixture(t)
	res, err := e.openJobsResident()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	key := posting.Key("gh:beta:6")
	one := func(r ledger.Record) bool { return r.Key == key }
	before := res.rd.Snapshot().Records
	if err := res.rd.Hydrate(before, one); err != nil { // the read's Hydrate
		t.Fatal(err)
	}
	changed := findFixtureCases[6]
	changed.desc = "Shared apply one, rewritten at length."
	if err := l.Append(context.Background(), findFixtureEvent(changed, jobsT0)); err != nil {
		t.Fatal(err)
	}
	if _, err := res.rd.Advance(); err != nil {
		t.Fatal(err)
	}
	voc, err := jobinsight.Default()
	if err != nil {
		t.Fatal(err)
	}
	tf := &textFacts{m: map[posting.Key]jobfacts.Facts{}}
	if _, err := fileFacts(res.rd, res.store, voc, before, one, false, tf); err != nil {
		t.Fatal(err)
	}
	old, _ := findRecord(ledger.Snapshot{Records: before}, key)
	if old.Posting.Description != findFixtureCases[6].desc {
		t.Fatalf("the read holds %q, not the older text", old.Posting.Description)
	}
	if got := tf.m[key]; !reflect.DeepEqual(got, jobfacts.Derive(voc, old.Posting)) {
		t.Fatalf("the read's own facts: %+v", got)
	}
	fp, _ := res.rd.BodyFP(key)
	if got, ok := res.store.Get(key, jobfacts.InputOf(old.Posting, fp)); ok {
		t.Fatalf("an older text's facts filed under the newer fingerprint: %+v", got)
	}

	now := res.rd.Snapshot().Records
	tf = &textFacts{m: map[posting.Key]jobfacts.Facts{}}
	if _, err := fileFacts(res.rd, res.store, voc, now, one, false, tf); err != nil {
		t.Fatal(err)
	}
	cur, _ := findRecord(ledger.Snapshot{Records: now}, key)
	if cur.Posting.Description != changed.desc {
		t.Fatalf("the current read holds %q", cur.Posting.Description)
	}
	want := jobfacts.Derive(voc, cur.Posting)
	if !reflect.DeepEqual(want, tf.m[key]) {
		t.Fatalf("the current read's facts: %+v", tf.m[key])
	}
	if got, ok := res.store.Get(key, jobfacts.InputOf(cur.Posting, fp)); !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("a read of the current text did not file its facts: %v %+v", ok, got)
	}

	// The older read again, now that the newer text's facts are filed: its
	// record still holds its own text, and is answered from that text, not
	// from the facts filed under the Reader's newer fingerprint.
	tf = &textFacts{m: map[posting.Key]jobfacts.Facts{}}
	if _, err := fileFacts(res.rd, res.store, voc, before, one, false, tf); err != nil {
		t.Fatal(err)
	}
	if got := tf.m[key]; !reflect.DeepEqual(got, jobfacts.Derive(voc, old.Posting)) {
		t.Fatalf("a record holding the older text was given the newer text's facts: %+v", got)
	}
}

// A replacement of the config that keeps its size and its modification time
// (a copy made with its times preserved) is seen by the next find.
func TestServeFindSeesAConfigReplacedInPlace(t *testing.T) {
	e, _ := findFixture(t)
	s, _, _ := keptFindServer(t, e)
	const page = "https://jobs.ashbyhq.com/acme/uuid-3/application"
	if out := askServed(t, s, e, page, true); out.Job == nil || out.Job.Status == posting.Dropped {
		t.Fatalf("before: %+v", out.Job)
	}
	fi, err := os.Stat(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	const was, now = `"terraform and go every day"`, `"platform tooling"`
	if !bytes.Contains(data, []byte(was)) {
		t.Fatalf("the fixture's config has no %s", was)
	}
	// JSON whitespace pads the shorter exclusion to the same size.
	repl := bytes.Replace(data, []byte(was), []byte(now+strings.Repeat(" ", len(was)-len(now))), 1)
	if len(repl) != len(data) {
		t.Fatal("the replacement changed the size")
	}
	if err := os.WriteFile(e.configPath, repl, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(e.configPath, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if fj, err := os.Stat(e.configPath); err != nil || fj.Size() != fi.Size() || !fj.ModTime().Equal(fi.ModTime()) {
		t.Fatalf("the replacement is not same size and time: %v", err)
	}
	if out := askServed(t, s, e, page, true); out.Job == nil || out.Job.Status != posting.Dropped {
		t.Fatalf("the exclusion of a config replaced in place does not show: %+v", out.Job)
	}
}

// A failed refresh of the find view is said on stderr once while it keeps
// failing alike (every find past findRefreshAfter starts one), again for a
// different failure, and again after a refresh worked; finds meanwhile
// answer from the older view.
func TestServeFindSaysAFailedRefreshOnce(t *testing.T) {
	e, _ := findFixture(t)
	var stderr syncBuffer
	e.stderr = &stderr
	s, res, clk := keptFindServer(t, e)
	var fail errorBox
	res.refreshHook = fail.get
	const page = "https://boards.greenhouse.io/acme/jobs/1"
	askServed(t, s, e, page, true)
	said := func(want int, why string) {
		t.Helper()
		if n := strings.Count(stderr.String(), "find view was not refreshed"); n != want {
			t.Fatalf("%s: said %d times, want %d:\n%s", why, n, want, stderr.String())
		}
	}
	stale := func() {
		t.Helper()
		clk.add(findRefreshAfter + time.Second)
		if out := askServed(t, s, e, page, false); out.Job == nil {
			t.Fatalf("a find beside a failed refresh: %+v", out)
		}
		settle(res)
	}
	fail.set(errors.New("the disk went away"))
	for range 3 {
		stale()
	}
	said(1, "three refreshes failing alike")
	if !strings.Contains(stderr.String(), "the disk went away") {
		t.Fatalf("the failure is not named:\n%s", stderr.String())
	}
	fail.set(errors.New("permission denied"))
	stale()
	stale()
	said(2, "a different failure")
	fail.set(nil)
	stale()
	said(2, "a refresh that worked")
	fail.set(errors.New("permission denied"))
	stale()
	said(3, "the failure again after a refresh worked")
}

// errorBox is an error tests change while goroutines read it.
type errorBox struct {
	mu  sync.Mutex
	err error
}

func (b *errorBox) set(err error) { b.mu.Lock(); defer b.mu.Unlock(); b.err = err }
func (b *errorBox) get() error    { b.mu.Lock(); defer b.mu.Unlock(); return b.err }

// A find that waits for a refresh answers from records at least as new as a
// view's read that returned meanwhile: a read that advanced the Reader while
// the refresh built its view outside mu leaves that view older than the read,
// and the find goes round once more instead of answering from it.
func TestServeFindWaitsPastAViewTheReadOvertook(t *testing.T) {
	e, l := findFixture(t)
	s, res, clk := keptFindServer(t, e)
	askServed(t, s, e, "https://boards.greenhouse.io/acme/jobs/1", true)
	late := findCase{key: "gh:acme:late", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/late", desc: "Appended while a refresh built its view."}
	var once sync.Once
	res.viewHook = func() {
		once.Do(func() {
			if err := l.Append(context.Background(), findFixtureEvent(late, jobsT0)); err != nil {
				t.Error(err)
			}
			if _, _, err := res.read(); err != nil { // a list's read
				t.Error(err)
			}
		})
	}
	// A change for the refresh to fold, so that it builds a view (and runs
	// viewHook) rather than renewing the one it has.
	early := findCase{key: "gh:acme:early", company: "Acme", url: "https://boards.greenhouse.io/acme/jobs/early", desc: "Appended before the find."}
	if err := l.Append(context.Background(), findFixtureEvent(early, jobsT0)); err != nil {
		t.Fatal(err)
	}
	clk.add(findStaleMax + time.Second) // the find waits for a refresh
	if out := askServed(t, s, e, late.url, true); out.Job == nil || out.Job.Key != posting.Key(late.key) {
		t.Fatalf("a find after a read that counted the posting missed it: %+v", out)
	}
	res.mu.Lock()
	gen, read := res.finds.gen, res.readGen
	res.mu.Unlock()
	if gen < read {
		t.Fatalf("the find view is of generation %d, older than the read's %d", gen, read)
	}
}

// gateWriter blocks every Write until gate closes, saying on entered that one
// began.
type gateWriter struct {
	entered chan struct{}
	gate    chan struct{}
	buf     syncBuffer
}

func (w *gateWriter) Write(p []byte) (int, error) {
	select {
	case w.entered <- struct{}{}:
	default:
	}
	<-w.gate
	return w.buf.Write(p)
}

// A refresh is seen to have ended (gone from the resident, its done closed)
// only once its warning is written: a test or a caller that waits for it
// then reads stderr whole.
func TestServeFindRefreshEndsAfterItsWarning(t *testing.T) {
	e, _ := findFixture(t)
	w := &gateWriter{entered: make(chan struct{}, 1), gate: make(chan struct{})}
	e.stderr = w
	s, res, clk := keptFindServer(t, e)
	const page = "https://boards.greenhouse.io/acme/jobs/1"
	askServed(t, s, e, page, false)
	res.refreshHook = func() error { return errors.New("the disk went away") }
	clk.add(findRefreshAfter + time.Second)
	askServed(t, s, e, page, false) // starts the refresh that fails
	select {
	case <-w.entered:
	case <-time.After(10 * time.Second):
		close(w.gate)
		t.Fatal("the failed refresh wrote nothing")
	}
	settled := make(chan struct{})
	go func() { settle(res); close(settled) }()
	select {
	case <-settled:
		close(w.gate)
		t.Fatal("the refresh looked ended while its warning was still being written")
	case <-time.After(100 * time.Millisecond):
	}
	close(w.gate)
	select {
	case <-settled:
	case <-time.After(10 * time.Second):
		t.Fatal("the refresh never ended after its warning was written")
	}
	if !strings.Contains(w.buf.String(), "the disk went away") {
		t.Fatalf("the warning: %q", w.buf.String())
	}
}

// parseConfig answers as readConfig does for the same bytes (a config, one
// with deprecated names, a refused one), and a file of configKeyMax bytes is
// within the size config.Load reads, so a config the server parses itself is
// never one the command refuses for its size.
func TestParseConfigIsReadConfig(t *testing.T) {
	e, _ := findFixture(t)
	good, err := os.ReadFile(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	writeFindLegacyConfig(t, e.configPath)
	legacy, err := os.ReadFile(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	padded := append(bytes.Clone(good), bytes.Repeat([]byte(" "), configKeyMax-len(good))...)
	for name, data := range map[string][]byte{"config": good, "old names": legacy, "refused": []byte("{"), "at configKeyMax": padded} {
		if err := os.WriteFile(e.configPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		wc, wo, werr := readConfig(e.configPath)
		gc, gold, gerr := parseConfig(data)
		if !reflect.DeepEqual(gc, wc) || !reflect.DeepEqual(gold, wo) || (gerr == nil) != (werr == nil) || (gerr != nil && gerr.Error() != werr.Error()) {
			t.Errorf("%s: parseConfig %v %v, readConfig %v %v", name, gold, gerr, wo, werr)
		}
		if name == "at configKeyMax" && werr != nil {
			t.Errorf("a config of configKeyMax bytes is refused by the command: %v", werr)
		}
	}
}
