package main

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

// rankRules is what the ranking reads from the config, for `vani jobs` and
// the digest alike, so the two cannot disagree: drop rules (a posting they
// kept matched one under its threshold) and rank penalties both demote in
// proportion to the reading's confidence, and the title signals' Rank when
// include or exclude signals are set. Rule values can reveal the owner's work
// authorization: they only ever reach jobinsight, never a log or output.
func rankRules(cfg config.Config) (rules []jobinsight.DropRule, titleRank func(string) int) {
	for _, r := range cfg.DropRules {
		rules = append(rules, jobinsight.DropRule{Slot: r.Slot, Values: r.Values})
	}
	for _, r := range cfg.RankPenalties {
		rules = append(rules, jobinsight.DropRule{Slot: r.Slot, Values: r.Values})
	}
	if s := cfg.TitleSignals; len(s.Include) > 0 || len(s.Exclude) > 0 {
		titleRank = s.Rank
	}
	return rules, titleRank
}

// rankEscalateBelowP is the threshold under which the ranking reads the escalation
// tier's reading of a slot in place of an unsure primary's
// (jobinsight.RankContext.EscalateBelowP): the config's decide.escalate.below_p
// while decide.escalate is on, 0 (never) otherwise. Every ranking caller reads it
// here, so turning escalation off in the config returns the order to the primary's.
func rankEscalateBelowP(cfg config.Config) float64 {
	if !cfg.Decide.EscalateEnabled() {
		return 0
	}
	return cfg.Decide.EscalateBelowP()
}

// rankWeightsHand is what rankWeights reports when Score uses the hand weights.
const rankWeightsHand = "hand"

// rankWeights reads the config's rank_weights_file for every ranking caller,
// so `vani jobs`, the digest and kbmatch's candidate order rank by the same
// weights. w is nil for the hand weights. used says which weights are in use
// ("hand", or "fitted <date>"), so it is never silent; warn is non-empty when
// a file was configured but could not be used, and the hand weights stand in.
func rankWeights(cfg config.Config) (w *jobinsight.Weights, used, warn string) {
	w, used, warn, _ = rankWeightsChecked(cfg)
	return w, used, warn
}

// rankWeightsChecked is rankWeights that also says whether fitted shares are in
// use after being checked against the hand weights on the file's own held-out
// result (sharesChecked), as opposed to used on the file's word alone.
func rankWeightsChecked(cfg config.Config) (w *jobinsight.Weights, used, warn string, sharesChecked bool) {
	s := readRankWeights(cfg)
	return s.w, s.used, s.warn, s.sharesChecked
}

// rankPart says whether one part of the rank weights file is in use. Reason
// says why it is not, or notes what was read past while it is.
type rankPart struct {
	Part   string `json:"part"`
	InUse  bool   `json:"in_use"`
	Reason string `json:"reason,omitempty"`
}

// rankWeightsRead is what readRankWeights found: the weights (nil for the hand
// weights), what rankWeights reports of them, and which parts of the file are
// in use.
type rankWeightsRead struct {
	w             *jobinsight.Weights
	used, warn    string
	sharesChecked bool
	parts         []rankPart
}

// fitModes holds the active fit-mode flags shared between live ranking
// (readRankWeights) and offline fitting (rankfitFitBase).
type fitModes struct {
	SpareSeniorityMismatch []string
	NeutralizeSparedFit    bool
	UseDomainFit           bool
}

// fitModesOf resolves the active fit-mode flags from a loaded weights file
// (nil when none exists) and config.Config so live ranking and offline fitting
// apply SpareSeniorityMismatch, NeutralizeSparedFit, and UseDomainFit identically.
func fitModesOf(f *rankfit.File, cfg config.Config) fitModes {
	var m fitModes
	if f != nil {
		if len(f.SpareSeniorityMismatch) > 0 {
			m.SpareSeniorityMismatch = slices.Clone(f.SpareSeniorityMismatch)
		}
		m.NeutralizeSparedFit = f.NeutralizeSparedFit
		m.UseDomainFit = f.UseDomainFit
	}
	if cfg.Decide.UseDomainFit {
		m.UseDomainFit = true
	}
	return m
}

