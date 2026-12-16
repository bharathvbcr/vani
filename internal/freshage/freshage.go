// Package freshage provides the shared posting-age timestamp validation rules
// used by both ranking (internal/jobinsight) and active-surface visibility
// (internal/pipeline) without coupling the two packages.
package freshage

import (
	"strings"
	"time"
)

// Source says which date Fresh used.
type Source string

const (
	// FromPosted is the board's own posted date.
	FromPosted Source = "posted"
	// FromSeen is when Vani first saw the posting: an upper bound on its age
	// for boards that give no posted date (or a date that cannot be right).
	FromSeen Source = "seen"
)

// clockSkew is how far in the future a board's posted date may be before it is
// treated as wrong (time zones, a board stamping the end of the day).
const clockSkew = 36 * time.Hour

// earliest is the oldest posted date believed; anything earlier is a
// placeholder (Go's zero time, Unix 0, 1900-01-01).
var earliest = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// Fresh returns the date a posting's age is measured from. The board's posted
// date wins when it is plausible: after 2000, not later than firstSeen (plus
// clock skew) and not in the future. Otherwise the first-seen date is used,
// and with neither the zero time and FromSeen.
func Fresh(posted, firstSeen, now time.Time) (time.Time, Source) {
	limit := now
	if !firstSeen.IsZero() && firstSeen.Before(limit) {
		limit = firstSeen
	}
	if !posted.IsZero() && posted.After(earliest) && !posted.After(limit.Add(clockSkew)) {
		return posted, FromPosted
	}
	return firstSeen, FromSeen
}

// FreshAge is the one rule for a posting's freshness date and whether its age
// is known. boardFirstCrawl is the earliest first-seen among the posting's
// board's records: the pipeline stamps every posting a board lists in one
// Reconcile call with the same instant, so a posting first seen at exactly that
// instant was listed in the board's first crawl and may be arbitrarily old.
//
//   - A plausible posted date (see Fresh) is known, and is never later than
//     firstSeen: a posting cannot look fresher than when Vani saw it.
//   - Otherwise a firstSeen after the board's first crawl is known: the posting
//     was put up at most one run before Vani saw it.
//   - Otherwise (listed in the first crawl, undated, or nothing at all) the age
//     is unknown; at is firstSeen, which may be the zero time.
func FreshAge(posted, firstSeen, boardFirstCrawl, now time.Time) (at time.Time, src Source, known bool) {
	if p, s := Fresh(posted, firstSeen, now); s == FromPosted {
		if !firstSeen.IsZero() && p.After(firstSeen) {
			p = firstSeen
		}
		return p, FromPosted, true
	}
	if !firstSeen.IsZero() && !firstSeen.Equal(boardFirstCrawl) {
		return firstSeen, FromSeen, true
	}
	return firstSeen, FromSeen, false
}

// CompanyKey normalizes an employer name for age-neutral lookup.
func CompanyKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}
