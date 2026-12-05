package semantic

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// nearIdenticalTexts returns n synthetic wordings of exactly 512 bytes or a
// little under: one shared body of distinct words plus a unique tail, so the
// fake embedder scores every pair near 0.99 and every pair clears min_cos.
func nearIdenticalTexts(n int) []string {
	var body strings.Builder
	for w := 0; body.Len() < 470; w++ {
		fmt.Fprintf(&body, "(required) word%d, ", w)
	}
	out := make([]string, n)
	for i := range out {
		t := fmt.Sprintf("%s tail%d", body.String(), i)
		if len(t) > MaxSimilarTextBytes {
			t = t[:MaxSimilarTextBytes]
		}
		out[i] = t
	}
	return out
}

// oracleLexicalVeto is LexicalVeto exactly as it was before the prepared form:
// both texts are normalised on every call. The parity tests compare against it
// and the benchmarks use it as the "before" arm.
func oracleLexicalVeto(a, b string) string {
	if normalizeLabel(a) == normalizeLabel(b) {
		return ""
	}
	ta, tb := labelTokens(a), labelTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return "no content words"
	}
	onlyA, onlyB := 0, 0
	for t := range ta {
		if !tb[t] {
			onlyA++
			if contrastWords[t] {
				return "contrast word"
			}
		}
	}
	for t := range tb {
		if !ta[t] {
			onlyB++
			if contrastWords[t] {
				return "contrast word"
			}
		}
	}
	if len(ta) == len(tb) && onlyA == 1 && onlyB == 1 {
		return "one-word substitution"
	}
	return ""
}

// oracleTierPair is TierPair as it was before the prepared form.
func oracleTierPair(a, b string, cos float64) string {
	t := cosineTier(cos)
	if t == "likely" && oracleLexicalVeto(a, b) != "" {
		return "possible"
	}
	return t
}

// oracleTiers is how the command tiered a reply before: one TierPair per pair.
func oracleTiers(texts []string, pairs []Pair) []string {
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = oracleTierPair(texts[p.A], texts[p.B], p.Cos)
	}
	return out
}

func benchPairs(b *testing.B, n int) ([]string, []Pair) {
	b.Helper()
	texts := nearIdenticalTexts(n)
	pairs, _, err := SimilarPairs(context.Background(), NewFakeEmbedder(256, nil), nil, texts, 0.9)
	if err != nil {
		b.Fatal(err)
	}
	if want := n * (n - 1) / 2; len(pairs) != want {
		b.Fatalf("%d pairs, want %d", len(pairs), want)
	}
	return texts, pairs
}

func BenchmarkSimilarEmbedAndPairs(b *testing.B) {
	for _, n := range []int{100, 200} {
		b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
			texts := nearIdenticalTexts(n)
			e := NewFakeEmbedder(256, nil)
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := SimilarPairs(context.Background(), e, nil, texts, 0.9); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkTierAfter(b *testing.B) {
	for _, n := range []int{100, 200} {
		b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
			texts, pairs := benchPairs(b, n)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := TierPairs(context.Background(), texts, pairs); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkTierBefore(b *testing.B) {
	for _, n := range []int{100, 200} {
		b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
			texts, pairs := benchPairs(b, n)
			b.ReportAllocs()
			for b.Loop() {
				oracleTiers(texts, pairs)
			}
		})
	}
}
