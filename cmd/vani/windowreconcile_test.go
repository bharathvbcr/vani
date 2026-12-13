package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
	"github.com/bharathvbcr/Vani/internal/sources/remoteok"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/ziprecruiter"
)

// foldNotes is one run's reconcile of b after the adapter reported notes: a
// fresh Reconciler and fresh fetch counts, as a run makes. It returns the
// summary and what the run log said.
func foldNotes(t *testing.T, w *wired, b sources.Board, listed []posting.Posting, at time.Time, notes ...boardFetch) (pipeline.Summary, string) {
	t.Helper()
	warn := &bytes.Buffer{}
	w.warn = warn
	w.mu.Lock()
	w.fetches = nil
	w.mu.Unlock()
	for _, f := range notes {
		w.noteBoardFetch(b, f)
	}
	rec, finish, err := w.runReconciler(nil, at)
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	sum, err := w.reconcileBoard(context.Background(), rec, b, listed, at)
	if err != nil {
		t.Fatal(err)
	}
	return sum, warn.String()
}

// reconcileBoard picks the entry point from the board's fetch counts: a
// windowed listing is folded by ReconcileWindow (warned about only for rows it
// could not read), rows it could not read win over everything else, a
// short one by ReconcileShort with one, anything else by Reconcile. Which one
// ran shows in the cause the absent posting carries.
func TestReconcileBoardPicksTheWindowedPath(t *testing.T) {
	for name, tc := range map[string]struct {
		notes    []boardFetch
		cause    string // MassShortKey on the absent posting
		mass     bool   // Summary.Mass
		warnWant string // "" means the run log must not name the board
	}{
		"complete":                  {cause: ""},
		"short":                     {notes: []boardFetch{{Short: 3}}, cause: "short", mass: true, warnWant: "counted 3 job(s) it did not list"},
		"windowed":                  {notes: []boardFetch{{Windowed: true, Short: 870}}, cause: "short"},
		"windowed, nothing counted": {notes: []boardFetch{{Windowed: true}}, cause: "short"},
		// A window's unreadable rows are warned about, but the board is still
		// folded as a window: held as short, never an unreadable mass mark.
		"windowed with unreadable rows": {notes: []boardFetch{{Windowed: true, Short: 870}, {Short: 2, BadRows: 2}}, cause: "short", warnWant: "the board's listing is a window"},
		"unreadable rows then windowed": {notes: []boardFetch{{Short: 2, BadRows: 2}, {Windowed: true, Short: 870}}, cause: "short", warnWant: "the board's listing is a window"},
		"unreadable rows, not windowed": {notes: []boardFetch{{Short: 2, BadRows: 2}}, cause: "unreadable", mass: true, warnWant: "2 row(s) could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			w, b, all, t0 := shortBoardSetup(t)
			s, log := foldNotes(t, w, b, all[:9], t0.Add(24*time.Hour), tc.notes...)
			r, _ := w.led.Get(all[9].Key)
			if r.Status != posting.Live || r.MissedRuns != 1 || r.Annotations[pipeline.MassShortKey] != tc.cause {
				t.Fatalf("absent posting: %s, %d missed, cause %q; want %q", r.Status, r.MissedRuns, r.Annotations[pipeline.MassShortKey], tc.cause)
			}
			if s.Mass != tc.mass || s.Missed != 1 || s.Dead != 0 {
				t.Fatalf("summary %+v", s)
			}
			if tc.warnWant == "" {
				if strings.Contains(log, "acme/External") {
					t.Fatalf("the run log named the board: %q", log)
				}
			} else if !strings.Contains(log, tc.warnWant) {
				t.Fatalf("run log %q, want %q", log, tc.warnWant)
			}
		})
	}
}

