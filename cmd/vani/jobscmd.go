package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobcategory"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// `vani jobs` is the browsing surface over what the pipeline retrieved, and
// the one writer of the user's marks (internal/marks). It reads the ledger
// with ledger.ReadSnapshot, so it works while a run or the daemon holds the
// ledger lock, and it never writes the ledger. With --json every reply is one
// JSON object on stdout ({"error"} on failure); the Mac app's Jobs tab is a
// client of exactly this contract (macos/Sources/VaniApplyKit/Jobs.swift).

const (
	defaultJobsLimit = 1000
	maxJobsLimit     = 5000
	maxQueryBytes    = 200
)

func (e *env) cmdJobs(args []string) error {
	if len(args) == 0 {
		return usagef("jobs: expected list, shortlist, stats, export, gaps, folders, show, find, ingest, mark, note, retriage, resume, cover or serve")
	}
	switch args[0] {
	case "list":
		return e.jobsList(args[1:])
	case "shortlist":
		return e.jobsShortlist(args[1:])
	case "export":
		return e.jobsExport(args[1:])
	case "stats":
		return e.jobsStatsCmd(args[1:])
	case "serve":
		return e.jobsServe(args[1:])
	case "folders", "categories":
		return e.jobsFolders(args[1:])
	case "show":
		return e.jobsShow(args[1:])
	case "mark":
		return e.jobsMark(args[1:])
	case "gaps":
		return e.jobsGapsCmd(args[1:])
	case "note":
		return e.jobsNote(args[1:])
	case "find":
		return e.jobsFind(args[1:])
	case "ingest":
		return e.jobsIngest(args[1:])
	case "retriage":
		return e.jobsRetriage(args[1:])
	case "resume":
		return e.jobsResume(args[1:])
	case "cover":
		return e.jobsCover(args[1:])
	}
	return usagef("jobs: unknown subcommand %q", args[0])
}

func (e *env) jobsList(args []string) error {
	fs := e.newFlags("jobs list")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	var o jobsOpts
	addSelectFlags(fs, &o)
	fs.StringVar(&o.Sort, "sort", "default", "default, priority, relevance, fresh, company or salary (top of the stated range in --currency)")
	limit := fs.Int("limit", defaultJobsLimit, fmt.Sprintf("at most this many jobs (1-%d)", maxJobsLimit))
	if err := parse(fs, args); err != nil {
		return err
	}
	var out jobview.List
	err := func() error {
		if *limit < 1 || *limit > maxJobsLimit {
			return usagef("jobs list: --limit must be 1-%d", maxJobsLimit)
		}
		o.pendingOK = true
		if err := o.check("jobs list", true); err != nil {
			return err
		}
		rd, in, err := e.jobsView(o.HalfLife)
		if err != nil {
			return err
		}
		snap, m := rd.snap, rd.m
		out = jobview.BuildList(snap, m, &o.Opts, in, in.info, listKeywords, *limit)
		out.Ledger, out.Records = filepath.Join(e.stateDir, "ledger"), len(snap.Records)
		out.Pending = jobview.PendingOf(snap, m, strings.ToLower(strings.TrimSpace(o.Query)))
		return in.facts.err()
	}()
	return e.reply(*asJSON, out, err, func() {
		for _, j := range out.Jobs {
			rank := "  -"
			if j.Rank != nil {
				rank = fmt.Sprintf("%3.0f", *j.Rank)
			}
			mark := markWord(j)
			if mark == "" {
				mark = "-"
			}
			age := "   ?"
			if j.AgeDays != nil {
				age = fmt.Sprintf("%3dd", *j.AgeDays)
			}
			pay := payNote(j, o.more.Currency)
			if pay != "" {
				pay = "  " + pay
			}
			// An untriaged posting has no priority: a dash, never 0.0.
			priority := fmt.Sprintf("%5.1f", j.Priority)
			if j.Untriaged {
				priority = "    -"
			}
			flag := ""
			if j.PrefilterDrop != "" {
				flag = "  (the prefilter would drop it)"
			}
			fmt.Fprintf(e.stdout, "%s  %s  %s  %-9s  %s: %s%s%s%s%s  [%s]\n", rank, priority, age, mark, j.Company, j.Title, pay, whereText(j), flag+sameNote(j), formFlag(j), j.Key)
		}
		fmt.Fprintf(e.stdout, "%s: %d of %d shown\n", out.View, out.Shown, out.Total)
		e.printPending(out.Pending, out.Query)
		if out.Insight.Warning != "" {
			fmt.Fprintf(e.stdout, "note: %s\n", out.Insight.Warning)
		}
	})
}

