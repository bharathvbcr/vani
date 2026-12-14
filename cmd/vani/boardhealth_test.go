package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

var bhNow = time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)

func bhBoard(token string) sources.Board {
	return sources.Board{ATS: posting.Greenhouse, Token: token, Company: token}
}

func bhRead(b sources.Board) boardReport {
	n := 3
	return boardReport{ATS: string(b.ATS), Token: b.Token, Company: b.Company, Outcome: boardRead, Listed: &n}
}

func bhFail(b sources.Board, why string) boardReport {
	return boardReport{ATS: string(b.ATS), Token: b.Token, Company: b.Company, Outcome: boardFailed, Error: why}
}

func bhHealth(t *testing.T) *boardHealth {
	t.Helper()
	return openBoardHealth(t.TempDir(), func(string, ...any) {})
}

// A board is stale when its last good read is older than 36 hours, by age
// alone: a board no run reached since (Fails 0) is named as well as one that
// fails.
func TestBoardStaleByAgeAlone(t *testing.T) {
	watched := []sources.Board{bhBoard("fresh"), bhBoard("edge"), bhBoard("over"), bhBoard("unreached"), bhBoard("never")}
	doc := boardHealthDoc{Version: boardHealthVersion, Boards: map[string]boardHealthRec{
		boardHealthKey("gh", "fresh"):     {LastOK: bhNow.Add(-30 * time.Hour), Outcome: boardRead},
		boardHealthKey("gh", "edge"):      {LastOK: bhNow.Add(-boardStaleAfter), Outcome: boardRead},
		boardHealthKey("gh", "over"):      {LastOK: bhNow.Add(-boardStaleAfter - time.Minute), Fails: 1, FailSince: bhNow.Add(-time.Hour), Outcome: boardFailed, LastError: "boom"},
		boardHealthKey("gh", "unreached"): {LastOK: bhNow.Add(-5 * 24 * time.Hour), Outcome: boardRead}, // no run reached it
	}}
	stale, n := staleOf(doc, watched, bhNow)
	if n != 2 || len(stale) != 2 || stale[0].Token != "unreached" || stale[1].Token != "over" {
		t.Fatalf("stale = %+v (%d)", stale, n)
	}
	if line := staleBoardLine(stale[0], bhNow); !strings.Contains(line, "no run has tried it since") || !strings.Contains(line, "120h0m0s") {
		t.Fatalf("a board no run reached: %q", line)
	}
	un, un2 := untrackedOf(doc, watched)
	if un2 != 1 || len(un) != 1 || un[0] != "gh:never" {
		t.Fatalf("untracked = %v (%d)", un, un2)
	}
}

// A time stored far past now (a run under a clock that ran ahead) is unreadable,
// so it cannot hold a board fresh once the clock is right; a time a little ahead
// reads as fresh, not old.
func TestBoardHealthFarFutureStampsAreUnreadable(t *testing.T) {
	watched := []sources.Board{bhBoard("ahead"), bhBoard("slightly")}
	doc := boardHealthDoc{Version: boardHealthVersion, Boards: map[string]boardHealthRec{
		boardHealthKey("gh", "ahead"):    {LastOK: bhNow.Add(5 * 365 * 24 * time.Hour), FailSince: bhNow.Add(-50 * time.Hour), Fails: 2},
		boardHealthKey("gh", "slightly"): {LastOK: bhNow.Add(20 * time.Minute)},
	}}
	stale, n := staleOf(doc, watched, bhNow)
	if n != 1 || stale[0].Token != "ahead" || stale[0].LastOK != nil {
		t.Fatalf("stale = %+v", stale) // the far-future last good read is unknown; its failure span stands
	}
	r := doc.Boards[boardHealthKey("gh", "ahead")]
	got := applyAttempt(r, bhFail(bhBoard("ahead"), "x"), bhNow, false)
	if got.LastOK != (time.Time{}) {
		t.Fatalf("a far-future last good read survived an attempt: %+v", got)
	}
}

