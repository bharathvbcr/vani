package rankfit

import (
	"cmp"
	"math"
	"slices"
)

// WeightSummary records the item weight normalization, clipping, and effective
// sample size applied by Fit. It holds counts and numbers only.
type WeightSummary struct {
	// EffectiveSampleSize is Kish's effective sample size,
	// (sum(w))^2 / sum(w^2), across the fit's items after normalization and
	// clipping.
	EffectiveSampleSize float64 `json:"effective_sample_size"`
	// MaxItemWeight is the configured cap: normalized sampled weights stay in
	// [1/MaxItemWeight, MaxItemWeight].
	MaxItemWeight float64 `json:"max_item_weight"`
	// MarkWeight is the configured weight for marks and impressions.
	MarkWeight float64 `json:"mark_weight"`
	// MinWeight and MaxWeight are the smallest and largest final item weights.
	MinWeight float64 `json:"min_weight"`
	MaxWeight float64 `json:"max_weight"`
	// Weeks is the number of distinct ISO weeks (UTC) among sampled items with
	// a non-zero LabeledAt timestamp (0 when all fall back to global
	// normalization).
	Weeks int `json:"weeks"`
	// ClippedLow and ClippedHigh count sampled items whose normalized weights
	// were clipped to 1/MaxItemWeight or MaxItemWeight.
	ClippedLow  int `json:"clipped_low"`
	ClippedHigh int `json:"clipped_high"`
}

type isoWeek struct {
	year int
	week int
}

func itemWeek(it *Item) isoWeek {
	if it.LabeledAt.IsZero() {
		return isoWeek{}
	}
	y, w := it.LabeledAt.UTC().ISOWeek()
	return isoWeek{year: y, week: w}
}

// normalizeWeights computes deterministic, order-independent item weights for
// Fit:
//   - Sampled items (Sampled(it.Source)) are grouped by the ISO week (UTC) of
//     LabeledAt, with zero LabeledAt falling back to a single global group
//     (isoWeek{0, 0}).
//   - Within each group, raw 1/PSelect weights are normalized to mean 1.0,
//     clipped to [1/maxItemWeight, maxItemWeight], and re-normalized so every
//     group retains mean weight 1.0 while strictly respecting the cap.
//   - Unsampled judged items (manual labels) receive weight 1.0; marks and
//     impressions (!Judged) receive markWeight.
func normalizeWeights(items []Item, maxItemWeight, markWeight float64) ([]float64, WeightSummary) {
	sum := WeightSummary{
		MaxItemWeight: maxItemWeight,
		MarkWeight:    markWeight,
	}
	if len(items) == 0 {
		return nil, sum
	}
	// Sort indices by Key so every floating-point sum is independent of input
	// slice ordering.
	order := make([]int, len(items))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int {
		if c := cmp.Compare(items[a].Key, items[b].Key); c != 0 {
			return c
		}
		return cmp.Compare(a, b)
	})

	weights := make([]float64, len(items))
	groups := make(map[isoWeek][]int)
	var weekKeys []isoWeek
	for _, i := range order {
		it := &items[i]
		if !Sampled(it.Source) {
			if it.Judged {
				weights[i] = 1
			} else {
				weights[i] = markWeight
			}
			continue
		}
		wk := itemWeek(it)
		if _, ok := groups[wk]; !ok {
			weekKeys = append(weekKeys, wk)
		}
		groups[wk] = append(groups[wk], i)
	}
	slices.SortFunc(weekKeys, func(a, b isoWeek) int {
		if c := cmp.Compare(a.year, b.year); c != 0 {
			return c
		}
		return cmp.Compare(a.week, b.week)
	})

	lo, hi := 1.0/maxItemWeight, maxItemWeight
	for _, wk := range weekKeys {
		if wk.year != 0 || wk.week != 0 {
			sum.Weeks++
		}
		idxs := groups[wk]
		cLo, cHi := normalizeGroup(items, idxs, weights, lo, hi)
		sum.ClippedLow += cLo
		sum.ClippedHigh += cHi
	}

	var sumW, sumW2 float64
	minW, maxW := math.Inf(1), math.Inf(-1)
	for _, i := range order {
		w := weights[i]
		sumW += w
		sumW2 += w * w
		if w < minW {
			minW = w
		}
		if w > maxW {
			maxW = w
		}
	}
	if sumW2 > 0 {
		sum.EffectiveSampleSize = (sumW * sumW) / sumW2
	}
	sum.MinWeight = minW
	sum.MaxWeight = maxW
	return weights, sum
}

// normalizeGroup normalizes raw 1/PSelect weights for idxs (already in
// Key-sorted order) to mean 1.0, clips to [lo, hi], and re-normalizes so the
// final group mean is 1.0 with every weight in [lo, hi].
func normalizeGroup(items []Item, idxs []int, out []float64, lo, hi float64) (clippedLow, clippedHigh int) {
	n := len(idxs)
	if n == 0 {
		return 0, 0
	}
	raw := make([]float64, n)
	var sumRaw float64
	for k, i := range idxs {
		r := 1.0 / items[i].PSelect
		raw[k] = r
		sumRaw += r
	}
	meanRaw := sumRaw / float64(n)

	norm := make([]float64, n)
	minW, maxW := math.Inf(1), math.Inf(-1)
	needsClip := false
	for k, r := range raw {
		w := r / meanRaw
		norm[k] = w
		if w < minW {
			minW = w
		}
		if w > maxW {
			maxW = w
		}
		if w < lo || w > hi {
			needsClip = true
		}
	}
	if !needsClip {
		for k, i := range idxs {
			out[i] = norm[k]
		}
		return 0, 0
	}
	if lo >= hi {
		// MaxItemWeight == 1: every sampled weight collapses to 1.0.
		for k, i := range idxs {
			out[i] = 1.0
			if norm[k] < 1.0 {
				clippedLow++
			} else if norm[k] > 1.0 {
				clippedHigh++
			}
		}
		return clippedLow, clippedHigh
	}

	// Solve for scale s > 0 such that mean(clip(s*norm[k], lo, hi)) == 1.0.
	// f(s) is continuous and monotonically non-decreasing, with f(lo/maxW) = lo <= 1
	// and f(hi/minW) = hi >= 1.
	sLo := lo / maxW
	sHi := hi / minW
	target := float64(n)
	for range 100 {
		var mid float64
		if sHi > 4*sLo {
			mid = math.Sqrt(sLo * sHi)
		} else {
			mid = 0.5 * (sLo + sHi)
		}
		var s float64
		for _, w := range norm {
			v := mid * w
			if v < lo {
				v = lo
			} else if v > hi {
				v = hi
			}
			s += v
		}
		if s < target {
			sLo = mid
		} else {
			sHi = mid
		}
	}
	scale := 0.5 * (sLo + sHi)
	for k, i := range idxs {
		v := scale * norm[k]
		switch {
		case v < lo:
			out[i] = lo
			clippedLow++
		case v > hi:
			out[i] = hi
			clippedHigh++
		default:
			out[i] = v
		}
	}
	return clippedLow, clippedHigh
}
