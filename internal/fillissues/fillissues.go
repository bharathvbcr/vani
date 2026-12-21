// Package fillissues reads the fill report log the Mac app keeps (fill-reports.jsonl, one report per line, written
// from the extension's fill report: extension/src/fillreportwire.ts) and groups it into what a later version should
// fix: per portal and host, the fields Fill left, how often, on which builds, how long a Fill took, and which rows
// stopped appearing after a newer build.
//
// Every string a report carries is page text copied from a job site and is untrusted: this package only counts and
// groups it, and whoever prints it frames it as data.
package fillissues

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	// MaxFileBytes bounds one log file: a larger one is refused, never read in part.
	MaxFileBytes = 4 << 20
	// MaxLineBytes bounds one line: a longer one is counted as skipped.
	MaxLineBytes = 128 << 10
	// maxScanSamples caps the scan problems listed per host; the count is always whole.
	maxScanSamples = 10
	// maxFiles is how many generations Read accepts (the current file and the rotated one).
	maxFiles = 2
)

// ErrNoFiles is returned when none of the log files exists: the app has not recorded a report (or is an older
// version), which is not the same as a log that holds no issues.
var ErrNoFiles = errors.New("no fill report file exists")

// Row is one field a fill left (fillreportwire.ts FillReportRow, less what the reader does not group on).
type Row struct {
	Reason       string `json:"reason"`
	Kind         string `json:"kind"`
	Widget       string `json:"widget"`
	Cls          string `json:"cls"`
	Label        string `json:"label"`
	Name         string `json:"name"`
	AutomationID string `json:"automationId"`
	Autocomplete string `json:"autocomplete"`
	// Via, Band, Detail and MS are not part of what makes two rows the same issue; they are counted per issue.
	Via        string `json:"via,omitempty"`
	Band       string `json:"band,omitempty"`
	Detail     string `json:"detail,omitempty"`
	MS         *int   `json:"ms,omitempty"`
	Required   bool   `json:"required,omitempty"`
	Options    int    `json:"options,omitempty"`
	Round      *int   `json:"round,omitempty"`
	Section    string `json:"section,omitempty"`
	EntryIndex *int   `json:"entryIndex,omitempty"`
	FieldIndex *int   `json:"fieldIndex,omitempty"`
}

// sanitizeRow defensively blanks identifying text and attributes on any non-standard row so
// historical or malformed logs cannot surface self-ID or secret field metadata.
func sanitizeRow(r *Row) {
	if r.Cls != "standard" {
		r.Label = ""
		r.Name = ""
		r.AutomationID = ""
		r.Autocomplete = ""
		r.Section = ""
	}
}

// Meaning is whether the embedding that reads wordings by meaning ran.
type Meaning struct {
	State string `json:"state"`
}

// Calls is how many calls to each helper a fill made.
type Calls struct {
	Contacts int `json:"contacts"`
	Choose   int `json:"choose"`
	Similar  int `json:"similar"`
}

// Slow is one of the slowest fields of a fill.
type Slow struct {
	Widget string `json:"widget"`
	Kind   string `json:"kind"`
	MS     int    `json:"ms"`
}

// Scan is what the page scan found.
type Scan struct {
	Fields int `json:"fields"`
}

// MS is a fill's timing in milliseconds. Bank is the page's whole wait for the saved answers; BankNative is, of that, the
// time inside the Mac app's native calls and BankChunks how many replies came back. Both are absent from a report whose
// read was not timed (an older build, the browser's own store), so they are pointers: absent is not zero.
type MS struct {
	Total      int  `json:"total"`
	FirstWrite int  `json:"firstWrite"`
	Bank       int  `json:"bank"`
	Meaning    int  `json:"meaning"`
	Contacts   int  `json:"contacts"`
	BankNative *int `json:"bankNative"`
	BankChunks *int `json:"bankChunks"`
	// Similar is the meaning check's calls, as the extension's background timed them (fillreportwire.ts SimilarCall).
	// Each entry is read on its own (similarCall), so one damaged entry costs that entry, not the report.
	Similar []jsontext.Value `json:"similar"`
}

// SimilarCall is one ms.similar entry: Via says what answered it (oneshot, resident, fallback, cache, untimed, pending),
// Wall is the extension background's whole wait, Native the time the Mac app spent in vani (only for a timed via) and
// Warm whether the resident process had its model loaded.
type SimilarCall struct {
	Via    string `json:"via"`
	Wall   int    `json:"wall"`
	Native *int   `json:"native"`
	Warm   *bool  `json:"warm"`
}

// maxSimilarMs is the longest time an entry may carry (fillreportwire.ts MAX_MS).
const maxSimilarMs = 600_000

// similarCall reads one entry exactly as fillreportwire.ts similarCall keeps it: an object of only via, wall, native
// and warm; via a string of 1 to 24 lowercase letters and underscores; wall an integer from 0 to maxSimilarMs; and,
// for a known via, a native time of the same bounds exactly where the via is timed and warm (a boolean) exactly for
// the resident process. A via of that shape the reader does not know is untimed with its wall, as the extension keeps
// it. An entry the extension would refuse is an untimed call of unknown wall time here: it is counted, never timed.
func similarCall(raw jsontext.Value) SimilarCall {
	refused := SimilarCall{Via: "untimed"}
	var fields map[string]jsontext.Value
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return refused
	}
	for k := range fields {
		if k != "via" && k != "wall" && k != "native" && k != "warm" {
			return refused
		}
	}
	var via string
	if v, ok := fields["via"]; !ok || v.Kind() != '"' || json.Unmarshal(v, &via) != nil || !similarViaShape(via) {
		return refused
	}
	wall, ok := similarMs(fields, "wall")
	if !ok {
		return refused
	}
	_, hasNative := fields["native"]
	warmRaw, hasWarm := fields["warm"]
	switch via {
	case "cache", "untimed", "pending":
		if hasNative || hasWarm {
			return refused
		}
		return SimilarCall{Via: via, Wall: wall}
	case "oneshot", "resident", "fallback":
	default:
		return SimilarCall{Via: "untimed", Wall: wall}
	}
	native, ok := similarMs(fields, "native")
	if !ok {
		return refused
	}
	c := SimilarCall{Via: via, Wall: wall, Native: &native}
	if via != "resident" {
		if hasWarm {
			return refused
		}
		return c
	}
	var warm bool
	if !hasWarm || (warmRaw.Kind() != 't' && warmRaw.Kind() != 'f') || json.Unmarshal(warmRaw, &warm) != nil {
		return refused
	}
	c.Warm = &warm
	return c
}

