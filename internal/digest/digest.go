// Package digest renders the daily Markdown digest from ledger records.
//
// Every field that came from a job board (title, company, location, stated
// pay, explanation, URL) is untrusted: it is escaped so it cannot add links,
// headings, HTML or extra lines to the digest.
//
// The digest also honours the user's Jobs marks (internal/marks), and only the
// marks: it is handed a key-to-mark map, never a note. A hidden role is left
// out and its key is not returned, so it stays pending rather than Digested;
// saved roles are listed again under Saved until the user moves on.
package digest

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/location"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/samecompany"
)

// Annotation keys come from the ledger package, the one place the pipeline
// (writer) and the digest (reader) agree on them.
const (
	maxFieldRunes = 300
	maxExplainLen = 2000
	maxSameDay    = 50
	maxSaved      = 50
	maxStaleLines = 10
)

// TriageSlots are the triage annotations shown for every role, in order.
var TriageSlots = []string{"role_fit", "sponsorship", "work_mode", "seniority"}

// Counts is the footer input: what happened in today's run.
type Counts struct {
	New     int
	Dropped int
	Dead    int
	// AwaitingTriage is every posting read from a board but not triaged yet
	// (status live), whenever it was first seen. They are not in the digest,
	// so the footer says they exist: otherwise "No new roles today" above
	// "New today: 3027" reads as nothing to look at.
	AwaitingTriage int
	// NotesDeferred is the scored postings whose note is waiting (the notes
	// budget is spent, or their relevance is unknown). The digest lists explained
	// roles, so these join it once a run writes the note; until then the footer
	// says how many are held back.
	NotesDeferred int
	// CouldNotCheck is what the run kept without checking, by cause (a check
	// that could not run is not a check that passed). Causes with no postings
	// are not printed; none at all prints nothing.
	CouldNotCheck []Unchecked
	// StaleBoards names watched boards that have gone long without a good
	// read (their roles are not being refreshed), one line each, at most a few;
	// StaleCount is all of them. The lines carry adapter error text, so they
	// are escaped like any board field.
	StaleBoards []string
	StaleCount  int
	// EmptyBoards names boards that read fine and list none though they listed
	// postings before (the ledger holds their closed or held postings), one line
	// each; EmptyCount is all of them.
	EmptyBoards []string
	EmptyCount  int
	// ClockBehind is how many boards' full listings aged nothing because the
	// ledger holds events stamped ahead of the run's clock
	// (pipeline.Summary.ClockBehind): no absent
	// posting was missed or marked dead for them this run.
	ClockBehind int
	// MassDead is postings that died at the end of a mass hold this run (their
	// boards stopped listing them at once and never listed them again).
	// MassHeld is the attention line for postings still in a mass hold (one
	// line naming the boards and when the holds end; empty when none).
	MassDead int
	// ShortDead is postings that died this run after being held only because
	// their board's short listing left them out: expected closures, one
	// attention line, not a failure.
	ShortDead int
	MassHeld  string
	// BoardAttention is the attention line for boards skipped this run or
	// listing short for days (not the stale ones: StaleBoards lists those);
	// not a failure, one line, empty when none.
	BoardAttention string
}

// Unchecked is one cause a posting was kept unchecked and how many were.
type Unchecked struct {
	Cause string
	N     int
}

// Select returns the records that belong in a digest, in digest order:
// scored roles first, then unscored ones, each by jobinsight.Score descending
// (the one ranker the Jobs list also sorts by), then Unsure by the same order.
// Digested and every other status are excluded, and so is every role the user
// hid in Jobs. Ages are measured from the present without an age cap; Render,
// RenderWith, and RenderShown measure them from their date and enforce
// Options.NewRolesMaxAge.
func Select(recs []ledger.Record, m map[posting.Key]marks.Mark) []ledger.Record {
	return selectAt(recs, m, time.Now(), Options{NewRolesMaxAge: -1})
}

