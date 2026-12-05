package main

import (
	"fmt"
	"path/filepath"
	"slices"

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
	Torn      bool    `json:"torn,omitempty"`
	// Ledger and Records say which state was searched, so a no-match from the
	// wrong state folder is not mistaken for "not a tracked job".
	Ledger  string `json:"ledger"`
	Records int    `json:"records"`
}

func (e *env) jobsFind(args []string) error {
	fs := e.newFlags("jobs find")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	rawURL := fs.String("url", "", "the page URL (http or https, at most 2048 bytes)")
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
		var v findView
		var rows []ledger.Record
		if e.resident != nil {
			v, out, rows, err = e.resident.find(page)
		} else {
			v, out, rows, err = e.findOnce(page)
		}
		if err != nil {
			return err
		}
		return e.finishFind(v, &out, rows)
	}()
	return e.reply(*asJSON, out, err, func() {
		switch {
		case out.Job != nil:
			fmt.Fprintf(e.stdout, "%s: %s at %s (%s)\n", out.Job.Key, out.Job.Title, out.Job.Company, orDash(string(out.Job.Mark)))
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
func (e *env) findOnce(page string) (findView, jobFindJSON, []ledger.Record, error) {
	opts := e.jobsReaderOptions()
	opts.SaveAfter = 0
	rd, err := ledger.OpenReader(filepath.Join(e.stateDir, "ledger"), opts)
	if err != nil {
		return findView{}, jobFindJSON{}, nil, fmt.Errorf("jobs: read the ledger: %w", err)
	}
	defer rd.Close()
	v := newFindView(rd.Snapshot(), 0)
	out, rows, err := v.match(rd, page)
	return v, out, rows, err
}

// match is the part of a find that reads the ledger: the page matched against
// v, and, when one posting claims it, a copy of the records of its company
// (every record when it names none, as newRowInsight then learns from all of
// them) with their descriptions read back from rd, for finishFind to apply
// the exclusions to. v's records are never written: a view is shared by every
// find of its generation. (Their Annotations maps are the Reader's sorted
// copy, which no later fold writes into, so the copies may share them.)
func (v findView) match(rd *ledger.Reader, page string) (jobFindJSON, []ledger.Record, error) {
	out := v.ix.matchPage(v.recs, v.torn, nil, page)
	if out.Job == nil {
		return out, nil, nil
	}
	r, ok := findRecord(ledger.Snapshot{Records: v.recs}, out.Job.Key)
	if !ok {
		return out, nil, nil
	}
	var rows []ledger.Record
	if co := companyKey(r.Posting.Company); co != "" {
		for _, i := range v.ix.company[co] {
			rows = append(rows, v.recs[i])
		}
	} else {
		rows = slices.Clone(v.recs)
	}
	if err := rd.Hydrate(rows, func(ledger.Record) bool { return true }); err != nil {
		return jobFindJSON{}, nil, fmt.Errorf("jobs: read the ledger: %w", err)
	}
	return out, rows, nil
}

// finishFind completes out, v's match, with the marks, the config's
// exclusions and the matched row: rows (from match, sorted by key) are the
// row's company, read whole, which the exclusions are applied to and the
// row's keywords learned from; every other record is read only for the rank
// context and the company-history groups, which read no description and no
// status. Under `vani jobs serve` the resident's kept lookups and groups serve
// the insight.
func (e *env) finishFind(v findView, out *jobFindJSON, rows []ledger.Record) error {
	m, err := marks.Read(marks.Dir(e.stateDir))
	if err != nil {
		return fmt.Errorf("jobs: read marks: %w", err)
	}
	out.Ledger, out.Records = filepath.Join(e.stateDir, "ledger"), len(v.recs)
	if out.Job == nil {
		return nil
	}
	cfg, cfgErr := e.loadConfig()
	if cfgErr == nil {
		hideExcluded(rows, m, cfg.Exclude)
	}
	r, ok, err := rowRecord(ledger.Snapshot{Records: rows}, out.Job.Key)
	if err != nil || !ok {
		return err
	}
	in, err := newInsightWith(cfg, cfgErr, e.stateDir, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: v.recs, Torn: v.torn}, rows,
		m, companyKey(r.Posting.Company), nil, e.resident, v.gen)
	if err != nil {
		return err
	}
	j := jobview.ToJob(r, m[r.Key])
	in.Enrich(&j, r, 0)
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
