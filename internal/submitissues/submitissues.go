// Package submitissues reads the submit report log the Mac app keeps (submit-reports.jsonl, one report per line,
// written from the extension's submit report: extension/src/submitreportwire.ts) and correlates multi-stage
// programmatic submission attempts by attemptHash per portal and host.
//
// Every string a report carries is page text copied from a job site and is untrusted: this package only counts and
// groups it, and whoever prints it frames it as data.
package submitissues

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	// MaxFileBytes bounds one log file: a larger one is refused, never read in part.
	MaxFileBytes = 4 << 20
	// MaxLineBytes bounds one line: a longer one is counted as skipped.
	MaxLineBytes = 64 << 10
	// maxFiles is how many generations Read accepts (the current file and the rotated one).
	maxFiles = 2
)

// ErrNoFiles is returned when none of the log files exists: the app has not recorded a submit report yet
// (or is an older version), which is not the same as a log that holds no matching reports.
var ErrNoFiles = errors.New("no submit report file exists")

// Controls summarizes the submit controls detected on the page.
type Controls struct {
	Count  int      `json:"count"`
	Labels []string `json:"labels"`
}

// AuditRow is one scrubbed field audit row carried by a gate/abort submit report.
type AuditRow struct {
	Reason       string `json:"reason"`
	Kind         string `json:"kind"`
	Widget       string `json:"widget"`
	Cls          string `json:"cls"`
	Label        string `json:"label"`
	Name         string `json:"name"`
	AutomationID string `json:"automationId"`
	Autocomplete string `json:"autocomplete"`
	Via          string `json:"via"`
	Band         string `json:"band"`
	Detail       string `json:"detail"`
	MS           *int   `json:"ms"`
}

// sanitizeRow defensively blanks identifying text and attributes on any non-standard row so
// historical or malformed logs cannot surface self-ID or secret field metadata.
func sanitizeRow(r *AuditRow) {
	if r.Cls != "standard" {
		r.Label = ""
		r.Name = ""
		r.AutomationID = ""
		r.Autocomplete = ""
	}
}

// ErrInfo is the error a submit report carries, page-influenced text.
type ErrInfo struct {
	Name    string   `json:"name"`
	Message string   `json:"message"`
	At      []string `json:"at"`
}

// Report is the submit report as stored (submitreportwire.ts SubmitReport).
type Report struct {
	V                int        `json:"v"`
	Stage            string     `json:"stage"`
	Outcome          string     `json:"outcome"`
	Portal           string     `json:"portal"`
	AttemptHash      string     `json:"attemptHash"`
	Gate             string     `json:"gate"`
	Controls         *Controls  `json:"controls"`
	ConfirmVia       string     `json:"confirmVia"`
	ConfirmMs        *int       `json:"confirmMs"`
	AuditRows        []AuditRow `json:"auditRows"`
	AuditRowsDropped int        `json:"auditRowsDropped"`
	Error            *ErrInfo   `json:"error"`
}

// Line is one line of submit-reports.jsonl: the report and what the background stamped on it.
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
	Lines   []Line
	Total   int
	Skipped int
}

