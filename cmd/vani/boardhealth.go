package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// Board health tracks each watched board's lifecycle across runs: when it last
// gave a good full read, how many attempts since were not good, and its
// persisted lifecycle state (Healthy, Degraded, GoneConfirmed, Retired). Once a
// board enters GoneConfirmed (via confirmed FailureNotFound observations over
// time, or optional empty-streak escalation on UnknownReadsEmpty adapters),
// runwire invokes pipeline.ReconcileGone to hold and close unmarked,
// unworked-on postings while preserving Protected and WorkedOn records.
//
// A run record says what one run did; a board that fails every run (a host in a
// 429 cooldown, an API that moved) shows as one failed line per run and nothing
// more, while its stored postings sit unrefreshed. Health measures time since
// the last good read, not a run streak: ten manual runs in an afternoon are not
// ten days. A board is stale when that age exceeds boardStaleAfter, so a board
// no run reaches (a run cut short, a daemon that is not running) is named as
// well as one that fails.
//
// A good read is a board that listed. A failed, rate-limited or skipped board
// is not. (A listing that left most of a board's postings absent is a read, and
// reconcile's mass rule has already kept those postings; the run record names
// it.)
//
// The file is <state>/boards/health.json. It never fails a run: a file that
// cannot be read is replaced, with a warning; one that cannot be written is a
// warning and the run record's boards.health_error, and status says how long
// ago the file was last updated. It holds only watched boards (a removed
// board's entry goes; one added back starts fresh), at most
// maxBoardHealthEntries; a watched board without an entry is reported as not
// tracked, never as healthy. Only a run that lists the whole watchlist prunes:
// a run cut to some boards (--board) knows nothing about the others.
//
// The bounds agree: an entry is at most maxBoardHealthEntryBytes as written
// (its key and stored error are bounded, its times and counts are fixed in
// number), so maxBoardHealthEntries of them fit maxBoardHealthFile;
// TestBoardHealthWorstCaseFitsItsFile writes the worst case to prove it.
const (
	boardHealthVersion       = 3
	maxBoardHealthEntries    = 2048
	maxBoardHealthEntryBytes = 4 << 10
	maxBoardHealthFile       = maxBoardHealthEntries*maxBoardHealthEntryBytes + 64<<10
	// maxBoardHealthRecent bounds the ring buffer of recent attempt classes and
	// timestamps stored per board.
	maxBoardHealthRecent = 5
	// maxHealthErrorBytes bounds the reason an entry keeps, in bytes (a run
	// record's one-line error may be 300 runes; the file keeps its start).
	maxHealthErrorBytes = 120
	// boardStaleAfter is how long a board may go without a good read before it
	// is named. With a daily schedule a board that missed one daily read is at
	// most ~24h old; one that missed two is past 36h whatever time of day its
	// last good read was.
	boardStaleAfter = 36 * time.Hour
	// maxStaleListed bounds the boards a run record, the digest and status name
	// one by one; the count stays exact.
	maxStaleListed = 20
	// maxBoardFailCount bounds the attempt counter.
	maxBoardFailCount = 1_000_000
	// minGoneNotFoundCount is the minimum number of confirmed FailureNotFound
	// observations since LastOK required before entering GoneConfirmed.
	minGoneNotFoundCount = 3
	// minGoneConfirmDuration is the minimum elapsed time since GoneSince
	// required alongside minGoneNotFoundCount before entering GoneConfirmed, so
	// transient 404 outages or several manual runs in one afternoon never close
	// postings.
	minGoneConfirmDuration = 48 * time.Hour
)

// BoardLifecycleState is the persisted lifecycle state of a watched board in
// health.json (version 3).
type BoardLifecycleState string

const (
	BoardStateHealthy       BoardLifecycleState = "healthy"
	BoardStateDegraded      BoardLifecycleState = "degraded"
	BoardStateGoneConfirmed BoardLifecycleState = "gone_confirmed"
	BoardStateRetired       BoardLifecycleState = "retired"
)

func validBoardLifecycleState(s BoardLifecycleState) bool {
	switch s {
	case BoardStateHealthy, BoardStateDegraded, BoardStateGoneConfirmed, BoardStateRetired:
		return true
	default:
		return false
	}
}

// FailureClass is the typed outcome classification of one board listing attempt.
type FailureClass string

const (
	FailureNone        FailureClass = "none"
	FailureNotFound    FailureClass = "not_found"
	FailureRateLimited FailureClass = "rate_limited"
	FailureTransient   FailureClass = "transient"
	FailureSkipped     FailureClass = "skipped"
)

func validFailureClass(c FailureClass) bool {
	switch c {
	case FailureNone, FailureNotFound, FailureRateLimited, FailureTransient, FailureSkipped:
		return true
	default:
		return false
	}
}

// boardHealthAttempt is one bounded ring-buffer entry in a board's recent
// attempt history.
type boardHealthAttempt struct {
	Class FailureClass `json:"class"`
	At    time.Time    `json:"at,omitzero"`
}

func boardHealthPath(stateDir string) string {
	return filepath.Join(stateDir, "boards", "health.json")
}

