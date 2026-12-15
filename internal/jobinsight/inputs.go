package jobinsight

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/expyears"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// One builder turns a ledger record into Score's Inputs, so the Jobs list, the
// Mac app's Home list and the digest cannot disagree about what a posting's
// annotations mean. Callers differ only in which optional parts they can
// supply (vocabulary hits, semantic similarity, title signals).

// DropRule is a configured drop rule as the ranker needs it: the slot and the
// values that drop. A kept posting whose answered value is in Values did not
// meet the rule's confidence threshold, so it is penalised in proportion to
// the reading's confidence. The values can reveal the owner's work
// authorization: nothing here logs, prints or returns them.
type DropRule struct {
	Slot   string
	Values []string
}

// RankContext is everything InputsFor needs beyond the record itself. Build it
// once per call with NewRankContext, then set the optional parts.
type RankContext struct {
	Now time.Time
	// FirstCrawl is, per board (BoardOf), the earliest first-seen among the
	// records NewRankContext was given.
	FirstCrawl map[string]time.Time
	// UndatedBoard holds the boards (BoardOf) that NewRankContext detected as
	// omitting posted dates (at least undatedBoardMinRecords records and strictly
	// fewer than 10% with a plausible FromPosted date).
	UndatedBoard map[string]bool
	// BoardAgePriorDays holds the shrunken empirical assumed-age prior (in days)
	// for each detected undated board, derived from dated records in the ledger
	// by NewRankContext. Absent or non-positive means fall back to the global
	// undated-board prior.
	BoardAgePriorDays map[string]float64
	// Company counts marks per company, keyed by lower-cased trimmed name.
	Company map[string]CompanyMarks
	// Marks are the marks Company was counted from; InputsFor takes a
	// record's own mark out of its company's counts, so a saved posting does
	// not vouch for itself.
	Marks map[posting.Key]marks.Mark

	// TitleRank is the configured title signals' Rank; nil means none.
	TitleRank func(title string) int
	// Target is true when the config has a target summary. With Hits nil the
	// keyword part is unknown.
	Target bool
	// Hits returns the distinct target terms the record's title names and the
	// distinct further ones the rest of the posting names.
	Hits func(r ledger.Record) (title, body int)
	// Semantic returns the calibrated 0-1 similarity, or false when unknown.
	Semantic func(r ledger.Record) (float64, bool)

	DropRules    []DropRule
	HalfLifeDays float64

	// KBMatch returns the language model's read of the record's work, when it
	// was asked (internal/decide/kbmatch's store); nil or false means unknown.
	KBMatch func(r ledger.Record) (Slot, bool)

	// AgeNeutral holds the employers (keys from AgeNeutralSet) that close
	// postings by an application cap, so an undated posting of theirs is not aged.
	AgeNeutral map[string]bool

	// Weights are the fitted weights (a rank weights file, internal/rankfit)
	// ScoreOf ranks by; nil means DefaultWeights.
	Weights *Weights

	// EscalateBelowP is the probability under which the primary's reading was
	// escalated to a second model (the config's decide.escalate.below_p; 0 means
	// escalation does not take part in ranking). A slot the primary read under it,
	// and the escalation tier answered with a listed option, is ranked on the
	// escalation's value (SlotFor).
	EscalateBelowP float64

	// Manual returns the owner's current manual reading of slot for r (a Claude
	// model asked by hand, internal/manualtriage), or false when there is none, it
	// is stale (the posting text changed since) or it names no listed option. A
	// manual reading outranks the primary's and the escalation's (SlotFor). nil
	// means there are none.
	Manual func(r ledger.Record, slot string) (value string, ok bool)

	// BelowStaff returns the seniority level r's own stated years imply when a
	// staff reading is contradicted by them (expyears.BelowStaff), or false.
	// A surface that holds a posting without its text (the Jobs list, read from
	// stored facts) answers from what it stored, so every surface ranks a row
	// alike. nil reads r's description when it is resident, and says false for a
	// record whose body is not loaded (ledger.Record.BodyEvicted): an empty
	// string is not text that states no years.
	BelowStaff func(r ledger.Record) (level string, ok bool)
}

