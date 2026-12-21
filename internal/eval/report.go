package eval

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Thresholds are the OpenRouter model's probability cut-offs of the precision table.
var Thresholds = []float64{0.5, 0.6, 0.7, 0.8, 0.9, 0.95}

// UnknownBackend names slots whose backend annotation is missing.
const UnknownBackend = "unknown"

// Cell is one slot x backend measurement over labeled postings. "skip" labels
// are not counted anywhere.
type Cell struct {
	Slot     string `json:"slot"`
	Backend  string `json:"backend"`
	Labeled  int    `json:"labeled"`  // labeled postings this backend was responsible for
	Answered int    `json:"answered"` // of those, reading answered
	Correct  int    `json:"correct"`  // of those, value equals the label
}

// ThresholdRow is the OpenRouter model's precision among answers with p >= P for one slot.
type ThresholdRow struct {
	P        float64 `json:"p"`
	Labeled  int     `json:"labeled"`  // OpenRouter-owned labeled postings for the slot (the coverage denominator)
	Answered int     `json:"answered"` // answered with p >= P
	Correct  int     `json:"correct"`
}

// Threshold is one slot's OpenRouter precision-at-threshold table.
type Threshold struct {
	Slot string         `json:"slot"`
	Rows []ThresholdRow `json:"rows"`
}

// ShadowRow compares one shadow backend and model with the primary and the
// labels for one slot. Labeled counts the labeled postings that backend was
// asked about, including ones where it was unavailable.
type ShadowRow struct {
	Slot           string `json:"slot"`
	Shadow         string `json:"shadow"`                 // shadow backend name
	ShadowModel    string `json:"shadow_model,omitempty"` // recorded triage.<slot>.shadow_model, if any
	Labeled        int    `json:"labeled"`                // labeled postings this shadow was asked about for the slot
	ShadowAnswered int    `json:"shadow_answered"`
	ShadowCorrect  int    `json:"shadow_correct"`
	// ShadowUnavailable counts the asked postings whose shadow reading was
	// recorded as unavailable. A row with no answers shows it.
	ShadowUnavailable int `json:"shadow_unavailable"`
	BothAnswered      int `json:"both_answered"` // primary and shadow both answered
	Agree             int `json:"agree"`
	Disagree          int `json:"disagree"`
	PrimaryRight      int `json:"primary_right"` // among Disagree, primary equals the label
	ShadowRight       int `json:"shadow_right"`  // among Disagree, shadow equals the label
}

// MinPromotionLabels is the fewest labeled postings a shadow must have been
// asked about before a verdict is given. Below it the verdict is
// "insufficient labels", never "not promotable".
const MinPromotionLabels = 30

// Promotion compares a shadow backend with one primary backend on the same
// labeled postings: those where the shadow was asked (a shadow_reading
// annotation) and that primary held the slot. Plan §4: a backend takes over a
// family only when its answered-reading precision meets the primary's at no
// worse coverage. Primaries are never pooled: when the OpenRouter model hits its daily
// cap and the LLM answers the rest, "beats d1-ultra" and "beats the LLM" are separate rows,
// each needing its own MinPromotionLabels.
type Promotion struct {
	Slot            string `json:"slot"`
	Shadow          string `json:"shadow"`                 // shadow backend name
	ShadowModel     string `json:"shadow_model,omitempty"` // recorded triage.<slot>.shadow_model, if any
	Primary         string `json:"primary"`                // the backend that held the slot ("d1-ultra", "llm", ...)
	Asked           int    `json:"asked"`                  // labeled postings the shadow was asked about
	ShadowAnswered  int    `json:"shadow_answered"`
	ShadowCorrect   int    `json:"shadow_correct"`
	PrimaryAnswered int    `json:"primary_answered"` // of the same postings, the primary answered
	PrimaryCorrect  int    `json:"primary_correct"`
	// ShadowUnavailable counts postings where the shadow was asked and recorded
	// as unavailable (it errored or timed out). Rows recorded before the router
	// wrote that reading cannot show their failures.
	ShadowUnavailable int `json:"shadow_unavailable"`
	// ShadowAbstained counts postings where the shadow was asked and recorded as
	// abstained (calibrated noul). Unlike ShadowUnavailable and ShadowFailed,
	// calibrated abstentions are evaluated under the selective-accuracy coverage
	// floor rather than hard-failing no-worse-coverage.
	ShadowAbstained int `json:"shadow_abstained,omitempty"`
	// ShadowFailed counts postings where the shadow was asked and recorded as
	// failed or refused. Like ShadowUnavailable, these penalize coverage.
	ShadowFailed int `json:"shadow_failed,omitempty"`
	// Paired counts postings where both the primary and the shadow answered.
	// PrimaryOnly and ShadowOnly split the paired postings where exactly one of
	// them matched the label: the only postings that separate the two.
	Paired      int `json:"paired"`
	PrimaryOnly int `json:"primary_only"` // primary right, shadow wrong
	ShadowOnly  int `json:"shadow_only"`  // shadow right, primary wrong
}

