package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/fillissues"
	"github.com/bharathvbcr/Vani/internal/track"
)

const (
	// supportBundleVersion is the schema version for `vani support bundle`.
	supportBundleVersion = 1
	// supportDefaultRuns is the default number of recent runs included in a bundle.
	supportDefaultRuns = 10
	// supportMaxPortals and supportMaxHostsPerPortal bound fill-issue counts in a bundle.
	supportMaxPortals        = 20
	supportMaxHostsPerPortal = 20
	// supportFillIssuesLimit bounds per-host aggregation when reading fill reports.
	supportFillIssuesLimit = 20
	// supportMaxKeysPerHost bounds the exit and trigger keys kept per host, and
	// supportMaxKeyRunes bounds each key: both come from untrusted page reports.
	supportMaxKeysPerHost = 20
	supportMaxKeyRunes    = 80
	// supportUnscreened stands for any free text withheld because the owner's
	// identifying-word list could not screen it (missing, unreadable or term-less).
	supportUnscreened = "[withheld: identifying words could not be screened]"
)

// supportExcludedCategories documents what `vani support bundle` never reads or includes.
var supportExcludedCategories = []string{
	"answer_bank",
	"resumes",
	"cover_letters",
	"vault_secrets",
	"private_job_notes",
	"sponsorship_readings",
}

// supportBundleReply is the JSON stdout envelope for `vani support bundle --json`.
type supportBundleReply struct {
	Version  int      `json:"version"`
	Path     string   `json:"path,omitempty"`
	Dir      string   `json:"dir,omitempty"`
	Files    []string `json:"files,omitempty"`
	Bytes    int      `json:"bytes"`
	Warnings []string `json:"warnings,omitempty"`
	// Bundle is echoed only when no file was written (--json without --out);
	// with a path the file is the bundle and the reply stays small.
	Bundle *supportBundle `json:"bundle,omitempty"`
}

// supportBundle is the redacted diagnostic archive written by `vani support bundle`.
type supportBundle struct {
	Version           int                       `json:"version"`
	GeneratedAt       string                    `json:"generated_at"`
	Environment       supportEnvInfo            `json:"environment"`
	Config            supportConfigSection      `json:"config"`
	Runs              supportRunsSection        `json:"runs"`
	LatestFailure     supportFailureSection     `json:"latest_failure"`
	FillIssues        supportFillSection        `json:"fill_issues"`
	DiagnosticCapture *supportDiagnosticSection `json:"diagnostic_capture,omitempty"`
	Redaction         supportRedactionInfo      `json:"redaction"`
	Excluded          []string                  `json:"excluded"`
}

type supportEnvInfo struct {
	CLIVersion string `json:"cli_version"`
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	GoVersion  string `json:"go_version"`
}

type supportConfigSection struct {
	Status       string `json:"status"` // "ok", "invalid", or "unavailable"
	Boards       int    `json:"boards,omitempty"`
	AllowedHosts int    `json:"allowed_hosts,omitempty"`
	Error        string `json:"error,omitempty"`
}

type supportRunsSection struct {
	Status   string       `json:"status"` // "ok" or "unavailable"
	Limit    int          `json:"limit"`
	Runs     []runRow     `json:"runs,omitempty"`
	Problems []runProblem `json:"problems,omitempty"`
	Unlisted int          `json:"unlisted,omitempty"`
	Error    string       `json:"error,omitempty"`
}

type supportFailureSection struct {
	Status         string `json:"status"` // "ok" or "unavailable"
	RunID          string `json:"run_id,omitempty"`
	HasFailures    bool   `json:"has_failures,omitempty"`
	Text           string `json:"text,omitempty"`
	CutLines       int    `json:"cut_lines,omitempty"`
	ShortenedLines int    `json:"shortened_lines,omitempty"`
	Error          string `json:"error,omitempty"`
}

type supportFillSection struct {
	Status       string              `json:"status"` // "ok" or "unavailable"
	Reports      int                 `json:"reports,omitempty"`
	Lines        int                 `json:"lines,omitempty"`
	Skipped      int                 `json:"skipped,omitempty"`
	FirstAt      string              `json:"first_at,omitempty"`
	LastAt       string              `json:"last_at,omitempty"`
	PortalsTotal int                 `json:"portals_total,omitempty"`
	Portals      []supportFillPortal `json:"portals,omitempty"`
	Error        string              `json:"error,omitempty"`
}

type supportFillPortal struct {
	Portal     string            `json:"portal"`
	Reports    int               `json:"reports"`
	HostsTotal int               `json:"hosts_total"`
	Hosts      []supportFillHost `json:"hosts,omitempty"`
}

