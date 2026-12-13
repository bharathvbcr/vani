package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobfacts"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// `vani jobs find --url URL` answers "which tracked posting is this page?" for
// the browser extension, which offers to mark that job Applied. It only reads:
// the mark itself is `jobs mark`, behind the user's click. The URL is page
// text and untrusted; it is parsed (internal/joburl), compared and never
// fetched. Pages are matched on scheme, host and path (plus the few query
// parameters that name a job, joburl.IDParams) against each posting's url and
// apply_url. When nothing matches exactly, an application sub-page
// (/apply, /application) is matched to the posting it belongs to, and then a
// Workday page is matched across its routes (joburl.WorkdayPosting).

// Which stored link a page matched.
const (
	matchedURL      = "url"
	matchedApplyURL = "apply_url"
	matchedBase     = "base" // an application sub-page of the posting's link
	// matchedPosting: another route to the same Workday posting (locale, location,
	// /details, apply pages) than the stored link.
	matchedPosting = "posting"
)

// jobRef is the slice of a job the extension needs to ask its question.
type jobRef struct {
	Key       posting.Key    `json:"key"`
	Company   string         `json:"company"`
	Title     string         `json:"title"`
	Status    posting.Status `json:"status"`
	Closed    bool           `json:"closed,omitempty"`
	Mark      marks.Mark     `json:"mark,omitempty"`
	MatchedOn string         `json:"matched_on"` // url, apply_url or base
	// Row is the versioned contract (internal/jobview): Vani's own relevance,
	// priority and fit label for this posting, for the extension to show.
	Row *jobview.Row `json:"row,omitempty"`
	// RepeatApply warns, before the person applies, that they already applied to
	// other postings at this company lately (internal/samecompany). Additive: an
	// older extension ignores it. A note only: nothing is blocked.
	RepeatApply *jobview.RepeatApplyNote `json:"repeat_apply,omitempty"`
	// ApplyFormNote is one line about the posting's application form
	// (jobview.ApplyFormNote), sent only when the form has a flagged question
	// (a form not read, or one with nothing flagged, says nothing on a page).
	// Additive like RepeatApply: an older extension ignores it, and nothing is
	// blocked.
	ApplyFormNote string `json:"apply_form_note,omitempty"`
}

type jobFindJSON struct {
	// URL is the page as compared: scheme, host, path and job-naming parameters.
	URL string `json:"url"`
	// Matches counts every record the URL names, duplicates included.
	Matches int `json:"matches"`
	// Ambiguous: more than one posting claims the URL, so none is offered.
	Ambiguous bool    `json:"ambiguous,omitempty"`
	Job       *jobRef `json:"job,omitempty"`
	// PostingKey is set by --legacy-workday when the ledger holds exactly one
	// Workday posting matching the queried legacy key.
	PostingKey string `json:"posting_key,omitempty"`
	Torn       bool   `json:"torn,omitempty"`
	// Ledger and Records say which state was searched, so a no-match from the
	// wrong state folder is not mistaken for "not a tracked job".
	Ledger  string `json:"ledger"`
	Records int    `json:"records"`
}