// Options carry what the digest cannot compute itself.
type Options struct {
	// RankContext carries the shared ranking context (Semantic, DropRules,
	// TitleRank, Target, Hits, AgeNeutral, KBMatch, Manual, BelowStaff,
	// EscalateBelowP, HalfLifeDays, Weights, etc.) constructed by the caller's
	// scoring service. When nil, newScorer builds a default RankContext from
	// the ledger records, marks, and digest date.
	RankContext *jobinsight.RankContext

	// Semantic returns a role's calibrated 0-1 similarity to the knowledge
	// base, or false when none is cached for it (the ranker then takes its
	// prior: unknown is never scored as 0). Nil means no embeddings.
	Semantic func(r ledger.Record) (float64, bool)
	// Rules demote a kept role whose triage reading matches one (drop rules
	// it passed under their threshold, and rank penalties); TitleRank is the
	// title signals' Rank, nil for none. The same as `vani jobs` applies.
	Rules     []jobinsight.DropRule
	TitleRank func(title string) int
	// Target and Hits are jobinsight.RankContext.Target and Hits: whether a
	// target summary is configured and the distinct boilerplate-stripped target
	// terms a posting's title and further body name. Zero values leave the
	// keyword part unknown (its prior).
	Target bool
	Hits   func(r ledger.Record) (title, body int)
	// BelowStaff is jobinsight.RankContext.BelowStaff: the seniority level r's
	// stated years imply when a staff reading is contradicted by them, read from
	// stored job facts when r's body is evicted or expyears.BelowStaff otherwise.
	BelowStaff func(r ledger.Record) (string, bool)
	// AgeNeutral is jobinsight.RankContext.AgeNeutral: employers whose undated
	// postings are not aged.
	AgeNeutral map[string]bool
	// KBMatch is jobinsight.RankContext.KBMatch: the language model's read of a
	// role's work, where it was asked.
	KBMatch func(r ledger.Record) (jobinsight.Slot, bool)

	// Manual is jobinsight.RankContext.Manual: the owner's current manual
	// readings, which outrank the primary's and the escalation's.
	Manual func(r ledger.Record, slot string) (string, bool)

	// EscalateBelowP is jobinsight.RankContext.EscalateBelowP: the escalation
	// threshold under which a slot is ranked on the escalation tier's reading; 0
	// ranks on the primary's alone.
	EscalateBelowP float64

	// HalfLifeDays is jobinsight.RankContext.HalfLifeDays: the age that halves
	// the freshness bonus, as `vani jobs --half-life`. Outside (0, MaxHalfLifeDays]
	// means the default.
	HalfLifeDays float64
	// Weights is jobinsight.RankContext.Weights: the fitted rank weights, nil
	// for the hand weights.
	Weights *jobinsight.Weights

	// Quiet is the marks history the "Quiet since applied" section reads; nil
	// leaves the section out. It is not a ranking input.
	Quiet *Quiet

	// TopOpen lists this many of the best roles already digested and still
	// open, by Relevance (fit alone, age left out), under "Top open": the
	// "what is the best open role" answer beside the new roles' "what is new".
	// Zero lists none. At most MaxTopOpen.
	TopOpen int
	// ExploreBelowFold and ExploreDropped list this many roles picked at
	// random (seeded by the date) from digested roles the owner has not marked
	// and from dropped roles, under "Explore", so their judgement reaches the
	// postings the ranking and the drop rules would never show. Zero lists
	// none. Each at most MaxExplore.
	ExploreBelowFold, ExploreDropped int
	// Hydrate reads back the text of an Explore pick whose body is evicted from
	// memory (ledger.Record.BodyEvicted; All() leaves it empty for a closed or
	// dropped posting). It returns the record with its text, or false when the
	// text cannot be read. nil reads nothing back. At most 2*MaxExplore records
	// are asked for.
	Hydrate func(ledger.Record) (ledger.Record, bool)

	// StaleBoards is the complete set of stale board key prefixes
	// (sources.Board.KeyPrefix, no display truncation). Postings on stale
	// boards are paused from New, Top open, and Explore and annotated in Saved.
	StaleBoards map[string]bool
	// WatchedBoards is the set of watched board key prefixes so watched pg:
	// boards are not expired by PartialFreshnessTTL.
	WatchedBoards map[string]bool
	// PartialFreshnessTTL bounds how long a partial-ingest record
	// (ReconcilePartial / posting.Page not on a watched board) stays active
	// without a new sighting. Zero uses pipeline.DefaultPartialFreshnessTTL;
	// negative disables.
	PartialFreshnessTTL time.Duration
	// TopOpenMaxAge caps how old (from PostedAt or FirstSeen) a role in
	// "Top open", or in either "Explore" pool, may be. Zero uses
	// DefaultTopOpenMaxAge (30 days); negative disables. Undated postings from
	// AgeNeutral employers are exempt.
	TopOpenMaxAge time.Duration
	// NewRolesMaxAge caps how old (from PostedAt or FirstSeen) a new role in
	// "Ranked roles" or "Not ranked" may be: a role older than that is likely
	// filled, as in Top open. Zero takes TopOpenMaxAge (so
	// digest.top_open_max_age_days governs both); negative disables. Undated
	// postings from AgeNeutral employers are exempt. A withheld role keeps its
	// status and is counted in the footer.
	NewRolesMaxAge time.Duration
	// Companies resolves watchlist board domains to a shared company identity
	// for top-50 company capping; nil identifies companies by canonical name
	// alone (samecompany.Name).
	Companies *samecompany.Companies
}

// Bounds on Options' extra sections.
const (
	MaxTopOpen           = 50
	MaxExplore           = 10
	DefaultTopOpenMaxAge = 30 * 24 * time.Hour
)

func (o Options) visibility(now time.Time) pipeline.VisibilityOptions {
	return pipeline.VisibilityOptions{
		Now:                 now,
		StaleBoards:         o.StaleBoards,
		WatchedBoards:       o.WatchedBoards,
		PartialFreshnessTTL: o.PartialFreshnessTTL,
	}
}

// Shown is one role a rendered digest lists, in reading order: the record
// impressions are made of. Position counts from 1 over the whole digest.
type Shown struct {
	Key      posting.Key
	Section  string
	Position int
	Status   posting.Status
	// DropClass is DropClass of a dropped role listed for exploration.
	DropClass string
	Result    jobinsight.Result
	// Source and PSelect belong to an Explore row: the stratum it was drawn
	// from and its inclusion probability (eval.UniformSample), what a
	// would_apply label records.
	Source  string
	PSelect float64
	// NotScored is a row whose text could not be read back (an Explore pick, or a
	// saved closed role), so it was listed without a score (Result is zero and
	// means nothing). Impressions
	// leave it out: a zero would read as a measured priority of 0.
	NotScored bool
}

// Section names Shown carries; they match the feedback package's.
const (
	SectionRanked   = "ranked"
	SectionUnranked = "not_ranked"
	// SectionCoverageUnknown holds roles DevPrism scored but found no
	// must-haves in: rank-less, yet not "never scored".
	SectionCoverageUnknown = "coverage_unknown"
	SectionUnsure          = "unsure"
	SectionSaved           = "saved"
	SectionTopOpen         = "top_open"
	SectionExplore         = "explore"
)

// scorer scores records with one RankContext, built once from the whole ledger
// and the marks, and remembers each result.
type scorer struct {
	c    jobinsight.RankContext
	memo map[posting.Key]jobinsight.Result
}

func newScorer(all []ledger.Record, m map[posting.Key]marks.Mark, now time.Time, o Options) *scorer {
	c := jobinsight.NewRankContext(all, m, now)
	if o.RankContext != nil {
		rc := *o.RankContext
		rc.Now = c.Now
		rc.FirstCrawl = c.FirstCrawl
		rc.UndatedBoard = c.UndatedBoard
		rc.Company = c.Company
		rc.Marks = c.Marks
		c = rc
	} else {
		c.Semantic, c.DropRules, c.TitleRank, c.AgeNeutral, c.KBMatch = o.Semantic, o.Rules, o.TitleRank, o.AgeNeutral, o.KBMatch
		c.Target, c.Hits = o.Target, o.Hits
		c.BelowStaff = o.BelowStaff
		c.HalfLifeDays, c.Weights, c.EscalateBelowP, c.Manual = o.HalfLifeDays, o.Weights, o.EscalateBelowP, o.Manual
	}
	return &scorer{c: c, memo: map[posting.Key]jobinsight.Result{}}
}

func (s *scorer) score(r ledger.Record) jobinsight.Result {
	if res, ok := s.memo[r.Key]; ok {
		return res
	}
	res := s.c.ScoreOf(r)
	s.memo[r.Key] = res
	return res
}

