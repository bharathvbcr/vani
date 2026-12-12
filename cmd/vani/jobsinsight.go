package main

import (
	"flag"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/jobcategory"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/location"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/resumestore"
	"github.com/bharathvbcr/Vani/internal/samecompany"
	"github.com/bharathvbcr/Vani/internal/semantic"
	"github.com/bharathvbcr/Vani/internal/track"
)

// The browsing aids `vani jobs` adds to each posting: freshness, a relevance
// and a priority score, keywords and the picked note as structured reasons.
// internal/jobinsight computes them and internal/jobview selects, filters, sorts and
// aggregates; this file builds the ranking context and parses the flags. All of it
// is display-only and read-only: nothing here writes
// the ledger, and no engine rule reads any of it.

const (
	listKeywords = 8  // keywords per job in a list
	showKeywords = 30 // keywords in `jobs show`
	maxAgeDays   = 3650
	maxAreas     = 50 // areas one --area may name
	maxCountries = 50 // countries one --country may name
	// maxPlaceFlagBytes bounds --state, --area and --country, which carry
	// lists, not a search box (maxQueryBytes).
	maxPlaceFlagBytes = 2000
)

// jobsOpts are the selection flags list and stats share.
type jobsOpts struct {
	jobview.Opts
	fit, workMode, sponsor string     // comma lists of fixture option values, or "none"
	state, area, country   string     // comma lists: USPS codes or state names; areas; country names; "none"
	stage                  string     // comma list of post-apply stages, or "applied" for none yet
	more                   jobsFilter // pay, seniority, company, title, relevance (jobsfilter.go)
	// pendingOK lets --view pending through check: only `jobs list` sets it.
	pendingOK bool
}

func addSelectFlags(fs *flag.FlagSet, o *jobsOpts) {
	fs.StringVar(&o.View, "view", "new", "new, saved, applied, hidden or all (jobs list also: pending, the unranked postings no run has triaged yet)")
	fs.StringVar(&o.Query, "q", "", "only jobs whose title, company, location, team or note contains this")
	fs.StringVar(&o.fit, "fit", "", "only these role_fit readings (comma list; none = no reading)")
	fs.StringVar(&o.workMode, "work-mode", "", "only these work_mode readings (comma list; none = no reading)")
	fs.StringVar(&o.sponsor, "sponsorship", "", "only these sponsorship readings (comma list; none = no reading)")
	fs.StringVar(&o.state, "state", "", "only jobs in these US states (comma list of codes or names; none = no state listed)")
	fs.StringVar(&o.area, "area", "", "only jobs in these areas, as the location names them (comma list; none = no area listed)")
	fs.StringVar(&o.country, "country", "", "only jobs in these countries (comma list of names or codes, such as Germany or US; none = no country listed). "+
		"A job in more than one country matches any of them. Remote work counts when its scope names a country (\"Remote - US\"), not a region (\"Remote - Europe\")")
	fs.BoolVar(&o.Remote, "remote", false, "only jobs the board lists as remote (its remote flag or location text; not triage's work_mode)")
	fs.BoolVar(&o.OrRemote, "or-remote", false, "with --state, --area or --country, also keep jobs the board lists as remote (remote, or in these places)")
	fs.IntVar(&o.MaxAge, "max-age", 0, fmt.Sprintf("only jobs at most this many days old (0 = any, up to %d)", maxAgeDays))
	fs.BoolVar(&o.Open, "open", false, "leave out roles the board no longer lists")
	fs.StringVar(&o.stage, "stage", "", "only applied roles at these stages (comma list of "+stageNames()+"; applied = no stage yet); needs --view applied or all")
	fs.Float64Var(&o.HalfLife, "half-life", jobinsight.DefaultScoreHalfLifeDays, "days of age that halve a job's freshness bonus in priority")
	addFilterFlags(fs, &o.more)
}

