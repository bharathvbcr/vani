package eval

import (
	"fmt"
	"sort"
	"strings"
)

const (
	pyCapitalSigma rune = '\u03A3'
	pySmallSigma   rune = '\u03C3'
	pyFinalSigma   rune = '\u03C2'
)

func pyInRanges(r rune, ranges []runeRange) bool {
	// Find the first range with lo > r; the preceding range (if any) is the
	// only one that can contain r.
	after := sort.Search(len(ranges), func(i int) bool {
		return ranges[i].lo > r
	})
	return after > 0 && ranges[after-1].hi >= r
}

func pyIsWord(r rune) bool {
	return pyInRanges(r, pyWordRanges)
}

func pyIsUnassigned(r rune) bool {
	return pyInRanges(r, pyUnassigned)
}

// pyCheckAssigned rejects any code point left unassigned (Cn) in
// pyUnidataVersion, matching Lappi-decision's pyunicode::check_assigned.
func pyCheckAssigned(text string) error {
	for at, r := range text {
		if pyIsUnassigned(r) {
			return fmt.Errorf("U+%04X at byte %d is unassigned in Unicode %s", r, at, pyUnidataVersion)
		}
	}
	return nil
}

func pyWriteLower(r rune, b *strings.Builder) {
	i := sort.Search(len(pyLowerTable), func(i int) bool {
		return pyLowerTable[i].from >= r
	})
	if i >= len(pyLowerTable) || pyLowerTable[i].from != r {
		b.WriteRune(r)
		return
	}
	for _, m := range pyLowerTable[i].to {
		if m == 0 {
			break
		}
		b.WriteRune(m)
	}
}

// pySigmaIsFinal implements CPython's handle_capital_sigma context rule:
// U+03A3 at runes[i] lowers to final sigma (U+03C2) iff the nearest preceding
// non-case-ignorable code point is cased, and the nearest following
// non-case-ignorable code point is not cased (or there is none).
func pySigmaIsFinal(runes []rune, i int) bool {
	beforeCased := false
	for j := i - 1; j >= 0; j-- {
		if !pyInRanges(runes[j], pySigmaIgnorable) {
			beforeCased = pyInRanges(runes[j], pySigmaCased)
			break
		}
	}
	if !beforeCased {
		return false
	}
	for j := i + 1; j < len(runes); j++ {
		if !pyInRanges(runes[j], pySigmaIgnorable) {
			return !pyInRanges(runes[j], pySigmaCased)
		}
	}
	return true
}

// pyLower computes CPython's text.lower() using the Unicode 16.0.0 tables.
func pyLower(text string) string {
	runes := []rune(text)
	var b strings.Builder
	b.Grow(len(text))
	for i, r := range runes {
		if r == pyCapitalSigma {
			if pySigmaIsFinal(runes, i) {
				b.WriteRune(pyFinalSigma)
			} else {
				b.WriteRune(pySmallSigma)
			}
		} else {
			pyWriteLower(r, &b)
		}
	}
	return b.String()
}

// pyWords computes CPython's re.findall(r"\w+", text) using the Unicode 16.0.0 tables.
func pyWords(text string) []string {
	var out []string
	start := -1
	for at, r := range text {
		if pyIsWord(r) {
			if start < 0 {
				start = at
			}
		} else if start >= 0 {
			out = append(out, text[start:at])
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, text[start:])
	}
	return out
}