func selectAt(recs []ledger.Record, m map[posting.Key]marks.Mark, now time.Time, o Options) []ledger.Record {
	sc := newScorer(recs, m, now, o)
	out, _ := selectWith(recs, m, sc, o.visibility(now), o.newRolesMaxAge(), sc.c.AgeNeutral)
	return out
}

// Listable reports whether a role carrying mark can be listed in the digest:
// only a role the owner hid in Jobs never is. The listing (selectWith) and the
// footer's held-back count both ask this one question.
func Listable(mark marks.Mark) bool { return mark != marks.Hidden }

func selectWith(recs []ledger.Record, m map[posting.Key]marks.Mark, sc *scorer, vis pipeline.VisibilityOptions, maxAge time.Duration, ageNeutral map[string]bool) ([]ledger.Record, int) {
	var out []ledger.Record
	stale := 0
	for _, r := range recs {
		if (r.Status == posting.Explained || r.Status == posting.Unsure) && Listable(m[r.Key]) && pipeline.IsActiveForSurface(r, vis) {
			if topOpenTooOld(r, vis.Now, maxAge, ageNeutral) {
				stale++
				continue
			}
			out = append(out, r)
		}
	}
	sortDigest(out, sc)
	return out, stale
}

// newRolesMaxAge is NewRolesMaxAge, with zero read as TopOpenMaxAge.
func (o Options) newRolesMaxAge() time.Duration {
	if o.NewRolesMaxAge != 0 {
		return o.NewRolesMaxAge
	}
	return o.TopOpenMaxAge
}

// newRoleTooOld is topOpenTooOld for a new role, except that an undated
// posting (aged from FirstSeen) from an AgeNeutral employer is never too old.
func newRoleTooOld(r ledger.Record, now time.Time, maxAge time.Duration, ageNeutral map[string]bool) bool {
	return pipeline.NewRoleTooOld(r, now, maxAge, ageNeutral)
}

// formatAgeCap formats a resolved new-roles age cap for the digest footer.
func formatAgeCap(d time.Duration) string {
	if d <= 0 {
		d = DefaultTopOpenMaxAge
	}
	if d >= 24*time.Hour && d%(24*time.Hour) == 0 {
		days := int(d / (24 * time.Hour))
		if days == 1 {
			return "1 day"
		}
		return fmt.Sprintf("%d days", days)
	}
	return d.String()
}

// topOpenTooOld reports whether r is older than maxAge at now, measured from
// the date ranking reads (jobinsight.FreshAge: a plausible PostedAt, never
// later than FirstSeen, else FirstSeen), so a placeholder PostedAt (1970) or a
// board's refreshed PostedAt on an old repost cannot move a posting's age. A
// zero or future reference fails safe and returns false.
func topOpenTooOld(r ledger.Record, now time.Time, maxAge time.Duration) bool {
	return pipeline.PostingTooOld(r, now, maxAge)
}

// topOpen is up to n roles already digested, still listed, verified active,
// within maxAge, and not marked (saved roles have their own section; hidden
// and applied ones are done), by Relevance, then Score, then key
// (jobinsight.CompareRelevance), with canonical company capping (diverse).
func topOpen(recs []ledger.Record, m map[posting.Key]marks.Mark, sc *scorer, co *samecompany.Companies, n int, vis pipeline.VisibilityOptions, maxAge time.Duration, ageNeutral map[string]bool) []ledger.Record {
	if n <= 0 {
		return nil
	}
	var out []ledger.Record
	for _, r := range recs {
		if r.Status == posting.Digested && m[r.Key] == marks.None && pipeline.IsActiveForSurface(r, vis) && !topOpenTooOld(r, vis.Now, maxAge, ageNeutral) {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b ledger.Record) int {
		return jobinsight.CompareRelevance(sc.score(a), sc.score(b), string(a.Key), string(b.Key))
	})
	rows := diverse(out, co)
	top := make([]ledger.Record, 0, min(n, len(rows)))
	for _, row := range rows[:min(n, len(rows))] {
		top = append(top, out[row.Index])
	}
	return top
}

// diverse applies canonical company capping over an ordered list of roles
// without title folding: at most DiversityPerCompany rows per canonical company
// stay in the top DiversityWindow, and surplus rows move below the window.
// Every list the digest shapes this way (new roles, Top open) goes through it.
func diverse(recs []ledger.Record, co *samecompany.Companies) []jobinsight.DiverseRow {
	return jobinsight.Diversify(len(recs),
		func(i int) string { return co.ID(recs[i].Key, recs[i].Posting.Company) },
		nil,
		jobinsight.DiversityPerCompany, jobinsight.DiversityWindow)
}

// explore picks up to belowFold digested roles and up to dropped dropped roles,
// all unmarked (a marked role is already judged, and a saved one is listed
// under Saved), verified active, within maxAge (Top open's cap, read the same
// way: a role older than that is likely filled, and its p_select counts only
// the roles inside it), and none in skip, each pool ordered by a hash of the
// date and the key: random to the ranking, the same for a given day. Roles
// dropped by deterministic user exclusion rules are never sampled into
// explore:dropped so recall auditing focuses on title and model drops.
func explore(recs []ledger.Record, m map[posting.Key]marks.Mark, date time.Time, skip map[posting.Key]bool, belowFold, dropped int, vis pipeline.VisibilityOptions, maxAge time.Duration, ageNeutral map[string]bool) []explored {
	var fold, drop []ledger.Record
	for _, r := range recs {
		switch {
		case r.Status == posting.Digested && m[r.Key] == marks.None && !skip[r.Key] && pipeline.IsActiveForSurface(r, vis) && !topOpenTooOld(r, vis.Now, maxAge, ageNeutral):
			fold = append(fold, r)
		case r.Status == posting.Dropped && m[r.Key] == marks.None && !pipeline.Excluded(r) && strings.TrimSpace(r.Annotations[ledger.AnnTriagePrefix+"backend"]) != pipeline.ExcludeBackend && pipeline.IsActiveForSurface(r, vis) && !topOpenTooOld(r, vis.Now, maxAge, ageNeutral):
			drop = append(drop, r)
		}
	}
	day := date.Format("2006-01-02")
	pick := func(pool []ledger.Record, n int, source string) []explored {
		keys := make([]posting.Key, len(pool))
		byKey := make(map[posting.Key]ledger.Record, len(pool))
		for i, r := range pool {
			keys[i] = r.Key
			byKey[r.Key] = r
		}
		got, p := eval.UniformSample(day, keys, n)
		out := make([]explored, 0, len(got))
		for _, k := range got {
			out = append(out, explored{rec: byKey[k], source: source, p: p})
		}
		return out
	}
	return append(pick(fold, belowFold, ExploreSourceBelowFold), pick(drop, dropped, ExploreSourceDropped)...)
}

