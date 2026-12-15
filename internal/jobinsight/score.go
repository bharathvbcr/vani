package jobinsight

import (
	"math"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
)

// Score is the one owner of how a posting is ordered for a person: the Jobs
// views' default and priority sorts, the Mac app's Home list (which reads
// priority) and the digest all rank by it. It is display-only (Rule 7): it
// sorts, it never drops a posting or changes its status.
//
// The shape: an additive match of what is known about fit (so one strong
// component is never erased by one zero), multiplied by gates (so a mismatch
// or an excluded title cannot be rescued by coverage), by freshness (so recent
// postings lead) and by a bounded company factor learned from marks. Every
// component that is unknown takes a prior strictly below "known good", so a
// posting the pipeline knows little about never outranks one it knows is a
// fit.

// Slot is one triage slot as Score reads it, from the ledger's
// triage.<slot>, triage.<slot>.reading, .p and .disagree annotations.
type Slot struct {
	// Value is the chosen option ("" when none was chosen).
	Value string
	// Answered is true when the reading was decide.Answered.
	Answered bool
	// P is the decision model's calibrated probability of Value, when HasP.
	P    float64
	HasP bool
	// Disagree is true when the shadow backend answered a different value.
	Disagree bool
	// ShadowBackend names the shadow that was asked ("" when none was).
	ShadowBackend string
	// Backend names the backend whose reading Value is, as the ledger recorded
	// it; Weights.Calibration is keyed by it.
	Backend string
}

// Calibration is one backend's Platt scaling, fitted by internal/rankfit on
// judged labels: an answered reading's confidence is sigmoid(A*logit(p)+B),
// or sigmoid(B) for a backend fitted without p (UsesP false), which then
// stands in for AnsweredConf.
type Calibration struct {
	A     float64 `json:"a"`
	B     float64 `json:"b"`
	UsesP bool    `json:"uses_p"`
}

// MaxCalibrationCoef bounds |A| and |B|: beyond it a calibration is a fit
// that ran away, not a measurement, and is not used.
const MaxCalibrationCoef = 50.0

// calibrationPClamp keeps logit(p) finite for a reading of p 0 or 1.
const calibrationPClamp = 1e-6

// CalibrationKey identifies a slot-specific calibration by backend and triage
// slot name (one of jdtriage.Slots).
type CalibrationKey struct {
	Backend string
	Slot    string
}

// Valid reports whether c can be used: both coefficients finite, A non-negative
// (no confidence inversion), and both bounded by MaxCalibrationCoef.
func (c Calibration) Valid() bool {
	return finite(c.A) && finite(c.B) && c.A >= 0 && c.A <= MaxCalibrationCoef && math.Abs(c.B) <= MaxCalibrationCoef
}

// Conf is the calibrated confidence of an answered reading with probability p
// (when hasP). ok is false when c cannot read it: c is invalid, or c was
// fitted on p and the reading has none.
func (c Calibration) Conf(p float64, hasP bool) (conf float64, ok bool) {
	if !c.Valid() {
		return 0, false
	}
	x := 0.0
	if c.UsesP {
		if !hasP || !finite(p) {
			return 0, false
		}
		q := clamp(p, calibrationPClamp, 1-calibrationPClamp)
		x = math.Log(q / (1 - q))
	}
	return 1 / (1 + math.Exp(-(c.A*x + c.B))), true
}

// ShadowEscalate is the escalation backend's name in the ledger. It is asked
// only when the primary's p is already under the escalation threshold, so the
// primary's confidence already carries that doubt, and DisagreeConf was tuned
// on Lappi shadow pairs, not on escalation: its disagreement does not lower
// the confidence again. A promoted escalation is to bring its own measured
// confidence when it comes.
const ShadowEscalate = "escalate"