// belowStaff is c.BelowStaff, or the posting's own description when there is
// none and it is loaded.
func (c RankContext) belowStaff(r ledger.Record) (string, bool) {
	if c.BelowStaff != nil {
		return c.BelowStaff(r)
	}
	if r.BodyEvicted {
		return "", false
	}
	return expyears.BelowStaff(r.Posting.Description)
}

// ScoreOf scores r under c: InputsFor, then c.Weights or DefaultWeights.
func (c RankContext) ScoreOf(r ledger.Record) Result {
	return ScoreWith(InputsFor(r, c), c.weights())
}

// OrderOf is ScoreOf without the factor list (Blend.Order): what ordering and
// filtering read.
func (c RankContext) OrderOf(r ledger.Record) Result {
	b := c.BlendFor(r)
	return b.Order(c.ClosingFor(r), c.weights())
}

// weights is c.Weights or DefaultWeights.
func (c RankContext) weights() Weights {
	if c.Weights != nil {
		return *c.Weights
	}
	return DefaultWeights()
}

// BlendFor is r's Blend under c: what reads no clock and no marks. It builds
// none of what ClosingFor builds.
func (c RankContext) BlendFor(r ledger.Record) Blend {
	return BlendOf(blendInputsFor(r, c), c.weights())
}

// CloseOrder is OrderOf over a Blend already worked out (BlendFor): b closed
// under r's Closing.
func (c RankContext) CloseOrder(b *Blend, r ledger.Record) Result {
	return b.Order(c.ClosingFor(r), c.weights())
}

// ClosingFor is ClosingOf(InputsFor(r, c)) without the rest of the Inputs: r's
// age against the clock, the half-life, its employer's age-neutrality, whether
// its board omits posted dates, and its company's marks less its own.
func (c RankContext) ClosingFor(r ledger.Record) Closing {
	b := BoardOf(string(r.Key))
	ageNeutral := c.AgeNeutral[companyKey(r.Posting.Company)]
	undatedBoard := c.UndatedBoard[b]
	cl := Closing{
		HalfLifeDays:      c.HalfLifeDays,
		BoardAgePriorDays: c.BoardAgePriorDays[b],
	}
	at, src, known := FreshAge(r.Posting.PostedAt, r.FirstSeen, c.FirstCrawl[b], c.Now)
	switch {
	case known && src == FromPosted:
		cl.Fresh = FreshDated
		cl.Days = AgeDays(at, c.Now)
	case known && !ageNeutral:
		cl.Fresh = FreshPostFirstCrawl
		cl.Days = AgeDays(at, c.Now)
	case ageNeutral:
		cl.Fresh = FreshAgeNeutral
		if !at.IsZero() {
			cl.Days = AgeDays(at, c.Now)
		}
	case undatedBoard && !at.IsZero():
		cl.Fresh = FreshUndatedBoard
		cl.Days = AgeDays(at, c.Now)
	case undatedBoard:
		cl.Fresh = FreshUndatedBoardUnseen
	case !at.IsZero():
		cl.Fresh = FreshInitialCrawlSeen
		cl.Days = AgeDays(at, c.Now)
	default:
		cl.Fresh = FreshUnknown
	}
	cl.Company = c.Company[companyKey(r.Posting.Company)]
	switch c.Marks[r.Key] {
	case marks.Saved, marks.Applied:
		cl.Company.Liked--
	case marks.Hidden:
		cl.Company.Hidden--
	}
	cl.Company.Liked, cl.Company.Hidden = max(cl.Company.Liked, 0), max(cl.Company.Hidden, 0)
	return cl
}

