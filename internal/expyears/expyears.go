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
	"unicode"
	"unicode/utf8"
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
// longevityBefore, longevityAfter, and longevityAfterBare mark company-history
// boilerplate ("for over 15 years, Acme has...", "25+ years of innovation",
// "20 years of leadership"), which is not an ask either, unless an experience
// ask shares the figure's clause ("8+ years of leadership experience",
// "experience for more than 5 years"): askBefore and askAfter. Bare "over" is
// no longevity cue: "over 5 years of experience" asks. "in business" is one
// only at a phrase boundary or before a connector, so "5+ years in business
// analysis" stays an ask.
var (
	before             = regexp.MustCompile(`(?i)\b(?:within|past|last|next|over\s+the|in\s+the|for\s+the)\s*$`)
	after              = regexp.MustCompile(`(?i)^\s+(?:ago|old)\b`)
	longevityBefore    = regexp.MustCompile(`(?i)\b(?:for\s+over|for\s+more\s+than|for\s+nearly|for\s+almost|celebrating(?:\s+(?:over|more\s+than|nearly|almost))?)\s*$`)
	longevityAfter     = regexp.MustCompile(`(?i)^\s+(?:in\s+business(?:\s*(?:$|[.,;:!?()–—\n\r]|-(?:\s|$))|\s+(?:and|with|for|as|in|across|serving|helping|building|delivering|providing|supporting|creating)\b)|(?:serving|helping|strong|of\s+(?:history|innovation|excellence|pioneering))\b)`)
	longevityAfterBare = regexp.MustCompile(`(?i)^\s+of\s+leadership\b`)
	askBefore          = regexp.MustCompile(`(?i)\b(?:experience|exp|requires?|required|minimum|at\s+least|must\s+(?:have|possess|bring)|should\s+have|you\s+(?:have|bring|need)|needs?)\b`)
	askAfter           = regexp.MustCompile(`(?i)\b(?:experience|exp|required|minimum)\b`)
	// roleTenure is time spent in a role ("8 years serving as a technical
	// lead"), which is an ask even where a longevity cue ("serving") matched.
	roleTenure = regexp.MustCompile(`(?i)^\s+(?:serving|working)\s+as\b`)
	// rangeTo is the "to" of a range, whatever space surrounds it.
	rangeTo = regexp.MustCompile(`(?i)\bto\b`)
	// listTail is the last item of a comma list that runs on to the clause's
	// end ("leadership, management, or mentoring experience"): a conjunction
	// and at most four words. Each item before it is at most four words too
	// (listItem). A longer part is a clause of its own.
	listTail = regexp.MustCompile(`(?i)^\s*(?:and|or)\s+[\p{L}\p{N}/&+-]+(?:\s+[\p{L}\p{N}/&+-]+){0,3}\s*$`)
	listItem = regexp.MustCompile(`^\s*[\p{L}\p{N}/&+-]+(?:\s+[\p{L}\p{N}/&+-]+){0,3}\s*$`)
	// qualifier is a requirement qualifier set off by a comma ("8+ years of
	// leadership, experience required"; "Experience required, 8+ years"): the
	// whole comma-separated part is the qualifier, so an unrelated clause
	// after a comma ("For over 15 years, Acme has built...") is not one.
	// A parenthetical "at minimum" / "at least" / "ideally" between commas is
	// one too ("You must have, at minimum, 8 years of leadership").
	qualifier = regexp.MustCompile(`(?i)^\s*(?:(?:(?:relevant|professional|prior)\s+)?(?:(?:experience|exp)\s*)?(?:is\s+)?(?:required|needed|a\s+must|minimum|preferred)?|at\s+(?:a\s+)?minimum|at\s+least|ideally|preferably)\s*$`)
)

