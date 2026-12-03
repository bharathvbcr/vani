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
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxFileBytes bounds one log file: a larger one is refused, never read in part.
	MaxFileBytes = 4 << 20
	// MaxLineBytes bounds one line: a longer one is counted as skipped.
	MaxLineBytes = 64 << 10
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
	// Via, Band, Detail and MS are not part of what makes two rows the same issue; they are counted per issue.
	Via    string `json:"via"`
	Band   string `json:"band"`
	Detail string `json:"detail"`
	MS     *int   `json:"ms"`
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

// MS is a fill's timing in milliseconds.
type MS struct {
	Total      int `json:"total"`
	FirstWrite int `json:"firstWrite"`
	Meaning    int `json:"meaning"`
	Contacts   int `json:"contacts"`
}

// ErrInfo is the error a report carries, page-influenced text.
type ErrInfo struct {
	Name    string   `json:"name"`
	Message string   `json:"message"`
	At      []string `json:"at"`
}

// Report is the report as stored (fillreportwire.ts FillReport).
type Report struct {
	V           int      `json:"v"`
	Trigger     string   `json:"trigger"`
	Exit        string   `json:"exit"`
	Portal      string   `json:"portal"`
	Scan        Scan     `json:"scan"`
	Filled      int      `json:"filled"`
	RowsDropped int      `json:"rowsDropped"`
	Rows        []Row    `json:"rows"`
	MS          *MS      `json:"ms"`
	Meaning     *Meaning `json:"meaning"`
	Calls       *Calls   `json:"calls"`
	Slow        []Slow   `json:"slow"`
	Error       *ErrInfo `json:"error"`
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
		if err := json.Unmarshal(raw, &ln); err != nil || ln.Host == "" || ln.Report.V != 1 || ln.Report.Trigger == "" {
			l.Skipped++
			continue
		}
		when, err := time.Parse(time.RFC3339Nano, ln.At)
		if err != nil {
			l.Skipped++
			continue
		}
		ln.when = when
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
}

// ScanProblem is a fill report whose scan found no fields at all.
type ScanProblem struct {
	At      string `json:"at"`
	Version string `json:"version"`
	Build   string `json:"build"`
	Exit    string `json:"exit"`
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
	Errors       []ErrorGroup  `json:"errors"`
	ErrorsTotal  int           `json:"errors_total"`
	ErrorsHidden int           `json:"errors_hidden"`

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

type errKey struct{ name, message, at string }

type repInfo struct {
	trigger, build, version string
	keys                    map[issueKey]struct{}
}

type hostAcc struct {
	host    Host
	issues  map[issueKey]*Issue
	errs    map[errKey]*ErrorGroup
	reps    []repInfo
	total   []int
	meaning []int
	contact []int
	first   []int
	calls   [3][]int
	states  map[string]int
	slow    map[[2]string][]int
}

// Aggregate groups the log. Issues sort by count, then most recent, and a row is marked PossiblyFixed when its host
// has a later release (build, or version when a build is missing) with the same trigger whose report lacks it.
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
		if opt.Portal != "" && ln.Report.Portal != opt.Portal {
			continue
		}
		if opt.Host != "" && ln.Host != opt.Host && ln.TopHost != opt.Host {
			continue
		}
		res.Matched++
		k := [2]string{ln.Report.Portal, ln.Host}
		a := accs[k]
		if a == nil {
			a = &hostAcc{host: Host{Host: ln.Host, Exits: map[string]int{}, Triggers: map[string]int{}}, issues: map[issueKey]*Issue{}, errs: map[errKey]*ErrorGroup{}}
			accs[k] = a
		}
		a.add(ln)
	}
	byPortal := map[string]*Portal{}
	for k, a := range accs {
		p := byPortal[k[0]]
		if p == nil {
			p = &Portal{Portal: k[0], Hosts: []Host{}}
			byPortal[k[0]] = p
		}
		h := a.finish(opt.Limit)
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

func (a *hostAcc) add(ln *Line) {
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
	rep := repInfo{trigger: r.Trigger, build: ln.Build, version: ln.Version, keys: map[issueKey]struct{}{}}
	for _, row := range r.Rows {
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

func (a *hostAcc) finish(limit int) Host {
	h := a.host
	if len(a.total) > 0 {
		h.Timing = &Timing{
			N: len(a.total), MedianMs: median(a.total), P90Ms: percentile(a.total, 90), MaxMs: slices.Max(a.total),
			MeaningMedianMs: median(a.meaning), ContactsMedianMs: median(a.contact), FirstWriteMedianMs: median(a.first),
		}
	}
	if len(a.calls[0]) > 0 {
		h.Calls = &CallStats{N: len(a.calls[0]), ContactsMedian: median(a.calls[0]), ChooseMedian: median(a.calls[1]), SimilarMedian: median(a.calls[2])}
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
			if rep.trigger != k.trigger || compareRelease(rep.build, rep.version, is.LastBuild, is.LastVersion) <= 0 {
				continue
			}
			if _, has := rep.keys[k]; !has {
				is.PossiblyFixed = true
				break
			}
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