// check validates the shared flags. sortable is false for stats, which has no
// order.
func (o *jobsOpts) check(cmd string, sortable bool) error {
	switch {
	case !slices.Contains(jobview.Views, o.View):
		return usagef("%s: --view must be one of %s", cmd, strings.Join(jobview.Views, ", "))
	case o.View == jobview.ViewPending && !o.pendingOK:
		// Untriaged postings have no fit, relevance or priority, so there is
		// nothing for stats, gaps or the audit to aggregate or sample.
		return usagef("%s: --view pending lists postings no run has triaged, which have no fit, relevance or priority; only `jobs list --view pending` takes it", cmd)
	case len(o.Query) > maxQueryBytes || !utf8.ValidString(o.Query):
		return usagef("%s: --q must be UTF-8 and at most %d bytes", cmd, maxQueryBytes)
	case sortable && !slices.Contains(jobview.Sorts, o.Sort):
		return usagef("%s: --sort must be one of %s", cmd, strings.Join(jobview.Sorts, ", "))
	case o.MaxAge < 0 || o.MaxAge > maxAgeDays:
		return usagef("%s: --max-age must be 0-%d", cmd, maxAgeDays)
	case !(o.HalfLife > 0 && o.HalfLife <= jobinsight.MaxHalfLifeDays):
		return usagef("%s: --half-life must be more than 0 and at most %g", cmd, jobinsight.MaxHalfLifeDays)
	}
	var err error
	if o.Fits, err = optionSet(cmd, "fit", "role_fit", o.fit); err != nil {
		return err
	}
	if o.WorkModes, err = optionSet(cmd, "work-mode", "work_mode", o.workMode); err != nil {
		return err
	}
	if o.Sponsors, err = optionSet(cmd, "sponsorship", "sponsorship", o.sponsor); err != nil {
		return err
	}
	if o.States, err = stateSet(cmd, o.state); err != nil {
		return err
	}
	if o.Areas, err = areaSet(cmd, o.area); err != nil {
		return err
	}
	if o.Countries, err = countrySet(cmd, o.country); err != nil {
		return err
	}
	if o.Stages, err = stageSet(cmd, o.stage, o.View); err != nil {
		return err
	}
	switch {
	case o.OrRemote && o.Remote:
		return usagef("%s: --or-remote widens --state/--area/--country to remote roles; --remote narrows to them; use one", cmd)
	case o.OrRemote && o.States == nil && o.Areas == nil && o.Countries == nil:
		return usagef("%s: --or-remote needs --state, --area or --country (alone it is --remote)", cmd)
	}
	if err := o.more.check(cmd); err != nil {
		return err
	}
	o.Opts.More = o.more.Filter
	return nil
}

// stateSet parses --state: USPS codes or state names in any case, or "none".
// Empty means no filter (nil).
func stateSet(cmd, raw string) (map[string]bool, error) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return nil, nil
	}
	if len(raw) > maxPlaceFlagBytes || !utf8.ValidString(raw) {
		return nil, usagef("%s: --state must be UTF-8 and at most %d bytes", cmd, maxPlaceFlagBytes)
	}
	out := map[string]bool{}
	for _, v := range strings.Split(raw, ",") {
		v = strings.TrimSpace(v)
		if strings.EqualFold(v, "none") {
			out["none"] = true
			continue
		}
		code, ok := location.StateCode(v)
		if !ok {
			return nil, usagef("%s: --state %q is not a US state code or name (or none)", cmd, v)
		}
		out[code] = true
	}
	return out, nil
}

// areaSet parses --area: areas compared folded (location.NormArea), or
// "none". Empty means no filter (nil).
func areaSet(cmd, raw string) (map[string]bool, error) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return nil, nil
	}
	if len(raw) > maxPlaceFlagBytes || !utf8.ValidString(raw) {
		return nil, usagef("%s: --area must be UTF-8 and at most %d bytes", cmd, maxPlaceFlagBytes)
	}
	out := map[string]bool{}
	for _, v := range strings.Split(raw, ",") {
		a := location.NormArea(v)
		if a == "" {
			return nil, usagef("%s: --area has an empty entry", cmd)
		}
		out[a] = true
	}
	if len(out) > maxAreas {
		return nil, usagef("%s: --area names more than %d areas", cmd, maxAreas)
	}
	return out, nil
}

