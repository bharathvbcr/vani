package main

import (
	"runtime"
	"strings"
	"testing"
)

// Adversarial review of slice w2a: each test here fails against 562b822 and
// names a real break. Synthetic data only.

// The shipped sample's own claims (examples/, clmShelfSearch and clmSkyCalls)
// are before/after figures with a derived percentage. The percentage is
// computed, so no source line carries it: a truthful blind verifier quotes the
// before and after lines and gives found_value with the figure the claim
// states. quoteHasFigure demands the derived "-80%" in the quote too, so the
// sample's claims can never reach CONFIRMED in pass 2.
func TestW2AAdvDerivedPercentConfirmsOnSampleSources(t *testing.T) {
	root := sampleCopy(t)
	for _, tc := range []struct{ id, value, src, quote string }{
		{"clmShelfSearch", "470 → 94 ms (-80%)", "projects/shelfwise/bench.txt", "before (table scan):  p95 470 ms\nafter (title index):  p95 94 ms"},
		{"clmSkyCalls", "12 → 3 calls (-75%)", "projects/skycast/calls.txt", "before (one call per panel): 12 calls\nafter (one batched call per city group): 3 calls"},
	} {
		claims := map[string]*Claim{tc.id: {ID: tc.id, Value: tc.value}}
		ws := &Worksheet{Items: []*WorkItem{{Kind: "figure", Claim: tc.id, SentenceHash: "h", Answer: map[string]any{
			"found_value": tc.value, "quote": tc.quote, "source_path": tc.src, "scope_ok": true}}}}
		old := codeRootFlag
		codeRootFlag = root
		add := VerifyLog{}
		ingestWorksheet(ws, "blind-1", claims, add)
		codeRootFlag = old
		if len(add[tc.id]) != 1 {
			t.Fatalf("%s: no verdict recorded", tc.id)
		}
		if v := add[tc.id][0].Verdict; v != "CONFIRMED" {
			t.Errorf("%s: a verbatim quote of the before and after lines gives %s (%s), want CONFIRMED",
				tc.id, v, add[tc.id][0].Evidence)
		}
	}
}

// Spaced word multipliers: "1.2 million" in source prose is the claim's
// "1.2M". Before the unit table the digits matched (10df9f9 returns true for
// all of these); now a multiplier is only read when it touches the number, so
// the same value reads as 1.2 against 1,200,000.
func TestW2AAdvSpacedWordMultiplier(t *testing.T) {
	for _, tc := range []struct{ claim, source string }{
		{"1.2M", "1.2 million"},
		{"1.2 million", "1.2M"},
		{"3k", "3 thousand"},
		{"$2.5B", "$2.5 billion"},
	} {
		if !sameNumbers(tc.claim, tc.source) {
			t.Errorf("sameNumbers(%q, %q) = false: one value written two ways", tc.claim, tc.source)
		}
	}
	if !quoteHasFigure("the table holds 1.2 million rows", "1.2M rows") {
		t.Errorf("quoteHasFigure: 1.2 million rows does not carry 1.2M")
	}
}

// figuresIn re-scans the whole remainder of the string for every number it
// finds (unitTail.Replace(s[loc[1]:])): quadratic. 40,000 numbers (80 KB, a
// pasted quote or a verifier's found_value) take seconds; the old numbersIn
// took milliseconds.
//
// The test counts bytes allocated, not time: a busy host changes every timing
// (as a time ratio, the quadratic copy once read as linear on a CI runner) but
// not what is allocated. The input is 200 numbers and then a long run of µ,
// which unitTail rewrites, so each re-scan of the remainder allocates a copy of
// it: over 300 copies of the input, against about 9 for a linear figuresIn (37
// under -race, where regexps reuse less memory). A re-scan that allocates
// nothing is not seen here; BenchmarkW2AFiguresIn shows that one.
const (
	copiesNumbers = 200
	copiesLimit   = 100
)

func TestW2AAdvFiguresInIsLinear(t *testing.T) {
	c := w2aadvCopies(t, figuresIn)
	t.Logf("figuresIn allocated %.1f times its input", c)
	if c >= copiesLimit {
		t.Errorf("figuresIn allocated %.1f times its input for %d numbers; want < %d (linear)", c, copiesNumbers, copiesLimit)
	}
}

// w2aadvFiguresInQuadratic is figuresIn as it was: the unit tail is the whole
// remainder of the string, normalized again for every number.
func w2aadvFiguresInQuadratic(s string) []figure {
	s = normalizeNumsKeep(s, true)
	var out []figure
	for _, loc := range reNum.FindAllStringIndex(s, -1) {
		f := figure{Tok: s[loc[0]:loc[1]], Mult: 1, TimeScale: 1}
		_ = unitTail.Replace(s[loc[1]:])
		out = append(out, f)
	}
	return out
}

// The allocation test must be able to fail: it flags the quadratic copy.
func TestW2AAdvAllocationCatchesQuadratic(t *testing.T) {
	c := w2aadvCopies(t, w2aadvFiguresInQuadratic)
	t.Logf("the quadratic copy allocated %.1f times its input", c)
	if c < copiesLimit {
		t.Errorf("the quadratic copy allocated only %.1f times its input; the test cannot catch a quadratic figuresIn", c)
	}
}

// w2aadvCopies is the bytes f allocates per byte of input.
func w2aadvCopies(t *testing.T, f func(string) []figure) float64 {
	t.Helper()
	s := strings.Repeat("1 µs ", copiesNumbers) + strings.Repeat("µ", 80000)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := len(f(s))
	runtime.ReadMemStats(&after)
	if got != copiesNumbers {
		t.Fatalf("found %d numbers, want %d", got, copiesNumbers)
	}
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(len(s))
}