// BackendManual is the backend name of a reading the owner asked a Claude model
// for by hand (`vani jobs retriage`, internal/manualtriage). It outranks the
// primary's and the escalation's reading of the slots it names (SlotFor), has no
// p of its own, and so takes Weights.AnsweredConf unless a Calibration is named
// for it. It only orders (Rule 7).
const BackendManual = "manual"

// seniorityName is the triage slot a mismatch_seniority role_fit reading
// restates: the two are one fact (the role's level), penalised once.
const (
	seniorityName     = "seniority"
	mismatchSeniority = "mismatch_seniority"
)

// Penalty is a drop rule whose slot value matched a posting the policy kept
// (the rule's confidence threshold was not met). It softens the score in
// proportion to how sure the reading is. The rule's values never leave the
// caller: Score sees only the slot reading, so nothing here reveals them.
type Penalty struct {
	// Name is the triage slot the rule reads ("seniority", "work_mode"). A
	// slot name is not a rule value, so it reveals nothing the rule keeps.
	Name string
	Slot Slot
}

// CompanyMarks counts a company's marked postings. Liked is saved plus
// applied; Hidden is hidden.
type CompanyMarks struct {
	Liked, Hidden int
}

// Inputs is everything Score reads about one posting. The zero value is a
// posting nothing is known about; every field is optional.
type Inputs struct {
	RoleFit Slot
	// DomainFit is the additive, seniority-free domain_fit slot reading.
	// BlendOf reads it only when Weights.UseDomainFit is true, falling back to
	// RoleFit when absent, unanswered, or malformed.
	DomainFit Slot
	// Seniority is the seniority slot's reading, with a staff reading the
	// posting's own year figures contradict lowered to the level they imply
	// (RankContext.belowStaff), as the seniority drop rule reads it. Only
	// Weights.SpareSeniorityMismatch reads it: a mismatch_seniority role_fit at
	// a spared level is not a mismatch.
	Seniority Slot

	// Coverage is DevPrism's must-have coverage, 0-100 (the ledger's
	// coverage annotation, not the employer-boosted rank).
	Coverage    float64
	HasCoverage bool

	// PreferredEmployer is true when the employer index matched a preferred
	// employer for this company.
	PreferredEmployer bool

	// TitleSignals is true when the config has include or exclude title
	// signals; TitleRank is TitleSignals.Rank (-1 excluded, else the count of
	// distinct include signals the title names).
	TitleSignals bool
	TitleRank    int

	// Target is true when the config has a target summary; TitleHits and
	// BodyHits are the distinct target terms the title and the rest of the
	// posting name (company boilerplate removed).
	Target              bool
	TitleHits, BodyHits int

	// Semantic is the calibrated 0-1 similarity of the posting to the
	// owner's knowledge base, when HasSemantic (an embedding model read it).
	Semantic    float64
	HasSemantic bool

	// AgeKnown is true when AgeDays holds a real age. The zero value is
	// unknown (no plausible posted date, and first seen in its board's first
	// crawl), so a caller that forgets the age gets no freshness bonus.
	AgeKnown bool
	// AgeDays is whole days since the posting's freshness date, read only when
	// AgeKnown. A known negative age (clock skew) counts as today.
	AgeDays int
	// SeenKnown is true when SeenDays holds the days since Vani first saw the
	// posting. It is read only when AgeKnown is false: an undated posting from
	// its board's first crawl may be arbitrarily old, but it is no older than
	// that first sighting plus what a listed posting typically already is
	// (Weights.UnknownAgeDays), and it keeps ageing from then on.
	SeenKnown bool
	SeenDays  int
	// AgeNeutral is true when the posting's employer closes postings by an
	// application cap, not by age (the config's age_neutral_companies). Its age is
	// then no evidence of staleness: RankContext.ClosingFor routes FromSeen
	// sightings to SeenKnown (leaving AgeKnown false) for age-neutral employers so
	// the guess is held at Weights.NeutralFresh and does not age. A date the board
	// gave (FromPosted) still counts.
	AgeNeutral bool
	// UndatedBoard is true when NewRankContext detected that this posting's board
	// omits posted dates. When AgeKnown is false and AgeNeutral is false, Score
	// uses the board's empirical age prior (BoardAgePriorDays) or a global
	// undated-board prior instead of unknownAgeHalfLives or FreshFloor, even when
	// SeenKnown is false. AgeNeutral takes precedence over UndatedBoard.
	UndatedBoard bool
	// Fresh records the explicit freshness provenance when supplied by
	// RankContext.InputsFor (e.g. distinguishing FreshPostFirstCrawl from
	// FreshDated). When zero, ClosingOf derives provenance from AgeKnown,
	// AgeNeutral, UndatedBoard, and SeenKnown.
	Fresh FreshProvenance
	// BoardAgePriorDays is the shrunken empirical assumed-age prior (in days)
	// derived from dated postings in the ledger for this posting's board. Zero
	// or out of (0, MaxHalfLifeDays] falls back to the global prior.
	BoardAgePriorDays float64

	// KBMatch is a language model's read of whether the posting's work is the
	// work in the owner's knowledge base (one of KBMatchOrder). Only the postings
	// that were asked have one; for the rest it is unknown and the part is left
	// out of the blend entirely, so they score exactly as without it.
	KBMatch Slot

	// Unsure is true when triage could not semantically decide and kept the
	// posting (missing slot, Abstained, Refused, Failed). Outage-only partial
	// triage sets PartialOutage without Unsure.
	Unsure bool

	// PartialOutage is true when triage recorded a partial outage
	// (triage.partial_outage) — at least one slot was Unavailable or NotAsked
	// alongside at least one non-outage reading. Outage-only partial triage
	// avoids UnsureGate (0.85); note that when role_fit itself is unavailable,
	// its 0.30 fit weight is still absent (fitConf == 0) until retried.
	PartialOutage bool

	// Penalties are the drop rules this posting matched but was kept by.
	Penalties []Penalty

	// Company counts the marks on this posting's company's other postings.
	Company CompanyMarks

	// HalfLifeDays is the age that halves the freshness bonus; outside
	// (0, MaxHalfLifeDays] means DefaultScoreHalfLifeDays.
	HalfLifeDays float64
}