// jobsStatsCmd aggregates the same selection `jobs list` would show, for the
// app's Insights charts: distributions, not rows, so the app need not fetch
// every job to draw them.
func (e *env) jobsStatsCmd(args []string) error {
	fs := e.newFlags("jobs stats")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	var o jobsOpts
	addSelectFlags(fs, &o)
	if err := parse(fs, args); err != nil {
		return err
	}
	var out jobview.Stats
	err := func() error {
		if err := o.check("jobs stats", false); err != nil {
			return err
		}
		rd, in, err := e.jobsView(o.HalfLife)
		if err != nil {
			return err
		}
		snap, m := rd.snap, rd.m
		out = jobview.StatsFor(snap, m, &o.Opts, in, in.info, in.target, o.more.Currency)
		out.View, out.Query, out.Torn = o.View, o.Query, snap.Torn
		out.Ledger, out.Records = filepath.Join(e.stateDir, "ledger"), len(snap.Records)
		out.Pending = jobview.PendingOf(snap, m, strings.ToLower(strings.TrimSpace(o.Query)))
		return in.facts.err()
	}()
	return e.reply(*asJSON, out, err, func() {
		fmt.Fprintf(e.stdout, "%s: %d jobs\n", out.View, out.Total)
		e.printPending(out.Pending, out.Query)
		_, _ = fmt.Fprint(e.stdout, "role fit:")
		for _, v := range roleFitOrder {
			fmt.Fprintf(e.stdout, " %s %d,", v, out.Fit[v])
		}
		fmt.Fprintf(e.stdout, " none %d\nage:", out.Fit["none"])
		for _, b := range out.Age {
			fmt.Fprintf(e.stdout, " %s %d,", b.Label, b.Posted+b.Seen)
		}
		fmt.Fprintf(e.stdout, " (board-dated %d, first-seen %d)\n", out.FreshSource["posted"], out.FreshSource["seen"])
		fmt.Fprintf(e.stdout, "where: remote %d,%s\n", out.RemoteListed, stateLine(out.State))
		fmt.Fprintf(e.stdout, "country:%s\n", stateLine(out.Country))
		s := out.Salary
		fmt.Fprintf(e.stdout, "pay (%s, middle of range):", s.Currency)
		for _, b := range s.Buckets {
			fmt.Fprintf(e.stdout, " %s %d,", b.Label, b.N)
		}
		fmt.Fprintf(e.stdout, " median %s (stated %d, other currency %d, none %d)\nkeywords:", jobinsight.ShortMoney(s.Median), s.Listed, s.Other, s.Unlisted)
		for _, k := range out.Keywords {
			fmt.Fprintf(e.stdout, " %s %d,", k.Term, k.N)
		}
		fmt.Fprintln(e.stdout)
		if out.Insight.Warning != "" {
			fmt.Fprintf(e.stdout, "note: %s\n", out.Insight.Warning)
		}
	})
}

type jobFolderItem struct {
	Category string `json:"category"`
	Label    string `json:"label"`
	Count    int    `json:"count"`
}

type jobsFoldersJSON struct {
	View    string          `json:"view"`
	Total   int             `json:"total"`
	Folders []jobFolderItem `json:"folders"`
	Ledger  string          `json:"ledger"`
	Records int             `json:"records"`
}

