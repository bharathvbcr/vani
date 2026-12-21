// CPython-compatible Unicode \w+ tokenization, str.lower() with context-sensitive
// Greek capital sigma (U+03A3), and unassigned code-point checks matching
// Lappi-decision/crates/qd-prep/src/pyunicode.rs (Unicode 16.0.0).
package eval

import (
	"fmt"
	"sort"
	"strings"
)

const (
	pyCapitalSigma = rune(0x03A3)
	pySmallSigma   = rune(0x03C3)
	pyFinalSigma   = rune(0x03C2)
)

func pyInRanges(r rune, ranges []pyRuneRange) bool {
	if r < 0 {
		return false
	}
	c := uint32(r)
	// First index with lo > c; the range before it (if any) has lo <= c.
	after := sort.Search(len(ranges), func(i int) bool {
		return ranges[i].lo > c
	})
	return after > 0 && ranges[after-1].hi >= c
}

// pyIsWord reports whether r matches Python's re.fullmatch(r"\w", ch).
func pyIsWord(r rune) bool {
	return pyInRanges(r, pyUnicodeWord)
}

// pyIsUnassigned reports whether unicodedata.category(ch) == "Cn".
func pyIsUnassigned(r rune) bool {
	return pyInRanges(r, pyUnicodeUnassigned)
}

// pyCheckAssigned refuses text containing any code point left unassigned in
// pyUnicodeVersion, matching Lappi-decision's pyunicode::check_assigned.
// The error names only the code point and byte offset, never raw text.
func pyCheckAssigned(text string) error {
	for at, r := range text {
		if pyIsUnassigned(r) {
			return fmt.Errorf(
				"U+%04X at byte %d is unassigned in Unicode %s, the version these word and lower-case tables were read under",
				r, at, pyUnicodeVersion,
			)
		}
	}
	return nil
}

func pyPushLower(r rune, out *strings.Builder) {
	if r < 0 {
		out.WriteRune(r)
		return
	}
	key := uint32(r)
	i := sort.Search(len(pyUnicodeLower), func(i int) bool {
		return pyUnicodeLower[i].key >= key
	})
	if i < len(pyUnicodeLower) && pyUnicodeLower[i].key == key {
		for _, m := range pyUnicodeLower[i].val {
			if m == pyUnicodeUnused {
				break
			}
			out.WriteRune(rune(m))
		}
		return
	}
	out.WriteRune(r)
}

// pySigmaIsFinal implements CPython's handle_capital_sigma: U+03A3 at i is
// final when the nearest non-case-ignorable code point before it is cased and
// the nearest non-case-ignorable code point after it is not cased (or absent).
func pySigmaIsFinal(runes []rune, i int) bool {
	foundBefore := false
	for j := i - 1; j >= 0; j-- {
		c := runes[j]
		if !pyInRanges(c, pyUnicodeSigmaIgnorable) {
			if !pyInRanges(c, pyUnicodeSigmaCased) {
				return false
			}
			foundBefore = true
			break
		}
	}
	if !foundBefore {
		return false
	}
	for j := i + 1; j < len(runes); j++ {
		c := runes[j]
		if !pyInRanges(c, pyUnicodeSigmaIgnorable) {
			return !pyInRanges(c, pyUnicodeSigmaCased)
		}
	}
	return true
}

// pyLower computes text.lower() as CPython does under pyUnicodeVersion.
func pyLower(text string) string {
	runes := []rune(text)
	var out strings.Builder
	out.Grow(len(text))
	for i, c := range runes {
		if c == pyCapitalSigma {
			if pySigmaIsFinal(runes, i) {
				out.WriteRune(pyFinalSigma)
			} else {
				out.WriteRune(pySmallSigma)
			}
		} else {
			pyPushLower(c, &out)
		}
	}
	return out.String()
}

// pyWords computes re.findall(r"\w+", text): maximal runs of word characters.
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