// Factor is one component's contribution, for display and for tests.
type Factor struct {
	Name string `json:"name"`
	// Value is the component in [0,1] (a prior when Known is false).
	Value float64 `json:"value"`
	// Weight is its nominal share of match for additive components, 0 for
	// multipliers.
	Weight float64 `json:"weight"`
	Known  bool    `json:"known"`
	// Conf is how far a known additive component's reading is trusted, in
	// [0,1]: the blend uses Weight x Conf. 0 on a known mismatch fit, which the
	// gate penalises instead; omitted when unknown or a multiplier.
	Conf float64 `json:"conf,omitempty"`
	// Note says, for the few factors that need it, why the value is what it is
	// (a NoteAgeNeutral for a freshness held flat); empty otherwise.
	Note string `json:"note,omitempty"`
	// Backend names the reading the value rests on when it is not the primary's:
	// ShadowEscalate on a fit the escalation tier read where the primary was
	// unsure, BackendManual on a fit the owner had a Claude model read by hand.
	// Reading is then the option it chose. Both are omitted otherwise.
	Backend string `json:"backend,omitempty"`
	Reading string `json:"reading,omitempty"`
}

// FreshProvenance classifies how a posting's freshness is determined.
type FreshProvenance uint8

const (
	// FreshUnknown means neither a plausible posted date nor a sighting date
	// (nor board/employer policy) is available: scored at FreshFloor.
	FreshUnknown FreshProvenance = iota
	// FreshDated means a plausible board posted date (FromPosted) is known.
	FreshDated
	// FreshPostFirstCrawl means an undated posting was first seen strictly after
	// its board's first crawl, so FirstSeen bounds its age tightly.
	FreshPostFirstCrawl
	// FreshAgeNeutral means an undated posting belongs to an age-neutral
	// employer (closes by application cap): held flat at NeutralFresh.
	FreshAgeNeutral
	// FreshUndatedBoard means an initial-crawl posting on a board detected as
	// omitting posted dates, with a known FirstSeen sighting.
	FreshUndatedBoard
	// FreshUndatedBoardUnseen means a posting on a detected undated board whose
	// FirstSeen timestamp is missing: scored with a dedicated unseen
	// undated-board prior instead of FreshFloor.
	FreshUndatedBoardUnseen
	// FreshInitialCrawlSeen means an isolated undated initial-crawl posting on a
	// dated (or tiny) board, with a known FirstSeen sighting.
	FreshInitialCrawlSeen
)