const (
	// MinDiscordant is the fewest paired postings on which the primary and the
	// shadow differ in correctness before a verdict is given.
	MinDiscordant = 10
	// PromotionBound is T: the shadow is promotable only when the one-sided 95%
	// exact lower bound of ShadowOnly/(PrimaryOnly+ShadowOnly) is at least this.
	// 0.5 would demand the shadow be shown at least as good; 0.4 allows it to be
	// a little worse (owner's choice, 2026-10-19).
	PromotionBound = 0.4
	// promotionAlpha is the one-sided error rate of that bound.
	promotionAlpha = 0.05
	// MinSelectiveCoverage is the minimum fraction of primary-answered postings
	// a shadow using calibrated abstentions (decide.Abstained) must answer to
	// qualify for selective-accuracy promotion.
	MinSelectiveCoverage = 0.70
	// HighAgreementMinPaired is the fewest paired answered postings required
	// before the Wilson lower-bound high-agreement gate can resolve a slot with
	// fewer than MinDiscordant disagreements (e.g., 100-posting sponsorship
	// windows), without relaxing smaller 30-posting splits.
	HighAgreementMinPaired = 60
	// HighAgreementAccuracyFloor is the minimum one-sided 95% Wilson lower bound
	// on shadow accuracy required by the high-agreement gate.
	HighAgreementAccuracyFloor = 0.85
	// HighAgreementMargin is the maximum allowed gap between the primary's
	// accuracy and the shadow's one-sided 95% Wilson accuracy lower bound under
	// the high-agreement gate.
	HighAgreementMargin = 0.05
	// wilsonZOneSided95 is Phi^{-1}(0.95), matching promotionAlpha = 0.05.
	wilsonZOneSided95 = 1.6448536269514722
)

// Discordant is the number of paired postings where exactly one of the primary
// and the shadow matched the label.
func (p Promotion) Discordant() int { return p.PrimaryOnly + p.ShadowOnly }

// ShadowLowerBound is the one-sided 95% exact (Clopper-Pearson) lower bound of
// the share of discordant postings the shadow got right.
func (p Promotion) ShadowLowerBound() float64 {
	return lowerBound(p.ShadowOnly, p.Discordant(), promotionAlpha)
}

// ShadowAccuracyLowerBound is the one-sided 95% Wilson score lower bound of the
// shadow's selective accuracy (ShadowCorrect / ShadowAnswered).
func (p Promotion) ShadowAccuracyLowerBound() float64 {
	return wilsonLowerBound(p.ShadowCorrect, p.ShadowAnswered, wilsonZOneSided95)
}

// coverageFailure checks coverage and selective accuracy. Runtime failures
// (ShadowUnavailable, ShadowFailed) or any non-abstention deficit below
// PrimaryAnswered fail no-worse-coverage. Pure calibrated abstentions
// (ShadowAbstained) are evaluated against MinSelectiveCoverage and must meet or
// exceed the primary's accuracy on answered postings.
func (p Promotion) coverageFailure() string {
	if p.ShadowAnswered+p.ShadowAbstained < p.PrimaryAnswered {
		return fmt.Sprintf("not promotable: coverage %d/%d < primary %d/%d", p.ShadowAnswered, p.Asked, p.PrimaryAnswered, p.Asked)
	}
	if p.ShadowAnswered < p.PrimaryAnswered {
		cov := float64(p.ShadowAnswered) / float64(p.PrimaryAnswered)
		if cov < MinSelectiveCoverage {
			return fmt.Sprintf("not promotable: selective coverage %d/%d (%.1f%%) < floor %.0f%%",
				p.ShadowAnswered, p.PrimaryAnswered, cov*100, MinSelectiveCoverage*100)
		}
		if p.ShadowCorrect*p.PrimaryAnswered < p.PrimaryCorrect*p.ShadowAnswered {
			return fmt.Sprintf("not promotable: selective accuracy %.1f%% (%d/%d) < primary %.1f%% (%d/%d)",
				float64(p.ShadowCorrect)*100/float64(p.ShadowAnswered), p.ShadowCorrect, p.ShadowAnswered,
				float64(p.PrimaryCorrect)*100/float64(p.PrimaryAnswered), p.PrimaryCorrect, p.PrimaryAnswered)
		}
	}
	return ""
}