// similarViaShape is fillreportwire.ts VIA_SHAPE: 1 to 24 of a-z and underscore.
func similarViaShape(s string) bool {
	if len(s) == 0 || len(s) > 24 {
		return false
	}
	for i := range len(s) {
		if b := s[i]; (b < 'a' || b > 'z') && b != '_' {
			return false
		}
	}
	return true
}

// similarMs is fillreportwire.ts strictInt(x, MAX_MS) on fields[key]: a JSON number that is a whole number from 0 to
// maxSimilarMs (1.0 is one, as in JavaScript); absent, null or anything else is not.
func similarMs(fields map[string]jsontext.Value, key string) (int, bool) {
	v, ok := fields[key]
	if !ok || v.Kind() != '0' {
		return 0, false
	}
	var f float64
	if json.Unmarshal(v, &f) != nil || f != math.Trunc(f) || f < 0 || f > maxSimilarMs {
		return 0, false
	}
	return int(f), true
}

// ErrInfo is the error a report carries, page-influenced text.
type ErrInfo struct {
	Name    string   `json:"name"`
	Message string   `json:"message"`
	At      []string `json:"at"`
}

// Submit is the optional programmatic submit outcome block (fillreportwire.ts SubmitReport).
type Submit struct {
	Outcome         string `json:"outcome"`
	Gate            string `json:"gate,omitempty"`
	Controls        *int   `json:"controls,omitempty"`
	ConfirmVia      string `json:"confirmVia,omitempty"`
	ConfirmMs       *int   `json:"confirmMs,omitempty"`
	PostClickMissed *int   `json:"postClickMissed,omitempty"`
}

// RoundDetail is one v2 fill round's scan and mutation summary (fillreportwire.ts RoundDetail).
type RoundDetail struct {
	Scanned  int    `json:"scanned"`
	Untried  int    `json:"untried"`
	Filled   int    `json:"filled"`
	Mutated  bool   `json:"mutated"`
	Stop     string `json:"stop,omitempty"`
	FillMs   int    `json:"fillMs"`
	SettleMs int    `json:"settleMs"`
}

// FrameTopology is the v2 frame and shadow root summary (fillreportwire.ts FrameTopology).
type FrameTopology struct {
	Frames      int `json:"frames"`
	CrossOrigin int `json:"crossOrigin"`
	ShadowRoots int `json:"shadowRoots"`
}

// Report is the report as stored (fillreportwire.ts FillReport).
type Report struct {
	V             int            `json:"v"`
	Trigger       string         `json:"trigger"`
	Exit          string         `json:"exit"`
	Portal        string         `json:"portal"`
	Scan          Scan           `json:"scan"`
	Filled        int            `json:"filled"`
	RowsDropped   int            `json:"rowsDropped"`
	Rows          []Row          `json:"rows"`
	MS            *MS            `json:"ms"`
	Meaning       *Meaning       `json:"meaning"`
	Calls         *Calls         `json:"calls"`
	Slow          []Slow         `json:"slow"`
	Error         *ErrInfo       `json:"error"`
	Submit        *Submit        `json:"submit,omitempty"`
	AttemptID     string         `json:"attemptId,omitempty"`
	RoundsDetail  []RoundDetail  `json:"roundsDetail,omitempty"`
	FrameTopology *FrameTopology `json:"frameTopology,omitempty"`
}

// Line is one line of the log: the report and what the background stamped on it.
type Line struct {
	At      string `json:"at"`
	Build   string `json:"build"`
	Dropped int    `json:"dropped"`
	Host    string `json:"host"`
	Report  Report `json:"report"`
	Source  string `json:"source"`
	TopHost string `json:"topHost"`
	Version string `json:"version"`

	when time.Time
}

// Log is what Read found: the parsed lines oldest generation first, and how many lines it could not use.
type Log struct {
	Lines []Line
	// Total is every non-blank line read; Skipped is the ones that were malformed or over MaxLineBytes.
	Total   int
	Skipped int
}

// Read reads the log files, which are given newest first (config.FillReportsPaths): the older generation is read
// first. A path that does not exist is passed over; when none exists the error is ErrNoFiles. A file over
// MaxFileBytes, one that is not a regular file, or one that cannot be read is an error, never a partial read.
func Read(paths []string) (*Log, error) {
	if len(paths) > maxFiles {
		return nil, fmt.Errorf("fillissues: %d paths, at most %d", len(paths), maxFiles)
	}
	out := &Log{}
	found := false
	for _, p := range slices.Backward(paths) {
		data, ok, err := readFile(p)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		found = true
		out.parse(data)
	}
	if !found {
		return nil, ErrNoFiles
	}
	return out, nil
}

func readFile(path string) ([]byte, bool, error) {
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("fillissues: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, false, fmt.Errorf("fillissues: %s is not a regular file", path)
	}
	if st.Size() > MaxFileBytes {
		return nil, false, fmt.Errorf("fillissues: %s is %d bytes, over the %d byte limit: not read", path, st.Size(), MaxFileBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, fmt.Errorf("fillissues: %w", err)
	}
	defer f.Close()
	// The file can grow between the stat and the read: read one byte past the limit to know.
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("fillissues: read %s: %w", path, err)
	}
	if len(data) > MaxFileBytes {
		return nil, false, fmt.Errorf("fillissues: %s is over the %d byte limit: not read", path, MaxFileBytes)
	}
	return data, true, nil
}

// parse reads the lines of one file. The decoder is encoding/json/v2's: member names match case-sensitively, a line with
// a duplicate member name is an error (so it is counted as skipped), and members it does not know are ignored, so a
// newer app's extra fields do not stop an older reader.
func (l *Log) parse(data []byte) {
	for _, raw := range bytes.Split(data, []byte{'\n'}) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			continue
		}
		l.Total++
		if len(raw) > MaxLineBytes {
			l.Skipped++
			continue
		}
		var ln Line
		if err := json.Unmarshal(raw, &ln); err != nil || ln.Host == "" || (ln.Report.V != 1 && ln.Report.V != 2) || ln.Report.Trigger == "" {
			l.Skipped++
			continue
		}
		when, err := time.Parse(time.RFC3339Nano, ln.At)
		if err != nil {
			l.Skipped++
			continue
		}
		ln.when = when
		for i := range ln.Report.Rows {
			sanitizeRow(&ln.Report.Rows[i])
		}
		l.Lines = append(l.Lines, ln)
	}
}

