package rankfit

import (
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"slices"
)

const (
	// MinHeldOutPairs is the fewest held-out judged pairs a fit may rest on
	// before it can beat the hand weights on an unstratified held-out set.
	// Below it the held-out accuracies are too coarse to tell a gain from
	// chance, whatever the interval says.
	MinHeldOutPairs = 200
	// MinScoredStratumPairs is the fewest held-out pairs whose two postings are
	// both from the audit's scored deciles. Ranking orders scored postings; the
	// audit oversamples the dropped ones, so a held-out set that is mostly
	// dropped says little about the order that matters. It applies when the
	// held-out set holds any audit-sampled posting.
	MinScoredStratumPairs = 50
	// MinDiagnosticStratumPairs is the fewest held-out pairs in a diagnostic
	// stratum ("mixed" or "dropped") before its non-regression bound is
	// enforced on a stratified fit.
	MinDiagnosticStratumPairs = 50
	// MaxDiagnosticStratumDrop is the largest drop below hand accuracy
	// (HandAccuracy - FitAccuracy) allowed on a diagnostic stratum ("mixed" or
	// "dropped") with at least MinDiagnosticStratumPairs pairs.
	MaxDiagnosticStratumDrop = 0.05
	// BootstrapResamples is how many item resamples the gain interval is taken
	// over. The percentile ends are then 25 draws in from the extremes.
	BootstrapResamples = 1000
	// gainAlpha is the tail each end of the gain interval leaves out: the
	// interval is 95% two-sided, and Beats needs its lower end above 0.
	gainAlpha = 0.025
	// MaxHeldOutPairs bounds the held-out pairs one fit scores and resamples
	// (the resampling costs BootstrapResamples times this many steps). A larger
	// held-out set is refused, not sampled: a sampled pair set would break the
	// item-level resampling the interval rests on.
	MaxHeldOutPairs = 2_000_000
)

// StratumAccuracy is the held-out accuracy and 95% item-level bootstrap gain
// interval over the pairs of one stratum. A pair's stratum is its postings' own
// when they share one ("scored", "dropped"), "unstratified" when neither has
// one, else "mixed".
type StratumAccuracy struct {
	Stratum      string  `json:"stratum"`
	Pairs        int     `json:"pairs"`
	FitAccuracy  float64 `json:"fit_accuracy"`
	HandAccuracy float64 `json:"hand_accuracy"`
	GainLo       float64 `json:"gain_lo"`
	GainHi       float64 `json:"gain_hi"`
}

const (
	// StratumUnstratified names pairs where neither posting carries an audit stratum.
	StratumUnstratified = "unstratified"
	// StratumMixed names pairs whose two postings come from different strata.
	StratumMixed = "mixed"
)

func pairStratum(a, b *Item) string {
	sa, sb := a.stratum(), b.stratum()
	switch {
	case sa == "" && sb == "":
		return StratumUnstratified
	case sa == sb:
		return sa
	}
	return StratumMixed
}

// heldPair is one held-out pair with what each share set earns on it: 1 when
// it orders the winner first, half on a tie. w is the pair's Horvitz-Thompson
// weight, the product of its postings'.
type heldPair struct {
	a, b      int // positions in the held-out item list
	w         float64
	fit, hand float64
}

func credit(d float64) float64 {
	switch {
	case d > 0:
		return 1
	case d == 0:
		return 0.5
	}
	return 0
}

// heldOutEval is the held-out accuracy of the fitted and the hand shares, the
// same by stratum, and the gain interval between them.
type heldOutEval struct {
	fit, hand        float64
	gainLo, gainHi   float64
	strata           []StratumAccuracy
	scoredPairs      int
	scoredItems      int
	stratified       bool // any held-out posting is audit-sampled
	pairs, items     int
	bootstrapSamples int
}

