package pipeline

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Scrape staleness expiry. Browser-scraped postings (pg:*-scrape:*) are folded
// through ReconcilePartial with no absence pass so a partial scrape never
// closes sibling postings on the same host. Without a staleness pass, open
// scraped roles would stay open indefinitely even after the employer closed
// them.
//
// ExpireScrapes runs during scheduled runs and closes open, unmarked,
// unworked-on pg:*-scrape:* postings whose latest sighting exceeds MaxAge
// (default 30 days). It applies the same three clock-skew guards as
// liveness.go (events ahead, unreadable stamps, unwitnessed gaps) so a jumped
// or set-back system clock cannot close fresh scrapes early. A closed scrape
// records DiedFromKey so re-scraping it later revives it cleanly through
// ReconcilePartial's existing "reappeared" flow.

const (
	// DefaultScrapeExpiry is how long an unrefreshed pg:*-scrape:* posting
	// stays open before automatic staleness expiry.
	DefaultScrapeExpiry = 30 * 24 * time.Hour
	// MinScrapeExpiry bounds MaxAge from below.
	MinScrapeExpiry = 24 * time.Hour
	// MaxScrapeExpiry bounds MaxAge from above.
	MaxScrapeExpiry = 365 * 24 * time.Hour
	// ScrapeSeenAtKey stamps the latest sighting of a pg:*-scrape:* posting
	// (RFC 3339, UTC) when refreshed by a re-scrape or preserved across an
	// unwitnessed-gap deferral event.
	ScrapeSeenAtKey = "scrape_seen_at"
)

// ScrapeExpiryOptions tunes ExpireScrapes.
type ScrapeExpiryOptions struct {
	// MaxAge is how old a scrape's latest sighting must be before it expires.
	// Zero means DefaultScrapeExpiry.
	MaxAge time.Duration
	// Protected, when set, names postings the user marked; ExpireScrapes
	// skips them.
	Protected func(posting.Key) bool
	// WorkedOn, when set, names postings the user worked on (marks, labels,
	// manual triage, resumes, cover letters); ExpireScrapes skips them.
	WorkedOn func(posting.Key) bool
}

// ScrapeExpiryReport summarizes one ExpireScrapes pass (counts and clock
// state only; never posting titles, URLs, or personal data).
type ScrapeExpiryReport struct {
	Open         int
	Expired      int
	Deferred     int
	Protected    int
	ClockBehind  bool
	ClockSetBack bool
	ClockAhead   time.Time
}

// resolveSighting returns the latest trusted sighting timestamp of r at now.
// When ScrapeSeenAtKey is non-empty, it is validated strictly with readStamp
// (rejecting malformed, ahead-of-clock, or pre-FirstSeen stamps) and never
// falls back to r.LastEvent. When ScrapeSeenAtKey is empty (legacy pre-fix
// records), it falls back to r.LastEvent, then r.FirstSeen, and (when
// allowPostingSeenAt is true) r.Posting.SeenAt, rejecting zero timestamps and
// timestamps more than MaxStampAhead past now.
func resolveSighting(r ledger.Record, now time.Time, allowPostingSeenAt bool) (time.Time, bool) {
	if r.Annotations[ScrapeSeenAtKey] != "" {
		return readStamp(r, ScrapeSeenAtKey, now)
	}
	t := r.LastEvent
	if t.IsZero() {
		t = r.FirstSeen
	}
	if t.IsZero() && allowPostingSeenAt {
		t = r.Posting.SeenAt
	}
	if t.IsZero() || t.After(now.Add(MaxStampAhead)) {
		return time.Time{}, false
	}
	return t, true
}

// scrapeSighting returns the latest trusted sighting timestamp of r at now for
// scrape staleness expiry (falling back to r.LastEvent then r.FirstSeen on
// legacy records without ScrapeSeenAtKey).
func scrapeSighting(r ledger.Record, now time.Time) (time.Time, bool) {
	return resolveSighting(r, now, false)
}