func (e *env) jobsFolders(args []string) error {
	fs := e.newFlags("jobs folders")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	view := fs.String("view", "new", "view to count: "+strings.Join(jobview.Views, ", "))
	if err := parse(fs, args); err != nil {
		return err
	}
	var out jobsFoldersJSON
	err := func() error {
		if !slices.Contains(jobview.Views, *view) {
			return usagef("jobs folders: --view %q must be one of %s", *view, strings.Join(jobview.Views, ", "))
		}
		snap, m, err := e.jobsState()
		if err != nil {
			return err
		}
		counts := map[string]int{}
		total := 0
		for _, r := range snap.Records {
			entry := m[r.Key]
			if !jobview.InView(*view, r, entry.Mark) {
				continue
			}
			total++
			j := jobview.ToJob(r, entry)
			cat := j.Category
			if cat == "" {
				cat = "none"
			}
			counts[cat]++
		}
		var items []jobFolderItem
		for _, opt := range jobcategory.Options {
			items = append(items, jobFolderItem{
				Category: opt.Value,
				Label:    opt.Label,
				Count:    counts[opt.Value],
			})
		}
		items = append(items, jobFolderItem{
			Category: "none",
			Label:    "Uncategorized",
			Count:    counts["none"],
		})
		out = jobsFoldersJSON{
			View:    *view,
			Total:   total,
			Folders: items,
			Ledger:  filepath.Join(e.stateDir, "ledger"),
			Records: len(snap.Records),
		}
		return nil
	}()
	return e.reply(*asJSON, out, err, func() {
		fmt.Fprintf(e.stdout, "%s: %d roles across category folders\n", out.View, out.Total)
		for _, f := range out.Folders {
			fmt.Fprintf(e.stdout, "  %-30s  %-28s  %d\n", f.Category, f.Label, f.Count)
		}
	})
}

func (e *env) jobsShow(args []string) error {
	fs := e.newFlags("jobs show")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	if err := parsePositional(fs, args); err != nil {
		return err
	}
	var out jobview.Job
	err := func() error {
		if fs.NArg() != 1 {
			return usagef("jobs show: expected one posting key")
		}
		k, err := checkJobKey(fs.Arg(0))
		if err != nil {
			return err
		}
		j, _, ok, err := e.showJob(k)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("jobs show: no posting %q in the ledger", k)
		}
		out = j
		return nil
	}()
	return e.reply(*asJSON, out, err, func() {
		fmt.Fprintf(e.stdout, "%s at %s\n%s\n", out.Title, out.Company, out.URL)
		for _, line := range []string{sourceLine(out.Key), dupCandidateLine(out), out.ApplyFormNote, jobview.SponsorshipLine(out)} {
			if line != "" {
				fmt.Fprintln(e.stdout, line)
			}
		}
		fmt.Fprintf(e.stdout, "\n%s\n", out.Description)
	})
}

func dupCandidateLine(j jobview.Job) string {
	if j.DupCandidateOf == "" {
		return ""
	}
	line := "Possible duplicate of " + j.DupCandidateOf
	var parts []string
	if j.DupCosine != nil {
		parts = append(parts, fmt.Sprintf("cosine %.3f", *j.DupCosine))
	}
	if j.DupVeto != "" {
		parts = append(parts, "veto: "+j.DupVeto)
	}
	if len(parts) > 0 {
		line += " (" + strings.Join(parts, ", ") + ")"
	}
	return line
}

// sourceLine is "Source: Dice. <its note>" for a job board's posting
// (posting.SourceOf), else "".
func sourceLine(k posting.Key) string {
	src := posting.SourceOf(k)
	if src.Name == "" {
		return ""
	}
	if src.Note == "" {
		return "Source: " + src.Name
	}
	return "Source: " + src.Name + ". " + src.Note
}

// showJob is what `jobs show` reports for k: the enriched job (keywords, scores,
// resume summary, the cleaned description) and the ledger record it came from;
// ok is false when the ledger has no such posting. `jobs resume show` reads the
// same data, so the two never describe a posting differently.
func (e *env) showJob(k posting.Key) (j jobview.Job, r ledger.Record, ok bool, err error) {
	snap, m, err := e.jobsStateFor(rowScope(func(ledger.Snapshot) (posting.Key, bool) { return k, true }))
	if err != nil {
		return jobview.Job{}, ledger.Record{}, false, err
	}
	r, ok, err = rowRecord(snap, k)
	if err != nil || !ok {
		return jobview.Job{}, ledger.Record{}, false, err
	}
	in, err := e.newRowInsight(snap, m, r)
	if err != nil {
		return jobview.Job{}, ledger.Record{}, false, err
	}
	j = jobview.ToJob(r, m[k])
	in.Enrich(&j, r, showKeywords)
	j.Description = jobview.CleanText(r.Posting.Description, jobview.DescRunes, true)
	if r.Posting.Form.Usable() {
		j.ApplyForm = r.Posting.Form
	}
	return j, r, true, nil
}

