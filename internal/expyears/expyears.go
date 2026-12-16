// Package expyears reads how many years of experience a job description asks
// for, and owns the one rule built on it: a staff-level reading that the
// description's own figures contradict. Some companies put "Staff" in every
// title (Perplexity's "Member of Data Staff", any "Member of Technical Staff"),
// and some "Staff" postings ask for 5 years, so neither a title nor a model's
// reading of one is trusted over the years the posting states.
//
// The text is untrusted posting content: it is only scanned, bounded at
// MaxScanBytes, with RE2 (linear time).
package expyears

import (
	"regexp"
	"strconv"
	"strings"
)

const (
	// MaxScanBytes bounds how much of a description is scanned. Requirements
	// sit well inside it; a longer body is cut, never rejected.
	MaxScanBytes = 64 << 10

	// maxYears is the largest figure read as a requirement; past it a figure
	// is history ("50 years of research"), not an ask.
	maxYears = 40

	// beforeWindow and afterWindow bound the local context checked around each
	// figure so RE2 stays strictly linear on hostile MaxScanBytes inputs.
	beforeWindow = 32
	afterWindow  = 32
	// askWindow bounds the clause read around a longevity-cued figure for an
	// experience ask. A clause it cuts is not proof that the clause has no
	// ask, so such a figure is kept (askIn).
	askWindow = 160

	// StaffMinYears is the fewest stated years a staff-level role asks for.
	// A staff reading on a posting whose largest figure is below it is read at
	// the level its years imply (seniority's own scale: senior is "roughly 5
	// or more years", mid "roughly 2 to 5"; internal/decide/jdtriage).
	StaffMinYears  = 7
	seniorMinYears = 5

	// Seniority values, as the career.jd_triage seniority slot names them.
	ValueStaff  = "staff_plus"
	ValueSenior = "senior"
	ValueMid    = "mid"
)