// evaluateHeldOut scores test (pairs of positions in items) under the fitted
// and the hand shares. Accuracy is weighted by each pair's Horvitz-Thompson
// weight, so the oversampled dropped stratum counts for the postings it stands
// for. The gain interval is a percentile bootstrap over the held-out ITEMS:
// each resample draws as many items as there are, with replacement, and a pair
// counts m_a*m_b times. Pairs share postings, so resampling pairs would make
// the interval far too narrow; a sign test over pairs would share that fault.
// The draws come from a generator seeded with seed, so the interval is a
// function of its inputs.
func evaluateHeldOut(items []Item, testItems []int, test []pair, b blend, fitted, hand [NumParts]float64, seed uint64) (heldOutEval, error) {
	var ev heldOutEval
	ev.items, ev.pairs = len(testItems), len(test)
	if len(test) == 0 {
		return ev, nil
	}
	uf, uh := make([]float64, len(items)), make([]float64, len(items))
	for i := range items {
		uf[i] = utility(&items[i], b, &fitted, 1, 1)
		uh[i] = utility(&items[i], b, &hand, 1, 1)
	}
	pos := make(map[int]int, len(testItems))
	for p, i := range testItems {
		pos[i] = p
		if Sampled(items[i].Source) {
			ev.stratified = true
		}
		if items[i].stratum() == StratumScored {
			ev.scoredItems++
		}
	}
	names := map[string]int{}
	var strata []StratumAccuracy
	var sw, sf, sh []float64 // per stratum: weight, fit credit, hand credit
	stratumPairs := make(map[string][]heldPair, 4)
	hp := make([]heldPair, len(test))
	var totW, totF, totH float64
	for k, p := range test {
		wi, li := &items[p.win], &items[p.lose]
		h := heldPair{a: pos[p.win], b: pos[p.lose], w: wi.weight() * li.weight(),
			fit: credit(uf[p.win] - uf[p.lose]), hand: credit(uh[p.win] - uh[p.lose])}
		name := pairStratum(wi, li)
		idx, ok := names[name]
		if !ok {
			idx = len(strata)
			names[name] = idx
			strata = append(strata, StratumAccuracy{Stratum: name})
			sw, sf, sh = append(sw, 0), append(sf, 0), append(sh, 0)
		}
		hp[k] = h
		stratumPairs[name] = append(stratumPairs[name], h)
		strata[idx].Pairs++
		sw[idx] += h.w
		sf[idx] += h.w * h.fit
		sh[idx] += h.w * h.hand
		totW += h.w
		totF += h.w * h.fit
		totH += h.w * h.hand
		if name == StratumScored {
			ev.scoredPairs++
		}
	}
	ev.fit, ev.hand = totF/totW, totH/totW
	for i := range strata {
		strata[i].FitAccuracy, strata[i].HandAccuracy = sf[i]/sw[i], sh[i]/sw[i]
		if !finiteAll(strata[i].FitAccuracy, strata[i].HandAccuracy) {
			return heldOutEval{}, errNonFinite
		}
	}
	if !finiteAll(ev.fit, ev.hand, totW) {
		return heldOutEval{}, errNonFinite
	}
	slices.SortFunc(strata, func(x, y StratumAccuracy) int {
		switch {
		case x.Stratum < y.Stratum:
			return -1
		case x.Stratum > y.Stratum:
			return 1
		}
		return 0
	})

	lo, hi, err := bootstrapGain(hp, len(testItems), seed, 0x626f6f747374) // "bootst"
	if err != nil {
		return heldOutEval{}, err
	}
	ev.gainLo, ev.gainHi = lo, hi

	remap := make([]int, len(testItems))
	for i := range strata {
		sp := stratumPairs[strata[i].Stratum]
		for j := range remap {
			remap[j] = -1
		}
		for _, h := range sp {
			remap[h.a] = 0
			remap[h.b] = 0
		}
		nLocal := 0
		for j, v := range remap {
			if v == 0 {
				remap[j] = nLocal
				nLocal++
			}
		}
		local := make([]heldPair, len(sp))
		for k, h := range sp {
			local[k] = heldPair{a: remap[h.a], b: remap[h.b], w: h.w, fit: h.fit, hand: h.hand}
		}
		slo, shi, err := bootstrapGain(local, nLocal, seed, stratumBootstrapStream(strata[i].Stratum))
		if err != nil {
			return heldOutEval{}, err
		}
		strata[i].GainLo, strata[i].GainHi = slo, shi
	}
	ev.strata = strata
	ev.bootstrapSamples = BootstrapResamples
	return ev, nil
}

func bootstrapGain(hp []heldPair, nItems int, seed, stream uint64) (lo, hi float64, err error) {
	rng := rand.New(rand.NewPCG(seed, stream))
	m := make([]float64, nItems)
	gains := make([]float64, BootstrapResamples)
	for r := range gains {
		clear(m)
		for range nItems {
			m[rng.IntN(nItems)]++
		}
		var num, den float64
		for _, h := range hp {
			if w := m[h.a] * m[h.b] * h.w; w != 0 {
				num += w * (h.fit - h.hand)
				den += w
			}
		}
		if den > 0 {
			gains[r] = num / den
		}
	}
	slices.Sort(gains)
	cut := int(gainAlpha * BootstrapResamples)
	lo, hi = gains[cut], gains[BootstrapResamples-1-cut]
	if !finiteAll(lo, hi) {
		return 0, 0, errNonFinite
	}
	return lo, hi, nil
}

