package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/pipeline"
)

// `vani runs` reads the run history (runhistory.go): list the finished runs,
// show one, and print one's failures as the plain text the Mac app copies.
// The failure report has one owner, runReportOf below: the app calls
// `vani runs failures --json` and copies its text, so the CLI and the app never
// word a failure two ways. A run is named by its id (runID); no id, or
// "latest", is last.json, the same record `vani status --json` reports.

// runsVersion is the contract version of `runs ... --json`. Fields are only
// added; a reader ignores the ones it does not know.
const runsVersion = 1

// The failure report is bounded: one line is cut at maxReportLine runes and
// the report at maxReportBytes, and it says how many lines each cut touched.
// The header and the files list are kept whole (they are a handful of lines),
// so the cut only ever takes failed boards and backend causes from the end.
const (
	maxReportLine  = 600
	maxReportBytes = 24 << 10
	// reportFooterReserve is room left for the line that says what was cut.
	reportFooterReserve = 400
)

func (e *env) cmdRuns(args []string) error {
	if len(args) == 0 {
		return usagef("runs: expected subcommand list, show or failures")
	}
	switch args[0] {
	case "list":
		return e.runsList(args[1:])
	case "show":
		return e.runsShow(args[1:])
	case "failures":
		return e.runsFailures(args[1:])
	}
	return usagef("runs: unknown subcommand %q (want list, show or failures)", args[0])
}

// runsArgs parses `[--json] [ID]`: the flag may come before or after the id.
func (e *env) runsArgs(name string, args []string, wantID bool) (asJSON bool, id string, err error) {
	flags := e.newFlags("runs " + name)
	j := e.jsonFlag(flags, "one JSON object on stdout")
	var rest []string
	for len(args) > 0 {
		if err := flags.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return false, "", err
			}
			return false, "", usageError{err.Error()}
		}
		args = flags.Args()
		if len(args) > 0 {
			rest = append(rest, args[0])
			args = args[1:]
		}
	}
	if !wantID && len(rest) > 0 {
		return false, "", usagef("runs %s: unexpected arguments: %v", name, rest)
	}
	if len(rest) > 1 {
		return false, "", usagef("runs %s: expected at most one run id, got %v", name, rest)
	}
	if len(rest) == 1 && rest[0] != "latest" {
		if !validRunID(rest[0]) {
			return false, "", usagef("runs %s: %q is not a run id (vani runs list shows them)", name, truncateRunes(rest[0], 60))
		}
		id = rest[0]
	}
	return *j, id, nil
}

// runRef is one run found for the CLI: its record and where it came from.
type runRef struct {
	ID string
	// Source is "last" (runs/last.json) or "history" (runs/history/<id>.json).
	Source string
	Path   string
	Rec    runRecord
}

// errNoRunRecorded is findRun's answer when last.json does not exist.
var errNoRunRecorded = errors.New("no run has been recorded yet")

// findRun resolves id to a record. "" is the latest run, last.json. A named
// run is the history's file for it, or last.json when that is the run (a run
// whose history write failed, or one still going). A file that exists but
// cannot be read is an error naming why, never "no such run".
func (e *env) findRun(id string) (runRef, error) {
	if id == "" {
		r, err := readRunRecord(e.stateDir)
		switch {
		case err != nil:
			return runRef{}, fmt.Errorf("the latest run's record: %w", err)
		case r == nil:
			return runRef{}, errNoRunRecorded
		}
		return runRef{ID: runID(*r), Source: "last", Path: runRecordPath(e.stateDir), Rec: *r}, nil
	}
	path := runHistoryPath(e.stateDir, id)
	if st, err := os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() {
			return runRef{}, fmt.Errorf("run %s: its history entry is not a regular file", id)
		}
		r, err := readHistoryRecord(path)
		if err != nil {
			return runRef{}, fmt.Errorf("run %s: %w", id, err)
		}
		if r != nil {
			return runRef{ID: id, Source: "history", Path: path, Rec: *r}, nil
		}
		// The entry vanished between Lstat and read: fall through as if absent.
	} else if !errors.Is(err, fs.ErrNotExist) {
		return runRef{}, fmt.Errorf("run %s: %w", id, err)
	}
	if r, err := readRunRecord(e.stateDir); err == nil && r != nil && runID(*r) == id {
		return runRef{ID: id, Source: "last", Path: runRecordPath(e.stateDir), Rec: *r}, nil
	}
	return runRef{}, fmt.Errorf("no run %s (vani runs list shows the runs it has)", id)
}

// runRow is one run in `runs list`.
type runRow struct {
	ID string `json:"id"`
	// Source is where the row was read: "history", or "last" for a run not in
	// the history (still going, never finished, or its history write failed).
	Source string `json:"source"`
	// Latest marks the run last.json holds, the one `status` reports.
	Latest       bool      `json:"latest,omitempty"`
	State        string    `json:"state"`
	Trigger      string    `json:"trigger,omitempty"`
	StartedAt    time.Time `json:"started_at"`
	FinishedAt   time.Time `json:"finished_at,omitzero"`
	DurationSec  *float64  `json:"duration_sec,omitempty"`
	FailedBoards int       `json:"failed_boards"`
	HasFailures  bool      `json:"has_failures"`
	// Error is the run's own error line (not a board's), bounded.
	Error string `json:"error,omitempty"`
}

// runProblem is a history file that could not be listed as a run. It is
// reported, never dropped: a missing run and an unreadable one differ.
type runProblem struct {
	// ID is the file's run id, or "latest" for last.json.
	ID    string `json:"id"`
	Error string `json:"error"`
}

type runsListJSON struct {
	Version    int          `json:"version"`
	StateDir   string       `json:"state_dir"`
	HistoryDir string       `json:"history_dir"`
	Runs       []runRow     `json:"runs"`
	Problems   []runProblem `json:"problems"`
	// Unlisted counts history files beyond maxRunHistoryScan, which the
	// listing did not read.
	Unlisted int `json:"unlisted,omitempty"`
}

