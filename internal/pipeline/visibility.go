package pipeline

import (
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// DefaultPartialFreshnessTTL is how long a partial-ingest posting (one folded
// via ReconcilePartial / posting.Page that is not on a watched board) stays
// active for advancement and digest surfacing without a new sighting.
const DefaultPartialFreshnessTTL = 14 * 24 * time.Hour

// DefaultMaxAge is the default age cap (30 days) for new roles in the digest
// and for advancing postings in the daily pipeline.
const DefaultMaxAge = 30 * 24 * time.Hour

// VisibilityReason explains why a record failed active-surface visibility.
// Empty means the record is active and verified for surfacing and advancement.
type VisibilityReason string

const (
	// VisibleOK means the record passes all visibility checks.
	VisibleOK VisibilityReason = ""
	// VisibilityAbsent means the record missed one or more board listings
	// (MissedRuns > 0) without a mass-absence hold.
	VisibilityAbsent VisibilityReason = "absent"
	// VisibilityHeld means the record carries an active mass-absence or
	// unreadable-row hold (MassMissedSinceKey != "").
	VisibilityHeld VisibilityReason = "held"
	// VisibilityBoardStale means the record's board has gone too long without a
	// good read (present in VisibilityOptions.StaleBoards).
	VisibilityBoardStale VisibilityReason = "board_stale"
	// VisibilityPartialStale means a partial-ingest record has gone past
	// PartialFreshnessTTL without a new sighting.
	VisibilityPartialStale VisibilityReason = "partial_stale"
)

// VisibilityOptions carries the read-only context SurfaceVisibility needs.
type VisibilityOptions struct {
	// Now is the reference timestamp for partial-ingest freshness checks.
	// Zero disables time-based partial freshness checks (fail-safe).
	Now time.Time
	// StaleBoards is the complete set of stale board key prefixes
	// (sources.Board.KeyPrefix, no display truncation).
	StaleBoards map[string]bool
	// WatchedBoards is the set of watched board key prefixes. A posting.Page
	// record on a watched board is reconciled via full listings rather than
	// partial-ingest, so PartialFreshnessTTL does not apply to it.
	WatchedBoards map[string]bool
	// PartialFreshnessTTL bounds how long a partial-ingest record stays active
	// without a new sighting. Zero means DefaultPartialFreshnessTTL; negative
	// disables the partial freshness check.
	PartialFreshnessTTL time.Duration
	// AbsentDropped is the set of dropped posting keys whose board's clean full
	// listings have omitted them across their hold window (DroppedLiveness).
	// SurfaceVisibility returns VisibilityAbsent for a Dropped record in this set.
	AbsentDropped map[posting.Key]bool
}

// BoardPrefix extracts the board key prefix (matching sources.Board.KeyPrefix)
// from a canonical posting key, or "" for fallback/malformed keys.
//
// Workday (wd:{tenant}:{site}:{id}) and Oracle HCM (oc:{tenant}:{site}:{id})
// use three prefix segments; every other board ATS (including Himalayas
// hm:himalayas:{company}:{job}) uses two segments (ats:{token}:).
func BoardPrefix(k posting.Key) string {
	s := string(k)
	ats := k.ATS()
	if ats == "" || ats == posting.Other {
		return ""
	}
	wantColons := 2
	if ats == posting.Workday || ats == posting.OracleHCM {
		wantColons = 3
	}
	seen := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ':' {
			seen++
			if seen == wantColons {
				return strings.ToLower(s[:i+1])
			}
		}
	}
	return ""
}

// WatchedPrefixSet returns the set of board key prefixes for boards.
func WatchedPrefixSet(boards []sources.Board) map[string]bool {
	if len(boards) == 0 {
		return nil
	}
	out := make(map[string]bool, len(boards))
	for _, b := range boards {
		if p := b.KeyPrefix(); p != "" {
			out[p] = true
		}
	}
	return out
}

// isPartialIngest reports whether r came from a partial-ingest source
// (ReconcilePartial / posting.Page not on a watched board, or posting.Other).
func isPartialIngest(r ledger.Record, watched map[string]bool) bool {
	ats := r.Key.ATS()
	if ats == "" {
		ats = r.Posting.ATS
	}
	if ats == posting.Other {
		return true
	}
	if ats != posting.Page {
		return false
	}
	if len(watched) > 0 {
		if p := BoardPrefix(r.Key); p != "" && watched[p] {
			return false
		}
	}
	return true
}