func (e *env) jobsMark(args []string) error {
	fs := e.newFlags("jobs mark")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	if err := parsePositional(fs, args); err != nil {
		return err
	}
	var out jobview.Job
	err := func() error {
		if fs.NArg() != 2 {
			return usagef("jobs mark: expected a posting key and saved, applied, hidden, clear, %s or unstage", stageNames())
		}
		mark := marks.Mark(fs.Arg(1))
		stage := marks.Stage(fs.Arg(1)) // a stage of an applied job; "unstage" sets it back to applied
		isStage := stage != marks.StageNone && stage.Valid()
		if fs.Arg(1) == "unstage" {
			stage, isStage = marks.StageNone, true
		}
		if fs.Arg(1) == "clear" {
			mark = marks.None
		} else if !isStage && (mark == marks.None || !mark.Valid()) {
			return usagef("jobs mark: %q is not saved, applied, hidden, clear, %s or unstage", fs.Arg(1), stageNames())
		}
		return e.jobsWrite(fs.Arg(0), &out, func(dir string, k posting.Key) (marks.Entry, error) {
			if isStage {
				return marks.SetStage(dir, k, stage, now())
			}
			if mark == marks.Applied {
				return e.markApplied(dir, k) // also records the resume version that was sent
			}
			return marks.SetMark(dir, k, mark, now())
		})
	}()
	return e.reply(*asJSON, out, err, func() {
		fmt.Fprintf(e.stdout, "%s: %s\n", out.Key, orDash(markWord(out)))
	})
}

func (e *env) jobsNote(args []string) error {
	fs := e.newFlags("jobs note")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	if err := parsePositional(fs, args); err != nil {
		return err
	}
	var out jobview.Job
	err := func() error {
		if fs.NArg() != 2 {
			return usagef(`jobs note: expected a posting key and the note ("" clears it)`)
		}
		note := strings.TrimSpace(fs.Arg(1))
		return e.jobsWrite(fs.Arg(0), &out, func(dir string, k posting.Key) (marks.Entry, error) {
			return marks.SetNote(dir, k, note, now())
		})
	}()
	return e.reply(*asJSON, out, err, func() {
		fmt.Fprintf(e.stdout, "%s: note %s\n", out.Key, map[bool]string{true: "saved", false: "cleared"}[out.Note != ""])
	})
}

// jobsWriteBeforeCommit is a test hook called right before jobsWrite commits
// to writing marks, so a serve deadline test can hold a request past its
// deadline and verify nothing is written.
var jobsWriteBeforeCommit func()

// jobsWrite checks the key names a posting the ledger has, applies set, and
// fills out with the updated job. Marking a posting Vani never saw is refused:
// a typo must not become an orphan entry.
func (e *env) jobsWrite(raw string, out *jobview.Job, set func(string, posting.Key) (marks.Entry, error)) error {
	k, err := checkJobKey(raw)
	if err != nil {
		return err
	}
	rd, snap, _, release, err := e.jobsReader()
	if err != nil {
		return err
	}
	defer release()
	if keep := rowScope(func(ledger.Snapshot) (posting.Key, bool) { return k, true })(snap); keep != nil {
		if err := rd.Hydrate(snap.Records, keep); err != nil {
			return fmt.Errorf("jobs: read the ledger: %w", err)
		}
	}
	r, ok, err := rowRecord(snap, k)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("jobs: no posting %q in the ledger", k)
	}
	if jobsWriteBeforeCommit != nil {
		jobsWriteBeforeCommit()
	}
	if e.commit != nil && !e.commit() {
		return errors.New("jobs: the request was answered before the change was written (it took too long); nothing written")
	}
	entry, err := set(marks.Dir(e.stateDir), k)
	if err != nil {
		return err
	}
	// The insight is built from the marks as written, the same ones `jobs list`
	// reads, so the priority reported here (company factor included) is the one
	// the list shows for this job.
	m, err := marks.Read(marks.Dir(e.stateDir))
	if err != nil {
		return fmt.Errorf("jobs: read marks: %w", err)
	}
	in, err := e.newRowInsight(snap, m, r)
	if err != nil {
		return err
	}
	*out = jobview.ToJob(r, entry)
	in.Enrich(out, r, showKeywords)
	return nil
}