// meetsHighAgreementGate reports whether a high-agreement slot with fewer than
// MinDiscordant disagreements has enough paired evidence and high enough Wilson
// lower-bound accuracy relative to the primary to resolve cleanly inside a
// 100-posting window.
func (p Promotion) meetsHighAgreementGate() bool {
	if p.Paired < HighAgreementMinPaired || p.ShadowAnswered <= 0 || p.PrimaryAnswered <= 0 {
		return false
	}
	if p.ShadowOnly < p.PrimaryOnly {
		return false
	}
	if p.ShadowCorrect*p.PrimaryAnswered < p.PrimaryCorrect*p.ShadowAnswered {
		return false
	}
	primaryAcc := float64(p.PrimaryCorrect) / float64(p.PrimaryAnswered)
	shadowLB := p.ShadowAccuracyLowerBound()
	return shadowLB >= HighAgreementAccuracyFloor && shadowLB >= primaryAcc-HighAgreementMargin
}

// Verdict is the promotion decision and its reason, with counts. It needs the
// 30-label floor, coverage (allowing calibrated abstentions above
// MinSelectiveCoverage when selective accuracy meets or beats the primary, while
// runtime failures still fail coverage), and then a paired comparison on the
// postings both answered: either at least MinDiscordant disagreements clearing
// PromotionBound, or a high-agreement Wilson lower-bound pass on large windows.
func (p Promotion) Verdict() string { return p.verdict(MinPromotionLabels) }

// verdict is Verdict with the asked and paired floor given: MinPromotionLabels
// for the all-labels table, the split's own (Split.PromotionFloor) for the
// held-out one. The discordant floor and the bound are the same for both.
func (p Promotion) verdict(floor int) string {
	if p.Asked < floor {
		return fmt.Sprintf("insufficient labels (%d/%d)", p.Asked, floor)
	}
	switch {
	case p.PrimaryAnswered == 0:
		return "no primary baseline (the chain answered none of these)"
	case p.ShadowAnswered == 0:
		return "not promotable: the shadow answered none of these"
	}
	if why := p.coverageFailure(); why != "" {
		return why
	}
	if p.Paired < floor {
		return fmt.Sprintf("insufficient paired labels (%d/%d)", p.Paired, floor)
	}
	if p.Discordant() < MinDiscordant {
		if p.meetsHighAgreementGate() {
			return "promotable"
		}
		return fmt.Sprintf("insufficient disagreements (%d/%d)", p.Discordant(), MinDiscordant)
	}
	if lb := p.ShadowLowerBound(); lb < PromotionBound {
		return fmt.Sprintf("not promotable: shadow right in %d of %d disagreements, lower bound %.2f < %.2f",
			p.ShadowOnly, p.Discordant(), lb, PromotionBound)
	}
	return "promotable"
}

// wilsonLowerBound is the one-sided Wilson score lower bound for k successes in
// n trials at normal quantile z.
func wilsonLowerBound(k, n int, z float64) float64 {
	if k <= 0 || n <= 0 || k > n {
		return 0
	}
	nf := float64(n)
	p := float64(k) / nf
	z2 := z * z
	den := 1 + z2/nf
	center := (p + z2/(2*nf)) / den
	half := z * math.Sqrt(p*(1-p)/nf+z2/(4*nf*nf)) / den
	if lo := center - half; lo > 0 {
		return lo
	}
	return 0
}