// Remote OK's one page of recent jobs is a window: a listing that leaves out
// most of the board's open postings is no mass absence, and nothing is marked
// or killed on the first read. The contrast, the same listing reported as a
// whole listing, is the mass absence every run used to log.
func TestRemoteOKWindowIsNoMassAbsence(t *testing.T) {
	setup := func() (*wired, sources.Board, []posting.Posting, time.Time) {
		l := newTestLedger(t)
		b := sources.Board{ATS: posting.RemoteOK, Token: remoteok.Token, Company: "Remote OK"}
		t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		var all []posting.Posting
		for i := 1; i <= 10; i++ {
			k, err := posting.RemoteOKKey(b.Token, strconv.Itoa(1000+i))
			if err != nil {
				t.Fatal(err)
			}
			p := posting.Posting{Key: k, ATS: posting.RemoteOK, Company: "Acme", Title: fmt.Sprintf("Engineer %d", i), Description: fmt.Sprintf("Body %d.", i)}
			if err := l.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: t0, Key: p.Key, Status: posting.Live, Posting: &p}); err != nil {
				t.Fatal(err)
			}
			all = append(all, p)
		}
		return &wired{cfg: config.Default(), stateDir: t.TempDir(), led: l, warn: &bytes.Buffer{}, live: &liveNote{}}, b, all, t0
	}
	listed := func(all []posting.Posting) []posting.Posting { return all[:2] }

	w, b, all, t0 := setup()
	s, log := foldNotes(t, w, b, listed(all), t0.Add(24*time.Hour), remoteOKFetch(remoteok.Stats{Listed: 2, Windowed: true}))
	if s.Mass || s.MassMarked != 0 || s.Dead != 0 || s.Missed != 8 || log != "" {
		t.Fatalf("windowed: %+v, log %q", s, log)
	}
	r, _ := w.led.Get(all[9].Key)
	if r.Status != posting.Live || r.MissedRuns != 1 || r.Annotations[pipeline.MassShortKey] != "short" {
		t.Fatalf("absent posting: %s, %d missed, annotations %v", r.Status, r.MissedRuns, r.Annotations)
	}

	// Even without a per-fetch note, Remote OK's BoardCapabilities.Windowed
	// guardrail routes it to ReconcileWindow instead of a mass absence.
	w, b, all, t0 = setup()
	if s, _ := foldNotes(t, w, b, listed(all), t0.Add(24*time.Hour)); s.Mass || s.MassMarked != 0 || s.Missed != 8 {
		t.Fatalf("remoteok without fetch note should still default to ReconcileWindow: %+v", s)
	}

	// Contrast: a non-windowed board leaving 8 of 10 postings out is a mass absence.
	w2, b2, all2, t02 := shortBoardSetup(t)
	if s, _ := foldNotes(t, w2, b2, all2[:2], t02.Add(24*time.Hour)); !s.Mass || s.MassMarked != 8 {
		t.Fatalf("contrast: a whole listing that leaves 8 of 10 out is a mass absence: %+v", s)
	}
}

// An empty window over a board with open postings is no failure: nothing is
// mass marked or killed, and when the hold ends the postings die as expected
// closures (ShortDead), not mass deaths. The same empty listing from a short
// board is a true mass absence (the contrast).
func TestEmptyWindowThroughReconcileBoardIsNoMassAbsence(t *testing.T) {
	w, b, _, t0 := shortBoardSetup(t)
	var total pipeline.Summary
	for d := 1; d <= 15; d++ {
		s, log := foldNotes(t, w, b, nil, t0.Add(time.Duration(d)*24*time.Hour), boardFetch{Windowed: true})
		if s.Mass || s.MassMarked != 0 || s.MassDead != 0 || log != "" {
			t.Fatalf("day %d: %+v, log %q", d, s, log)
		}
		total.Dead += s.Dead
		total.ShortDead += s.ShortDead
	}
	if total.Dead != 10 || total.ShortDead != 10 {
		t.Fatalf("deaths %+v", total)
	}

	w, b, _, t0 = shortBoardSetup(t)
	if s, _ := foldNotes(t, w, b, nil, t0.Add(24*time.Hour), boardFetch{Short: 10}); !s.Mass || s.MassMarked != 10 {
		t.Fatalf("contrast: an empty short listing is a mass absence: %+v", s)
	}
}

// A windowed board's unlisted rows are not a shortfall: no short streak opens
// (and one open before closes), its record item carries no Short, and the
// attention line never names it, however long it has been read windowed. Rows
// it could not read are still counted.
func TestWindowedBoardIsNotFlaggedShort(t *testing.T) {
	b := wdBoard("zr/search")
	open := bhNow.Add(-10 * 24 * time.Hour)
	if r := trackBacklog(boardHealthRec{}, wdRead(b), boardFetch{Windowed: true, Short: 870}, bhNow); !r.ShortSince.IsZero() {
		t.Fatalf("a windowed read opened a short streak: %v", r.ShortSince)
	}
	if r := trackBacklog(boardHealthRec{ShortSince: open}, wdRead(b), boardFetch{Windowed: true, Short: 870}, bhNow); !r.ShortSince.IsZero() {
		t.Fatalf("a windowed read kept a short streak open: %v", r.ShortSince)
	}
	if r := trackBacklog(boardHealthRec{ShortSince: open}, wdRead(b), boardFetch{Short: 4}, bhNow); !r.ShortSince.Equal(open) {
		t.Fatalf("a short read lost its streak: %v", r.ShortSince)
	}

	// Even an item that says it is short with an old streak (a record written
	// by hand or by another build) is not named when it is windowed.
	win := wdRead(b)
	win.Windowed, win.Short, win.ShortSince = true, 2, &open
	plain := wdRead(wdBoard("slow/Site"))
	plain.Short, plain.ShortSince = 5, &open
	got := boardAttentionLine(&boardsReport{Read: 2, Short: 7, Items: []boardReport{win, plain}}, bhNow, true)
	if strings.Contains(got, "zr/search") || !strings.Contains(got, "1 listing short for over") || !strings.Contains(got, "slow/Site") {
		t.Fatalf("attention line %q", got)
	}
	if got := boardAttentionLine(&boardsReport{Read: 1, Items: []boardReport{win}}, bhNow, true); got != "" {
		t.Fatalf("a windowed board alone raised an attention line: %q", got)
	}
}