func rowOf(id, source string, r runRecord, at time.Time) runRow {
	row := runRow{ID: id, Source: source, State: runState(r, at), Trigger: r.Trigger, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
		HasFailures: runHasFailures(r, at), Error: oneLine(r.Error, maxReportLine)}
	if r.Boards != nil {
		row.FailedBoards = r.Boards.Failed
	}
	if !r.FinishedAt.IsZero() {
		d := max(r.FinishedAt.Sub(r.StartedAt).Seconds(), 0)
		row.DurationSec = &d
	}
	return row
}

// runHasFailures says whether a run has anything to report: a failed or
// interrupted run, a run error, a board that failed to list, a listing that
// aged nothing on events stamped ahead of the clock, postings that died at the
// end of a true mass hold (not one only a short listing held), a pay fetch that
// failed, a backend error, or a stage that could not finish its check
// (impressions, the per-run log, the shadow, exclusions that could not read a
// posting, logos, a partial near-duplicate pass, a cosine that did not load,
// a knowledge-base warm that did not run, a digest warning, notes that were
// off or paused, a fail-open keep other than coverage unknown, a note whose
// relevance could not be computed). A skipped slot is not a failure. Coverage
// unknown, a notes floor or budget, deferred or gone details, a pay fetch
// that was skipped, a listing that newly mass-marked postings (attention),
// postings carried through a mass hold, deaths after a short listing's hold
// and deaths that wait a read are shown and are not failures. The Mac app's button
// follows the same rule (LastRun.hasFailures); a contract test holds the two
// together.
func runHasFailures(r runRecord, at time.Time) bool {
	st := runState(r, at)
	if st == outcomeSkipped {
		return false
	}
	if st == outcomeFailed || st == outcomeInterrupted || r.Error != "" {
		return true
	}
	if r.Boards != nil && (r.Boards.Failed > 0 || failedBoardItems(r.Boards) > 0 || r.Boards.ClockBehind > 0 || r.Boards.MassDead > 0) {
		return true
	}
	if r.ImpressionsError != "" || r.LogDropped > 0 {
		return true
	}
	if r.Shadow.failed() {
		return true
	}
	if ex := r.Exclusions; ex != nil && (ex.BodyUnavailable > 0 || ex.Unread > 0) {
		return true
	}
	if lg := r.Logos; lg != nil && (lg.Failed > 0 || lg.StateReset != "") {
		return true
	}
	if nd := r.NearDup; nd != nil && (nd.Partial || nd.SimilarityErrors > 0 || nd.SimilarityOff != "" || nd.WorkedOnUnread != "") {
		return true
	}
	if semanticFailed(r.Semantic) || semanticFailed(r.SemanticPre) {
		return true
	}
	if r.DigestWarning != "" || r.Explain.failed() {
		return true
	}
	if a := r.Advance; a != nil && (failOpenUnchecked(a.FailOpen) || a.Notes.UnknownRelevance > 0) {
		return true
	}
	if r.Boards != nil && r.Boards.PayFailed > 0 {
		return true
	}
	b := r.BackendErrors
	return b != nil && (len(b.Causes) > 0 || b.Unrecorded > 0)
}

// semanticFailed is a knowledge-base warm that did not do what it was asked.
// A warm that ran and spent its budget is not one: the cosine, or the next
// run, still has the work. Nil means the warm did not run.
func semanticFailed(s *semanticReport) bool {
	if s == nil {
		return false
	}
	if s.Unavailable || s.Failed > 0 || s.Canceled {
		return true
	}
	// A vector log that could not be used (or had to be started again) did not
	// stop the warm, but it is not a clean one: the postings it held are
	// embedded again, which costs hours.
	if s.VectorsErr != "" || s.VectorsRefused > 0 || s.VectorsRebuilt {
		return true
	}
	n := strings.ToLower(s.Note)
	return strings.Contains(n, "not run") || strings.Contains(n, "stopped early") ||
		strings.Contains(n, "stored description unreadable") || strings.Contains(n, "marks could not be read")
}

// failOpenUnchecked is a check that did not run. Coverage unknown is not one:
// the check ran and found no must-haves.
func failOpenUnchecked(c pipeline.FailOpenCounts) bool {
	return c.EmptyDescription > 0 || c.TitleUnread > 0 || c.LocationUnreadable > 0 || c.PrescoreFailed > 0 ||
		c.SemanticUnavailable > 0 || c.SemanticCacheUnreadable > 0 || c.SemanticGenericTarget > 0 || c.SemanticThin > 0 || c.SemanticUncached > 0 ||
		c.Other > 0
}

func failedBoardItems(b *boardsReport) int {
	n := 0
	for _, it := range b.Items {
		if boardDidNotList(it.Outcome) {
			n++
		}
	}
	return n
}

// boardDidNotList is whether a board item is a failure the report names: a
// board that failed, or one a host's rate limit stopped (it counts in Failed
// too, see cmd/vani/boards.go).
func boardDidNotList(outcome string) bool {
	return outcome == boardFailed || outcome == boardRateLimited
}