// scrapeClockEvidence checks the ledger's history for evidence that now is
// behind the real clock, matching liveness.go's clockEvidence:
//   - at least ClockQuorum records anywhere with LastEvent in (now+MaxStampAhead, now+ClockWindow], OR
//   - any scrape record with LastEvent in (now+MaxStampAhead, now+ClockWindow], OR
//   - at least ClockQuorum scrape records with LastEvent in (now+ClockWindow, now+SetBackCap].
func scrapeClockEvidence(all []ledger.Record, now time.Time) clockEvidence {
	lo, hi, capHi := now.Add(MaxStampAhead), now.Add(ClockWindow), now.Add(SetBackCap)
	events := make([]time.Time, 0, len(all))
	for _, r := range all {
		if !r.LastEvent.IsZero() {
			events = append(events, r.LastEvent)
		}
	}
	slices.SortFunc(events, time.Time.Compare)
	i := sort.Search(len(events), func(i int) bool { return events[i].After(lo) })
	if i == len(events) {
		return clockEvidence{}
	}
	var c clockEvidence
	if j := sort.Search(len(events), func(j int) bool { return events[j].After(hi) }); j-i >= ClockQuorum {
		c = clockEvidence{behind: true, ahead: events[j-1]}
	}
	var far int
	var farNewest time.Time
	for _, r := range all {
		if !posting.IsScrapeKey(r.Key) {
			continue
		}
		t := r.LastEvent
		switch {
		case t.After(lo) && !t.After(hi):
			if t.After(c.ahead) {
				c = clockEvidence{behind: true, ahead: t}
			}
		case t.After(hi) && !t.After(capHi):
			far++
			if t.After(farNewest) {
				farNewest = t
			}
		}
	}
	if far >= ClockQuorum && !c.behind {
		c = clockEvidence{behind: true, ahead: farNewest, setBack: true}
	} else if far >= ClockQuorum && farNewest.After(c.ahead) {
		c.ahead = farNewest
	}
	return c
}

// ExpireScrapes scans open pg:*-scrape:* postings in l and marks unrefreshed,
// unmarked, unworked-on ones Dead once their latest sighting exceeds MaxAge.
// Watched boards and non-scrape postings are never touched.
func ExpireScrapes(ctx context.Context, l ledger.Ledger, now time.Time, opt ScrapeExpiryOptions) (ScrapeExpiryReport, error) {
	var rep ScrapeExpiryReport
	maxAge := opt.MaxAge
	if maxAge == 0 {
		maxAge = DefaultScrapeExpiry
	}
	if maxAge < MinScrapeExpiry || maxAge > MaxScrapeExpiry {
		return rep, fmt.Errorf("scrape expiry max age %s must be within %s..%s", maxAge, MinScrapeExpiry, MaxScrapeExpiry)
	}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	all := l.All()
	var open []ledger.Record
	for _, r := range all {
		if !closed(r.Status) && posting.IsScrapeKey(r.Key) {
			open = append(open, r)
		}
	}
	rep.Open = len(open)
	if len(open) == 0 {
		return rep, nil
	}
	if clock := scrapeClockEvidence(all, now); clock.behind {
		rep.ClockBehind, rep.ClockSetBack, rep.ClockAhead = true, clock.setBack, clock.ahead
		return rep, nil
	}

	var evs []ledger.Event
	var expired, deferred int
	for _, r := range open {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		seenAt, ok := scrapeSighting(r, now)
		if !ok {
			continue // unreadable or future sighting stamp: never expire early
		}
		if now.Before(seenAt.Add(maxAge)) {
			continue // still fresh
		}
		if (opt.Protected != nil && opt.Protected(r.Key)) || (opt.WorkedOn != nil && opt.WorkedOn(r.Key)) {
			rep.Protected++
			continue
		}
		// Unwitnessed gap guard (liveness.go): if more than ClockWindow has
		// elapsed since the posting's last ledger event, hold one more read so
		// a sudden forward clock jump cannot close fresh scrapes in one pass.
		gap := now.Sub(r.LastEvent)
		if !r.LastEvent.IsZero() && gap > ClockWindow {
			evs = append(evs, ledger.Event{
				V:           ledger.SchemaVersion,
				At:          now,
				Key:         r.Key,
				Status:      r.Status,
				Annotations: map[string]string{ScrapeSeenAtKey: stampOf(seenAt)},
				Reason: fmt.Sprintf("scrape unrefreshed for %s, held one more read: %s since its last event is more than the %s the rule takes on trust",
					formatDays(maxAge), gap.Round(time.Hour), ClockWindow),
			})
			deferred++
			continue
		}
		ann := clearMissMarks(map[string]string{
			DiedFromKey:          string(r.Status),
			ledger.MissedRunsKey: "0",
			ScrapeSeenAtKey:      "",
		})
		evs = append(evs, ledger.Event{
			V:           ledger.SchemaVersion,
			At:          now,
			Key:         r.Key,
			Status:      posting.Dead,
			Annotations: ann,
			Reason:      fmt.Sprintf("scrape unrefreshed for %s", formatDays(maxAge)),
		})
		expired++
	}
	if len(evs) == 0 {
		return rep, nil
	}
	if _, err := appendBatched(ctx, l, evs); err != nil {
		return rep, err
	}
	rep.Expired = expired
	rep.Deferred = deferred
	return rep, nil
}

func formatDays(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		days := int(d / (24 * time.Hour))
		if days == 1 {
			return "1 day"
		}
		return fmt.Sprintf("%d days", days)
	}
	return d.String()
}
