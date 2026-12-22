package harness

import (
	"cmp"
	"math"
	"math/rand/v2"
	"slices"

	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	bootstrapResamples = 1000
	logLossPClamp      = 1e-6
)

func binaryLogLoss(p, y float64) float64 {
	q := min(max(p, logLossPClamp), 1-logLossPClamp)
	if y >= 0.5 {
		return -math.Log(q)
	}
	return -math.Log(1 - q)
}

// bootstrapMeanCI computes a deterministic fixed-seed 95% percentile bootstrap
// confidence interval for the sample mean of values using only the Go stdlib.
func bootstrapMeanCI(values []float64, seed uint64) (lo, hi float64, ok bool) {
	n := len(values)
	if n == 0 {
		return 0, 0, false
	}
	if n == 1 {
		return values[0], values[0], true
	}
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	means := make([]float64, bootstrapResamples)
	nf := float64(n)
	for b := range bootstrapResamples {
		sum := 0.0
		for range n {
			sum += values[rng.IntN(n)]
		}
		means[b] = sum / nf
	}
	slices.Sort(means)
	loIdx := int(0.025 * float64(bootstrapResamples))
	hiIdx := min(bootstrapResamples-1, int(math.Ceil(0.975*float64(bootstrapResamples)))-1)
	return means[loIdx], means[hiIdx], true
}

// bootstrapNDCGCI computes a deterministic fixed-seed 95% percentile bootstrap
// confidence interval for NDCG@k by resampling the eligible posting pool with
// replacement while preserving the ranking order of keys.
func bootstrapNDCGCI(keys, poolKeys []posting.Key, grades map[posting.Key]int, k int, seed uint64) (lo, hi float64, ok bool) {
	if len(keys) == 0 || k <= 0 {
		return 0, 0, false
	}
	ordered := make([]posting.Key, 0, max(len(keys), len(poolKeys)))
	inKeys := make(map[posting.Key]bool, len(keys))
	for _, key := range keys {
		if !inKeys[key] {
			inKeys[key] = true
			ordered = append(ordered, key)
		}
	}
	if len(poolKeys) > 0 {
		var extra []posting.Key
		for _, key := range poolKeys {
			if !inKeys[key] {
				inKeys[key] = true
				extra = append(extra, key)
			}
		}
		slices.SortFunc(extra, cmp.Compare)
		ordered = append(ordered, extra...)
	}
	m := len(ordered)
	if m == 0 {
		return 0, 0, false
	}
	ordGrades := make([]int, m)
	for i, key := range ordered {
		g := grades[key]
		if g >= 0 && g <= 3 {
			ordGrades[i] = g
		}
	}

	discounts := make([]float64, k)
	for pos := range k {
		discounts[pos] = 1.0 / math.Log2(float64(pos)+2)
	}
	gains := [4]float64{0, 1, 3, 7}

	rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
	scores := make([]float64, bootstrapResamples)
	counts := make([]int, m)
	for b := range bootstrapResamples {
		clear(counts)
		for range m {
			counts[rng.IntN(m)]++
		}
		var gradeCnt [4]int
		dcg, pos := 0.0, 0
		for i, c := range counts {
			if c == 0 {
				continue
			}
			g := ordGrades[i]
			gradeCnt[g] += c
			for j := 0; j < c && pos < k; j++ {
				if g > 0 {
					dcg += gains[g] * discounts[pos]
				}
				pos++
			}
		}
		idcg, ipos := 0.0, 0
		for gr := 3; gr >= 1 && ipos < k; gr-- {
			for ; gradeCnt[gr] > 0 && ipos < k; gradeCnt[gr]-- {
				idcg += gains[gr] * discounts[ipos]
				ipos++
			}
		}
		if idcg > 0 {
			scores[b] = dcg / idcg
		}
	}
	slices.Sort(scores)
	loIdx := int(0.025 * float64(bootstrapResamples))
	hiIdx := min(bootstrapResamples-1, int(math.Ceil(0.975*float64(bootstrapResamples)))-1)
	return scores[loIdx], scores[hiIdx], true
}