func (e *env) runsList(args []string) error {
	asJSON, _, err := e.runsArgs("list", args, false)
	if err != nil {
		return err
	}
	at := now()
	out := runsListJSON{Version: runsVersion, StateDir: e.stateDir, HistoryDir: filepath.Join(e.stateDir, runRecordDir, runHistoryDir),
		Runs: []runRow{}, Problems: []runProblem{}}
	files, more, lerr := listRunHistory(e.stateDir, maxRunHistoryScan)
	if lerr != nil {
		return fmt.Errorf("read the run history: %w", lerr)
	}
	out.Unlisted = more
	seen := map[string]bool{}
	for _, f := range files {
		seen[f.ID] = true
		if !f.Regular {
			out.Problems = append(out.Problems, runProblem{ID: f.ID, Error: "not a regular file"})
			continue
		}
		r, rerr := readHistoryRecord(runHistoryPath(e.stateDir, f.ID))
		if rerr != nil {
			out.Problems = append(out.Problems, runProblem{ID: f.ID, Error: oneLine(rerr.Error(), 300)})
			continue
		}
		if r == nil { // vanished since it was listed
			continue
		}
		out.Runs = append(out.Runs, rowOf(f.ID, "history", *r, at))
	}
	last, lastErr := readRunRecord(e.stateDir)
	switch {
	case lastErr != nil:
		out.Problems = append(out.Problems, runProblem{ID: "latest", Error: oneLine(lastErr.Error(), 300)})
	case last != nil:
		id := runID(*last)
		if seen[id] {
			for i := range out.Runs {
				if out.Runs[i].ID == id {
					out.Runs[i].Latest = true
				}
			}
		} else {
			row := rowOf(id, "last", *last, at)
			row.Latest = true
			out.Runs = append(out.Runs, row)
		}
	}
	// ids sort in time order; the newest first, as the history lists them.
	sortRows(out.Runs)
	return e.reply(asJSON, out, nil, func() {
		if len(out.Runs) == 0 && len(out.Problems) == 0 {
			fmt.Fprintln(e.stdout, "no run has been recorded yet")
			return
		}
		for _, r := range out.Runs {
			mark := " "
			if r.Latest {
				mark = "*"
			}
			fails := ""
			if r.FailedBoards > 0 {
				fails = fmt.Sprintf("  %d board(s) failed", r.FailedBoards)
			}
			fmt.Fprintf(e.stdout, "%s %s  %-11s %-8s%s\n", mark, r.ID, r.State, r.Trigger, fails)
		}
		for _, p := range out.Problems {
			fmt.Fprintf(e.stdout, "! %s  unreadable: %s\n", p.ID, p.Error)
		}
		if out.Unlisted > 0 {
			fmt.Fprintf(e.stdout, "(%d older history file(s) not listed)\n", out.Unlisted)
		}
	})
}

func sortRows(rows []runRow) {
	slices.SortStableFunc(rows, func(a, b runRow) int { return compareIDNewer(a.ID, b.ID) })
}

// runShowJSON is `runs show --json`: the whole record, as written.
type runShowJSON struct {
	Version int       `json:"version"`
	ID      string    `json:"id"`
	Source  string    `json:"source"`
	Path    string    `json:"path"`
	State   string    `json:"state"`
	Record  runRecord `json:"record"`
}

func (e *env) runsShow(args []string) error {
	asJSON, id, err := e.runsArgs("show", args, true)
	if err != nil {
		return err
	}
	ref, err := e.findRun(id)
	if err != nil {
		return e.reply(asJSON, nil, err, nil)
	}
	at := now()
	return e.reply(asJSON, runShowJSON{Version: runsVersion, ID: ref.ID, Source: ref.Source, Path: ref.Path, State: runState(ref.Rec, at), Record: ref.Rec}, nil, func() {
		fmt.Fprint(e.stdout, e.runReportOf(ref, at, true).Text)
	})
}

// runFailuresJSON is `runs failures --json`. Text is always the report, so a
// client that copies it never copies nothing: a run with no failures says so.
type runFailuresJSON struct {
	Version     int    `json:"version"`
	ID          string `json:"id"`
	Source      string `json:"source"`
	HasFailures bool   `json:"has_failures"`
	Text        string `json:"text"`
	// CutLines and ShortenedLines are what the bounds took out of Text; both
	// are also said in its last line.
	CutLines       int `json:"cut_lines,omitempty"`
	ShortenedLines int `json:"shortened_lines,omitempty"`
}

func (e *env) runsFailures(args []string) error {
	asJSON, id, err := e.runsArgs("failures", args, true)
	if err != nil {
		return err
	}
	ref, err := e.findRun(id)
	if err != nil {
		return e.reply(asJSON, nil, err, nil)
	}
	rep := e.runReportOf(ref, now(), false)
	return e.reply(asJSON, runFailuresJSON{Version: runsVersion, ID: ref.ID, Source: ref.Source, HasFailures: rep.HasFailures,
		Text: rep.Text, CutLines: rep.CutLines, ShortenedLines: rep.ShortenedLines}, nil, func() {
		fmt.Fprint(e.stdout, rep.Text)
	})
}

// runReport is the report text and what bounding it took out.
type runReport struct {
	Text           string
	HasFailures    bool
	CutLines       int
	ShortenedLines int
}

// reportBuilder collects the report's lines under the bounds.
type reportBuilder struct {
	lines     []string
	bytes     int
	shortened int
}

// line cleans s to one line, hides secrets, and cuts it at maxReportLine.
func (b *reportBuilder) clean(s string) string {
	full := oneLine(redactSecrets(s), 1<<20)
	if utf8.RuneCountInString(full) > maxReportLine {
		b.shortened++
		return oneLine(full, maxReportLine)
	}
	return full
}

func (b *reportBuilder) add(s string) {
	b.lines = append(b.lines, s)
	b.bytes += len(s) + 1
}

// Secrets are not expected in a run record (errors name boards, status codes
// and request ids; Manvi redacts provider keys), so this is the second line of
// defence for text that is about to be pasted somewhere else: a header or
// token-looking value, and a key-looking string, are replaced.
var (
	secretKV     = regexp.MustCompile(`(?i)\b(authorization|x-api-key|api[-_ ]?key|apikey|access[-_ ]?token|secret|password|passwd)(["']?\s*[:=]\s*["']?)(?:bearer\s+|basic\s+)?[^\s"',;&]+`)
	secretBearer = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	secretKey    = regexp.MustCompile(`\b(?:sk|pk|rk)-[A-Za-z0-9_-]{16,}`)
)