// AgeNeutralSet turns the config's age_neutral_companies into the set
// RankContext.AgeNeutral reads: names lower-cased and trimmed, blanks dropped,
// nil for none.
func AgeNeutralSet(names []string) map[string]bool {
	var set map[string]bool
	for _, n := range names {
		if k := companyKey(n); k != "" {
			if set == nil {
				set = map[string]bool{}
			}
			set[k] = true
		}
	}
	return set
}

// undatedBoardMinRecords is the fewest records a board needs before
// NewRankContext classifies it as undated, preventing cold-start false
// positives on tiny or single-posting boards.
const undatedBoardMinRecords = 5

// NewRankContext counts the first crawl and dating statistics per board and the
// marks per company across recs in a single pass. m may be nil.
func NewRankContext(recs []ledger.Record, m map[posting.Key]marks.Mark, now time.Time) RankContext {
	c := RankContext{
		Now:        now,
		FirstCrawl: map[string]time.Time{},
		Company:    map[string]CompanyMarks{},
		Marks:      m,
	}
	type boardDating struct {
		total       int
		dated       int
		datedAgeSum int64
	}
	var boards map[string]boardDating
	if len(recs) > 0 {
		boards = map[string]boardDating{}
	}
	var ledgerDated int
	var ledgerDatedAgeSum int64
	maxAgeCap := int(MaxHalfLifeDays)
	for _, r := range recs {
		b := BoardOf(string(r.Key))
		if !r.FirstSeen.IsZero() {
			if t, ok := c.FirstCrawl[b]; !ok || r.FirstSeen.Before(t) {
				c.FirstCrawl[b] = r.FirstSeen
			}
		}
		if b != "" {
			st := boards[b]
			st.total++
			if at, src := Fresh(r.Posting.PostedAt, r.FirstSeen, now); src == FromPosted {
				st.dated++
				if !r.FirstSeen.IsZero() && at.After(r.FirstSeen) {
					at = r.FirstSeen
				}
				age := int64(min(AgeDays(at, now), maxAgeCap))
				st.datedAgeSum += age
				ledgerDated++
				ledgerDatedAgeSum += age
			}
			boards[b] = st
		}
		cm := c.Company[companyKey(r.Posting.Company)]
		switch m[r.Key] {
		case marks.Saved, marks.Applied:
			cm.Liked++
		case marks.Hidden:
			cm.Hidden++
		default:
			continue
		}
		c.Company[companyKey(r.Posting.Company)] = cm
	}
	globalDefault := undatedBoardHalfLives * DefaultScoreHalfLifeDays
	ledgerPrior := globalDefault
	if ledgerDated > 0 {
		ledgerMean := float64(ledgerDatedAgeSum) / float64(ledgerDated)
		shrink := float64(undatedBoardMinRecords)
		ledgerPrior = (float64(ledgerDated)*ledgerMean + shrink*globalDefault) / (float64(ledgerDated) + shrink)
	}
	for b, st := range boards {
		if st.total >= undatedBoardMinRecords && st.dated*10 < st.total {
			if c.UndatedBoard == nil {
				c.UndatedBoard = map[string]bool{}
			}
			c.UndatedBoard[b] = true
			if ledgerDated > 0 {
				prior := ledgerPrior
				if st.dated > 0 {
					boardMean := float64(st.datedAgeSum) / float64(st.dated)
					shrink := float64(undatedBoardMinRecords)
					prior = (float64(st.dated)*boardMean + shrink*ledgerPrior) / (float64(st.dated) + shrink)
				}
				prior = clamp(prior, minUndatedBoardPriorDays, MaxHalfLifeDays)
				if c.BoardAgePriorDays == nil {
					c.BoardAgePriorDays = map[string]float64{}
				}
				c.BoardAgePriorDays[b] = prior
			}
		}
	}
	return c
}

func companyKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// IsPartialOutage reports whether triage recorded a partial outage
// ("triage.partial_outage"): some slots were unavailable or not_asked while at
// least one other slot had a non-outage reading.
func IsPartialOutage(r ledger.Record) bool {
	return strings.TrimSpace(r.Annotations[ledger.AnnTriagePartialOutage]) != ""
}

// IsUnsure reports whether triage could not semantically decide this posting.
// The pipeline keeps scoring unsure postings, so after scoring their status is
// Scored or Explained and the flag lives on as the "triage.unsure" annotation.
// An outage-only partial triage (status Unsure with triage.partial_outage and
// no triage.unsure) is not semantically unsure, nor is a fail-open skip for an
// empty or too-short description (triage.skipped == "empty_description",
// including historical records that also carry legacy triage.unsure).
func IsUnsure(r ledger.Record) bool {
	if strings.TrimSpace(r.Annotations[ledger.AnnTriagePrefix+"skipped"]) == "empty_description" {
		return false
	}
	if strings.TrimSpace(r.Annotations[ledger.AnnTriageUnsure]) != "" {
		return true
	}
	return r.Status == posting.Unsure && !IsPartialOutage(r)
}

// IsUnsure reports whether r is still unsure under c's effective triage
// readings: false when the ledger does not mark r unsure, or when every active
// triage slot (jdtriage.Slots, plus domain_fit when UseDomainFit is true and
// the posting was asked it) is answered with a listed value by c.SlotFor via
// current Manual or
// EscalateBelowP readings (leaving no primary reading under EscalateBelowP
// unresolved).
func (c RankContext) IsUnsure(r ledger.Record) bool {
	if !IsUnsure(r) {
		return false
	}
	specs := jdtriage.Slots
	if c.weights().UseDomainFit {
		specs = jdtriage.AllSlots()
	}
	resolved := false
	for _, spec := range specs {
		s := c.SlotFor(r, spec.Name)
		if spec.Name == jdtriage.SlotDomainFit && !s.Answered && s.Value == "" && !hasReading(r, spec.Name) {
			// Never asked (triaged before domain_fit was attached, or with
			// decide.domain_fit off): BlendOf ranks it on role_fit, and nothing
			// short of a new triage could ever answer it, so it does not hold
			// the posting unsure.
			continue
		}
		if !s.Answered || !slices.Contains(listedValues[spec.Name], s.Value) {
			return true
		}
		if s.Backend == BackendManual || s.Backend == ShadowEscalate {
			resolved = true
		} else if c.EscalateBelowP > 0 && c.EscalateBelowP <= 1 && s.HasP && s.P < c.EscalateBelowP {
			return true
		}
	}
	return !resolved
}

// hasReading reports whether r carries any primary or escalated reading of
// slot, answered or not.
func hasReading(r ledger.Record, slot string) bool {
	pre := ledger.AnnTriagePrefix + slot
	for _, k := range []string{pre, pre + ledger.AnnTriageSuffixReading, pre + ledger.AnnTriageSuffixShadowReading} {
		if strings.TrimSpace(r.Annotations[k]) != "" {
			return true
		}
	}
	return false
}

