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
	// before it can beat the hand weights. Below it the held-out accuracies are
	// too coarse to tell a gain from chance, whatever the interval says.
	MinHeldOutPairs = 200
	// MinScoredStratumPairs is the fewest held-out pairs whose two postings are
	// both from the audit's scored deciles. Ranking orders scored postings; the
	// audit oversamples the dropped ones, so a held-out set that is mostly
	// dropped says little about the order that matters. It applies when the
	// held-out set holds any audit-sampled posting.
	MinScoredStratumPairs = 50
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

// StratumAccuracy is the held-out accuracy over the pairs of one stratum. A
// pair's stratum is its postings' own when they share one ("scored",
// "dropped"), "unstratified" when neither has one, else "mixed".
type StratumAccuracy struct {
	Stratum      string  `json:"stratum"`
	Pairs        int     `json:"pairs"`
	Items        int     `json:"items,omitempty"`
	FitAccuracy  float64 `json:"fit_accuracy"`
	HandAccuracy float64 `json:"hand_accuracy"`
	GainLo       float64 `json:"gain_lo,omitempty"`
	GainHi       float64 `json:"gain_hi,omitempty"`
}

func stratumBootstrapStream(name string) uint64 {
	switch name {
	case StratumScored:
		return 0x73636f726564 // "scored"
	case StratumDropped:
		return 0x64726f70706564 // "dropped"
	case pairMixed:
		return 0x6d69786564 // "mixed"
	case pairUnstratified:
		return 0x756e7374726174 // "unstrat"
	default:
		h := fnv.New64a()
		h.Write([]byte("stratum:"))
		h.Write([]byte(name))
		return h.Sum64()
	}
}

const (
	pairUnstratified = "unstratified"
	pairMixed        = "mixed"
)

func pairStratum(a, b *Item) string {
	sa, sb := a.stratum(), b.stratum()
	switch {
	case sa == "" && sb == "":
		return pairUnstratified
	case sa == sb:
		return sa
	}
	return pairMixed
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
	fit, hand                  float64
	gainLo, gainHi             float64
	scoredGainLo, scoredGainHi float64
	strata                     []StratumAccuracy
	scoredPairs                int
	scoredItems                int
	stratified                 bool // any held-out posting is audit-sampled
	pairs, items               int
	bootstrapSamples           int
}