type supportFillHost struct {
	Host          string         `json:"host"`
	Reports       int            `json:"reports"`
	Exits         map[string]int `json:"exits,omitempty"`
	ExitsOther    int            `json:"exits_other,omitempty"`
	Triggers      map[string]int `json:"triggers,omitempty"`
	TriggersOther int            `json:"triggers_other,omitempty"`
	ScanProblems  int            `json:"scan_problems,omitempty"`
	Dropped       int            `json:"dropped,omitempty"`
	RowsDropped   int            `json:"rows_dropped,omitempty"`
}

type supportRedactionInfo struct {
	SecretRedaction          bool `json:"secret_redaction"`
	HomePathRedaction        bool `json:"home_path_redaction"`
	IdentifyingWordsLoaded   bool `json:"identifying_words_loaded"`
	IdentifyingWordsPersonal bool `json:"identifying_words_personal"`
	// FreeTextWithheld is true when the identifying-word screen could not run, so
	// every free-text field (errors, failure text, names, report keys) is a marker.
	FreeTextWithheld bool     `json:"free_text_withheld"`
	LinesWithheld    int      `json:"lines_withheld"`
	Warnings         []string `json:"warnings,omitempty"`
}

func (e *env) cmdSupport(args []string) error {
	if len(args) == 0 {
		return usagef("support: expected subcommand \"bundle\"")
	}
	switch args[0] {
	case "bundle":
		return e.cmdSupportBundle(args[1:])
	default:
		return usagef("support: unknown subcommand %q (want \"bundle\")", args[0])
	}
}

func (e *env) cmdSupportBundle(args []string) error {
	fs := e.newFlags("support bundle")
	outPath := fs.String("out", "", "write the redacted diagnostic bundle JSON to PATH")
	outDir := fs.String("out-dir", "", "write the unified diagnostic archive directory to PATH (used with --diagnostic-stdin)")
	diagStdin := fs.Bool("diagnostic-stdin", false, "read a pre-stripped browser diagnostic payload from stdin, sanitize and screen it, and emit a versioned bundle directory")
	runsLimit := fs.Int("runs", supportDefaultRuns, fmt.Sprintf("include up to N recent run records (1-%d)", maxRunHistoryScan))
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *runsLimit < 1 || *runsLimit > maxRunHistoryScan {
		return usagef("support bundle: --runs must be within 1..%d", maxRunHistoryScan)
	}
	if *diagStdin && strings.TrimSpace(*outPath) != "" {
		return usagef("support bundle: --out cannot be combined with --diagnostic-stdin (use --out-dir)")
	}
	if !*diagStdin && strings.TrimSpace(*outDir) != "" {
		return usagef("support bundle: --out-dir requires --diagnostic-stdin")
	}

	at := now().UTC()
	if *diagStdin {
		return e.runDiagnosticSupportBundle(context.Background(), at, *runsLimit, *outDir, *asJSON)
	}
	bundle := e.buildSupportBundle(at, *runsLimit)

	data, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return e.reply(*asJSON, nil, fmt.Errorf("support bundle: encode json: %w", err), nil)
	}
	data = append(data, '\n')

	dest := strings.TrimSpace(*outPath)
	if dest == "" && !*asJSON {
		dest = filepath.Join(e.stateDir, "support", "vani-support-bundle-"+at.Format("20060102T150405Z")+".json")
	}
	if dest != "" {
		if err := writeSupportBundleFile(dest, data); err != nil {
			return e.reply(*asJSON, nil, fmt.Errorf("support bundle: write %s: %w", dest, err), nil)
		}
	}

	reply := supportBundleReply{
		Version:  supportBundleVersion,
		Path:     dest,
		Bytes:    len(data),
		Warnings: bundle.Redaction.Warnings,
	}
	if dest == "" {
		reply.Bundle = &bundle
	}
	return e.reply(*asJSON, reply, nil, func() {
		fmt.Fprintf(e.stdout, "wrote diagnostic bundle: %s (%d bytes)\n", dest, len(data))
		fmt.Fprintf(e.stdout, "sections: config=%s runs=%s latest_failure=%s fill_issues=%s\n",
			bundle.Config.Status, bundle.Runs.Status, bundle.LatestFailure.Status, bundle.FillIssues.Status)
		if bundle.Redaction.FreeTextWithheld {
			fmt.Fprintln(e.stdout, "redaction: free text withheld (identifying words could not be screened)")
		}
		if bundle.Redaction.LinesWithheld > 0 {
			fmt.Fprintf(e.stdout, "redaction: withheld %d line(s) matching identifying words\n", bundle.Redaction.LinesWithheld)
		}
		for _, w := range bundle.Redaction.Warnings {
			fmt.Fprintf(e.stdout, "warning: %s\n", w)
		}
	})
}