const (
	// NoteAgeNeutral is the fresh factor's Note when the employer is age-neutral
	// and the posting undated: the value is a flat assumption, not an age.
	NoteAgeNeutral = "age_neutral"
	// NoteUndatedBoardEmpirical is the fresh factor's Note when an initial-crawl
	// posting on a detected undated board is scored with the ledger's empirical
	// board age prior.
	NoteUndatedBoardEmpirical = "undated_board_empirical"
	// NoteUndatedBoardPrior is the fresh factor's Note when an initial-crawl
	// posting on a detected undated board falls back to the global undated-board
	// prior.
	NoteUndatedBoardPrior = "undated_board_prior"
	// NoteUndatedBoardUnseen is the fresh factor's Note when a posting on a
	// detected undated board lacks a FirstSeen timestamp and uses the unseen
	// undated-board prior instead of FreshFloor.
	NoteUndatedBoardUnseen = "undated_board_unseen"
)

// Result is Score's answer.
type Result struct {
	// Score is the 0-100 order key: match x gate x fresh x company.
	Score float64
	// Relevance is the 0-100 age-independent number the app shows and
	// --min-relevance filters on: how relevant, from what is known. It is
	// gate x company x the match of the KNOWN additive parts only, their
	// weights renormalized, so a confident strong fit is not shown as ~50
	// merely because coverage or similarity is missing on this machine. An
	// unpreferred employer is absence of evidence, not a known zero, so it does
	// not count as known. With no known part besides the employer it falls back
	// to match x gate x company. It is NOT the sort key: Score is, and Score
	// keeps the unknown prior so unknown never outranks known-good in the order.
	Relevance float64
	// RelevanceKnown is the share (0-1) of the additive weight Relevance rests
	// on; 0 when it fell back to the prior-filled match.
	RelevanceKnown float64
	// Match, Gate, Fresh and Company are the four parts, each in [0,1]
	// (Company in [CompanyMin, CompanyMax]).
	Match, Gate, Fresh, Company float64
	// Basis says what match mostly rests on.
	Basis Basis
	// Factors lists every component in a fixed order.
	Factors []Factor
}

