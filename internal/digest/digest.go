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
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/location"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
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
// hid in Jobs. Ages are measured from the present; Render measures them from
// its date.
func Select(recs []ledger.Record, m map[posting.Key]marks.Mark) []ledger.Record {
	return selectAt(recs, m, time.Now(), Options{})
}

// Options carry what the digest cannot compute itself.
type Options struct {
	// Semantic returns a role's calibrated 0-1 similarity to the knowledge
	// base, or false when none is cached for it (the ranker then takes its
	// prior: unknown is never scored as 0). Nil means no embeddings.
	Semantic func(r ledger.Record) (float64, bool)
	// Rules demote a kept role whose triage reading matches one (drop rules
	// it passed under their threshold, and rank penalties); TitleRank is the
	// title signals' Rank, nil for none. The same as `vani jobs` applies.
	Rules     []jobinsight.DropRule
	TitleRank func(title string) int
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

	// StaleBoardPrefixes is the complete set of stale board key prefixes
	// (sources.Board.KeyPrefix, e.g. "gh:acme:", "wd:tenant:site:") from board
	// health. Postings from these boards are omitted from New, Top open, and
	// Explore, and annotated as unverified under Saved.
	StaleBoardPrefixes map[string]bool

	// PartialIngestTTL is how long a posting.Page partial-ingest record
	// (browser scrape / inbox ingest, whose board token ends in
	// config.ScrapeSuffix) remains eligible for the digest without being
	// re-seen. Zero or negative uses DefaultPartialIngestTTL (14 days).
	PartialIngestTTL time.Duration
}

// Bounds and defaults for Options.
const (
	MaxTopOpen = 50
	MaxExplore = 10

	// DefaultPartialIngestTTL is the default freshness window for posting.Page
	// partial-ingest records that have no full-listing absence pass.
	DefaultPartialIngestTTL = 14 * 24 * time.Hour

	// topOpenHalfLifeDays and topOpenDecayFloor shape the gentle age decay
	// applied to Result.Relevance in Top open: strong roles remain visible for
	// several weeks while stale postings gradually rotate below fresher peers.
	topOpenHalfLifeDays = 45.0
	topOpenDecayFloor   = 0.25
)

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
	c.Semantic, c.DropRules, c.TitleRank, c.AgeNeutral, c.KBMatch = o.Semantic, o.Rules, o.TitleRank, o.AgeNeutral, o.KBMatch
	c.HalfLifeDays, c.Weights, c.EscalateBelowP, c.Manual = o.HalfLifeDays, o.Weights, o.EscalateBelowP, o.Manual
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

// digestFilter evaluates digest-local eligibility for a single render date:
// records that are absent, mass-held, on a stale board, or expired partial
// ingests are omitted from New, Top open, and Explore, and annotated in Saved.
type digestFilter struct {
	now           time.Time
	stalePrefixes map[string]bool
	partialTTL    time.Duration
}

func newDigestFilter(now time.Time, o Options) digestFilter {
	ttl := o.PartialIngestTTL
	if ttl <= 0 {
		ttl = DefaultPartialIngestTTL
	}
	var stale map[string]bool
	if len(o.StaleBoardPrefixes) > 0 {
		stale = make(map[string]bool, len(o.StaleBoardPrefixes))
		for p, ok := range o.StaleBoardPrefixes {
			if !ok {
				continue
			}
			p = strings.ToLower(strings.TrimSpace(p))
			if strings.Trim(p, ":") == "" {
				continue
			}
			if !strings.HasSuffix(p, ":") {
				p += ":"
			}
			stale[p] = true
		}
	}
	return digestFilter{now: now, stalePrefixes: stale, partialTTL: ttl}
}