// The file bounds agree: the worst entry fits, the worst file fits, an error is
// cut on a rune boundary, and a file past the bound is ignored with a warning.
func TestBoardHealthBoundsAndWorstCaseFitsItsFile(t *testing.T) {
	long := strings.Repeat("é", 400) // two bytes a rune
	if got := healthErrorText(long); len(got) > maxHealthErrorBytes || !utf8.ValidString(got) {
		t.Fatalf("error text %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	doc := boardHealthDoc{Version: boardHealthVersion, Boards: map[string]boardHealthRec{}}
	for i := 0; i < maxBoardHealthEntries; i++ {
		key := boardHealthKey("gh", fmt.Sprintf("%0120d", i)) // the longest token the run record keeps
		doc.Boards[key] = boardHealthRec{LastOK: bhNow, FailSince: bhNow, LastTried: bhNow, Fails: maxBoardFailCount,
			Outcome: boardRateLimited, LastError: healthErrorText(long), Seeded: true, DeferredSince: bhNow, ShortSince: bhNow,
			UnansweredSince: bhNow, ZeroSince: bhNow, ZeroReads: maxBoardFailCount, GoneSince: bhNow}
	}
	raw, err := encodeBoardHealth(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxBoardHealthFile {
		t.Fatalf("worst case is %d bytes, bound %d", len(raw), maxBoardHealthFile)
	}
	if per := len(raw) / maxBoardHealthEntries; per > maxBoardHealthEntryBytes {
		t.Fatalf("an entry is %d bytes, bound %d", per, maxBoardHealthEntryBytes)
	}
	path := boardHealthPath(t.TempDir())
	if err := saveBoardHealth(path, doc); err != nil {
		t.Fatal(err)
	}
	if got, ok, warn := loadBoardHealth(path); !ok || warn != "" || len(got.Boards) != maxBoardHealthEntries {
		t.Fatalf("round trip: %d boards ok=%v %q", len(got.Boards), ok, warn)
	}
	// Past the bound: ignored, never half read.
	if err := os.WriteFile(path, bytes.Repeat([]byte(" "), maxBoardHealthFile+10), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok, warn := loadBoardHealth(path); ok || !strings.Contains(warn, "over") || len(got.Boards) != 0 {
		t.Fatalf("an oversized file was read: ok=%v %q", ok, warn)
	}
	// Corrupt: replaced with a warning, run not failed.
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, warn := loadBoardHealth(path); ok || !strings.Contains(warn, "ignored") {
		t.Fatalf("a corrupt file: ok=%v %q", ok, warn)
	}
}

// A save that fails is surfaced (a warning and the run record's health_error),
// and the run still gets the stale list from what it folded.
func TestBoardHealthSaveFailureIsSurfaced(t *testing.T) {
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, "boards"), []byte("a file where the directory should be"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warns []string
	warnf := func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) }
	h := &boardHealth{path: boardHealthPath(state), doc: boardHealthDoc{Version: boardHealthVersion, Boards: map[string]boardHealthRec{
		boardHealthKey("gh", "old"): {LastOK: bhNow.Add(-48 * time.Hour)},
	}}}
	stale, n, saveErr := h.record([]sources.Board{bhBoard("old")}, nil, true, bhNow, warnf)
	if saveErr == "" || len(warns) == 0 || !strings.Contains(warns[0], "not saved") {
		t.Fatalf("save failure hidden: %q %v", saveErr, warns)
	}
	if n != 1 || stale[0].Token != "old" {
		t.Fatalf("stale list lost on a failed save: %+v", stale)
	}
}

// A run cut to some boards folds only what it tried and prunes nothing; a run
// that listed the whole watchlist prunes against the whole watchlist; the board
// whose failure ended the run says nothing about the board.
func TestBoardHealthRecordScopesAndPrunes(t *testing.T) {
	h := bhHealth(t)
	a, b, c := bhBoard("a"), bhBoard("b"), bhBoard("c")
	ended := bhFail(c, "context canceled")
	ended.endedRun = true
	h.doc.Boards[boardHealthKey("gh", "gone")] = boardHealthRec{LastOK: bhNow.Add(-time.Hour)}
	h.doc.Boards[boardHealthKey("gh", "b")] = boardHealthRec{LastOK: bhNow.Add(-2 * time.Hour)}
	// A --board run of a alone: b and the removed board stay.
	h.record([]sources.Board{a, b}, []boardReport{bhRead(a)}, false, bhNow, func(string, ...any) {})
	if _, ok := h.doc.Boards[boardHealthKey("gh", "gone")]; !ok {
		t.Fatal("an incomplete run pruned")
	}
	if r := h.doc.Boards[boardHealthKey("gh", "b")]; !r.LastOK.Equal(bhNow.Add(-2 * time.Hour)) {
		t.Fatalf("a board this run did not try changed: %+v", r)
	}
	// A complete listing of the whole watchlist prunes the removed board, and
	// leaves the ended board out.
	h.record([]sources.Board{a, b, c}, []boardReport{bhRead(a), bhRead(b), ended}, true, bhNow, func(string, ...any) {})
	if _, ok := h.doc.Boards[boardHealthKey("gh", "gone")]; ok {
		t.Fatal("a complete run did not prune the removed board")
	}
	if _, ok := h.doc.Boards[boardHealthKey("gh", "c")]; ok {
		t.Fatal("the board that ended the run was recorded")
	}
	// A board removed and added back starts fresh: no entry, so untracked.
	if un, n := untrackedOf(h.doc, []sources.Board{a, b, c}); n != 1 || un[0] != "gh:c" {
		t.Fatalf("untracked = %v", un)
	}
}

// Failures are counted from the last good read, a good read resets them, and a
// rate-limited or skipped attempt is not a good read.
func TestApplyAttemptCountsFailuresFromTheLastGoodRead(t *testing.T) {
	b := bhBoard("x")
	r := applyAttempt(boardHealthRec{}, bhRead(b), bhNow.Add(-72*time.Hour), false)
	for i := 1; i <= 3; i++ {
		r = applyAttempt(r, bhFail(b, "boom"), bhNow.Add(time.Duration(-70+i)*time.Hour), false)
	}
	skipped := boardReport{ATS: "gh", Token: "x", Outcome: boardSkipped, Error: "cooldown"}
	r = applyAttempt(r, skipped, bhNow, false)
	if r.Fails != 4 || r.Outcome != boardSkipped || !r.LastOK.Equal(bhNow.Add(-72*time.Hour)) || !r.FailSince.Equal(bhNow.Add(-69*time.Hour)) {
		t.Fatalf("%+v", r)
	}
	r = applyAttempt(r, bhRead(b), bhNow, false)
	if r.Fails != 0 || !r.FailSince.IsZero() || !r.LastOK.Equal(bhNow) || r.LastError != "" {
		t.Fatalf("a good read did not reset: %+v", r)
	}
}

// Seeding from the kept run history rebuilds records, marks them seeded and
// never writes the file (the run's record does).
func TestBoardHealthSeedsFromRunHistoryOnce(t *testing.T) {
	state := t.TempDir()
	rec := histRec(1, outcomeOK)
	rec.StartedAt = bhNow.Add(-30 * time.Hour)
	b := bhBoard("seed")
	rec.Boards = &boardsReport{Configured: 1, Failed: 1, Items: []boardReport{bhFail(b, "http 500")}}
	putHistoryRaw(t, state, rec)
	h := openBoardHealth(state, func(string, ...any) {})
	r, ok := h.doc.Boards[boardHealthKey("gh", "seed")]
	if !ok || !r.Seeded || r.Fails != 1 {
		t.Fatalf("seeded record: %+v ok=%v", r, ok)
	}
	if _, err := os.Stat(boardHealthPath(state)); err == nil {
		t.Fatal("opening wrote the file")
	}
}

// Status never says "no stale board" about what it does not know.
func TestBoardHealthStatusLines(t *testing.T) {
	cfg := config.Default()
	cfg.Watchlist = []sources.Board{bhBoard("tracked"), bhBoard("new")}
	state := t.TempDir()
	e := &env{stateDir: state}
	lines := strings.Join(boardHealthLines(e.boardHealthFacet(cfg, bhNow), bhNow), "\n")
	if !strings.Contains(lines, "no run has recorded it yet") {
		t.Fatalf("a missing file read as healthy:\n%s", lines)
	}
	doc := boardHealthDoc{Version: boardHealthVersion, Updated: bhNow.Add(-60 * time.Hour), Boards: map[string]boardHealthRec{
		boardHealthKey("gh", "tracked"): {LastOK: bhNow.Add(-60 * time.Hour), Fails: 3, FailSince: bhNow.Add(-50 * time.Hour), Outcome: boardRateLimited, LastError: "429"},
	}}
	if err := saveBoardHealth(boardHealthPath(state), doc); err != nil {
		t.Fatal(err)
	}
	lines = strings.Join(boardHealthLines(e.boardHealthFacet(cfg, bhNow), bhNow), "\n")
	for _, want := range []string{"last updated 60h0m0s ago", "stale boards (1)", "tracked (gh:tracked)", "not tracked yet (1", "gh:new", "last rate_limited"} {
		if !strings.Contains(lines, want) {
			t.Errorf("status missing %q:\n%s", want, lines)
		}
	}
}

// Prefiltered rows are counted per board and in total.
func TestPrefilteredIsCountedPerBoardAndInTotal(t *testing.T) {
	w := &wired{}
	a, b := bhBoard("a"), bhBoard("b")
	w.noteBoardFetch(a, boardFetch{Prefiltered: 4})
	w.noteBoardFetch(a, boardFetch{Prefiltered: 1})
	w.noteBoardFetch(b, boardFetch{Prefiltered: 7})
	rep := boardsReportOf(2, []boardReport{bhRead(a), bhRead(b)})
	w.mu.Lock()
	w.applyFetchesLocked(&rep)
	w.mu.Unlock()
	if rep.Prefiltered != 12 || rep.Items[0].Prefiltered != 5 || rep.Items[1].Prefiltered != 7 {
		t.Fatalf("%+v", rep)
	}
	if got := boardFetchSummary(&rep); !strings.Contains(got, "12 new rows prefiltered (never stored)") {
		t.Fatalf("summary %q", got)
	}
}

// A mass absence or a clock behind is a failure in the run record, and a
// running run does not read as clean.
func TestRunReportNamesMassAbsenceClockBehindAndRunningRuns(t *testing.T) {
	b := bhBoard("snap")
	listed := 0
	rec := histRec(1, outcomeOK)
	rc := &reconcileCounts{Open: 42, Absent: 42, Mass: true, MassMarked: 42}
	rec.Boards = &boardsReport{Configured: 1, Read: 1, Mass: 1, MassMarked: 42, Items: []boardReport{
		{ATS: "gh", Token: b.Token, Company: "Snap", Outcome: boardRead, Listed: &listed, Reconcile: rc}}}
	// Changed 2026-11-12: a new mass absence is attention, not a failure (a board
	// that lists short every day would otherwise fail a run each day); its
	// deaths after a true mass hold still are.
	if runHasFailures(rec, histT0) {
		t.Fatal("a new mass absence failed the run")
	}
	text := (&env{stateDir: t.TempDir(), stderr: &bytes.Buffer{}}).runReportOf(runRef{ID: runID(rec), Rec: rec}, histT0, true)
	if text.HasFailures || !strings.Contains(text.Text, "Mass absences (1)") || !strings.Contains(text.Text, "42 of 42 open postings absent") {
		t.Fatalf("report:\n%s", text.Text)
	}
	if !strings.Contains(text.Text, "mass absence(s), 42 posting(s) newly held") {
		t.Fatalf("boards line missing the mass count:\n%s", text.Text)
	}

	// A listing that only carries earlier marks is not news.
	carry := histRec(2, outcomeOK)
	carry.Boards = &boardsReport{Configured: 1, Read: 1, Held: 42, Items: []boardReport{
		{ATS: "gh", Token: b.Token, Outcome: boardRead, Listed: &listed, Reconcile: &reconcileCounts{Open: 42, Absent: 42, Held: 42, Mass: true}}}}
	if runHasFailures(carry, histT0) {
		t.Fatal("a listing that only carried a mass hold was a failure")
	}

	behind := histRec(3, outcomeOK)
	n := 5
	behind.Boards = &boardsReport{Configured: 1, Read: 1, ClockBehind: 1, Items: []boardReport{
		{ATS: "gh", Token: "x", Outcome: boardRead, Listed: &n, Reconcile: &reconcileCounts{Open: 9, Absent: 4, ClockBehind: true}}}}
	if !runHasFailures(behind, histT0) {
		t.Fatal("a clock behind the ledger was silent: nothing is being aged")
	}
	text = (&env{stateDir: t.TempDir(), stderr: &bytes.Buffer{}}).runReportOf(runRef{ID: runID(behind), Rec: behind}, histT0, true)
	// Changed 2026-11-12 (review F1): the report says what it saw, events stamped
	// ahead of the clock (and which), not that the clock reads behind now.
	if !strings.Contains(text.Text, "Not aged (1)") || !strings.Contains(text.Text, "events stamped ahead of the run's clock") {
		t.Fatalf("report:\n%s", text.Text)
	}

	running := histRec(4, outcomeRunning)
	running.PID = os.Getpid()
	running.StartedAt = histT0.Add(-time.Minute)
	running.FinishedAt = time.Time{}
	text = (&env{stateDir: t.TempDir(), stderr: &bytes.Buffer{}}).runReportOf(runRef{ID: runID(running), Rec: running}, histT0, true)
	if strings.Contains(text.Text, "No failures in this run.") || !strings.Contains(text.Text, "recorded when the run finishes") {
		t.Fatalf("a running run read as clean:\n%s", text.Text)
	}
}

// A board that fails with ErrBoardNotFound records a sticky GoneSince timestamp
// that survives subsequent transient failures (timeout, 5xx, 429, skipped),
// keeps boardGone() and goneAdvice active in status, sanitizes clock skew past
// pipeline.MaxStampAhead, and clears only on a good read.
func TestBoardHealthStickyGoneSurvivesTransientFailuresAndClearsOnGoodRead(t *testing.T) {
	b := bhBoard("moved")
	t0 := bhNow.Add(-72 * time.Hour)
	r := applyAttempt(boardHealthRec{}, bhRead(b), t0, false)

	// 404 sets sticky GoneSince.
	goneAt := t0.Add(24 * time.Hour)
	notFound := bhFail(b, "sources: board not found: https://boards-api.greenhouse.io/v1/boards/moved/jobs")
	notFound.BoardNotFound = true
	r = applyAttempt(r, notFound, goneAt, false)
	if !r.GoneSince.Equal(goneAt) {
		t.Fatalf("GoneSince = %v, want %v", r.GoneSince, goneAt)
	}

	// Subsequent timeout, 5xx, 429, and skipped all preserve GoneSince.
	transient := []boardReport{
		bhFail(b, "Get https://x: context deadline exceeded"),
		bhFail(b, "sources: unexpected status 503"),
		{ATS: string(b.ATS), Token: b.Token, Company: b.Company, Outcome: boardRateLimited, Error: "sources: rate limited (429)"},
		{ATS: string(b.ATS), Token: b.Token, Company: b.Company, Outcome: boardSkipped, Error: "cooldown"},
	}
	for i, tr := range transient {
		r = applyAttempt(r, tr, goneAt.Add(time.Duration(i+1)*time.Hour), false)
		if !r.GoneSince.Equal(goneAt) {
			t.Fatalf("transient %d (%s) cleared or moved GoneSince: %v", i, tr.Outcome, r.GoneSince)
		}
	}

	// Status still detects boardGone() and prints goneAdvice even though the
	// latest attempt was skipped/429/timeout.
	state := t.TempDir()
	doc := boardHealthDoc{Version: boardHealthVersion, Updated: bhNow, Boards: map[string]boardHealthRec{
		boardHealthKey("gh", "moved"): r,
	}}
	if err := saveBoardHealth(boardHealthPath(state), doc); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Watchlist = []sources.Board{b}
	e := &env{stateDir: state}
	facet := e.boardHealthFacet(cfg, bhNow)
	if len(facet.Stale) != 1 || !facet.Stale[0].boardGone() {
		t.Fatalf("stale = %+v, want boardGone() == true", facet.Stale)
	}
	lines := strings.Join(boardHealthLines(facet, bhNow), "\n")
	if !strings.Contains(lines, "the ATS no longer has this board") || !strings.Contains(lines, goneAdvice("gh", "moved")) {
		t.Fatalf("status missing goneAdvice after transient failures:\n%s", lines)
	}

	// Pre-upgrade health record (ErrBoardNotFound without GoneSince) followed by
	// a transient failure preserves sticky GoneSince.
	legacyGone := boardHealthRec{
		LastOK:    t0,
		LastTried: goneAt,
		FailSince: goneAt,
		Fails:     1,
		Outcome:   boardFailed,
		LastError: notFound.Error,
	}
	migrated := applyAttempt(legacyGone, transient[0], goneAt.Add(time.Hour), false)
	if !migrated.GoneSince.Equal(goneAt) {
		t.Fatalf("pre-upgrade gone record lost gone state on transient failure: %+v", migrated)
	}

	// Clock skew past pipeline.MaxStampAhead clamps GoneSince to at (stays non-zero).
	skewed := r
	skewed.GoneSince = bhNow.Add(pipeline.MaxStampAhead + 24*time.Hour)
	sanitized := skewed.sane(bhNow)
	if !sanitized.GoneSince.Equal(bhNow) {
		t.Fatalf("skewed GoneSince = %v, want %v", sanitized.GoneSince, bhNow)
	}

	// A good read clears GoneSince.
	r = applyAttempt(r, bhRead(b), bhNow, false)
	if !r.GoneSince.IsZero() || r.Fails != 0 {
		t.Fatalf("good read did not clear GoneSince: %+v", r)
	}
}

// boardHealthKey normalizes ATS and token to lowercase trimmed form, matching
// starvedKey and Board.KeyPrefix. loadBoardHealth deterministically merges
// legacy mixed-case and whitespace-padded duplicate keys by keeping the newest
// LastOK or LastTried, and empty tokens never panic.
func TestBoardHealthKeyNormalizationAndLegacyMerge(t *testing.T) {
	if got, want := boardHealthKey("GH", "  Acme-Corp  "), "gh:acme-corp"; got != want {
		t.Fatalf("boardHealthKey = %q, want %q", got, want)
	}
	if got, want := boardHealthKey("GH", "  Acme-Corp  "), starvedKey("gh", "  Acme-Corp  "); got != want {
		t.Fatalf("boardHealthKey %q != starvedKey %q", got, want)
	}
	// Empty / whitespace-only tokens do not panic anywhere.
	emptyBoard := sources.Board{ATS: posting.Greenhouse, Token: "   "}
	if got := boardHealthKey(string(emptyBoard.ATS), emptyBoard.Token); got != "gh:" {
		t.Fatalf("empty token key = %q, want gh:", got)
	}
	_ = goneAdvice("gh", "")
	_, _ = staleOf(boardHealthDoc{Boards: map[string]boardHealthRec{"gh:": {LastOK: bhNow.Add(-48 * time.Hour)}}}, []sources.Board{emptyBoard}, bhNow)
	_ = evaluateBoardHealth(boardHealthDoc{Boards: map[string]boardHealthRec{"gh:": {ZeroReads: 2, ZeroSince: bhNow.Add(-48 * time.Hour)}}}, []sources.Board{emptyBoard}, nil, true, bhNow)

	// Legacy mixed-case duplicate keys merge deterministically to the newest record.
	state := t.TempDir()
	path := boardHealthPath(state)
	older := bhNow.Add(-48 * time.Hour)
	newer := bhNow.Add(-12 * time.Hour)
	raw := fmt.Sprintf(`{
  "version": 1,
  "updated": %q,
  "boards": {
    "gh:Acme": {"last_ok": %q, "last_tried": %q, "outcome": "read"},
    "GH: acme ": {"last_ok": %q, "last_tried": %q, "outcome": "read", "zero_reads": 2, "zero_since": %q},
    "gh:Beta": {"last_ok": %q, "last_tried": %q, "outcome": "read"},
    "gh:beta": {"last_ok": %q, "last_tried": %q, "outcome": "failed", "fails": 1, "last_error": "boom"},
    ":": {"last_ok": %q}
  }
}`, bhNow.Format(time.RFC3339),
		older.Format(time.RFC3339), older.Format(time.RFC3339),
		newer.Format(time.RFC3339), newer.Format(time.RFC3339), older.Format(time.RFC3339),
		older.Format(time.RFC3339), older.Format(time.RFC3339),
		older.Format(time.RFC3339), newer.Format(time.RFC3339),
		newer.Format(time.RFC3339))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	// Repeat load multiple times to catch any map-order nondeterminism.
	for i := 0; i < 10; i++ {
		doc, ok, warn := loadBoardHealth(path)
		if !ok || warn != "" {
			t.Fatalf("load %d: ok=%v warn=%q", i, ok, warn)
		}
		if len(doc.Boards) != 2 {
			t.Fatalf("load %d: got %d boards (%v), want 2", i, len(doc.Boards), doc.Boards)
		}
		acme, ok := doc.Boards["gh:acme"]
		if !ok || !acme.LastOK.Equal(newer) || acme.ZeroReads != 2 {
			t.Fatalf("load %d: acme = %+v (ok=%v), want LastOK=%v ZeroReads=2", i, acme, ok, newer)
		}
		beta, ok := doc.Boards["gh:beta"]
		if !ok || !beta.LastTried.Equal(newer) || beta.Fails != 1 {
			t.Fatalf("load %d: beta = %+v (ok=%v), want LastTried=%v Fails=1", i, beta, ok, newer)
		}
	}

	// Changing token capitalization or surrounding whitespace in config reuses
	// the existing entry without duplicating or losing history.
	h := openBoardHealth(state, func(string, ...any) {})
	recased := sources.Board{ATS: posting.Greenhouse, Token: "  ACME  ", Company: "Acme"}
	zero := 0
	e := bhRead(recased)
	e.Listed = &zero
	h.record([]sources.Board{recased, bhBoard("beta")}, []boardReport{e}, true, bhNow, func(string, ...any) {})
	if len(h.doc.Boards) != 2 {
		t.Fatalf("recasing duplicated entry: %+v", h.doc.Boards)
	}
	if got := h.doc.Boards["gh:acme"]; got.ZeroReads != 3 || !got.ZeroSince.Equal(older) {
		t.Fatalf("recasing lost zero-read history: %+v", got)
	}
}

// boardHealthFacetFrom derives Empty and EmptyCount from health.json joined
// against the folded ledger, so a scoped --board run overwriting runs/last.json
// never hides empty-board warnings for other watched boards.
func TestBoardHealthStatusDerivesEmptyFromHealthAcrossScopedRuns(t *testing.T) {
	state := t.TempDir()
	boardA := bhBoard("alpha")
	boardB := bhBoard("beta")
	boardFuture := bhBoard("future")

	// Ledger holds dead postings for boardA and boardFuture, live posting for boardB.
	l, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		b  sources.Board
		id string
		st posting.Status
	}{
		{boardA, "1", posting.Dead},
		{boardA, "2", posting.Dead},
		{boardB, "1", posting.Live},
		{boardFuture, "1", posting.Dead},
	} {
		k, err := posting.GreenhouseKey(tc.b.Token, tc.id)
		if err != nil {
			t.Fatal(err)
		}
		p := posting.Posting{Key: k, ATS: tc.b.ATS, Company: tc.b.Company, Title: "Engineer", URL: "https://x.test/" + tc.id}
		if err := l.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: bhNow.Add(-48 * time.Hour), Key: k, Status: tc.st, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	// health.json: boardA meets both zero-listing (ZeroReads >= 2, span >= 48h)
	// and empty-board candidate criteria so both candidate paths are active
	// simultaneously; boardB lists postings (ZeroReads: 0); boardFuture has a
	// far-future ZeroSince past MaxStampAhead (must be sanitized and excluded).
	doc := boardHealthDoc{Version: boardHealthVersion, Updated: bhNow, Boards: map[string]boardHealthRec{
		boardHealthKey("gh", "alpha"):  {LastOK: bhNow, Outcome: boardRead, ZeroSince: bhNow.Add(-50 * time.Hour), ZeroReads: 2},
		boardHealthKey("gh", "beta"):   {LastOK: bhNow, Outcome: boardRead},
		boardHealthKey("gh", "future"): {LastOK: bhNow, Outcome: boardRead, ZeroSince: bhNow.Add(pipeline.MaxStampAhead + 24*time.Hour), ZeroReads: 5},
	}}
	if err := saveBoardHealth(boardHealthPath(state), doc); err != nil {
		t.Fatal(err)
	}

	// Simulate a scoped --board beta run overwriting runs/last.json with Empty: nil.
	scoped := histRec(1, outcomeOK)
	one := 1
	scoped.Boards = &boardsReport{Configured: 1, Read: 1, Items: []boardReport{
		{ATS: "gh", Token: "beta", Company: "beta", Outcome: boardRead, Listed: &one},
	}}
	if err := writeRunRecord(runRecordPath(state), scoped); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Watchlist = []sources.Board{boardA, boardB, boardFuture}
	e := &env{stateDir: state}

	// With folded == nil: reads the ledger once and still reports boardA empty.
	reads := 0
	old := statusLedgerRead
	statusLedgerRead = func(dir string) (ledger.Snapshot, error) { reads++; return old(dir) }
	t.Cleanup(func() { statusLedgerRead = old })

	f := e.boardHealthFacet(cfg, bhNow)
	if reads != 1 {
		t.Fatalf("ledger reads = %d, want 1", reads)
	}
	if f.EmptyCount != 1 || len(f.Empty) != 1 || f.Empty[0].Token != "alpha" || f.Empty[0].Closed != 2 {
		t.Fatalf("scoped run hid empty board: Empty=%+v EmptyCount=%d", f.Empty, f.EmptyCount)
	}

	// With a pre-folded ledger: 0 additional reads and same result.
	snap, err := ledger.ReadSnapshotScoped(filepath.Join(state, "ledger"), nil)
	if err != nil {
		t.Fatal(err)
	}
	f2 := e.boardHealthFacetFrom(cfg, bhNow, &foldedLedger{recs: snap.Records})
	if reads != 1 || f2.EmptyCount != 1 || len(f2.Empty) != 1 || f2.Empty[0].Token != "alpha" {
		t.Fatalf("pre-folded: reads=%d Empty=%+v EmptyCount=%d", reads, f2.Empty, f2.EmptyCount)
	}

	// Unreadable ledger surfaces EmptyNote even when there are no zero-listing candidates.
	onlyEmptyDoc := boardHealthDoc{Version: boardHealthVersion, Updated: bhNow, Boards: map[string]boardHealthRec{
		boardHealthKey("gh", "alpha"): {LastOK: bhNow, Outcome: boardRead, ZeroSince: bhNow.Add(-1 * time.Hour), ZeroReads: 1},
	}}
	if err := saveBoardHealth(boardHealthPath(state), onlyEmptyDoc); err != nil {
		t.Fatal(err)
	}
	fErr := e.boardHealthFacetFrom(cfg, bhNow, &foldedLedger{why: "ledger corrupt"})
	if !strings.Contains(fErr.EmptyNote, "ledger corrupt") {
		t.Fatalf("expected EmptyNote on unreadable ledger, got: %+v", fErr)
	}
	if lines := strings.Join(boardHealthLines(fErr, bhNow), "\n"); !strings.Contains(lines, "ledger corrupt") {
		t.Fatalf("boardHealthLines omitted EmptyNote:\n%s", lines)
	}

	// Future-skewed duplicate legacy key does not displace a valid duplicate when loaded at bhNow.
	skewDup := boardHealthDoc{Version: boardHealthVersion, Updated: bhNow, Boards: map[string]boardHealthRec{
		"gh:Alpha": {LastOK: bhNow.Add(-2 * time.Hour), LastTried: bhNow.Add(-2 * time.Hour), Outcome: boardRead},
		"gh:ALPHA": {LastOK: bhNow.Add(pipeline.MaxStampAhead + 24*time.Hour), LastTried: bhNow.Add(pipeline.MaxStampAhead + 24*time.Hour), Outcome: boardFailed, Fails: 1},
	}}
	if err := saveBoardHealth(boardHealthPath(state), skewDup); err != nil {
		t.Fatal(err)
	}
	loadedAt, ok, warn := loadBoardHealthAt(boardHealthPath(state), bhNow)
	if !ok || warn != "" {
		t.Fatalf("loadBoardHealthAt: ok=%v warn=%q", ok, warn)
	}
	if got := loadedAt.Boards["gh:alpha"]; !got.LastOK.Equal(bhNow.Add(-2*time.Hour)) || got.Outcome != boardRead {
		t.Fatalf("future-skewed duplicate displaced valid record: %+v", got)
	}

	// Unreadable health.json surfaces an error on the facet and does not fall back to runs/last.json.
	if err := os.WriteFile(boardHealthPath(state), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := e.boardHealthFacetFrom(cfg, bhNow, &foldedLedger{recs: snap.Records})
	if bad.OK || bad.Reason == "" || bad.EmptyCount != 0 || len(bad.Empty) != 0 {
		t.Fatalf("unreadable health.json: %+v", bad)
	}
}

func TestBoardHealthSortStabilityOnEqualKeys(t *testing.T) {
	sameAt := bhNow.Add(-2 * time.Hour)
	a := boardHealthRec{
		LastTried: bhNow,
		Recent: []boardHealthAttempt{
			{Class: FailureNotFound, At: sameAt},
			{Class: FailureRateLimited, At: sameAt},
		},
	}
	b := boardHealthRec{
		LastTried: bhNow.Add(-1 * time.Hour),
		Recent: []boardHealthAttempt{
			{Class: FailureTransient, At: sameAt},
			{Class: FailureSkipped, At: sameAt},
		},
	}
	merged := mergeBoardHealthRec(a, b)
	wantClasses := []FailureClass{FailureNotFound, FailureRateLimited, FailureTransient, FailureSkipped}
	if len(merged.Recent) != len(wantClasses) {
		t.Fatalf("merged.Recent len=%d, want %d", len(merged.Recent), len(wantClasses))
	}
	for i, w := range wantClasses {
		if merged.Recent[i].Class != w {
			t.Fatalf("merged.Recent[%d].Class=%q, want %q", i, merged.Recent[i].Class, w)
		}
	}

	// ListsNothing orders zero-listing boards by ATS:Token.
	doc := boardHealthDoc{
		Version: boardHealthVersion,
		Updated: bhNow,
		Boards: map[string]boardHealthRec{
			boardHealthKey("gh", "zeta"):  {LastOK: bhNow, Outcome: boardRead, ZeroSince: bhNow.Add(-48 * time.Hour), ZeroReads: 3},
			boardHealthKey("gh", "alpha"): {LastOK: bhNow, Outcome: boardRead, ZeroSince: bhNow.Add(-48 * time.Hour), ZeroReads: 3},
		},
	}
	wl := []sources.Board{
		{ATS: posting.ATS("gh"), Token: "zeta", Company: "ZetaCo"},
		{ATS: posting.ATS("gh"), Token: "alpha", Company: "AlphaCo"},
	}
	ev := evaluateBoardHealth(doc, wl, nil, true, bhNow)
	if len(ev.ListsNothing) != 2 || ev.ListsNothing[0].Token != "alpha" || ev.ListsNothing[1].Token != "zeta" {
		t.Fatalf("ListsNothing unexpected order: %+v", ev.ListsNothing)
	}
}