func stratumBootstrapStream(name string) uint64 {
	h := fnv.New64a()
	h.Write([]byte("bootst:"))
	h.Write([]byte(name))
	return h.Sum64()
}

var errNonFinite = errors.New("rankfit: a held-out weight or accuracy is not finite; refusing to report it")

func finiteAll(vs ...float64) bool {
	for _, v := range vs {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

// NoGainReason says why the fit does not beat the hand weights, or "" when it
// does. A result that was never evaluated (no resamples) never beats.
//
// For unstratified fits, it requires at least MinHeldOutPairs pairs and a
// pooled 95% item-bootstrap lower bound above 0.
//
// For stratified fits (any audit-sampled held-out posting), StratumScored is
// the primary gate: it must exist in Strata, meet MinScoredStratumPairs, and
// clear 0 on its own 95% item-bootstrap lower bound (scored.GainLo > 0). In
// addition, diagnostic non-regression bounds reject any fit whose "mixed" or
// "dropped" stratum (when it has at least MinDiagnosticStratumPairs pairs)
// regresses below hand accuracy by more than MaxDiagnosticStratumDrop.
func (r FitResult) NoGainReason() string {
	if r.Resamples == 0 {
		return "the held-out gain was never evaluated"
	}
	if !r.Stratified {
		switch {
		case r.HeldOutPairs < MinHeldOutPairs:
			return fmt.Sprintf("only %d held-out pairs, fewer than the %d a gain needs", r.HeldOutPairs, MinHeldOutPairs)
		case !(r.GainLo > 0):
			return fmt.Sprintf("the gain interval [%+.4f, %+.4f] does not clear 0", r.GainLo, r.GainHi)
		}
		return ""
	}
	if r.ScoredPairs < MinScoredStratumPairs {
		return fmt.Sprintf("only %d held-out pairs between scored-stratum postings (from %d scored held-out items), fewer than the %d pairs needed", r.ScoredPairs, r.ScoredItems, MinScoredStratumPairs)
	}
	seen := make(map[string]bool, len(r.Strata))
	var scored *StratumAccuracy
	for i := range r.Strata {
		s := &r.Strata[i]
		if seen[s.Stratum] {
			return fmt.Sprintf("duplicate stratum %q in held-out result", s.Stratum)
		}
		seen[s.Stratum] = true
		if s.Stratum == StratumScored {
			scored = s
		}
	}
	if scored == nil {
		return "no scored-stratum result recorded in held-out strata"
	}
	if scored.Pairs < MinScoredStratumPairs {
		return fmt.Sprintf("only %d held-out pairs between scored-stratum postings (from %d scored held-out items), fewer than the %d pairs needed", scored.Pairs, r.ScoredItems, MinScoredStratumPairs)
	}
	if !(scored.GainLo > 0) {
		return fmt.Sprintf("the scored-stratum gain interval [%+.4f, %+.4f] does not clear 0", scored.GainLo, scored.GainHi)
	}
	for i := range r.Strata {
		s := &r.Strata[i]
		if s.Stratum != StratumMixed && s.Stratum != StratumDropped {
			continue
		}
		if s.Pairs < MinDiagnosticStratumPairs {
			continue
		}
		if !(s.HandAccuracy-s.FitAccuracy <= MaxDiagnosticStratumDrop) {
			return fmt.Sprintf("diagnostic %s-stratum accuracy regressed by %.4f (fitted %.4f vs hand %.4f over %d pairs, exceeds max drop %.4f)",
				s.Stratum, s.HandAccuracy-s.FitAccuracy, s.FitAccuracy, s.HandAccuracy, s.Pairs, MaxDiagnosticStratumDrop)
		}
	}
	return ""
}

// Beats reports whether the fitted shares order the held-out pairs better than
// the hand weights (Phase 5's exit test): for unstratified fits, enough
// held-out pairs and a positive pooled 95% item-bootstrap lower bound; for
// stratified fits, enough scored-stratum pairs, a positive scored-stratum
// bootstrap lower bound, and diagnostic mixed/dropped strata within
// MaxDiagnosticStratumDrop. A bare FitAccuracy > HandAccuracy is true for about
// half of the null worlds.
func (r FitResult) Beats() bool { return r.NoGainReason() == "" }
