package srcutil

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// Adapters put lines of their own making ahead of a board's description text,
// written by Lead: pay first, then the role line. Each starts with one of
// these prefixes, and SourceText removes them.
const (
	// PayLinePrefix starts every line PayLine writes.
	PayLinePrefix = "Pay range: "
	// CompensationPrefix starts a line carrying a board's free-text pay
	// summary (Ashby's salary or tier summary), written by CompensationLine.
	CompensationPrefix = "Compensation: "
	// RolePrefix starts the line RoleLine writes: the board's structured
	// role facts (employment type, schedule, work site, clearance).
	RolePrefix = "Role: "
)

// Bounds on a role line: a board's flags are a handful of short values.
const (
	maxRoleFlags    = 8
	maxRoleFlagLen  = 80
	maxLeadLinesLen = 1 << 10
)

// RoleLine renders a board's structured role facts as one line, "Role:
// full-time, security clearance", or "" when none is left. Each flag is
// trimmed with its whitespace collapsed; empty, over-long and repeated
// (case-insensitively) flags are dropped, and at most maxRoleFlags are kept.
// The flags are untrusted board text, kept as plain text.
//
// SourceText removes the line, as it does pay lines: the decision model
// still reads it, but starting to write it, or writing it differently, is a
// re-render, not a re-triage. The cost is that a board changing only a role
// field (full-time to temporary) re-renders a stored posting rather than
// re-triaging it; a real change of terms almost always edits the text too.
// The line was in the board text for Eightfold and Amazon until 2026-10-20,
// when the ledger held no postings, so moving it cost no re-triage.
func RoleLine(flags ...string) string {
	var out []string
	for _, f := range flags {
		f = strings.Join(strings.Fields(f), " ")
		if f == "" || len(f) > maxRoleFlagLen || len(out) == maxRoleFlags ||
			slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, f) }) {
			continue
		}
		out = append(out, f)
	}
	if len(out) == 0 {
		return ""
	}
	return RolePrefix + strings.Join(out, ", ")
}