// Strata an Explore row is drawn from (a would_apply label's source).
const (
	ExploreSourceBelowFold = "explore:below_fold"
	ExploreSourceDropped   = "explore:dropped"
)

// explored is one Explore pick with its stratum and inclusion probability.
type explored struct {
	rec    ledger.Record
	source string
	p      float64
}

// DropClass names why a dropped record was dropped, from its triage
// annotations (the folded record keeps no event reason): an exclusion drop
// (at triage or by ApplyExclusions) is "exclude:<field>" via
// eval.ExclusionDropClass, checked first so earlier model readings are not
// blamed; otherwise the backend that read it ("title" for a title reading) and
// the slot of the first drop rule its readings match, as "title:role_fit". It
// never names the rule's value: rule values can reveal the owner's work
// authorization (rankconfig.go), and the class reaches the digest and the
// feedback log. "" for a record that is not dropped.
func DropClass(r ledger.Record, rules []jobinsight.DropRule) string {
	if r.Status != posting.Dropped {
		return ""
	}
	if cls, ok := eval.ExclusionDropClass(r); ok {
		return cls
	}
	backend := token(r.Annotations[ledger.AnnTriagePrefix+"backend"])
	if backend == "" {
		backend = "unknown"
	}
	for _, rule := range rules {
		v := strings.TrimSpace(r.Annotations[ledger.AnnTriagePrefix+rule.Slot])
		for _, want := range rule.Values {
			if v != "" && v == want {
				if b := token(r.Annotations[ledger.AnnTriagePrefix+rule.Slot+".backend"]); b != "" {
					backend = b
				}
				return backend + ":" + token(rule.Slot)
			}
		}
	}
	return backend + ":other"
}

// token keeps the characters of s that are safe in a class name, at most 40.
func token(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if b.Len() >= 40 {
			break
		}
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.' || r == '/' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// savedWith returns the roles the user saved in Jobs whose posting is still
// listed (not dead, not a duplicate), whatever their pipeline status, in
// digest order.
func savedWith(recs []ledger.Record, m map[posting.Key]marks.Mark, sc *scorer) []ledger.Record {
	var out []ledger.Record
	for _, r := range recs {
		if m[r.Key] == marks.Saved && r.Status != posting.Dead && r.Status != posting.Duplicate {
			out = append(out, r)
		}
	}
	sortDigest(out, sc)
	return out
}

// inRankedBucket reports whether r belongs in the digest's primary
// priority-ordered bucket (DevPrism scored it — with a rank or
// coverage_unknown — or it is still unsure) rather than "Not ranked".
func inRankedBucket(r ledger.Record, sc *scorer) bool {
	if _, ok := Rank(r); ok {
		return true
	}
	return CoverageUnknown(r) || sc.c.IsUnsure(r)
}

// sectionOf returns the granular Shown.Section attribution for r so impression
// logs keep per-bucket provenance while reflecting the merged reading order.
func sectionOf(r ledger.Record, sc *scorer) string {
	if sc.c.IsUnsure(r) {
		return SectionUnsure
	}
	if _, ok := Rank(r); ok {
		return SectionRanked
	}
	if CoverageUnknown(r) {
		return SectionCoverageUnknown
	}
	return SectionUnranked
}

// sortDigest orders out by jobinsight.Score, built from the whole ledger (so
// the first-crawl and company-marks parts see every posting) and the marks.
// Keyword hits, the embedding part, rules and title signals come from Options,
// as `vani jobs` applies them (when Options.Target is false or Options.Hits is
// nil, the keyword part takes its prior). Postings DevPrism never scored (and
// not unsure) stay behind the scored and unsure ones: Render lists them under
// "Not ranked", each bucket in priority order.
func sortDigest(out []ledger.Record, sc *scorer) {
	slices.SortStableFunc(out, func(a, b ledger.Record) int {
		ra, rb := inRankedBucket(a, sc), inRankedBucket(b, sc)
		if ra != rb {
			if ra {
				return -1
			}
			return 1
		}
		return jobinsight.ComparePriority(sc.score(a), sc.score(b), string(a.Key), string(b.Key))
	})
}

// IsUnsure reports whether triage could not semantically decide this posting.
// The pipeline keeps scoring unsure postings, so after scoring their status is
// Scored or Explained and the flag lives on as the "triage.unsure" annotation.
func IsUnsure(r ledger.Record) bool { return jobinsight.IsUnsure(r) }

// IsPartialOutage reports whether triage recorded a partial outage
// ("triage.partial_outage").
func IsPartialOutage(r ledger.Record) bool { return jobinsight.IsPartialOutage(r) }

// Rank is the digest's sort key from the "rank" annotation; false when the
// posting is not scored.
func Rank(r ledger.Record) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(r.Annotations[ledger.AnnRank]), 64)
	if err != nil || v != v {
		return 0, false
	}
	return v, true
}

// CoverageUnknown reports whether DevPrism scored the posting but found no
// must-haves in it (the marker a NoMustHaves answer writes in place of a rank).
func CoverageUnknown(r ledger.Record) bool {
	return ledger.CoverageUnknown(r)
}

// Coverage is the must-have coverage shown to the reader. The rank may carry
// an employer-preference boost on top, so it is read from its own key;
// records written before the keys diverged have only the rank.
func Coverage(r ledger.Record) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(r.Annotations[ledger.AnnCoverage]), 64)
	if err != nil || v != v {
		return Rank(r)
	}
	return v, true
}

// Render builds the Markdown for date and returns the keys of the new roles it
// includes, in order, so the caller can mark them Digested after the file is
// written. m is the user's Jobs marks: hidden roles are left out and their
// keys not returned; saved roles are listed again under Saved, and that list
// adds no keys (a saved role is Digested only when it is listed as new).
func Render(recs []ledger.Record, m map[posting.Key]marks.Mark, date time.Time, c Counts) (string, []posting.Key) {
	return RenderWith(recs, m, date, c, Options{})
}

