package textfold

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Fold applies compatibility folding (CompatFold), accent folding
// (FoldAccents), and strips invisible Unicode format characters (unicode.Cf,
// such as zero-width spaces and soft hyphens) so lookalike, accented, and
// zero-width-obfuscated spellings normalize identically.
func Fold(s string) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x80 {
			b.WriteByte(byte(r))
			continue
		}
		if unicode.Is(unicode.M, r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		for _, cr := range compatFoldRune(r) {
			switch {
			case unicode.Is(unicode.M, cr) || unicode.Is(unicode.Cf, cr):
			case accentBase[cr] != "":
				b.WriteString(accentBase[cr])
			default:
				b.WriteRune(cr)
			}
		}
	}
	return b.String()
}

// FoldWithOffsets applies Fold to s and returns the folded string along with
// parallel byte-offset slices starts and ends mapping each byte index of folded
// back to the original byte range [starts[i], ends[i]) in s. Trailing combining
// marks (unicode.M) and invisible format characters (unicode.Cf) extend the end
// offset of the preceding emitted character so replacing a matched folded span
// removes decomposed accents and embedded zero-width characters cleanly.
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
		if unicode.Is(unicode.M, r) || unicode.Is(unicode.Cf, r) {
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
			case unicode.Is(unicode.M, cr) || unicode.Is(unicode.Cf, cr):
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
