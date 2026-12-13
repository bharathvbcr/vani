package joburl

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/bharathvbcr/Vani/internal/sources"
)

var workdayLocale = regexp.MustCompile(`^[a-z]{2}-[A-Z]{2}$`)

// WorkdayPosting folds a normalised Workday posting URL to one key per posting
// across its routes: [xx-XX/]site/(job|details)/…/slug[/apply/…][?id=…] on a
// *.myworkdayjobs.com host becomes scheme://host/site/job/[idSegs/]slug[?id=…];
// on the shared wd{N}.myworkdaysite.com host (sources.WorkdaySiteHost) the site
// is recruiting/{tenant}/{site}. The locale, plain location segment(s) and the
// application tail are dropped; intermediate segments that carry a requisition
// ID, the final posting slug before an "apply" segment, and any job-naming
// query string preserved by Normalize are kept. ok is false for any other URL
// and for Workday paths that name no posting (/site, /site/login,
// /site/job/apply), which keep their literal form.
//
// It is a second comparison for `vani jobs find`, not part of Normalize:
// Normalize's output is the URL the reply reports and stays literal.
// postingKey in extension/src/applied.ts (and ResumePageKey.postingKey in
// macos/Sources/VaniApplyKit/ResumePageKey.swift) is the same fold for the
// per-job resume key.
func WorkdayPosting(norm string) (string, bool) {
	rest, query, _ := strings.Cut(norm, "?")
	scheme, afterScheme, ok := strings.Cut(rest, "://")
	if !ok {
		return "", false
	}
	host, p, _ := strings.Cut(afterScheme, "/")
	name, err := url.Parse(scheme + "://" + host)
	if err != nil {
		return "", false
	}
	shared := sources.WorkdaySiteHost(name.Hostname())
	if !shared && !strings.HasSuffix(name.Hostname(), ".myworkdayjobs.com") {
		return "", false
	}
	var segs []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			segs = append(segs, canonicalSegment(s))
		}
	}
	if len(segs) > 0 && workdayLocale.MatchString(segs[0]) {
		segs = segs[1:]
	}
	// The shared host's pages carry the tenant too: recruiting/{tenant}/{site}.
	site := 1
	if shared {
		if len(segs) < 3 || segs[0] != "recruiting" {
			return "", false
		}
		site = 3
	}
	if len(segs) < site+2 || (segs[site] != "job" && segs[site] != "details") {
		return "", false
	}
	posting := segs[site+1:]
	for i, s := range posting {
		if strings.EqualFold(s, "apply") {
			posting = posting[:i]
			break
		}
	}
	if len(posting) == 0 {
		return "", false
	}
	var kept []string
	for _, s := range posting[:len(posting)-1] {
		if workdaySegmentIsID(s) {
			kept = append(kept, s)
		}
	}
	kept = append(kept, posting[len(posting)-1])
	out := scheme + "://" + host + "/" + strings.Join(segs[:site], "/") + "/job/" + strings.Join(kept, "/")
	if query != "" {
		out += "?" + query
	}
	return out, true
}

// WorkdayLegacyPosting computes the pre-#366 Workday posting key (no intermediate
// ID segments, no job-naming query, keeping path escapes as written):
// scheme://host/site/job/slug (or scheme://host/recruiting/tenant/site/job/slug
// on wd{N}.myworkdaysite.com). Twin of applied.ts legacyPostingKey and
// ResumePageKey.legacyPostingKey; vectors: legacy_posting_cases in
// extension/test/vectors/joburl.json.
func WorkdayLegacyPosting(norm string) (string, bool) {
	base, slug, ok := workdayLegacyParts(norm, false)
	if !ok {
		return "", false
	}
	return base + "/" + slug, true
}

// WorkdayLegacyMatchKey computes a canonicalized, percent-decoded comparison key
// for a Workday posting's legacy key (scheme://host/site/job/decodedSlug) so
// legacy keys saved with raw escapes (Engineer%2DII) or pre-44a2e9fb Swift
// percent-decoded paths (Engineer-II) match the same ledger posting(s).
func WorkdayLegacyMatchKey(norm string) (string, bool) {
	base, slug, ok := workdayLegacyParts(norm, true)
	if !ok {
		return "", false
	}
	if decoded, err := url.PathUnescape(slug); err == nil {
		slug = decoded
	}
	return base + "/" + slug, true
}

func workdayLegacyParts(norm string, canonical bool) (base, slug string, ok bool) {
	rest, _, _ := strings.Cut(norm, "?")
	scheme, afterScheme, found := strings.Cut(rest, "://")
	if !found {
		return "", "", false
	}
	host, p, _ := strings.Cut(afterScheme, "/")
	name, err := url.Parse(scheme + "://" + host)
	if err != nil {
		return "", "", false
	}
	shared := sources.WorkdaySiteHost(name.Hostname())
	if !shared && !strings.HasSuffix(name.Hostname(), ".myworkdayjobs.com") {
		return "", "", false
	}
	var segs []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			if canonical {
				segs = append(segs, canonicalSegment(s))
			} else {
				segs = append(segs, s)
			}
		}
	}
	if len(segs) > 0 && workdayLocale.MatchString(segs[0]) {
		segs = segs[1:]
	}
	site := 1
	if shared {
		if len(segs) < 3 || segs[0] != "recruiting" {
			return "", "", false
		}
		site = 3
	}
	if len(segs) < site+2 || (segs[site] != "job" && segs[site] != "details") {
		return "", "", false
	}
	posting := segs[site+1:]
	for i, s := range posting {
		if strings.EqualFold(s, "apply") {
			posting = posting[:i]
			break
		}
	}
	if len(posting) == 0 {
		return "", "", false
	}
	return scheme + "://" + host + "/" + strings.Join(segs[:site], "/") + "/job", posting[len(posting)-1], true
}