// The board fetch carries Windowed onto the run record's item and total: the
// window's unlisted rows stay out of Short (rows it could not read stay in),
// a board that failed is not counted windowed, a board the record does not
// keep is counted, and the fields survive the record's encoding. A record from
// before the field reads as not windowed.
func TestWindowedReachesTheRunRecord(t *testing.T) {
	w := &wired{warn: &bytes.Buffer{}}
	zr := sources.Board{ATS: posting.ZipRecruiter, Token: "golang-remote"}
	w.noteBoardFetch(zr, boardFetch{Windowed: true, Short: 870})
	dc := sources.Board{ATS: posting.Dice, Token: "go"}
	w.noteBoardFetch(dc, boardFetch{Windowed: true, Short: 3, BadRows: 3})
	w.noteBoardFetch(sources.Board{ATS: posting.Adzuna, Token: "broke"}, boardFetch{Windowed: true, Short: 50})
	w.noteBoardFetch(sources.Board{ATS: posting.Adzuna, Token: "cut"}, boardFetch{Windowed: true})
	if log := w.warn.(*bytes.Buffer).String(); strings.Contains(log, "golang-remote") || strings.Contains(log, "cut") || !strings.Contains(log, "dc/go: listed 3 job(s) fewer") {
		t.Fatalf("run log %q", log)
	}
	rep := &boardsReport{Items: []boardReport{
		{ATS: string(zr.ATS), Token: zr.Token, Outcome: boardRead},
		{ATS: string(dc.ATS), Token: dc.Token, Outcome: boardRead},
		{ATS: string(posting.Adzuna), Token: "broke", Outcome: boardFailed, Error: "500"},
	}}
	w.mu.Lock()
	w.applyFetchesLocked(rep)
	w.mu.Unlock()
	if it := rep.Items[0]; !it.Windowed || it.Short != 0 {
		t.Fatalf("windowed item %+v", it)
	}
	if it := rep.Items[1]; !it.Windowed || it.Short != 3 {
		t.Fatalf("windowed item with unreadable rows %+v", it)
	}
	if it := rep.Items[2]; it.Windowed || it.Short != 0 {
		t.Fatalf("failed item %+v", it)
	}
	if rep.Windowed != 3 || rep.Short != 3 {
		t.Fatalf("totals: windowed %d short %d, want 3 and 3", rep.Windowed, rep.Short)
	}

	rec := histRec(1, outcomeOK)
	rec.Boards = rep
	raw, err := marshalRunRecord(rec)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`"windowed": true`)) || !bytes.Contains(raw, []byte(`"windowed": 3`)) {
		t.Fatalf("encoded record lacks the windowed fields:\n%s", raw)
	}
	var back runRecord
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Boards.Windowed != 3 || !back.Boards.Items[0].Windowed || back.Boards.Items[2].Windowed {
		t.Fatalf("decoded %+v", back.Boards)
	}
	// A reader that does not know the key (an older build) ignores it.
	var old struct {
		Boards struct {
			Items []struct {
				ATS   string `json:"ats"`
				Short int    `json:"short"`
			} `json:"items"`
		} `json:"boards"`
	}
	if err := json.Unmarshal(raw, &old); err != nil || len(old.Boards.Items) != 3 {
		t.Fatalf("an older reader: %+v %v", old, err)
	}
	// A record from before the field.
	var pre boardReport
	if err := json.Unmarshal([]byte(`{"ats":"zr","token":"x","outcome":"read","short":4}`), &pre); err != nil || pre.Windowed || pre.Short != 4 {
		t.Fatalf("pre-field item %+v %v", pre, err)
	}
}

// runs show says a board was read through a window, and does not present the
// window's unlisted rows as a shortfall or the run as failed.
func TestRunsShowNamesWindowedSearch(t *testing.T) {
	rec := histRec(1, outcomeOK)
	thirty := 30
	rec.Boards = &boardsReport{Configured: 1, Read: 1, Listed: 30, Windowed: 1, Items: []boardReport{
		{ATS: "zr", Token: "golang-remote", Outcome: boardRead, Listed: &thirty, Windowed: true},
	}}
	if runHasFailures(rec, histT0) {
		t.Fatal("a windowed board made the run a failure")
	}
	text := (&env{stateDir: t.TempDir(), stderr: &bytes.Buffer{}}).runReportOf(runRef{ID: runID(rec), Rec: rec}, histT0, true)
	if !strings.Contains(text.Text, "1 windowed search(es) (listed in part by design") {
		t.Errorf("report does not name the windowed search\n%s", text.Text)
	}
	for _, bad := range []string{"counted but not listed", "Listed short", "Boards not being read"} {
		if strings.Contains(text.Text, bad) {
			t.Errorf("report carries %q for a windowed board\n%s", bad, text.Text)
		}
	}
	if text.HasFailures {
		t.Fatal("report marked failures")
	}
}