func (f digestFilter) isStaleBoard(k posting.Key) bool {
	if len(f.stalePrefixes) == 0 {
		return false
	}
	s := strings.ToLower(string(k))
	i1 := strings.IndexByte(s, ':')
	if i1 < 0 {
		return false
	}
	i2 := strings.IndexByte(s[i1+1:], ':')
	if i2 < 0 {
		return false
	}
	end2 := i1 + 1 + i2 + 1
	if f.stalePrefixes[s[:end2]] {
		return true
	}
	if i3 := strings.IndexByte(s[end2:], ':'); i3 >= 0 {
		if f.stalePrefixes[s[:end2+i3+1]] {
			return true
		}
	}
	return false
}

func isPartialIngest(r ledger.Record) bool {
	if r.Key.ATS() != posting.Page && r.Posting.ATS != posting.Page {
		return false
	}
	parts := strings.SplitN(string(r.Key), ":", 3)
	if len(parts) < 2 {
		return false
	}
	return strings.HasSuffix(strings.ToLower(parts[1]), config.ScrapeSuffix)
}

func (f digestFilter) isPartialIngestExpired(r ledger.Record) bool {
	if !isPartialIngest(r) {
		return false
	}
	seen := r.Posting.SeenAt
	if seen.IsZero() || seen.After(f.now.Add(pipeline.MaxStampAhead)) {
		seen = r.FirstSeen
	}
	if seen.IsZero() || seen.After(f.now) {
		return false
	}
	return f.now.Sub(seen) > f.partialTTL
}

func isMassHeld(r ledger.Record) bool {
	return strings.TrimSpace(r.Annotations[pipeline.MassMissedSinceKey]) != ""
}

// eligible reports whether r is currently verified and eligible for New,
// Top open, and Explore.
func (f digestFilter) eligible(r ledger.Record) bool {
	if r.MissedRuns > 0 {
		return false
	}
	if isMassHeld(r) {
		return false
	}
	if f.isStaleBoard(r.Key) {
		return false
	}
	if f.isPartialIngestExpired(r) {
		return false
	}
	return true
}

// unverifiedNote returns a human-readable status note for a saved role that is
// absent, held, on a stale board, or an expired partial ingest, or "" when
// verified. Callers must pass the returned text through Escape.
func (f digestFilter) unverifiedNote(r ledger.Record) string {
	var reasons []string
	switch {
	case isMassHeld(r):
		reasons = append(reasons, "held after board absence")
	case r.MissedRuns > 0:
		reasons = append(reasons, "absent from last board listing")
	}
	if f.isStaleBoard(r.Key) {
		reasons = append(reasons, "stale board")
	}
	if f.isPartialIngestExpired(r) {
		reasons = append(reasons, "partial ingest expired")
	}
	if len(reasons) == 0 {
		return ""
	}
	return "unverified: " + strings.Join(reasons, "; ")
}

func selectAt(recs []ledger.Record, m map[posting.Key]marks.Mark, now time.Time, o Options) []ledger.Record {
	return selectWith(recs, m, newScorer(recs, m, now, o), newDigestFilter(now, o))
}

// Listable reports whether a role carrying mark can be listed in the digest:
// only a role the owner hid in Jobs never is. The listing (selectWith) and the
// footer's held-back count both ask this one question.
func Listable(mark marks.Mark) bool { return mark != marks.Hidden }

func selectWith(recs []ledger.Record, m map[posting.Key]marks.Mark, sc *scorer, f digestFilter) []ledger.Record {
	var out []ledger.Record
	for _, r := range recs {
		if (r.Status == posting.Explained || r.Status == posting.Unsure) && Listable(m[r.Key]) && f.eligible(r) {
			out = append(out, r)
		}
	}
	sortDigest(out, sc)
	return out
}

// topOpenAgeDays returns the posting's age in whole days for Top open decay:
// 0 when the date is unknown/zero or skewed into the future.
func topOpenAgeDays(r ledger.Record, sc *scorer) int {
	at, _, _ := jobinsight.FreshAge(r.Posting.PostedAt, r.FirstSeen, sc.c.FirstCrawl[jobinsight.BoardOf(string(r.Key))], sc.c.Now)
	if at.IsZero() {
		return 0
	}
	return max(jobinsight.AgeDays(at, sc.c.Now), 0)
}

