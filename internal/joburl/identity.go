package joburl

import "strings"

// minIDDigits is how many digits a path segment needs to count as a job id. A
// segment such as "v2" or "web3" names a section of a site, not a posting.
const minIDDigits = 3

// minShortAlnumIDLen is the shortest compact alphanumeric path segment that
// can count as a posting id when it has fewer than minIDDigits digits.
const minShortAlnumIDLen = 6

// Identity reduces a raw posting link to its canonical identity key: the
// normalized URL (tracking parameters, fragment, and default port gone;
// Greenhouse hosts folded) with http read as https, application sub-page tails
// stripped (ApplyBase), and host-specific route folding (WorkdayPosting)
// combined with mandatory posting-ID verification so no folded route can bypass
// ID checks.
//
// On a Workday route only the posting segments count (workdayIdentity): the
// site segment names a board, so a numeric site such as recruiting/acme/1234
// is not an id, and a Workday URL without a posting id returns ("", false).
// ok is false for any link that does not parse or carries no posting id.
func Identity(raw string) (string, bool) {
	n, err := Normalize(raw)
	if err != nil {
		return "", false
	}
	n = "https://" + strings.TrimPrefix(strings.TrimPrefix(n, "https://"), "http://")
	if base, ok := ApplyBase(n); ok {
		n = base
	}
	if !strings.Contains(n, "?") {
		if wd, ok := WorkdayPosting(n); ok {
			return workdayIdentity(n, wd)
		}
	}
	if !carriesID(n) {
		return "", false
	}
	return n, true
}

// workdayIdentity verifies posting-ID presence for a recognised Workday
// posting route: n is the normalized link with no query, wd its WorkdayPosting
// fold. A slug that carries an id gives the folded URL. Otherwise n keeps its
// literal form only when one of its posting segments (those after the job or
// details segment that follows the site) carries an id; the locale, tenant and
// site segments never do, since every posting on the board shares them.
func workdayIdentity(n, wd string) (string, bool) {
	slugAt := strings.LastIndex(wd, "/job/")
	if slugAt < 0 {
		return "", false
	}
	if segmentID(wd[slugAt+len("/job/"):], true) {
		return wd, true
	}
	// wd[:slugAt] is scheme://host/site; n holds the same site path, possibly
	// after a locale segment, followed by job/ or details/.
	_, afterScheme, _ := strings.Cut(wd[:slugAt], "://")
	_, sitePath, _ := strings.Cut(afterScheme, "/")
	_, nAfterScheme, _ := strings.Cut(n, "://")
	_, nPath, _ := strings.Cut(nAfterScheme, "/")
	segs := strings.Split(nPath, "/")
	siteSegs := strings.Split(sitePath, "/")
	for i := 0; i+len(siteSegs) < len(segs); i++ {
		if strings.Join(segs[i:i+len(siteSegs)], "/") != sitePath {
			continue
		}
		if route := segs[i+len(siteSegs)]; route != "job" && route != "details" {
			continue
		}
		for _, seg := range segs[i+len(siteSegs)+1:] {
			if segmentID(seg, true) {
				return n, true
			}
		}
		return "", false
	}
	return "", false
}

// carriesID reports whether a normalized link names one posting.
func carriesID(n string) bool {
	rest, query, _ := strings.Cut(n, "?")
	if query != "" {
		return true // Normalize keeps only job-naming parameters (gh_jid, req_id, ...)
	}
	_, afterScheme, _ := strings.Cut(rest, "://")
	_, path, _ := strings.Cut(afterScheme, "/")
	for k, seg := range strings.Split(path, "/") {
		// A short alphanumeric token counts only below the first path segment:
		// the first names a board, team or company (jobs.ashbyhq.com/Team17 is
		// a board homepage shared by every job it lists).
		if segmentID(seg, k > 0) {
			return true
		}
	}
	return false
}

// segmentID reports whether one path segment is a posting id: at least
// minIDDigits digits, or, when allowShort, a structured short alphanumeric id.
func segmentID(seg string, allowShort bool) bool {
	digits := 0
	for _, r := range seg {
		if r >= '0' && r <= '9' {
			digits++
		}
	}
	return digits >= minIDDigits || allowShort && isShortAlnumID(seg)
}

// isShortAlnumID reports whether seg is a structured short alphanumeric
// posting id with fewer than minIDDigits digits (such as a Workable uppercase
// shortcode, a mixed-case base62/nanoid token, an interleaved alphanumeric id,
// an uppercase prefix-number req id like "JR-12", or a low-digit UUID), while
// rejecting generic path segments such as "v2", "web3", "k8s", "i18n", "12",
// "en-us", "phase2", "base64", or "level-2".
func isShortAlnumID(seg string) bool {
	if len(seg) < 4 {
		return false
	}
	var digits, upper, lower, seps, transitions int
	allHex := true
	lastKind := 0 // 1 = digit, 2 = letter
	for i := range len(seg) {
		c := seg[i]
		switch {
		case c >= '0' && c <= '9':
			digits++
			if lastKind == 2 {
				transitions++
			}
			lastKind = 1
		case c >= 'A' && c <= 'Z':
			upper++
			if c > 'F' {
				allHex = false
			}
			if lastKind == 1 {
				transitions++
			}
			lastKind = 2
		case c >= 'a' && c <= 'z':
			lower++
			if c > 'f' {
				allHex = false
			}
			if lastKind == 1 {
				transitions++
			}
			lastKind = 2
		case c == '-' || c == '_':
			seps++
			if c == '_' {
				allHex = false
			}
		default:
			return false
		}
	}
	letters := upper + lower
	if digits == 0 || letters == 0 {
		return false
	}
	if seps == 0 {
		if len(seg) < minShortAlnumIDLen {
			return false
		}
		// Mixed-case token (base62/nanoid), all-uppercase token (Workable
		// shortcode), or lowercase token with interleaved digits.
		return (upper > 0 && lower > 0) || lower == 0 || (digits >= 2 && transitions >= 2)
	}
	// Low-digit hyphenated hex UUID-like id.
	if allHex && letters+digits >= 16 {
		return true
	}
	// Structured uppercase prefix + separator + at least two digits (e.g. "JR-12", "REQ_42").
	if seps == 1 && lower == 0 && digits >= 2 && upper >= 1 && upper <= 4 {
		sep := strings.IndexAny(seg, "-_")
		if sep == upper && len(seg)-sep-1 == digits {
			return true
		}
	}
	return false
}
