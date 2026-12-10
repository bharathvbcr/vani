package textsim

import "strings"

// MaxLooseCompanyBytes bounds how much of a company name LooseCompany reads.
const MaxLooseCompanyBytes = 256

// legalSuffixes are dropped from the end of a company name.
var legalSuffixes = map[string]bool{
	"inc": true, "llc": true, "ltd": true, "corp": true, "co": true, "gmbh": true, "plc": true,
	"corporation": true, "incorporated": true,
}

// LooseCompany is a company name lowercased without punctuation and trailing
// legal suffixes ("Inc.", "LLC", "Corporation", ...). A single-word name is
// never reduced to empty.
func LooseCompany(s string) string {
	ws := Words(s, MaxLooseCompanyBytes)
	for len(ws) > 1 && legalSuffixes[ws[len(ws)-1]] {
		ws = ws[:len(ws)-1]
	}
	return strings.Join(ws, " ")
}

// NormCompany is a company name folded for comparison: accents, full-width
// letters, case, punctuation, and trailing legal suffixes ("Inc.", "LLC",
// "Corporation", ...).
func NormCompany(s string) string {
	return LooseCompany(Fold(s))
}