// canonicalSegment decodes the percent-encoded unreserved characters of one
// escaped path segment (RFC 3986 2.3: ALPHA, DIGIT, "-", ".", "_", "~") and
// upper-cases the hex of every escape it keeps, so JR%2D1001 and JR-1001 are
// one segment to the ID check and to the key, while an encoded "/", "," or "%"
// stays encoded and cannot split or merge segments. Normalize keeps the escapes
// a page used (url.EscapedPath), so two routes of one posting can spell the same
// segment differently. canonicalSegment in extension/src/applied.ts and
// ResumePageKey.canonicalSegment are the same rule.
func canonicalSegment(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			c := unhex(s[i+1])<<4 | unhex(s[i+2])
			if isUnreserved(c) {
				b.WriteByte(c)
			} else {
				b.WriteByte('%')
				b.WriteString(strings.ToUpper(s[i+1 : i+3]))
			}
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func unhex(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

func isUnreserved(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' || c == '~'
}

// workdayGeoPostalPrefixes are two-letter US state/DC and common 5-digit-postal
// ISO country codes. A segment shaped like "<CODE>-<5 digits>" or
// "<CODE>-<5 digits>-<4 digits>" (e.g. TX-78701, CA-94105-1234, DE-10115) is a
// location postal token, not a requisition ID.
var workdayGeoPostalPrefixes = map[string]bool{
	"AL": true, "AK": true, "AZ": true, "AR": true, "CA": true, "CO": true,
	"CT": true, "DE": true, "DC": true, "FL": true, "GA": true, "HI": true,
	"ID": true, "IL": true, "IN": true, "IA": true, "KS": true, "KY": true,
	"LA": true, "ME": true, "MD": true, "MA": true, "MI": true, "MN": true,
	"MS": true, "MO": true, "MT": true, "NE": true, "NV": true, "NH": true,
	"NJ": true, "NM": true, "NY": true, "NC": true, "ND": true, "OH": true,
	"OK": true, "OR": true, "PA": true, "RI": true, "SC": true, "SD": true,
	"TN": true, "TX": true, "UT": true, "VT": true, "VA": true, "WA": true,
	"WV": true, "WI": true, "WY": true, "PR": true,
	"US": true, "FR": true, "IT": true, "ES": true, "SE": true, "FI": true,
	"PL": true, "MX": true, "BR": true, "KR": true, "TH": true, "MY": true,
	"PK": true, "UA": true, "TR": true, "GR": true, "HR": true, "EE": true,
	"LT": true, "SK": true, "CZ": true, "TW": true,
}

// workdaySegmentIsID reports whether an intermediate Workday path segment
// (between /job or /details and the final slug) carries a requisition or
// posting identifier, while excluding location tokens (city names, state/country
// codes, postal codes, percent-encoded addresses). Runs in O(len(seg)) with no
// regex backtracking.
func workdaySegmentIsID(seg string) bool {
	n := len(seg)
	if n < 4 || n > 64 {
		return false
	}
	// Standard 36-char hyphenated hex UUID (8-4-4-4-12) with at least one digit.
	if n == 36 && seg[8] == '-' && seg[13] == '-' && seg[18] == '-' && seg[23] == '-' {
		digits := 0
		ok := true
		for i := range n {
			if i == 8 || i == 13 || i == 18 || i == 23 {
				continue
			}
			c := seg[i]
			switch {
			case c >= '0' && c <= '9':
				digits++
			case (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F'):
			default:
				ok = false
			}
		}
		if ok && digits > 0 {
			return true
		}
	}
	// Pure digits: require at least 6 digits so 4- and 5-digit postal codes are excluded.
	allDigits := true
	for i := range n {
		if seg[i] < '0' || seg[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return n >= 6
	}
	// Prefixed requisition ID: [A-Z]{1,4}([-_][0-9]{2,}|[0-9]{3,})([-_][0-9]{1,6})?
	i := 0
	for i < n && seg[i] >= 'A' && seg[i] <= 'Z' {
		i++
	}
	if i < 1 || i > 4 || i == n {
		return false
	}
	prefix := seg[:i]
	sep := byte(0)
	if seg[i] == '-' || seg[i] == '_' {
		sep = seg[i]
		i++
	}
	d1Start := i
	for i < n && seg[i] >= '0' && seg[i] <= '9' {
		i++
	}
	d1 := i - d1Start
	if (sep != 0 && d1 < 2) || (sep == 0 && d1 < 3) {
		return false
	}
	d2 := 0
	sep2 := byte(0)
	if i < n {
		if seg[i] != '-' && seg[i] != '_' {
			return false
		}
		sep2 = seg[i]
		i++
		d2Start := i
		for i < n && seg[i] >= '0' && seg[i] <= '9' {
			i++
		}
		d2 = i - d2Start
		if d2 < 1 || d2 > 6 || i != n {
			return false
		}
	}
	// Exclude "<state/country>-<5-digit postal>" and "<state/country>-<5>-<4>" ZIP+4 tokens.
	if len(prefix) == 2 && sep == '-' && d1 == 5 && (d2 == 0 || (sep2 == '-' && d2 == 4)) && workdayGeoPostalPrefixes[prefix] {
		return false
	}
	return true
}