// countrySet parses --country: a canonical name or a code location.CanonicalCountry
// reads ("Germany", "DE", "US"), or "none". Empty means no filter (nil).
func countrySet(cmd, raw string) (map[string]bool, error) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return nil, nil
	}
	if len(raw) > maxPlaceFlagBytes || !utf8.ValidString(raw) {
		return nil, usagef("%s: --country must be UTF-8 and at most %d bytes", cmd, maxPlaceFlagBytes)
	}
	out := map[string]bool{}
	for _, v := range strings.Split(raw, ",") {
		v = strings.TrimSpace(v)
		if v == "" {
			return nil, usagef("%s: --country has an empty entry", cmd)
		}
		if strings.EqualFold(v, "none") {
			out["none"] = true
			continue
		}
		name, ok := location.CanonicalCountry(v)
		if !ok {
			return nil, usagef("%s: --country %q is not a country name or code (or none)", cmd, v)
		}
		out[name] = true
	}
	if len(out) > maxCountries {
		return nil, usagef("%s: --country names more than %d countries", cmd, maxCountries)
	}
	return out, nil
}

// whereText is " · " and the job's location for the text list: the places
// and remote listing Vani read, or the board's text when it read none ("" when
// there is nothing to say). The Mac app's Job.whereLabel is the same rule.
func whereText(j jobview.Job) string {
	var parts []string
	for _, p := range j.Places {
		if s := location.Place(p).String(); s != "" {
			parts = append(parts, s)
		}
	}
	s := strings.Join(parts, "; ")
	remote := ""
	if j.RemoteListed || j.Remote {
		remote = "Remote"
		if j.RemoteScope != "" {
			remote += " (" + j.RemoteScope + ")"
		}
	}
	if s == "" && j.Location != "" && (remote == "" || !strings.Contains(strings.ToLower(j.Location), "remote")) {
		s = j.Location
	}
	if remote != "" {
		if s != "" {
			s += " · "
		}
		s += remote
	}
	if s == "" {
		return ""
	}
	return " · " + s
}

// optionSet parses a comma list of the jdtriage fixture's options for slot.
// Empty means no filter (nil).
func optionSet(cmd, flagName, slot, raw string) (map[string]bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	valid := jdtriage.Descriptions()[slot]
	if slot == "category" {
		valid = jobcategory.Descriptions()
	}
	out := map[string]bool{}
	for _, v := range strings.Split(raw, ",") {
		v = strings.TrimSpace(v)
		if _, ok := valid[v]; !ok && v != "none" {
			opts := make([]string, 0, len(valid)+1)
			for k := range valid {
				opts = append(opts, k)
			}
			sort.Strings(opts)
			return nil, usagef("%s: --%s %q is not one of %s, none", cmd, flagName, v, strings.Join(opts, ", "))
		}
		out[v] = true
	}
	return out, nil
}

// stageNames lists the post-apply stages, as `jobs mark` and --stage name them.
func stageNames() string { return stageList(", ") }

// stageList joins the stage words with sep, in marks.Stages' order.
func stageList(sep string) string {
	names := make([]string, len(marks.Stages))
	for i, s := range marks.Stages {
		names[i] = string(s)
	}
	return strings.Join(names, sep)
}

// stageSet parses --stage: "applied" is an applied role with no stage yet.
// Stages are of applied roles, so it needs a view that lists them.
func stageSet(cmd, raw, view string) (map[marks.Stage]bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if view != "applied" && view != "all" {
		return nil, usagef("%s: --stage filters applied roles; use --view applied or --view all", cmd)
	}
	out := map[marks.Stage]bool{}
	for _, v := range strings.Split(raw, ",") {
		s := marks.Stage(strings.TrimSpace(v))
		switch {
		case s == "applied":
			out[marks.StageNone] = true
		case s != marks.StageNone && s.Valid():
			out[s] = true
		default:
			return nil, usagef("%s: --stage %q is not one of applied, %s", cmd, v, stageNames())
		}
	}
	return out, nil
}

