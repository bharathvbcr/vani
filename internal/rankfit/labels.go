package rankfit

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Grades order the labels: a pair trains, and a held-out pair is scored, when
// one posting's grade is above the other's.
const (
	GradeNo    = 0
	GradeMaybe = 1
	GradeYes   = 2
)

// SignalKind identifies how a training label was produced.
type SignalKind string

const (
	// SignalJudged is an audit or manual judgment.
	SignalJudged SignalKind = "judged"
	// SignalMark is an explicit owner mark (saved, applied, or hidden).
	SignalMark SignalKind = "mark"
	// SignalPassed is a shown posting left unmarked.
	SignalPassed SignalKind = "passed"
)

// Target is one posting's training label.
type Target struct {
	Grade int
	// Judged is true when Grade is an audit judgment (feedback), the ground
	// truth the fit is evaluated on, rather than a mark or an impression.
	Judged bool
	// Signal identifies whether this label came from a judgment, an explicit
	// mark, or a passed impression.
	Signal SignalKind
	// Scores are Score's parts as the owner saw them: when judged, or when a
	// surface last showed the posting. Nil means none were recorded and the
	// caller scores the posting now.
	Scores *feedback.Scores
	// Source, PSelect, and DrawPool are the audit's sampling stratum,
	// inclusion probability, and draw-time stratum pool size of a judgment
	// (eval.Entry). A judgment drawn by the audit has Source and PSelect
	// (and DrawPool when recorded); a manual one, a mark and an impression
	// have none.
	Source   string
	PSelect  float64
	DrawPool int `json:"draw_pool,omitempty"`
	// Cell optionally overrides CellOf(Source) for post-stratification when a
	// sampled audit label's drop class was renamed after the label was drawn.
	// Empty falls back to CellOf(Source). Must be empty on unsampled targets.
	Cell string
}

// Sampled reports whether source names an audit stratum, so the label carries
// an inclusion probability. Empty and eval.SourceManual do not.
func Sampled(source string) bool { return source != "" && source != eval.SourceManual }

// The audit's strata for the per-stratum held-out report: what the ranking
// actually orders (a scored decile) against what the engine dropped, which the
// audit oversamples (eval.AuditDropped against eval.AuditScored).
const (
	StratumScored  = "scored"
	StratumDropped = "dropped"
)

// StratumOf names the stratum of an audit source ("decile:10" is scored,
// "dropped:<class>" is dropped); "" for anything else.
func StratumOf(source string) string {
	switch {
	case strings.HasPrefix(source, "decile:"):
		return StratumScored
	case strings.HasPrefix(source, "dropped:"):
		return StratumDropped
	}
	return ""
}

// CellOf maps an audit source to its post-stratification cell, matching
// eval.AuditCell and internal/eval/droprecall.go: score deciles ("decile:*")
// group under eval.CellKept, each drop class ("dropped:*") and any other
// sampled stratum stays its own cell, and unsampled sources return "".
func CellOf(source string) string {
	if !Sampled(source) {
		return ""
	}
	if strings.HasPrefix(source, "decile:") {
		return eval.CellKept
	}
	return source
}

// checkInclusion validates a label's sampling: a sampled one needs PSelect in
// (0, 1] (false for NaN), any other carries none. It is the fit's boundary, so
// a bad probability is refused here rather than turned into an infinite or
// negative weight.
func checkInclusion(key, source string, p float64) error {
	if Sampled(source) {
		if !(p >= eval.MinInclusionProbability && p <= 1) {
			return fmt.Errorf("rankfit: %s p_select %v must be in [%g, 1]", key, p, eval.MinInclusionProbability)
		}
		return nil
	}
	if p != 0 {
		return fmt.Errorf("rankfit: %s has p_select %v but no sampling stratum", key, p)
	}
	return nil
}