// Read reads the submit report log files, given newest first (config.SubmitReportsPaths): the older generation
// is read first. A missing path is skipped; when none exists ErrNoFiles is returned. Symlinks, non-regular files,
// or files over MaxFileBytes are refused with an error, never read in part.
func Read(paths []string) (*Log, error) {
	if len(paths) > maxFiles {
		return nil, fmt.Errorf("submitissues: %d paths, at most %d", len(paths), maxFiles)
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
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("submitissues: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, false, fmt.Errorf("submitissues: %s is not a regular file", path)
	}
	if st.Size() > MaxFileBytes {
		return nil, false, fmt.Errorf("submitissues: %s is %d bytes, over the %d byte limit: not read", path, st.Size(), MaxFileBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, fmt.Errorf("submitissues: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("submitissues: read %s: %w", path, err)
	}
	if len(data) > MaxFileBytes {
		return nil, false, fmt.Errorf("submitissues: %s is over the %d byte limit: not read", path, MaxFileBytes)
	}
	return data, true, nil
}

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
		if err := json.Unmarshal(raw, &ln); err != nil || ln.Host == "" || ln.Report.V != 1 || ln.Report.Stage == "" || ln.Report.Outcome == "" {
			l.Skipped++
			continue
		}
		when, err := time.Parse(time.RFC3339Nano, ln.At)
		if err != nil {
			l.Skipped++
			continue
		}
		ln.when = when
		if ln.Report.Portal == "" {
			ln.Report.Portal = "other"
		}
		for i := range ln.Report.AuditRows {
			sanitizeRow(&ln.Report.AuditRows[i])
		}
		l.Lines = append(l.Lines, ln)
	}
}

// Options narrow and bound an aggregation.
type Options struct {
	Host   string
	Portal string
	Limit  int
}

// ConfirmTiming summarizes confirmation latency in milliseconds across reports that carried confirmMs.
type ConfirmTiming struct {
	N        int `json:"n"`
	MedianMs int `json:"median_ms"`
	P90Ms    int `json:"p90_ms"`
	MaxMs    int `json:"max_ms"`
}

// AuditIssue groups scrubbed audit rows that blocked submissions on one host.
type AuditIssue struct {
	Reason       string `json:"reason"`
	Kind         string `json:"kind"`
	Widget       string `json:"widget"`
	Cls          string `json:"cls"`
	Label        string `json:"label"`
	Name         string `json:"name"`
	AutomationID string `json:"automation_id"`
	Count        int    `json:"count"`
	LastAt       string `json:"last_at"`

	last time.Time
}

// ErrorGroup groups submit errors on one host by name, message, and first stack frame.
type ErrorGroup struct {
	Name    string `json:"name"`
	Message string `json:"message"`
	At      string `json:"at"`
	Count   int    `json:"count"`
	LastAt  string `json:"last_at"`

	last time.Time
}

// Host summarizes correlated programmatic submission attempts for one portal's host.
type Host struct {
	Host                string         `json:"host"`
	Reports             int            `json:"reports"`
	Attempts            int            `json:"attempts"`
	Stages              map[string]int `json:"stages"`
	Outcomes            map[string]int `json:"outcomes"`
	Gates               map[string]int `json:"gates"`
	ConfirmVias         map[string]int `json:"confirm_vias"`
	Blocked             int            `json:"blocked"`
	Aborted             int            `json:"aborted"`
	Clicked             int            `json:"clicked"`
	Confirmed           int            `json:"confirmed"`
	Unconfirmed         int            `json:"unconfirmed"`
	Redirected          int            `json:"redirected"`
	RedirectConfirmed   int            `json:"redirect_confirmed"`
	RedirectUnconfirmed int            `json:"redirect_unconfirmed"`
	ClickConfirmRate    *float64       `json:"click_confirm_rate,omitempty"`
	RedirectConfirmRate *float64       `json:"redirect_confirm_rate,omitempty"`
	RedirectDropOffRate *float64       `json:"redirect_drop_off_rate,omitempty"`
	ConfirmTiming       *ConfirmTiming `json:"confirm_timing,omitempty"`
	LastAt              string         `json:"last_at"`
	LastVersion         string         `json:"last_version"`
	LastBuild           string         `json:"last_build"`
	AuditRowsDropped    int            `json:"audit_rows_dropped"`
	Dropped             int            `json:"dropped"`
	AuditRows           []AuditIssue   `json:"audit_rows"`
	AuditRowsTotal      int            `json:"audit_rows_total"`
	AuditRowsHidden     int            `json:"audit_rows_hidden"`
	Errors              []ErrorGroup   `json:"errors"`
	ErrorsTotal         int            `json:"errors_total"`
	ErrorsHidden        int            `json:"errors_hidden"`

	lastWhen time.Time
}

// Portal groups hosts by the portal the extension recognized, or "other".
type Portal struct {
	Portal   string `json:"portal"`
	Reports  int    `json:"reports"`
	Attempts int    `json:"attempts"`
	Hosts    []Host `json:"hosts"`
}

// Result is the aggregated submission funnel across portals and hosts.
type Result struct {
	FirstAt string   `json:"first_at"`
	LastAt  string   `json:"last_at"`
	Lines   int      `json:"lines"`
	Skipped int      `json:"skipped"`
	Reports int      `json:"reports"`
	Matched int      `json:"matched"`
	Portals []Portal `json:"portals"`
}

type auditKey struct{ reason, kind, widget, cls, label, name, automationID string }
type errKey struct{ name, message, at string }

type attemptState struct {
	blocked             bool
	aborted             bool
	clicked             bool
	confirmed           bool
	unconfirmed         bool
	redirectConfirmed   bool
	redirectUnconfirmed bool
}

type hostAcc struct {
	host       Host
	attempts   map[string]*attemptState
	standalone int
	confirmMs  []int
	audits     map[auditKey]*AuditIssue
	errs       map[errKey]*ErrorGroup
}

// Aggregate correlates submit reports by attemptHash per portal and host, computing funnel conversion rates,
// redirect drop-off rates, gate failure breakdowns, confirmation timings, and top scrubbed audit rows.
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
			a = &hostAcc{
				host: Host{
					Host:        ln.Host,
					Stages:      map[string]int{},
					Outcomes:    map[string]int{},
					Gates:       map[string]int{},
					ConfirmVias: map[string]int{},
				},
				attempts: map[string]*attemptState{},
				audits:   map[auditKey]*AuditIssue{},
				errs:     map[errKey]*ErrorGroup{},
			}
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
		p.Attempts += h.Attempts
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
	h.Stages[r.Stage]++
	h.Outcomes[r.Outcome]++
	if r.Gate != "" {
		h.Gates[r.Gate]++
	}
	if r.ConfirmVia != "" {
		h.ConfirmVias[r.ConfirmVia]++
	}
	if r.ConfirmMs != nil {
		a.confirmMs = append(a.confirmMs, *r.ConfirmMs)
	}
	h.AuditRowsDropped += r.AuditRowsDropped
	h.Dropped += ln.Dropped
	if h.lastWhen.IsZero() || !ln.when.Before(h.lastWhen) {
		h.lastWhen, h.LastAt, h.LastVersion, h.LastBuild = ln.when, ln.At, ln.Version, ln.Build
	}

	if r.AttemptHash != "" {
		st := a.attempts[r.AttemptHash]
		if st == nil {
			st = &attemptState{}
			a.attempts[r.AttemptHash] = st
		}
		applyStage(st, r.Stage, r.Outcome)
	} else {
		a.standalone++
		var st attemptState
		applyStage(&st, r.Stage, r.Outcome)
		addAttemptCounts(h, &st)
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

	seenAudit := map[auditKey]struct{}{}
	for _, row := range r.AuditRows {
		sanitizeRow(&row)
		ak := auditKey{row.Reason, row.Kind, row.Widget, row.Cls, row.Label, row.Name, row.AutomationID}
		if _, dup := seenAudit[ak]; dup {
			continue
		}
		seenAudit[ak] = struct{}{}
		ai := a.audits[ak]
		if ai == nil {
			ai = &AuditIssue{
				Reason: ak.reason, Kind: ak.kind, Widget: ak.widget, Cls: ak.cls,
				Label: ak.label, Name: ak.name, AutomationID: ak.automationID,
			}
			a.audits[ak] = ai
		}
		ai.Count++
		if ai.last.IsZero() || !ln.when.Before(ai.last) {
			ai.last, ai.LastAt = ln.when, ln.At
		}
	}
}

func applyStage(st *attemptState, stage, outcome string) {
	switch stage {
	case "gate":
		if outcome == "blocked" {
			st.blocked = true
		}
	case "abort":
		st.aborted = true
	case "click":
		if outcome == "clicked" {
			st.clicked = true
		}
	case "confirm":
		switch outcome {
		case "confirmed":
			st.confirmed = true
		case "unconfirmed", "timeout":
			st.unconfirmed = true
		}
	case "redirect":
		switch outcome {
		case "confirmed":
			st.confirmed = true
			st.redirectConfirmed = true
		case "unconfirmed", "timeout":
			st.unconfirmed = true
			st.redirectUnconfirmed = true
		}
	}
}

func addAttemptCounts(h *Host, st *attemptState) {
	if st.blocked && !st.clicked && !st.confirmed && !st.aborted {
		h.Blocked++
	}
	if st.aborted {
		h.Aborted++
	}
	if st.clicked || st.redirectConfirmed || st.redirectUnconfirmed {
		h.Clicked++
	}
	if st.confirmed {
		h.Confirmed++
	} else if st.unconfirmed {
		h.Unconfirmed++
	}
	if st.redirectConfirmed || st.redirectUnconfirmed {
		h.Redirected++
		if st.redirectConfirmed {
			h.RedirectConfirmed++
		} else {
			h.RedirectUnconfirmed++
		}
	}
}

func (a *hostAcc) finish(limit int) Host {
	h := a.host
	h.Attempts = len(a.attempts) + a.standalone
	for _, st := range a.attempts {
		addAttemptCounts(&h, st)
	}
	if h.Clicked > 0 {
		r := float64(h.Confirmed) / float64(h.Clicked)
		h.ClickConfirmRate = &r
	}
	if h.Redirected > 0 {
		rc := float64(h.RedirectConfirmed) / float64(h.Redirected)
		rd := float64(h.RedirectUnconfirmed) / float64(h.Redirected)
		h.RedirectConfirmRate = &rc
		h.RedirectDropOffRate = &rd
	}
	if len(a.confirmMs) > 0 {
		h.ConfirmTiming = &ConfirmTiming{
			N:        len(a.confirmMs),
			MedianMs: median(a.confirmMs),
			P90Ms:    percentile(a.confirmMs, 90),
			MaxMs:    slices.Max(a.confirmMs),
		}
	}

	h.AuditRows = make([]AuditIssue, 0, len(a.audits))
	for _, ai := range a.audits {
		h.AuditRows = append(h.AuditRows, *ai)
	}
	slices.SortFunc(h.AuditRows, func(x, y AuditIssue) int {
		if c := y.Count - x.Count; c != 0 {
			return c
		}
		if c := y.last.Compare(x.last); c != 0 {
			return c
		}
		return strings.Compare(x.Label+"\x00"+x.Name+"\x00"+x.Reason, y.Label+"\x00"+y.Name+"\x00"+y.Reason)
	})
	h.AuditRowsTotal = len(h.AuditRows)
	h.AuditRows, h.AuditRowsHidden = capList(h.AuditRows, limit)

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

func capList[T any](s []T, limit int) ([]T, int) {
	if limit < 0 {
		limit = 0
	}
	if len(s) <= limit {
		return s, 0
	}
	return s[:limit], len(s) - limit
}

func median(v []int) int {
	s := slices.Clone(v)
	slices.Sort(s)
	return s[(len(s)-1)/2]
}

func percentile(v []int, p int) int {
	s := slices.Clone(v)
	slices.Sort(s)
	rank := (p*len(s) + 99) / 100
	return s[max(rank, 1)-1]
}
