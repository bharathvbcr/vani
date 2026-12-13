package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// TestBoardHealthV1MigrationLosslessAndNormalized verifies that an existing v1
// health.json file upgrades cleanly to v2 on load, normalizes mixed-case and
// whitespace-padded keys, deterministically merges colliding keys without
// losing LastOK or ZeroSince, and synthesizes FailureClass and Recent entries.
func TestBoardHealthV1MigrationLosslessAndNormalized(t *testing.T) {
	state := t.TempDir()
	path := boardHealthPath(state)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	t0 := bhNow.Add(-96 * time.Hour)
	t1 := bhNow.Add(-48 * time.Hour)
	t2 := bhNow.Add(-12 * time.Hour)
	v1JSON := fmt.Sprintf(`{
  "version": 1,
  "updated": %q,
  "boards": {
    "GH:Acme": {
      "last_ok": %q,
      "last_tried": %q,
      "outcome": "read",
      "zero_since": %q,
      "zero_reads": 2
    },
    "gh: acme ": {
      "last_ok": %q,
      "last_tried": %q,
      "outcome": "read"
    },
    "GH:DeadBoard": {
      "last_ok": %q,
      "fail_since": %q,
      "fails": 3,
      "last_tried": %q,
      "outcome": "failed",
      "last_error": "sources: board not found: https://boards-api.greenhouse.io/v1/boards/DeadBoard/jobs"
    }
  }
}`,
		bhNow.Format(time.RFC3339),
		t0.Format(time.RFC3339), t0.Format(time.RFC3339), t0.Format(time.RFC3339),
		t1.Format(time.RFC3339), t1.Format(time.RFC3339),
		t0.Format(time.RFC3339), t1.Format(time.RFC3339), t2.Format(time.RFC3339),
	)
	if err := os.WriteFile(path, []byte(v1JSON), 0o600); err != nil {
		t.Fatal(err)
	}

	doc, ok, warn := loadBoardHealth(path)
	if !ok || warn != "" {
		t.Fatalf("loadBoardHealth v1: ok=%v warn=%q", ok, warn)
	}
	if doc.Version != boardHealthVersion {
		t.Fatalf("version = %d, want %d", doc.Version, boardHealthVersion)
	}
	acme, ok := doc.Boards["gh:acme"]
	if !ok {
		t.Fatalf("normalized key gh:acme missing: %+v", doc.Boards)
	}
	if !acme.LastOK.Equal(t1) {
		t.Errorf("merged LastOK = %v, want newer %v", acme.LastOK, t1)
	}
	if !acme.ZeroSince.Equal(t0) || acme.ZeroReads != 2 {
		t.Errorf("ZeroSince/ZeroReads lost during v1 merge: %v / %d", acme.ZeroSince, acme.ZeroReads)
	}
	dead, ok := doc.Boards["gh:deadboard"]
	if !ok {
		t.Fatalf("normalized key gh:deadboard missing: %+v", doc.Boards)
	}
	if dead.FailureClass != FailureNotFound {
		t.Errorf("v1 gone FailureClass = %q, want %q", dead.FailureClass, FailureNotFound)
	}
	if !dead.isGone(bhNow) {
		t.Errorf("v1 migrated gone board not recognized as gone: %+v", dead)
	}
}

