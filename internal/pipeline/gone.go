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
	"github.com/bharathvbcr/Vani/internal/sources"
)

// GoneOptions tunes ReconcileGone for a board whose lifecycle state is
// GoneConfirmed.
type GoneOptions struct {
	// Hold is how long open, unmarked, unworked-on postings on a GoneConfirmed
	// board stay open after HoldStartedAt before being closed. Zero means
	// DefaultGoneBoardHold.
	Hold time.Duration
	// HoldStartedAt is when the board entered GoneConfirmed. A zero or
	// future-skewed timestamp (past now+MaxStampAhead) never closes postings.
	HoldStartedAt time.Time
	// Reason describes why the board is confirmed gone (e.g. "board not found"
	// or "empty listing streak").
	Reason string
	// Protected, when set, names postings the user marked; ReconcileGone skips
	// them.
	Protected func(posting.Key) bool
	// WorkedOn, when set, names postings the user worked on (marks, labels,
	// manual triage, resumes, cover letters); ReconcileGone skips them.
	WorkedOn func(posting.Key) bool
}

// GoneReport summarizes one ReconcileGone pass (counts and clock state only;
// never posting titles, URLs, or personal data).
type GoneReport struct {
	Open         int
	Held         int
	Closed       int
	Protected    int
	ClockBehind  bool
	ClockSetBack bool
	ClockAhead   time.Time
}

// boardClockEvidence checks the ledger's history for evidence that now is
// behind the real clock for the board under prefix, matching liveness.go's
// clockEvidence rules:
//   - at least ClockQuorum records anywhere with LastEvent in (now+MaxStampAhead, now+ClockWindow], OR
//   - any record under prefix with LastEvent in (now+MaxStampAhead, now+ClockWindow], OR
//   - at least ClockQuorum records under prefix with LastEvent in (now+ClockWindow, now+SetBackCap].
func boardClockEvidence(all []ledger.Record, prefix string, now time.Time) clockEvidence {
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
		if !strings.HasPrefix(string(r.Key), prefix) {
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

// ReconcileGone ages and closes open, unmarked, unworked-on postings belonging
// to a GoneConfirmed board once Hold has elapsed since HoldStartedAt.
//
// Protected and WorkedOn postings are immune from automatic closure. Clock
// safety checks (MaxStampAhead on HoldStartedAt and record timestamps, plus
// ledger clockEvidence) ensure a jumped or set-back clock never closes postings
// early. Closed postings record DiedFromKey so that if the board recovers later
// and lists them again, Reconcile revives them cleanly.
func ReconcileGone(ctx context.Context, l ledger.Ledger, b sources.Board, now time.Time, opt GoneOptions) (GoneReport, error) {
	var rep GoneReport
	hold := opt.Hold
	if hold == 0 {
		hold = DefaultGoneBoardHold
	}
	if hold < OrdinaryHold || hold > MaxMassHold {
		return rep, fmt.Errorf("gone board hold %s must be within %s..%s", hold, OrdinaryHold, MaxMassHold)
	}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	prefix := b.KeyPrefix()
	if prefix == "" {
		return rep, nil
	}
	all := l.All()
	var open []ledger.Record
	for _, r := range all {
		if !closed(r.Status) && strings.HasPrefix(string(r.Key), prefix) {
			open = append(open, r)
		}
	}
	rep.Open = len(open)
	if len(open) == 0 {
		return rep, nil
	}
	// Clock safety: reject a future-skewed HoldStartedAt or a ledger ahead of now.
	cut := now.Add(MaxStampAhead)
	if opt.HoldStartedAt.After(cut) {
		rep.ClockBehind, rep.ClockAhead = true, opt.HoldStartedAt
		return rep, nil
	}
	if clock := boardClockEvidence(all, prefix, now); clock.behind {
		rep.ClockBehind, rep.ClockSetBack, rep.ClockAhead = true, clock.setBack, clock.ahead
		return rep, nil
	}
	// A missing HoldStartedAt or a hold still in progress keeps all open
	// postings without closing any.
	if opt.HoldStartedAt.IsZero() || now.Before(opt.HoldStartedAt.Add(hold)) {
		for _, r := range open {
			if (opt.Protected != nil && opt.Protected(r.Key)) || (opt.WorkedOn != nil && opt.WorkedOn(r.Key)) {
				rep.Protected++
			} else {
				rep.Held++
			}
		}
		return rep, nil
	}

	reason := strings.TrimSpace(opt.Reason)
	if reason == "" {
		reason = "board not found"
	}
	var evs []ledger.Event
	var closedN int
	for _, r := range open {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		if (opt.Protected != nil && opt.Protected(r.Key)) || (opt.WorkedOn != nil && opt.WorkedOn(r.Key)) {
			rep.Protected++
			continue
		}
		// Never close a posting whose own timestamps lie beyond MaxStampAhead.
		if r.LastEvent.After(cut) || r.FirstSeen.After(cut) {
			rep.Held++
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
			Reason:      fmt.Sprintf("board gone (%s); hold of %s expired", reason, formatDays(hold)),
		})
		closedN++
	}
	if len(evs) == 0 {
		return rep, nil
	}
	if _, err := appendBatched(ctx, l, evs); err != nil {
		return rep, err
	}
	rep.Closed = closedN
	return rep, nil
}