func (e *env) buildSupportBundle(at time.Time, runsLimit int) supportBundle {
	redact := doctorRedactor()
	var cfg config.Config
	cfgSection, cfgLoaded := e.collectSupportConfig(&cfg)

	trackDir := track.Dir(cfg, e.stateDir)
	if !cfgLoaded {
		trackDir = filepath.Join(e.stateDir, "tracks")
	}

	redaction := supportRedactionInfo{
		SecretRedaction:   true,
		HomePathRedaction: true,
	}
	words, werr := track.LoadWords(trackDir)
	// Fail closed, as doctor does: a screen that could not run is not a pass. Without
	// a readable list holding the owner's own terms, no free text goes into the bundle.
	screened := werr == nil && words.Personal
	switch {
	case werr != nil:
		redaction.FreeTextWithheld = true
		redaction.Warnings = append(redaction.Warnings,
			"Could not read identifying-words.txt, so every free-text field (errors, failure text, host and portal names, report keys) is withheld. Fix the file and run the bundle again.")
	case !words.Personal:
		redaction.IdentifyingWordsLoaded = true
		redaction.FreeTextWithheld = true
		redaction.Warnings = append(redaction.Warnings,
			"identifying-words.txt is missing or has no personal terms, so every free-text field (errors, failure text, host and portal names, report keys) is withheld. Add at least one term and run the bundle again.")
	default:
		redaction.IdentifyingWordsLoaded = true
		redaction.IdentifyingWordsPersonal = true
	}

	scrubLine := func(s string) string {
		if s == "" {
			return ""
		}
		if !screened {
			redaction.LinesWithheld++
			return supportUnscreened
		}
		cleaned := redact(s)
		if len(words.Found(cleaned)) > 0 {
			redaction.LinesWithheld++
			return doctorWithheld
		}
		if sponsorshipSlot(cleaned) {
			redaction.LinesWithheld++
			return doctorWithheld
		}
		return cleaned
	}
	scrubText := func(s string) string {
		if s == "" {
			return ""
		}
		if !screened {
			redaction.LinesWithheld++
			return supportUnscreened
		}
		lines := strings.Split(s, "\n")
		for i, line := range lines {
			lines[i] = scrubLine(line)
		}
		return strings.Join(lines, "\n")
	}

	if cfgSection.Error != "" {
		cfgSection.Error = scrubLine(cfgSection.Error)
	}

	runsSection := e.collectSupportRuns(at, runsLimit, scrubLine)
	failureSection := e.collectSupportFailure(at, scrubLine, scrubText)
	fillSection := collectSupportFillIssues(scrubLine, scrubText)

	return supportBundle{
		Version:     supportBundleVersion,
		GeneratedAt: at.Format(time.RFC3339),
		Environment: supportEnvInfo{
			CLIVersion: version,
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			GoVersion:  runtime.Version(),
		},
		Config:        cfgSection,
		Runs:          runsSection,
		LatestFailure: failureSection,
		FillIssues:    fillSection,
		Redaction:     redaction,
		Excluded:      append([]string(nil), supportExcludedCategories...),
	}
}

func (e *env) collectSupportConfig(out *config.Config) (supportConfigSection, bool) {
	if e.configPath == "" {
		return supportConfigSection{Status: "unavailable"}, false
	}
	if _, err := os.Lstat(e.configPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return supportConfigSection{Status: "unavailable"}, false
		}
		return supportConfigSection{Status: "invalid", Error: err.Error()}, false
	}
	cfg, err := e.loadConfig()
	if err != nil {
		return supportConfigSection{Status: "invalid", Error: err.Error()}, false
	}
	*out = cfg
	return supportConfigSection{
		Status:       "ok",
		Boards:       len(cfg.Watchlist),
		AllowedHosts: len(cfg.AllowedHosts),
	}, true
}

func (e *env) collectSupportRuns(at time.Time, limit int, scrubLine func(string) string) supportRunsSection {
	sec := supportRunsSection{Status: "unavailable", Limit: limit}
	if e.stateDir == "" {
		return sec
	}
	if _, err := os.Stat(e.stateDir); err != nil {
		return sec
	}

	files, more, lerr := listRunHistory(e.stateDir, limit)
	if lerr != nil {
		sec.Error = scrubLine(lerr.Error())
		return sec
	}
	sec.Unlisted = more

	seen := map[string]bool{}
	var rows []runRow
	var problems []runProblem
	for _, f := range files {
		seen[f.ID] = true
		if !f.Regular {
			problems = append(problems, runProblem{ID: f.ID, Error: "not a regular file"})
			continue
		}
		r, rerr := readHistoryRecord(runHistoryPath(e.stateDir, f.ID))
		if rerr != nil {
			problems = append(problems, runProblem{ID: f.ID, Error: scrubLine(oneLine(rerr.Error(), 300))})
			continue
		}
		if r == nil {
			continue
		}
		row := rowOf(f.ID, "history", *r, at)
		row.Error = scrubLine(row.Error)
		row.Trigger = scrubLine(row.Trigger)
		rows = append(rows, row)
	}

	last, lastErr := readRunRecord(e.stateDir)
	switch {
	case lastErr != nil:
		problems = append(problems, runProblem{ID: "latest", Error: scrubLine(oneLine(lastErr.Error(), 300))})
	case last != nil:
		id := runID(*last)
		if seen[id] {
			for i := range rows {
				if rows[i].ID == id {
					rows[i].Latest = true
				}
			}
		} else {
			row := rowOf(id, "last", *last, at)
			row.Latest = true
			row.Error = scrubLine(row.Error)
			row.Trigger = scrubLine(row.Trigger)
			rows = append(rows, row)
		}
	}

	if len(rows) == 0 && len(problems) == 0 {
		return sec
	}
	sortRows(rows)
	if len(rows) > limit {
		sec.Unlisted += len(rows) - limit
		rows = rows[:limit]
	}
	sec.Status = "ok"
	sec.Runs = rows
	sec.Problems = problems
	return sec
}