// boardHealthRec is one board's memory.
type boardHealthRec struct {
	// LastOK is the last good read; zero when none is known.
	LastOK time.Time `json:"last_ok,omitzero"`
	// FailSince is the first attempt since LastOK that was not good; zero
	// while the board reads well.
	FailSince time.Time `json:"fail_since,omitzero"`
	// Fails counts attempts since LastOK that were not good.
	Fails     int       `json:"fails,omitempty"`
	LastTried time.Time `json:"last_tried,omitzero"`
	// Outcome is the last attempt's: read, failed, rate_limited or skipped.
	// FailureClass is its typed failure classification.
	// LastError is its one-line reason when it was not good.
	Outcome      string       `json:"outcome,omitempty"`
	FailureClass FailureClass `json:"failure_class,omitempty"`
	LastError    string       `json:"last_error,omitempty"`
	// Recent is a bounded ring buffer (at most maxBoardHealthRecent entries) of
	// the latest attempt classes and timestamps, oldest to newest.
	Recent []boardHealthAttempt `json:"recent,omitempty"`
	// LastListed is how many postings the board listed on its last good read;
	// nil when unknown or no good read has occurred. Preserved across failed
	// attempts.
	LastListed *int `json:"last_listed,omitempty"`
	// Seeded says the record was rebuilt from the kept run history when the
	// file was first made. Run records keep failed boards and may leave read
	// ones out, so a seeded streak can overstate.
	Seeded bool `json:"seeded,omitempty"`
	// DeferredSince and ShortSince start the streak of good reads in which the
	// board deferred new rows past its detail cap, or listed fewer rows than it
	// counted (boardbacklog.go); zero while the last good read did neither. A
	// failed attempt leaves them as they are.
	DeferredSince time.Time `json:"deferred_since,omitzero"`
	ShortSince    time.Time `json:"short_since,omitzero"`
	// UnansweredSince starts the streak of good reads that each left detail
	// requests unanswered (timed out, or not sent after the detail host rate
	// limited the step, srcutil.DetailStep); zero while the last good read left
	// none. A failed attempt leaves it as it is.
	UnansweredSince time.Time `json:"unanswered_since,omitzero"`
	// ZeroSince and ZeroReads are the streak of good reads that each listed 0
	// postings (boardszero.go): when its first read was and how many there
	// are. Both zero while the last good read listed some (or did not say).
	// A failed attempt leaves them as they are.
	ZeroSince time.Time `json:"zero_since,omitzero"`
	ZeroReads int       `json:"zero_reads,omitempty"`
	// State is the board's explicit lifecycle state (v3): Healthy, Degraded,
	// GoneConfirmed, or Retired.
	State BoardLifecycleState `json:"state,omitempty"`
	// NotFoundCount is the number of confirmed FailureNotFound attempts since
	// LastOK. Never cleared by rate-limited, skipped, or transient attempts;
	// cleared only on a good read.
	NotFoundCount int `json:"not_found_count,omitempty"`
	// LastNotFoundAt is when the latest confirmed FailureNotFound occurred.
	LastNotFoundAt time.Time `json:"last_not_found_at,omitzero"`
	// GoneSince is when the board first failed with srcutil.ErrBoardNotFound
	// since LastOK. Kept across later transient failures (timeout, 5xx, 429,
	// skipped) and cleared only on a good read.
	GoneSince time.Time `json:"gone_since,omitzero"`
	// HoldStartedAt is when the board entered GoneConfirmed and its gone-board
	// hold began. Cleared only on a good read that restores Healthy.
	HoldStartedAt time.Time `json:"hold_started_at,omitzero"`
}

type boardHealthDoc struct {
	Version int `json:"version"`
	// Updated is when a run last folded its boards in; status names a file no
	// run has updated for boardStaleAfter.
	Updated time.Time                 `json:"updated,omitzero"`
	Boards  map[string]boardHealthRec `json:"boards"`
}

// sane returns r with every time stored more than pipeline.MaxStampAhead past
// at (written while the clock ran far ahead) made unreadable: a span it
// started restarts at at, and a last good read it claims is unknown. Without
// it, one run under a wrong clock would hold a board fresh once the clock is
// corrected.
func (r boardHealthRec) sane(at time.Time) boardHealthRec {
	ahead := func(t time.Time) bool { return !t.IsZero() && t.After(at.Add(pipeline.MaxStampAhead)) }
	if ahead(r.LastOK) {
		r.LastOK = time.Time{}
	}
	if ahead(r.FailSince) {
		r.FailSince = at
	}
	if ahead(r.LastTried) {
		r.LastTried = time.Time{}
	}
	if ahead(r.DeferredSince) {
		r.DeferredSince = at
	}
	if ahead(r.ShortSince) {
		r.ShortSince = at
	}
	if ahead(r.UnansweredSince) {
		r.UnansweredSince = at
	}
	if ahead(r.ZeroSince) {
		r.ZeroSince, r.ZeroReads = time.Time{}, 0
	}
	if ahead(r.GoneSince) {
		r.GoneSince = at
	}
	if ahead(r.LastNotFoundAt) {
		r.LastNotFoundAt = time.Time{}
	}
	if ahead(r.HoldStartedAt) {
		r.HoldStartedAt = at
	}
	if len(r.Recent) > 0 {
		clean := make([]boardHealthAttempt, len(r.Recent))
		copy(clean, r.Recent)
		for i := range clean {
			if ahead(clean[i].At) {
				clean[i].At = time.Time{}
			}
		}
		r.Recent = clean
	}
	return r
}