// apply overlays m's fit-mode flags onto w.
func (m fitModes) apply(w jobinsight.Weights) jobinsight.Weights {
	w.SpareSeniorityMismatch = slices.Clone(m.SpareSeniorityMismatch)
	w.NeutralizeSparedFit = m.NeutralizeSparedFit
	w.UseDomainFit = m.UseDomainFit
	return w
}

// any reports whether any non-default fit mode is active.
func (m fitModes) any() bool {
	return len(m.SpareSeniorityMismatch) > 0 || m.NeutralizeSparedFit || m.UseDomainFit
}

// activeFitModes loads the active fit-mode flags from cfg's rank_weights_file
// (when configured and readable) and cfg.Decide.UseDomainFit.
func activeFitModes(cfg config.Config) fitModes {
	if cfg.RankWeightsFile != "" {
		if f, err := rankfit.Load(cfg.RankWeightsFile); err == nil {
			return fitModesOf(&f, cfg)
		}
	}
	return fitModesOf(nil, cfg)
}

// readRankWeights is the one reading of the config's rank_weights_file that
// rankWeights, rankWeightsChecked and status all answer from.
func readRankWeights(cfg config.Config) rankWeightsRead {
	if cfg.RankWeightsFile == "" {
		modes := fitModesOf(nil, cfg)
		if modes.any() {
			w := modes.apply(jobinsight.DefaultWeights())
			return rankWeightsRead{w: &w, used: rankWeightsHand + " (domain_fit)", parts: []rankPart{{Part: "use_domain_fit", InUse: true}}}
		}
		return rankWeightsRead{used: rankWeightsHand}
	}
	f, err := rankfit.Load(cfg.RankWeightsFile)
	if err != nil {
		part := "file"
		var pe *rankfit.PartError
		if errors.As(err, &pe) {
			part = pe.Part
		}
		return rankWeightsRead{used: rankWeightsHand,
			warn:  "rank_weights_file could not be used, so the hand weights rank: " + oneLine(err.Error(), 300),
			parts: []rankPart{{Part: part, Reason: oneLine(err.Error(), 300)}}}
	}
	modes := fitModesOf(&f, cfg)
	// The date is the file's last fit of any part (a platt-only or weights-only
	// fit refreshes it; --spare-seniority does not), not the age of the shares.
	r := rankWeightsRead{used: "fitted " + f.FittedAt.UTC().Format("2006-01-02")}
	if f.Shares != nil {
		if reason := sharesGate(f); reason != "" {
			// The shares' held-out result does not pass the write gate (or there
			// is none): they do not rank. The calibration is a separate fit and
			// stays.
			r.warn = reason
			r.parts = append(r.parts, rankPart{Part: "shares", Reason: reason})
			f.Shares = nil
			switch {
			case f.HasCalibration():
				r.used += " (calibration only; shares refused)"
			case modes.any():
				r.used += " (shares refused)"
			default:
				r.used = rankWeightsHand
				return r
			}
		} else {
			r.sharesChecked = true
			r.parts = append(r.parts, rankPart{Part: "shares", InUse: true})
		}
	}
	if f.HasCalibration() {
		r.parts = append(r.parts, rankPart{Part: "calibration", InUse: true})
	}
	if len(modes.SpareSeniorityMismatch) > 0 {
		r.parts = append(r.parts, rankPart{Part: "spare_seniority_mismatch", InUse: true})
	}
	if modes.UseDomainFit {
		r.parts = append(r.parts, rankPart{Part: "use_domain_fit", InUse: true})
	}
	if modes.NeutralizeSparedFit {
		r.parts = append(r.parts, rankPart{Part: "neutralize_spared_fit", InUse: true})
	}
	if f.Report != nil {
		// The report is provenance; the gate above reads it, ranking does not.
		p := rankPart{Part: "report", InUse: true}
		if f.ReportIgnored != "" {
			p.Reason = "read past what this binary does not know of it: " + oneLine(f.ReportIgnored, 200)
		}
		r.parts = append(r.parts, p)
	}
	fitted := modes.apply(f.Apply(jobinsight.DefaultWeights()))
	r.w = &fitted
	return r
}

