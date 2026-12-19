package harness

import (
	"math"
	"math/rand/v2"
	"slices"

	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	bootstrapDraws = 2000
	bootstrapSeed1 = 0x7661_6e69 // "vani"
	bootstrapSeed2 = 0x626f_6f74 // "boot"
)

// bootstrapMeanCI computes a deterministic fixed-seed 95% percentile bootstrap
// confidence interval for the mean of xs using Go's standard library PRNG only.
// ok is false when len(xs) == 0.
func bootstrapMeanCI(xs []float64) (lo, hi float64, ok bool) {
	n := len(xs)
	if n == 0 {
		return 0, 0, false
	}
	if n == 1 {
		return xs[0], xs[0], true
	}
	rng := rand.New(rand.NewPCG(bootstrapSeed1, bootstrapSeed2))
	means := make([]float64, bootstrapDraws)
	invN := 1.0 / float64(n)
	for d := range bootstrapDraws {
		sum := 0.0
		for range n {
			sum += xs[rng.IntN(n)]
		}
		means[d] = sum * invN
	}
	return percentileQuantile(means, 0.025), percentileQuantile(means, 0.975), true
}

// bootstrapNDCGCI computes a deterministic fixed-seed 95% percentile bootstrap
// confidence interval for NDCG@k by resampling the top-k ranked positions
// (ratio of discounted gains to ideal discounted gains).
func bootstrapNDCGCI(keys []posting.Key, grades map[posting.Key]int, k int) (lo, hi float64, sampleN int, ok bool) {
	if k <= 0 || len(keys) == 0 {
		return 0, 0, 0, false
	}
	var cnt [4]int
	for _, g := range grades {
		if g >= 0 && g <= 3 {
			cnt[g]++
		}
	}
	limit := min(k, len(keys))
	ideal := make([]float64, limit)
	pos := 0
	for gr := 3; gr >= 1 && pos < limit; gr-- {
		for ; cnt[gr] > 0 && pos < limit; cnt[gr]-- {
			ideal[pos] = (math.Exp2(float64(gr)) - 1) / math.Log2(float64(pos)+2)
			pos++
		}
	}
	idcg := 0.0
	for _, v := range ideal {
		idcg += v
	}
	if idcg <= 0 {
		return 0, 0, 0, false
	}
	gains := make([]float64, limit)
	for i := range limit {
		g := grades[keys[i]]
		gains[i] = (math.Exp2(float64(g)) - 1) / math.Log2(float64(i)+2)
	}
	rng := rand.New(rand.NewPCG(bootstrapSeed1, bootstrapSeed2^uint64(k)))
	draws := make([]float64, 0, bootstrapDraws)
	for range bootstrapDraws {
		var dcg, idcgDraw float64
		for range limit {
			idx := rng.IntN(limit)
			dcg += gains[idx]
			idcgDraw += ideal[idx]
		}
		if idcgDraw <= 0 {
			continue
		}
		v := dcg / idcgDraw
		if v < 0 {
			v = 0
		} else if v > 1 {
			v = 1
		}
		draws = append(draws, v)
	}
	if len(draws) == 0 {
		return 0, 0, limit, false
	}
	return percentileQuantile(draws, 0.025), percentileQuantile(draws, 0.975), limit, true
}

func percentileQuantile(xs []float64, q float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	slices.Sort(xs)
	i := int(math.Ceil(q*float64(len(xs)))) - 1
	return xs[max(0, min(i, len(xs)-1))]
}