// healthErrorText bounds an error to maxHealthErrorBytes on a rune boundary.
func healthErrorText(s string) string {
	if len(s) <= maxHealthErrorBytes {
		return s
	}
	cut := maxHealthErrorBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// staleBoard is one board named as stale.
type staleBoard struct {
	ATS     string `json:"ats"`
	Token   string `json:"token"`
	Company string `json:"company,omitempty"`
	// LastOK is the last good read, absent when none is known.
	LastOK *time.Time `json:"last_ok,omitempty"`
	// Since is what the age is measured from: LastOK, else the first failure.
	Since        time.Time    `json:"since"`
	Fails        int          `json:"fails"`
	Outcome      string       `json:"outcome,omitempty"`
	FailureClass FailureClass `json:"failure_class,omitempty"`
	Gone         bool         `json:"gone,omitempty"`
	Error        string       `json:"error,omitempty"`
	Seeded       bool         `json:"seeded,omitempty"`
	// GoneSince is boardHealthRec.GoneSince for a board that reads as gone.
	GoneSince *time.Time `json:"gone_since,omitempty"`
	// State is the board's lifecycle state (v3).
	State BoardLifecycleState `json:"state,omitempty"`
	// HoldStartedAt is when the board entered GoneConfirmed.
	HoldStartedAt *time.Time `json:"hold_started_at,omitempty"`
}

// boardHealthKey names a board in the file using canonical normalized keys
// (lower-cased and trimmed ATS and token, matching Board.KeyPrefix).
func boardHealthKey(ats, token string) string {
	return strings.ToLower(strings.TrimSpace(ats)) + ":" + strings.ToLower(strings.TrimSpace(oneLine(strings.TrimSpace(token), maxBoardNameRunes)))
}

// normalizeBoardHealthKey normalizes a raw key from health.json into canonical
// boardHealthKey form. Returns "" if raw has no ATS:token separator or is empty.
func normalizeBoardHealthKey(raw string) string {
	ats, tok, ok := strings.Cut(raw, ":")
	if !ok {
		return ""
	}
	ats = strings.ToLower(strings.TrimSpace(ats))
	tok = strings.ToLower(strings.TrimSpace(oneLine(tok, maxBoardNameRunes)))
	if ats == "" || tok == "" {
		return ""
	}
	return ats + ":" + tok
}

// recFreshest returns the newest of LastOK and LastTried for merging legacy
// mixed-case keys.
func recFreshest(r boardHealthRec) time.Time {
	if r.LastTried.After(r.LastOK) {
		return r.LastTried
	}
	return r.LastOK
}

// newerBoardHealthRec reports whether a should win over b when merging legacy
// mixed-case keys in loadBoardHealthAt (mergeBoardHealthRec then fills what the
// winner lacks from the other). Deterministic regardless of map order.
func newerBoardHealthRec(a, b boardHealthRec) bool {
	fa, fb := recFreshest(a), recFreshest(b)
	if !fa.Equal(fb) {
		return fa.After(fb)
	}
	if !a.LastOK.Equal(b.LastOK) {
		return a.LastOK.After(b.LastOK)
	}
	if !a.LastTried.Equal(b.LastTried) {
		return a.LastTried.After(b.LastTried)
	}
	if a.Fails != b.Fails {
		return a.Fails > b.Fails
	}
	if a.GoneSince.IsZero() != b.GoneSince.IsZero() {
		return !a.GoneSince.IsZero()
	}
	if !a.GoneSince.Equal(b.GoneSince) {
		return a.GoneSince.Before(b.GoneSince)
	}
	if a.ZeroReads != b.ZeroReads {
		return a.ZeroReads > b.ZeroReads
	}
	if a.ZeroSince.IsZero() != b.ZeroSince.IsZero() {
		return !a.ZeroSince.IsZero()
	}
	if !a.ZeroSince.Equal(b.ZeroSince) {
		return a.ZeroSince.Before(b.ZeroSince)
	}
	if a.Outcome != b.Outcome {
		return a.Outcome > b.Outcome
	}
	return a.LastError > b.LastError
}

// goodRead is whether a tried board's entry is a good full read.
func goodRead(e boardReport) bool { return e.Outcome == boardRead }

// classifyAttempt maps a boardReport to its typed FailureClass.
func classifyAttempt(e boardReport) FailureClass {
	if goodRead(e) {
		return FailureNone
	}
	switch e.Outcome {
	case boardRateLimited:
		return FailureRateLimited
	case boardSkipped:
		return FailureSkipped
	case boardFailed:
		if e.BoardNotFound || strings.Contains(e.Error, srcutil.ErrBoardNotFound.Error()) {
			return FailureNotFound
		}
		return FailureTransient
	default:
		return FailureTransient
	}
}

func appendRecent(recent []boardHealthAttempt, a boardHealthAttempt) []boardHealthAttempt {
	n := len(recent) + 1
	if n > maxBoardHealthRecent {
		recent = recent[n-maxBoardHealthRecent:]
	}
	out := make([]boardHealthAttempt, 0, len(recent)+1)
	out = append(out, recent...)
	out = append(out, a)
	return out
}

// applyAttempt folds one tried board into its record using the board lifecycle
// state machine (Healthy, Degraded, GoneConfirmed, Retired).
func applyAttempt(r boardHealthRec, e boardReport, at time.Time, seeded bool) boardHealthRec {
	r = r.sane(at)
	class := classifyAttempt(e)
	recent := appendRecent(r.Recent, boardHealthAttempt{Class: class, At: at})
	if goodRead(e) {
		var lastListed *int
		if e.Listed != nil && *e.Listed >= 0 {
			v := *e.Listed
			lastListed = &v
		}
		out := boardHealthRec{
			LastOK:          at,
			LastTried:       at,
			Outcome:         boardRead,
			FailureClass:    FailureNone,
			Recent:          recent,
			LastListed:      lastListed,
			DeferredSince:   r.DeferredSince,
			ShortSince:      r.ShortSince,
			UnansweredSince: r.UnansweredSince,
			ZeroSince:       r.ZeroSince,
			ZeroReads:       r.ZeroReads,
			State:           BoardStateHealthy,
		}
		// If this board entered GoneConfirmed or Retired via empty-streak
		// escalation (NotFoundCount == 0) and still lists 0 postings, preserve
		// its lifecycle state and HoldStartedAt until it lists postings again.
		if r.NotFoundCount == 0 && (r.State == BoardStateGoneConfirmed || r.State == BoardStateRetired) && lastListed != nil && *lastListed == 0 {
			out.State = r.State
			out.HoldStartedAt = r.HoldStartedAt
			out.GoneSince = r.GoneSince
		}
		return out
	}
	// Preserve sticky gone state from a pre-upgrade health record whose prior
	// attempt failed with ErrBoardNotFound before GoneSince existed.
	if r.GoneSince.IsZero() && r.Fails > 0 && r.Outcome == boardFailed && strings.Contains(r.LastError, srcutil.ErrBoardNotFound.Error()) {
		switch {
		case !r.LastTried.IsZero():
			r.GoneSince = r.LastTried
		case !r.FailSince.IsZero():
			r.GoneSince = r.FailSince
		default:
			r.GoneSince = at
		}
		if r.NotFoundCount == 0 {
			r.NotFoundCount = 1
			r.LastNotFoundAt = r.GoneSince
		}
	}
	r.LastTried = at
	r.Outcome = e.Outcome
	r.FailureClass = class
	r.Recent = recent
	if r.Fails == 0 || r.FailSince.IsZero() {
		r.FailSince = at
	}
	r.Fails = min(r.Fails+1, maxBoardFailCount)
	r.LastError = healthErrorText(oneLine(e.Error, maxBoardErrorRunes))
	if class == FailureNotFound {
		if r.GoneSince.IsZero() {
			r.GoneSince = at
		}
		r.NotFoundCount = min(r.NotFoundCount+1, maxBoardFailCount)
		r.LastNotFoundAt = at
		if r.State != BoardStateRetired && r.State != BoardStateGoneConfirmed {
			if r.NotFoundCount >= minGoneNotFoundCount && !r.GoneSince.IsZero() && at.Sub(r.GoneSince) >= minGoneConfirmDuration {
				r.State = BoardStateGoneConfirmed
				if r.HoldStartedAt.IsZero() {
					r.HoldStartedAt = at
				}
			} else {
				r.State = BoardStateDegraded
			}
		}
	} else {
		// Rate-limited, skipped, or transient failures never clear
		// GoneConfirmed or Retired state.
		if r.State != BoardStateGoneConfirmed && r.State != BoardStateRetired {
			r.State = BoardStateDegraded
		}
	}
	r.Seeded = r.Seeded || seeded
	return r
}

// isGone reports whether r indicates the ATS no longer has this board according
// to the persisted board lifecycle state machine. Unlike the legacy v2 ring
// buffer, subsequent rate-limited, skipped, or transient failure streaks never
// clear gone state; only a good read transitions the board back to Healthy.
func (r boardHealthRec) isGone(at time.Time) bool {
	r = r.sane(at)
	if r.State == BoardStateGoneConfirmed || r.State == BoardStateRetired {
		return true
	}
	if r.Fails <= 0 {
		return false
	}
	if r.NotFoundCount > 0 || !r.GoneSince.IsZero() || r.FailureClass == FailureNotFound {
		return true
	}
	return r.Outcome == boardFailed && strings.Contains(r.LastError, srcutil.ErrBoardNotFound.Error())
}

// listsNoneNow is whether the board's last good read listed nothing: its
// LastListed count is zero (v2), or its zero-listing streak is running
// (ZeroReads, which v1 records carry too). Call it on a sane record.
func (r boardHealthRec) listsNoneNow() bool {
	return (r.LastListed != nil && *r.LastListed == 0) || r.ZeroReads > 0
}

// isStale reports whether r has gone more than boardStaleAfter without a good
// read: since is LastOK, else the first failure. A record with neither is
// unknown, not stale. A time a little ahead of at (the clock was set back) reads
// as fresh, never as old; one far ahead is unreadable (sane).
func (r boardHealthRec) isStale(at time.Time) (since time.Time, stale bool) {
	r = r.sane(at)
	since = r.LastOK
	if since.IsZero() {
		since = r.FailSince
	}
	if since.IsZero() || since.After(at) {
		return since, false
	}
	return since, at.Sub(since) > boardStaleAfter
}

// boardHealth is the file for one run: loaded (or seeded) before the listing,
// written once after.
type boardHealth struct {
	path string
	doc  boardHealthDoc
	// fetches are this run's per-board fetch counts, set before record so a
	// good read can start or end a deferred or short streak (boardbacklog.go).
	fetches map[boardKey]boardFetch
}

// openBoardHealth loads the file, seeding it from the kept run history when
// there is none. Nil only for an empty state dir.
func openBoardHealth(stateDir string, warnf func(string, ...any)) *boardHealth {
	if stateDir == "" {
		return nil
	}
	h := &boardHealth{path: boardHealthPath(stateDir)}
	doc, ok, warn := loadBoardHealthAt(h.path, now())
	if warn != "" {
		warnf("%s", warn)
	}
	if !ok && warn == "" {
		seedBoardHealth(stateDir, &doc)
	}
	h.doc = doc
	return h
}

// loadBoardHealth reads the file without clock-skew clamping. ok is false when
// there is none (the caller may seed it); a file that cannot be used is none
// too, with a warning.
func loadBoardHealth(path string) (doc boardHealthDoc, ok bool, warn string) {
	return loadBoardHealthAt(path, time.Time{})
}

// loadBoardHealthAt reads the file, normalizing legacy mixed-case keys in
// deterministic key order. When at is non-zero, each candidate record is
// sanitized at at before duplicate keys are ranked so a future-skewed record
// cannot displace a valid duplicate.
func loadBoardHealthAt(path string, at time.Time) (doc boardHealthDoc, ok bool, warn string) {
	doc = boardHealthDoc{Version: boardHealthVersion, Boards: map[string]boardHealthRec{}}
	f, err := atomicfile.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return doc, false, ""
	}
	if err != nil {
		return doc, false, fmt.Sprintf("board health not read: %v", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxBoardHealthFile+1))
	if err != nil {
		return doc, false, fmt.Sprintf("board health not read: %v", err)
	}
	if len(raw) > maxBoardHealthFile {
		return doc, false, fmt.Sprintf("board health ignored: %s is over %d bytes", path, maxBoardHealthFile)
	}
	var got boardHealthDoc
	if err := json.Unmarshal(raw, &got); err != nil || (got.Version != 1 && got.Version != 2 && got.Version != boardHealthVersion) {
		return doc, false, fmt.Sprintf("board health ignored: %s is not a version %d board health file", path, boardHealthVersion)
	}
	doc.Updated = got.Updated
	keys := make([]string, 0, len(got.Boards))
	for k := range got.Boards {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		r := got.Boards[k]
		if k == "" || len(k) > 4*maxBoardNameRunes || r.Fails < 0 {
			continue
		}
		nk := normalizeBoardHealthKey(k)
		if nk == "" {
			continue
		}
		r.Fails = min(r.Fails, maxBoardFailCount)
		if r.ZeroReads < 0 {
			r.ZeroReads = 0
		}
		r.ZeroReads = min(r.ZeroReads, maxBoardFailCount)
		r.LastError = healthErrorText(oneLine(r.LastError, maxBoardErrorRunes))
		if r.LastListed != nil && *r.LastListed < 0 {
			r.LastListed = nil
		}
		switch got.Version {
		case 1:
			r = upgradeV2ToV3Rec(upgradeV1Rec(r))
		case 2:
			r = upgradeV2ToV3Rec(sanitizeV2Rec(r))
		default:
			r = sanitizeV3Rec(r)
		}
		if !at.IsZero() {
			r = r.sane(at)
		}
		if prev, exists := doc.Boards[nk]; exists {
			doc.Boards[nk] = mergeBoardHealthRec(prev, r)
			continue
		}
		if len(doc.Boards) >= maxBoardHealthEntries {
			continue
		}
		doc.Boards[nk] = r
	}
	return doc, true, ""
}