// figure is "N years", "N+ years", "N-M years", "N to M+ yrs", "N plus years".
// The digits must not be glued to a letter or digit before them, and three
// digits are no figure. Group 1 is N, the lower bound.
var figure = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(\d{1,2})\s*(?:\+|plus\b)?\s*(?:(?:-|–|—|\bto\b)\s*\d{1,2}\s*\+?\s*)?(?:years?|yrs?)\b`)

// before and after mark a figure that is a date or an age, not an ask.
// longevityBefore and longevityAfter mark company-history boilerplate ("for
// over 15 years, Acme has...", "25 years of innovation"), which is not an ask
// either, unless an experience ask shares the figure's clause ("8+ years of
// leadership experience", "experience for more than 5 years"): askBefore and
// askAfter. Bare "over" is no longevity cue: "over 5 years of experience" asks.
var (
	before          = regexp.MustCompile(`(?i)\b(?:within|past|last|next|over\s+the|in\s+the|for\s+the)\s*$`)
	after           = regexp.MustCompile(`(?i)^\s+(?:ago|old)\b`)
	longevityBefore = regexp.MustCompile(`(?i)\b(?:for\s+over|for\s+more\s+than|for\s+nearly|for\s+almost|celebrating(?:\s+(?:over|more\s+than|nearly|almost))?)\s*$`)
	longevityAfter  = regexp.MustCompile(`(?i)^\s+(?:in\s+business|serving|helping|strong|of\s+(?:history|innovation|excellence|leadership|pioneering))\b`)
	askBefore       = regexp.MustCompile(`(?i)\b(?:experience|exp|requires?|required|minimum|at\s+least|must\s+(?:have|possess|bring)|should\s+have|you\s+(?:have|bring|need)|needs?)\b`)
	askAfter        = regexp.MustCompile(`(?i)\b(?:experience|exp|required|minimum)\b`)
	// qualifier is a requirement qualifier set off by a comma ("8+ years of
	// leadership, experience required"; "Experience required, 8+ years"): the
	// whole comma-separated part is the qualifier, so an unrelated clause
	// after a comma ("For over 15 years, Acme has built...") is not one.
	qualifier = regexp.MustCompile(`(?i)^\s*(?:(?:relevant|professional|prior)\s+)?(?:(?:experience|exp)\s*)?(?:is\s+)?(?:required|needed|a\s+must|minimum|preferred)?\s*$`)
)

// clauseBefore is the clause of s that ends at its end, and whether that
// clause is whole (cut is false): it starts after a sentence or clause mark,
// or s is the text's start (atStart). A comma ends the clause unless the part
// before it is a requirement qualifier.
func clauseBefore(s string, atStart bool) (clause string, cut bool) {
	i := strings.LastIndexAny(s, ".!?;\n")
	sentence := s[i+1:]
	if j := strings.LastIndexByte(sentence, ','); j >= 0 {
		head := sentence[:j]
		if k := strings.LastIndexByte(head, ','); k >= 0 {
			head = head[k+1:]
		}
		if strings.TrimSpace(head) == "" || !qualifier.MatchString(head) {
			return sentence[j+1:], false
		}
		return sentence, i < 0 && !atStart
	}
	return sentence, i < 0 && !atStart
}

// clauseAfter is the clause of s that starts at its start, and whether a
// window that ended before the text did (atEnd false) cut it. A comma ends the
// clause unless the part after it is a requirement qualifier.
func clauseAfter(s string, atEnd bool) (clause string, cut bool) {
	i := strings.IndexAny(s, ".!?;\n")
	sentence := s
	if i >= 0 {
		sentence = s[:i]
	}
	if j := strings.IndexByte(sentence, ','); j >= 0 {
		tail := sentence[j+1:]
		if k := strings.IndexByte(tail, ','); k >= 0 {
			tail = tail[:k]
		}
		if strings.TrimSpace(tail) == "" || !qualifier.MatchString(tail) {
			return sentence[:j], false
		}
	}
	return sentence, i < 0 && !atEnd
}

// askIn reports whether the clause around the figure at text[start:end] may
// hold an experience ask: it names one, or the bounded window cut the clause
// before it could tell.
func askIn(text string, start, end int) bool {
	lo, hi := max(0, start-askWindow), min(len(text), end+askWindow)
	b, bcut := clauseBefore(text[lo:start], lo == 0)
	a, acut := clauseAfter(text[end:hi], hi == len(text))
	return bcut || acut || askBefore.MatchString(b) || askAfter.MatchString(a)
}

// Required returns the most years of experience text asks for: the largest
// lower bound among its year figures ("2 to 10+ years" asks for 2). ok is
// false when it states none.
func Required(text string) (years int, ok bool) {
	if len(text) > MaxScanBytes {
		text = text[:MaxScanBytes]
	}
	for _, m := range figure.FindAllStringSubmatchIndex(text, -1) {
		n, err := strconv.Atoi(text[m[2]:m[3]])
		if err != nil || n <= 0 || n > maxYears {
			continue
		}
		prev := text[max(0, m[2]-beforeWindow):m[2]]
		next := text[m[1]:min(len(text), m[1]+afterWindow)]
		if before.MatchString(prev) || after.MatchString(next) {
			continue
		}
		if (longevityBefore.MatchString(prev) || longevityAfter.MatchString(next)) && !askIn(text, m[2], m[1]) {
			continue
		}
		if !ok || n > years {
			years, ok = n, true
		}
	}
	return years, ok
}

// BelowStaff reports the seniority text's stated years imply when they are
// below StaffMinYears: senior from 5 years, mid under that (a stated figure
// never makes a role a new-grad one). ok is false when the text states no
// figure, or one at staff level: the staff reading then stands.
func BelowStaff(text string) (level string, ok bool) {
	y, stated := Required(text)
	if !stated || y >= StaffMinYears {
		return "", false
	}
	if y >= seniorMinYears {
		return ValueSenior, true
	}
	return ValueMid, true
}