// lastSightingOf returns the best available trusted sighting timestamp for r
// at now. It shares scrapeSighting's validation rules so r.LastSeenAt (and
// legacy ScrapeSeenAtKey) take precedence over r.LastEvent and unreadable,
// pre-FirstSeen, or future stamps fail safe.
func lastSightingOf(r ledger.Record, now time.Time) (time.Time, bool) {
	if seen, ok := scrapeSighting(r, now); ok {
		return seen, true
	}
	if !r.LastSeenAt.IsZero() || r.Annotations[ScrapeSeenAtKey] != "" || !r.LastEvent.IsZero() || !r.FirstSeen.IsZero() {
		return time.Time{}, false
	}
	if t := r.Posting.SeenAt; !t.IsZero() && !t.After(now.Add(MaxStampAhead)) {
		return t, true
	}
	return time.Time{}, false
}

// SurfaceVisibility checks whether r is currently verified as active for
// advancement and digest surfacing, without mutating r or the ledger.
// It returns VisibleOK when active, or the primary reason it is paused.
func SurfaceVisibility(r ledger.Record, opts VisibilityOptions) VisibilityReason {
	if r.Annotations[MassMissedSinceKey] != "" {
		return VisibilityHeld
	}
	if r.MissedRuns > 0 {
		return VisibilityAbsent
	}
	if r.Status == posting.Dropped && len(opts.AbsentDropped) > 0 && opts.AbsentDropped[r.Key] {
		return VisibilityAbsent
	}
	if len(opts.StaleBoards) > 0 {
		if p := BoardPrefix(r.Key); p != "" && opts.StaleBoards[p] {
			return VisibilityBoardStale
		}
	}
	if !opts.Now.IsZero() && opts.PartialFreshnessTTL >= 0 && isPartialIngest(r, opts.WatchedBoards) {
		ttl := opts.PartialFreshnessTTL
		if ttl == 0 {
			ttl = DefaultPartialFreshnessTTL
		}
		if seen, ok := lastSightingOf(r, opts.Now); ok && !seen.After(opts.Now) && opts.Now.Sub(seen) > ttl {
			return VisibilityPartialStale
		}
	}
	return VisibleOK
}

// IsActiveForSurface reports whether r is currently verified as active for
// pipeline advancement and digest surfacing. It never mutates r or the ledger.
func IsActiveForSurface(r ledger.Record, opts VisibilityOptions) bool {
	return SurfaceVisibility(r, opts) == VisibleOK
}

// PostingTooOld reports whether r is older than maxAge at now, measured from
// the date ranking reads (jobinsight.FreshAge: a plausible PostedAt, never
// later than FirstSeen, else FirstSeen), so a placeholder PostedAt (1970) or a
// board's refreshed PostedAt on an old repost cannot move a posting's age.
// Zero maxAge uses DefaultMaxAge; negative maxAge disables the check. A zero
// now or a zero or future reference timestamp fails safe and returns false.
func PostingTooOld(r ledger.Record, now time.Time, maxAge time.Duration) bool {
	if maxAge < 0 || now.IsZero() {
		return false
	}
	if maxAge == 0 {
		maxAge = DefaultMaxAge
	}
	// No board first crawl is passed: only the date is read here, not whether
	// the age is known.
	ref, _, _ := jobinsight.FreshAge(r.Posting.PostedAt, r.FirstSeen, time.Time{}, now)
	if ref.IsZero() || ref.After(now) {
		return false
	}
	return now.Sub(ref) > maxAge
}

// NewRoleTooOld is PostingTooOld for a new or advancing role, except that an
// undated posting (aged from FirstSeen) from an AgeNeutral employer is never
// too old.
func NewRoleTooOld(r ledger.Record, now time.Time, maxAge time.Duration, ageNeutral map[string]bool) bool {
	if len(ageNeutral) > 0 {
		if _, src := jobinsight.Fresh(r.Posting.PostedAt, r.FirstSeen, now); src == jobinsight.FromSeen && ageNeutral[strings.ToLower(strings.TrimSpace(r.Posting.Company))] {
			return false
		}
	}
	return PostingTooOld(r, now, maxAge)
}
