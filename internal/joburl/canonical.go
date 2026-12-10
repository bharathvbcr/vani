package joburl

import (
	"strings"
)

// MinIDDigits is how many ASCII digits a path segment needs on a generic host
// to count as a job posting identifier. A segment such as "v2", "web3", or
// "12" names a site section or page rather than a posting.
const MinIDDigits = 3

// Canonical holds the normalised and folded forms of one posting or page URL
// so callers (reconciliation, cross-board clustering, and `vani jobs find`)
// share one canonicalisation rule:
//
//   - Norm is the literal Normalize output (scheme, host, path, kept IDParams);
//   - Base is ApplyBase(Norm) when IsApply is true, else Norm;
//   - Workday is WorkdayPosting(Norm) when IsWorkday is true;
//   - Key is the scheme-folded (http -> https) canonical posting key (Workday
//     when IsWorkday, else Base) when the URL names a specific posting; empty
//     for careers homepages or other non-posting URLs.
type Canonical struct {
	Norm      string
	Base      string
	IsApply   bool
	Workday   string
	IsWorkday bool
	Key       string
}

// ParseCanonical normalises raw and derives its folded forms and canonical
// posting key. It returns an ErrInvalid-wrapping error when raw is not a
// usable http(s) URL.
func ParseCanonical(raw string) (Canonical, error) {
	norm, err := Normalize(raw)
	if err != nil {
		return Canonical{}, err
	}
	return CanonicalFromNormalized(norm), nil
}

// CanonicalFromNormalized derives the folded forms and canonical posting key
// from a URL already returned by Normalize.
func CanonicalFromNormalized(norm string) Canonical {
	c := Canonical{Norm: norm, Base: norm}
	if base, ok := ApplyBase(norm); ok {
		c.Base, c.IsApply = base, true
	}
	if wd, ok := WorkdayPosting(norm); ok {
		c.Workday, c.IsWorkday = wd, true
	}
	target := c.Base
	if c.IsWorkday {
		target = c.Workday
	}
	folded := foldHTTPS(target)
	if hasPostingID(folded, c.IsWorkday) {
		c.Key = folded
	}
	return c
}

// CanonicalKey returns the scheme-folded canonical posting key for raw, and
// whether raw parses to a URL that names a specific posting.
func CanonicalKey(raw string) (string, bool) {
	c, err := ParseCanonical(raw)
	if err != nil || c.Key == "" {
		return "", false
	}
	return c.Key, true
}

func foldHTTPS(norm string) string {
	if rest, ok := strings.CutPrefix(norm, "http://"); ok {
		return "https://" + rest
	}
	return norm
}

// hasPostingID reports whether a scheme-folded, apply-base/workday-folded URL
// names a specific posting rather than a careers homepage or site section.
func hasPostingID(u string, isWorkday bool) bool {
	if isWorkday {
		return true
	}
	rest, query, _ := strings.Cut(u, "?")
	if query != "" {
		return true // Normalize keeps only validated IDParams (gh_jid, req_id, ...)
	}
	_, afterScheme, ok := strings.Cut(rest, "://")
	if !ok {
		return false
	}
	hostPort, p, _ := strings.Cut(afterScheme, "/")
	if p == "" {
		return false
	}
	host := stripPort(hostPort)
	segs := nonEmptySegments(p)
	if isKnownATSPosting(host, segs) {
		return true
	}
	for _, seg := range segs {
		if countDigits(seg) >= MinIDDigits {
			return true
		}
	}
	return false
}

// isKnownATSPosting recognises structured posting paths on known ATS hosts
// whose posting IDs may be shorter than MinIDDigits digits (for example
// short numeric Greenhouse IDs or short alphanumeric Lever/Ashby IDs), while
// rejecting bare board homepages and static non-ID pages (zero digits).
func isKnownATSPosting(host string, segs []string) bool {
	switch host {
	case "boards.greenhouse.io":
		return len(segs) == 3 && segs[1] == "jobs" && idValue.MatchString(segs[2]) && countDigits(segs[2]) >= 1
	case "jobs.lever.co", "jobs.ashbyhq.com":
		return len(segs) == 2 && idValue.MatchString(segs[1]) && countDigits(segs[1]) >= 1
	}
	return false
}

func stripPort(hostPort string) string {
	if strings.HasPrefix(hostPort, "[") {
		if i := strings.IndexByte(hostPort, ']'); i >= 0 {
			return hostPort[:i+1]
		}
		return hostPort
	}
	host, _, _ := strings.Cut(hostPort, ":")
	return host
}

func nonEmptySegments(p string) []string {
	var out []string
	for seg := range strings.SplitSeq(p, "/") {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func countDigits(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			n++
		}
	}
	return n
}