func (e *env) jobsFind(args []string) error {
	fs := e.newFlags("jobs find")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	rawURL := fs.String("url", "", "the page URL (http or https, at most 2048 bytes)")
	fresh := fs.Bool("fresh", false, "read the ledger as it is now: under jobs serve, refresh the find view before matching, whatever its age (a find run once always does)")
	legacyWorkday := fs.Bool("legacy-workday", false, "resolve a pre-#366 Workday legacy posting key against ledger Workday postings")
	if err := parse(fs, args); err != nil {
		return err
	}
	var out jobFindJSON
	err := func() error {
		if fs.NArg() != 0 {
			return usagef("jobs find: unexpected argument")
		}
		page, err := joburl.Normalize(*rawURL)
		if err != nil {
			return usagef("jobs find: --url: %v", err)
		}
		if *legacyWorkday {
			var v findView
			if e.resident != nil {
				v, err = e.resident.findViewSnapshot(*fresh)
			} else {
				v, err = e.findViewOnce()
			}
			if err != nil {
				return err
			}
			out = matchLegacyWorkday(v.recs, v.torn, page)
			out.Ledger, out.Records = filepath.Join(e.stateDir, "ledger"), len(v.recs)
			return nil
		}
		m, err := marks.Read(marks.Dir(e.stateDir))
		if err != nil {
			return fmt.Errorf("jobs: read marks: %w", err)
		}
		var v findView
		var rows []ledger.Record
		var tf *textFacts
		cfg := e.loadConfig
		if e.resident != nil {
			// The exclusions decide which descriptions the match reads, so
			// the config is read first; a find that matches nothing warns of
			// nothing, as one run once does not read it.
			c, old, cfgErr := e.resident.config(e.configPath)
			cfg = func() (config.Config, error) {
				// A server answers many finds: it says a deprecated key once,
				// and again only when the set changes, not on every page.
				e.warnDeprecatedOnceAs(e.resident, old)
				return c, cfgErr
			}
			v, out, rows, tf, err = e.resident.find(page, m, cfgErr == nil && c.Exclude.ReadsDescriptions(), *fresh)
		} else {
			v, out, rows, err = e.findOnce(page)
		}
		if err != nil {
			return err
		}
		return e.finishFind(v, &out, rows, m, tf, cfg)
	}()
	return e.reply(*asJSON, out, err, func() {
		switch {
		case out.Job != nil:
			fmt.Fprintf(e.stdout, "%s: %s at %s (%s)\n", out.Job.Key, out.Job.Title, out.Job.Company, orDash(string(out.Job.Mark)))
		case out.PostingKey != "":
			fmt.Fprintf(e.stdout, "%s -> %s\n", out.URL, out.PostingKey)
		case out.Ambiguous:
			fmt.Fprintf(e.stdout, "%d postings share %s\n", out.Matches, out.URL)
		default:
			fmt.Fprintf(e.stdout, "no posting at %s\n", out.URL)
		}
	})
}

// findView is what one find reads: one generation of the ledger's records as
// folded (sorted by key, descriptions left out, and never changed by a find:
// under `vani jobs serve` every find of the generation shares them), and their
// link index.
type findView struct {
	recs []ledger.Record
	torn bool
	ix   *linkIndex
	// gen is the resident Reader's generation recs were taken at; 0 without one.
	gen uint64
	// at is when the Reader was last found at the events file's end with
	// these records (a find view's age is from it); zero without a resident.
	at time.Time
}

func newFindView(snap ledger.Snapshot, gen uint64) findView {
	return findView{recs: snap.Records, torn: snap.Torn, ix: newLinkIndex(snap.Records), gen: gen}
}

// findOnce is the read of a find run once: a Reader of its own, from the jobs
// checkpoint, and an index built for this one page.
//
// It never saves the checkpoint (SaveAfter 0), however far the ledger has
// grown past it: find is a read the browser extension makes on page loads,
// and a save costs most of a second and about a gigabyte more on a large
// ledger, which pushed lookups past the extension's limit. The views (list,
// show, mark...) still save it, and a find only replays the events since.
func (e *env) findViewOnce() (findView, error) {
	opts := e.jobsReaderOptions()
	opts.SaveAfter = 0
	rd, err := ledger.OpenReader(filepath.Join(e.stateDir, "ledger"), opts)
	if err != nil {
		return findView{}, fmt.Errorf("jobs: read the ledger: %w", err)
	}
	defer rd.Close()
	snap := rd.Snapshot()
	return findView{recs: snap.Records, torn: snap.Torn}, nil
}