// upgradeV1Rec migrates a v1 boardHealthRec to v2 losslessly, deriving
// FailureClass and an initial Recent entry from v1 Outcome and LastError.
func upgradeV1Rec(r boardHealthRec) boardHealthRec {
	switch r.Outcome {
	case boardRead:
		r.FailureClass = FailureNone
		at := r.LastTried
		if at.IsZero() {
			at = r.LastOK
		}
		if !at.IsZero() {
			r.Recent = []boardHealthAttempt{{Class: FailureNone, At: at}}
		}
	case boardRateLimited:
		r.FailureClass = FailureRateLimited
	case boardSkipped:
		r.FailureClass = FailureSkipped
	case boardFailed:
		if strings.Contains(r.LastError, srcutil.ErrBoardNotFound.Error()) {
			r.FailureClass = FailureNotFound
		} else {
			r.FailureClass = FailureTransient
		}
	default:
		if r.Fails > 0 {
			r.FailureClass = FailureTransient
		}
	}
	if r.Fails > 0 && r.FailureClass != "" && r.FailureClass != FailureNone {
		at := r.LastTried
		if at.IsZero() {
			at = r.FailSince
		}
		r.Recent = []boardHealthAttempt{{Class: r.FailureClass, At: at}}
	}
	return r
}

// sanitizeV2Rec validates v2-specific fields on load so a corrupted v2 file
// cannot inject unbounded ring-buffer slices or unknown enum values.
func sanitizeV2Rec(r boardHealthRec) boardHealthRec {
	if !validFailureClass(r.FailureClass) {
		r.FailureClass = ""
	}
	if len(r.Recent) > 0 {
		clean := make([]boardHealthAttempt, 0, min(len(r.Recent), maxBoardHealthRecent))
		for _, a := range r.Recent {
			if validFailureClass(a.Class) {
				clean = append(clean, a)
			}
		}
		if len(clean) > maxBoardHealthRecent {
			clean = clean[len(clean)-maxBoardHealthRecent:]
		}
		r.Recent = clean
	}
	return r
}

