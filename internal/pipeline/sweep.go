package pipeline

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	// DefaultPartialTTL is how long an unrefreshed partial-ingest posting
	// (ReconcilePartial, such as drainInbox) stays open before expiring to Dead.
	DefaultPartialTTL = 21 * 24 * time.Hour
	// MinPartialTTL and MaxPartialTTL bound the partial-ingest TTL setting.
	MinPartialTTL = 24 * time.Hour
	MaxPartialTTL = 365 * 24 * time.Hour
	// StaleBoardHoldReason is HeldReasonKey's value when a posting is held by
	// the post-crawl staleness sweep.
	StaleBoardHoldReason = "stale_board"
)

// StaleHoldReport counts what HoldStaleBoards did.
type StaleHoldReport struct {
	Boards int // distinct stale board prefixes that held at least one posting
	Held   int // postings transitioned from an active status to posting.Held
}

// HoldStaleBoards transitions open, non-Held postings under prefixes to
// posting.Held, storing their prior status in HeldFromKey and StaleBoardHoldReason
// in HeldReasonKey. It is idempotent: postings already Held (or closed) emit no
// event. Invalid prefixes (blank or posting.Other) are ignored so a malformed
// prefix can never match the whole ledger. Postings with FirstSeen more than
// MaxStampAhead past now (clock-skewed) are left untouched.
func HoldStaleBoards(ctx context.Context, l ledger.Ledger, prefixes []string, now time.Time) (StaleHoldReport, error) {
	var rep StaleHoldReport
	if len(prefixes) == 0 {
		return rep, nil
	}
	valid := make([]string, 0, len(prefixes))
	seenPrefix := map[string]bool{}
	for _, p := range prefixes {
		if seenPrefix[p] || validRemovedPrefix(p) != nil {
			continue
		}
		seenPrefix[p] = true
		valid = append(valid, p)
	}
	if len(valid) == 0 {
		return rep, nil
	}

	recs := l.All()
	cut := now.Add(MaxStampAhead)
	boardsHit := map[string]bool{}
	var evs []ledger.Event
	for _, r := range recs {
		if closed(r.Status) || r.Status == posting.Held {
			continue
		}
		if r.FirstSeen.After(cut) {
			continue
		}
		for _, p := range valid {
			if strings.HasPrefix(string(r.Key), p) {
				boardsHit[p] = true
				evs = append(evs, ledger.Event{
					V:      ledger.SchemaVersion,
					At:     now,
					Key:    r.Key,
					Status: posting.Held,
					Annotations: map[string]string{
						HeldFromKey:   string(r.Status),
						HeldReasonKey: StaleBoardHoldReason,
					},
					Reason: "board stale (no good read)",
				})
				break
			}
		}
	}
	if len(evs) == 0 {
		return rep, nil
	}
	n, err := appendBatched(ctx, l, evs)
	rep.Held = n
	if n > 0 {
		rep.Boards = len(boardsHit)
	}
	return rep, err
}

// PartialExpiryReport counts what ExpirePartialIngests did.
type PartialExpiryReport struct {
	Expired     int
	ClockBehind bool
	ClockAhead  time.Time
}

// ExpirePartialIngests transitions unrefreshed partial-ingest postings
// (posting.Page records not covered by any watched board) whose last sighting
// is at least ttl old to posting.Dead, storing their original status in
// DiedFromKey so re-ingesting restores them and letting ledger eviction drop
// their description from memory.
//
// Clock-skew safety:
//   - If at least ClockQuorum records anywhere in the ledger carry LastEvent
//     between now+MaxStampAhead and now+ClockWindow (a clock set back), the
//     sweep freezes and expires nothing (ClockBehind: true).
//   - A record whose last sighting timestamp is zero or ahead of now is skipped.
//   - A non-positive ttl expires nothing.
func ExpirePartialIngests(ctx context.Context, l ledger.Ledger, watched func(posting.Key) bool, ttl time.Duration, now time.Time) (PartialExpiryReport, error) {
	var rep PartialExpiryReport
	if ttl <= 0 {
		return rep, nil
	}
	recs := l.All()
	if behind, ahead := globalClockBehind(recs, now); behind {
		rep.ClockBehind, rep.ClockAhead = true, ahead
		return rep, nil
	}

	var evs []ledger.Event
	days := int(ttl / (24 * time.Hour))
	reason := fmt.Sprintf("partial ingest expired after %s without re-sighting", ttl)
	if days > 0 && ttl == time.Duration(days)*24*time.Hour {
		reason = fmt.Sprintf("partial ingest expired (%dd TTL)", days)
	}
	for _, r := range recs {
		if closed(r.Status) || r.Key.ATS() != posting.Page {
			continue
		}
		if watched != nil && watched(r.Key) {
			continue
		}
		sighting := partialSightingTime(r, now)
		if sighting.IsZero() || sighting.After(now) {
			continue
		}
		if now.Sub(sighting) < ttl {
			continue
		}
		ann := clearMissMarks(map[string]string{
			DiedFromKey:          string(originalStatus(r)),
			ledger.MissedRunsKey: "0",
		})
		evs = append(evs, ledger.Event{
			V:           ledger.SchemaVersion,
			At:          now,
			Key:         r.Key,
			Status:      posting.Dead,
			Annotations: ann,
			Reason:      reason,
		})
	}
	if len(evs) == 0 {
		return rep, nil
	}
	n, err := appendBatched(ctx, l, evs)
	rep.Expired = n
	return rep, err
}

// partialSightingTime returns when a partial-ingest record was last sighted:
// LastSightedKey if valid, else Posting.SeenAt, else FirstSeen. Returns zero
// if the timestamp is ahead of now+MaxStampAhead (unreadable / clock-skewed).
func partialSightingTime(r ledger.Record, now time.Time) time.Time {
	cut := now.Add(MaxStampAhead)
	if t, ok := readStamp(r, LastSightedKey, now); ok {
		return t
	}
	if !r.Posting.SeenAt.IsZero() {
		if r.Posting.SeenAt.After(cut) {
			return time.Time{}
		}
		return r.Posting.SeenAt
	}
	if !r.FirstSeen.IsZero() && !r.FirstSeen.After(cut) {
		return r.FirstSeen
	}
	return time.Time{}
}

// globalClockBehind reports whether at least ClockQuorum records in recs have
// LastEvent between now+MaxStampAhead and now+ClockWindow, matching
// ledgerIndex.clockEvidence's global quorum guard.
func globalClockBehind(recs []ledger.Record, now time.Time) (bool, time.Time) {
	lo, hi := now.Add(MaxStampAhead), now.Add(ClockWindow)
	var ahead []time.Time
	for _, r := range recs {
		if r.LastEvent.After(lo) && !r.LastEvent.After(hi) {
			ahead = append(ahead, r.LastEvent)
		}
	}
	if len(ahead) < ClockQuorum {
		return false, time.Time{}
	}
	sort.Slice(ahead, func(i, j int) bool { return ahead[i].Before(ahead[j]) })
	return true, ahead[len(ahead)-1]
}