// RenderWith is Render with o's ranking inputs.
func RenderWith(recs []ledger.Record, m map[posting.Key]marks.Mark, date time.Time, c Counts, o Options) (string, []posting.Key) {
	md, keys, _ := RenderShown(recs, m, date, c, o)
	return md, keys
}

// RenderShown is RenderWith that also returns every role the digest lists, in
// reading order, with its score: what impressions are made of. keys are only
// the new roles (the caller marks them Digested); Top open, Explore and Saved
// roles are listed without changing their status.
func RenderShown(recs []ledger.Record, m map[posting.Key]marks.Mark, date time.Time, c Counts, o Options) (string, []posting.Key, []Shown) {
	sc := newScorer(recs, m, date, o)
	vis := o.visibility(date)
	newMaxAge := o.newRolesMaxAge()
	sel, staleWithheld := selectWith(recs, m, sc, vis, newMaxAge, sc.c.AgeNeutral)
	var shown []Shown
	show := func(r ledger.Record, section string) {
		// A record still without its text (a saved closed role whose body could
		// not be read back) is listed, but its score would be one computed on an
		// empty description, so none is recorded.
		s := Shown{Key: r.Key, Section: section, Position: len(shown) + 1, Status: r.Status,
			DropClass: DropClass(r, sc.c.DropRules), NotScored: r.BodyEvicted}
		if !r.BodyEvicted {
			s.Result = sc.score(r)
		}
		shown = append(shown, s)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Vani digest %s\n\n", date.Format("2006-01-02"))

	// Select puts scored/unsure roles before DevPrism-unscored ones, so splitting keeps order.
	var ranked, unranked []ledger.Record
	for _, r := range sel {
		if inRankedBucket(r, sc) {
			ranked = append(ranked, r)
		} else {
			unranked = append(unranked, r)
		}
	}
	keys := make([]posting.Key, 0, len(sel))

	if len(sel) == 0 {
		b.WriteString("No new roles today.\n\n")
	}
	if len(ranked) > 0 {
		fmt.Fprintf(&b, "## Ranked roles (%d)\n\n", len(ranked))
		// Shaped for reading (jobinsight.Diversify without title folding): at
		// most DiversityPerCompany roles per canonical company lead the top
		// DiversityWindow, with surplus roles deferred below the window and
		// every role rendered in full with its own Digested key and Shown entry.
		for _, row := range diverse(ranked, o.Companies) {
			r := ranked[row.Index]
			writeRole(&b, r, sc)
			keys = append(keys, r.Key)
			show(r, sectionOf(r, sc))
		}
	}
	// A posting explained without a rank or coverage_unknown marker was never
	// scored (scoring off, or a record from before it was on). Heading it as
	// ranked would let a skipped stage pass for a ranking.
	if len(unranked) > 0 {
		fmt.Fprintf(&b, "## Not ranked (%d)\n\n", len(unranked))
		b.WriteString("DevPrism did not score these, so they have no must-have coverage; they are listed by priority alone.\n\n")
		for _, row := range diverse(unranked, o.Companies) {
			r := unranked[row.Index]
			writeRole(&b, r, sc)
			keys = append(keys, r.Key)
			show(r, SectionUnranked)
		}
	}
	top := topOpen(recs, m, sc, o.Companies, min(o.TopOpen, MaxTopOpen), vis, o.TopOpenMaxAge, o.AgeNeutral)
	if len(top) > 0 {
		fmt.Fprintf(&b, "## Top open (%d)\n\n", len(top))
		b.WriteString("The best roles listed before and still open, by fit alone: age is left out, so a strong role does not sink because it is a few weeks old.\n\n")
		for _, r := range top {
			writeBrief(&b, r, sc.score(r), "")
			show(r, SectionTopOpen)
		}
		b.WriteString("\n")
	}
	skip := make(map[posting.Key]bool, len(top))
	for _, r := range top {
		skip[r.Key] = true
	}
	if ex := explore(recs, m, date, skip, min(o.ExploreBelowFold, MaxExplore), min(o.ExploreDropped, MaxExplore), vis, o.TopOpenMaxAge, o.AgeNeutral); len(ex) > 0 {
		fmt.Fprintf(&b, "## Explore (%d)\n\n", len(ex))
		b.WriteString("Picked at random from roles ranked lower and roles that were dropped, so Vani can learn what it misses. Judge one with `vani audit answer --key KEY --verdict yes|maybe|no --source STRATUM --p-select P`, using the stratum and p_select on its row.\n\n")
		for _, x := range ex {
			r := x.rec
			if r.BodyEvicted {
				full, ok := o.hydrate(r)
				if !ok {
					writeUnscored(&b, r, DropClass(r, sc.c.DropRules))
					fmt.Fprintf(&b, "  - Drawn: stratum `%s` · p_select %s\n", x.source, strconv.FormatFloat(x.p, 'g', 6, 64))
					shown = append(shown, Shown{Key: r.Key, Section: SectionExplore, Position: len(shown) + 1, Status: r.Status,
						DropClass: DropClass(r, sc.c.DropRules), Source: x.source, PSelect: x.p, NotScored: true})
					continue
				}
				r = full
			}
			writeBrief(&b, r, sc.score(r), DropClass(r, sc.c.DropRules))
			fmt.Fprintf(&b, "  - Drawn: stratum `%s` · p_select %s\n", x.source, strconv.FormatFloat(x.p, 'g', 6, 64))
			shown = append(shown, Shown{Key: r.Key, Section: SectionExplore, Position: len(shown) + 1, Status: r.Status,
				DropClass: DropClass(r, sc.c.DropRules), Result: sc.score(r), Source: x.source, PSelect: x.p})
		}
		b.WriteString("\n")
	}
	if saved := savedWith(recs, m, sc); len(saved) > 0 {
		fmt.Fprintf(&b, "## Saved (%d)\n\n", len(saved))
		b.WriteString("Roles you saved in Jobs and have not applied to or hidden yet.\n\n")
		for i, r := range saved {
			if i == maxSaved {
				fmt.Fprintf(&b, "- …and %d more in Jobs\n", len(saved)-maxSaved)
				break
			}
			note := ""
			if label := unverifiedLabel(pipeline.SurfaceVisibility(r, vis)); label != "" {
				note = " (unverified: " + Escape(label, 80) + ")"
			}
			fmt.Fprintf(&b, "- %s at %s: %s%s\n", Escape(r.Posting.Title, maxFieldRunes), Escape(r.Posting.Company, maxFieldRunes), linkLine(r.Posting.URL), note)
			show(r, SectionSaved)
		}
		b.WriteString("\n")
	}
	if o.Quiet != nil {
		writeQuiet(&b, recs, *o.Quiet, date)
	}

	b.WriteString("---\n\n")
	// The notes the job boards' terms ask for, once each, when the page shows
	// any of their rows (posting.SourceNotes: Dice's AI disclosure, Adzuna's
	// attribution).
	shownKeys := make([]posting.Key, 0, len(shown))
	for _, s := range shown {
		shownKeys = append(shownKeys, s.Key)
	}
	for _, n := range posting.SourceNotes(shownKeys) {
		fmt.Fprintf(&b, "%s\n\n", n)
	}
	fmt.Fprintf(&b, "New today: %d | Dropped today: %d | Dead today: %d\n", c.New, c.Dropped, c.Dead)
	var unchecked []string
	for _, u := range c.CouldNotCheck {
		if u.N > 0 {
			unchecked = append(unchecked, fmt.Sprintf("%d %s", u.N, Escape(u.Cause, 80)))
		}
	}
	if len(unchecked) > 0 {
		fmt.Fprintf(&b, "\nKept without a check, could not check: %s\n", strings.Join(unchecked, ", "))
	}
	if c.AwaitingTriage > 0 {
		fmt.Fprintf(&b, "\nAwaiting triage: %d (not in this digest; later runs triage them, up to advance_per_run each)\n", c.AwaitingTriage)
	}
	if c.NotesDeferred > 0 {
		fmt.Fprintf(&b, "\nNotes deferred: %d scored posting(s) (held back, not in this digest until a later run explains them: each waits on the notes budget or on a known relevance)\n", c.NotesDeferred)
	}
	if c.ClockBehind > 0 {
		fmt.Fprintf(&b, "\nNot aged: the ledger holds events stamped ahead of this run's clock, so %d board(s) left the postings they no longer list as they were (none was missed or marked dead) until the clock passes them; the clock is behind, or those events came from a clock that ran ahead\n", c.ClockBehind)
	}
	if c.MassDead > 0 {
		fmt.Fprintf(&b, "\nDied after a mass hold: %d posting(s) whose boards stopped listing them at once and never listed them again (`vani runs failures` names the boards)\n", c.MassDead)
	}
	if c.ShortDead > 0 {
		fmt.Fprintf(&b, "\nDied after a short listing: %d posting(s) their board's short or windowed listing had left out and still did not list when the hold ended (expected closures on a board that lists short, or whose search covers only recent or top results; not a failure)\n", c.ShortDead)
	}
	if c.MassHeld != "" {
		fmt.Fprintf(&b, "\n%s\n", Escape(c.MassHeld, 4*maxFieldRunes))
	}
	if line := pausedFooterLine(recs, vis); line != "" {
		fmt.Fprintf(&b, "\n%s\n", line)
	}
	if staleWithheld > 0 {
		fmt.Fprintf(&b, "\nStale new roles withheld: %d role(s) older than %s (still in the ledger; saved and applied ones included: `vani jobs list --view all`)\n", staleWithheld, formatAgeCap(newMaxAge))
	}
	if c.BoardAttention != "" {
		fmt.Fprintf(&b, "\n%s\n", Escape(c.BoardAttention, 4*maxFieldRunes))
	}
	boardSection := func(title string, lines []string, total int) {
		n := max(total, len(lines))
		if n == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s (%d)\n", title, n)
		for i, l := range lines {
			if i == maxStaleLines {
				break
			}
			fmt.Fprintf(&b, "- %s\n", Escape(l, maxFieldRunes))
		}
		if shown := min(len(lines), maxStaleLines); n > shown {
			fmt.Fprintf(&b, "- …and %d more (`vani status`)\n", n-shown)
		}
	}
	boardSection("Boards not being read: their roles here are not refreshed and new ones are not found", c.StaleBoards, c.StaleCount)
	boardSection("Boards that list nothing now though they listed before", c.EmptyBoards, c.EmptyCount)
	return b.String(), keys, shown
}

// unverifiedLabel returns the inline status reason shown beside a saved role
// that failed active visibility, or "" when verified active.
func unverifiedLabel(reason pipeline.VisibilityReason) string {
	switch reason {
	case pipeline.VisibilityHeld:
		return "held"
	case pipeline.VisibilityAbsent:
		return "absent"
	case pipeline.VisibilityBoardStale:
		return "board stale"
	case pipeline.VisibilityPartialStale:
		return "unrefreshed"
	default:
		return ""
	}
}

// pausedFooterLine summarizes open roles currently paused from New, Top open,
// and Explore due to absence, holds, stale boards, or unrefreshed partial
// ingests. Returns "" when no open role is paused.
func pausedFooterLine(recs []ledger.Record, vis pipeline.VisibilityOptions) string {
	var total, absent, held, stale, partial int
	for _, r := range recs {
		switch r.Status {
		case posting.Dead, posting.Dropped, posting.Duplicate:
			continue
		}
		switch pipeline.SurfaceVisibility(r, vis) {
		case pipeline.VisibilityAbsent:
			total++
			absent++
		case pipeline.VisibilityHeld:
			total++
			held++
		case pipeline.VisibilityBoardStale:
			total++
			stale++
		case pipeline.VisibilityPartialStale:
			total++
			partial++
		}
	}
	if total == 0 {
		return ""
	}
	var parts []string
	if absent > 0 {
		parts = append(parts, fmt.Sprintf("%d absent", absent))
	}
	if held > 0 {
		parts = append(parts, fmt.Sprintf("%d held", held))
	}
	if stale > 0 {
		parts = append(parts, fmt.Sprintf("%d on stale boards", stale))
	}
	if partial > 0 {
		parts = append(parts, fmt.Sprintf("%d unrefreshed", partial))
	}
	return fmt.Sprintf("Paused (unverified): %d open role(s) (%s)", total, strings.Join(parts, ", "))
}

// writeBrief lists a role that is not new today: title, company, where, link,
// its relevance, its key (for `vani audit`) and, for a dropped role, why.
func writeBrief(b *strings.Builder, r ledger.Record, res jobinsight.Result, dropClass string) {
	p := r.Posting
	fmt.Fprintf(b, "- **%s** at %s (%s): %s\n", Escape(p.Title, maxFieldRunes), Escape(p.Company, maxFieldRunes), Where(p), linkLine(p.URL))
	fmt.Fprintf(b, "  - Relevance %s · priority %s · key `%s`%s\n", strconv.FormatFloat(res.Relevance, 'f', 0, 64),
		strconv.FormatFloat(res.Score, 'f', 1, 64), codeSpan(string(r.Key)), viaSource(r.Key, r.Posting.SourceHost))
	if dropClass != "" {
		fmt.Fprintf(b, "  - Dropped: %s\n", Escape(dropClass, 80))
	}
}

// viaSource is " · via Dice" for a job board's row (posting.SourceOfPosting), else "".
func viaSource(k posting.Key, sourceHost string) string {
	if src := posting.SourceOfPosting(k, sourceHost); src.Name != "" {
		return " · via " + src.Name
	}
	return ""
}

// hydrate is Options.Hydrate for a record whose text must be read back: the
// record with its text, or false when it cannot be.
func (o Options) hydrate(r ledger.Record) (ledger.Record, bool) {
	if o.Hydrate == nil {
		return r, false
	}
	full, ok := o.Hydrate(r)
	if !ok || full.BodyEvicted {
		return r, false
	}
	return full, true
}

// writeUnscored is writeBrief for a role whose text was not loaded: it names
// the role and says it was not scored, rather than showing a score computed on
// an empty description.
func writeUnscored(b *strings.Builder, r ledger.Record, dropClass string) {
	p := r.Posting
	fmt.Fprintf(b, "- **%s** at %s (%s): %s\n", Escape(p.Title, maxFieldRunes), Escape(p.Company, maxFieldRunes), Where(p), linkLine(p.URL))
	fmt.Fprintf(b, "  - not scored: text not loaded · key `%s`%s\n", codeSpan(string(r.Key)), viaSource(r.Key, r.Posting.SourceHost))
	if dropClass != "" {
		fmt.Fprintf(b, "  - Dropped: %s\n", Escape(dropClass, 80))
	}
}

// codeSpan makes s safe inside a Markdown code span, where nothing but a
// backtick is special: it drops backticks, whitespace and control characters
// and keeps at most maxFieldRunes, so the key reads back exactly as stored.
func codeSpan(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r == '`' || unicode.IsSpace(r) || unicode.IsControl(r) {
			continue
		}
		if n == maxFieldRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// Where is a posting's location for the digest, escaped: the places and
// remote scope the board's location names ("El Paso, TX · Remote (US)"), or
// the board's text as written when nothing in it is recognised.
func Where(p posting.Posting) string {
	if s := location.Parse(p.Location, p.Remote).String(); s != "" {
		return Escape(s, maxFieldRunes)
	}
	if s := Escape(p.Location, maxFieldRunes); s != "" {
		return s
	}
	return "location not listed"
}

// writeRole renders one role in full, reading effective triage from sc.
func writeRole(b *strings.Builder, r ledger.Record, sc *scorer) {
	p := r.Posting
	fmt.Fprintf(b, "### %s at %s\n\n", Escape(p.Title, maxFieldRunes), Escape(p.Company, maxFieldRunes))

	fmt.Fprintf(b, "- Where: %s\n", Where(p))
	if pay := payLine(p); pay != "" {
		fmt.Fprintf(b, "- Pay: %s\n", pay)
	}
	fmt.Fprintf(b, "- Link: %s\n", linkLine(p.URL))
	if src := posting.SourceOfPosting(r.Key, r.Posting.SourceHost); src.Name != "" {
		fmt.Fprintf(b, "- Source: %s\n", src.Name)
	}

	if cov, ok := Coverage(r); ok {
		fmt.Fprintf(b, "- Must-have coverage: %s%%\n", strconv.FormatFloat(cov, 'f', 0, 64))
	} else if CoverageUnknown(r) {
		b.WriteString("- Must-have coverage: unknown (DevPrism found no must-haves)\n")
	} else {
		b.WriteString("- Must-have coverage: not scored\n")
	}
	for _, slot := range TriageSlots {
		if v := sc.c.SlotFor(r, slot).Value; v != "" {
			fmt.Fprintf(b, "- %s: %s\n", slot, Escape(v, 80))
		}
	}
	if v := strings.TrimSpace(r.Annotations[ledger.AnnLCA]); v != "" {
		fmt.Fprintf(b, "- Sponsorship history: %s\n", Escape(v, 120))
	}
	if v := strings.TrimSpace(r.Annotations[ledger.AnnEmployer]); v != "" {
		line := Escape(v, 200)
		if rank, ok := Rank(r); ok {
			if cov, ok := Coverage(r); ok && rank > cov {
				line += " (ranked up: the active track prefers this kind of employer)"
			}
		}
		fmt.Fprintf(b, "- Employer: %s\n", line)
	}
	if sc.c.IsUnsure(r) {
		fmt.Fprintf(b, "- Why unsure: %s\n", WhyUnsure(r.Annotations))
	} else if strings.TrimSpace(r.Annotations[ledger.AnnTriagePrefix+"skipped"]) != "" {
		fmt.Fprintf(b, "- Triage: %s\n", WhyUnsure(r.Annotations))
	}
	if v := strings.TrimSpace(r.Annotations[ledger.AnnTriagePartialOutage]); v != "" {
		slots := strings.ReplaceAll(v, ",", ", ")
		fmt.Fprintf(b, "- Partial triage: %s unavailable (`vani retriage --partial --include-digested` to retry)\n", Escape(slots, 120))
	}
	if ex := strings.TrimSpace(r.Annotations[ledger.AnnExplanation]); ex != "" {
		fmt.Fprintf(b, "\n%s\n", Escape(ex, maxExplainLen))
	}
	b.WriteString("\n")
}

// payLine is the pay a posting states (jobinsight.PostingPay), one short
// range per currency ("USD 120k–160k/yr; EUR 100k–120k/yr"), or "" when it
// states none. It is read from posting text, so it is escaped like any other
// posting field.
func payLine(p posting.Posting) string {
	pays := jobinsight.PostingPay(p)
	parts := make([]string, 0, len(pays))
	for _, p := range pays {
		parts = append(parts, p.Short())
	}
	return Escape(strings.Join(parts, "; "), maxFieldRunes)
}

// WhyUnsure names the triage slots that could not decide (or why triage was
// skipped), from a record's annotations.
func WhyUnsure(ann map[string]string) string {
	if skipped := strings.TrimSpace(ann[ledger.AnnTriagePrefix+"skipped"]); skipped != "" {
		if skipped == "empty_description" {
			return "triage skipped: description empty or too short"
		}
		return "triage skipped: " + Escape(skipped, 80)
	}
	var parts []string
	var slots []string
	for k := range ann {
		if s, ok := strings.CutPrefix(k, "triage."); ok {
			if s, ok := strings.CutSuffix(s, ".reading"); ok && s != "" {
				slots = append(slots, s)
			}
		}
	}
	slices.Sort(slots)
	for _, s := range slots {
		reading := strings.TrimSpace(ann["triage."+s+".reading"])
		if reading == "" || reading == "answered" {
			continue
		}
		parts = append(parts, Escape(s, 40)+" read as "+Escape(reading, 80))
	}
	if len(parts) == 0 {
		// Every recorded slot answered (a ruled slot missing from the answer
		// leaves no reading): the triage's own reason, when it kept one, says
		// what could not decide.
		if why := strings.TrimSpace(ann[ledger.AnnTriageUnsure]); why != "" {
			return Escape(why, 120)
		}
		return "no triage reading recorded"
	}
	return strings.Join(parts, "; ")
}

// linkLine renders an http(s) URL as an autolink and refuses anything else, so
// a javascript: or data: URL from a board never becomes clickable.
func linkLine(raw string) string {
	u, ok := HTTPURL(raw)
	if !ok {
		return "(no valid link)"
	}
	return "<" + u + ">"
}

// HTTPURL returns raw trimmed when it is an absolute http(s) URL with a host
// and no whitespace, control characters or angle brackets; anything else (a
// javascript: or data: URL from a board) is refused. Every surface that makes
// a posting's link clickable goes through it.
func HTTPURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '<' || r == '>' }) {
		return "", false
	}
	return raw, true
}