// rankWeightsFacet is status's answer to "which weights rank, and can I trust
// them": Used as `vani jobs` reports it ("hand", "fitted <date>", or "fitted
// <date> (calibration only; shares refused)"), Warning the refusal or the
// failure (a file that could not be used, or shares whose held-out result does
// not pass the gate or is missing), SharesChecked whether fitted shares in use
// passed that gate, and Parts which parts of the file are in use and why not.
type rankWeightsFacet struct {
	facet
	Used          string     `json:"used"`
	Warning       string     `json:"warning,omitempty"`
	SharesChecked bool       `json:"shares_checked"`
	Parts         []rankPart `json:"parts,omitempty"`
}

// rankWeightsFacetOf reads the config's rank_weights_file as the ranking does;
// nil when none is configured. It is not ok while there is a warning.
func rankWeightsFacetOf(cfg config.Config) *rankWeightsFacet {
	if cfg.RankWeightsFile == "" {
		return nil
	}
	r := readRankWeights(cfg)
	f := &rankWeightsFacet{facet: facet{OK: r.warn == ""}, Used: r.used, Warning: r.warn, SharesChecked: r.sharesChecked, Parts: r.parts}
	if r.warn != "" {
		f.Reason = r.warn
	}
	return f
}

// rankWeightsLines are the status lines for f: the weights in use, and why not
// the fitted ones when they were not.
func rankWeightsLines(f *rankWeightsFacet) []string {
	if f == nil {
		return nil
	}
	out := []string{"rank weights: " + f.Used}
	if f.Warning != "" {
		out = append(out, "  "+f.Warning)
	}
	for _, p := range f.Parts {
		if p.Part == "report" && p.Reason != "" {
			out = append(out, "  report: "+p.Reason)
		}
	}
	return out
}

// sharesGate is the read side of the write gate: it says why a file's fitted
// shares must not rank, or "" when they may. They may only when the held-out
// result the file stores for them passes rankfit.FitResult.Beats, the rule a fit
// had to pass to be written, so a file that could not have been written by the
// gate is not trusted on read. A file that stores no result (a calibration-only
// fit drops it, since the calibration it was measured under changed) has shares
// that were never checked, and they stay unused with the same message.
func sharesGate(f rankfit.File) string {
	const lead = "rank_weights_file: shares present but their held-out result does not pass the gate, so the hand shares rank: "
	if f.Report == nil || f.Report.Weights == nil {
		return lead + "the file records no held-out result for them (a weight fit records one; a calibration-only fit drops it)"
	}
	if f.ReportIgnoredIn("weights") {
		return lead + "the held-out result carries fields this vani does not know (" + oneLine(strings.Join(f.ReportIgnoredPaths, ", "), 120) + "); refit or upgrade"
	}
	r := f.Report.Weights
	if reason := r.NoGainReason(); reason != "" {
		return lead + reason
	}
	// No fit that passed the gate writes accuracies outside [0,1], a fitted
	// accuracy of 0 (absent in a damaged file) or one below the hand accuracy it
	// was measured against, so such a result is a damaged or hand-edited file;
	// NoGainReason reads none of these.
	if !unitInterval(r.FitAccuracy) || !unitInterval(r.HandAccuracy) || !(r.FitAccuracy > 0) || r.FitAccuracy < r.HandAccuracy {
		return lead + fmt.Sprintf("the held-out result's accuracies (fit %v, hand %v) are not a result any fit writes; the file is damaged or edited", r.FitAccuracy, r.HandAccuracy)
	}
	if r.Stratified {
		sc, ok := r.Stratum(rankfit.StratumScored)
		if !ok || !unitInterval(sc.FitAccuracy) || !unitInterval(sc.HandAccuracy) || !(sc.FitAccuracy > 0) || sc.FitAccuracy < sc.HandAccuracy {
			return lead + fmt.Sprintf("the scored-stratum accuracies (fit %v, hand %v) are not a result any fit writes; the file is damaged or edited", sc.FitAccuracy, sc.HandAccuracy)
		}
	}
	return ""
}

// unitInterval reports whether v is finite and within [0,1].
func unitInterval(v float64) bool { return !math.IsNaN(v) && v >= 0 && v <= 1 }