// insight carries what every job's scores need: the vocabulary, the terms the
// target summary names, and the clock.
type insight struct {
	vocab    *jobinsight.Vocab
	target   map[string]bool
	info     jobview.InsightInfo
	now      time.Time
	halfLife float64
	// hits caches each browsable posting's keyword hits; boiler is each
	// company's blurb terms, learned from those hits (learn).
	hits   map[posting.Key][]jobinsight.Hit
	boiler map[string]map[string]bool
	// rc is the one ranking context (jobinsight.InputsFor) every job's score
	// is built from; newInsight fills it.
	rc jobinsight.RankContext
	// sem is the cache-only knowledge-base matcher; nil when off or unusable.
	sem *semantic.Matcher
	// semMemo remembers each posting's match for the rank and the row (semanticMatch).
	semMemo semMemo
	// logos finds each posting's cached company icon; nil when the config
	// could not be read (every job then shows its monogram).
	logos *logoIndex
	// drop is the config's prefilter (exclusions and title readings, as `vani
	// prefilter` and the run apply it); nil when the config sets none or could
	// not be read.
	drop *pipeline.DropPolicy
	// manual holds the owner's manual readings (internal/manualtriage) so Enrich
	// can show them, stale ones too; nil when none could be read.
	manual *manualReadingSet
	// resumes is every job's resume summary (internal/resumestore), read from the
	// store in one walk when the insight is built, as manual is; Enrich only
	// looks a job up in it. A store that could not be read answers every job
	// with an error, never as no resume.
	resumes *resumestore.Summaries
	// same answers the company-history notes (jobssame.go); nil answers none.
	same *sameCompany
	// facts is the read's text facts (jobsListRead), which every deriver site
	// asks first (storedFacts); nil derives everything from resident text.
	facts *textFacts
	// dropReadsText is whether drop's exclusions read descriptions, so a
	// posting held without its text cannot be judged by them.
	dropReadsText bool
	// res is the resident reader this insight was built for (`vani jobs
	// serve`), whose kept parts it reuses, and memo its per-title and
	// per-place answers; both nil for a command run once.
	res  *jobsResident
	memo *rankMemo
	// gen is the generation of res's records this insight's snapshot was read
	// at; blends the Blends res keeps under what this insight resolved (nil
	// keeps none), and boilerFPs each company's blurb fingerprint
	// (jobsblends.go).
	gen       uint64
	blends    *blendStore
	boilerFPs map[string]uint64
}

// titleHits is the keyword hits of a title.
func (in *insight) titleHits(title string) []jobinsight.Hit {
	if in.memo != nil {
		return in.memo.titleHits(in.vocab, title)
	}
	return in.vocab.Extract(title)
}

// locate is jobview.Locate.
func (in *insight) locate(rk *jobview.Ranked, p posting.Posting) {
	if in.memo != nil {
		a := in.memo.place(p)
		rk.Places, rk.RemoteListed, rk.RemoteScope = a.places, a.remoteListed, a.remoteScope
		return
	}
	rk.Locate(p)
}

// learn extracts the keywords of every posting the Jobs views can show (kept
// or marked) once, and learns each company's blurb from them, so a term every
// one of a company's postings repeats is not counted as that posting's ask.
//
// A non-empty only (a companyKey) restricts that to one company: a blurb is
// learned from a company's own postings alone, so one row's hits and boilerplate
// come out the same as in the full pass at the cost of that company's postings,
// not the ledger's. in.info.Boilerplate then counts only that company's terms,
// which is listing metadata no single row carries.
func (in *insight) learn(snap ledger.Snapshot, m map[posting.Key]marks.Entry, only string) {
	// Under `vani jobs serve`, over a kept facts map, what an earlier request
	// learned from the same postings is reused (readKeep).
	var reads *readKeep
	var key learnKey
	if in.res != nil && only == "" && in.facts != nil && in.facts.kept != nil {
		reads = &in.res.reads
		key = learnKey{facts: in.facts.kept, gen: in.gen, vocab: in.vocab.Fingerprint()}
		key.view, key.nView = reads.viewKey(snap.Records, m)
		if l := reads.keptLearnFor(key); l != nil {
			in.hits, in.boiler, in.info.Boilerplate = l.hits, l.boiler, l.n
			return
		}
	}
	missing := in.facts.missingCount()
	in.hits = map[posting.Key][]jobinsight.Hit{}
	var companies []string
	var all [][]jobinsight.Hit
	for _, r := range snap.Records {
		if only != "" && companyKey(r.Posting.Company) != only {
			continue
		}
		if !inLearnView(r, m) {
			continue
		}
		h := in.hitsOf(r)
		in.hits[r.Key] = h
		companies, all = append(companies, r.Posting.Company), append(all, h)
	}
	in.boiler = jobinsight.Boilerplate(companies, all)
	n := 0
	for _, b := range in.boiler {
		n += len(b)
	}
	in.info.Boilerplate = n
	// A posting noted missing must be noted again by the next request, so
	// what learned it is not kept.
	if reads != nil && in.facts.missingCount() == missing {
		reads.keepLearn(&keptLearn{key: key, hits: in.hits, boiler: in.boiler, n: n})
	}
}