// Options narrow and bound an aggregation.
type Options struct {
	// Host keeps reports whose host or top-level host is this; Portal keeps reports of this portal. Empty keeps all.
	Host   string
	Portal string
	// Limit caps the issues and the errors listed per host; the totals stay whole. 0 lists none.
	Limit int
	// All also lists the issues a later capture has answered (AnsweredSince); by default they are counted, not listed.
	All bool
	// Inventory includes the redacted v2 field inventory (including filled and has_value rows) per host.
	Inventory bool
}

// InventoryEntry is one redacted field entry observed across reports on a host (shown with Options.Inventory).
type InventoryEntry struct {
	Trigger      string `json:"trigger"`
	Reason       string `json:"reason"`
	Kind         string `json:"kind"`
	Widget       string `json:"widget"`
	Cls          string `json:"cls"`
	Label        string `json:"label"`
	Name         string `json:"name"`
	AutomationID string `json:"automation_id"`
	Section      string `json:"section,omitempty"`
	EntryIndex   *int   `json:"entry_index,omitempty"`
	Count        int    `json:"count"`
	LastAt       string `json:"last_at"`

	last time.Time
}

// AttemptEvent is one report belonging to a correlated fill attempt (InspectAttempt).
type AttemptEvent struct {
	At            string         `json:"at"`
	Host          string         `json:"host"`
	TopHost       string         `json:"top_host"`
	Portal        string         `json:"portal"`
	Version       string         `json:"version"`
	Build         string         `json:"build"`
	Source        string         `json:"source,omitempty"`
	V             int            `json:"v"`
	Trigger       string         `json:"trigger"`
	Exit          string         `json:"exit"`
	Scan          Scan           `json:"scan"`
	Filled        int            `json:"filled"`
	RowsDropped   int            `json:"rows_dropped"`
	RoundsDetail  []RoundDetail  `json:"rounds_detail,omitempty"`
	FrameTopology *FrameTopology `json:"frame_topology,omitempty"`
	Submit        *Submit        `json:"submit,omitempty"`
	Error         *ErrInfo       `json:"error,omitempty"`
	Rows          []Row          `json:"rows"`

	when time.Time
}

// AttemptResult groups all events carrying a specific attemptId in chronological order.
type AttemptResult struct {
	AttemptID string         `json:"attempt_id"`
	Lines     int            `json:"lines"`
	Skipped   int            `json:"skipped"`
	Reports   int            `json:"reports"`
	Matched   int            `json:"matched"`
	Events    []AttemptEvent `json:"events"`
}

// Issue is one kind of field a fill left on one host, counted once per report that has it.
type Issue struct {
	Trigger       string `json:"trigger"`
	Reason        string `json:"reason"`
	Kind          string `json:"kind"`
	Widget        string `json:"widget"`
	Cls           string `json:"cls"`
	Label         string `json:"label"`
	Name          string `json:"name"`
	AutomationID  string `json:"automation_id"`
	Count         int    `json:"count"`
	FirstAt       string `json:"first_at"`
	LastAt        string `json:"last_at"`
	FirstVersion  string `json:"first_version"`
	LastVersion   string `json:"last_version"`
	FirstBuild    string `json:"first_build"`
	LastBuild     string `json:"last_build"`
	PossiblyFixed bool   `json:"possibly_fixed"`
	// AnsweredSince is the time of the first capture after this issue's last report that saved the person's own answer to
	// the same field on the same host (a "learned" row with this issue's kind, label and name); empty when none did.
	// Only a no_match, not_run or manual issue can be answered.
	AnsweredSince string `json:"answered_since,omitempty"`
	// Details and Vias count the detail and the via/band the rows of this issue carried, most common first
	// (a via reads "fuzzy/mid"); MedianMs is the median of the rows' own fill time, when any had one.
	Details  []Tally `json:"details"`
	Vias     []Tally `json:"vias"`
	MedianMs *int    `json:"median_ms,omitempty"`

	last    time.Time
	first   time.Time
	details map[string]int
	vias    map[string]int
	ms      []int
}

// Tally is a value and how many rows carried it.
type Tally struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

// CallStats is the median calls per fill report that carries them.
type CallStats struct {
	N              int `json:"n"`
	ContactsMedian int `json:"contacts_median"`
	ChooseMedian   int `json:"choose_median"`
	SimilarMedian  int `json:"similar_median"`
}

// SlowGroup is the slow-field entries of the fill reports of one widget and kind.
type SlowGroup struct {
	Widget   string `json:"widget"`
	Kind     string `json:"kind"`
	N        int    `json:"n"`
	MedianMs int    `json:"median_ms"`
	MaxMs    int    `json:"max_ms"`
}

// maxSlowGroups is how many slowest widget and kind groups a host lists.
const maxSlowGroups = 5

// ErrorGroup is one error that reports on a host carried, by name, message and first stack frame.
type ErrorGroup struct {
	Name    string `json:"name"`
	Message string `json:"message"`
	At      string `json:"at"`
	Count   int    `json:"count"`
	LastAt  string `json:"last_at"`

	last time.Time
}

// Timing summarises the fill reports of a host that carry timing. The medians of the parts are only over the
// reports that have them.
type Timing struct {
	N                  int `json:"n"`
	MedianMs           int `json:"median_ms"`
	P90Ms              int `json:"p90_ms"`
	MaxMs              int `json:"max_ms"`
	MeaningMedianMs    int `json:"meaning_median_ms"`
	ContactsMedianMs   int `json:"contacts_median_ms"`
	FirstWriteMedianMs int `json:"first_write_median_ms"`
	// BankMedianMs and BankMaxMs are the page's wait for the saved answers over the same reports; BankSlow of them took
	// SlowBankMs or more.
	BankMedianMs int `json:"bank_median_ms"`
	BankMaxMs    int `json:"bank_max_ms"`
	BankSlow     int `json:"bank_slow"`
	// BankNative covers only the reports whose bank read was timed in the Mac app, and is absent when none was.
	BankNative *BankNative `json:"bank_native,omitempty"`
	// Similar covers only the reports whose meaning-check calls the extension timed, and is absent when none was.
	Similar *SimilarNative `json:"similar_native,omitempty"`
}