// Weights are Score's tunable constants. DefaultWeights is what every caller
// uses; the evaluation harness sweeps others.
type Weights struct {
	// Additive shares of match. ScoreWith normalizes them to sum to 1.
	Fit, Coverage, Semantic, Keyword, Title, Employer float64
	// KBMatch is the share of a judged posting's blend that the language
	// model's read of its work takes. An unjudged posting has none.
	KBMatch float64
	// UnknownPrior is the value an unknown additive component takes.
	UnknownPrior float64
	// AnsweredConf is the confidence of an answered reading with no decision-model p.
	AnsweredConf float64
	// Calibration, keyed by Slot.Backend, holds backend-level triage fallback
	// calibrations (a rank weights file's pooled Platt fits). It is consulted
	// only for known triage slots (jdtriage.Slots) when SlotCalibration has no
	// curve for (backend, slot), never for KBMatch or other non-triage slots.
	Calibration map[string]Calibration
	// SlotCalibration, keyed by (Slot.Backend, slot), holds slot-specific Platt
	// calibrations. Weights.calibrated checks it before falling back to Calibration.
	SlotCalibration map[CalibrationKey]Calibration
	// DisagreeConf multiplies a reading's confidence when the shadow
	// backend disagreed, unless that shadow was ShadowEscalate.
	DisagreeConf float64
	// PenaltyStrength is how much a fully confident kept-by drop rule
	// removes: gate x (1 - PenaltyStrength*conf).
	PenaltyStrength float64
	// Mismatch is how much a fully confident mismatch_domain or
	// mismatch_seniority reading removes: gate x (1 - Mismatch*conf). As a
	// gate, no amount of coverage or similarity rescues a confident mismatch.
	Mismatch float64
	// SpareSeniorityMismatch lists seniority readings (Inputs.Seniority, when
	// answered) at which a mismatch_seniority role_fit is not a mismatch: the
	// gate does not apply and the fit part is unknown. The triage rubric
	// defines mismatch_seniority against an early-career engineer whatever the
	// target summary says, so at a level the owner applies to the reading says
	// nothing. Empty (the default) spares nothing. It only loosens: a spared
	// posting can rank higher, never lower, and nothing is dropped by it.
	SpareSeniorityMismatch []string
	// UseDomainFit switches BlendOf to read Inputs.DomainFit as the additive fit
	// signal and gate only on mismatch_domain, leaving level gating to seniority
	// penalties. When Inputs.DomainFit is absent, unanswered, or malformed,
	// BlendOf falls back to Inputs.RoleFit. False (the default) preserves
	// bit-for-bit parity with role_fit scoring.
	UseDomainFit bool
	// NeutralizeSparedFit, when true alongside SpareSeniorityMismatch, zeroes
	// the fit part's nominal weight (w.Fit -> 0) for spared mismatch_seniority
	// postings instead of leaving that 0.30 share in the denominator as an
	// unknown part. That prevents MatchShrink and relevanceShrink from pulling
	// spared engineering postings toward UnknownPrior and lets title, coverage,
	// semantic, and keyword signals carry the blend without inverted fit
	// ordering against non-engineering roles. Off by default; display-only
	// (Rule 7). It applies on the role_fit path only: a posting scored on
	// domain_fit (UseDomainFit) is never spared.
	NeutralizeSparedFit bool
	// ExcludedTitle and UnsureGate are the gates for an excluded title and
	// an unsure triage.
	ExcludedTitle, UnsureGate float64
	// FreshFloor is the freshness of a very old posting and of one whose
	// age is unknown; HalfLifeDays halves the rest.
	FreshFloor, HalfLifeDays float64
	// UnknownAgeDays is the age an undated posting is assumed to have had when
	// Vani first saw it; the days since then are added (Inputs.SeenDays). Zero or
	// unusable means unknownAgeHalfLives half-lives, so it follows the half-life
	// setting. A posting of unknown age first seen today thereby scores a
	// freshness of about 0.5, what the pre-Score priority gave an undated
	// posting, not the floor reserved for very old ones; the live ledger's dated
	// postings average 0.34, so this is a deliberate lean toward surfacing.
	UnknownAgeDays float64
	// NeutralFresh is the freshness of an undated posting whose employer is
	// age-neutral (Inputs.AgeNeutral) and was seen at all: flat, not aged. Outside
	// (0, 1] means DefaultNeutralFresh.
	NeutralFresh float64
	// CompanyMinMarks is the marks a company needs before its factor moves,
	// CompanySmoothing the pseudo-count. CompanySpan is how far liked marks
	// lift the factor above 1. Marks only lift: a hide says nothing about the
	// company's other postings.
	CompanyMinMarks               int
	CompanySmoothing, CompanySpan float64
	// FitValues are the role_fit options' values in fitOrder (strong_fit
	// first); the zero value means fitBase's.
	FitValues [5]float64
	// KnownMatch orders by the match of the known additive parts, shrunk
	// toward UnknownPrior by MatchShrink pseudo-weight, instead of letting
	// every unknown part take the prior inside the match. Unknown parts then
	// stop compressing the known ones' differences (with coverage and
	// similarity missing, the prior filled 70% of every match and freshness
	// decided the order); the shrink keeps an unknown posting below a known
	// good one.
	KnownMatch  bool
	MatchShrink float64
}

