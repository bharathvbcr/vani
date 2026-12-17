package main

import (
	"cmp"
	"slices"
	"time"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// orderOption adjusts orderAdvance; nil options are ignored.
type orderOption func(*orderSettings)

type orderSettings struct {
	semantic func(ledger.Record) (float64, bool)
	// scoreOrder sorts postings of the same title rank by RankContext.OrderOf.
	// withRankContext turns it on unconditionally (using the semantic prior when
	// rc.Semantic is nil); withSemantic turns it on with a semantic reading;
	// withWarmPriority turns it on with none for semantic warm.
	scoreOrder bool
	// warm is the order a semantic warm embeds in. It is the Score order
	// without the advance phase's demotion of postings whose note is deferred:
	// a posting with an unknown relevance is the one a warm is for.
	warm bool
	// ageNeutral is jobinsight.RankContext.AgeNeutral for the Score order, so
	// advance ages an age-neutral employer's undated postings no more than
	// `vani jobs` and the digest do.
	ageNeutral map[string]bool
	// rules and titleRank are the config's drop rules and title signals
	// (rankRules), so the Score order reads them as `vani jobs` and the digest do.
	rules     []jobinsight.DropRule
	titleRank func(string) int
	// escalateBelowP is jobinsight.RankContext.EscalateBelowP.
	escalateBelowP float64
	// marks, weights, kbmatch, manual, target/hits, belowStaff, and halfLifeDays
	// carry the remaining RankContext fields from newRankContext so advance and
	// warm ordering match `vani jobs` and the digest.
	marks        map[posting.Key]marks.Mark
	weights      *jobinsight.Weights
	kbmatch      func(ledger.Record) (jobinsight.Slot, bool)
	manual       func(ledger.Record, string) (string, bool)
	target       bool
	hits         func(ledger.Record) (int, int)
	belowStaff   func(ledger.Record) (string, bool)
	halfLifeDays float64
	// usFirst puts postings in the US (jobview.InUS) before the rest
	// (withUSFirst).
	usFirst bool
	// slots is the run's cap on postings advanced (advance_per_run); above 0 it
	// turns on the starvation guard (withSlots, advancestarve.go).
	slots int
	// notesPaused reports whether this run's paid notes are paused now
	// (withNotesPaused); nil reads as not paused.
	notesPaused func() bool
	// screenOut reports whether a posting fails the enforced Stage 1 gate and
	// must be excluded from starvation promotion (withScreenGate).
	screenOut func(ledger.Record) bool
}

func settingsOf(opts []orderOption) orderSettings {
	var set orderSettings
	for _, o := range opts {
		if o != nil {
			o(&set)
		}
	}
	return set
}

// withSemantic orders by Score with f as the knowledge-base similarity (see
// semanticRank); a nil f changes nothing.
func withSemantic(f func(ledger.Record) (float64, bool)) orderOption {
	return func(s *orderSettings) {
		if f != nil {
			s.semantic, s.scoreOrder = f, true
		}
	}
}

// withWarmPriority is the order a semantic warm embeds in: the Score order with
// no semantic reading (none exists yet for what a warm is about to score), and
// without the advance phase's deferred-notes demotion.
func withWarmPriority() orderOption {
	return func(s *orderSettings) { s.scoreOrder, s.warm = true, true }
}

// withAgeNeutral passes the config's age_neutral_companies (as
// jobinsight.AgeNeutralSet) to the Score order; it changes nothing without
// withSemantic or withWarmPriority, the only orders that read age through Score.
func withAgeNeutral(set map[string]bool) orderOption {
	return func(s *orderSettings) { s.ageNeutral = set }
}

// withRank passes the config's drop rules and title signals (rankRules) to the
// Score order; like withAgeNeutral it changes nothing without a Score order.
func withRank(rules []jobinsight.DropRule, titleRank func(string) int) orderOption {
	return func(s *orderSettings) { s.rules, s.titleRank = rules, titleRank }
}

// withRankContext copies a shared RankContext built by newRankContext into
// orderSettings and enables scoreOrder unconditionally so advance and warm
// ordering share the same fitted weights, calibration, marks, kbmatch, manual,
// drop rules, title signals, escalation, and age-neutral employers as
// `vani jobs` and the digest even when rc.Semantic is nil.
func withRankContext(rc jobinsight.RankContext) orderOption {
	return func(s *orderSettings) {
		s.scoreOrder = true
		s.marks = rc.Marks
		s.ageNeutral = rc.AgeNeutral
		s.rules = rc.DropRules
		s.titleRank = rc.TitleRank
		s.escalateBelowP = rc.EscalateBelowP
		s.weights = rc.Weights
		s.kbmatch = rc.KBMatch
		s.manual = rc.Manual
		s.target = rc.Target
		s.hits = rc.Hits
		s.belowStaff = rc.BelowStaff
		s.halfLifeDays = rc.HalfLifeDays
		if rc.Semantic != nil {
			s.semantic = rc.Semantic
		}
	}
}

// withUSFirst puts postings whose location is in the United States
// (jobview.InUS) ahead of the rest when on (advance_us_first, --us-first). A
// title the title signals exclude (rank below 0) still goes after every other
// posting, US or not, and each group keeps the order below. Off changes
// nothing.
func withUSFirst(on bool) orderOption {
	return func(s *orderSettings) { s.usFirst = s.usFirst || on }
}

// orderAdvance sorts todo in the order a run advances it: highest title rank
// first (rank nil ranks every posting alike), then the freshest posting first,
// then ledger order. all is every ledger record, eligible or not; it says when
// each board was first crawled.
//
// A posting's freshness is jobinsight.FreshAge, the one owner of the rule: a
// plausible posted date (never later than when Vani first saw it), else
// first-seen for a posting that appeared after its board's first crawl. One
// listed in its board's first crawl without a usable date has no known age: it
// sorts after every posting whose freshness is known, in ledger order.
// UpdatedAt is not used: Greenhouse moves it on every edit.
//
// With withRankContext or withSemantic, postings of the same title rank go in
// the order of jobinsight.RankContext.OrderOf (the one ranking owner), so
// fitted weights, calibration, marks, employer/title rules, and (when cached)
// knowledge-base similarity order the queue, and freshness still counts through
// Score's own age term. A live posting has no triage readings: fit and coverage
// are Score's unknown priors (and semantic uses its prior when unset). Ties
// fall back to the freshness and ledger-order rules above. Without scoreOrder
// the order is exactly the freshness rule above. withWarmPriority is the same
// Score order with no semantic reading, for a warm (semanticwire.go warmOrder).
// Either way this only orders (Rule 7): no posting is dropped or skipped.
//
// It returns the Score each posting of todo was ordered by (nil when the order
// reads no Score), so a caller that needs the Score too (the chunk-vector log's
// eviction priority, semanticwire.go vectorRanks) reads it from here instead of
// computing it again.
func orderAdvance(todo, all []ledger.Record, rank func(posting.Posting) int, opts ...orderOption) map[posting.Key]float64 {
	set := settingsOf(opts)
	at := now()
	var rc jobinsight.RankContext
	var firstCrawl map[string]time.Time
	if set.scoreOrder {
		rc = jobinsight.NewRankContext(all, set.marks, at)
		rc.Semantic, rc.AgeNeutral = set.semantic, set.ageNeutral
		rc.DropRules, rc.TitleRank = set.rules, set.titleRank
		rc.EscalateBelowP = set.escalateBelowP
		rc.Weights = set.weights
		rc.KBMatch = set.kbmatch
		rc.Manual = set.manual
		rc.Target, rc.Hits = set.target, set.hits
		rc.BelowStaff = set.belowStaff
		rc.HalfLifeDays = set.halfLifeDays
		firstCrawl = rc.FirstCrawl
	} else {
		firstCrawl = map[string]time.Time{}
		for _, r := range all {
			b := jobinsight.BoardOf(string(r.Key))
			if t, ok := firstCrawl[b]; !ok || r.FirstSeen.Before(t) {
				firstCrawl[b] = r.FirstSeen
			}
		}
	}
	type order struct {
		rank  int
		score float64
		known bool
		fresh time.Time
		us    bool
	}
	keys := make(map[posting.Key]order, len(todo))
	var scores map[posting.Key]float64
	if set.scoreOrder {
		scores = make(map[posting.Key]float64, len(todo))
	}
	for _, r := range todo {
		o := order{}
		if rank != nil {
			o.rank = rank(r.Posting)
		}
		o.fresh, _, o.known = jobinsight.FreshAge(r.Posting.PostedAt, r.FirstSeen, firstCrawl[jobinsight.BoardOf(string(r.Key))], at)
		if !o.known {
			o.fresh = time.Time{} // unknown ages tie, in ledger order
		}
		if set.scoreOrder {
			o.score = rc.OrderOf(r).Score
			scores[r.Key] = o.score
		}
		if set.usFirst {
			o.us = jobview.InUS(r.Posting)
		}
		keys[r.Key] = o
	}
	slices.SortStableFunc(todo, func(a, b ledger.Record) int {
		x, y := keys[a.Key], keys[b.Key]
		if set.usFirst {
			if c := cmp.Compare(boolInt(x.rank < 0), boolInt(y.rank < 0)); c != 0 {
				return c
			}
			if c := cmp.Compare(boolInt(!x.us), boolInt(!y.us)); c != 0 {
				return c
			}
		}
		if c := cmp.Compare(y.rank, x.rank); c != 0 {
			return c
		}
		if c := cmp.Compare(y.score, x.score); c != 0 { // all 0 without scoreOrder
			return c
		}
		if x.known != y.known {
			if x.known {
				return -1
			}
			return 1
		}
		return y.fresh.Compare(x.fresh)
	})
	// A scored posting whose note is deferred (unknown relevance, notes budget
	// spent) costs no call but still takes an advance slot each run; it waits
	// behind every posting that can move. Stable, so the order above holds. A
	// warm has no such slots to spend.
	if set.warm {
		return scores
	}
	slices.SortStableFunc(todo, func(a, b ledger.Record) int {
		return cmp.Compare(boolInt(pipeline.NotesDeferred(a)), boolInt(pipeline.NotesDeferred(b)))
	})
	promoteStarved(todo, set.slots, at, set.notesPaused != nil && set.notesPaused(), set.screenOut)
	return scores
}

// withSlots tells the order how many postings the run advances (its cap), so
// postings that wait past it are not starved: see promoteStarved. Off (0) changes
// nothing, as does a warm order.
func withSlots(n int) orderOption {
	return func(s *orderSettings) { s.slots = n }
}

// withNotesPaused tells the starvation guard whether this run's paid notes are
// paused when the order runs (the run's NotesGate.Paused): a pre-advance drain
// that failed pauses them before the main advance orders.
func withNotesPaused(paused func() bool) orderOption {
	return func(s *orderSettings) { s.notesPaused = paused }
}

// withScreenGate excludes postings that fail an enforced Stage 1 screening
// gate from starvation promotion. A nil or non-enforcing gate changes nothing.
func withScreenGate(gate *pipeline.Stage1Gate, protect func(posting.Key) bool) orderOption {
	return func(s *orderSettings) {
		if gate == nil || !gate.Enforcing() {
			return
		}
		s.screenOut = func(r ledger.Record) bool {
			return gate.WouldScreenOut(r.Key, r.Posting, protect)
		}
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