func checkJobKey(raw string) (posting.Key, error) {
	k := posting.Key(raw)
	if err := marks.CheckKey(k); err != nil {
		return "", usagef("jobs: %v", err)
	}
	return k, nil
}

func (e *env) jobsState() (ledger.Snapshot, map[posting.Key]marks.Entry, error) {
	return e.jobsStateFor(nil)
}

// jobsCheckpointAfter is how many bytes of events a jobs read folds before it
// saves a new checkpoint: a few runs' worth, so the next read replays little
// and a save (a few hundred ms at 60k postings) is rare. A variable only so a
// test can lower it.
var jobsCheckpointAfter int64 = 8 << 20

// jobsReaderOptions is where the jobs views keep their ledger checkpoint:
// beside the ledger directory (which only its lock holder writes), saved by
// whichever read folded at least jobsCheckpointAfter bytes.
func (e *env) jobsReaderOptions() ledger.ReaderOptions {
	if e.noCheckpoint {
		return ledger.ReaderOptions{} // a read that must write nothing keeps no checkpoint
	}
	return ledger.ReaderOptions{Checkpoint: filepath.Join(e.stateDir, "readmodel", "ledger.ckpt"), SaveAfter: jobsCheckpointAfter}
}

// readOnlyLedgerOptions loads the shared ledger checkpoint when valid without
// ever saving one (SaveAfter: 0), for one-shot commands that must stay
// read-only with respect to readmodel/ledger.ckpt.
func readOnlyLedgerOptions(stateDir string) ledger.ReaderOptions {
	return ledger.ReaderOptions{Checkpoint: filepath.Join(stateDir, "readmodel", "ledger.ckpt")}
}

// readLedgerScopedWithOptions is ledger.ReadSnapshotScopedWithOptions; a
// variable so a test can observe the ReaderOptions passed by one-shot callers.
var readLedgerScopedWithOptions = ledger.ReadSnapshotScopedWithOptions

// readLedgerScoped folds the ledger in stateDir using readOnlyLedgerOptions
// and hydrates only the records scope keeps. Nothing is written to disk.
func (e *env) readLedgerScoped(scope func(ledger.Snapshot) func(ledger.Record) bool) (ledger.Snapshot, error) {
	return readLedgerScopedWithOptions(filepath.Join(e.stateDir, "ledger"), readOnlyLedgerOptions(e.stateDir), scope)
}

// jobsTextScope keeps the description of every record a jobs view can read
// the text of: any not closed, dropped or a duplicate (the views list the kept
// statuses, the pending view the live ones), and every marked one. Nothing in
// the views reads the text of an unmarked closed, dropped or duplicate posting.
func jobsTextScope(m map[posting.Key]marks.Entry) func(ledger.Record) bool {
	return func(r ledger.Record) bool {
		if scopeReadsMark(r.Status) {
			return m[r.Key].Mark != marks.None
		}
		return true
	}
}

// scopeReadsMark is whether jobsTextScope reads a record's mark: only for a
// closed, dropped or duplicate posting does a mark bring its text in.
func scopeReadsMark(s posting.Status) bool {
	switch s {
	case posting.Dead, posting.Dropped, posting.Duplicate:
		return true
	}
	return false
}