// clauseBefore is the clause of s that ends at its end, and whether that
// clause is whole (cut is false): it starts after a sentence or clause mark,
// or s is the text's start (atStart). A comma ends the clause unless the part
// before it is a requirement qualifier.
func clauseBefore(s string, atStart bool) (clause string, cut bool) {
	i := lastBoundary(s)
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
	i := firstBoundary(s)
	sentence := s
	if i >= 0 {
		sentence = s[:i]
	}
	if j := strings.IndexByte(sentence, ','); j >= 0 && !listRunsOn(sentence[j+1:]) {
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

// listRunsOn reports whether rest, the text after a comma, is the remainder
// of a short comma list that ends the clause: "management, or mentoring
// experience" after "8+ years of leadership,". Each item is at most four
// words and the last starts with "and" or "or", so a clause of its own after a
// comma ("Acme has built experience platforms") is not one.
func listRunsOn(rest string) bool {
	parts := strings.Split(rest, ",")
	for _, p := range parts[:len(parts)-1] {
		if !listItem.MatchString(p) {
			return false
		}
	}
	return listTail.MatchString(parts[len(parts)-1])
}

// isBoundary reports whether s[i], one of ".!?;\n", ends a clause. A period
// ends one only when space or the window's end follows it and it does not
// close a single-letter abbreviation ("U.S.", "e.g."): "U.S. engineering
// teams required" is one clause.
func isBoundary(s string, i int) bool {
	if s[i] != '.' {
		return true
	}
	if i+1 < len(s) && s[i+1] != ' ' && s[i+1] != '\t' && s[i+1] != '\n' && s[i+1] != '\r' {
		return false
	}
	// A single letter before the period, itself after a non-letter or a
	// period, is an abbreviation's initial.
	if i >= 1 && isASCIILetter(s[i-1]) && (i == 1 || !isASCIILetter(s[i-2])) {
		return false
	}
	return true
}

func isASCIILetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

// firstBoundary is the index of the first clause end in s, or -1.
func firstBoundary(s string) int {
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(".!?;\n", s[i]) >= 0 && isBoundary(s, i) {
			return i
		}
	}
	return -1
}

// lastBoundary is the index of the last clause end in s, or -1.
func lastBoundary(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if strings.IndexByte(".!?;\n", s[i]) >= 0 && isBoundary(s, i) {
			return i
		}
	}
	return -1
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

// companyOverviewHeadings open a section about the employer: a figure there
// that is no range, no role tenure and shares no clause with an experience ask
// is company history.
var companyOverviewHeadings = map[string]bool{
	"about us": true, "about the company": true, "about our company": true,
	"who we are": true, "company overview": true, "our story": true,
	"our company": true, "company background": true, "our mission": true, "our values": true,
}

// roleHeadings end a company-overview section.
var roleHeadings = map[string]bool{
	"requirements": true, "minimum requirements": true, "basic requirements": true,
	"preferred requirements": true, "qualifications": true, "minimum qualifications": true,
	"basic qualifications": true, "preferred qualifications": true,
	"what you bring": true, "what you'll bring": true,
	"what we're looking for": true, "what we are looking for": true,
	"about the role": true, "about this role": true,
	"about the position": true, "about this position": true,
	"the role": true, "role overview": true,
	"experience": true, "required experience": true,
	"responsibilities": true, "key responsibilities": true,
	"what you'll do": true, "who you are": true,
	"skills": true, "skills & experience": true, "skills and experience": true,
	"your background": true, "ideal candidate": true,
	"what you'll need": true, "what you will need": true, "what you need": true,
	"job description": true, "position summary": true, "must have": true, "must haves": true,
}

// maxHeadingBytes bounds a heading line, and the "Heading:" prefix of a line.
const maxHeadingBytes = 80

// headingName is line as the heading maps spell it, or "" when it is too long
// to be a heading.
func headingName(line string) string {
	s := strings.TrimSpace(line)
	if len(s) > maxHeadingBytes {
		return ""
	}
	s = strings.TrimRight(strings.TrimLeft(s, "#*_ \t"), "#*_: \t")
	s = strings.ReplaceAll(s, "\u2019", "'")
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// classifyHeading reports whether line, whole or up to its first colon, is a
// known heading, and if so whether it opens a company overview.
func classifyHeading(line string) (overview, known bool) {
	names := [2]string{headingName(line)}
	if colon := strings.IndexByte(line[:min(len(line), maxHeadingBytes+1)], ':'); colon > 0 {
		names[1] = headingName(line[:colon])
	}
	for _, h := range names {
		if companyOverviewHeadings[h] {
			return true, true
		}
		if roleHeadings[h] {
			return false, true
		}
	}
	return false, names[0] != "" && markedHeading(line)
}

// plainHeading reports whether line, set off by a blank line, reads as an
// unmarked heading: at most six words, opening with a capital, with no figure
// and no sentence punctuation.
func plainHeading(line string) bool {
	s := strings.TrimSpace(line)
	first, _ := utf8.DecodeRuneInString(s)
	return unicode.IsUpper(first) && len(s) <= maxHeadingBytes && len(strings.Fields(s)) <= 6 &&
		!strings.ContainsAny(s, ".,;!?0123456789")
}

// markedHeading reports whether line is written as a heading: a Markdown "#",
// a whole line in bold, or a trailing colon. An unlisted one ends a company
// overview, since what follows it is no longer known to be company history.
func markedHeading(line string) bool {
	s := strings.TrimSpace(line)
	return strings.HasPrefix(s, "#") || strings.HasSuffix(s, ":") ||
		(strings.HasPrefix(s, "**") && strings.HasSuffix(s, "**"))
}

// sectionTracker reports whether an offset of text sits in a company-overview
// section. Offsets must not decrease; each line is read once.
type sectionTracker struct {
	text     string
	pos      int // start of the first line not yet folded in
	lineEnd  int // that line's newline, or len(text); 0 before it is found
	overview bool
	afterGap bool // the line before pos is blank
}

func (s *sectionTracker) at(offset int) bool {
	for {
		if s.lineEnd <= s.pos {
			s.lineEnd = len(s.text)
			if nl := strings.IndexByte(s.text[s.pos:], '\n'); nl >= 0 {
				s.lineEnd = s.pos + nl
			}
		}
		if s.lineEnd >= offset || s.lineEnd == len(s.text) {
			break
		}
		line := s.text[s.pos:s.lineEnd]
		if overview, known := classifyHeading(line); known {
			s.overview = overview
		} else if s.afterGap && plainHeading(line) {
			s.overview = false
		}
		s.afterGap = strings.TrimSpace(line) == ""
		s.pos = s.lineEnd + 1
	}
	// The offset's own line may open with an inline "Heading:".
	prefix := s.text[s.pos:offset]
	if colon := strings.IndexByte(prefix[:min(len(prefix), maxHeadingBytes+1)], ':'); colon > 0 {
		if overview, known := classifyHeading(prefix[:colon]); known {
			return overview
		}
	}
	return s.overview
}

// Required returns the most years of experience text asks for: the largest
// lower bound among its year figures ("2 to 10+ years" asks for 2). ok is
// false when it states none.
func Required(text string) (years int, ok bool) {
	if len(text) > MaxScanBytes {
		text = text[:MaxScanBytes]
	}
	sections := sectionTracker{text: text}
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
		// Strict company-history cues ("in business", "of innovation",
		// "serving") apply to bare and plus forms ("20+ years in business"),
		// unless the figure is a range ("8-10 years serving enterprise teams
		// as a lead") or role tenure ("serving as"). "of leadership" is
		// company history only for a bare count so "8+ years of leadership in
		// engineering teams" stays an ask. In a company-overview section every
		// bare or plus figure is history, cue or not.
		fig := text[m[2]:m[1]]
		histAfter := !roleTenure.MatchString(next) && !rangeShape(fig) &&
			(sections.at(m[2]) || longevityAfter.MatchString(next) || (longevityAfterBare.MatchString(next) && !requirementShape(fig)))
		if (longevityBefore.MatchString(prev) || histAfter) && !askIn(text, m[2], m[1]) {
			continue
		}
		if !ok || n > years {
			years, ok = n, true
		}
	}
	return years, ok
}

// rangeShape reports whether a figure match (from its digits) is a range
// ("8-10", "8 to 10"), which company history does not state.
func rangeShape(fig string) bool {
	return strings.ContainsAny(fig, "-–—") || rangeTo.MatchString(fig)
}

// requirementShape reports whether a figure match (from its digits) is a
// minimum or a range ("8+", "8 plus", "8-10", "8 to 10").
func requirementShape(fig string) bool {
	f := strings.ToLower(fig)
	return rangeShape(f) || strings.Contains(f, "+") || strings.Contains(f, "plus")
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