// fitOrder is role_fit's options from best to worst; fitBase gives each a
// value in this order.
var fitOrder = [...]string{"strong_fit", "partial_fit", "adjacent", "mismatch_seniority", "mismatch_domain"}

// fitValue is option v's value under w; ok is false for an unknown option.
func (w Weights) fitValue(v string) (val float64, ok bool) {
	for i, o := range fitOrder {
		if o != v {
			continue
		}
		if w.FitValues != ([5]float64{}) && finite(w.FitValues[i]) {
			return clamp01(w.FitValues[i]), true
		}
		return fitBase[o], true
	}
	return 0, false
}

// domainFitValue is domain_fit option v's value under w; ok is false for
// mismatch_seniority or any option outside domain_fit's four seniority-free
// values.
func (w Weights) domainFitValue(v string) (val float64, ok bool) {
	if v == mismatchSeniority {
		return 0, false
	}
	return w.fitValue(v)
}

// KBMatchOrder is the kb_match options from closest to the owner's work to
// furthest; kbMatchValues gives each a value in this order. internal/decide/kbmatch
// asks the question with exactly these options.
var KBMatchOrder = [...]string{"core", "partial", "adjacent", "unrelated"}

var kbMatchValues = [...]float64{1, 0.65, 0.3, 0}

// BasisSemantic is the knowledge-base similarity.
const BasisSemantic Basis = "semantic"

const (
	// DefaultScoreHalfLifeDays is the age that halves the freshness bonus.
	// Calibrated with FreshFloor (0.25) and Fit (0.40) against the 13-world
	// red-team suite (rankeval), raising mean NDCG@10 above 0.64 while keeping
	// unseen undated boards out of the floor collapse.
	DefaultScoreHalfLifeDays = 21.0
	// DefaultNeutralFresh is the freshness an undated posting of an age-neutral
	// employer holds: that of one about a week old at the default half-life (0.25
	// floor + 0.75 x 2^-0.5 = 0.78), above the 0.34 the live ledger's dated
	// postings average and below the 1.0 of one dated today.
	DefaultNeutralFresh = 0.78
	// CompanyMin and CompanyMax bound the company factor under
	// DefaultWeights (CompanySpan 0.10): marks only lift it.
	CompanyMin = 1.0
	CompanyMax = 1.1
)

// relevanceShrink is the prior's pseudo-weight in the displayed relevance,
// in the same units as the additive shares (which sum to 1).
const relevanceShrink = 0.10

// Score ranks in by DefaultWeights.
//
// Deprecated: Score ignores fitted weights, Platt calibration, and marks.
// Production code must score via RankContext.ScoreOf or RankContext.OrderOf
// (or ScoreWith with explicit Weights).
func Score(in Inputs) Result { return ScoreWith(in, DefaultWeights()) }