func topOpenDecay(ageDays int) float64 {
	if ageDays <= 0 {
		return 1
	}
	return topOpenDecayFloor + (1-topOpenDecayFloor)*math.Exp2(-float64(ageDays)/topOpenHalfLifeDays)
}

// topOpen is up to n roles already digested, still listed, verified, and not
// marked (saved roles have their own section; hidden and applied ones are
// done), ordered by gently age-decayed Relevance, then jobinsight.CompareRelevance,
// diversified (jobinsight.Diversify). similar counts, per listed role, the roles
// collapsed into it.
func topOpen(recs []ledger.Record, m map[posting.Key]marks.Mark, sc *scorer, f digestFilter, n int) (top []ledger.Record, similar map[posting.Key]int) {
	if n <= 0 {
		return nil, nil
	}
	var out []ledger.Record
	for _, r := range recs {
		if r.Status == posting.Digested && m[r.Key] == marks.None && f.eligible(r) {
			out = append(out, r)
		}
	}
	decayed := make(map[posting.Key]float64, len(out))
	for _, r := range out {
		decayed[r.Key] = sc.score(r).Relevance * topOpenDecay(topOpenAgeDays(r, sc))
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		da, db := decayed[a.Key], decayed[b.Key]
		if !math.IsNaN(da) && !math.IsNaN(db) && da != db {
			return da > db
		}
		return jobinsight.CompareRelevance(sc.score(a), sc.score(b), string(a.Key), string(b.Key)) < 0
	})
	rows := diverse(out)
	top = make([]ledger.Record, 0, min(n, len(rows)))
	similar = map[posting.Key]int{}
	for _, row := range rows[:min(n, len(rows))] {
		top = append(top, out[row.Index])
		similar[out[row.Index].Key] = len(row.Similar)
	}
	return top, similar
}

// diverse is jobinsight.Diversify over an ordered list of roles: duplicates
// collapse and one company leads at most a few rows. Both lists the digest
// shapes this way (new ranked roles, Top open) go through it.
func diverse(recs []ledger.Record) []jobinsight.DiverseRow {
	return jobinsight.Diversify(len(recs),
		func(i int) string { return recs[i].Posting.Company },
		func(i int) string { return recs[i].Posting.Title },
		jobinsight.DiversityPerCompany, jobinsight.DiversityWindow)
}

// writeSimilar says how many roles a row stands for besides itself.
func writeSimilar(b *strings.Builder, n int) {
	if n > 0 {
		fmt.Fprintf(b, "- Similar: %d more listing(s) of this title at this company\n", n)
	}
}

