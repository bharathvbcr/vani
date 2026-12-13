package pipeline

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Gone-board expiry. When an ATS board returns srcutil.ErrBoardNotFound,
// listBoards deliberately skips Reconcile so a single transient 404 never
// triggers an immediate mass absence. Without an opt-in expiry pass, however,
// postings on permanently closed or moved boards stay open until the owner
// removes each board manually.
//
// ExpireGoneBoards runs after board health is updated when the owner enables
// liveness.gone_board_expiry_days (MaxAge > 0). For each watched board that has
// stayed confirmed gone past MaxAge, it closes open, unmarked, unworked-on
// postings to Dead. It applies the same clock-skew guards as ExpireScrapes and
// liveness.go (events ahead, future-skewed GoneSince, unwitnessed gaps) so a
// jumped or set-back system clock cannot close postings early. A closed posting
// records DiedFromKey so if the board later recovers, Reconcile revives it
// cleanly through its existing "reappeared" flow.

const (
	// MinGoneBoardExpiry bounds GoneBoardExpiryOptions.MaxAge from below.
	MinGoneBoardExpiry = 24 * time.Hour
	// MaxGoneBoardExpiry bounds GoneBoardExpiryOptions.MaxAge from above.
	MaxGoneBoardExpiry = 365 * 24 * time.Hour
)

// GoneBoard names one watched board confirmed gone since GoneSince with no
// good read since.
type GoneBoard struct {
	// Prefix is sources.Board.KeyPrefix() (e.g. "gh:acme:").
	Prefix string
	// GoneSince is when the board first answered ErrBoardNotFound since LastOK.
	GoneSince time.Time
}

// GoneBoardExpiryOptions tunes ExpireGoneBoards.
type GoneBoardExpiryOptions struct {
	// MaxAge is how long a board must stay gone before its open, unmarked,
	// unworked-on postings expire to Dead. Zero disables automatic expiry.
	// Non-zero must be within MinGoneBoardExpiry..MaxGoneBoardExpiry.
	MaxAge time.Duration
	// Boards lists currently gone watched boards and their GoneSince timestamps.
	Boards []GoneBoard
	// Protected, when set, names postings the user marked; ExpireGoneBoards
	// skips them.
	Protected func(posting.Key) bool
	// WorkedOn, when set, names postings the user worked on (marks, labels,
	// manual triage, resumes, cover letters); ExpireGoneBoards skips them.
	WorkedOn func(posting.Key) bool
}

// GoneBoardExpiryReport summarizes one ExpireGoneBoards pass (counts and clock
// state only; never posting titles, URLs, or personal data).
type GoneBoardExpiryReport struct {
	Boards       int
	Open         int
	Expired      int
	Deferred     int
	Protected    int
	ClockBehind  bool
	ClockSetBack bool
	ClockAhead   time.Time
}

// keyPrefixOf returns the board key prefix ("ats:token:") of k, or "" if k
// does not contain a colon separator.
func keyPrefixOf(k posting.Key) string {
	s := string(k)
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return ""
	}
	return s[:i+1]
}

// goneClockEvidence checks the ledger's history for evidence that now is behind
// the real clock, matching scrapeClockEvidence and liveness.go's clockEvidence:
//   - at least ClockQuorum records anywhere with LastEvent in (now+MaxStampAhead, now+ClockWindow], OR
//   - any record on an eligible gone board with LastEvent in (now+MaxStampAhead, now+ClockWindow], OR
//   - at least ClockQuorum records on eligible gone boards with LastEvent in (now+ClockWindow, now+SetBackCap].
func goneClockEvidence(all []ledger.Record, prefixes map[string]bool, now time.Time) clockEvidence {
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
		if !prefixes[keyPrefixOf(r.Key)] {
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

// ExpireGoneBoards scans open postings on watched boards that have stayed gone
// past opt.MaxAge and marks unmarked, unworked-on ones Dead. When opt.MaxAge is
// zero, automatic expiry is disabled and nothing is modified.
func ExpireGoneBoards(ctx context.Context, l ledger.Ledger, now time.Time, opt GoneBoardExpiryOptions) (GoneBoardExpiryReport, error) {
	var rep GoneBoardExpiryReport
	if opt.MaxAge == 0 {
		return rep, nil
	}
	if opt.MaxAge < MinGoneBoardExpiry || opt.MaxAge > MaxGoneBoardExpiry {
		return rep, fmt.Errorf("gone board expiry max age %s must be within %s..%s", opt.MaxAge, MinGoneBoardExpiry, MaxGoneBoardExpiry)
	}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	if len(opt.Boards) == 0 {
		return rep, nil
	}

	// Deduplicate prefixes conservatively (keep the later GoneSince) and reject
	// future-skewed GoneSince timestamps.
	cut := now.Add(MaxStampAhead)
	goneSince := make(map[string]time.Time, len(opt.Boards))
	for _, b := range opt.Boards {
		if b.Prefix == "" || b.GoneSince.IsZero() || b.GoneSince.After(cut) {
			continue
		}
		if prev, ok := goneSince[b.Prefix]; !ok || b.GoneSince.After(prev) {
			goneSince[b.Prefix] = b.GoneSince
		}
	}
	eligible := make(map[string]bool, len(goneSince))
	for prefix, since := range goneSince {
		if !now.Before(since.Add(opt.MaxAge)) {
			eligible[prefix] = true
		}
	}
	rep.Boards = len(eligible)
	if len(eligible) == 0 {
		return rep, nil
	}

	all := l.All()
	var open []ledger.Record
	for _, r := range all {
		if !closed(r.Status) && eligible[keyPrefixOf(r.Key)] {
			open = append(open, r)
		}
	}
	rep.Open = len(open)
	if len(open) == 0 {
		return rep, nil
	}
	if clock := goneClockEvidence(all, eligible, now); clock.behind {
		rep.ClockBehind, rep.ClockSetBack, rep.ClockAhead = true, clock.setBack, clock.ahead
		return rep, nil
	}

	var evs []ledger.Event
	var expired, deferred int
	for _, r := range open {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		if (opt.Protected != nil && opt.Protected(r.Key)) || (opt.WorkedOn != nil && opt.WorkedOn(r.Key)) {
			rep.Protected++
			continue
		}
		// Unwitnessed gap guard (liveness.go): if more than ClockWindow has
		// elapsed since the posting's last ledger event, hold one more read so
		// a sudden forward clock jump cannot close postings in one pass.
		gap := now.Sub(r.LastEvent)
		if !r.LastEvent.IsZero() && gap > ClockWindow {
			evs = append(evs, ledger.Event{
				V:      ledger.SchemaVersion,
				At:     now,
				Key:    r.Key,
				Status: r.Status,
				Reason: fmt.Sprintf("board gone for %s, held one more read: %s since its last event is more than the %s the rule takes on trust",
					formatDays(opt.MaxAge), gap.Round(time.Hour), ClockWindow),
			})
			deferred++
			continue
		}
		ann := clearMissMarks(map[string]string{
			DiedFromKey:          string(r.Status),
			ledger.MissedRunsKey: "0",
		})
		evs = append(evs, ledger.Event{
			V:           ledger.SchemaVersion,
			At:          now,
			Key:         r.Key,
			Status:      posting.Dead,
			Annotations: ann,
			Reason:      fmt.Sprintf("board gone for %s", formatDays(opt.MaxAge)),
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