// Escape makes untrusted text inert in Markdown: it flattens whitespace and
// control characters to single spaces, truncates to maxRunes, and
// backslash-escapes every Markdown and HTML metacharacter.
func Escape(s string, maxRunes int) string {
	var b strings.Builder
	n := 0
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			space = b.Len() > 0
			continue
		}
		if n >= maxRunes {
			b.WriteString("…")
			return b.String()
		}
		if space {
			b.WriteByte(' ')
			n++
			space = false
		}
		if strings.ContainsRune("\\`*_{}[]()<>#+-.!|~&:=\"'$%^", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// Write renders the digest and writes stateDir/digests/YYYY-MM-DD.md
// atomically. It returns the path and the keys of the new roles the file
// includes; m is the user's Jobs marks, as for Render.
func Write(stateDir string, date time.Time, recs []ledger.Record, m map[posting.Key]marks.Mark, c Counts) (string, []posting.Key, error) {
	return WriteWith(stateDir, date, recs, m, c, Options{})
}

// WriteWith is Write with o's ranking inputs.
func WriteWith(stateDir string, date time.Time, recs []ledger.Record, m map[posting.Key]marks.Mark, c Counts, o Options) (string, []posting.Key, error) {
	path, keys, _, err := WriteShown(stateDir, date, recs, m, c, o)
	return path, keys, err
}

// WriteShown is WriteWith that also returns the roles the written file lists
// (RenderShown). When no file is written (nothing new, and today's digest
// exists) shown is nil: nothing new was put in front of the owner.
func WriteShown(stateDir string, date time.Time, recs []ledger.Record, m map[posting.Key]marks.Mark, c Counts, o Options) (string, []posting.Key, []Shown, error) {
	if stateDir == "" {
		return "", nil, nil, errors.New("digest: empty state dir")
	}
	md, keys, shown := RenderShown(recs, m, date, c, o)
	dir := filepath.Join(stateDir, "digests")
	stem := date.Format("2006-01-02")
	if path := filepath.Join(dir, stem+".md"); len(keys) == 0 {
		if _, err := os.Lstat(path); err == nil {
			// Nothing new, and today's digest already exists: leave it alone.
			return path, nil, nil, nil
		}
	}
	path, keys, err := writeFile(dir, stem, md, keys)
	if err != nil {
		return "", nil, nil, err
	}
	return path, keys, shown, nil
}

func writeFile(dir, stem, md string, keys []posting.Key) (string, []posting.Key, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("digest: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".digest-*.tmp")
	if err != nil {
		return "", nil, fmt.Errorf("digest: %w", err)
	}
	name := tmp.Name()
	if _, err := tmp.WriteString(md); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return "", nil, fmt.Errorf("digest: %w", err)
	}
	if err := atomicfile.Sync(tmp); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return "", nil, fmt.Errorf("digest: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return "", nil, fmt.Errorf("digest: %w", err)
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return "", nil, fmt.Errorf("digest: %w", err)
	}
	// Link (not rename) so an existing digest is never overwritten: a second
	// run on the same day, whose earlier roles are already Digested, gets
	// YYYY-MM-DD-2.md instead of erasing the first file.
	defer os.Remove(name)
	for n := 1; n <= maxSameDay; n++ {
		target := filepath.Join(dir, stem+".md")
		if n > 1 {
			target = filepath.Join(dir, fmt.Sprintf("%s-%d.md", stem, n))
		}
		err := os.Link(name, target)
		if err == nil {
			// The link is the digest's only name until this sync: without it a
			// crash can lose the file after the caller marks its roles digested.
			if err := atomicfile.SyncDir(dir); err != nil {
				return "", nil, fmt.Errorf("digest: %s written, but syncing its directory failed: %w", filepath.Base(target), err)
			}
			return target, keys, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", nil, fmt.Errorf("digest: %w", err)
		}
	}
	return "", nil, fmt.Errorf("digest: more than %d digests for %s", maxSameDay, stem)
}