// TestBoardHealthCorruptedV2Files verifies adversarial/corrupted v2 files:
// unknown version, invalid FailureClass, oversized Recent ring buffer, negative
// LastListed/Fails/ZeroReads, and malformed keys are sanitized or rejected.
func TestBoardHealthCorruptedV2Files(t *testing.T) {
	state := t.TempDir()
	path := boardHealthPath(state)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	// Unsupported version 99 is ignored with a warning.
	if err := os.WriteFile(path, []byte(`{"version":99,"boards":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, warn := loadBoardHealth(path); ok || !strings.Contains(warn, "ignored") {
		t.Fatalf("version 99: ok=%v warn=%q", ok, warn)
	}

	// Corrupted v2 fields: oversized Recent (>5), invalid enum, negative LastListed,
	// negative Fails (dropped), negative ZeroReads (clamped to 0), key without ':'.
	raw := fmt.Sprintf(`{
  "version": 2,
  "updated": %q,
  "boards": {
    "gh:corrupt": {
      "last_ok": %q,
      "fails": 2,
      "outcome": "failed",
      "failure_class": "bogus_class",
      "last_listed": -5,
      "zero_reads": -3,
      "recent": [
        {"class": "not_found", "at": %q},
        {"class": "bogus", "at": %q},
        {"class": "transient", "at": %q},
        {"class": "transient", "at": %q},
        {"class": "transient", "at": %q},
        {"class": "rate_limited", "at": %q},
        {"class": "skipped", "at": %q}
      ]
    },
    "gh:negfails": {"fails": -1},
    "nocolon": {"fails": 1}
  }
}`,
		bhNow.Format(time.RFC3339),
		bhNow.Add(-48*time.Hour).Format(time.RFC3339),
		bhNow.Add(-6*time.Hour).Format(time.RFC3339),
		bhNow.Add(-5*time.Hour).Format(time.RFC3339),
		bhNow.Add(-4*time.Hour).Format(time.RFC3339),
		bhNow.Add(-3*time.Hour).Format(time.RFC3339),
		bhNow.Add(-2*time.Hour).Format(time.RFC3339),
		bhNow.Add(-1*time.Hour).Format(time.RFC3339),
		bhNow.Format(time.RFC3339),
	)
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	doc, ok, warn := loadBoardHealth(path)
	if !ok || warn != "" {
		t.Fatalf("sanitized v2 load: ok=%v warn=%q", ok, warn)
	}
	if _, exists := doc.Boards["gh:negfails"]; exists {
		t.Error("entry with negative fails was kept")
	}
	if _, exists := doc.Boards["nocolon"]; exists {
		t.Error("malformed key without colon was kept")
	}
	r, ok := doc.Boards["gh:corrupt"]
	if !ok {
		t.Fatalf("gh:corrupt missing: %+v", doc.Boards)
	}
	if r.FailureClass != "" {
		t.Errorf("invalid FailureClass kept: %q", r.FailureClass)
	}
	if r.LastListed != nil {
		t.Errorf("negative LastListed kept: %v", *r.LastListed)
	}
	if r.ZeroReads != 0 {
		t.Errorf("negative ZeroReads kept: %d", r.ZeroReads)
	}
	if len(r.Recent) != maxBoardHealthRecent {
		t.Fatalf("Recent len = %d, want %d: %+v", len(r.Recent), maxBoardHealthRecent, r.Recent)
	}
	// The oldest valid entry (not_found) was evicted when truncated to the last 5 valid entries.
	if r.isGone(bhNow) {
		t.Errorf("evicted not_found still marked gone: %+v", r.Recent)
	}
}

// TestBoardHealthRingBuffer404ThenTransients verifies that a board returning
// ErrBoardNotFound stays classified as gone across 5+ subsequent transient,
// rate-limited, or skipped failures via sticky GoneSince (while Recent keeps
// the latest 5 attempts for diagnostic context), shows both the gone warning
// and transient context in vani status, and clears on a good read.
func TestBoardHealthRingBuffer404ThenTransients(t *testing.T) {
	b := bhBoard("MovedCo")
	notFound := boardReport{
		ATS:           string(b.ATS),
		Token:         b.Token,
		Company:       b.Company,
		Outcome:       boardFailed,
		Error:         srcutil.ErrBoardNotFound.Error() + ": 404",
		BoardNotFound: true,
	}
	rateLimited := boardReport{
		ATS:     string(b.ATS),
		Token:   b.Token,
		Company: b.Company,
		Outcome: boardRateLimited,
		Error:   "sources: rate limited (429)",
	}
	skipped := boardReport{
		ATS:     string(b.ATS),
		Token:   b.Token,
		Company: b.Company,
		Outcome: boardSkipped,
		Error:   "host in cooldown",
	}
	timeout := bhFail(b, "context deadline exceeded")

	// Start with a good read 48h ago, then 404 on Monday, then 429 on Tuesday.
	r := applyAttempt(boardHealthRec{}, bhRead(b), bhNow.Add(-48*time.Hour), false)
	r = applyAttempt(r, notFound, bhNow.Add(-24*time.Hour), false)
	if !r.isGone(bhNow) {
		t.Fatalf("after 404: expected gone: %+v", r)
	}

	// Up to 4 transient/429 failures keep the board classified as gone.
	for i := 1; i <= 4; i++ {
		attempt := timeout
		if i == 1 {
			attempt = rateLimited
		}
		r = applyAttempt(r, attempt, bhNow.Add(-time.Duration(20-i)*time.Hour), false)
		if len(r.Recent) > maxBoardHealthRecent {
			t.Fatalf("step %d: ring buffer exceeded %d: %d", i, maxBoardHealthRecent, len(r.Recent))
		}
		if !r.isGone(bhNow) {
			t.Fatalf("after 404 + %d transient(s): expected still gone: %+v", i, r)
		}
	}

	// Verify vani status output shows BOTH the gone warning and the recent transient error.
	state := t.TempDir()
	doc := boardHealthDoc{
		Version: boardHealthVersion,
		Updated: bhNow,
		Boards:  map[string]boardHealthRec{boardHealthKey("gh", "MovedCo"): r},
	}
	if err := saveBoardHealth(boardHealthPath(state), doc); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Watchlist = []sources.Board{b}
	e := &env{stateDir: state}
	f := e.boardHealthFacet(cfg, bhNow)
	if f.GoneCount != 1 || len(f.Gone) != 1 || f.StaleCount != 1 {
		t.Fatalf("facet gone=%d stale=%d: %+v", f.GoneCount, f.StaleCount, f)
	}
	lines := strings.Join(boardHealthLines(f, bhNow), "\n")
	for _, want := range []string{
		srcutil.ErrBoardNotFound.Error(),
		"last attempt: context deadline exceeded",
		"the ATS no longer has this board",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("status output missing %q:\n%s", want, lines)
		}
	}

	// A 5th transient failure rolls FailureNotFound out of the 5-entry Recent
	// ring buffer (kept for diagnostics), but sticky GoneSince keeps isGone true.
	r5 := applyAttempt(r, timeout, bhNow, false)
	if len(r5.Recent) != maxBoardHealthRecent {
		t.Fatalf("Recent len = %d, want %d", len(r5.Recent), maxBoardHealthRecent)
	}
	if !r5.isGone(bhNow) {
		t.Fatalf("after 5 transients post-404: expected sticky GoneSince to keep isGone true: %+v", r5)
	}

	// Verify 5 consecutive rate_limited or skipped attempts after 404 also stay gone.
	for _, tc := range []struct {
		name    string
		attempt boardReport
	}{
		{"5x transient", timeout},
		{"5x rate_limited", rateLimited},
		{"5x skipped", skipped},
	} {
		rec := applyAttempt(boardHealthRec{}, bhRead(b), bhNow.Add(-48*time.Hour), false)
		rec = applyAttempt(rec, notFound, bhNow.Add(-24*time.Hour), false)
		for i := 1; i <= 5; i++ {
			rec = applyAttempt(rec, tc.attempt, bhNow.Add(-time.Duration(10-i)*time.Hour), false)
		}
		if !rec.isGone(bhNow) {
			t.Fatalf("%s: isGone = false, want true (GoneSince=%v, Fails=%d)", tc.name, rec.GoneSince, rec.Fails)
		}
		recOK := applyAttempt(rec, bhRead(b), bhNow, false)
		if recOK.isGone(bhNow) || !recOK.GoneSince.IsZero() {
			t.Fatalf("%s: good read did not clear gone: %+v", tc.name, recOK)
		}
	}

	// A good read immediately clears gone status and GoneSince.
	rOK := applyAttempt(r5, bhRead(b), bhNow, false)
	if rOK.isGone(bhNow) || !rOK.GoneSince.IsZero() || rOK.FailureClass != FailureNone || rOK.Fails != 0 {
		t.Fatalf("good read did not clear gone status: %+v", rOK)
	}
}

// TestScopedRunPreservesEmptyBoardInStatus verifies that vani status computes
// Empty and EmptyCount from health.json + the folded ledger rather than
// runs/last.json, so a scoped --board run overwriting runs/last.json never
// erases empty-board alerts.
func TestScopedRunPreservesEmptyBoardInStatus(t *testing.T) {
	state := t.TempDir()
	emptyB := sources.Board{ATS: posting.Greenhouse, Token: "WasActive", Company: "WasActive"}
	otherB := sources.Board{ATS: posting.Greenhouse, Token: "OtherCo", Company: "OtherCo"}
	watchlist := []sources.Board{emptyB, otherB}

	// Seed the ledger with a dead posting for emptyB.
	putLedgerPosting(t, state, emptyB, "1", posting.Dead)

	// Full run: emptyB lists 0, otherB lists 3.
	h := openBoardHealth(state, func(string, ...any) {})
	h.record(watchlist, []boardReport{noneRead(emptyB, 0), noneRead(otherB, 3)}, true, bhNow.Add(-2*time.Hour), func(string, ...any) {})

	// Now simulate a scoped --board run touching ONLY otherB, overwriting runs/last.json
	// with Empty: nil, EmptyCount: 0.
	h.record(watchlist, []boardReport{noneRead(otherB, 3)}, false, bhNow, func(string, ...any) {})
	scopedRec := histRec(2, outcomeOK)
	scopedRec.Boards = &boardsReport{Configured: 1, Read: 1, Items: []boardReport{noneRead(otherB, 3)}}
	if err := writeRunRecord(state, scopedRec); err != nil {
		t.Fatal(err)
	}

	// vani status must still report emptyB in Empty and EmptyCount!
	cfg := config.Default()
	cfg.Watchlist = watchlist
	e := &env{stateDir: state}
	f := e.boardHealthFacet(cfg, bhNow)
	if f.EmptyCount != 1 || len(f.Empty) != 1 || f.Empty[0].Token != "WasActive" || f.Empty[0].Closed != 1 {
		t.Fatalf("scoped run erased Empty from status: %+v", f)
	}
	lines := strings.Join(boardHealthLines(f, bhNow), "\n")
	if !strings.Contains(lines, "WasActive (gh:WasActive)") || !strings.Contains(lines, "1 closed") {
		t.Fatalf("status lines missing empty board after scoped run:\n%s", lines)
	}
}

// TestBoardHealthClockSkewSanitizesRecent verifies that far-future timestamps
// in Recent and LastOK/ZeroSince are sanitized by sane(at) and cannot freeze
// staleness or corrupt gone/zero evaluation.
func TestBoardHealthClockSkewSanitizesRecent(t *testing.T) {
	future := bhNow.Add(365 * 24 * time.Hour)
	r := boardHealthRec{
		LastOK:       future,
		FailSince:    bhNow.Add(-48 * time.Hour),
		Fails:        2,
		Outcome:      boardFailed,
		FailureClass: FailureTransient,
		Recent: []boardHealthAttempt{
			{Class: FailureNotFound, At: future},
			{Class: FailureTransient, At: bhNow.Add(-time.Hour)},
		},
	}
	s := r.sane(bhNow)
	if !s.LastOK.IsZero() {
		t.Errorf("far-future LastOK survived sane: %v", s.LastOK)
	}
	if !s.Recent[0].At.IsZero() {
		t.Errorf("far-future Recent[0].At survived sane: %v", s.Recent[0].At)
	}
	if s.Recent[1].At.IsZero() {
		t.Errorf("valid Recent[1].At was zeroed: %+v", s.Recent)
	}
	if _, stale := r.isStale(bhNow); !stale {
		t.Error("board with far-future LastOK and 48h FailSince should be stale")
	}
}

// TestBoardHealthV2WorstCaseFitsFile verifies that a full maxBoardHealthEntries
// v2 file with 5-entry Recent buffers, FailureClass, and LastListed fits within
// maxBoardHealthEntryBytes and maxBoardHealthFile.
func TestBoardHealthV2WorstCaseFitsFile(t *testing.T) {
	long := strings.Repeat("é", 400)
	listed := 99999
	recent := make([]boardHealthAttempt, maxBoardHealthRecent)
	for i := range recent {
		recent[i] = boardHealthAttempt{Class: FailureRateLimited, At: bhNow.Add(-time.Duration(i) * time.Hour)}
	}
	doc := boardHealthDoc{Version: boardHealthVersion, Updated: bhNow, Boards: map[string]boardHealthRec{}}
	for i := 0; i < maxBoardHealthEntries; i++ {
		key := boardHealthKey("gh", fmt.Sprintf("%0120d", i))
		doc.Boards[key] = boardHealthRec{
			LastOK:          bhNow,
			FailSince:       bhNow,
			LastTried:       bhNow,
			Fails:           maxBoardFailCount,
			Outcome:         boardRateLimited,
			FailureClass:    FailureRateLimited,
			LastError:       healthErrorText(long),
			Recent:          recent,
			LastListed:      &listed,
			Seeded:          true,
			DeferredSince:   bhNow,
			ShortSince:      bhNow,
			UnansweredSince: bhNow,
			ZeroSince:       bhNow,
			ZeroReads:       maxBoardFailCount,
		}
	}
	raw, err := encodeBoardHealth(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxBoardHealthFile {
		t.Fatalf("v2 worst case is %d bytes, bound %d", len(raw), maxBoardHealthFile)
	}
	if per := len(raw) / maxBoardHealthEntries; per > maxBoardHealthEntryBytes {
		t.Fatalf("v2 entry is %d bytes, bound %d", per, maxBoardHealthEntryBytes)
	}
	// Round-trip through JSON to verify version=2 and Recent length=5.
	var back boardHealthDoc
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Version != 2 || len(back.Boards) != maxBoardHealthEntries {
		t.Fatalf("round-trip version=%d count=%d", back.Version, len(back.Boards))
	}
}

// TestBoardHealthGoneSinceAcrossMergeAndRinglessRecords guards the merge of
// the pipe-notes-health lane (#305: sticky GoneSince) with the src-boards lane
// (#348: Recent ring and v1/v2 key merge): a record with no ring still reads as
// gone from its GoneSince, and folding two legacy keys keeps a gone reading
// dated after the survivor's last good read, never one a good read ended.
func TestBoardHealthGoneSinceAcrossMergeAndRinglessRecords(t *testing.T) {
	goneAt := bhNow.Add(-30 * time.Hour)
	ringless := boardHealthRec{FailSince: goneAt, LastTried: bhNow.Add(-time.Hour), Fails: 3, Outcome: boardRateLimited,
		FailureClass: FailureRateLimited, GoneSince: goneAt}
	if !ringless.isGone(bhNow) {
		t.Fatalf("ringless record with GoneSince not gone: %+v", ringless)
	}
	older := boardHealthRec{LastOK: bhNow.Add(-72 * time.Hour), LastTried: goneAt, FailSince: goneAt, Fails: 1,
		Outcome: boardFailed, FailureClass: FailureNotFound, GoneSince: goneAt}
	newer := boardHealthRec{LastOK: bhNow.Add(-72 * time.Hour), LastTried: bhNow.Add(-2 * time.Hour), FailSince: goneAt, Fails: 2,
		Outcome: boardFailed, FailureClass: FailureTransient}
	for _, m := range []boardHealthRec{mergeBoardHealthRec(older, newer), mergeBoardHealthRec(newer, older)} {
		if !m.GoneSince.Equal(goneAt) || m.Fails != 2 {
			t.Fatalf("merge lost the gone reading or the newer record: %+v", m)
		}
	}
	readSince := boardHealthRec{LastOK: bhNow.Add(-time.Hour), LastTried: bhNow.Add(-time.Hour), Outcome: boardRead, FailureClass: FailureNone}
	if m := mergeBoardHealthRec(older, readSince); !m.GoneSince.IsZero() || m.isGone(bhNow) {
		t.Fatalf("a good read since did not end the gone reading: %+v", m)
	}
}