// explore picks up to belowFold digested roles and up to dropped dropped roles,
// all unmarked and verified (a marked role is already judged, and a saved one
// is listed under Saved) and none in skip, each pool ordered by a hash of the
// date and the key: random to the ranking, the same for a given day.
func explore(recs []ledger.Record, m map[posting.Key]marks.Mark, date time.Time, f digestFilter, skip map[posting.Key]bool, belowFold, dropped int) []explored {
	var fold, drop []ledger.Record
	for _, r := range recs {
		if !f.eligible(r) {
			continue
		}
		switch {
		case r.Status == posting.Digested && m[r.Key] == marks.None && !skip[r.Key]:
			fold = append(fold, r)
		case r.Status == posting.Dropped && m[r.Key] == marks.None:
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
// annotations (the folded record keeps no event reason): the backend that read
// it ("title" for a title reading) and the slot of the first drop rule its
// readings match, as "title:role_fit". It never names the rule's value: rule
// values can reveal the owner's work authorization (rankconfig.go), and the
// class reaches the digest and the feedback log. "" for a record that is not
// dropped.
func DropClass(r ledger.Record, rules []jobinsight.DropRule) string {
	if r.Status != posting.Dropped {
		return ""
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

// sortDigest orders out by jobinsight.Score, built from the whole ledger (so
// the first-crawl and company-marks parts see every posting) and the marks.
// The digest has no keyword vocabulary, so that part takes its prior for every
// role alike; the embedding part, rules and title signals come from Options, as
// `vani jobs` applies them. A role DevPrism did not score stays behind the scored
// ones: Render lists them under "Not ranked" or "Coverage unknown", each still in this priority order.
func sortDigest(out []ledger.Record, sc *scorer) {
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if IsUnsure(a) != IsUnsure(b) {
			return !IsUnsure(a)
		}
		_, oka := Rank(a)
		_, okb := Rank(b)
		if oka != okb {
			return oka
		}
		return jobinsight.ComparePriority(sc.score(a), sc.score(b), string(a.Key), string(b.Key)) < 0
	})
}

// IsUnsure reports whether triage could not decide this posting. The pipeline
// keeps scoring unsure postings, so after scoring their status is Scored or
// Explained and the flag lives on as the "triage.unsure" annotation.
func IsUnsure(r ledger.Record) bool { return jobinsight.IsUnsure(r) }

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
	f := newDigestFilter(date, o)
	sel := selectWith(recs, m, sc, f)
	suppressed := countSuppressed(recs, m, f, o)
	var shown []Shown
	show := func(r ledger.Record, section string) {
		// A record still without its text (a saved closed role whose body could
		// not be read back) is listed, but its score would be one computed on an
		// empty description, so none is recorded.
		s := Shown{Key: r.Key, Section: section, Position: len(shown) + 1, Status: r.Status,
			DropClass: DropClass(r, o.Rules), NotScored: r.BodyEvicted}
		if !r.BodyEvicted {
			s.Result = sc.score(r)
		}
		shown = append(shown, s)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Vani digest %s\n\n", date.Format("2006-01-02"))

	// Select puts scored roles before unscored ones, so splitting keeps order.
	var ranked, unranked, covUnknown, unsure []ledger.Record
	for _, r := range sel {
		_, ok := Rank(r)
		switch {
		case IsUnsure(r):
			unsure = append(unsure, r)
		case ok:
			ranked = append(ranked, r)
		case CoverageUnknown(r):
			covUnknown = append(covUnknown, r)
		default:
			unranked = append(unranked, r)
		}
	}
	keys := make([]posting.Key, 0, len(sel))

	if len(sel) == 0 {
		b.WriteString("No new roles today.\n\n")
	}
	if len(ranked) > 0 {
		fmt.Fprintf(&b, "## Ranked roles (%d)\n\n", len(ranked))
		// Shaped for reading (jobinsight.Diversify): a duplicate listing folds into
		// its first row, yet every role is still returned as new so it is marked
		// Digested and does not come back tomorrow.
		for _, row := range diverse(ranked) {
			r := ranked[row.Index]
			writeRoleSimilar(&b, r, len(row.Similar))
			keys = append(keys, r.Key)
			show(r, SectionRanked)
			for _, i := range row.Similar {
				keys = append(keys, ranked[i].Key)
			}
		}
	}
	// A posting explained without a rank was never scored (scoring off, or
	// a record from before it was on). Heading it as ranked would let a
	// skipped stage pass for a ranking.
	if len(unranked) > 0 {
		fmt.Fprintf(&b, "## Not ranked (%d)\n\n", len(unranked))
		b.WriteString("DevPrism did not score these, so they have no must-have coverage; they are listed by priority alone.\n\n")
		for _, r := range unranked {
			writeRole(&b, r)
			keys = append(keys, r.Key)
			show(r, SectionUnranked)
		}
	}
	// Scored, but the posting names no must-have to measure: coverage is
	// unknown, which is not the same as never scored.
	if len(covUnknown) > 0 {
		fmt.Fprintf(&b, "## Coverage unknown (%d)\n\n", len(covUnknown))
		b.WriteString("DevPrism scored these but found no must-haves in the posting, so there is no coverage to rank by; they are listed by priority alone.\n\n")
		for _, r := range covUnknown {
			writeRole(&b, r)
			keys = append(keys, r.Key)
			show(r, SectionCoverageUnknown)
		}
	}
	if len(unsure) > 0 {
		fmt.Fprintf(&b, "## Unsure (%d)\n\n", len(unsure))
		b.WriteString("Triage could not decide these; they are kept for you to judge.\n\n")
		for _, r := range unsure {
			writeRole(&b, r)
			keys = append(keys, r.Key)
			show(r, SectionUnsure)
		}
	}
	top, similar := topOpen(recs, m, sc, f, min(o.TopOpen, MaxTopOpen))
	if len(top) > 0 {
		fmt.Fprintf(&b, "## Top open (%d)\n\n", len(top))
		b.WriteString("The best roles listed before and still open, by fit with gentle age decay so strong roles stay visible for weeks without pinning stale postings indefinitely.\n\n")
		for _, r := range top {
			writeBrief(&b, r, sc.score(r), "")
			if n := similar[r.Key]; n > 0 {
				fmt.Fprintf(&b, "  - Similar: %d more listing(s) of this title at this company\n", n)
			}
			show(r, SectionTopOpen)
		}
		b.WriteString("\n")
	}
	skip := make(map[posting.Key]bool, len(top))
	for _, r := range top {
		skip[r.Key] = true
	}
	if ex := explore(recs, m, date, f, skip, min(o.ExploreBelowFold, MaxExplore), min(o.ExploreDropped, MaxExplore)); len(ex) > 0 {
		fmt.Fprintf(&b, "## Explore (%d)\n\n", len(ex))
		b.WriteString("Picked at random from roles ranked lower and roles that were dropped, so Vani can learn what it misses. Judge one with `vani audit answer --key KEY --verdict yes|maybe|no --source STRATUM --p-select P`, using the stratum and p_select on its row.\n\n")
		for _, x := range ex {
			r := x.rec
			if r.BodyEvicted {
				full, ok := o.hydrate(r)
				if !ok {
					writeUnscored(&b, r, DropClass(r, o.Rules))
					fmt.Fprintf(&b, "  - Drawn: stratum `%s` · p_select %s\n", x.source, strconv.FormatFloat(x.p, 'g', 6, 64))
					shown = append(shown, Shown{Key: r.Key, Section: SectionExplore, Position: len(shown) + 1, Status: r.Status,
						DropClass: DropClass(r, o.Rules), Source: x.source, PSelect: x.p, NotScored: true})
					continue
				}
				r = full
			}
			writeBrief(&b, r, sc.score(r), DropClass(r, o.Rules))
			fmt.Fprintf(&b, "  - Drawn: stratum `%s` · p_select %s\n", x.source, strconv.FormatFloat(x.p, 'g', 6, 64))
			shown = append(shown, Shown{Key: r.Key, Section: SectionExplore, Position: len(shown) + 1, Status: r.Status,
				DropClass: DropClass(r, o.Rules), Result: sc.score(r), Source: x.source, PSelect: x.p})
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
			line := fmt.Sprintf("- %s at %s: %s", Escape(r.Posting.Title, maxFieldRunes), Escape(r.Posting.Company, maxFieldRunes), linkLine(r.Posting.URL))
			if note := f.unverifiedNote(r); note != "" {
				line += " (" + Escape(note, maxFieldRunes) + ")"
			}
			fmt.Fprintf(&b, "%s\n", line)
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
	if c.BoardAttention != "" {
		fmt.Fprintf(&b, "\n%s\n", Escape(c.BoardAttention, 4*maxFieldRunes))
	}
	if suppressed > 0 {
		fmt.Fprintf(&b, "\nSuppressed unverified roles: %d (absent, held, stale-board, or expired partial-ingest postings hidden from this digest)\n", suppressed)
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

// countSuppressed counts candidate roles for New, Top open (when enabled), and
// Explore (when enabled) that digestFilter omitted as unverified.
func countSuppressed(recs []ledger.Record, m map[posting.Key]marks.Mark, f digestFilter, o Options) int {
	wantDigested := o.TopOpen > 0 || o.ExploreBelowFold > 0
	wantDropped := o.ExploreDropped > 0
	n := 0
	for _, r := range recs {
		candidate := false
		switch {
		case (r.Status == posting.Explained || r.Status == posting.Unsure) && Listable(m[r.Key]):
			candidate = true
		case wantDigested && r.Status == posting.Digested && m[r.Key] == marks.None:
			candidate = true
		case wantDropped && r.Status == posting.Dropped && m[r.Key] == marks.None:
			candidate = true
		}
		if candidate && !f.eligible(r) {
			n++
		}
	}
	return n
}

// writeBrief lists a role that is not new today: title, company, where, link,
// its relevance, its key (for `vani audit`) and, for a dropped role, why.
func writeBrief(b *strings.Builder, r ledger.Record, res jobinsight.Result, dropClass string) {
	p := r.Posting
	fmt.Fprintf(b, "- **%s** at %s (%s): %s\n", Escape(p.Title, maxFieldRunes), Escape(p.Company, maxFieldRunes), Where(p), linkLine(p.URL))
	fmt.Fprintf(b, "  - Relevance %s · priority %s · key `%s`%s\n", strconv.FormatFloat(res.Relevance, 'f', 0, 64),
		strconv.FormatFloat(res.Score, 'f', 1, 64), codeSpan(string(r.Key)), viaSource(r.Key))
	if dropClass != "" {
		fmt.Fprintf(b, "  - Dropped: %s\n", Escape(dropClass, 80))
	}
}

// viaSource is " · via Dice" for a job board's row (posting.SourceOf), else "".
func viaSource(k posting.Key) string {
	if src := posting.SourceOf(k); src.Name != "" {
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
	fmt.Fprintf(b, "  - not scored: text not loaded · key `%s`%s\n", codeSpan(string(r.Key)), viaSource(r.Key))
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

func writeRole(b *strings.Builder, r ledger.Record) { writeRoleSimilar(b, r, 0) }

// writeRoleSimilar is writeRole for a row that stands for similar more roles.
func writeRoleSimilar(b *strings.Builder, r ledger.Record, similar int) {
	p := r.Posting
	fmt.Fprintf(b, "### %s at %s\n\n", Escape(p.Title, maxFieldRunes), Escape(p.Company, maxFieldRunes))

	fmt.Fprintf(b, "- Where: %s\n", Where(p))
	if pay := payLine(p); pay != "" {
		fmt.Fprintf(b, "- Pay: %s\n", pay)
	}
	fmt.Fprintf(b, "- Link: %s\n", linkLine(p.URL))
	if src := posting.SourceOf(r.Key); src.Name != "" {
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
		if v := strings.TrimSpace(r.Annotations["triage."+slot]); v != "" {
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
	if IsUnsure(r) {
		fmt.Fprintf(b, "- Why unsure: %s\n", WhyUnsure(r.Annotations))
	}
	writeSimilar(b, similar)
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

// WhyUnsure names the triage slots that could not decide, from a record's
// annotations.
func WhyUnsure(ann map[string]string) string {
	var parts []string
	var slots []string
	for k := range ann {
		if s, ok := strings.CutPrefix(k, "triage."); ok {
			if s, ok := strings.CutSuffix(s, ".reading"); ok && s != "" {
				slots = append(slots, s)
			}
		}
	}
	sort.Strings(slots)
	for _, s := range slots {
		parts = append(parts, Escape(s, 40)+" read as "+Escape(ann["triage."+s+".reading"], 80))
	}
	if len(parts) == 0 {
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