func (e *env) findOnce(page string) (findView, jobFindJSON, []ledger.Record, error) {
	opts := e.jobsReaderOptions()
	opts.SaveAfter = 0
	rd, err := ledger.OpenReader(filepath.Join(e.stateDir, "ledger"), opts)
	if err != nil {
		return findView{}, jobFindJSON{}, nil, fmt.Errorf("jobs: read the ledger: %w", err)
	}
	defer rd.Close()
	v := newFindView(rd.Snapshot(), 0)
	out, rows, _, err := v.match(rd, page, nil, nil, false)
	return v, out, rows, err
}

// match is the part of a find that reads the ledger: the page matched against
// v, and, when one posting claims it, a copy of the records of its company
// (every record when it names none, as newRowInsight then learns from all of
// them), for finishFind to apply the exclusions to and learn the keywords
// from. Without a facts store each is read whole (its description read back
// from rd). With one (a find under `vani jobs serve`) their facts come from
// the store, which derives and keeps them for records it has none current
// for, and only those are read whole, or every one with wholeText (the
// exclusions read descriptions), as listFacts reads a view: the records of
// its text scope under the marks m (jobsTextScope), which are all the row's
// insight learns from. v's records are
// never written: a view is shared by every find of its generation. (Their
// Annotations maps are the Reader's sorted copy, which no later fold writes
// into, so the copies may share them.)
func (v findView) match(rd *ledger.Reader, page string, store *jobfacts.Store, m map[posting.Key]marks.Entry, wholeText bool) (jobFindJSON, []ledger.Record, *textFacts, error) {
	out := v.ix.matchPage(v.recs, v.torn, nil, page)
	if out.Job == nil {
		return out, nil, nil, nil
	}
	r, ok := findRecord(ledger.Snapshot{Records: v.recs}, out.Job.Key)
	if !ok {
		return out, nil, nil, nil
	}
	var rows []ledger.Record
	if co := companyKey(r.Posting.Company); co != "" {
		for _, i := range v.ix.company[co] {
			rows = append(rows, v.recs[i])
		}
	} else {
		rows = slices.Clone(v.recs)
	}
	all := func(ledger.Record) bool { return true }
	if store == nil {
		if err := rd.Hydrate(rows, all); err != nil {
			return jobFindJSON{}, nil, nil, fmt.Errorf("jobs: read the ledger: %w", err)
		}
		return out, rows, nil, nil
	}
	voc, err := jobinsight.Default()
	if err != nil {
		return jobFindJSON{}, nil, nil, err
	}
	tf := &textFacts{m: make(map[posting.Key]jobfacts.Facts, len(rows)), Store: store.Info(), Saved: "skipped: a find saves no facts"}
	// Only the text scope: a fact filed for a record outside it (the matched
	// row, when it is closed or dropped) would be pruned by the next view, and
	// would void the views' kept facts (readKeep) each time a find put it back.
	if _, err := fileFacts(rd, store, voc, rows, jobsTextScope(m), wholeText, tf); err != nil {
		return jobFindJSON{}, nil, nil, err
	}
	// The row itself is read whole whatever its facts, as one run once reads
	// it (rowRecord refuses a row without its text); outside the text scope its
	// keywords are then read from that text.
	if err := rd.Hydrate(rows, func(x ledger.Record) bool { return x.Key == r.Key }); err != nil {
		return jobFindJSON{}, nil, nil, fmt.Errorf("jobs: read the ledger: %w", err)
	}
	return out, rows, tf, nil
}