// upgradeV2ToV3Rec deterministically migrates a sanitized v2 boardHealthRec to
// v3 without losing LastOK, Fails, or GoneSince. It derives NotFoundCount,
// LastNotFoundAt, State, and HoldStartedAt from v2 fields and the Recent ring.
func upgradeV2ToV3Rec(r boardHealthRec) boardHealthRec {
	if r.Fails <= 0 {
		r.State = BoardStateHealthy
		r.NotFoundCount = 0
		r.LastNotFoundAt = time.Time{}
		r.GoneSince = time.Time{}
		r.HoldStartedAt = time.Time{}
		return r
	}
	var nfCount int
	var firstNF, lastNF time.Time
	for i := len(r.Recent) - 1; i >= 0; i-- {
		a := r.Recent[i]
		if a.Class == FailureNone {
			break
		}
		if a.Class == FailureNotFound {
			nfCount++
			if lastNF.IsZero() && !a.At.IsZero() {
				lastNF = a.At
			}
			if !a.At.IsZero() {
				firstNF = a.At
			}
		}
	}
	hasNotFoundSignal := nfCount > 0 || !r.GoneSince.IsZero() || r.FailureClass == FailureNotFound ||
		(r.Outcome == boardFailed && strings.Contains(r.LastError, srcutil.ErrBoardNotFound.Error()))
	if hasNotFoundSignal {
		if nfCount == 0 {
			nfCount = 1
		}
		r.NotFoundCount = min(nfCount, maxBoardFailCount)
		if r.GoneSince.IsZero() {
			switch {
			case !firstNF.IsZero():
				r.GoneSince = firstNF
			case !r.LastTried.IsZero():
				r.GoneSince = r.LastTried
			case !r.FailSince.IsZero():
				r.GoneSince = r.FailSince
			}
		}
		if !lastNF.IsZero() {
			r.LastNotFoundAt = lastNF
		} else if !r.GoneSince.IsZero() {
			r.LastNotFoundAt = r.GoneSince
		}
	}
	if r.NotFoundCount >= minGoneNotFoundCount && !r.GoneSince.IsZero() && !r.LastNotFoundAt.IsZero() && r.LastNotFoundAt.Sub(r.GoneSince) >= minGoneConfirmDuration {
		r.State = BoardStateGoneConfirmed
		if r.HoldStartedAt.IsZero() {
			r.HoldStartedAt = r.LastNotFoundAt
		}
	} else {
		r.State = BoardStateDegraded
	}
	return r
}

// sanitizeV3Rec validates v3 fields on load so a corrupted v3 file cannot
// inject unbounded counters, oversized Recent slices, or unknown enum values.
func sanitizeV3Rec(r boardHealthRec) boardHealthRec {
	r = sanitizeV2Rec(r)
	if r.NotFoundCount < 0 {
		r.NotFoundCount = 0
	}
	r.NotFoundCount = min(r.NotFoundCount, maxBoardFailCount)
	if !validBoardLifecycleState(r.State) {
		r = upgradeV2ToV3Rec(r)
	}
	return r
}

// mergeBoardHealthRec deterministically merges two records that collide after
// canonical key normalization (e.g. mixed-case v1 keys) without losing LastOK
// or ZeroSince.
func mergeBoardHealthRec(a, b boardHealthRec) boardHealthRec {
	primary, secondary := a, b
	if newerBoardHealthRec(b, a) {
		primary, secondary = b, a
	}
	out := primary
	// A gone reading the older record dated after the survivor's last good
	// read still stands while the survivor has failures to read.
	if out.Fails > 0 {
		if out.GoneSince.IsZero() && !secondary.GoneSince.IsZero() && secondary.GoneSince.After(out.LastOK) {
			out.GoneSince = secondary.GoneSince
		} else if !out.GoneSince.IsZero() && !secondary.GoneSince.IsZero() && secondary.GoneSince.After(out.LastOK) && secondary.GoneSince.Before(out.GoneSince) {
			out.GoneSince = secondary.GoneSince
		}
		if secondary.NotFoundCount > out.NotFoundCount && (secondary.LastNotFoundAt.IsZero() || secondary.LastNotFoundAt.After(out.LastOK)) {
			out.NotFoundCount = secondary.NotFoundCount
		}
		if secondary.LastNotFoundAt.After(out.LastNotFoundAt) && secondary.LastNotFoundAt.After(out.LastOK) {
			out.LastNotFoundAt = secondary.LastNotFoundAt
		}
		if out.HoldStartedAt.IsZero() && !secondary.HoldStartedAt.IsZero() && secondary.HoldStartedAt.After(out.LastOK) {
			out.HoldStartedAt = secondary.HoldStartedAt
		}
		if out.State != BoardStateRetired && secondary.State == BoardStateRetired && secondary.LastTried.After(out.LastOK) {
			out.State = BoardStateRetired
		} else if out.State != BoardStateRetired && out.State != BoardStateGoneConfirmed && secondary.State == BoardStateGoneConfirmed && secondary.LastTried.After(out.LastOK) {
			out.State = BoardStateGoneConfirmed
		}
	}
	if secondary.LastOK.After(out.LastOK) {
		out.LastOK = secondary.LastOK
	}
	if out.ZeroSince.IsZero() && !secondary.ZeroSince.IsZero() {
		out.ZeroSince = secondary.ZeroSince
		out.ZeroReads = secondary.ZeroReads
	} else if !out.ZeroSince.IsZero() && !secondary.ZeroSince.IsZero() {
		if secondary.ZeroSince.Before(out.ZeroSince) {
			out.ZeroSince = secondary.ZeroSince
		}
		if secondary.ZeroReads > out.ZeroReads {
			out.ZeroReads = secondary.ZeroReads
		}
	}
	if out.LastListed == nil && secondary.LastListed != nil {
		v := *secondary.LastListed
		out.LastListed = &v
	}
	if out.DeferredSince.IsZero() {
		out.DeferredSince = secondary.DeferredSince
	}
	if out.ShortSince.IsZero() {
		out.ShortSince = secondary.ShortSince
	}
	if out.UnansweredSince.IsZero() {
		out.UnansweredSince = secondary.UnansweredSince
	}
	if len(a.Recent) > 0 || len(b.Recent) > 0 {
		combined := make([]boardHealthAttempt, 0, len(a.Recent)+len(b.Recent))
		combined = append(combined, a.Recent...)
		combined = append(combined, b.Recent...)
		sort.SliceStable(combined, func(i, j int) bool {
			return combined[i].At.Before(combined[j].At)
		})
		if len(combined) > maxBoardHealthRecent {
			combined = combined[len(combined)-maxBoardHealthRecent:]
		}
		out.Recent = combined
	}
	return out
}