// TargetCounts says what Targets rests on.
type TargetCounts struct {
	// Judged counts usable judgments by verdict (skip left out).
	Yes, Maybe, No int
	// Saved counts saved or applied marks, Hidden hidden ones, Passed shown
	// postings left unmarked; each only where no judgment overrides it.
	Saved, Hidden, Passed int
	// Skipped counts judgments of "can't tell", which label nothing.
	Skipped int
	// Closed counts yes, maybe and no judgments drawn from the audit's closed
	// strata (dead or duplicate postings), kept out of the fit: they measure
	// liveness and the duplicate fold, not what the ranking orders. A skip
	// there counts in Skipped.
	Closed int
	// Selected counts yes, maybe and no judgments drawn from the audit's
	// disagreement cells (eval.SelectedOnReading), kept out of the fit: they
	// were chosen because of a model's reading.
	Selected int
	// Engineering counts yes, maybe and no judgments drawn by the audit's
	// engineering group (eval.EngineeringStratum), kept out of the fit: a
	// random sample of the engineering postings, whose raw 1/p_select would
	// count them twice beside the deciles (until the fit's weights are
	// post-stratified; second Fable review, third pass).
	Engineering int
}

// Judged is the usable judgment count the weight fit's threshold is on.
func (c TargetCounts) Judged() int { return c.Yes + c.Maybe + c.No }