// finishFind completes out, v's match, with the marks m, the config's
// exclusions and the matched row: rows (from match, sorted by key) are the
// row's company, read whole, which the exclusions are applied to and the
// row's keywords learned from; every other record is read only for the rank
// context and the company-history groups, which read no description and no
// status. Under `vani jobs serve` the resident's kept lookups and groups serve
// the insight, and tf (from match) the row company's facts. cfg reads the
// config, only once a posting matched.
func (e *env) finishFind(v findView, out *jobFindJSON, rows []ledger.Record, m map[posting.Key]marks.Entry, tf *textFacts, cfg func() (config.Config, error)) error {
	out.Ledger, out.Records = filepath.Join(e.stateDir, "ledger"), len(v.recs)
	if out.Job == nil {
		return nil
	}
	c, cfgErr := cfg()
	if cfgErr == nil {
		hideExcluded(rows, m, c.Exclude)
	}
	r, ok, err := rowRecord(ledger.Snapshot{Records: rows}, out.Job.Key)
	if err != nil || !ok {
		return err
	}
	in, err := newInsightWith(c, cfgErr, e.stateDir, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: v.recs, Torn: v.torn}, rows,
		m, companyKey(r.Posting.Company), tf, e.resident, v.gen)
	if err != nil {
		return err
	}
	j := jobview.ToJob(r, m[r.Key])
	in.Enrich(&j, r, 0)
	// As a view fails on it: a record asked about with neither text nor facts
	// would be answered as if its description were empty.
	if err := tf.err(); err != nil {
		return err
	}
	ref := newJobRef(j, out.Job.MatchedOn)
	ref.Row = j.Row
	ref.RepeatApply = j.RepeatApply
	out.Job = ref
	return nil
}

// newJobRef is the reply's view of j, matched on the named link.
func newJobRef(j jobview.Job, on string) *jobRef {
	ref := &jobRef{Key: j.Key, Company: j.Company, Title: j.Title, Status: j.Status, Closed: j.Closed, Mark: j.Mark, MatchedOn: on}
	if len(j.ApplyFlags) > 0 {
		ref.ApplyFormNote = j.ApplyFormNote
	}
	return ref
}

// keptConfig is the config a find under `vani jobs serve` read last, under
// the file's bytes it was read from.
type keptConfig struct {
	path string
	data []byte
	cfg  config.Config
	old  []string
	err  error
}

// configKeyMax bounds the bytes a find reads to compare the config with the
// one it kept, and parses itself (parseConfig). It is below the config's own
// size limit (config.Load refuses a larger file; a test pins the order), so a
// config read here is never one the command would refuse for its size. A
// larger file is read by readConfig on every find and never kept.
const configKeyMax = 512 << 10

// config is readConfig(path) for a find under `vani jobs serve`: the config
// read last while the file still holds the bytes it was read from, else
// parsed and validated again from the bytes just read, and kept. One read of
// the file is both the key and what is parsed, so a config is never kept
// under bytes it was not read from. Comparing the bytes costs that read per
// find (about 27 µs for a 150 KB config, measured alone; an unmatched find
// takes 0.4 to 0.6 ms, and interleaved runs could not tell the two keys
// apart), and sees every edit, a replacement that keeps the size and the
// modification time too. One config is kept (the server reads one path). A
// file that cannot be read here (missing, not a regular file, larger than
// configKeyMax) is read by readConfig on every find, so its error is the
// command's own. A refused config is kept too: its error is the answer until
// the file changes. Callers only read the config they get: its slices and
// maps are shared between finds.
func (r *jobsResident) config(path string) (config.Config, []string, error) {
	data, ok := configBytes(path)
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	if !ok {
		r.configReads++
		r.cfg = nil
		return readConfig(path)
	}
	if k := r.cfg; k != nil && k.path == path && bytes.Equal(k.data, data) {
		return k.cfg, k.old, k.err
	}
	r.configReads++
	cfg, old, err := parseConfig(data)
	r.cfg = &keptConfig{path: path, data: data, cfg: cfg, old: old, err: err}
	return cfg, old, err
}

// configBytes is the content of the regular file at path, false when it
// cannot be read or holds more than configKeyMax bytes. It opens no FIFO or
// device: a FIFO's open would wait for a writer.
func configBytes(path string) ([]byte, bool) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	f, err := atomicfile.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, configKeyMax+1))
	if err != nil || len(data) > configKeyMax {
		return nil, false
	}
	return data, true
}