// inLearnView is whether learn reads r: every posting in view "all".
func inLearnView(r ledger.Record, m map[posting.Key]marks.Entry) bool {
	return jobview.InView("all", r, m[r.Key].Mark)
}

// newInsight reads the target summary from the config and learns the
// snapshot's company blurbs (m may be nil: kept postings only). A config that
// cannot be read leaves keywords unmarked and says so; listing jobs never
// needed a config, and does not start needing one here.
func (e *env) newInsight(halfLife float64, snap ledger.Snapshot, m map[posting.Key]marks.Entry) (*insight, error) {
	cfg, err := e.loadConfig()
	return newInsightFor(cfg, err, e.stateDir, halfLife, snap, m)
}

// newRowInsight is newInsight for enriching the one record r (jobs find, show,
// mark, note). It learns only r's company, which is all r's keywords and score
// read, so the row is byte-identical to the full pass's
// (TestRowInsightParity) without tokenising every other company's postings.
func (e *env) newRowInsight(snap ledger.Snapshot, m map[posting.Key]marks.Entry, r ledger.Record) (*insight, error) {
	cfg, err := e.loadConfig()
	return newInsightScoped(cfg, err, e.stateDir, jobinsight.DefaultScoreHalfLifeDays, snap, m, companyKey(r.Posting.Company))
}

// newInsightFor is newInsight over a config already read (cfgErr is why it
// could not be). The daily run builds the notes gate's relevance from it, so
// the gate and the Jobs views rank with one context.
func newInsightFor(cfg config.Config, err error, stateDir string, halfLife float64, snap ledger.Snapshot, m map[posting.Key]marks.Entry) (*insight, error) {
	return newInsightScoped(cfg, err, stateDir, halfLife, snap, m, "")
}

// newInsightScoped is newInsightFor learning only the company only names (see
// learn); "" learns every company.
func newInsightScoped(cfg config.Config, err error, stateDir string, halfLife float64, snap ledger.Snapshot, m map[posting.Key]marks.Entry, only string) (*insight, error) {
	return newInsightWith(cfg, err, stateDir, halfLife, snap, nil, m, only, nil, nil, 0)
}

// newListInsight is newInsight over a Jobs view read (jobsListRead): every
// posting's keywords, pay and text hashes come from the read's facts, and its
// config is the one the read loaded.
func (e *env) newListInsight(halfLife float64, rd jobsRead) (*insight, error) {
	return newInsightWith(rd.cfg, rd.cfgErr, e.stateDir, halfLife, rd.snap, nil, rd.m, "", rd.facts, e.resident, rd.gen)
}