// SimilarNative splits the meaning check's calls of the reports that timed them. Made is how many calls those fills made
// (calls.similar) and Entries how many they reported, so a list the extension capped, or lost to a restarted worker,
// shows as fewer. Of the entries, N were timed in the Mac app: NativeMedianMs and NativeMaxMs are the time inside vani and
// OverheadMedianMs the rest of the background's wait (native messaging, the Safari appex and agent hop, the process
// start). Resident of N were answered by the resident process (ResidentWarm with its model already loaded), Oneshot by a
// process of their own, Fallback by a one-shot after the resident one failed. Cached, Untimed and Pending are the entries
// with no native time: answered by the extension's cache, a reply with no timing, and still unanswered at the report.
type SimilarNative struct {
	Reports          int `json:"reports"`
	Made             int `json:"made"`
	Entries          int `json:"entries"`
	N                int `json:"n"`
	NativeMedianMs   int `json:"native_median_ms"`
	NativeMaxMs      int `json:"native_max_ms"`
	OverheadMedianMs int `json:"overhead_median_ms"`
	Resident         int `json:"resident"`
	ResidentWarm     int `json:"resident_warm"`
	Oneshot          int `json:"oneshot"`
	Fallback         int `json:"fallback"`
	Cached           int `json:"cached"`
	Untimed          int `json:"untimed"`
	Pending          int `json:"pending"`
}

// SlowBankMs is the bank wait from which a read counts as slow in Timing.BankSlow.
const SlowBankMs = 500

// BankNative splits the bank wait of the reports that timed it: NativeMedianMs inside the Mac app's native calls,
// OverheadMedianMs the rest (queue wait and messaging between the page, the extension and the Mac app), and the
// median number of replies (chunks) the transfer took.
type BankNative struct {
	N                int `json:"n"`
	NativeMedianMs   int `json:"native_median_ms"`
	NativeMaxMs      int `json:"native_max_ms"`
	OverheadMedianMs int `json:"overhead_median_ms"`
	ChunksMedian     int `json:"chunks_median"`
}

// ScanProblem is a fill report whose scan found no fields at all.
type ScanProblem struct {
	At      string `json:"at"`
	Version string `json:"version"`
	Build   string `json:"build"`
	Exit    string `json:"exit"`
}

// SubmitStats summarises programmatic submit reports for a host.
type SubmitStats struct {
	Reports         int            `json:"reports"`
	Outcomes        map[string]int `json:"outcomes"`
	Gates           map[string]int `json:"gates,omitempty"`
	ConfirmVias     map[string]int `json:"confirm_vias,omitempty"`
	ConfirmMedianMs *int           `json:"confirm_median_ms,omitempty"`
	ConfirmMaxMs    *int           `json:"confirm_max_ms,omitempty"`
	// ConfirmTimed is how many submit reports carried a confirmMs (the n behind the median and max).
	ConfirmTimed    int `json:"confirm_timed,omitempty"`
	PostClickMissed int `json:"post_click_missed,omitempty"`
}

// Host is one portal's host.
type Host struct {
	Host        string         `json:"host"`
	Reports     int            `json:"reports"`
	Exits       map[string]int `json:"exits"`
	Triggers    map[string]int `json:"triggers"`
	LastAt      string         `json:"last_at"`
	LastVersion string         `json:"last_version"`
	LastBuild   string         `json:"last_build"`
	Timing      *Timing        `json:"timing,omitempty"`
	Calls       *CallStats     `json:"calls,omitempty"`
	Submit      *SubmitStats   `json:"submit,omitempty"`
	// MeaningStates counts the meaning state of the fill reports that have one.
	MeaningStates map[string]int `json:"meaning_states,omitempty"`
	// Slowest is the top maxSlowGroups of the fill reports' slow fields by median, then max.
	Slowest      []SlowGroup `json:"slowest,omitempty"`
	RowsDropped  int         `json:"rows_dropped"`
	Dropped      int         `json:"dropped"`
	ScanProblems int         `json:"scan_problems"`
	// ScanSamples lists at most ten of the ScanProblems.
	ScanSamples  []ScanProblem `json:"scan_samples,omitempty"`
	Issues       []Issue       `json:"issues"`
	IssuesTotal  int           `json:"issues_total"`
	IssuesHidden int           `json:"issues_hidden"`
	// IssuesAnswered counts the issues a later capture answered that were left out of Issues (and of IssuesTotal); 0 with Options.All.
	IssuesAnswered int              `json:"issues_answered"`
	Errors         []ErrorGroup     `json:"errors"`
	ErrorsTotal    int              `json:"errors_total"`
	ErrorsHidden   int              `json:"errors_hidden"`
	Inventory      []InventoryEntry `json:"inventory,omitempty"`
	InventoryTotal int              `json:"inventory_total,omitempty"`

	lastWhen time.Time
}

// Portal groups hosts by the portal the extension recognised, or "other".
type Portal struct {
	Portal  string `json:"portal"`
	Reports int    `json:"reports"`
	Hosts   []Host `json:"hosts"`
}

// Result is the aggregation. FirstAt, LastAt, Lines and Skipped describe the whole log whatever the filter;
// Matched is how many reports the filter kept.
type Result struct {
	FirstAt string   `json:"first_at"`
	LastAt  string   `json:"last_at"`
	Lines   int      `json:"lines"`
	Skipped int      `json:"skipped"`
	Reports int      `json:"reports"`
	Matched int      `json:"matched"`
	Portals []Portal `json:"portals"`
}

type issueKey struct{ trigger, reason, kind, widget, cls, label, name, automationID string }

type invKey struct {
	trigger, reason, kind, widget, cls, label, name, automationID, section string
	hasEntry                                                               bool
	entryIndex                                                             int
}

type errKey struct{ name, message, at string }

type repInfo struct {
	trigger, build, version string
	keys                    map[issueKey]struct{}
	examined                bool // examinedForm: its missing rows can mean a row is gone
}