func redactSecrets(s string) string {
	s = secretKV.ReplaceAllString(s, "${1}${2}[redacted]")
	s = secretBearer.ReplaceAllString(s, "${1} [redacted]")
	return secretKey.ReplaceAllString(s, "[redacted]")
}

// reportLogs are the logs a run may have written, as they exist now. runs/
// manual.log is the app's last manual run (each app-started run replaces it,
// and the app keeps the replaced ones in runs/history/); logs/vani.*.log are
// the daemon's under launchd, which holds every run it made. This is for a run
// that did not record its log (runRecord.Log: a daemon's, a shell's, an older
// app's): nothing says which log is its own, so it names what exists and when
// it was last written. A run that did record one is reported by runLogReport.
func (e *env) reportLogs() []string {
	var out []string
	for _, p := range []string{
		filepath.Join(e.stateDir, runRecordDir, "manual.log"),
		filepath.Join(e.stateDir, "logs", "vani.err.log"),
		filepath.Join(e.stateDir, "logs", "vani.out.log"),
	} {
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		out = append(out, fmt.Sprintf("Log: %s (%d bytes, last written %s)", p, st.Size(), st.ModTime().UTC().Format(time.RFC3339)))
	}
	return out
}

// runReportOf is the one formatter of a run's failures. detail adds the run's
// ledger and advance lines (`runs show`); the copy text (`runs failures`)
// leaves them out.
func (e *env) runReportOf(ref runRef, at time.Time, detail bool) runReport {
	r := ref.Rec
	state := runState(r, at)
	has := runHasFailures(r, at)
	b := &reportBuilder{}

	// Header: kept whole.
	b.add("Vani run report")
	b.add(b.clean("Run: " + ref.ID))
	trigger := r.Trigger
	if trigger == "" {
		trigger = "unknown"
	}
	if r.Options != nil {
		if s := optionsSummary(*r.Options); s != "" {
			trigger += " (" + s + ")"
		}
	}
	b.add(b.clean("Trigger: " + trigger))
	b.add("Started: " + r.StartedAt.UTC().Format(time.RFC3339))
	if r.FinishedAt.IsZero() {
		b.add("Finished: not recorded")
	} else {
		b.add(fmt.Sprintf("Finished: %s (took %s)", r.FinishedAt.UTC().Format(time.RFC3339), max(r.FinishedAt.Sub(r.StartedAt), 0).Round(time.Second)))
	}
	b.add(b.clean("Outcome: " + state))
	if r.Stage != "" {
		b.add(b.clean("Failed at: " + r.Stage))
	}
	if r.Error != "" {
		b.add(b.clean("Error: " + r.Error))
	}
	if r.Cause != "" {
		b.add(b.clean("Cause: " + r.Cause))
	}
	if detail {
		if r.Boards != nil {
			line := fmt.Sprintf("Boards: %d of %d read, %d failed, %d skipped, %d not reached; %d postings listed",
				r.Boards.Read, r.Boards.Configured, r.Boards.Failed, r.Boards.Skipped, r.Boards.NotReached, r.Boards.Listed)
			if extra := boardFetchSummary(r.Boards); extra != "" {
				line += "; " + extra
			}
			b.add(b.clean(line))
			for _, l := range shortListingLines(r.Boards) {
				b.add(b.clean(l))
			}
			for _, l := range deferredBacklogLines(r.Boards, runReportAt(r, at)) {
				b.add(b.clean(l))
			}
		}
		if a := r.Advance; a != nil {
			b.add(b.clean(fmt.Sprintf("Advance: %d of %d eligible attempted (cap %d), %d unread, %d failed, %d deferred; stopped: %s",
				a.Attempted, a.Eligible, a.Limit, a.Unread, a.Failed, a.Deferred, orNone(a.Stopped))))
			if s := failOpenSummary(a.FailOpen); s != "" {
				b.add(b.clean("Could not check: " + s))
			}
			if s := notesGateSummary(a.Notes); s != "" {
				b.add(b.clean("Notes gate: " + s))
			}
		}
		if r.CountsBefore != nil && r.CountsAfter != nil {
			b.add(fmt.Sprintf("Ledger: %d -> %d postings", sumCounts(r.CountsBefore), sumCounts(r.CountsAfter)))
		}
		if r.DigestWarning != "" {
			b.add(b.clean("Digest warning: " + r.DigestWarning))
		}
		if s := r.SemanticPre; s != nil {
			b.add(b.clean("Semantic before advance: " + semanticShowLine(s)))
		}
		if s := r.Semantic; s != nil {
			b.add(b.clean("Semantic: " + semanticShowLine(s)))
		}
		if n := r.Explain; n != nil {
			b.add(b.clean("Notes: " + n.Mode + ": " + n.Note))
		}
		if nd := r.NearDup; nd != nil && (nd.DigestedBoardCarriedOver > 0 || nd.SimilarityOff != "" || nd.SimilarityNote != "") {
			if nd.DigestedBoardCarriedOver > 0 {
				b.add(fmt.Sprintf("Near-duplicates: %d reading(s) carried over", nd.DigestedBoardCarriedOver))
			}
			if nd.SimilarityOff != "" {
				b.add(b.clean("Near-duplicates: " + nd.SimilarityOff))
			}
			if nd.SimilarityNote != "" {
				b.add(b.clean("Near-duplicates: " + nd.SimilarityNote))
			}
		}
	}
	b.add(b.clean("Run record: " + ref.Path))
	if l, ok := e.runLogReport(ref); ok {
		b.add(b.clean(l))
	} else {
		for _, l := range e.reportLogs() {
			b.add(b.clean(l))
		}
	}

	// Failures: cut from the end when they do not fit.
	var detailLines []string
	if r.Boards != nil {
		failed := 0
		for _, it := range r.Boards.Items {
			if !boardDidNotList(it.Outcome) {
				continue
			}
			failed++
			detailLines = append(detailLines, b.clean(boardLine(it)))
		}
		if hidden := r.Boards.Failed - failed; hidden > 0 {
			detailLines = append(detailLines, fmt.Sprintf("(%d more failed board(s) are not in the record: it keeps a bounded number)", hidden))
		}
		if len(detailLines) > 0 {
			detailLines = append([]string{fmt.Sprintf("Failed boards (%d of %d):", r.Boards.Failed, r.Boards.Configured)}, detailLines...)
		}
		var mass, behind, massDead, setBack []string
		for _, it := range r.Boards.Items {
			if it.Outcome != boardRead || it.Reconcile == nil {
				continue
			}
			if it.Reconcile.MassMarked > 0 {
				mass = append(mass, b.clean(massLine(it)))
			}
			if it.Reconcile.MassDead > 0 {
				massDead = append(massDead, b.clean(massDeadLine(it)))
			}
			switch {
			case it.Reconcile.ClockBehind && it.Reconcile.ClockSetBack:
				setBack = append(setBack, b.clean(clockBehindLine(it)))
			case it.Reconcile.ClockBehind:
				behind = append(behind, b.clean(clockBehindLine(it)))
			}
		}
		if len(setBack) > 0 {
			detailLines = append(detailLines, fmt.Sprintf("Not aged, clock set back (%d, attention, not a failure): a quorum of these boards' own events are days ahead of this run's clock, so nothing absent was aged; nothing was killed:", r.Boards.ClockSetBack))
			detailLines = append(detailLines, setBack...)
		}
		if hidden := r.Boards.Mass - len(mass); hidden > 0 {
			mass = append(mass, fmt.Sprintf("(%d more mass absence(s) are not in the record: it keeps a bounded number)", hidden))
		}
		if len(mass) > 0 {
			detailLines = append(detailLines, fmt.Sprintf("Mass absences (%d): the board answered, but a share of its open postings were missing, so they were kept and are held before they can die:", r.Boards.Mass))
			detailLines = append(detailLines, mass...)
		}
		if hidden := r.Boards.ClockBehind - len(behind); hidden > 0 {
			behind = append(behind, fmt.Sprintf("(%d more board(s) not aged are not in the record: it keeps a bounded number)", hidden))
		}
		if len(behind) > 0 {
			detailLines = append(detailLines, fmt.Sprintf("Not aged (%d): the ledger holds events stamped ahead of this run's clock, so nothing absent was aged until the clock passes them (the clock is behind, or those events came from a clock that ran ahead):", r.Boards.ClockBehind))
			detailLines = append(detailLines, behind...)
		}
		if hidden := r.Boards.MassDead; hidden > 0 {
			shown := 0
			for _, it := range r.Boards.Items {
				if it.Reconcile != nil {
					shown += it.Reconcile.MassDead
				}
			}
			if shown < hidden {
				massDead = append(massDead, fmt.Sprintf("(%d more posting(s) that died after a mass hold are on boards not in the record: it keeps a bounded number)", hidden-shown))
			}
			detailLines = append(detailLines, fmt.Sprintf("Died after a mass hold (%d): their boards stopped listing them at once and never listed them again before the hold ended; check the boards still list their roles:", r.Boards.MassDead))
			detailLines = append(detailLines, massDead...)
		}
		if r.Boards.HealthError != "" {
			detailLines = append(detailLines, b.clean("Board health not saved: "+r.Boards.HealthError+" (its stale list is this run's view only)"))
		}
		if r.Boards.StaleCount > 0 {
			when := r.FinishedAt
			if when.IsZero() {
				when = at
			}
			detailLines = append(detailLines, fmt.Sprintf("Stale boards (%d): no good read for over %s, so their postings were not refreshed:",
				r.Boards.StaleCount, boardStaleAfter))
			for _, s := range r.Boards.Stale {
				detailLines = append(detailLines, b.clean(staleBoardLine(s, when)))
			}
			if hidden := r.Boards.StaleCount - len(r.Boards.Stale); hidden > 0 {
				detailLines = append(detailLines, fmt.Sprintf("(%d more stale board(s); vani status names them)", hidden))
			}
		}
		if r.Boards.EmptyCount > 0 {
			detailLines = append(detailLines, fmt.Sprintf("Boards that list nothing now though they listed before (%d):", r.Boards.EmptyCount))
			for _, eb := range r.Boards.Empty {
				detailLines = append(detailLines, b.clean(emptyBoardLine(eb)))
			}
			if hidden := r.Boards.EmptyCount - len(r.Boards.Empty); hidden > 0 {
				detailLines = append(detailLines, fmt.Sprintf("(%d more such board(s); vani status names them)", hidden))
			}
		}
		if len(r.Boards.Removed) > 0 {
			detailLines = append(detailLines, fmt.Sprintf("Boards removed from the watchlist (%d):", len(r.Boards.Removed)))
			for _, rb := range r.Boards.Removed {
				detailLines = append(detailLines, b.clean(removedBoardLine(rb)))
			}
		}
	}
	if r.Boards == nil && state == outcomeRunning {
		// A run's record is saved when it starts and when it finishes, so a
		// running run's board report is not in it yet (even when its listing
		// is long done): say so, with what the live progress already counts,
		// rather than "No failures", which no check has established yet.
		detailLines = append(detailLines, "Failures are recorded when the run finishes; this run is still going.")
		if pb := boardsFromProgress(e.stateDir, r, at); pb != nil {
			detailLines = append(detailLines, fmt.Sprintf("So far (live progress): %d of %d boards done, %d read, %d failed (%d rate limited), %d skipped.",
				pb.Unrecorded, pb.Configured, pb.Read, pb.Failed, pb.RateLimited, pb.Skipped))
		}
	}
	if be := r.BackendErrors; be != nil && (len(be.Causes) > 0 || be.Unrecorded > 0) {
		calls := be.Unrecorded
		for _, c := range be.Causes {
			calls += c.Count
		}
		detailLines = append(detailLines, fmt.Sprintf("Backend errors (%d call(s), %d cause(s) recorded):", calls, len(be.Causes)))
		for _, c := range be.Causes {
			detailLines = append(detailLines, b.clean(fmt.Sprintf("%s (%d call(s)): %s", c.Backend, c.Count, c.Example)))
		}
		if be.Unrecorded > 0 {
			detailLines = append(detailLines, fmt.Sprintf("(%d more call(s) failed with causes not recorded)", be.Unrecorded))
		}
	}
	if r.ImpressionsError != "" {
		detailLines = append(detailLines, b.clean("Impressions: "+r.ImpressionsError))
	}
	if r.LogDropped > 0 {
		detailLines = append(detailLines, fmt.Sprintf("Run log: %d line(s) dropped after the %d byte cap", r.LogDropped, maxRunLogBytes))
	}
	if s := r.Shadow; s.failed() {
		if s.Local != "" {
			detailLines = append(detailLines, b.clean("Shadow: local decision model not started: "+s.Local))
		}
		if s.Note != "" {
			detailLines = append(detailLines, b.clean("Shadow: "+s.Note))
		}
		if s.Errors > 0 || s.BusySkips > 0 {
			detailLines = append(detailLines, fmt.Sprintf("Shadow: %d call(s) or slot(s) failed, %d sampled posting(s) skipped while busy", s.Errors, s.BusySkips))
		}
	}
	if ex := r.Exclusions; ex != nil && (ex.BodyUnavailable > 0 || ex.Unread > 0) {
		detailLines = append(detailLines, fmt.Sprintf("Exclusions: %d description(s) could not be read back, %d location check(s) could not run", ex.BodyUnavailable, ex.Unread))
	}
	if lg := r.Logos; lg != nil && (lg.Failed > 0 || lg.StateReset != "") {
		line := fmt.Sprintf("Logos: %d failed", lg.Failed)
		if lg.Example != "" {
			line += ": " + lg.Example
		}
		if lg.StateReset != "" {
			line += "; state reset: " + lg.StateReset
		}
		detailLines = append(detailLines, b.clean(line))
	}
	if nd := r.NearDup; nd != nil && (nd.Partial || nd.SimilarityErrors > 0 || nd.SimilarityOff != "" || nd.WorkedOnUnread != "") {
		if nd.Partial || nd.SimilarityErrors > 0 {
			line := fmt.Sprintf("Near-duplicates: partial=%t, %d similarity error(s)", nd.Partial, nd.SimilarityErrors)
			if nd.SimilarityFirstError != "" {
				line += "; first: " + nd.SimilarityFirstError
			}
			detailLines = append(detailLines, b.clean(line))
		}
		if nd.Note != "" {
			detailLines = append(detailLines, b.clean("Near-duplicates: "+nd.Note))
		}
		if nd.SimilarityOff != "" {
			detailLines = append(detailLines, b.clean("Near-duplicates: "+nd.SimilarityOff))
		}
		if nd.WorkedOnUnread != "" {
			detailLines = append(detailLines, b.clean("Near-duplicates: "+nd.WorkedOnUnread))
		}
	}
	if semanticFailed(r.Semantic) {
		detailLines = append(detailLines, b.clean("Semantic: "+semanticFailureLine(r.Semantic)))
	}
	if semanticFailed(r.SemanticPre) {
		detailLines = append(detailLines, b.clean("Semantic before advance: "+semanticFailureLine(r.SemanticPre)))
	}
	if r.DigestWarning != "" {
		detailLines = append(detailLines, b.clean("Digest warning: "+r.DigestWarning))
	}
	if r.Explain.failed() {
		detailLines = append(detailLines, b.clean("Notes: "+r.Explain.Mode+": "+r.Explain.Note))
	}
	if a := r.Advance; a != nil {
		if s := failOpenUncheckedSummary(a.FailOpen); s != "" {
			detailLines = append(detailLines, b.clean("Could not check: "+s))
		}
		if a.Notes.UnknownRelevance > 0 {
			detailLines = append(detailLines, fmt.Sprintf("Notes: %d posting(s) had no usable relevance, so no note was picked", a.Notes.UnknownRelevance))
		}
	}
	if r.Boards != nil && r.Boards.PayFailed > 0 {
		line := fmt.Sprintf("Pay: %d fetch(es) failed", r.Boards.PayFailed)
		if r.Boards.PayError != "" {
			line += ": " + r.Boards.PayError
		}
		detailLines = append(detailLines, b.clean(line))
	}
	// An attention line, not a failure: postings carried through a mass hold,
	// named every run while any is held, so an outage that goes on is not
	// "no failures" alone from its second day.
	if r.Boards != nil {
		if l := massHeldLine(r.Boards.MassHeld, r.Boards.MassHeldCount, r.Boards.MassHeldPostings); l != "" {
			b.add(b.clean(l))
		}
		// Boards with an ongoing problem that is not a failure (boardbacklog.go).
		if l := boardAttentionLine(r.Boards, runReportAt(r, at), true); l != "" {
			b.add(b.clean(l))
		}
		// Boards that have never listed anything (boardszero.go): board health's
		// streak as it stands now, so only the latest run speaks for it.
		if detail && ref.Source == "last" {
			for _, l := range e.runZeroLines(r.Boards, at) {
				b.add(b.clean(l))
			}
		}
	}
	if len(detailLines) == 0 && !has {
		b.add("No failures in this run.")
	}

	budget := maxReportBytes - reportFooterReserve - b.bytes
	cut := 0
	for i, l := range detailLines {
		if budget-(len(l)+1) < 0 {
			cut = len(detailLines) - i
			break
		}
		budget -= len(l) + 1
		b.add(l)
	}
	if cut > 0 || b.shortened > 0 {
		var parts []string
		if b.shortened > 0 {
			parts = append(parts, fmt.Sprintf("%d line(s) shortened to %d characters", b.shortened, maxReportLine))
		}
		if cut > 0 {
			parts = append(parts, fmt.Sprintf("%d line(s) cut at %d KiB", cut, maxReportBytes>>10))
		}
		b.add("[" + strings.Join(parts, "; ") + "; vani runs show --json " + ref.ID + " has the whole record]")
	}
	return runReport{Text: strings.Join(b.lines, "\n") + "\n", HasFailures: has, CutLines: cut, ShortenedLines: b.shortened}
}