// newInsightWith is newInsightScoped over facts (nil: derive from the text).
// learn, when not nil, is the records the keywords and blurbs are learned from
// in place of snap's (jobs find: the row's company read whole, its exclusions
// applied, while snap's records are lean); it must hold every record of the
// company only names (every record when only is "").
// With a resident reader (res, and gen, the generation snap was taken at) it
// reuses what res kept: the company-history groups of gen's records, the
// opened semantic scores, and the per-title and per-place answers (rankMemo).
// Everything computed from the marks, the clock and the rest of the config is
// computed here, for this read.
func newInsightWith(cfg config.Config, err error, stateDir string, halfLife float64, snap ledger.Snapshot, learn []ledger.Record, m map[posting.Key]marks.Entry, only string, facts *textFacts, res *jobsResident, gen uint64) (*insight, error) {
	v, verr := jobinsight.Default()
	if verr != nil {
		return nil, verr
	}
	in := &insight{vocab: v, now: now(), halfLife: halfLife, facts: facts, res: res, gen: gen,
		info: jobview.InsightInfo{HalfLifeDays: halfLife, Vocab: v.Len()}}
	if res != nil {
		in.memo = res.memo
	}
	if err == nil {
		in.logos = newLogoIndex(cfg, stateDir)
	}
	switch {
	case err != nil:
		in.info.Warning = "keywords are not marked against your target roles: " + oneLine(err.Error(), 200)
	case track.Blank(cfg.TargetSummary):
		in.info.Warning = "keywords are not marked against your target roles: the config has no target_summary"
	default:
		in.target = v.Terms(cfg.TargetSummary)
		in.info.Target, in.info.TargetTerms = true, len(in.target)
	}
	if learn != nil {
		in.learn(ledger.Snapshot{Records: learn}, m, only)
	} else {
		in.learn(snap, m, only)
	}
	marked := make(map[posting.Key]marks.Mark, len(m))
	for k, e := range m {
		marked[k] = e.Mark
	}
	if res != nil {
		in.same = newSameCompanyFrom(cfg, err, m, in.now, func(co *samecompany.Companies) *samecompany.Groups {
			return res.sameGroups(gen, co, snap.Records)
		})
	} else {
		in.same = newSameCompany(cfg, err, snap, m, in.now)
	}
	// kb identifies the kbmatch reads for the kept Blends; kbOK is false when
	// the store changed while it was read.
	kb, kbOK := "", true
	var titleWrap func(func(string) int) func(string) int
	if in.memo != nil {
		titleWrap = func(func(string) int) func(string) int {
			return in.memo.titleRank(cfg.TitleSignals)
		}
	}
	built := newRankContext(cfg, stateDir, snap.Records, marked, rankContextOpts{
		Now:           in.now,
		HalfLifeDays:  halfLife,
		ConfigErr:     err,
		Target:        in.target != nil,
		Hits:          in.targetHits,
		BelowStaff:    in.belowStaffOf,
		TitleRankWrap: titleWrap,
		SemanticLookup: func(cfg config.Config, stateDir string, profile profileFunc) (func(ledger.Record) (float64, bool), string) {
			return in.attachSemanticLookup(cfg, stateDir, profile)
		},
		KBMatchLookup: func(cfg config.Config, stateDir string, profile profileFunc) (func(ledger.Record) (jobinsight.Slot, bool), string) {
			before := ""
			if res != nil {
				before = kbStat(stateDir)
			}
			fn, warn, key := kbmatchLookupKeyed(cfg, stateDir, in.kbHashOf, profile)
			if res != nil {
				kbOK = before == kbStat(stateDir)
				key = before + " " + key
			}
			kb = key
			return fn, warn
		},
		ManualLookup: func(stateDir string) (func(ledger.Record, string) (string, bool), string) {
			var fn func(ledger.Record, string) (string, bool)
			var warn string
			if res != nil {
				in.manual, fn, warn = res.reads.manualReadings(stateDir)
			} else {
				in.manual, fn, warn = manualReadings(stateDir)
			}
			if in.manual != nil {
				in.manual.facts = in.storedFacts
			}
			return fn, warn
		},
	})
	in.rc = built.rc
	in.info.Weights = built.weightsUsed
	for _, w := range built.warnings {
		in.warn(w)
	}
	if err == nil {
		if p := dropPolicy(cfg, cfg.Decide.DecisionName()); p.Prefilters() {
			in.drop, in.dropReadsText = &p, cfg.Exclude.ReadsDescriptions()
		}
	}
	// A find (learn set) enriches its one row at index -1, which reads no kept
	// Blend: it keeps none, so it neither allocates nor replaces a view's.
	if learn == nil {
		in.keepBlends(cfg, err == nil, kb, kbOK, len(snap.Records))
	}
	// One walk of the resume store, not a probe per job. An unusable store shows
	// per job (jobview.ResumeOf), so it can never look like "no resume".
	rs, rerr := resumestore.Open(stateDir)
	if rerr == nil {
		in.resumes, rerr = rs.Summaries()
	}
	if rerr != nil {
		in.warn("resume versions not shown: " + oneLine(rerr.Error(), 200))
	}
	return in, nil
}

// warn appends a non-empty warning to the listing's.
func (in *insight) warn(w string) {
	if w == "" {
		return
	}
	if in.info.Warning != "" {
		in.info.Warning += "; "
	}
	in.info.Warning += w
}