// Targets merges the signals the owner chose (docs/RANKING_PLAN.md, Owner
// decisions). An audit judgment (the eval store's would_apply label, which
// `vani audit answer` writes once per posting) wins where there is one: yes
// above maybe above no; skip labels nothing and keeps impressions from turning
// the posting into a passed negative. Else a mark: saved or applied is a yes,
// hidden a no. Else a posting a digest or Jobs impression shows was shown and
// left unmarked is a no; an unmarked posting only an audit card showed, or
// nothing showed, is no label at all, and neither is a posting whose judgment
// came from a closed stratum (kept out of the fit unconditionally, from both
// marks and impressions).
//
// For overlay strata kept out of the fit (eval.SelectedOnReading and
// eval.EngineeringStratum), impressions are blocked and a mark is admitted only
// when its MarkedAt is non-zero and strictly precedes the posting's earliest
// audit exposure time (the earlier of eval.Entry.LabeledAt and the earliest
// feedback.SurfaceAudit impression At); missing timestamps fail closed. StageAt
// is never consulted because post-apply stage changes occur after the initial
// mark. Note: admitting pre-audit marks carries a residual selection-bias risk
// for eval.CellTeacherRejects, since top-decile postings are shown in the
// digest/Jobs and are therefore more likely to carry pre-audit marks than
// average pool postings.
//
// Scores come from the newest impression with recorded scores; a posting no
// surface showed has none, and the caller scores it now.
//
// A judgment keeps its stratum and inclusion probability (Source, PSelect),
// which Fit turns into a Horvitz-Thompson weight; a sampled judgment whose
// probability is not in (0, 1] is an error, not a label.
func Targets(labels map[posting.Key]eval.Entry, shown []feedback.Impression, m map[posting.Key]marks.Entry) (map[posting.Key]Target, TargetCounts, error) {
	var c TargetCounts
	newest := map[posting.Key]int{} // index of each key's newest impression
	// scored is each key's newest impression that recorded Score's parts. An
	// audit card and a Mac app Jobs row are logged without them, and an empty
	// record is not the scores the owner saw: taking it made every audited
	// posting unbuildable (ItemFromScores: no recorded gate or fresh).
	scored := map[posting.Key]int{}
	// passable holds the keys a surface other than the audit showed. An audit
	// card asks one question; leaving it unanswered, or answering skip, is not
	// passing the posting over, so an audit impression alone never makes a
	// negative.
	passable := map[posting.Key]bool{}
	// auditExposed holds each key's earliest non-zero audit exposure time,
	// combining feedback.SurfaceAudit impressions and eval.Entry.LabeledAt.
	auditExposed := map[posting.Key]time.Time{}
	recordExposure := func(k posting.Key, at time.Time) {
		if at.IsZero() {
			return
		}
		if prev, ok := auditExposed[k]; !ok || at.Before(prev) {
			auditExposed[k] = at
		}
	}
	// closedExcluded holds closed-stratum keys (dead or duplicate), excluded
	// unconditionally from both marks and impressions.
	closedExcluded := map[posting.Key]bool{}
	// overlayExcluded holds disagreement, yes-neighbour and engineering overlay
	// keys: blocked from impressions, and admitted via marks only when MarkedAt
	// strictly precedes the earliest audit exposure time.
	overlayExcluded := map[posting.Key]bool{}
	for i, im := range shown {
		if j, ok := newest[im.Key]; !ok || !im.At.Before(shown[j].At) {
			newest[im.Key] = i
		}
		if recordedScores(im.Scores) {
			if j, ok := scored[im.Key]; !ok || !im.At.Before(shown[j].At) {
				scored[im.Key] = i
			}
		}
		if im.Surface == feedback.SurfaceAudit {
			recordExposure(im.Key, im.At)
			src := im.Source
			if src == "" {
				// Older Mac audit impressions logged the stratum only in Section.
				src = im.Section
			}
			switch {
			case strings.HasPrefix(src, eval.ClosedPrefix):
				closedExcluded[im.Key] = true
			case eval.SelectedOnReading(src), eval.EngineeringStratum(src):
				overlayExcluded[im.Key] = true
			}
		} else {
			passable[im.Key] = true
		}
	}
	// skipped holds keys answered with eval.Skip on non-overlay, non-closed
	// strata so digest or Jobs impressions never turn them into passed negatives.
	skipped := map[posting.Key]bool{}
	scores := func(k posting.Key) *feedback.Scores {
		if i, ok := scored[k]; ok {
			s := shown[i].Scores
			return &s
		}
		return nil
	}
	out := map[posting.Key]Target{}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		v, ok := labels[k].Labels[eval.WouldApply]
		if !ok {
			continue // a triage-slot label only
		}
		e := labels[k]
		recordExposure(k, e.LabeledAt)
		if eval.SelectedOnReading(e.Source) {
			// Drawn because of a model's reading: a weight here would make the
			// fit chase that model, so it is kept out, and no pass or post-audit
			// mark brings it back.
			overlayExcluded[k] = true
			if v != eval.Skip {
				c.Selected++
			} else {
				c.Skipped++
			}
			continue
		}
		if err := checkInclusion(string(k), e.Source, e.PSelect); err != nil {
			return nil, TargetCounts{}, err
		}
		if strings.HasPrefix(e.Source, eval.ClosedPrefix) {
			closedExcluded[k] = true
			if v == eval.Skip {
				c.Skipped++ // a skip labels nothing, whatever stratum drew it
			} else {
				c.Closed++
			}
			continue
		}
		if eval.EngineeringStratum(e.Source) {
			overlayExcluded[k] = true
			if v == eval.Skip {
				c.Skipped++ // a skip labels nothing, whatever stratum drew it
			} else {
				c.Engineering++
			}
			continue
		}
		t := Target{Judged: true, Signal: SignalJudged, Scores: scores(k), Source: e.Source, PSelect: e.PSelect, DrawPool: e.DrawPool}
		switch v {
		case "yes":
			t.Grade = GradeYes
			c.Yes++
		case "maybe":
			t.Grade = GradeMaybe
			c.Maybe++
		case "no":
			t.Grade = GradeNo
			c.No++
		default: // eval.Skip
			skipped[k] = true
			c.Skipped++
			continue
		}
		out[k] = t
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if _, judged := out[k]; judged || closedExcluded[k] {
			continue
		}
		en := m[k]
		if overlayExcluded[k] {
			// Fail closed on missing timestamps: only a mark with a non-zero
			// MarkedAt strictly before the earliest audit exposure enters the fit.
			// StageAt is intentionally ignored (post-apply stages happen later).
			exp, hasExp := auditExposed[k]
			if en.MarkedAt.IsZero() || !hasExp || !en.MarkedAt.Before(exp) {
				continue
			}
		}
		switch en.Mark {
		case marks.Saved, marks.Applied:
			out[k] = Target{Grade: GradeYes, Signal: SignalMark, Scores: scores(k)}
			c.Saved++
		case marks.Hidden:
			out[k] = Target{Grade: GradeNo, Signal: SignalMark, Scores: scores(k)}
			c.Hidden++
		}
	}
	for _, k := range slices.Sorted(maps.Keys(newest)) {
		if _, labelled := out[k]; labelled || m[k].Mark != marks.None || closedExcluded[k] || overlayExcluded[k] || skipped[k] || !passable[k] {
			continue
		}
		out[k] = Target{Grade: GradeNo, Signal: SignalPassed, Scores: scores(k)}
		c.Passed++
	}
	return out, c, nil
}