// evaluateHeldOut scores test (pairs of positions in items) under the fitted
// and the hand shares. Accuracy is weighted by the product of each pair's
// normalized post-stratified item weights (or 1 when weights is nil), so the
// oversampled dropped stratum counts for its current pool share rather than
// draw-week 1/PSelect. Pairs whose weight is 0 (from a zero-pool stratum) are
// excluded. The gain interval is a percentile bootstrap over the held-out
// ITEMS: each resample draws as many items as there are, with replacement, and
// a pair counts m_a*m_b times. Pairs share postings, so resampling pairs would
// make the interval far too narrow; a sign test over pairs would share that
// fault. The draws come from a generator seeded with seed, so the interval is a
// function of its inputs.
func evaluateHeldOut(items []Item, testItems []int, test []pair, weights []float64, b blend, fitted, hand [NumParts]float64, seed uint64) (heldOutEval, error) {
	var ev heldOutEval
	ev.items = len(testItems)
	if len(test) == 0 {
		return ev, nil
	}
	uf, uh := make([]float64, len(items)), make([]float64, len(items))
	for i := range items {
		uf[i] = utility(&items[i], b, &fitted, 1, 1)
		uh[i] = utility(&items[i], b, &hand, 1, 1)
	}
	pos := make(map[int]int, len(testItems))
	scoredPos := make(map[int]int)
	droppedPos := make(map[int]int)
	unstratPos := make(map[int]int)
	for p, i := range testItems {
		pos[i] = p
		if Sampled(items[i].Source) {
			ev.stratified = true
		}
		switch items[i].stratum() {
		case StratumScored:
			scoredPos[i] = ev.scoredItems
			ev.scoredItems++
		case StratumDropped:
			droppedPos[i] = len(droppedPos)
		case "":
			unstratPos[i] = len(unstratPos)
		}
	}
	names := map[string]int{}
	var strata []StratumAccuracy
	var sw, sf, sh []float64 // per stratum: weight, fit credit, hand credit
	hp := make([]heldPair, 0, len(test))
	stratumPairs := map[string][]pair{}
	stratumHP := map[string][]heldPair{}
	var totW, totF, totH float64
	for _, p := range test {
		wi, li := &items[p.win], &items[p.lose]
		wWin, wLose := 1.0, 1.0
		if weights != nil {
			wWin, wLose = weights[p.win], weights[p.lose]
		}
		if !finiteAll(wWin, wLose) || wWin < 0 || wLose < 0 {
			return heldOutEval{}, errNonFinite
		}
		w := wWin * wLose
		if !finiteAll(w) {
			return heldOutEval{}, errNonFinite
		}
		if w == 0 {
			continue
		}
		h := heldPair{a: pos[p.win], b: pos[p.lose], w: w,
			fit: credit(uf[p.win] - uf[p.lose]), hand: credit(uh[p.win] - uh[p.lose])}
		name := pairStratum(wi, li)
		idx, ok := names[name]
		if !ok {
			idx = len(strata)
			names[name] = idx
			strata = append(strata, StratumAccuracy{Stratum: name})
			sw, sf, sh = append(sw, 0), append(sf, 0), append(sh, 0)
		}
		hp = append(hp, h)
		ev.pairs++
		strata[idx].Pairs++
		sw[idx] += h.w
		sf[idx] += h.w * h.fit
		sh[idx] += h.w * h.hand
		totW += h.w
		totF += h.w * h.fit
		totH += h.w * h.hand
		stratumPairs[name] = append(stratumPairs[name], p)
		stratumHP[name] = append(stratumHP[name], h)
		if name == StratumScored {
			ev.scoredPairs++
		}
	}
	if !(totW > 0) || !finiteAll(totW, totF, totH) {
		return heldOutEval{}, errNonFinite
	}
	ev.fit, ev.hand = totF/totW, totH/totW
	for i := range strata {
		strata[i].FitAccuracy, strata[i].HandAccuracy = sf[i]/sw[i], sh[i]/sw[i]
		if !finiteAll(strata[i].FitAccuracy, strata[i].HandAccuracy) {
			return heldOutEval{}, errNonFinite
		}
	}
	if !finiteAll(ev.fit, ev.hand) {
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

	var err error
	ev.gainLo, ev.gainHi, err = bootstrapGain(len(testItems), hp, seed, 0x626f6f747374) // "bootst"
	if err != nil {
		return heldOutEval{}, err
	}
	for i := range strata {
		name := strata[i].Stratum
		rawPairs := stratumPairs[name]
		rawHP := stratumHP[name]
		var itemPos map[int]int
		switch name {
		case StratumScored:
			itemPos = scoredPos
		case StratumDropped:
			itemPos = droppedPos
		case pairUnstratified:
			itemPos = unstratPos
		default:
			present := make(map[int]bool, len(testItems))
			for _, p := range rawPairs {
				present[p.win] = true
				present[p.lose] = true
			}
			itemPos = make(map[int]int, len(present))
			for _, itemIdx := range testItems {
				if present[itemIdx] {
					itemPos[itemIdx] = len(itemPos)
				}
			}
		}
		nItems := len(itemPos)
		strata[i].Items = nItems
		remapped := make([]heldPair, len(rawPairs))
		for j, p := range rawPairs {
			remapped[j] = heldPair{
				a:    itemPos[p.win],
				b:    itemPos[p.lose],
				w:    rawHP[j].w,
				fit:  rawHP[j].fit,
				hand: rawHP[j].hand,
			}
		}
		lo, hi, err := bootstrapGain(nItems, remapped, seed, stratumBootstrapStream(name))
		if err != nil {
			return heldOutEval{}, err
		}
		strata[i].GainLo, strata[i].GainHi = lo, hi
		if name == StratumScored && ev.stratified && ev.scoredPairs > 0 {
			ev.scoredGainLo, ev.scoredGainHi = lo, hi
		}
	}
	ev.strata = strata
	ev.bootstrapSamples = BootstrapResamples
	return ev, nil
}

// bootstrapGain computes a 95% item-level percentile bootstrap interval of the
// weighted accuracy gain over hp, resampling n items with replacement for
// BootstrapResamples draws from a PCG stream seeded with (seed, stream).
func bootstrapGain(n int, hp []heldPair, seed, stream uint64) (lo, hi float64, err error) {
	rng := rand.New(rand.NewPCG(seed, stream))
	m := make([]float64, n)
	gains := make([]float64, BootstrapResamples)
	for r := range gains {
		clear(m)
		for range n {
			m[rng.IntN(n)]++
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

var errNonFinite = errors.New("rankfit: a held-out weight or accuracy is not finite; refusing to report it")

func finiteAll(vs ...float64) bool {
	for _, v := range vs {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

// Stratum returns the held-out accuracy for the named stratum, if present.
func (r FitResult) Stratum(name string) (StratumAccuracy, bool) {
	for _, s := range r.Strata {
		if s.Stratum == name {
			return s, true
		}
	}
	return StratumAccuracy{}, false
}

// NoGainReason says why the fit does not beat the hand weights, or "" when it
// does: too few held-out pairs, too few scored-stratum pairs, a pooled gain
// interval that does not clear 0, or (for stratified fits) a missing or
// regressing scored stratum or scored-stratum gain lower bound below 0. A
// result that was never evaluated (no resamples) never beats.
func (r FitResult) NoGainReason() string {
	switch {
	case r.Resamples == 0:
		return "the held-out gain was never evaluated"
	case r.HeldOutPairs < MinHeldOutPairs:
		return fmt.Sprintf("only %d held-out pairs, fewer than the %d a gain needs", r.HeldOutPairs, MinHeldOutPairs)
	case r.Stratified && r.ScoredPairs < MinScoredStratumPairs:
		return fmt.Sprintf("only %d held-out pairs between scored-stratum postings (from %d scored held-out items), fewer than the %d pairs needed", r.ScoredPairs, r.ScoredItems, MinScoredStratumPairs)
	case !(r.GainLo > 0):
		return fmt.Sprintf("the gain interval [%+.4f, %+.4f] does not clear 0", r.GainLo, r.GainHi)
	}
	if r.Stratified {
		sc, ok := r.Stratum(StratumScored)
		switch {
		case !ok:
			return "the held-out result is missing the scored-stratum accuracy"
		case !(sc.FitAccuracy >= sc.HandAccuracy):
			return fmt.Sprintf("the scored-stratum accuracy regressed (fitted %.4f vs hand %.4f)", sc.FitAccuracy, sc.HandAccuracy)
		case !(r.ScoredGainLo >= 0):
			return fmt.Sprintf("the scored-stratum gain interval [%+.4f, %+.4f] does not clear 0", r.ScoredGainLo, r.ScoredGainHi)
		}
	}
	return ""
}

// Beats reports whether the fitted shares order the held-out pairs better than
// the hand weights (Phase 5's exit test): enough held-out pairs, enough of them
// between scored-stratum postings, the lower end of the 95% item-bootstrap
// interval of the pooled accuracy gain above 0, and (when stratified) no
// regression on the scored stratum with its 95% item-bootstrap lower end at or
// above 0. A bare FitAccuracy > HandAccuracy is true for about half of the null
// worlds.
func (r FitResult) Beats() bool { return r.NoGainReason() == "" }