// EmploymentType is a board's employment type in one wording across boards
// ("full-time", "part-time", "temporary", "contract", "internship"), so the
// decision model and the Jobs list see the same word whichever board said
// it. Seen live on 2026-10-20: Jibe's FULL_TIME, PART_TIME, TEMPORARY and
// CONTRACTOR, Workday's "Full time" and "Part time", Eightfold's "Full-Time"
// and Amazon's "full-time". Anything else is returned trimmed, as written.
func EmploymentType(raw string) string {
	k := strings.Map(func(r rune) rune {
		if r == '_' || r == '-' || unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, raw)
	switch k {
	case "fulltime":
		return "full-time"
	case "parttime":
		return "part-time"
	case "temporary", "temp":
		return "temporary"
	case "contractor", "contract":
		return "contract"
	case "intern", "internship":
		return "internship"
	}
	return strings.Join(strings.Fields(raw), " ")
}

// Lead is the synthesized lines that open a description (pay lines first,
// then the role line; empty ones skipped), each on its own line and the run
// ended by a blank line, and room, what is left of MaxDescription for the
// board's text after them. The lines together are capped at
// maxLeadLinesLen bytes, dropping whole lines from the end, so the board's
// text always keeps most of its room and the cap never cuts a lead line.
func Lead(lines ...string) (lead string, room int) {
	var kept []string
	n := 0
	for _, l := range lines {
		if l = strings.TrimSpace(l); l == "" || strings.Contains(l, "\n") {
			continue
		}
		if n+len(l)+1 > maxLeadLinesLen {
			break
		}
		kept = append(kept, l)
		n += len(l) + 1
	}
	if len(kept) == 0 {
		return "", MaxDescription
	}
	lead = strings.Join(kept, "\n") + "\n\n"
	return lead, MaxDescription - len(lead)
}

// CompensationLine renders a board's free-text pay summary as one line, or ""
// for a blank summary.
func CompensationLine(summary string) string {
	if s := strings.Join(strings.Fields(summary), " "); s != "" {
		return CompensationPrefix + s
	}
	return ""
}

// SourceText is desc without the lines an adapter synthesized ahead of the
// board's own text: the leading run of PayLine, CompensationLine and RoleLine
// lines, in any order, and the blank lines among them. Only that leading run
// is removed; such text anywhere after the first board line is the board's
// own and stays. It is what change detection compares, so a posting whose
// board text is unchanged is not re-judged when Vani starts, stops or changes
// rendering pay or role facts. A board whose own text opens with such a line
// loses that line from the comparison too: an edit confined to it is read as
// a re-render.
func SourceText(desc string) string {
	rest := desc
	for rest != "" {
		line, after, _ := strings.Cut(rest, "\n")
		l := strings.TrimSpace(line)
		if l != "" && !strings.HasPrefix(l, PayLinePrefix) && !strings.HasPrefix(l, CompensationPrefix) && !strings.HasPrefix(l, RolePrefix) {
			break
		}
		rest = after
	}
	return rest
}

// SourceTextFor is SourceText(desc), additionally stripping adapter-synthesized
// trailing sections known for ats. For posting.Dice, the adapter appends a
// single-line "\n\nSkills\n<line>" section after the HTML body; SourceTextFor
// strips that trailing section while failing closed on multi-line or empty
// trailing Skills blocks. All other ATSs return SourceText(desc) unchanged.
// Stored Posting.Description is never modified so triage and display consumers
// keep the Skills section.
func SourceTextFor(ats posting.ATS, desc string) string {
	rest := SourceText(desc)
	if ats != posting.Dice {
		return rest
	}
	const marker = "\n\nSkills\n"
	idx := strings.LastIndex(rest, marker)
	if idx < 0 {
		return rest
	}
	tail := rest[idx+len(marker):]
	if strings.TrimSpace(tail) == "" || strings.ContainsAny(tail, "\r\n") {
		return rest
	}
	return rest[:idx]
}

// PayLine renders a board's structured pay range (Lever's salaryRange,
// Ashby's salary component) as one plain line, "Pay range: USD 120000 –
// 150000 per year", that jobinsight.ParsePay reads back. Adapters put it at
// the top of the description, so the description cap never cuts it. It is
// empty when the range is unusable: no three-letter currency, no positive
// finite amount, a bottom above the top, or an amount that overflows when
// scaled. interval is the board's own word; biweekly and semimonthly
// intervals are annualized to "per year" (26x and 24x), and one that names
// no known period is left out (ParsePay then reads a year-sized amount as
// per year).
func PayLine(currency string, lo, hi *float64, interval string) string {
	cur := strings.ToUpper(strings.TrimSpace(currency))
	if len(cur) != 3 || strings.IndexFunc(cur, func(r rune) bool { return r < 'A' || r > 'Z' }) >= 0 {
		return ""
	}
	ok := func(v *float64) bool { return v != nil && *v > 0 && !math.IsInf(*v, 0) && !math.IsNaN(*v) }
	switch {
	case !ok(lo) && !ok(hi):
		return ""
	case !ok(lo):
		lo = hi
	case !ok(hi):
		hi = lo
	}
	if *lo > *hi {
		return ""
	}
	period, scale := payPeriod(interval)
	minVal, maxVal := *lo*scale, *hi*scale
	if math.IsInf(minVal, 0) || math.IsInf(maxVal, 0) {
		return ""
	}
	num := func(v float64) string {
		if !math.IsInf(v*100, 0) {
			v = math.Round(v*100) / 100
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	line := PayLinePrefix + cur + " " + num(minVal)
	if maxVal != minVal {
		line += " – " + num(maxVal)
	}
	if period != "" {
		line += " per " + period
	}
	return line
}

func payPeriod(interval string) (string, float64) {
	tokens := strings.FieldsFunc(strings.ToLower(interval), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	var period string
	scale := 1.0
	record := func(p string, s float64) bool {
		if period != "" && (period != p || scale != s) {
			return false
		}
		period, scale = p, s
		return true
	}
	for i, tok := range tokens {
		prev := ""
		if i > 0 {
			prev = tokens[i-1]
		}
		switch tok {
		case "biweekly", "biweek", "biweeks":
			if prev != "" && isIntervalRejectModifier(prev) {
				return "", 1
			}
			if !record("year", 26) {
				return "", 1
			}
			continue
		case "semimonthly", "semimonth", "semimonths":
			if prev != "" && isIntervalRejectModifier(prev) {
				return "", 1
			}
			if !record("year", 24) {
				return "", 1
			}
			continue
		}
		unit := singlePayUnit(tok)
		if unit == "" {
			continue
		}
		switch {
		case prev == "bi":
			if unit == "week" {
				if !record("year", 26) {
					return "", 1
				}
			} else {
				return "", 1
			}
		case prev == "semi":
			if unit == "month" {
				if !record("year", 24) {
					return "", 1
				}
			} else {
				return "", 1
			}
		case isASCIIUint(prev):
			switch {
			case prev == "1":
				if !record(unit, 1) {
					return "", 1
				}
			case prev == "2" && (tok == "week" || tok == "weeks"):
				if !record("year", 26) {
					return "", 1
				}
			default:
				return "", 1
			}
		case isIntervalRejectModifier(prev):
			return "", 1
		default:
			if !record(unit, 1) {
				return "", 1
			}
		}
	}
	if period == "" {
		return "", 1
	}
	return period, scale
}

func singlePayUnit(tok string) string {
	switch tok {
	case "hour", "hours", "hourly":
		return "hour"
	case "year", "years", "yearly", "annual", "annually":
		return "year"
	case "month", "months", "monthly":
		return "month"
	case "week", "weeks", "weekly":
		return "week"
	case "day", "days", "daily":
		return "day"
	}
	return ""
}

func isASCIIUint(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isIntervalRejectModifier(tok string) bool {
	if isASCIIUint(tok) {
		return tok != "1"
	}
	switch tok {
	case "bi", "semi", "half", "other", "twice", "two", "three", "four", "five", "six":
		return true
	}
	return false
}