// parseFloat reads a float annotation strictly: surrounding space is allowed,
// NaN, infinities and anything else are absent.
func parseFloat(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

// SlotOf reads one triage slot from a record's annotations. A probability is
// kept only for an answered reading and only inside [0,1].
func SlotOf(ann map[string]string, slot string) Slot {
	pre := ledger.AnnTriagePrefix + slot
	s := Slot{
		Value:    strings.TrimSpace(ann[pre]),
		Answered: strings.TrimSpace(ann[pre+ledger.AnnTriageSuffixReading]) == "answered",
		Disagree: strings.TrimSpace(ann[pre+ledger.AnnTriageSuffixDisagree]) == "true",

		ShadowBackend: strings.TrimSpace(ann[pre+ledger.AnnTriageSuffixShadowBackend]),
		Backend:       strings.TrimSpace(ann[pre+ledger.AnnTriageSuffixBackend]),
	}
	if s.Answered {
		if p, ok := parseFloat(ann[pre+ledger.AnnTriageSuffixP]); ok && p >= 0 && p <= 1 {
			s.P, s.HasP = p, true
		}
	}
	return s
}

// listedValues is each triage slot's legal values (the fixture's options plus
// the additive domain_fit slot): an escalation or manual reading outside them
// is not an answer the ranking can use.
var listedValues = func() map[string][]string {
	m := jdtriage.SlotValues()
	m[jdtriage.SlotDomainFit] = jdtriage.DomainFitOptionValues()
	return m
}()

// SlotFor is the reading of slot the ranking uses for r, and the one owner of
// which reading that is. In order:
//
//   - the owner's current manual reading (RankContext.Manual), whatever the
//     primary's p was: the owner asked for it. It is a listed option, backend
//     BackendManual, with no p, so it takes AnsweredConf (or the Calibration named
//     for BackendManual).
//
//   - otherwise the primary's (SlotOf), except where the primary was unsure and
//     the escalation tier read the slot (decide.escalate; ledger annotations
//     triage.<slot>.shadow*). That needs all of
//
//   - EscalateBelowP set (the config's decide.escalate.below_p), and the primary
//     answered with a calibrated p under it. A primary at or above it, one with no
//     p (Lappi, the LLM itself) or none at all keeps its reading.
//
//   - the shadow reading recorded by the escalation tier (shadow_backend
//     "escalate", not a Lappi or local shadow), with reading "answered" or
//     "abstained".
//
//   - when "answered", its value is one of the slot's listed options: the slot
//     then takes the escalation's value under Backend ShadowEscalate, with no p
//     (Weights.conf gives it AnsweredConf, or the Calibration named
//     ShadowEscalate).
//
//   - when "abstained", the escalation model could not confirm the unsure
//     primary reading: the slot is neutralized to an unanswered slot
//     (Answered: false, empty Value and Backend, ShadowBackend: ShadowEscalate)
//     so the ranking falls back to UnknownPrior and applies no mismatch or
//     drop-rule penalty gate.
//
// Anything short of that ("unavailable", "failed", missing, or an unlisted
// value) keeps the primary's reading, as before.
//
// This only orders (Rule 7). Drops are decided at triage by pipeline.DropPolicy
// on the primary's calibrated reading and never read this: a manual reading
// neither drops a posting nor brings a dropped one back.
func (c RankContext) SlotFor(r ledger.Record, slot string) Slot {
	if c.Manual != nil {
		if v, ok := c.Manual(r, slot); ok && slices.Contains(listedValues[slot], v) {
			return Slot{Value: v, Answered: true, Backend: BackendManual}
		}
	}
	ann := r.Annotations
	s := SlotOf(ann, slot)
	if !(c.EscalateBelowP > 0 && c.EscalateBelowP <= 1) || !s.Answered || !s.HasP || !(s.P < c.EscalateBelowP) {
		return s
	}
	pre := ledger.AnnTriagePrefix + slot
	if strings.TrimSpace(ann[pre+ledger.AnnTriageSuffixShadowBackend]) != ShadowEscalate {
		return s
	}
	switch strings.TrimSpace(ann[pre+ledger.AnnTriageSuffixShadowReading]) {
	case "abstained":
		return Slot{ShadowBackend: ShadowEscalate}
	case "answered":
		v := strings.TrimSpace(ann[pre+ledger.AnnTriageSuffixShadow])
		if !slices.Contains(listedValues[slot], v) {
			return s
		}
		return Slot{Value: v, Answered: true, Backend: ShadowEscalate, ShadowBackend: ShadowEscalate}
	default:
		return s
	}
}

// employerBoostSlack absorbs binary rounding in rank - coverage.
const employerBoostSlack = 1e-6

// InputsFor builds Score's Inputs for r.
//
// PreferredEmployer is derived from the ledger: the pipeline adds
// ledger.EmployerRankBoost to the rank of a preferred employer and records
// the unboosted must-have coverage separately, so a rank at least that far
// above the coverage means the boost was applied. Nothing about which
// employers the owner prefers is stored (see pipeline.Runner.preferredEmployer).
// A record without a coverage key predates the split: its rank stands in for
// coverage, as digest.Coverage does, and no boost can be seen.
func InputsFor(r ledger.Record, c RankContext) Inputs {
	in := blendInputsFor(r, c)
	cl := c.ClosingFor(r)
	in.HalfLifeDays = cl.HalfLifeDays
	in.Company = cl.Company
	in.Fresh = cl.Fresh
	in.BoardAgePriorDays = cl.BoardAgePriorDays
	in.AgeNeutral = c.AgeNeutral[companyKey(r.Posting.Company)]
	in.UndatedBoard = c.UndatedBoard[BoardOf(string(r.Key))]
	switch cl.Fresh {
	case FreshDated, FreshPostFirstCrawl:
		in.AgeKnown, in.AgeDays = true, cl.Days
	case FreshUndatedBoard, FreshInitialCrawlSeen:
		in.SeenKnown, in.SeenDays = true, cl.Days
	case FreshAgeNeutral:
		if !r.FirstSeen.IsZero() {
			in.SeenKnown, in.SeenDays = true, cl.Days
		}
	}
	return in
}

// blendInputsFor is InputsFor without the fields ClosingFor builds (they are
// left zero, the age unknown).
func blendInputsFor(r ledger.Record, c RankContext) Inputs {
	ann := r.Annotations
	seniority := c.SlotFor(r, seniorityName)
	// A staff reading the posting's own year figures contradict is
	// ranked at the level those years imply (expyears.BelowStaff).
	// Only the ranking reads it so; the stored reading is untouched.
	if seniority.Answered && seniority.Value == expyears.ValueStaff {
		if level, ok := c.belowStaff(r); ok {
			seniority.Value = level
		}
	}
	in := Inputs{
		RoleFit:       c.SlotFor(r, "role_fit"),
		DomainFit:     c.SlotFor(r, jdtriage.SlotDomainFit),
		Seniority:     seniority,
		Unsure:        c.IsUnsure(r),
		PartialOutage: IsPartialOutage(r),
		AgeDays:       -1,
	}

	rank, hasRank := parseFloat(ann[ledger.AnnRank])
	if cov, ok := parseFloat(ann[ledger.AnnCoverage]); ok {
		in.Coverage, in.HasCoverage = cov, true
		in.PreferredEmployer = hasRank && rank-cov >= ledger.EmployerRankBoost-employerBoostSlack
	} else if hasRank {
		in.Coverage, in.HasCoverage = rank, true
	}

	if c.TitleRank != nil {
		in.TitleSignals, in.TitleRank = true, c.TitleRank(r.Posting.Title)
	}
	if c.Target && c.Hits != nil {
		in.Target = true
		in.TitleHits, in.BodyHits = c.Hits(r)
	}
	if c.KBMatch != nil {
		if s, ok := c.KBMatch(r); ok {
			in.KBMatch = s
		}
	}
	if c.Semantic != nil {
		in.Semantic, in.HasSemantic = c.Semantic(r)
		if !in.HasSemantic {
			in.Semantic = 0
		}
	}

	seen := map[string]bool{}
	for _, rule := range c.DropRules {
		if seen[rule.Slot] {
			continue
		}
		var s Slot
		if rule.Slot == seniorityName {
			s = seniority
		} else {
			s = c.SlotFor(r, rule.Slot)
		}
		if !s.Answered {
			continue
		}
		for _, v := range rule.Values {
			if strings.TrimSpace(v) == s.Value && s.Value != "" {
				seen[rule.Slot] = true
				in.Penalties = append(in.Penalties, Penalty{Name: rule.Slot, Slot: s})
				break
			}
		}
	}
	return in
}