// seedBoardHealth rebuilds records from the kept run history, oldest first,
// from the boards each record names. A board a record left out is unknown for
// that run and changes nothing.
func seedBoardHealth(stateDir string, doc *boardHealthDoc) {
	files, _, err := listRunHistory(stateDir, maxRunHistoryScan)
	if err != nil {
		return
	}
	for i := len(files) - 1; i >= 0; i-- {
		f := files[i]
		if !f.Regular {
			continue
		}
		r, err := readRunRecordFile(runHistoryPath(stateDir, f.ID))
		if err != nil || r == nil || r.Boards == nil || r.StartedAt.IsZero() {
			continue
		}
		for _, it := range r.Boards.Items {
			k := boardHealthKey(it.ATS, it.Token)
			if _, known := doc.Boards[k]; !known && len(doc.Boards) >= maxBoardHealthEntries {
				continue
			}
			doc.Boards[k] = applyAttempt(doc.Boards[k], it, r.StartedAt, true)
		}
	}
}

// record folds this run's tried boards in and writes the file. It returns the
// stale boards among watched (at most maxStaleListed, most overdue first), how
// many there are, and why the file could not be saved ("" when it was).
//
// watched is the config's whole watchlist, not this run's cut of it (a run
// limited to some boards says nothing about the others). Only a complete
// listing (every board of the run reached) prunes the boards watched no longer
// names; a listing the run cut short folds what it tried and prunes nothing.
// An entry marked endedRun (the board whose failure was the run's, a cancel
// or a ledger error) is left out: it says nothing about the board.
func (h *boardHealth) record(watched []sources.Board, tried []boardReport, complete bool, at time.Time,
	warnf func(string, ...any)) (stale []staleBoard, n int, saveErr string) {
	if h == nil {
		return nil, 0, ""
	}
	for _, e := range tried {
		if e.endedRun {
			continue
		}
		k := boardHealthKey(e.ATS, e.Token)
		if _, known := h.doc.Boards[k]; !known && len(h.doc.Boards) >= maxBoardHealthEntries {
			continue
		}
		h.doc.Boards[k] = trackListing(trackBacklog(applyAttempt(h.doc.Boards[k], e, at, false), e, h.fetches[boardKey{e.ATS, e.Token}], at), e, at)
	}
	if complete && len(watched) > 0 {
		keys := watchedHealthKeys(watched)
		for k := range h.doc.Boards {
			if _, ok := keys[k]; !ok {
				delete(h.doc.Boards, k)
			}
		}
	}
	h.doc.Updated = at
	if err := saveBoardHealth(h.path, h.doc); err != nil {
		saveErr = healthErrorText(oneLine(err.Error(), maxBoardErrorRunes))
		warnf("board health not saved: %v", err)
	}
	stale, n = staleOf(h.doc, watched, at)
	return stale, n, saveErr
}

func watchedHealthKeys(watchlist []sources.Board) map[string]sources.Board {
	out := make(map[string]sources.Board, len(watchlist))
	for _, b := range watchlist {
		out[boardHealthKey(string(b.ATS), b.Token)] = b
	}
	return out
}

// boardHealthEval is the unified output of evaluateBoardHealth across
// health.json and the folded ledger.
type boardHealthEval struct {
	Stale             []staleBoard
	StaleCount        int
	Gone              []staleBoard
	GoneCount         int
	Empty             []emptyBoard
	EmptyCount        int
	ListsNothing      []zeroBoard
	ListsNothingCount int
	Untracked         []string
	UntrackedCount    int
	StalePrefixes     map[string]bool
}