// DefaultWeights are the shipped constants.
func DefaultWeights() Weights {
	return Weights{
		// Meaning leads: role fit, the knowledge-base embedding match and DevPrism's
		// coverage carry the blend. Keyword overlap is a surface string, so it only
		// breaks ties (it was 0.10 against semantic's 0.25, and a keyword-rich
		// posting distant in meaning outranked a close one). On rankeval's worlds
		// keyword 0.03 / semantic 0.35 scores NDCG@10 0.7346 against 0.7341 before:
		// the metric is flat here, so the choice rests on the principle, not the gain.
		Fit: 0.40, Coverage: 0.20, Semantic: 0.35, Keyword: 0.03, Title: 0.10, Employer: 0.05,
		// A judged posting's blend gains the model's read of its work; an unjudged
		// one is unchanged (the part is left out, not filled with a prior).
		KBMatch:      0.15,
		UnknownPrior: 0.40, AnsweredConf: 0.70, DisagreeConf: 0.50,
		PenaltyStrength: 0.80, Mismatch: 0.60, ExcludedTitle: 0.25, UnsureGate: 0.85,
		FreshFloor: 0.25, HalfLifeDays: DefaultScoreHalfLifeDays, NeutralFresh: DefaultNeutralFresh,
		CompanyMinMarks: 0, CompanySmoothing: 8, CompanySpan: 0.10,
		// Thin evidence shrinks toward the prior hard: a posting known only by its
		// semantic score reads well below one with every part known at that value.
		KnownMatch: true, MatchShrink: 0.30,
	}
}

// unknownAgeHalfLives is the age, in half-lives, an undated posting is assumed
// to have when first seen (Weights.UnknownAgeDays unset): 2^-1 puts its
// freshness at 0.25 + 0.75*0.50 = 0.625 at the default floor.
const unknownAgeHalfLives = 1.0

// undatedBoardHalfLives is the global fallback assumed age, in half-lives, for
// an initial-crawl posting on a board detected as omitting posted dates when no
// empirical board age prior is available: 2^-0.75 puts its day-0 freshness at
// 0.25 + 0.75*0.595 = 0.696 at the default floor, strictly below same-day and
// 8-day-old dated postings and DefaultNeutralFresh (0.78), while still decaying
// monotonically as SeenDays grows.
const undatedBoardHalfLives = 0.75

// undatedBoardUnseenHalfLives is the global fallback assumed age, in
// half-lives, for a posting on a detected undated board whose FirstSeen
// timestamp is missing: 2^-1.5 puts its freshness at 0.25 + 0.75*0.354 = 0.515
// at the default floor instead of collapsing to FreshFloor (0.25), while staying
// strictly below initial-crawl postings with a known sighting.
const undatedBoardUnseenHalfLives = 1.5

// minUndatedBoardPriorDays floors empirical undated-board age priors so that
// even in a ledger whose dated postings are all brand-new, an initial-crawl
// undated posting never outranks a recent (8-day-old) dated posting.
const minUndatedBoardPriorDays = 10.0

// finite reports whether v is neither NaN nor infinite.
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// isTriageSlot reports whether slot is a known triage slot (jdtriage.AllSlots).
func isTriageSlot(slot string) bool {
	return jdtriage.IsTriageSlot(slot)
}

// conf is how far a slot's reading is trusted, in [0,1].
func (w Weights) conf(slot string, s Slot) float64 {
	c, calibrated := w.calibrated(slot, s)
	switch {
	case calibrated:
	case s.HasP && finite(s.P):
		c = clamp01(s.P)
	case s.Answered:
		c = clamp01(w.AnsweredConf)
	}
	if s.Disagree && s.ShadowBackend != ShadowEscalate {
		c *= clamp01(w.DisagreeConf)
	}
	return c
}

// calibrated is s's confidence under its (backend, slot) Calibration, falling
// back to the backend-level triage Calibration only for known triage slots
// (jdtriage.IsTriageSlot). At most two map lookups run on the scoring path;
// KBMatch and other non-triage slots never read triage calibration.
func (w Weights) calibrated(slot string, s Slot) (float64, bool) {
	if !s.Answered || s.Backend == "" || !isTriageSlot(slot) {
		return 0, false
	}
	if cal, ok := w.SlotCalibration[CalibrationKey{Backend: s.Backend, Slot: slot}]; ok {
		return cal.Conf(s.P, s.HasP)
	}
	cal, ok := w.Calibration[s.Backend]
	if !ok {
		return 0, false
	}
	return cal.Conf(s.P, s.HasP)
}