func (e *env) collectSupportFailure(at time.Time, scrubLine, scrubText func(string) string) supportFailureSection {
	if e.stateDir == "" {
		return supportFailureSection{Status: "unavailable"}
	}
	if _, err := os.Stat(e.stateDir); err != nil {
		return supportFailureSection{Status: "unavailable"}
	}
	ref, err := e.findRun("")
	if err != nil {
		if errors.Is(err, errNoRunRecorded) {
			return supportFailureSection{Status: "unavailable"}
		}
		return supportFailureSection{Status: "unavailable", Error: scrubLine(err.Error())}
	}
	rep := e.runReportOf(ref, at, false)
	return supportFailureSection{
		Status:         "ok",
		RunID:          ref.ID,
		HasFailures:    rep.HasFailures,
		Text:           scrubText(rep.Text),
		CutLines:       rep.CutLines,
		ShortenedLines: rep.ShortenedLines,
	}
}

func collectSupportFillIssues(scrubLine, scrubText func(string) string) supportFillSection {
	home, err := autofillHome()
	if err != nil {
		return supportFillSection{Status: "unavailable", Error: scrubLine(err.Error())}
	}
	paths := config.FillReportsPaths(home)
	log, err := fillissues.Read(paths)
	if err != nil {
		if errors.Is(err, fillissues.ErrNoFiles) {
			return supportFillSection{Status: "unavailable"}
		}
		return supportFillSection{Status: "unavailable", Error: scrubLine(err.Error())}
	}
	res := fillissues.Aggregate(log, fillissues.Options{Limit: supportFillIssuesLimit})
	sec := supportFillSection{
		Status:       "ok",
		Reports:      res.Reports,
		Lines:        res.Lines,
		Skipped:      res.Skipped,
		FirstAt:      res.FirstAt,
		LastAt:       res.LastAt,
		PortalsTotal: len(res.Portals),
	}
	for i, pt := range res.Portals {
		if i >= supportMaxPortals {
			break
		}
		sp := supportFillPortal{
			Portal:     scrubLine(pt.Portal),
			Reports:    pt.Reports,
			HostsTotal: len(pt.Hosts),
		}
		for j, h := range pt.Hosts {
			if j >= supportMaxHostsPerPortal {
				break
			}
			sh := supportFillHost{
				Host:         scrubLine(h.Host),
				Reports:      h.Reports,
				ScanProblems: h.ScanProblems,
				Dropped:      h.Dropped,
				RowsDropped:  h.RowsDropped,
			}
			sh.Exits, sh.ExitsOther = scrubKeyCounts(h.Exits, scrubText)
			sh.Triggers, sh.TriggersOther = scrubKeyCounts(h.Triggers, scrubText)
			sp.Hosts = append(sp.Hosts, sh)
		}
		sec.Portals = append(sec.Portals, sp)
	}
	return sec
}

// scrubKeyCounts keeps the supportMaxKeysPerHost most frequent keys of a fill
// report's exit or trigger counts. The keys are untrusted page text: each goes
// through the bundle's redactor, is cut to supportMaxKeyRunes on one line, and
// keys that collide after redaction are summed. The counts of the keys left out
// are returned as other, so a cap never reads as complete coverage.
func scrubKeyCounts(in map[string]int, scrub func(string) string) (map[string]int, int) {
	if len(in) == 0 {
		return nil, 0
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if c := cmp.Compare(in[b], in[a]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	out := make(map[string]int, min(len(keys), supportMaxKeysPerHost))
	other := 0
	for i, k := range keys {
		if i >= supportMaxKeysPerHost {
			other += in[k]
			continue
		}
		out[oneLine(scrub(k), supportMaxKeyRunes-1)] += in[k]
	}
	return out, other
}

func writeSupportBundleFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".vani-support-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