// rowScope is the ledger.ReadSnapshotScoped scope for enriching one row: the
// record pick names and every record of its company are read whole (what
// newRowInsight learns from); every other record keeps its description out
// (BodyEvicted) and is read only for rank context (NewRankContext) and URL
// matching, which read no description. A nil pick result, or a key the ledger
// lacks, loads nothing. A row with no company loads every record, as
// newRowInsight then learns from all of them.
func rowScope(pick func(ledger.Snapshot) (posting.Key, bool)) func(ledger.Snapshot) func(ledger.Record) bool {
	return func(lean ledger.Snapshot) func(ledger.Record) bool {
		k, ok := pick(lean)
		if !ok {
			return nil
		}
		r, ok := findRecord(lean, k)
		if !ok {
			return nil
		}
		co := companyKey(r.Posting.Company)
		return func(x ledger.Record) bool { return co == "" || companyKey(x.Posting.Company) == co }
	}
}

// rowRecord is findRecord for a snapshot read with rowScope: a row whose body
// was left out is an error, never a record with an empty description.
func rowRecord(snap ledger.Snapshot, k posting.Key) (ledger.Record, bool, error) {
	r, ok := findRecord(snap, k)
	if ok && r.BodyEvicted {
		return ledger.Record{}, false, fmt.Errorf("jobs: %s: the posting text was not read", k)
	}
	return r, ok, nil
}

// jobsStateFor is jobsState reading the ledger with scope (nil: jobsTextScope,
// every record a jobs view reads the text of). It folds through a
// ledger.Reader from the jobs checkpoint, so a read pays only for the events
// appended since one was saved, and loads only the descriptions scope keeps.
// Records left bodiless are matched against the exclusion rules only when no
// rule reads descriptions (hideExcluded).
func (e *env) jobsStateFor(scope func(ledger.Snapshot) func(ledger.Record) bool) (ledger.Snapshot, map[posting.Key]marks.Entry, error) {
	rd, snap, _, release, err := e.jobsReader()
	if err != nil {
		return ledger.Snapshot{}, nil, err
	}
	defer release()
	m, err := marks.Read(marks.Dir(e.stateDir))
	if err != nil {
		return ledger.Snapshot{}, nil, fmt.Errorf("jobs: read marks: %w", err)
	}
	keep := jobsTextScope(m)
	if scope != nil {
		keep = scope(snap)
	}
	if keep != nil {
		if err := rd.Hydrate(snap.Records, keep); err != nil {
			return ledger.Snapshot{}, nil, fmt.Errorf("jobs: read the ledger: %w", err)
		}
	}
	// Listing jobs needs no config; when there is one, its exclusions hide now
	// what the next run will drop.
	if cfg, err := e.loadConfig(); err == nil {
		hideExcluded(snap.Records, m, cfg.Exclude)
	}
	return snap, m, nil
}

// hideExcluded shows each unmarked posting x matches as dropped, as the next
// run's exclusion pass (pipeline.ApplyExclusions) will record it. It changes
// the read snapshot only.
func hideExcluded(recs []ledger.Record, m map[posting.Key]marks.Entry, x config.Exclude) {
	if x.Empty() {
		return
	}
	needsText := x.ReadsDescriptions() // else a bodiless record matches as it would whole
	for i, r := range recs {
		if (r.BodyEvicted && needsText) || m[r.Key].Mark != marks.None || !jobview.KeptStatus(r.Status) {
			continue
		}
		if _, ok := x.Match(r.Posting); ok {
			recs[i].Status = posting.Dropped
		}
	}
}

func findRecord(snap ledger.Snapshot, k posting.Key) (ledger.Record, bool) {
	i := sort.Search(len(snap.Records), func(i int) bool { return snap.Records[i].Key >= k })
	if i < len(snap.Records) && snap.Records[i].Key == k {
		return snap.Records[i], true
	}
	return ledger.Record{}, false
}

// roleFitOrder ranks triage's role_fit labels (jdtriage's fixture) for
// display: unscored postings sort by how well triage said they fit. Display
// order only; no engine rule reads it.
var roleFitOrder = []string{"strong_fit", "partial_fit", "adjacent", "mismatch_seniority", "mismatch_domain"}

// markWord is what a text listing shows for a job's mark: the stage of an
// applied job that has one (the mark itself stays applied), else the mark.
func markWord(j jobview.Job) string {
	if j.Stage != marks.StageNone {
		return string(j.Stage)
	}
	return string(j.Mark)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