// examinedForm says whether a report's silence about a row can mean the row is gone. A report without a Submit block, or
// one with rows, did look. A submit report with no rows did only when it passed the audit and clicked (confirmed or
// unconfirmed) in a page whose form it scanned. A refusal or abort apart from the audit (Submit off, a submit already
// pending, no control) leaves no rows by design, and a background report reads no form (scan.fields 0).
func examinedForm(r *Report) bool {
	if r.Submit == nil || len(r.Rows) > 0 {
		return true
	}
	switch r.Submit.Outcome {
	case "confirmed", "unconfirmed":
		return r.Scan.Fields > 0
	}
	return false
}

// fieldKey is what ties a learned row to the issue it answers: the field's kind, label and name (as issueKey builds them).
type fieldKey struct{ kind, label, name string }

// answer is one capture that saved the person's own answer to a field: when, and the log's own text for that time.
type answer struct {
	when time.Time
	at   string
}

// answerable are the reasons whose field a later saved answer settles: Fill found no answer, did not run, or could not drive it.
var answerable = map[string]bool{"no_match": true, "not_run": true, "manual": true}

type hostAcc struct {
	learned map[fieldKey][]answer
	bank    []int
	native  []int
	chunks  []int
	over    []int
	host    Host
	issues  map[issueKey]*Issue
	inv     map[invKey]*InventoryEntry
	errs    map[errKey]*ErrorGroup
	reps    []repInfo
	total   []int
	meaning []int
	contact []int
	first   []int
	calls   [3][]int
	states  map[string]int
	slow    map[[2]string][]int
	// sim counts the meaning check's timed calls; simNative and simOver are the native times and the waits around them.
	sim              SimilarNative
	simNative        []int
	simOver          []int
	submitReports    int
	submitOutcomes   map[string]int
	submitGates      map[string]int
	submitConfirmVia map[string]int
	submitConfirmMs  []int
	submitPostMissed int
}

// workdaySharedHostRE mirrors extension/src/applied.ts WORKDAY_SHARED_HOST.
var workdaySharedHostRE = regexp.MustCompile(`^wd[0-9]{1,3}\.myworkdaysite\.com$`)

// atsPortalDomains mirrors ATS_DOMAINS in extension/src/jobsites.ts.
// Parity with TypeScript is verified against extension/test/vectors/portal-hosts.json.
var atsPortalDomains = []struct {
	portal  string
	domains []string
}{
	{"workday", []string{"myworkdayjobs.com", "workday.com", "myworkday.com"}},
	{"greenhouse", []string{"greenhouse.io"}},
	{"lever", []string{"lever.co"}},
	{"ashby", []string{"ashbyhq.com"}},
	{"smartrecruiters", []string{"smartrecruiters.com"}},
	{"taleo", []string{"taleo.net", "oraclecloud.com"}},
	{"icims", []string{"icims.com"}},
	{"bamboohr", []string{"bamboohr.com"}},
	{"rippling", []string{"rippling-ats.com", "rippling.com"}},
	{"successfactors", []string{"successfactors.com", "successfactors.eu", "sapsf.com", "sapsf.eu"}},
}

func normHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func matchesDomain(host, domain string) bool {
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// classifyHost mirrors classifyHost in extension/src/jobsites.ts for the 10 ATS portals
// and 4 job boards (backed by internal/posting's synced aggregator table). Returns ""
// when host does not match any known portal.
func classifyHost(host string) string {
	h := normHost(host)
	if h == "" {
		return ""
	}
	if workdaySharedHostRE.MatchString(h) {
		return "workday"
	}
	for _, entry := range atsPortalDomains {
		for _, d := range entry.domains {
			if matchesDomain(h, d) {
				return entry.portal
			}
		}
	}
	switch posting.AggregatorSourceOfHost(h).Name {
	case "LinkedIn":
		return "linkedin"
	case "Glassdoor":
		return "glassdoor"
	case "Naukri":
		return "naukri"
	case "Indeed":
		// jobsites.ts matches Indeed against the once-normalized host, while
		// LinkedIn, Glassdoor and Naukri go through jobSiteOf, which trims
		// a second trailing dot; posting's lookup trims that second dot for
		// all four, so a host still ending in "." here is not Indeed in TS.
		if strings.HasSuffix(h, ".") {
			return ""
		}
		return "indeed"
	default:
		return ""
	}
}

// effectivePortal returns the portal used for filtering and grouping ln without mutating
// ln or the log on disk. Stored non-"other" portals (including content-script values like
// "generic_ats" and "general") are preserved verbatim; historical "other" rows fall back
// to classifying ln.Host first and ln.TopHost second.
func effectivePortal(ln *Line) string {
	if ln.Report.Portal != "other" {
		return ln.Report.Portal
	}
	if p := classifyHost(ln.Host); p != "" {
		return p
	}
	if p := classifyHost(ln.TopHost); p != "" {
		return p
	}
	return "other"
}

// Aggregate groups the log. Issues sort by count, then most recent, and a row is marked PossiblyFixed when its host
// has a later release (build, or version when a build is missing) with the same trigger whose report lacks it and
// looked at the form (examinedForm).
func Aggregate(l *Log, opt Options) Result {
	res := Result{Lines: l.Total, Skipped: l.Skipped, Reports: len(l.Lines), Portals: []Portal{}}
	accs := map[[2]string]*hostAcc{}
	var first, last time.Time
	for i := range l.Lines {
		ln := &l.Lines[i]
		if first.IsZero() || ln.when.Before(first) {
			first, res.FirstAt = ln.when, ln.At
		}
		if last.IsZero() || !ln.when.Before(last) {
			last, res.LastAt = ln.when, ln.At
		}
		portal := effectivePortal(ln)
		if opt.Portal != "" && portal != opt.Portal {
			continue
		}
		if opt.Host != "" && ln.Host != opt.Host && ln.TopHost != opt.Host {
			continue
		}
		res.Matched++
		k := [2]string{portal, ln.Host}
		a := accs[k]
		if a == nil {
			a = &hostAcc{host: Host{Host: ln.Host, Exits: map[string]int{}, Triggers: map[string]int{}}, issues: map[issueKey]*Issue{}, inv: map[invKey]*InventoryEntry{}, errs: map[errKey]*ErrorGroup{}}
			accs[k] = a
		}
		a.add(ln, opt.Inventory)
	}
	byPortal := map[string]*Portal{}
	for k, a := range accs {
		p := byPortal[k[0]]
		if p == nil {
			p = &Portal{Portal: k[0], Hosts: []Host{}}
			byPortal[k[0]] = p
		}
		h := a.finish(opt.Limit, opt.All, opt.Inventory)
		p.Reports += h.Reports
		p.Hosts = append(p.Hosts, h)
	}
	for _, p := range byPortal {
		slices.SortFunc(p.Hosts, func(x, y Host) int {
			if c := y.Reports - x.Reports; c != 0 {
				return c
			}
			return strings.Compare(x.Host, y.Host)
		})
		res.Portals = append(res.Portals, *p)
	}
	slices.SortFunc(res.Portals, func(x, y Portal) int {
		if c := y.Reports - x.Reports; c != 0 {
			return c
		}
		return strings.Compare(x.Portal, y.Portal)
	})
	return res
}

// InspectAttempt returns all log events matching attemptID (and optional host/portal filters) in chronological order.
func InspectAttempt(l *Log, attemptID string, opt Options) AttemptResult {
	res := AttemptResult{AttemptID: attemptID, Lines: l.Total, Skipped: l.Skipped, Reports: len(l.Lines), Events: []AttemptEvent{}}
	if attemptID == "" {
		return res
	}
	for i := range l.Lines {
		ln := &l.Lines[i]
		if ln.Report.AttemptID != attemptID {
			continue
		}
		portal := effectivePortal(ln)
		if opt.Portal != "" && portal != opt.Portal {
			continue
		}
		if opt.Host != "" && ln.Host != opt.Host && ln.TopHost != opt.Host {
			continue
		}
		rows := make([]Row, len(ln.Report.Rows))
		for j, row := range ln.Report.Rows {
			sanitizeRow(&row)
			rows[j] = row
		}
		res.Matched++
		res.Events = append(res.Events, AttemptEvent{
			At:            ln.At,
			Host:          ln.Host,
			TopHost:       ln.TopHost,
			Portal:        portal,
			Version:       ln.Version,
			Build:         ln.Build,
			Source:        ln.Source,
			V:             ln.Report.V,
			Trigger:       ln.Report.Trigger,
			Exit:          ln.Report.Exit,
			Scan:          ln.Report.Scan,
			Filled:        ln.Report.Filled,
			RowsDropped:   ln.Report.RowsDropped,
			RoundsDetail:  slices.Clone(ln.Report.RoundsDetail),
			FrameTopology: ln.Report.FrameTopology,
			Submit:        ln.Report.Submit,
			Error:         ln.Report.Error,
			Rows:          rows,
			when:          ln.when,
		})
	}
	slices.SortStableFunc(res.Events, func(x, y AttemptEvent) int {
		return x.when.Compare(y.when)
	})
	return res
}

func (a *hostAcc) add(ln *Line, wantInventory bool) {
	h := &a.host
	r := &ln.Report
	h.Reports++
	h.Exits[r.Exit]++
	h.Triggers[r.Trigger]++
	h.RowsDropped += r.RowsDropped
	h.Dropped += ln.Dropped
	if h.lastWhen.IsZero() || !ln.when.Before(h.lastWhen) {
		h.lastWhen, h.LastAt, h.LastVersion, h.LastBuild = ln.when, ln.At, ln.Version, ln.Build
	}
	if r.Trigger == "fill" {
		if r.Scan.Fields == 0 {
			h.ScanProblems++
			if len(h.ScanSamples) < maxScanSamples {
				h.ScanSamples = append(h.ScanSamples, ScanProblem{At: ln.At, Version: ln.Version, Build: ln.Build, Exit: r.Exit})
			}
		}
		if c := r.Calls; c != nil {
			a.calls[0] = append(a.calls[0], c.Contacts)
			a.calls[1] = append(a.calls[1], c.Choose)
			a.calls[2] = append(a.calls[2], c.Similar)
		}
		if m := r.Meaning; m != nil {
			if a.states == nil {
				a.states = map[string]int{}
			}
			a.states[m.State]++
		}
		for _, s := range r.Slow {
			if a.slow == nil {
				a.slow = map[[2]string][]int{}
			}
			k := [2]string{s.Widget, s.Kind}
			a.slow[k] = append(a.slow[k], s.MS)
		}
		if r.MS != nil {
			a.total = append(a.total, r.MS.Total)
			a.meaning = append(a.meaning, r.MS.Meaning)
			a.contact = append(a.contact, r.MS.Contacts)
			a.first = append(a.first, r.MS.FirstWrite)
			a.bank = append(a.bank, r.MS.Bank)
			if r.MS.BankNative != nil && r.MS.BankChunks != nil {
				a.native = append(a.native, *r.MS.BankNative)
				a.chunks = append(a.chunks, *r.MS.BankChunks)
				a.over = append(a.over, max(0, r.MS.Bank-*r.MS.BankNative))
			}
			if len(r.MS.Similar) > 0 {
				a.addSimilar(r)
			}
		}
	}
	if sub := r.Submit; sub != nil {
		a.submitReports++
		if a.submitOutcomes == nil {
			a.submitOutcomes = map[string]int{}
		}
		if sub.Outcome != "" {
			a.submitOutcomes[sub.Outcome]++
		}
		if sub.Gate != "" {
			if a.submitGates == nil {
				a.submitGates = map[string]int{}
			}
			a.submitGates[sub.Gate]++
		}
		if sub.ConfirmVia != "" {
			if a.submitConfirmVia == nil {
				a.submitConfirmVia = map[string]int{}
			}
			a.submitConfirmVia[sub.ConfirmVia]++
		}
		if sub.ConfirmMs != nil && *sub.ConfirmMs >= 0 {
			a.submitConfirmMs = append(a.submitConfirmMs, *sub.ConfirmMs)
		}
		if sub.PostClickMissed != nil && *sub.PostClickMissed > 0 {
			a.submitPostMissed += *sub.PostClickMissed
		}
	}
	if e := r.Error; e != nil {
		ek := errKey{name: e.Name, message: e.Message}
		if len(e.At) > 0 {
			ek.at = e.At[0]
		}
		g := a.errs[ek]
		if g == nil {
			g = &ErrorGroup{Name: ek.name, Message: ek.message, At: ek.at}
			a.errs[ek] = g
		}
		g.Count++
		if g.last.IsZero() || !ln.when.Before(g.last) {
			g.last, g.LastAt = ln.when, ln.At
		}
	}
	rep := repInfo{trigger: r.Trigger, build: ln.Build, version: ln.Version, keys: map[issueKey]struct{}{}, examined: examinedForm(r)}
	for _, row := range r.Rows {
		sanitizeRow(&row)
		if wantInventory {
			ik := invKey{trigger: r.Trigger, reason: row.Reason, kind: row.Kind, widget: row.Widget, cls: row.Cls, label: row.Label, name: row.Name, automationID: row.AutomationID, section: row.Section}
			if row.EntryIndex != nil {
				ik.hasEntry, ik.entryIndex = true, *row.EntryIndex
			}
			ie := a.inv[ik]
			if ie == nil {
				ie = &InventoryEntry{Trigger: ik.trigger, Reason: ik.reason, Kind: ik.kind, Widget: ik.widget, Cls: ik.cls, Label: ik.label, Name: ik.name, AutomationID: ik.automationID, Section: ik.section}
				if row.EntryIndex != nil {
					v := *row.EntryIndex
					ie.EntryIndex = &v
				}
				a.inv[ik] = ie
			}
			ie.Count++
			if ie.last.IsZero() || !ln.when.Before(ie.last) {
				ie.last, ie.LastAt = ln.when, ln.At
			}
		}
		if row.Reason == "filled" || row.Reason == "has_value" {
			// v2 inventory rows are not failure issues; default aggregation stays unchanged.
			continue
		}
		if row.Reason == "learned" {
			// A saved answer is not an issue: it settles earlier rows of the same field (see finish).
			if row.Label != "" || row.Name != "" {
				fk := fieldKey{row.Kind, row.Label, row.Name}
				if a.learned == nil {
					a.learned = map[fieldKey][]answer{}
				}
				a.learned[fk] = append(a.learned[fk], answer{ln.when, ln.At})
			}
			continue
		}
		k := issueKey{r.Trigger, row.Reason, row.Kind, row.Widget, row.Cls, row.Label, row.Name, row.AutomationID}
		if _, dup := rep.keys[k]; dup {
			continue
		}
		rep.keys[k] = struct{}{}
		is := a.issues[k]
		if is == nil {
			is = &Issue{Trigger: k.trigger, Reason: k.reason, Kind: k.kind, Widget: k.widget, Cls: k.cls, Label: k.label, Name: k.name, AutomationID: k.automationID,
				FirstAt: ln.At, FirstVersion: ln.Version, FirstBuild: ln.Build, first: ln.when,
				details: map[string]int{}, vias: map[string]int{}}
			a.issues[k] = is
		}
		is.Count++
		if row.Detail != "" {
			is.details[row.Detail]++
		}
		if row.Via != "" {
			is.vias[row.Via+"/"+row.Band]++
		}
		if row.MS != nil {
			is.ms = append(is.ms, *row.MS)
		}
		if ln.when.Before(is.first) {
			is.first, is.FirstAt, is.FirstVersion, is.FirstBuild = ln.when, ln.At, ln.Version, ln.Build
		}
		if is.last.IsZero() || !ln.when.Before(is.last) {
			is.last, is.LastAt, is.LastVersion, is.LastBuild = ln.when, ln.At, ln.Version, ln.Build
		}
	}
	a.reps = append(a.reps, rep)
}

// answeredSince is the log time of the first capture strictly after `after` that saved an answer to the field, or "". A
// field with no label and no name has no identity to match on and is never answered.
func (a *hostAcc) answeredSince(k fieldKey, after time.Time) string {
	if k.label == "" && k.name == "" {
		return ""
	}
	var best answer
	for _, an := range a.learned[k] {
		if an.when.After(after) && (best.at == "" || an.when.Before(best.when)) {
			best = an
		}
	}
	return best.at
}

// addSimilar counts one fill report's meaning-check calls (ms.similar).
func (a *hostAcc) addSimilar(r *Report) {
	s := &a.sim
	s.Reports++
	s.Entries += len(r.MS.Similar)
	if r.Calls != nil {
		s.Made += r.Calls.Similar
	}
	for _, raw := range r.MS.Similar {
		c := similarCall(raw)
		switch c.Via {
		case "cache":
			s.Cached++
			continue
		case "untimed":
			s.Untimed++
			continue
		case "pending":
			s.Pending++
			continue
		case "resident":
			s.Resident++
			if *c.Warm {
				s.ResidentWarm++
			}
		case "oneshot":
			s.Oneshot++
		case "fallback":
			s.Fallback++
		}
		a.simNative = append(a.simNative, *c.Native)
		a.simOver = append(a.simOver, max(0, c.Wall-*c.Native))
	}
}

func (a *hostAcc) finish(limit int, all bool, wantInventory bool) Host {
	h := a.host
	if len(a.total) > 0 {
		h.Timing = &Timing{
			N: len(a.total), MedianMs: median(a.total), P90Ms: percentile(a.total, 90), MaxMs: slices.Max(a.total),
			MeaningMedianMs: median(a.meaning), ContactsMedianMs: median(a.contact), FirstWriteMedianMs: median(a.first),
			BankMedianMs: median(a.bank), BankMaxMs: slices.Max(a.bank),
		}
		for _, ms := range a.bank {
			if ms >= SlowBankMs {
				h.Timing.BankSlow++
			}
		}
		if len(a.native) > 0 {
			h.Timing.BankNative = &BankNative{N: len(a.native), NativeMedianMs: median(a.native), NativeMaxMs: slices.Max(a.native),
				OverheadMedianMs: median(a.over), ChunksMedian: median(a.chunks)}
		}
		if a.sim.Reports > 0 {
			s := a.sim
			if s.N = len(a.simNative); s.N > 0 {
				s.NativeMedianMs, s.NativeMaxMs, s.OverheadMedianMs = median(a.simNative), slices.Max(a.simNative), median(a.simOver)
			}
			h.Timing.Similar = &s
		}
	}
	if len(a.calls[0]) > 0 {
		h.Calls = &CallStats{N: len(a.calls[0]), ContactsMedian: median(a.calls[0]), ChooseMedian: median(a.calls[1]), SimilarMedian: median(a.calls[2])}
	}
	if a.submitReports > 0 {
		st := &SubmitStats{
			Reports:         a.submitReports,
			Outcomes:        a.submitOutcomes,
			Gates:           a.submitGates,
			ConfirmVias:     a.submitConfirmVia,
			PostClickMissed: a.submitPostMissed,
		}
		if len(a.submitConfirmMs) > 0 {
			med := median(a.submitConfirmMs)
			mx := slices.Max(a.submitConfirmMs)
			st.ConfirmMedianMs = &med
			st.ConfirmMaxMs = &mx
			st.ConfirmTimed = len(a.submitConfirmMs)
		}
		h.Submit = st
	}
	h.MeaningStates = a.states
	for k, v := range a.slow {
		h.Slowest = append(h.Slowest, SlowGroup{Widget: k[0], Kind: k[1], N: len(v), MedianMs: median(v), MaxMs: slices.Max(v)})
	}
	slices.SortFunc(h.Slowest, func(x, y SlowGroup) int {
		if c := y.MedianMs - x.MedianMs; c != 0 {
			return c
		}
		if c := y.MaxMs - x.MaxMs; c != 0 {
			return c
		}
		return strings.Compare(x.Widget+"\x00"+x.Kind, y.Widget+"\x00"+y.Kind)
	})
	h.Slowest, _ = capList(h.Slowest, maxSlowGroups)
	h.Issues = make([]Issue, 0, len(a.issues))
	for k, is := range a.issues {
		is.Details, is.Vias = tallies(is.details), tallies(is.vias)
		if len(is.ms) > 0 {
			m := median(is.ms)
			is.MedianMs = &m
		}
		for _, rep := range a.reps {
			if !rep.examined || rep.trigger != k.trigger || compareRelease(rep.build, rep.version, is.LastBuild, is.LastVersion) <= 0 {
				continue
			}
			if _, has := rep.keys[k]; !has {
				is.PossiblyFixed = true
				break
			}
		}
		if answerable[k.reason] {
			is.AnsweredSince = a.answeredSince(fieldKey{k.kind, k.label, k.name}, is.last)
		}
		if is.AnsweredSince != "" && !all {
			h.IssuesAnswered++
			continue
		}
		h.Issues = append(h.Issues, *is)
	}
	slices.SortFunc(h.Issues, func(x, y Issue) int {
		if c := y.Count - x.Count; c != 0 {
			return c
		}
		if c := y.last.Compare(x.last); c != 0 {
			return c
		}
		return strings.Compare(x.Label+"\x00"+x.Name+"\x00"+x.Reason, y.Label+"\x00"+y.Name+"\x00"+y.Reason)
	})
	h.IssuesTotal = len(h.Issues)
	h.Issues, h.IssuesHidden = capList(h.Issues, limit)
	h.Errors = make([]ErrorGroup, 0, len(a.errs))
	for _, g := range a.errs {
		h.Errors = append(h.Errors, *g)
	}
	slices.SortFunc(h.Errors, func(x, y ErrorGroup) int {
		if c := y.Count - x.Count; c != 0 {
			return c
		}
		if c := y.last.Compare(x.last); c != 0 {
			return c
		}
		return strings.Compare(x.Name+"\x00"+x.Message+"\x00"+x.At, y.Name+"\x00"+y.Message+"\x00"+y.At)
	})
	h.ErrorsTotal = len(h.Errors)
	h.Errors, h.ErrorsHidden = capList(h.Errors, limit)
	if wantInventory {
		h.Inventory = make([]InventoryEntry, 0, len(a.inv))
		for _, ie := range a.inv {
			h.Inventory = append(h.Inventory, *ie)
		}
		slices.SortFunc(h.Inventory, func(x, y InventoryEntry) int {
			if c := y.Count - x.Count; c != 0 {
				return c
			}
			if c := y.last.Compare(x.last); c != 0 {
				return c
			}
			return strings.Compare(x.Section+"\x00"+x.Label+"\x00"+x.Name+"\x00"+x.Reason, y.Section+"\x00"+y.Label+"\x00"+y.Name+"\x00"+y.Reason)
		})
		h.InventoryTotal = len(h.Inventory)
		h.Inventory, _ = capList(h.Inventory, limit)
	}
	return h
}

// tallies lists counts most common first, ties by value; never nil, so JSON says [] and not null.
func tallies(m map[string]int) []Tally {
	out := make([]Tally, 0, len(m))
	for v, c := range m {
		out = append(out, Tally{Value: v, Count: c})
	}
	slices.SortFunc(out, func(x, y Tally) int {
		if c := y.Count - x.Count; c != 0 {
			return c
		}
		return strings.Compare(x.Value, y.Value)
	})
	return out
}

func capList[T any](s []T, limit int) ([]T, int) {
	if limit < 0 {
		limit = 0
	}
	if len(s) <= limit {
		return s, 0
	}
	return s[:limit], len(s) - limit
}

// median is the lower middle of the values.
func median(v []int) int {
	s := slices.Clone(v)
	slices.Sort(s)
	return s[(len(s)-1)/2]
}

// percentile is the nearest-rank percentile p (1 to 100) of the values.
func percentile(v []int, p int) int {
	s := slices.Clone(v)
	slices.Sort(s)
	rank := (p*len(s) + 99) / 100
	return s[max(rank, 1)-1]
}

// compareRelease orders two releases: by build when both have one (builds start with their date, so they sort as
// text), else by dotted version. Equal or unordered is 0.
func compareRelease(buildA, versionA, buildB, versionB string) int {
	if buildA != "" && buildB != "" {
		return strings.Compare(buildA, buildB)
	}
	return compareVersion(versionA, versionB)
}

func compareVersion(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(as), len(bs)); i++ {
		x, y := segment(as, i), segment(bs, i)
		if x != y {
			return x - y
		}
	}
	return 0
}

func segment(parts []string, i int) int {
	if i >= len(parts) {
		return 0
	}
	n, err := strconv.Atoi(parts[i])
	if err != nil {
		return 0
	}
	return n
}