// targetHits splits the distinct target terms a posting names into those its
// title names and those only the rest of it names (a term in both counts once,
// as a title term), with the company's blurb terms left out.
func (in *insight) targetHits(r ledger.Record) (title, body int) {
	return in.hitsAgainst(in.target, r)
}

// hitsAgainst is targetHits against target in place of the config's terms
// (the summary what-if's draft).
func (in *insight) hitsAgainst(target map[string]bool, r ledger.Record) (title, body int) {
	boiler := in.boiler[companyKey(r.Posting.Company)]
	inTitle := map[string]bool{}
	for _, h := range jobinsight.Without(in.titleHits(r.Posting.Title), boiler) {
		if target[h.Term] {
			inTitle[h.Term] = true
		}
	}
	whole, ok := in.hits[r.Key]
	if !ok {
		whole = in.hitsOf(r)
	}
	for _, h := range jobinsight.Without(whole, boiler) {
		if target[h.Term] && !inTitle[h.Term] {
			body++
		}
	}
	return len(inTitle), body
}

// companyKey is the key Boilerplate files a company under (and the rank
// context's companyKey in internal/jobinsight).
func companyKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

func oneLine(s string, n int) string { return jobview.CleanText(s, n, false) }

// enrich fills j's insight fields from r and returns the posting's full
// keyword hits (for stats).
func (in *insight) Enrich(j *jobview.Job, r ledger.Record, kwLimit int) []jobinsight.Hit {
	return jobview.EnrichWith(in, j, r, kwLimit)
}

// Rank is jobview.PageRanker's first part: what selection, filters, every
// sort and the stats read, for every job in the view. Place, freshness and
// score (without its factor list, which only a shown job lists); pay only when
// withPay (it is a regex pass over the whole description, read only by the
// salary sort, the pay filters and the stats). Each step sets its own fields,
// so splitting Enrich changes no answer.
func (in *insight) Rank(rk *jobview.Ranked, i int, r ledger.Record, withPay bool) {
	in.locate(rk, r.Posting)
	if at, src, known := jobinsight.FreshAge(r.Posting.PostedAt, r.FirstSeen, in.rc.FirstCrawl[jobinsight.BoardOf(string(r.Key))], in.now); known {
		rk.FreshAt, rk.FreshSrc, rk.AgeDays, rk.AgeKnown = at, string(src), jobinsight.AgeDays(at, in.now), true
	}
	if jobview.Untriaged(r) {
		return
	}
	res := in.order(i, r)
	rk.Priority, rk.Relevance, rk.Basis, rk.RelevanceKnown = res.Score, res.Relevance, res.Basis, res.RelevanceKnown
	if withPay {
		rk.Pay, rk.PayRead = in.payOf(r), true
	}
}

// RankedFit is jobview.FitRanker: the role_fit reading the ranking reads for r
// when it is not triage's, as jobinsight.RankContext.SlotFor (the one owner of
// that choice) picks it: the owner's current manual reading, else the
// escalation tier's reading of a primary under decide.escalate.below_p. Record
// i's kept Blend (serve) names the reading it rested on, so a selection reads
// it from there; otherwise SlotFor picks it, as BlendFor does. An untriaged
// posting has none: Rank does not score it.
func (in *insight) RankedFit(i int, r ledger.Record) (string, bool) {
	if jobview.Untriaged(r) {
		return "", false
	}
	if in.blends != nil && i >= 0 && i < len(in.blends.entries) {
		_, v := in.blendFor(i, r).FitReading()
		return v, v != ""
	}
	s := in.rc.SlotFor(r, "role_fit")
	if s.Backend != jobinsight.BackendManual && s.Backend != jobinsight.ShadowEscalate {
		return "", false
	}
	return s.Value, true
}

// RankedSlot is jobview.SlotRanker: the reading of slot the ranking reads for
// r when it is not triage's (the owner's current manual reading, else the
// escalation tier's reading of an unsure primary). An untriaged posting has
// none: Rank does not score it.
func (in *insight) RankedSlot(i int, r ledger.Record, slot string) (string, bool) {
	if jobview.Untriaged(r) {
		return "", false
	}
	if slot == "role_fit" {
		return in.RankedFit(i, r)
	}
	s := in.rc.SlotFor(r, slot)
	if s.Backend != jobinsight.BackendManual && s.Backend != jobinsight.ShadowEscalate {
		return "", false
	}
	return s.Value, true
}