// recordedScores reports whether an impression recorded Score's parts at all.
// Only a record with no factors was logged by a surface that keeps no scores
// (an audit card, a Jobs row). A partial record (factors without gate or
// fresh) is still taken, so ItemFromScores refuses it loudly rather than the
// fit quietly rescoring a posting whose record is broken.
func recordedScores(s feedback.Scores) bool { return len(s.Factors) > 0 }

// PlattSampleSet holds non-inherited triage slot readings partitioned both by
// backend (for pooled fallback fitting) and by (backend, slot) for all
// jdtriage.AllSlots, along with counts of labelled postings that were missing
// from the ledger, skipped because their triage reading was inherited, or
// normalized from the legacy OpenRouter primary backend name.
type PlattSampleSet struct {
	ByBackend     map[string][]PlattSample
	BySlot        map[string]map[string][]PlattSample
	Missing       int
	Inherited     int
	LegacyPrimary int
}

// PlattSamples sets each labelled triage slot (internal/eval, read only)
// against the reading the ledger holds for it: one sample per answered slot
// reading, grouped by the canonical primary backend (via names.Primary,
// matching eval.BuildReport) and partitioned by (backend, slot) for
// jdtriage.AllSlots. Ledger records whose triage reading was inherited from a
// near-duplicate (eval.Inherited) are excluded and counted in Inherited. A
// label of eval.Skip, an unanswered reading, or a posting not in recs gives
// none. Missing counts the labelled postings recs does not hold; LegacyPrimary
// counts answered readings mapped from eval.LegacyOpenRouterName.
func PlattSamples(recs []ledger.Record, labels map[posting.Key]eval.Entry, names eval.Names) PlattSampleSet {
	byKey := make(map[posting.Key]*ledger.Record, len(recs))
	for i := range recs {
		byKey[recs[i].Key] = &recs[i]
	}
	out := PlattSampleSet{
		ByBackend: map[string][]PlattSample{},
		BySlot:    map[string]map[string][]PlattSample{},
	}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		e := labels[k]
		r, ok := byKey[k]
		if !ok {
			out.Missing++
			continue
		}
		if eval.Inherited(*r) {
			out.Inherited++
			continue
		}
		for _, sl := range jdtriage.AllSlots() {
			want := e.Labels[sl.Name]
			if want == "" || want == eval.Skip {
				continue
			}
			pre := ledger.AnnTriagePrefix + sl.Name
			a := r.Annotations
			got, backend := strings.TrimSpace(a[pre]), strings.TrimSpace(a[pre+ledger.AnnTriageSuffixBackend])
			if got == "" || backend == "" || strings.TrimSpace(a[pre+ledger.AnnTriageSuffixReading]) != "answered" {
				continue
			}
			var mapped bool
			backend, mapped = names.Primary(backend)
			if mapped {
				out.LegacyPrimary++
			}
			s := PlattSample{Key: k, Slot: sl.Name, Correct: got == want}
			if raw := strings.TrimSpace(a[pre+ledger.AnnTriageSuffixP]); raw != "" {
				p, err := strconv.ParseFloat(raw, 64)
				s.P, s.HasP = p, err == nil
			}
			out.ByBackend[backend] = append(out.ByBackend[backend], s)
			if out.BySlot[backend] == nil {
				out.BySlot[backend] = map[string][]PlattSample{}
			}
			out.BySlot[backend][sl.Name] = append(out.BySlot[backend][sl.Name], s)
		}
	}
	return out
}

// Report is what a rankfit run rested on and found, kept in the file it wrote.
// It holds counts and numbers only: no drop class, rule value or posting text.
type Report struct {
	Labels             int                                `json:"labels"`
	Targets            TargetCounts                       `json:"targets"`
	PlattInherited     int                                `json:"platt_inherited,omitempty"`
	Platt              map[string]PlattFit                `json:"platt,omitempty"`
	PlattSlots         map[string]map[string]PlattFit     `json:"platt_slots,omitempty"`
	PlattFallbackSlots map[string]map[string]PlattMetrics `json:"platt_fallback_slots,omitempty"`
	PlattRefused       map[string]int                     `json:"platt_refused,omitempty"`
	PlattSlotsRefused  map[string]map[string]int          `json:"platt_slots_refused,omitempty"`
	Weights            *FitResult                         `json:"weights,omitempty"`
}