// evaluateBoardHealth computes Stale, Gone, Empty, ListsNothing, Untracked, and
// StalePrefixes in a single pass over watchlist and (when hasLedger is true)
// recs. Both runs and `vani status` call this evaluator so board health signals
// never diverge or depend on runs/last.json.
func evaluateBoardHealth(doc boardHealthDoc, watchlist []sources.Board, recs []ledger.Record, hasLedger bool, at time.Time) boardHealthEval {
	eval := boardHealthEval{StalePrefixes: map[string]bool{}}
	seen := make(map[string]bool, len(watchlist))

	type ledgerCandidate struct {
		board      sources.Board
		empty      bool
		zero       bool
		zeroReads  int
		zeroSince  time.Time
		prefix     string
		closed     int
		held       int
		anyPosting bool
	}
	var ledgerOrder []*ledgerCandidate
	byPrefix := map[string]*ledgerCandidate{}

	for _, b := range watchlist {
		k := boardHealthKey(string(b.ATS), b.Token)
		if seen[k] {
			continue
		}
		seen[k] = true
		r, ok := doc.Boards[k]
		if !ok {
			eval.UntrackedCount++
			if len(eval.Untracked) < maxStaleListed {
				eval.Untracked = append(eval.Untracked, k)
			}
			continue
		}
		r = r.sane(at)
		gone := r.isGone(at)
		since, stale := r.isStale(at)

		makeEntry := func(entrySince time.Time) staleBoard {
			s := staleBoard{
				ATS:          string(b.ATS),
				Token:        oneLine(b.Token, maxBoardNameRunes),
				Company:      oneLine(b.Company, maxBoardNameRunes),
				Since:        entrySince,
				Fails:        r.Fails,
				Outcome:      r.Outcome,
				FailureClass: r.FailureClass,
				Gone:         gone,
				Error:        r.LastError,
				Seeded:       r.Seeded,
				State:        r.State,
			}
			if !r.LastOK.IsZero() {
				t := r.LastOK
				s.LastOK = &t
			}
			if gone && !r.GoneSince.IsZero() {
				t := r.GoneSince
				s.GoneSince = &t
			}
			if !r.HoldStartedAt.IsZero() {
				t := r.HoldStartedAt
				s.HoldStartedAt = &t
			}
			return s
		}

		if stale {
			eval.Stale = append(eval.Stale, makeEntry(since))
			if p := b.KeyPrefix(); p != "" {
				eval.StalePrefixes[p] = true
			}
		}
		if gone {
			goneSince := since
			if goneSince.IsZero() {
				goneSince = r.LastTried
			}
			eval.Gone = append(eval.Gone, makeEntry(goneSince))
		}

		if hasLedger {
			wantEmpty := r.listsNoneNow()
			reads, zeroSince, wantZero := r.listsNothing(at)
			if wantEmpty || wantZero {
				prefix := b.KeyPrefix()
				if prefix != "" {
					c := &ledgerCandidate{
						board:     b,
						empty:     wantEmpty,
						zero:      wantZero,
						zeroReads: reads,
						zeroSince: zeroSince,
						prefix:    prefix,
					}
					byPrefix[prefix] = c
					ledgerOrder = append(ledgerOrder, c)
				}
			}
		}
	}

	sortStale := func(list []staleBoard) ([]staleBoard, int) {
		sort.Slice(list, func(i, j int) bool {
			if !list[i].Since.Equal(list[j].Since) {
				return list[i].Since.Before(list[j].Since)
			}
			return list[i].ATS+":"+list[i].Token < list[j].ATS+":"+list[j].Token
		})
		n := len(list)
		if len(list) > maxStaleListed {
			list = list[:maxStaleListed]
		}
		return list, n
	}
	eval.Stale, eval.StaleCount = sortStale(eval.Stale)
	eval.Gone, eval.GoneCount = sortStale(eval.Gone)

	if hasLedger && len(byPrefix) > 0 {
		for _, rec := range recs {
			k := string(rec.Key)
			i := strings.LastIndexByte(k, ':')
			if i < 0 {
				continue
			}
			c, ok := byPrefix[k[:i+1]]
			if !ok {
				continue
			}
			c.anyPosting = true
			switch {
			case rec.Status == posting.Dead:
				c.closed++
			case rec.MissedRuns > 0 && rec.Annotations[pipeline.MassMissedSinceKey] != "":
				c.held++
			}
		}
		for _, c := range ledgerOrder {
			if c.empty && c.closed+c.held > 0 {
				eval.Empty = append(eval.Empty, emptyBoard{
					ATS:     string(c.board.ATS),
					Token:   oneLine(c.board.Token, maxBoardNameRunes),
					Company: oneLine(c.board.Company, maxBoardNameRunes),
					Closed:  c.closed,
					Held:    c.held,
				})
			}
			if c.zero && !c.anyPosting {
				eval.ListsNothing = append(eval.ListsNothing, zeroBoard{
					ATS:     string(c.board.ATS),
					Token:   oneLine(c.board.Token, maxBoardNameRunes),
					Company: oneLine(c.board.Company, maxBoardNameRunes),
					Reads:   c.zeroReads,
					Since:   c.zeroSince.UTC(),
				})
			}
		}
		eval.EmptyCount = len(eval.Empty)
		if len(eval.Empty) > maxStaleListed {
			eval.Empty = eval.Empty[:maxStaleListed]
		}
		sort.SliceStable(eval.ListsNothing, func(i, j int) bool {
			return eval.ListsNothing[i].ATS+":"+eval.ListsNothing[i].Token < eval.ListsNothing[j].ATS+":"+eval.ListsNothing[j].Token
		})
		eval.ListsNothingCount = len(eval.ListsNothing)
		if len(eval.ListsNothing) > maxStaleListed {
			eval.ListsNothing = eval.ListsNothing[:maxStaleListed]
		}
	}

	return eval
}

// needsLedgerCheck reports whether any watched board in doc requires inspecting
// the ledger for Empty (LastListed == 0) or ListsNothing (zero-listing streak).
func needsLedgerCheck(doc boardHealthDoc, watchlist []sources.Board, at time.Time) bool {
	for _, b := range watchlist {
		r, ok := doc.Boards[boardHealthKey(string(b.ATS), b.Token)]
		if !ok {
			continue
		}
		r = r.sane(at)
		if r.listsNoneNow() {
			return true
		}
		if _, _, ok := r.listsNothing(at); ok {
			return true
		}
	}
	return false
}

// staleOf lists the watched boards that are stale at at, most overdue first
// (then by key, so the order is stable), cut at maxStaleListed.
func staleOf(doc boardHealthDoc, watchlist []sources.Board, at time.Time) ([]staleBoard, int) {
	eval := evaluateBoardHealth(doc, watchlist, nil, false, at)
	return eval.Stale, eval.StaleCount
}

// stalePrefixesOf returns the complete set of board key prefixes
// (sources.Board.KeyPrefix) for every watched board that is stale at at,
// without applying the maxStaleListed display truncation.
func stalePrefixesOf(doc boardHealthDoc, watchlist []sources.Board, at time.Time) map[string]bool {
	return evaluateBoardHealth(doc, watchlist, nil, false, at).StalePrefixes
}

// readStaleBoardPrefixes reads <state>/boards/health.json and returns the
// complete stale-board prefix set for watchlist at at. Missing or unreadable
// health files fail safe and return nil.
func readStaleBoardPrefixes(stateDir string, watchlist []sources.Board, at time.Time) map[string]bool {
	if stateDir == "" || len(watchlist) == 0 {
		return nil
	}
	doc, ok, _ := loadBoardHealthAt(boardHealthPath(stateDir), at)
	if !ok {
		return nil
	}
	return stalePrefixesOf(doc, watchlist, at)
}