// IsUnsure is jobview.SlotRanker: whether r is still unsure after effective
// manual and escalated triage readings.
func (in *insight) IsUnsure(r ledger.Record) bool {
	return in.rc.IsUnsure(r)
}

// Hits is the keyword hits Finish returns for r, without finishing a job.
func (in *insight) Hits(r ledger.Record) []jobinsight.Hit {
	if jobview.Untriaged(r) {
		return nil
	}
	hits, ok := in.hits[r.Key]
	if !ok {
		hits = in.hitsOf(r)
	}
	return jobinsight.Without(hits, in.boiler[companyKey(r.Posting.Company)])
}

// Finish is jobview.PageRanker's last part: the rest of a job that will be
// shown (score factors, resume, company history, keywords, reasons, semantic
// match, manual reading, logo, row), after its Ranked was applied. It returns
// the posting's full keyword hits (Hits); the row is built last, from
// everything else.
func (in *insight) Finish(j *jobview.Job, r ledger.Record, kwLimit int, paid bool) []jobinsight.Hit {
	j.Resume = jobview.ResumeFor(in.resumes, string(r.Key))
	in.annotateSame(j, r)
	if j.Untriaged {
		in.enrichUntriaged(j, r)
		return nil
	}
	j.ScoreFactors = in.rc.ScoreOf(r).Factors
	hits := in.Hits(r)
	gap := in.vocab.Terms(r.Annotations[ledger.AnnMissing])
	j.Keywords = jobinsight.Annotate(hits, in.target, gap, kwLimit)
	j.Reasons = jobview.ParseReasons(j.Explanation)
	in.semanticInto(j, r)
	j.ManualTriage = in.manual.view(r)
	j.RankedFit, _ = in.RankedFit(-1, r)
	if !in.IsUnsure(r) {
		j.Unsure = ""
	}
	if !paid {
		j.Pay = in.payOf(r)
	}
	j.Logo = in.logos.path(r.Key, r.Posting.Company)
	row := jobview.RowOf(*j)
	j.Row = &row
	return hits
}

// enrichUntriaged is Enrich for a posting no run has triaged: where it is, how
// fresh, its company's icon, and whether the next run's prefilter would drop
// it. It scores nothing, so it reads no keywords and builds no row: those need
// a triage reading, and a score computed without one would look like a rank.
func (in *insight) enrichUntriaged(j *jobview.Job, r ledger.Record) {
	j.Logo = in.logos.path(r.Key, r.Posting.Company)
	// A posting held without its text is judged only by rules that read none.
	if in.drop == nil || (r.BodyEvicted && in.dropReadsText) {
		return
	}
	// Marked postings are never dropped by exclusions (hideExcluded, protectMarked),
	// though deterministic title rules still run at triage.
	var protect func(posting.Key) bool
	if j.Mark != marks.None {
		protect = func(posting.Key) bool { return true }
	}
	// The kind is the backend the policy names, not its reason text, which
	// carries the rule.
	if a, _, dropped := in.drop.EvaluatePostingProtected(r.Key, r.Posting, protect); dropped {
		j.PrefilterDrop = "title"
		if a.Backend == pipeline.ExcludeBackend {
			j.PrefilterDrop = "excluded"
		}
	}
}

// --- stats ---

// stateLine renders state counts for text stats, most first: " TX 3, NM 1,
// none 2".
func stateLine(counts map[string]int) string {
	codes := make([]string, 0, len(counts))
	for c := range counts {
		if c != "none" {
			codes = append(codes, c)
		}
	}
	sort.Slice(codes, func(i, j int) bool {
		if counts[codes[i]] != counts[codes[j]] {
			return counts[codes[i]] > counts[codes[j]]
		}
		return codes[i] < codes[j]
	})
	var b strings.Builder
	for _, c := range codes {
		fmt.Fprintf(&b, " %s %d,", c, counts[c])
	}
	fmt.Fprintf(&b, " none %d", counts["none"])
	return b.String()
}