// The windowed flag is a plain field of the fetch: every adapter that does not
// report it leaves it false, and its own Stats function is where a windowed
// adapter sets it (TestAdapterStatsReachTheBoardFetch).
func TestBoardFetchShortfall(t *testing.T) {
	for _, tc := range []struct {
		f    boardFetch
		want int
	}{
		{boardFetch{}, 0},
		{boardFetch{Short: 5}, 5},
		{boardFetch{Short: 5, BadRows: 2}, 5},
		{boardFetch{Windowed: true, Short: 870}, 0},
		{boardFetch{Windowed: true, Short: 870, BadRows: 2}, 2},
		{boardFetch{Windowed: true, BadRows: 2}, 0}, // malformed: bad rows not in Short
	} {
		if got := tc.f.shortfall(); got != tc.want {
			t.Errorf("%+v: shortfall %d, want %d", tc.f, got, tc.want)
		}
	}
}

// End-to-end wiring test: readBoards executes the real Remote OK adapter and
// its Report hook through an injected srctest.Doer (zero network access),
// propagating Windowed=true into reconcileBoard and the run record.
func TestReadBoardsWindowedAdapterEndToEnd(t *testing.T) {
	l := newTestLedger(t)
	b := sources.Board{ATS: posting.RemoteOK, Token: remoteok.Token, Company: "Remote OK"}
	t0 := time.Now().Add(-24 * time.Hour).UTC()
	var keys []posting.Key
	for i := 1; i <= 10; i++ {
		id := strconv.Itoa(1000 + i)
		k, err := posting.RemoteOKKey(b.Token, id)
		if err != nil {
			t.Fatal(err)
		}
		p := posting.Posting{Key: k, ATS: posting.RemoteOK, Company: "Acme", Title: fmt.Sprintf("Role %s", id), Description: "Body", URL: "https://remoteok.com/remote-jobs/role-" + id}
		if err := l.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}

	body := `[{"legal":"API Terms of Service"},` +
		`{"id":"1001","epoch":1794735000,"company":"Acme","position":"Role 1001","description":"<p>Body</p>","url":"https://remoteok.com/remote-jobs/role-1001"},` +
		`{"id":"1002","epoch":1794735000,"company":"Acme","position":"Role 1002","description":"<p>Body</p>","url":"https://remoteok.com/remote-jobs/role-1002"}]`
	d := srctest.New(map[string]srctest.Reply{
		"https://remoteok.com/api": {Status: 200, Body: []byte(body)},
	})

	cfg := config.Default()
	cfg.Watchlist = []sources.Board{b}
	w := &wired{cfg: cfg, stateDir: t.TempDir(), led: l, warn: &bytes.Buffer{}, live: &liveNote{}}
	w.watch(cfg.Watchlist, time.Now())

	counts, err := w.readBoards(context.Background(), SourceDeps{Doer: d}, pipeline.DropPolicy{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Configured != 1 || counts.Read != 1 {
		t.Fatalf("counts = %+v, want 1/1", counts)
	}
	if got := d.URLs(); len(got) != 1 || got[0] != "https://remoteok.com/api" {
		t.Fatalf("requests = %v", got)
	}
	if w.boards == nil || w.boards.Windowed != 1 || w.boards.Mass != 0 || len(w.boards.Items) != 1 {
		t.Fatalf("boards report = %+v", w.boards)
	}
	if it := w.boards.Items[0]; !it.Windowed || it.Short != 0 || it.Outcome != boardRead {
		t.Fatalf("item = %+v, want Windowed=true Short=0 Outcome=read", it)
	}
	// An absent posting is held via ReconcileWindow (MassShortKey="short"), not mass-marked.
	r, ok := l.Get(keys[9])
	if !ok || r.Status != posting.Live || r.MissedRuns != 1 || r.Annotations[pipeline.MassShortKey] != "short" {
		t.Fatalf("absent posting = %+v (ok=%v)", r, ok)
	}
}

// End-to-end wiring test: readBoards executes the real Greenhouse adapter
// through srctest.Doer across a 404 (ErrBoardNotFound) -> 429 (rate limited)
// -> 200 (recovery) sequence, verifying sticky GoneSince persistence, status
// goneAdvice output, and clearing on recovery.
func TestReadBoardsGoneAdapterStickyAndRecoveryEndToEnd(t *testing.T) {
	l := newTestLedger(t)
	state := t.TempDir()
	b := sources.Board{ATS: posting.Greenhouse, Token: "gonecorp", Company: "GoneCorp"}
	cfg := config.Default()
	cfg.Watchlist = []sources.Board{b}
	const ghURL = "https://boards-api.greenhouse.io/v1/boards/gonecorp/jobs?content=true"

	runWith := func(d egress.Doer) *wired {
		t.Helper()
		w := &wired{cfg: cfg, stateDir: state, led: l, warn: &bytes.Buffer{}, live: &liveNote{}}
		w.watch(cfg.Watchlist, time.Now())
		if _, err := w.readBoards(context.Background(), SourceDeps{Doer: d}, pipeline.DropPolicy{}, nil); err != nil {
			t.Fatal(err)
		}
		return w
	}

	// Run 1: 404 -> BoardNotFound=true and sticky GoneSince persisted in health.json.
	w1 := runWith(srctest.New(map[string]srctest.Reply{ghURL: {Status: 404}}))
	if len(w1.boards.Items) != 1 || !w1.boards.Items[0].BoardNotFound || w1.boards.Items[0].Outcome != boardFailed {
		t.Fatalf("run 1 items = %+v", w1.boards.Items)
	}
	doc1, ok, warn := loadBoardHealth(boardHealthPath(state))
	if !ok || warn != "" || doc1.Boards["gh:gonecorp"].GoneSince.IsZero() {
		t.Fatalf("run 1 health: ok=%v warn=%q rec=%+v", ok, warn, doc1.Boards["gh:gonecorp"])
	}
	goneAt := doc1.Boards["gh:gonecorp"].GoneSince

	// Run 2: 429 -> Outcome=rate_limited, but GoneSince stays sticky.
	// Retry-After past the board retry budget fails fast without sleeping.
	w2 := runWith(srctest.New(map[string]srctest.Reply{
		ghURL: {Status: 429, Header: http.Header{"Retry-After": {"99999"}}},
	}))
	if len(w2.boards.Items) != 1 || w2.boards.Items[0].Outcome != boardRateLimited || w2.boards.Items[0].BoardNotFound {
		t.Fatalf("run 2 items = %+v", w2.boards.Items)
	}
	doc2, ok, _ := loadBoardHealth(boardHealthPath(state))
	if !ok || !doc2.Boards["gh:gonecorp"].GoneSince.Equal(goneAt) {
		t.Fatalf("run 2 lost sticky GoneSince: %+v", doc2.Boards["gh:gonecorp"])
	}
	// Once past boardStaleAfter, vani status still prints goneAdvice.
	e := &env{stateDir: state}
	future := time.Now().Add(boardStaleAfter + time.Hour)
	lines := strings.Join(boardHealthLines(e.boardHealthFacet(cfg, future), future), "\n")
	if !strings.Contains(lines, "the ATS no longer has this board") || !strings.Contains(lines, goneAdvice("gh", "gonecorp")) {
		t.Fatalf("status missing goneAdvice:\n%s", lines)
	}

	// Run 3: after the host cooldown expires, 200 with a valid job clears sticky GoneSince.
	_ = os.Remove(filepath.Join(state, "hosts", "cooldown.json"))
	d3 := srctest.NewFunc(func(req srctest.Request) (srctest.Reply, bool) {
		if req.URL == ghURL {
			return srctest.Reply{Status: 200, Body: []byte(`{"jobs":[{"id":42,"title":"Backend Engineer","absolute_url":"https://job-boards.greenhouse.io/gonecorp/jobs/42","content":"<p>Build systems.</p>"}]}`)}, true
		}
		// Greenhouse structured pay check for job 42.
		return srctest.Reply{Status: 404}, true
	})
	w3 := runWith(d3)
	if len(w3.boards.Items) != 1 || w3.boards.Items[0].Outcome != boardRead {
		t.Fatalf("run 3 items = %+v", w3.boards.Items)
	}
	doc3, ok, _ := loadBoardHealth(boardHealthPath(state))
	if !ok || !doc3.Boards["gh:gonecorp"].GoneSince.IsZero() {
		t.Fatalf("run 3 did not clear GoneSince: %+v", doc3.Boards["gh:gonecorp"])
	}
}

// End-to-end wiring test: when readBoards is given SourceDeps with only an
// injected Doer, Apple uses that Doer (without constructing a real
// *egress.Client), and careers-page boards are safely disabled unless a
// PageFactory is provided.
func TestReadBoardsAppleAndPageWithInjectedDoer(t *testing.T) {
	l := newTestLedger(t)
	cfg := config.Default()
	cfg.Watchlist = []sources.Board{
		{ATS: posting.Apple, Token: "apple", Company: "Apple", Searches: []string{"systems"}},
		{ATS: posting.Page, Token: "example", Company: "Example", URL: "https://example.test/jobs"},
	}
	d := srctest.NewFunc(func(req srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: 404}, true
	})

	// Without a PageFactory: Apple hits srctest.Doer (404 -> BoardNotFound),
	// Page is disabled with a warning and skipped.
	warn := &bytes.Buffer{}
	w := &wired{cfg: cfg, stateDir: t.TempDir(), led: l, warn: warn, live: &liveNote{}}
	w.watch(cfg.Watchlist, time.Now())
	if _, err := w.readBoards(context.Background(), SourceDeps{Doer: d}, pipeline.DropPolicy{}, nil); err != nil {
		t.Fatal(err)
	}
	if len(d.URLs()) == 0 || !strings.Contains(d.URLs()[0], "jobs.apple.com") {
		t.Fatalf("Apple did not use injected Doer: %v", d.URLs())
	}
	if !strings.Contains(warn.String(), "careers-page boards disabled") {
		t.Fatalf("expected page disabled warning, got:\n%s", warn.String())
	}
	if len(w.boards.Items) != 2 || w.boards.Items[1].Outcome != boardSkipped {
		t.Fatalf("items = %+v", w.boards.Items)
	}

	// With a PageFactory: the custom page source is used and is stopped.
	stopped, built := false, 0
	w2 := &wired{cfg: cfg, stateDir: t.TempDir(), led: l, warn: &bytes.Buffer{}, live: &liveNote{}}
	w2.watch(cfg.Watchlist, time.Now())
	deps := SourceDeps{Doer: d, PageFactory: func(context.Context) (sources.Source, func(), error) {
		built++
		return stubSource{ats: posting.Page}, func() { stopped = true }, nil
	}}
	if _, err := w2.readBoards(context.Background(), deps, pipeline.DropPolicy{}, nil); err != nil {
		t.Fatal(err)
	}
	if built != 1 {
		t.Fatalf("PageFactory called %d times, want 1", built)
	}
	if !stopped {
		t.Fatal("PageFactory stop callback was not called")
	}
	if len(w2.boards.Items) != 2 || w2.boards.Items[1].Outcome != boardRead {
		t.Fatalf("items with PageFactory = %+v", w2.boards.Items)
	}
}

type stubSource struct{ ats posting.ATS }

func (s stubSource) ATS() posting.ATS { return s.ats }
func (s stubSource) List(context.Context, sources.Board) ([]posting.Posting, error) {
	return nil, nil
}

// TestReadBoardsWiredWindowedReportHooks exercises wired readBoards end to end
// through a stub egress.Doer for every windowed source (Remote OK, ZipRecruiter,
// Dice, Adzuna). Removing any adapter's Report hook in cmd/vani/runwire.go
// breaks reconcileBoard's windowed routing and fails this test immediately.
func TestReadBoardsWiredWindowedReportHooks(t *testing.T) {
	oldNow := now
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(24 * time.Hour)
	now = func() time.Time { return t1 }
	t.Cleanup(func() { now = oldNow })

	seed := func(t *testing.T, l ledger.Ledger, ps []posting.Posting) {
		t.Helper()
		for _, p := range ps {
			cp := p
			if err := l.Append(context.Background(), ledger.Event{
				V: ledger.SchemaVersion, At: t0, Key: cp.Key, Status: posting.Live, Posting: &cp,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	newWired := func(t *testing.T, l *ledger.File, b sources.Board) *wired {
		t.Helper()
		cfg := config.Default()
		cfg.Watchlist = []sources.Board{b}
		return &wired{
			cfg:      cfg,
			stateDir: t.TempDir(),
			led:      l,
			warn:     &bytes.Buffer{},
			live:     &liveNote{},
		}
	}

	assertWindowed := func(t *testing.T, w *wired, absentKey posting.Key) {
		t.Helper()
		if w.boards == nil {
			t.Fatal("w.boards is nil")
		}
		if w.boards.Read != 1 || w.boards.Windowed != 1 || w.boards.Mass != 0 {
			t.Fatalf("boards report: read=%d windowed=%d mass=%d; want 1/1/0", w.boards.Read, w.boards.Windowed, w.boards.Mass)
		}
		r, ok := w.led.Get(absentKey)
		if !ok {
			t.Fatalf("absent key %s missing from ledger", absentKey)
		}
		if r.Status != posting.Live || r.MissedRuns != 1 || r.Annotations[pipeline.MassShortKey] != "short" {
			t.Fatalf("absent posting %s: status=%s missed=%d ann=%v; want live/1/short", absentKey, r.Status, r.MissedRuns, r.Annotations)
		}
	}

	t.Run("Remote OK", func(t *testing.T) {
		l := newTestLedger(t)
		b := sources.Board{ATS: posting.RemoteOK, Token: remoteok.Token, Company: "Remote OK"}
		var all []posting.Posting
		for i := 1; i <= 10; i++ {
			id := strconv.Itoa(1000 + i)
			k, err := posting.RemoteOKKey(b.Token, id)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, posting.Posting{
				Key: k, ATS: posting.RemoteOK, Company: "Acme",
				Title: fmt.Sprintf("Engineer %d", i), Description: "Build Go services.",
				URL: fmt.Sprintf("https://remoteok.com/remote-jobs/role-%s", id),
			})
		}
		seed(t, l, all)
		body := `[{"last_updated":1794916000,"legal":"API Terms"},` +
			`{"id":"1001","epoch":1794735000,"company":"Acme","position":"Engineer 1","description":"<p>Build Go services.</p>","url":"https://remoteok.com/remote-jobs/role-1001"},` +
			`{"id":"1002","epoch":1794735000,"company":"Acme","position":"Engineer 2","description":"<p>Build Go services.</p>","url":"https://remoteok.com/remote-jobs/role-1002"}]`
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if strings.Contains(r.URL, "remoteok.com") {
				return srctest.Reply{Status: 200, Body: []byte(body)}, true
			}
			return srctest.Reply{}, false
		})
		w := newWired(t, l, b)
		if _, err := w.readBoards(context.Background(), SourceDeps{Doer: d}, pipeline.DropPolicy{}, nil); err != nil {
			t.Fatalf("readBoards Remote OK: %v", err)
		}
		assertWindowed(t, w, all[9].Key)
	})

	t.Run("ZipRecruiter", func(t *testing.T) {
		l := newTestLedger(t)
		b := sources.Board{ATS: posting.ZipRecruiter, Token: ziprecruiter.Token, Company: "ZipRecruiter", Search: "golang"}
		var all []posting.Posting
		var lkList []string
		for i := 1; i <= 10; i++ {
			lk := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("zip-recruiter-id-%02d", i)))
			lkList = append(lkList, lk)
			k, err := posting.ZipRecruiterKey(b.Token, lk)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, posting.Posting{
				Key: k, ATS: posting.ZipRecruiter, Company: "Acme Corp",
				Title: fmt.Sprintf("Engineer %d", i), Description: "Go backend role.",
				URL: "https://www.ziprecruiter.com/job-redirect?match_token=abc" + lk,
			})
		}
		seed(t, l, all)
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if r.URL != ziprecruiter.Endpoint {
				return srctest.Reply{}, false
			}
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if err := json.Unmarshal(r.Body, &msg); err != nil {
				return srctest.Reply{}, false
			}
			switch msg.Method {
			case "initialize":
				return srctest.Reply{
					Status: 200,
					Header: http.Header{"Content-Type": {"application/json"}},
					Body:   []byte(`{"jsonrpc":"2.0","id":` + string(msg.ID) + `,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{"listChanged":false}},"serverInfo":{"name":"jobseeker-mcp","version":"1.0.0"}}}`),
				}, true
			case "notifications/initialized":
				return srctest.Reply{Status: http.StatusAccepted}, true
			case "tools/call":
				row := func(lk, title string) string {
					return fmt.Sprintf(`{"listing_key":%q,"title":%q,"company":"Acme Corp","location":"Austin, Texas","is_remote":false,"salary":{"min_annual":100000,"max_annual":120000},"company_logo":null,"job_redirect_url":"https://www.ziprecruiter.com/job-redirect?match_token=abc%s","job_type":"Full-time · On-site","benefits":"Medical","days_ago":3,"application_status":null,"is_external":false}`, lk, title, lk)
				}
				sc := fmt.Sprintf(`{"request":{"job_role":"golang","filters":{}},"results":[%s,%s],"status":"OK","meta":{"count":2,"limit":5,"total":2},"warnings":[],"conversation_id":"c"}`,
					row(lkList[0], "Engineer 1"), row(lkList[1], "Engineer 2"))
				return srctest.Reply{
					Status: 200,
					Header: http.Header{"Content-Type": {"application/json"}},
					Body:   []byte(`{"jsonrpc":"2.0","id":` + string(msg.ID) + `,"result":{"content":[{"type":"text","text":"x"}],"structuredContent":` + sc + `}}`),
				}, true
			}
			return srctest.Reply{}, false
		})
		w := newWired(t, l, b)
		// ZipRecruiter starts quarantined (sources.DefaultJobBoardReadiness);
		// a verified readiness record is what lets a run list it.
		if err := saveBoardReadiness(w.stateDir, posting.ZipRecruiter, sources.ReadinessVerified, "test", t0); err != nil {
			t.Fatal(err)
		}
		if _, err := w.readBoards(context.Background(), SourceDeps{Doer: d}, pipeline.DropPolicy{}, nil); err != nil {
			t.Fatalf("readBoards ZipRecruiter: %v", err)
		}
		assertWindowed(t, w, all[9].Key)
	})

	t.Run("Dice", func(t *testing.T) {
		l := newTestLedger(t)
		b := sources.Board{
			ATS:     posting.Dice,
			Token:   dice.Token,
			Company: "Dice",
			Search:  "golang",
			Filters: map[string][]string{"posted_within_days": {"7"}},
		}
		var all []posting.Posting
		var guids []string
		for i := 1; i <= 10; i++ {
			g := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
			guids = append(guids, g)
			k, err := posting.DiceKey(b.Token, g)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, posting.Posting{
				Key: k, ATS: posting.Dice, Company: "Example Corp",
				Title: fmt.Sprintf("Engineer %d", i), Description: "Go distributed systems.",
				URL: "https://www.dice.com/job-detail/" + g,
			})
		}
		seed(t, l, all)
		sseReply := func(msg any) srctest.Reply {
			raw, _ := json.Marshal(msg)
			return srctest.Reply{
				Status: 200,
				Header: http.Header{"Content-Type": {"text/event-stream"}},
				Body:   []byte("event: message\ndata: " + string(raw) + "\n\n"),
			}
		}
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if r.URL != dice.Endpoint {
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
			if err := json.Unmarshal(r.Body, &msg); err != nil {
				return srctest.Reply{}, false
			}
			switch msg.Method {
			case "initialize":
				return sseReply(map[string]any{
					"jsonrpc": "2.0", "id": msg.ID,
					"result": map[string]any{
						"protocolVersion": "2025-06-18",
						"capabilities":    map[string]any{"tools": map[string]any{}},
						"serverInfo":      map[string]any{"name": "dice-mcp", "version": "1.0.0"},
					},
				}), true
			case "notifications/initialized":
				return srctest.Reply{Status: http.StatusAccepted}, true
			case "tools/call":
				if msg.Params.Name == "search_jobs" {
					rowObj := func(g string, idx int) map[string]any {
						return map[string]any{
							"id": strings.ReplaceAll(g, "-", ""), "guid": g,
							"title": fmt.Sprintf("Engineer %d", idx), "summary": "Summary.",
							"postedDate": "2026-11-30T12:00:00Z", "modifiedDate": "2026-12-01T12:00:00Z",
							"jobLocation":    map[string]any{"displayName": "Austin, TX"},
							"detailsPageUrl": "https://www.dice.com/job-detail/" + g,
							"companyName":    "Example Corp", "employmentType": "Full-time",
							"workplaceTypes": []any{"On-Site"}, "isRemote": false,
						}
					}
					sc := map[string]any{
						"data":     []any{rowObj(guids[0], 1), rowObj(guids[1], 2)},
						"metadata": map[string]any{"page": 1, "pageSize": 100, "total": 2, "totalPages": 1, "totalJobCount": 2},
					}
					return sseReply(map[string]any{
						"jsonrpc": "2.0", "id": msg.ID,
						"result": map[string]any{
							"content":           []any{map[string]any{"type": "text", "text": "ok"}},
							"structuredContent": sc,
						},
					}), true
				}
				if msg.Params.Name == "get_job_details" {
					return sseReply(map[string]any{
						"jsonrpc": "2.0", "id": msg.ID,
						"result": map[string]any{
							"content": []any{map[string]any{"type": "text", "text": "ok"}},
							"structuredContent": map[string]any{
								"description": "<p>Go distributed systems.</p>",
								"skills":      []any{map[string]any{"name": "Go"}},
							},
						},
					}), true
				}
			}
			return srctest.Reply{}, false
		})
		w := newWired(t, l, b)
		if _, err := w.readBoards(context.Background(), SourceDeps{Doer: d}, pipeline.DropPolicy{}, nil); err != nil {
			t.Fatalf("readBoards Dice: %v", err)
		}
		assertWindowed(t, w, all[9].Key)
	})

	t.Run("Adzuna", func(t *testing.T) {
		t.Setenv(adzunaAppIDEnv, "test-app-id")
		t.Setenv(adzunaAppKeyEnv, "test-app-key")
		l := newTestLedger(t)
		b := sources.Board{
			ATS:     posting.Adzuna,
			Token:   "us",
			Company: "Adzuna",
			Search:  "golang",
			Filters: map[string][]string{"max_days_old": {"7"}},
		}
		var all []posting.Posting
		for i := 1; i <= 10; i++ {
			id := strconv.Itoa(5000 + i)
			k, err := posting.AdzunaKey(b.Token, id)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, posting.Posting{
				Key: k, ATS: posting.Adzuna, Company: "Acme",
				Title: fmt.Sprintf("Engineer %d", i), Description: "Go backend role.",
				URL: fmt.Sprintf("https://www.adzuna.com/details/%s", id),
			})
		}
		seed(t, l, all)
		adzRow := func(id string) string {
			return fmt.Sprintf(`{"id":%q,"title":"Engineer %s","description":"Go backend role.","created":"2026-12-01T09:00:00Z","redirect_url":"https://www.adzuna.com/details/%s","location":{"display_name":"Austin, TX"},"category":{"tag":"it-jobs","label":"IT Jobs"},"company":{"display_name":"Acme"},"salary_is_predicted":"0"}`, id, id, id)
		}
		body := fmt.Sprintf(`{"count":2,"results":[%s,%s]}`, adzRow("5001"), adzRow("5002"))
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if strings.Contains(r.URL, adzuna.Host) {
				return srctest.Reply{Status: 200, Body: []byte(body)}, true
			}
			return srctest.Reply{}, false
		})
		w := newWired(t, l, b)
		if _, err := w.readBoards(context.Background(), SourceDeps{Doer: d}, pipeline.DropPolicy{}, nil); err != nil {
			t.Fatalf("readBoards Adzuna: %v", err)
		}
		assertWindowed(t, w, all[9].Key)
	})
}