// encodeBoardHealth is the file's bytes. HTML characters are written as they
// are (not <), so an entry's size is bounded by its fields' bounds.
func encodeBoardHealth(doc boardHealthDoc) ([]byte, error) {
	doc.Version = boardHealthVersion
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func saveBoardHealth(path string, doc boardHealthDoc) error {
	raw, err := encodeBoardHealth(doc)
	if err != nil {
		return err
	}
	if len(raw) > maxBoardHealthFile {
		return fmt.Errorf("%d bytes is over the %d byte bound", len(raw), maxBoardHealthFile)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, raw)
}

// untrackedOf lists the watched boards the file holds no entry for (at most
// maxStaleListed, in watchlist order) and how many there are: never read since
// board health began, added since, or past maxBoardHealthEntries. Status
// names them so that "no stale board" never covers a board nothing judged.
func untrackedOf(doc boardHealthDoc, watchlist []sources.Board) ([]string, int) {
	var out []string
	n := 0
	seen := map[string]bool{}
	for _, b := range watchlist {
		k := boardHealthKey(string(b.ATS), b.Token)
		if seen[k] {
			continue
		}
		seen[k] = true
		if _, ok := doc.Boards[k]; ok {
			continue
		}
		n++
		if len(out) < maxStaleListed {
			out = append(out, k)
		}
	}
	return out, n
}

// boardHealthView is status's view of the file judged at at.
type boardHealthView struct {
	Stale      []staleBoard
	StaleCount int
	Untracked  []string
	UntrackedN int
	Updated    time.Time
	Tracked    bool
	Warn       string
	// ZeroCandidates are the watched boards whose good reads keep listing
	// nothing; the ledger has not been asked (boardszero.go).
	ZeroCandidates []zeroBoard
}

// readBoardHealthView reads the file as it stands, judged at at. It writes
// nothing and seeds nothing. Tracked is false when there is no file yet.
func readBoardHealthView(stateDir string, watchlist []sources.Board, at time.Time) boardHealthView {
	doc, ok, warn := loadBoardHealthAt(boardHealthPath(stateDir), at)
	if !ok {
		return boardHealthView{Warn: warn}
	}
	v := boardHealthView{Tracked: true, Updated: doc.Updated}
	v.Stale, v.StaleCount = staleOf(doc, watchlist, at)
	v.Untracked, v.UntrackedN = untrackedOf(doc, watchlist)
	v.ZeroCandidates = zeroCandidatesOf(doc, watchlist, at)
	return v
}

// boardGone is whether the ATS no longer has this board: either the unified
// evaluator found FailureNotFound in the board's recent attempt ring buffer
// with no good read since (s.Gone / s.FailureClass == FailureNotFound), or its
// last attempt failed with the sources "board not found" answer. A board no run
// has tried since its last good read (Fails 0) has no failure to read.
func (s staleBoard) boardGone() bool {
	if s.State == BoardStateGoneConfirmed || s.State == BoardStateRetired {
		return true
	}
	if s.Fails <= 0 {
		return false
	}
	if s.Gone || s.FailureClass == FailureNotFound || (s.GoneSince != nil && !s.GoneSince.IsZero()) {
		return true
	}
	return s.Outcome == boardFailed && strings.Contains(s.Error, srcutil.ErrBoardNotFound.Error())
}

// goneAdvice is what to do about a board the ATS no longer has. The command is
// given only for a token that needs no shell quoting: a board name is
// untrusted text and is never put into a command that would need escaping.
func goneAdvice(ats, token string) string {
	remove := "remove it from the watchlist"
	if plainBoardWord(ats) && plainBoardWord(token) {
		remove = "remove it (vani watchlist remove --ats " + ats + " --token " + token + ")"
	}
	return "the ATS no longer has this board: " + remove + " or add it where it moved; its stored postings stay open until then"
}

// plainBoardWord is whether s is non-empty and made only of letters, digits and . _ - ~,
// and does not start with ~ or - (a shell expands a leading ~ to a home directory, and
// a leading - reads as an option), so it can go into a suggested command unquoted.
func plainBoardWord(s string) bool {
	if s == "" || s[0] == '~' || s[0] == '-' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' || r == '~') {
			return false
		}
	}
	return true
}

// staleBoardLine is one stale board for a person: name, how long, why.
func staleBoardLine(s staleBoard, at time.Time) string {
	name := s.ATS + ":" + s.Token
	if s.Company != "" {
		name = s.Company + " (" + name + ")"
	}
	age := at.Sub(s.Since).Round(time.Hour)
	var when string
	switch {
	case s.LastOK != nil && s.Fails == 0:
		when = fmt.Sprintf("no good read for %s (last %s); no run has tried it since", age, s.LastOK.UTC().Format("2006-01-02 15:04 UTC"))
	case s.LastOK != nil:
		when = fmt.Sprintf("no good read for %s (last %s)", age, s.LastOK.UTC().Format("2006-01-02 15:04 UTC"))
	default:
		when = fmt.Sprintf("no good read on record; failing for %s", age)
	}
	line := name + ": " + when
	if s.Fails > 0 {
		line += fmt.Sprintf(", %d attempt(s) since", s.Fails)
	}
	if s.Outcome != "" && s.Fails > 0 {
		line += ", last " + s.Outcome
	}
	if s.boardGone() {
		if s.Error != "" && !strings.Contains(s.Error, srcutil.ErrBoardNotFound.Error()) {
			line += ": " + srcutil.ErrBoardNotFound.Error() + " (last attempt: " + s.Error + "); " + goneAdvice(s.ATS, s.Token)
		} else {
			line += ": " + srcutil.ErrBoardNotFound.Error() + "; " + goneAdvice(s.ATS, s.Token)
		}
	} else if s.Error != "" {
		line += ": " + s.Error
	}
	if s.Seeded {
		line += " [rebuilt from run history]"
	}
	return line
}

// escalateEmptyReads checks watched boards whose adapter declares
// UnknownReadsEmpty (e.g. SmartRecruiters) for a sustained zero-listing streak
// (>= minGoneNotFoundCount reads spanning >= minGoneConfirmDuration) while the
// ledger still holds open postings for that board. Matching boards escalate to
// BoardStateGoneConfirmed with HoldStartedAt set so they surface clear
// migration alerts and follow the same ReconcileGone hold policy as 404 boards.
// Returns true if any board health record changed.
func (h *boardHealth) escalateEmptyReads(watched []sources.Board, recs []ledger.Record, at time.Time, warnf func(string, ...any)) bool {
	if h == nil || len(watched) == 0 || len(recs) == 0 {
		return false
	}
	openPrefixes := make(map[string]int)
	for _, rec := range recs {
		if rec.Status == posting.Dead || rec.Status == posting.Duplicate || rec.Status == posting.Dropped {
			continue
		}
		k := string(rec.Key)
		if i := strings.LastIndexByte(k, ':'); i >= 0 {
			openPrefixes[k[:i+1]]++
		}
	}
	if len(openPrefixes) == 0 {
		return false
	}
	changed := false
	seen := make(map[string]bool, len(watched))
	for _, b := range watched {
		if sourceCapabilities(b.ATS).UnknownBoard != sources.UnknownReadsEmpty {
			continue
		}
		k := boardHealthKey(string(b.ATS), b.Token)
		if seen[k] {
			continue
		}
		seen[k] = true
		openN := openPrefixes[b.KeyPrefix()]
		if openN == 0 {
			continue
		}
		r, ok := h.doc.Boards[k]
		if !ok {
			continue
		}
		r = r.sane(at)
		if r.State == BoardStateGoneConfirmed || r.State == BoardStateRetired {
			continue
		}
		if r.ZeroReads < minGoneNotFoundCount || r.ZeroSince.IsZero() || at.Sub(r.ZeroSince) < minGoneConfirmDuration {
			continue
		}
		r.State = BoardStateGoneConfirmed
		if r.GoneSince.IsZero() {
			r.GoneSince = r.ZeroSince
		}
		if r.HoldStartedAt.IsZero() {
			r.HoldStartedAt = at
		}
		h.doc.Boards[k] = r
		changed = true
		warnf("empty board escalated: %s/%s (%d open posting(s)): %d consecutive empty reads since %s; %s",
			b.ATS, b.Token, openN, r.ZeroReads, r.ZeroSince.UTC().Format("2006-01-02"), unknownReadsEmptyNoteText)
	}
	return changed
}