// boardLine is one failed board as "ats:token (Company): error", the shape the
// app's per-board "Copy error" also copies (a contract test holds them equal).
func boardLine(it boardReport) string {
	return boardName(it) + ": " + orNone(it.Error)
}

// boardName is one board as "ats:token (Company)".
func boardName(it boardReport) string {
	name := it.ATS + ":" + it.Token
	if it.Company != "" {
		name += " (" + it.Company + ")"
	}
	return name
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func semanticShowLine(s *semanticReport) string {
	return semanticLine(s, s.countsLine())
}

func semanticFailureLine(s *semanticReport) string {
	return semanticLine(s, fmt.Sprintf("scored %d, failed %d, unavailable=%t, canceled=%t", s.Scored, s.Failed, s.Unavailable, s.Canceled))
}

// semanticLine is the note when the warm has one, else counts. Either way the
// postings it rescored from stored vectors and what the vector log did are
// added when there is something to say: a note must not hide them.
func semanticLine(s *semanticReport, counts string) string {
	line := counts
	if s.Note != "" {
		line = s.Note
		if s.Rescored > 0 {
			line += fmt.Sprintf("; rescored %d from stored vectors", s.Rescored)
		}
	} else if s.Rescored > 0 && !strings.Contains(counts, "rescored") {
		line += fmt.Sprintf(", rescored %d from stored vectors", s.Rescored)
	}
	if v := s.vectorsLine(); v != "" {
		line += "; " + v
	}
	return line
}

// maxShortLines bounds the per-board "Listed short" lines of runs show.
const maxShortLines = 10

func boardFetchSummary(b *boardsReport) string {
	if b == nil {
		return ""
	}
	var parts []string
	if b.Deferred > 0 {
		parts = append(parts, fmt.Sprintf("%d deferred", b.Deferred))
	}
	if b.Unanswered > 0 {
		parts = append(parts, fmt.Sprintf("%d unanswered (detail request failed; retried next run)", b.Unanswered))
	}
	if b.PayFailed > 0 {
		parts = append(parts, fmt.Sprintf("%d pay failed", b.PayFailed))
	}
	if b.PaySkipped > 0 {
		parts = append(parts, fmt.Sprintf("%d pay skipped", b.PaySkipped))
	}
	if b.Gone > 0 {
		parts = append(parts, fmt.Sprintf("%d gone", b.Gone))
	}
	if b.Prefiltered > 0 {
		parts = append(parts, fmt.Sprintf("%d new rows prefiltered (never stored)", b.Prefiltered))
	}
	if b.Mass > 0 {
		parts = append(parts, fmt.Sprintf("%d mass absence(s), %d posting(s) newly held", b.Mass, b.MassMarked))
	}
	if b.Held > 0 {
		parts = append(parts, fmt.Sprintf("%d absent posting(s) held alive", b.Held))
	}
	if b.ClockSetBack > 0 {
		parts = append(parts, fmt.Sprintf("%d board(s) not aged: clock set back, their own events are days ahead (attention, nothing killed)", b.ClockSetBack))
	}
	if b.ClockBehind > 0 {
		parts = append(parts, fmt.Sprintf("%d board(s) not aged: events stamped ahead of the clock", b.ClockBehind))
	}
	if b.MassDead > 0 {
		parts = append(parts, fmt.Sprintf("%d posting(s) died after a mass hold", b.MassDead))
	}
	if b.ShortDead > 0 {
		parts = append(parts, fmt.Sprintf("%d posting(s) died after a short listing held them (expected: their boards list short)", b.ShortDead))
	}
	if b.DeathsDeferred > 0 {
		parts = append(parts, fmt.Sprintf("%d death(s) wait one more read (over %s since their last event)", b.DeathsDeferred, pipeline.ClockWindow))
	}
	if b.MassHeldPostings > 0 {
		parts = append(parts, fmt.Sprintf("%d posting(s) on %d board(s) in a mass hold", b.MassHeldPostings, b.MassHeldCount))
	}
	if b.Short > 0 {
		parts = append(parts, fmt.Sprintf("%d counted but not listed", b.Short))
	}
	if b.Windowed > 0 {
		parts = append(parts, fmt.Sprintf("%d windowed search(es) (listed in part by design: postings out of the window are held, then closed as expected)", b.Windowed))
	}
	return strings.Join(parts, ", ")
}

// massLine is one board whose listing newly mass-marked postings: what it
// listed against what it held open.
func massLine(it boardReport) string {
	name := it.ATS + ":" + it.Token
	if it.Company != "" {
		name += " (" + it.Company + ")"
	}
	listed, open, absent, marked := 0, 0, 0, 0
	if it.Listed != nil {
		listed = *it.Listed
	}
	if rc := it.Reconcile; rc != nil {
		open, absent, marked = rc.Open, rc.Absent, rc.MassMarked
	}
	return fmt.Sprintf("%s: listed %d; %d of %d open postings absent; %d newly held, not killed before the mass hold",
		name, listed, absent, open, marked)
}

// clockBehindLine is one board whose full listing aged nothing: what it saw.
func clockBehindLine(it boardReport) string {
	name := it.ATS + ":" + it.Token
	if it.Company != "" {
		name += " (" + it.Company + ")"
	}
	absent := 0
	ahead := ""
	if rc := it.Reconcile; rc != nil {
		absent = rc.Absent
		if !rc.ClockAhead.IsZero() {
			ahead = ", up to " + rc.ClockAhead.UTC().Format(time.RFC3339)
		}
	}
	return fmt.Sprintf("%s: %d open posting(s) absent were not aged: the ledger holds events stamped ahead of the run's clock%s", name, absent, ahead)
}

// massDeadLine is one board whose mass-held postings died this run.
func massDeadLine(it boardReport) string {
	name := it.ATS + ":" + it.Token
	if it.Company != "" {
		name += " (" + it.Company + ")"
	}
	listed, dead := 0, 0
	if it.Listed != nil {
		listed = *it.Listed
	}
	unreadable := 0
	if it.Reconcile != nil {
		dead = it.Reconcile.MassDead
		unreadable = it.Reconcile.UnreadableDead
	}
	if unreadable > 0 {
		return fmt.Sprintf("%s: listed %d; %d posting(s) died at the end of a hold that began when the board's rows were unreadable (%d of them): they may still be open, check the board", name, listed, dead, unreadable)
	}
	return fmt.Sprintf("%s: listed %d; %d posting(s) held after a mass absence died at the end of the hold", name, listed, dead)
}

// shortListingLines names each read board that listed fewer jobs than it
// counts (boardReport.Short), at most maxShortLines of them. Not a failure:
// the listing is kept by design, but the postings it did not list go unseen,
// and its absent postings are held as a mass absence while it is short. Boards past the bound, and the short rows of
// boards the record could not keep, are counted on their own lines.
func shortListingLines(b *boardsReport) []string {
	if b == nil || b.Short <= 0 {
		return nil
	}
	// Largest first: a one-row gap is routine, and many of them must not push
	// a large one past the bound. Ties keep watchlist order.
	var short []boardReport
	for _, it := range b.Items {
		if it.Short > 0 {
			short = append(short, it)
		}
	}
	slices.SortStableFunc(short, func(x, y boardReport) int { return cmp.Compare(y.Short, x.Short) })
	var lines []string
	named, more, moreRows := 0, 0, 0
	for _, it := range short {
		named += it.Short
		if len(lines) == maxShortLines {
			more++
			moreRows += it.Short
			continue
		}
		lines = append(lines, fmt.Sprintf("Listed short: %s: %d counted job(s) not listed; postings it left out are held as a mass absence, not aged by the ordinary rule", boardName(it), it.Short))
	}
	if more > 0 {
		lines = append(lines, fmt.Sprintf("Listed short: %d more board(s), %d counted job(s) not listed", more, moreRows))
	}
	if rest := b.Short - named; rest > 0 {
		lines = append(lines, fmt.Sprintf("Listed short: %d counted job(s) not listed on boards the record does not keep", rest))
	}
	return lines
}

func failOpenSummary(c pipeline.FailOpenCounts) string {
	return joinCounts([]countPart{
		{c.EmptyDescription, "empty description"},
		{c.TitleUnread, "title unread"},
		{c.LocationUnreadable, "location unreadable"},
		{c.PrescoreFailed, "prescore failed"},
		{c.CoverageUnknown, "coverage unknown"},
		{c.SemanticUnavailable, "semantic unavailable"},
		{c.SemanticCacheUnreadable, "semantic cache unreadable"},
		{c.SemanticGenericTarget, "semantic generic target"},
		{c.SemanticThin, "semantic thin"},
		{c.SemanticUncached, "semantic uncached"},
		{c.Other, "other"},
	})
}

func failOpenUncheckedSummary(c pipeline.FailOpenCounts) string {
	return joinCounts([]countPart{
		{c.EmptyDescription, "empty description"},
		{c.TitleUnread, "title unread"},
		{c.LocationUnreadable, "location unreadable"},
		{c.PrescoreFailed, "prescore failed"},
		{c.SemanticUnavailable, "semantic unavailable"},
		{c.SemanticCacheUnreadable, "semantic cache unreadable"},
		{c.SemanticGenericTarget, "semantic generic target"},
		{c.SemanticThin, "semantic thin"},
		{c.SemanticUncached, "semantic uncached"},
		{c.Other, "other"},
	})
}

func notesGateSummary(n pipeline.NotesCounts) string {
	return joinCounts([]countPart{
		{n.Below, "below the floor"},
		{n.UnknownRelevance, "relevance unknown"},
		{n.BudgetSpent, "notes budget spent"},
		{n.Paused, "notes paused"},
	})
}

type countPart struct {
	n     int
	label string
}

func joinCounts(parts []countPart) string {
	var out []string
	for _, p := range parts {
		if p.n > 0 {
			out = append(out, fmt.Sprintf("%d %s", p.n, p.label))
		}
	}
	return strings.Join(out, ", ")
}

// optionsSummary words a manual run's overrides, as the app does ("3 boards;
// advance cap 50; no digest").
func optionsSummary(o runOptions) string {
	var parts []string
	switch n := len(o.Boards); {
	case n == 1:
		parts = append(parts, "1 board")
	case n > 1:
		parts = append(parts, fmt.Sprintf("%d boards", n))
	}
	if o.ListOnly {
		parts = append(parts, "list only")
	} else if o.Advance > 0 {
		parts = append(parts, fmt.Sprintf("advance cap %d", o.Advance))
	}
	if o.Workers > 0 {
		if o.Workers == 1 {
			parts = append(parts, "1 worker")
		} else {
			parts = append(parts, fmt.Sprintf("%d workers", o.Workers))
		}
	}
	if o.USFirst {
		parts = append(parts, "US first")
	}
	if s := scopeWords(o); s != "" {
		parts = append(parts, "advancing only "+s)
	}
	if o.NoDigest {
		parts = append(parts, "no digest")
	}
	return strings.Join(parts, "; ")
}
