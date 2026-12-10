package textsim

import (
	"strings"
	"unicode/utf8"
)

// MaxLooseCompanyBytes bounds how much of a company name LooseCompany reads.
const MaxLooseCompanyBytes = 256

// legalSuffixes are dropped from the end of a company name when at least one
// word remains.
var legalSuffixes = map[string]bool{
	"inc": true, "llc": true, "ltd": true, "corp": true, "co": true, "gmbh": true, "plc": true,
	"corporation": true, "incorporated": true,
}

// LooseCompany returns a company name lowercased, without punctuation and
// trailing legal suffixes, bounded to MaxLooseCompanyBytes. It does not fold
// accents; use CanonicalCompany when accent-insensitive matching is wanted.
func LooseCompany(s string) string {
	ws := Words(s, MaxLooseCompanyBytes)
	for len(ws) > 1 && legalSuffixes[ws[len(ws)-1]] {
		ws = ws[:len(ws)-1]
	}
	return strings.Join(ws, " ")
}

// CanonicalCompany folds accents and full-width letters (Fold), strips
// punctuation, and removes trailing legal suffixes (LooseCompany). It returns
// "" for a name with no letter or digit.
func CanonicalCompany(s string) string {
	const maxFoldBytes = MaxLooseCompanyBytes * 4
	if len(s) > maxFoldBytes {
		n := maxFoldBytes
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n]
	}
	return LooseCompany(Fold(s))
}