// lowerBound is the one-sided exact (Clopper-Pearson) lower confidence bound at
// level 1-alpha for a binomial proportion with k successes in n trials: the p
// at which P(X >= k) = alpha. It is 0 when k is 0 or n is not positive.
func lowerBound(k, n int, alpha float64) float64 {
	if k <= 0 || n <= 0 || k > n {
		return 0
	}
	lg := func(x float64) float64 { v, _ := math.Lgamma(x); return v }
	tail := func(p float64) float64 {
		var sum float64
		for i := k; i <= n; i++ {
			sum += math.Exp(lg(float64(n)+1) - lg(float64(i)+1) - lg(float64(n-i)+1) +
				float64(i)*math.Log(p) + float64(n-i)*math.Log1p(-p))
		}
		return sum
	}
	lo, hi := 0.0, 1.0
	for i := 0; i < 60; i++ {
		mid := (lo + hi) / 2
		if tail(mid) < alpha {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// Report is the evaluation of ledger records against the label set.
type Report struct {
	Records      int `json:"records"`       // ledger records examined
	WithTriage   int `json:"with_triage"`   // of those, with any triage annotation
	LabelEntries int `json:"label_entries"` // distinct keys in the label file
	Matched      int `json:"matched"`       // label entries that have a ledger record
	NoTriage     int `json:"no_triage"`     // matched labels whose record has no triage annotations
	// Inherited counts records whose reading was copied from another posting
	// (triage.inherited_from). They are left out of every other count: a copy
	// is not a second observation, and counting it would inflate n.
	Inherited      int    `json:"inherited"`
	MalformedLines int    `json:"malformed_lines"` // label-file lines skipped as unreadable
	LoadError      string `json:"load_error"`
	// LegacyPrimary counts scored slot readings whose primary backend was
	// recorded as LegacyOpenRouterName and is reported under
	// LegacyOpenRouterModel (an OpenRouter model being configured).
	LegacyPrimary int `json:"legacy_primary"`
	// ProbabilityBackend is the backend the threshold tables are built from.
	ProbabilityBackend string `json:"probability_backend"`
	// SelectedOnReading counts triage label entries excluded because they were
	// drawn on a model's reading (disagree:* or neighbour:*).
	SelectedOnReading int `json:"selected_on_reading,omitempty"`
	// Engineering counts triage label entries excluded because they were drawn
	// from the engineering stratum.
	Engineering int `json:"engineering,omitempty"`

	Cells      []Cell      `json:"cells"`
	Thresholds []Threshold `json:"thresholds"`
	// Shadow and Promotions hold only uniform (unconditioned) shadow readings.
	// Conditioned subsets (escalate and drop_candidates) are kept in their own
	// stratified slices below so they never distort uniform promotion verdicts.
	Shadow     []ShadowRow `json:"shadow"`
	Promotions []Promotion `json:"promotions"`

	EscalateShadow          []ShadowRow `json:"escalate_shadow,omitempty"`
	EscalatePromotions      []Promotion `json:"escalate_promotions,omitempty"`
	DropCandidateShadow     []ShadowRow `json:"drop_candidate_shadow,omitempty"`
	DropCandidatePromotions []Promotion `json:"drop_candidate_promotions,omitempty"`
}

// shadowStratum classifies a shadow reading's sampling regime.
type shadowStratum int

const (
	stratumUniform shadowStratum = iota
	stratumEscalate
	stratumDropCandidates
)

const dropCandidatesShadowMode = "drop_candidates"

// unbiasedTriageLabels keeps triage label entries that are neither
// SelectedOnReading (disagree:*, neighbour:*) nor EngineeringStratum, returning
// the unbiased subset and the counts excluded for each reason.
func unbiasedTriageLabels(labels map[posting.Key]Entry) (out map[posting.Key]Entry, selected, engineering int) {
	triage := triageLabels(labels)
	out = make(map[posting.Key]Entry, len(triage))
	for k, e := range triage {
		if SelectedOnReading(e.Source) {
			selected++
			continue
		}
		if EngineeringStratum(e.Source) {
			engineering++
			continue
		}
		out[k] = e
	}
	return out, selected, engineering
}

// classifyShadowStratum determines whether a slot's shadow reading belongs to
// the uniform sample, the low-p escalate subset, or the drop_candidates subset.
// Classification is applied strictly on read without rewriting the ledger.
func classifyShadowStratum(r ledger.Record, slot, pre, primaryBackend, shadowBackend string, dropRulesBySlot map[string][]DropRuleSpec) shadowStratum {
	mode := strings.TrimSpace(r.Annotations[pre+ledger.AnnTriageSuffixShadowMode])
	if shadowBackend == escalateShadow || mode == escalateShadow {
		return stratumEscalate
	}
	if mode == dropCandidatesShadowMode {
		return stratumDropCandidates
	}
	// Legacy untagged drop_candidates detection: dropShadower asks only the
	// drop-candidate slot(s) of a posting, leaving other primary-read triage
	// slots on the same record without any shadow_reading. Uniform sampling
	// asks every slot (except lappi per-slot promotion, which skips promoted
	// slots). Require at least one other primary-read triage slot with no
	// shadow_reading so single-slot unit-test records stay uniform.
	if shadowBackend != "lappi" {
		hasOtherUnshadowed := false
		for _, other := range jdtriage.AllSlots() {
			if other.Name == slot {
				continue
			}
			opre := ledger.AnnTriagePrefix + other.Name
			if r.Annotations[opre+ledger.AnnTriageSuffixReading] != "" && r.Annotations[opre+ledger.AnnTriageSuffixShadowReading] == "" {
				hasOtherUnshadowed = true
				break
			}
		}
		if hasOtherUnshadowed {
			if rules := dropRulesBySlot[slot]; len(rules) > 0 {
				if p, err := strconv.ParseFloat(r.Annotations[pre+ledger.AnnTriageSuffixP], 64); err == nil && !math.IsNaN(p) {
					if dropsOn(rules, r.Annotations[pre], p) {
						return stratumDropCandidates
					}
				}
			} else if r.Status == posting.Dropped {
				return stratumDropCandidates
			}
		}
	}
	return stratumUniform
}

// triageLabels keeps the entries that label at least one triage slot. A
// would_apply-only entry (the audit's) says nothing about a backend's reading,
// and counting it would inflate the triage report and move the held-out split.
func triageLabels(labels map[posting.Key]Entry) map[posting.Key]Entry {
	out := make(map[posting.Key]Entry, len(labels))
	for k, e := range labels {
		for slot := range e.Labels {
			if !auditSlot(slot) {
				out[k] = e
				break
			}
		}
	}
	return out
}

func ratio(num, den int) (float64, bool) {
	if den <= 0 {
		return 0, false
	}
	return float64(num) / float64(den), true
}

// BuildReport scores each backend's triage annotations in recs against the labels in
// s, per slot x backend. Labeled counts postings the backend was responsible
// for; precision = correct/answered; coverage = answered/labeled. A "skip"
// label is excluded from every denominator.
//
// names maps primary readings filed under the OpenRouter model's old name to
// the model that wrote them (see Names); rep.LegacyPrimary counts how many were.
func BuildReport(recs []ledger.Record, s *Store, names Names) Report {
	labels, bad, err := s.Labels()
	return buildReport(recs, labels, bad, err, names)
}

// buildReport is BuildReport over an already-read label set. BuildHeldOut
// calls it with the held-out subset, so both reports share one arithmetic.
func buildReport(recs []ledger.Record, labels map[posting.Key]Entry, bad int, err error, names Names) Report {
	labels, selectedOut, engineeringOut := unbiasedTriageLabels(labels)
	rep := Report{
		Records:            len(recs),
		ProbabilityBackend: names.probability(),
		SelectedOnReading:  selectedOut,
		Engineering:        engineeringOut,
	}
	rep.MalformedLines = bad
	if err != nil {
		rep.LoadError = err.Error()
	}
	rep.LabelEntries = len(labels)

	dropRulesBySlot := map[string][]DropRuleSpec{}
	for _, dr := range names.DropRules {
		if dr.MinP > 0 && dr.MinP <= 1 {
			dropRulesBySlot[dr.Slot] = append(dropRulesBySlot[dr.Slot], dr)
		}
	}

	type ck struct{ slot, backend string }
	cells := map[ck]*Cell{}
	thr := map[string][]ThresholdRow{}
	type sk struct{ slot, shadow, shadowModel string }
	type pk struct{ slot, shadow, shadowModel, primary string }
	shadowByStratum := [3]map[sk]*ShadowRow{{}, {}, {}}
	promoByStratum := [3]map[pk]*Promotion{{}, {}, {}}

	for _, r := range recs {
		if Inherited(r) {
			rep.Inherited++
			continue
		}
		if hasTriage(r) {
			rep.WithTriage++
		}
		e, ok := labels[r.Key]
		if !ok {
			continue
		}
		rep.Matched++
		if !hasTriage(r) {
			rep.NoTriage++
			continue
		}
		for _, sl := range jdtriage.AllSlots() {
			want := e.Labels[sl.Name]
			if want == "" || want == Skip {
				continue
			}
			pre := ledger.AnnTriagePrefix + sl.Name
			reading, has := r.Annotations[pre+ledger.AnnTriageSuffixReading]
			if !has {
				continue
			}
			backend, mapped := names.primary(r.Annotations[pre+ledger.AnnTriageSuffixBackend])
			if mapped {
				rep.LegacyPrimary++
			}
			if backend == "" {
				backend = UnknownBackend
			}
			c := cells[ck{sl.Name, backend}]
			if c == nil {
				c = &Cell{Slot: sl.Name, Backend: backend}
				cells[ck{sl.Name, backend}] = c
			}
			got := r.Annotations[pre]
			answered := reading == "answered"
			c.Labeled++
			if answered {
				c.Answered++
				if got == want {
					c.Correct++
				}
			}

			if backend == names.probability() {
				rows := thr[sl.Name]
				if rows == nil {
					rows = make([]ThresholdRow, len(Thresholds))
					for i, t := range Thresholds {
						rows[i].P = t
					}
				}
				p, perr := strconv.ParseFloat(r.Annotations[pre+ledger.AnnTriageSuffixP], 64)
				for i := range rows {
					rows[i].Labeled++
					if answered && perr == nil && p >= rows[i].P {
						rows[i].Answered++
						if got == want {
							rows[i].Correct++
						}
					}
				}
				thr[sl.Name] = rows
			}

			shReading, asked := shadowAsked(r.Annotations, pre, backend)
			sb := r.Annotations[pre+ledger.AnnTriageSuffixShadowBackend]
			if sb == "" {
				sb = UnknownBackend
			}
			sm := strings.TrimSpace(r.Annotations[pre+ledger.AnnTriageSuffixShadowModel])
			stratum := classifyShadowStratum(r, sl.Name, pre, backend, sb, dropRulesBySlot)
			if asked {
				promo := promoByStratum[stratum]
				k := pk{sl.Name, sb, sm, backend}
				p := promo[k]
				if p == nil {
					p = &Promotion{Slot: sl.Name, Shadow: sb, ShadowModel: sm, Primary: backend}
					promo[k] = p
				}
				p.Asked++
				if answered {
					p.PrimaryAnswered++
					if got == want {
						p.PrimaryCorrect++
					}
				}
				switch shReading {
				case "unavailable":
					p.ShadowUnavailable++
				case "abstained":
					p.ShadowAbstained++
				case "failed", "refused":
					p.ShadowFailed++
				}
				if shReading == "answered" {
					p.ShadowAnswered++
					shadowRight := r.Annotations[pre+ledger.AnnTriageSuffixShadow] == want
					if shadowRight {
						p.ShadowCorrect++
					}
					if answered {
						primaryRight := got == want
						p.Paired++
						switch {
						case primaryRight && !shadowRight:
							p.PrimaryOnly++
						case shadowRight && !primaryRight:
							p.ShadowOnly++
						}
					}
				}
			}

			// One row per (shadow_backend, shadow_model) and stratum: distinct
			// candidate models and conditioned subsets never pool.
			sh, answeredShadow := r.Annotations[pre+ledger.AnnTriageSuffixShadow]
			if !asked && !answeredShadow {
				continue
			}
			shadow := shadowByStratum[stratum]
			sr := shadow[sk{sl.Name, sb, sm}]
			if sr == nil {
				sr = &ShadowRow{Slot: sl.Name, Shadow: sb, ShadowModel: sm}
				shadow[sk{sl.Name, sb, sm}] = sr
			}
			sr.Labeled++
			if r.Annotations[pre+ledger.AnnTriageSuffixShadowReading] == "unavailable" {
				sr.ShadowUnavailable++
			}
			if answeredShadow {
				sr.ShadowAnswered++
				if sh == want {
					sr.ShadowCorrect++
				}
				if answered {
					sr.BothAnswered++
					if sh == got {
						sr.Agree++
					} else {
						sr.Disagree++
						if got == want {
							sr.PrimaryRight++
						}
						if sh == want {
							sr.ShadowRight++
						}
					}
				}
			}
		}
	}

	collectShadow := func(m map[sk]*ShadowRow, slot string) []ShadowRow {
		var keys []sk
		for k := range m {
			if k.slot == slot {
				keys = append(keys, k)
			}
		}
		slices.SortFunc(keys, func(a, b sk) int {
			return cmp.Or(cmp.Compare(a.shadow, b.shadow), cmp.Compare(a.shadowModel, b.shadowModel))
		})
		out := make([]ShadowRow, 0, len(keys))
		for _, k := range keys {
			out = append(out, *m[k])
		}
		return out
	}
	collectPromo := func(m map[pk]*Promotion, slot string) []Promotion {
		var keys []pk
		for k := range m {
			if k.slot == slot {
				keys = append(keys, k)
			}
		}
		slices.SortFunc(keys, func(a, b pk) int {
			return cmp.Or(cmp.Compare(a.shadow, b.shadow), cmp.Compare(a.shadowModel, b.shadowModel), cmp.Compare(a.primary, b.primary))
		})
		out := make([]Promotion, 0, len(keys))
		for _, k := range keys {
			out = append(out, *m[k])
		}
		return out
	}

	for _, sl := range jdtriage.AllSlots() {
		var backends []string
		for k := range cells {
			if k.slot == sl.Name {
				backends = append(backends, k.backend)
			}
		}
		slices.Sort(backends)
		for _, b := range backends {
			rep.Cells = append(rep.Cells, *cells[ck{sl.Name, b}])
		}
		if rows, ok := thr[sl.Name]; ok {
			rep.Thresholds = append(rep.Thresholds, Threshold{Slot: sl.Name, Rows: rows})
		}
		// A shadow that was asked but answered nothing keeps its row: dropping
		// it would hide a backend that is down behind the caption's "including
		// ones where it was unavailable".
		rep.Shadow = append(rep.Shadow, collectShadow(shadowByStratum[stratumUniform], sl.Name)...)
		rep.Promotions = append(rep.Promotions, collectPromo(promoByStratum[stratumUniform], sl.Name)...)
		rep.EscalateShadow = append(rep.EscalateShadow, collectShadow(shadowByStratum[stratumEscalate], sl.Name)...)
		rep.EscalatePromotions = append(rep.EscalatePromotions, collectPromo(promoByStratum[stratumEscalate], sl.Name)...)
		rep.DropCandidateShadow = append(rep.DropCandidateShadow, collectShadow(shadowByStratum[stratumDropCandidates], sl.Name)...)
		rep.DropCandidatePromotions = append(rep.DropCandidatePromotions, collectPromo(promoByStratum[stratumDropCandidates], sl.Name)...)
	}
	return rep
}

func pct(num, den int) string {
	v, ok := ratio(num, den)
	if !ok {
		return fmt.Sprintf("n/a (%d/%d)", num, den)
	}
	return fmt.Sprintf("%.1f%% (%d/%d)", v*100, num, den)
}

// Markdown renders the report. Every rate carries its counts, and a rate with
// an empty denominator prints "n/a", never NaN.
func (r Report) Markdown() string {
	var b strings.Builder
	b.WriteString("# Vani triage evaluation\n\n")
	fmt.Fprintf(&b, "- ledger records: %d, with triage annotations: %d\n", r.Records, r.WithTriage)
	fmt.Fprintf(&b, "- labeled postings: %d, matched to a ledger record: %d (%d without triage annotations, not scored)\n",
		r.LabelEntries, r.Matched, r.NoTriage)
	if r.Inherited > 0 {
		fmt.Fprintf(&b, "- records with an inherited reading (copied from an identical posting), left out of every count: %d\n", r.Inherited)
	}
	if r.MalformedLines > 0 {
		fmt.Fprintf(&b, "- label lines skipped as unreadable: %d\n", r.MalformedLines)
	}
	if r.LoadError != "" {
		fmt.Fprintf(&b, "- LABELS COULD NOT BE READ: %s; the figures below are not valid\n", r.LoadError)
	}
	if r.LegacyPrimary > 0 {
		fmt.Fprintf(&b, "- primary readings recorded under the old name %q and counted as %q: %d\n",
			LegacyOpenRouterName, LegacyOpenRouterModel, r.LegacyPrimary)
	}
	if r.SelectedOnReading > 0 {
		fmt.Fprintf(&b, "- left out: %d label(s) selected on a model's reading (disagree/neighbour)\n", r.SelectedOnReading)
	}
	if r.Engineering > 0 {
		fmt.Fprintf(&b, "- left out: %d label(s) from the engineering stratum\n", r.Engineering)
	}
	b.WriteString("- \"skip\" labels are excluded from every denominator; the labeled set is a sample, not the whole ledger\n\n")

	if len(r.Cells) == 0 {
		b.WriteString("No labeled postings with triage annotations: n/a\n")
		return b.String()
	}

	b.WriteString("## Precision and coverage by slot and backend\n\n")
	b.WriteString("| slot | backend | labeled | answered | correct | precision | coverage |\n|---|---|---|---|---|---|---|\n")
	for _, c := range r.Cells {
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %s | %s |\n", c.Slot, c.Backend, c.Labeled, c.Answered, c.Correct,
			pct(c.Correct, c.Answered), pct(c.Answered, c.Labeled))
	}

	for _, t := range r.Thresholds {
		fmt.Fprintf(&b, "\n## %s precision at p threshold: %s\n\n", r.ProbabilityBackend, t.Slot)
		b.WriteString("| p >= | answered | correct | precision | coverage |\n|---|---|---|---|---|\n")
		for _, row := range t.Rows {
			fmt.Fprintf(&b, "| %.2f | %d | %d | %s | %s |\n", row.P, row.Answered, row.Correct,
				pct(row.Correct, row.Answered), pct(row.Answered, row.Labeled))
		}
	}

	if len(r.Shadow) > 0 {
		b.WriteString("\n## Shadow backend\n\n")
		b.WriteString("One row per shadow backend and model (uniform sample only); \"labeled\" is the labeled postings that backend was asked about, including ones where it was unavailable.\n\n")
		writeShadowRows(&b, r.Shadow)
	}

	if len(r.Promotions) > 0 {
		b.WriteString("\n## Promotion\n\n")
		fmt.Fprintf(&b, "Shadow vs each primary backend on the labeled postings the shadow was asked about and that backend held (uniform sample only; conditioned escalate and drop_candidates subsets are reported separately below). A verdict needs at least %d of them per row, a shadow that answers at least as often as the primary, and then a paired comparison on the postings both answered: at least %d where exactly one was right, and a one-sided 95%% exact lower bound on the shadow's share of those of at least %.2f. Promotion is a config change you make (decide.lappi.primary), never automatic.\n\n", MinPromotionLabels, MinDiscordant, PromotionBound)
		legacy := writePromotions(&b, r.Promotions, MinPromotionLabels)
		b.WriteString("\n\"primary only\" and \"shadow only\" are paired postings where only that side matched the label. Postings recorded before the router wrote an unavailable shadow reading cannot show shadow failures.\n")
		if legacy {
			fmt.Fprintf(&b, "Shadow %q is a row recorded before the model was named in the backend (it pools whichever local model ran then; see docs/FOLLOWUPS.md).\n", LegacyLocalShadow)
		}
	}

	if len(r.EscalateShadow) > 0 || len(r.EscalatePromotions) > 0 {
		b.WriteString("\n## Conditioned shadow: escalate (low-p subset)\n\n")
		b.WriteString("Readings conditioned on low primary probability (`p < decide.escalate.below_p`); kept separate from uniform promotion verdicts.\n\n")
		if len(r.EscalateShadow) > 0 {
			writeShadowRows(&b, r.EscalateShadow)
			b.WriteString("\n")
		}
		if len(r.EscalatePromotions) > 0 {
			writePromotions(&b, r.EscalatePromotions, MinPromotionLabels)
		}
	}

	if len(r.DropCandidateShadow) > 0 || len(r.DropCandidatePromotions) > 0 {
		b.WriteString("\n## Conditioned shadow: drop_candidates\n\n")
		b.WriteString("Readings conditioned on drop-candidate slots (`decide.shadow_mode: drop_candidates`); kept separate from uniform promotion verdicts.\n\n")
		if len(r.DropCandidateShadow) > 0 {
			writeShadowRows(&b, r.DropCandidateShadow)
			b.WriteString("\n")
		}
		if len(r.DropCandidatePromotions) > 0 {
			writePromotions(&b, r.DropCandidatePromotions, MinPromotionLabels)
		}
	}
	return b.String()
}

func writeShadowRows(b *strings.Builder, rows []ShadowRow) {
	b.WriteString("| slot | shadow | labeled | shadow answered | shadow precision | both answered | agreement | disagree | primary right | shadow right |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for _, s := range rows {
		answered, precision := strconv.Itoa(s.ShadowAnswered), pct(s.ShadowCorrect, s.ShadowAnswered)
		if s.ShadowAnswered == 0 {
			answered, precision = fmt.Sprintf("no answers (%d unavailable)", s.ShadowUnavailable), "n/a"
		}
		fmt.Fprintf(b, "| %s | %s | %d | %s | %s | %d | %s | %d | %d | %d |\n", s.Slot, formatShadowDisplay(s.Shadow, s.ShadowModel), s.Labeled, answered,
			precision, s.BothAnswered, pct(s.Agree, s.BothAnswered),
			s.Disagree, s.PrimaryRight, s.ShadowRight)
	}
}

// writePromotions writes the Promotion table rows and reports if any row has legacy local shadow.
// floor is the asked and paired floor each verdict is given.
func writePromotions(b *strings.Builder, ps []Promotion, floor int) bool {
	b.WriteString("| slot | shadow | primary | asked | shadow precision | shadow coverage | primary precision | primary coverage | shadow unavailable | paired | primary only | shadow only | verdict |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	legacy := false
	for _, p := range ps {
		if p.Shadow == LegacyLocalShadow {
			legacy = true
		}
		fmt.Fprintf(b, "| %s | %s | %s | %d | %s | %s | %s | %s | %d | %d | %d | %d | %s |\n", p.Slot, formatShadowDisplay(p.Shadow, p.ShadowModel), p.Primary, p.Asked,
			pct(p.ShadowCorrect, p.ShadowAnswered), pct(p.ShadowAnswered, p.Asked),
			pct(p.PrimaryCorrect, p.PrimaryAnswered), pct(p.PrimaryAnswered, p.Asked),
			p.ShadowUnavailable, p.Paired, p.PrimaryOnly, p.ShadowOnly, p.verdict(floor))
	}
	return legacy
}

// shadowAsked reports the shadow reading recorded under pre and whether a shadow
// really read the slot. "not_asked" (older records from a slot-filtered shadow)
// is not a shadow reading, and a shadow backend equal to the slot's primary
// backend is the primary paired against itself; neither makes a report row.
func shadowAsked(ann map[string]string, pre, primary string) (string, bool) {
	rd, ok := ann[pre+ledger.AnnTriageSuffixShadowReading]
	if !ok || rd == "not_asked" {
		return rd, false
	}
	if sb := ann[pre+ledger.AnnTriageSuffixShadowBackend]; sb != "" && sb == primary {
		return rd, false
	}
	return rd, true
}
