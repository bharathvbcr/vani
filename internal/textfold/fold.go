package textfold

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Fold applies compatibility folding (CompatFold) followed by accent folding
// (FoldAccents), matching how the extension normalizes lookalike and accented
// spellings.
func Fold(s string) string {
	return FoldAccents(CompatFold(s))
}

// FoldWithOffsets applies Fold to s and returns the folded string along with
// parallel byte-offset slices starts and ends mapping each byte index of folded
// back to the original byte range [starts[i], ends[i]) in s. Trailing combining
// marks (unicode.M) extend the end offset of the preceding emitted character so
// replacing a matched folded span removes decomposed accents cleanly.
func FoldWithOffsets(s string) (folded string, starts, ends []int) {
	var b strings.Builder
	b.Grow(len(s))
	starts = make([]int, 0, len(s))
	ends = make([]int, 0, len(s))
	lastEmitStart := -1
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		origStart, origEnd := i, i+n
		i = origEnd
		if r < 0x80 {
			lastEmitStart = b.Len()
			b.WriteByte(byte(r))
			starts = append(starts, origStart)
			ends = append(ends, origEnd)
			continue
		}
		if unicode.Is(unicode.M, r) {
			if lastEmitStart >= 0 {
				for j := lastEmitStart; j < len(ends); j++ {
					ends[j] = origEnd
				}
			}
			continue
		}
		before := b.Len()
		for _, cr := range compatFoldRune(r) {
			switch {
			case unicode.Is(unicode.M, cr):
			case accentBase[cr] != "":
				b.WriteString(accentBase[cr])
			default:
				b.WriteRune(cr)
			}
		}
		if b.Len() > before {
			lastEmitStart = before
			for j := before; j < b.Len(); j++ {
				starts = append(starts, origStart)
				ends = append(ends, origEnd)
			}
		}
	}
	return b.String(), starts, ends
}
