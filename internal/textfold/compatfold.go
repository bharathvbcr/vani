package textfold

import (
	"strconv"
	"strings"
)

// CompatFold maps the compatibility characters a lookalike spelling of a word
// is made of to what Unicode NFKC makes of them: fullwidth ASCII, mathematical
// alphanumerics (Latin letters, digits), letterlike symbols, circled letters
// and numbers, superscript and subscript digits, and the Latin ligatures. The
// extension's words reads text through NFKC; the Go standard library has no
// NFKC, so this covers the characters that spell Latin letters and digits,
// and extension/test/vectors/compat-fold.json (made with the JavaScript
// engine's own NFKC) pins every one of them.
func CompatFold(s string) string {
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
		b.WriteString(compatFoldRune(r))
	}
	return b.String()
}

// letterlike are the letterlike symbols (U+2100 block) that NFKC makes Latin letters or digits.
var letterlike = map[rune]string{
	0x2102: "C", 0x210A: "g", 0x210B: "H", 0x210C: "H", 0x210D: "H", 0x210E: "h", 0x2110: "I", 0x2111: "I",
	0x2112: "L", 0x2113: "l", 0x2115: "N", 0x2116: "No", 0x2119: "P", 0x211A: "Q", 0x211B: "R", 0x211C: "R",
	0x211D: "R", 0x2120: "SM", 0x2121: "TEL", 0x2122: "TM", 0x2124: "Z", 0x2128: "Z", 0x212A: "K", 0x212C: "B",
	0x212D: "C", 0x212F: "e", 0x2130: "E", 0x2131: "F", 0x2133: "M", 0x2134: "o", 0x2139: "i", 0x213B: "FAX",
	0x2145: "D", 0x2146: "d", 0x2147: "e", 0x2148: "i", 0x2149: "j",
}

// ligatures are the Latin ligatures (U+FB00 to U+FB06).
var ligatures = []string{"ff", "fi", "fl", "ffi", "ffl", "st", "st"}

// superDigits are the superscript digits outside U+2070 to U+2079's run.
var superDigits = map[rune]string{0x00B9: "1", 0x00B2: "2", 0x00B3: "3", 0x2070: "0"}

func compatFoldRune(r rune) string {
	switch {
	case r < 0x80:
		return string(r)
	case r >= 0xFF01 && r <= 0xFF5E: // fullwidth ASCII
		return string(r - 0xFEE0)
	case r >= 0x1D400 && r <= 0x1D6A3: // 13 mathematical Latin alphabets of 52 (A-Z, a-z); the reserved holes are never text
		off := (r - 0x1D400) % 52
		if off < 26 {
			return string('A' + off)
		}
		return string('a' + off - 26)
	case r >= 0x1D7CE && r <= 0x1D7FF: // 5 mathematical digit sets of 10
		return string('0' + (r-0x1D7CE)%10)
	case r >= 0x2460 && r <= 0x2473: // circled 1 to 20
		return strconv.Itoa(int(r-0x2460) + 1)
	case r >= 0x24B6 && r <= 0x24CF: // circled A to Z
		return string('A' + r - 0x24B6)
	case r >= 0x24D0 && r <= 0x24E9: // circled a to z
		return string('a' + r - 0x24D0)
	case r >= 0x2074 && r <= 0x2079: // superscript 4 to 9
		return string('4' + r - 0x2074)
	case r >= 0x2080 && r <= 0x2089: // subscript 0 to 9
		return string('0' + r - 0x2080)
	case r >= 0xFB00 && r <= 0xFB06:
		return ligatures[r-0xFB00]
	}
	if s, ok := superDigits[r]; ok {
		return s
	}
	if s, ok := letterlike[r]; ok {
		return s
	}
	return string(r)
}
