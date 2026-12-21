package pipeline

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Why an advance phase ended before it had worked through every eligible
// posting (AdvanceReport.Stopped).
const (
	StopCap                 = "cap"                   // advance_per_run reached
	StopUnreadStreak        = "unread_streak"         // MaxConsecutiveUnread unread in a row
	StopPartialOutageStreak = "partial_outage_streak" // MaxConsecutivePartialOutage partial outages in a row
	StopNoneRead            = "none_read"             // no backend read any posting
	StopFailStreak          = "fail_streak"           // MaxConsecutiveFailed stage failures in a row
	StopNoneAdvanced        = "none_advanced"         // every attempted posting failed or went unread
	StopCancelled           = "cancelled"
	StopEarly               = "early" // StopEarly predicate signalled to stop dispatching
)

// MaxConsecutiveUnread stops a run's advance phase once this many postings in
// a row could not be read by any decision backend: a refused key or an outage
// fails every call, and spending the whole cap on it repeats the same failure
// (and the shadow's work) hundreds of times.
const MaxConsecutiveUnread = 20

// MaxConsecutiveFailed does the same for any other stage failure (DevPrism
// down, the explainer refused): that many in a row is an outage, not a bad
// posting, and the run fails rather than publish a digest that hides it.
const MaxConsecutiveFailed = 20

// MaxConsecutivePartialOutage stops a run's advance phase once this many
// postings in a row advance with a partial triage outage (for example, local
// Lappi answered promoted slots while the remote backend was down or out of
// budget), so the full daily cap is not silently consumed while still keeping
// a bounded batch visible.
const MaxConsecutivePartialOutage = 20

// MaxUnreadExamples bounds the per-posting lines for unread postings; the rest
// are counted in one summary line.
const MaxUnreadExamples = 3

// MaxDistinctCauses bounds how many different advance failures a run reports
// one by one; later new causes are only counted.
const MaxDistinctCauses = 20

// ErrAdvanceFailing marks a run stopped because postings kept failing a stage
// other than triage.
var ErrAdvanceFailing = errors.New("advance: postings keep failing a stage")

// AdvanceReport is what one run's advance phase did. Deferred postings were
// not attempted this run and wait, still listed, for the next one.
type AdvanceReport struct {
	// Eligible postings were waiting for a stage when the phase started.
	Eligible int `json:"eligible"`
	// Paused postings were advanceable by status but skipped because they are
	// currently unverified (absent, held, stale board, or unrefreshed partial
	// ingest) or older than the age cap. They remain open in the ledger.
	Paused       int `json:"paused,omitempty"`
	PausedLive   int `json:"paused_live,omitempty"`
	PausedScored int `json:"paused_scored,omitempty"`
	PausedStale  int `json:"paused_stale,omitempty"`
	// Limit is the per-run cap (config advance_per_run).
	Limit     int `json:"limit"`
	Workers   int `json:"workers,omitempty"`
	Attempted int `json:"attempted"`
	// Unread postings no decision backend could read; they stay live.
	Unread int `json:"unread"`
	// PartialOutage postings advanced with at least one unavailable or not_asked
	// triage slot alongside a non-outage reading.
	PartialOutage int `json:"partial_outage,omitempty"`
	// Failed postings hit another stage error; they wait for the next run.
	Failed   int    `json:"failed"`
	Deferred int    `json:"deferred"`
	Stopped  string `json:"stopped,omitempty"`
	// FailOpen counts postings kept because a check could not run, by cause
	// (empty description, unread title or location, DevPrism down). A kept
	// posting here did not pass the check; it was never checked.
	FailOpen FailOpenCounts `json:"fail_open,omitzero"`
	// Notes is what the notes gate did: below the floor, deferred for unknown
	// relevance, deferred because the notes budget was spent.
	Notes NotesCounts `json:"notes,omitzero"`
}

// requestID matches a provider request id (Anthropic "req_…", OpenRouter
// "gen-…"), which differs on every call.
var requestID = regexp.MustCompile(`\b(req|gen)[_-][A-Za-z0-9_-]+`)

// ErrorKey is the identity of a backend error for de-duplication: the same
// refusal with a new request id is the same error. The first message is still
// printed whole, request id included.
func ErrorKey(msg string) string { return requestID.ReplaceAllString(msg, "$1_*") }

// AdvancePlan is everything that varies between the callers of Advance (the
// daily run, the inbox poll, rescore), as named fields. The callers share one
// engine; a difference between them is a field here, set in one place by the
// plan's constructor, never an extra argument.
type AdvancePlan struct {
	// Limit is the cap on postings attempted (config advance_per_run, or a
	// tuned cap) and Workers how many advance at a time. Both must be above 0.
	Limit, Workers int
	// Skip is a run's --list-only: Run does not start the phase at all.
	Skip bool
	// Select says which records the phase advances, in place of the
	// pipeline-status rule (Advanceable). Nil keeps it.
	Select func(ledger.Record) bool
	// Visibility gates selected/Advanceable records through IsActiveForSurface
	// whenever BypassVisibility is false. Records that fail visibility are
	// counted in AdvanceReport.Paused (and PausedLive / PausedScored) instead
	// of Eligible, and stay open in the ledger. When nil, default liveness
	// checks (MissedRuns == 0 and no MassMissedSinceKey) still apply.
	Visibility *VisibilityOptions
	// BypassVisibility explicitly opts out of IsActiveForSurface and age gating
	// (for example, offline rescore commands over historical records). Default
	// false enforces visibility and age checks for both Select != nil and
	// Select == nil.
	BypassVisibility bool
	// MaxAge caps how old (from PostedAt or FirstSeen via jobinsight.FreshAge) a
	// posting may be to advance when BypassVisibility is false and
	// Visibility.Now is non-zero. Positive values enforce the cap (for example,
	// DefaultMaxAge or cfg.DigestTopOpenMaxAge()); zero or negative disables age
	// gating. Undated postings from AgeNeutral employers are exempt.
	MaxAge time.Duration
	// AgeNeutral holds employers (keys from jobinsight.AgeNeutralSet) whose
	// undated postings are exempt from MaxAge.
	AgeNeutral map[string]bool
	// Order sorts the selected records in the order they advance, given every
	// ledger record (it says when each board was first crawled). Nil keeps
	// ledger order. It only orders (Rule 7): no posting is dropped. It lives
	// in the caller because the ranking owner (jobinsight) imports this
	// package.
	Order func(todo, all []ledger.Record)
	// TitleDrop reports whether advancing a record drops it by its title
	// without asking any backend. Such a posting counts toward Limit, but it
	// is no backend reading: it neither ends an unread streak nor keeps the
	// phase from failing when no backend read anything. Nil: none.
	TitleDrop func(ledger.Record) bool
	// PartialOutage reports whether a posting that finished advancing without
	// error recorded a partial triage outage. When nil and deps.Runner has a
	// Ledger, Advance checks whether a Live posting acquired
	// ledger.AnnTriagePartialOutage.
	PartialOutage func(posting.Key) bool
	// QuietCap leaves out the "advance cap reached" line, for a caller whose
	// cap is not advance_per_run (rescore's --limit).
	QuietCap bool
	// FillFunnel copies the Runner's fail-open and notes-gate counts into the
	// report, and says so when a check could not run (the run's record).
	FillFunnel bool
	// Warn prints one warning line. Nil discards.
	Warn func(format string, args ...any)
	// OnCounted, set only by tests, is called on the phase's goroutine after
	// each finished posting is counted, with whether the phase has decided to
	// stop. A test uses it to finish postings in an exact order.
	OnCounted func(key posting.Key, stopped bool)
	// Progress is called on the goroutine that dispatches, with counts only:
	// how many postings have been started, the cap, and how many were eligible.
	// It is called once before any posting starts, including when none are
	// eligible, and again after each one is started. Nil does nothing. It is
	// not called when the plan is refused before the loop. It never receives
	// a posting key.
	Progress func(attempted, limit, eligible int)
	// StopEarly, when set, is checked on the dispatch goroutine before
	// starting each posting and after each finished posting is counted. When
	// it returns true, Advance stops dispatching new postings, waits for those
	// in flight, and returns without error unless cancellation, a streak, or
	// total failure also occurred.
	StopEarly func() bool
}

// AdvanceDeps is what an advance runs against: the records it may advance,
// the per-posting stage chain and, for FillFunnel, the Runner that counted.
type AdvanceDeps struct {
	Records []ledger.Record
	Advance func(context.Context, posting.Key) error
	Runner  *Runner
}

// Advanceable is the pipeline-status rule: a posting waiting for a stage
// (triage, score or explain). A plan's Select that narrows the phase keeps it.
func Advanceable(r ledger.Record) bool {
	switch r.Status {
	case posting.Live, posting.Triaged, posting.Unsure, posting.Scored:
		return true
	}
	return false
}

// AdvanceableActive reports whether r is waiting for a stage (Advanceable) and
// currently verified as active for surfacing (IsActiveForSurface).
func AdvanceableActive(r ledger.Record, opts VisibilityOptions) bool {
	return Advanceable(r) && IsActiveForSurface(r, opts)
}

// Advance advances up to plan.Limit postings. They go in plan.Order (the
// daily run: highest title rank first, then freshest first, ties in ledger
// order), so the cap spends itself on new postings with the titles the active
// track wants. Order only orders: every eligible posting is still advanced,
// this run or a later one. A posting no backend could read stays Live for the
// next run. The run fails, so a shell loop stops and no empty digest is
// published, when no backend read MaxConsecutiveUnread postings in a row, when
// MaxConsecutiveFailed in a row failed another stage, or when none of the
// postings it tried advanced. Any other stage failure is printed once per
// cause (the posting key and provider request id are not part of the cause)
// and counted after that. The report says what happened however the phase
// ended, so the run record can show what the cap or a stop left waiting.
//
// Up to plan.Workers postings (config advance_concurrency) are advanced at a
// time. They start in order and their results are counted on this goroutine,
// so the report, the warnings and the stop rules need no lock. The ledger
// serialises its own writes, and each posting is advanced by one goroutine
// only. The streaks are counted in dispatch order, not finishing order: a
// posting that ends a streak resets only the postings dispatched before it. A
// stop (unread or failure streak, cancellation) starts no further posting but
// waits for those in flight, so nothing is written to the ledger after Advance
// returns. A streak stop therefore attempts at most MaxConsecutiveUnread (or
// MaxConsecutiveFailed) postings after the last posting that ended the streak,
// plus workers-1 in flight, plus any postings dropped by title among them
// (they count as attempted but end and extend no streak).
func Advance(ctx context.Context, plan AdvancePlan, deps AdvanceDeps) (AdvanceReport, error) {
	rep, err := advance(ctx, plan, deps)
	if plan.FillFunnel {
		if plan.Workers > 1 {
			rep.Workers = plan.Workers
		}
		if deps.Runner != nil {
			FillFunnelReport(&rep, deps.Runner, plan.warnf)
		}
	}
	return rep, err
}

func (p AdvancePlan) warnf(format string, a ...any) {
	if p.Warn != nil {
		p.Warn(format, a...)
	}
}

// MergeAdvanceReports folds a pre-advance drain pass's counts into the main
// advance report so the run record reflects both passes without losing the
// main pass's cap, remaining deferred count, or stop reason.
func MergeAdvanceReports(drain, main AdvanceReport) AdvanceReport {
	if drain.Attempted == 0 && drain.Failed == 0 && drain.Unread == 0 &&
		drain.Notes == (NotesCounts{}) && drain.FailOpen == (FailOpenCounts{}) {
		return main
	}
	out := main
	out.Attempted += drain.Attempted
	out.Failed += drain.Failed
	out.Unread += drain.Unread
	out.Eligible += drain.Attempted
	if out.Limit == 0 {
		out.Limit = drain.Limit
	}
	if out.Workers == 0 {
		out.Workers = drain.Workers
	}
	out.Notes.Below += drain.Notes.Below
	out.Notes.NoSignals += drain.Notes.NoSignals
	out.Notes.UnknownRelevance += drain.Notes.UnknownRelevance
	out.Notes.BudgetSpent += drain.Notes.BudgetSpent
	out.Notes.Paused += drain.Notes.Paused
	out.FailOpen.EmptyDescription += drain.FailOpen.EmptyDescription
	out.FailOpen.TitleUnread += drain.FailOpen.TitleUnread
	out.FailOpen.LocationUnreadable += drain.FailOpen.LocationUnreadable
	out.FailOpen.PrescoreFailed += drain.FailOpen.PrescoreFailed
	out.FailOpen.CoverageUnknown += drain.FailOpen.CoverageUnknown
	out.FailOpen.LexicalUnscoreable += drain.FailOpen.LexicalUnscoreable
	out.FailOpen.Other += drain.FailOpen.Other
	return out
}

// FillFunnelReport copies the run's fail-open and notes-gate counts into the
// advance report and says so when any check could not run.
func FillFunnelReport(rep *AdvanceReport, r *Runner, warnf func(string, ...any)) {
	rep.FailOpen, rep.Notes = r.FailOpen.Counts(), r.Notes.Counts()
	if n := rep.FailOpen.Total(); n > 0 {
		warnf("%d posting(s) kept because a check could not run: %+v", n, rep.FailOpen)
	}
	if rep.PausedStale > 0 {
		warnf("%d stale posting(s) paused before advance (older than age cap; they stay open in the ledger)", rep.PausedStale)
	}
	if rep.Notes.NoSignals > 0 {
		warnf("%d note(s) skipped (%d below floor, %d no relevance signals); explained without a note", rep.Notes.Below+rep.Notes.NoSignals, rep.Notes.Below, rep.Notes.NoSignals)
	}
	if n := rep.Notes.UnknownRelevance + rep.Notes.BudgetSpent + rep.Notes.Paused; n > 0 {
		if rep.Notes.Paused > 0 {
			warnf("%d note(s) deferred (%d relevance unknown, %d notes budget spent, %d notes paused); they stay scored for a later run", n, rep.Notes.UnknownRelevance, rep.Notes.BudgetSpent, rep.Notes.Paused)
		} else {
			warnf("%d note(s) deferred (%d relevance unknown, %d notes budget spent); they stay scored for a later run", n, rep.Notes.UnknownRelevance, rep.Notes.BudgetSpent)
		}
	}
}

func advance(ctx context.Context, plan AdvancePlan, deps AdvanceDeps) (AdvanceReport, error) {
	limit, workers, warnf := plan.Limit, plan.Workers, plan.warnf
	if limit <= 0 {
		return AdvanceReport{}, fmt.Errorf("advance limit %d must be above 0", limit)
	}
	if workers <= 0 {
		return AdvanceReport{}, fmt.Errorf("advance concurrency %d must be above 0", workers)
	}
	if deps.Advance == nil {
		return AdvanceReport{}, fmt.Errorf("advance: %w: no stage chain", ErrStageMissing)
	}
	recs := deps.Records
	var todo []ledger.Record
	var paused, pausedLive, pausedScored, pausedStale int
	recordPaused := func(r ledger.Record, stale bool) {
		paused++
		if stale {
			pausedStale++
		}
		switch r.Status {
		case posting.Live:
			pausedLive++
		case posting.Scored:
			pausedScored++
		}
	}
	var vis VisibilityOptions
	if plan.Visibility != nil {
		vis = *plan.Visibility
	}
	for _, r := range recs {
		var selected bool
		if plan.Select != nil {
			selected = plan.Select(r)
		} else {
			selected = Advanceable(r)
		}
		if !selected {
			continue
		}
		if !plan.BypassVisibility {
			if !IsActiveForSurface(r, vis) {
				recordPaused(r, false)
				continue
			}
			if plan.MaxAge > 0 && NewRoleTooOld(r, vis.Now, plan.MaxAge, plan.AgeNeutral) {
				recordPaused(r, true)
				continue
			}
		}
		todo = append(todo, r)
	}
	if plan.Order != nil {
		plan.Order(todo, recs)
	}
	rep := AdvanceReport{Eligible: len(todo), Paused: paused, PausedLive: pausedLive, PausedScored: pausedScored, PausedStale: pausedStale, Limit: limit}
	if plan.Progress != nil {
		plan.Progress(0, limit, rep.Eligible)
	}
	done := func(stopped string) AdvanceReport {
		rep.Deferred = rep.Eligible - rep.Attempted
		rep.Stopped = stopped
		return rep
	}
	n := min(len(todo), limit)
	// The stop rules count in dispatch (rank) order, not finishing order. A
	// streak counts the finished postings of its kind dispatched after the
	// last finished posting that ends it (since), so a posting dispatched
	// before an outage that finishes after postings dispatched behind it
	// cannot reset their count. A stop therefore comes once MaxConsecutive*
	// postings dispatched after that posting have finished, with at most
	// workers-1 others in flight: Attempted <= since+1+MaxConsecutive*+
	// workers-1, plus the title drops among them, which are attempted but
	// neutral.
	const (
		pending byte = iota
		wasRead
		wasPartialOutage
		wasUnread
		wasFailed
		neutral // dropped by title or cut short by cancellation: ends nothing
	)
	outcomes := make([]byte, n)
	type streakOf struct {
		kind         byte
		since, count int
	}
	unreadRun := streakOf{kind: wasUnread, since: -1}
	failRun := streakOf{kind: wasFailed, since: -1}
	partialRun := streakOf{kind: wasPartialOutage, since: -1}
	next := 0 // postings dispatched so far
	fold := func(s *streakOf, i int) {
		switch c := outcomes[i]; {
		case c == s.kind:
			if i > s.since {
				s.count++
			}
		case c == wasRead || c == wasPartialOutage || c == wasUnread || c == wasFailed:
			if i > s.since {
				s.since, s.count = i, 0
				for j := i + 1; j < next; j++ {
					if outcomes[j] == s.kind {
						s.count++
					}
				}
			}
		}
	}
	type cause struct {
		first posting.Key
		more  int
	}
	causes := map[string]*cause{}
	var order []string
	uncounted, byTitle := 0, 0
	// reportCauses prints the counts the first line of each cause left out.
	reportCauses := func() {
		for _, k := range order {
			if c := causes[k]; c.more > 0 {
				warnf("%d more posting(s) failed the same way as %s; they wait for the next run", c.more, c.first)
			}
		}
		if uncounted > 0 {
			warnf("%d more posting(s) failed with other errors (more than %d distinct causes); they wait for the next run", uncounted, MaxDistinctCauses)
		}
	}
	stopped := ""
	var cancelErr error
	// classify counts one finished posting into the report and says what it
	// was for the stop rules. free: the posting was dropped by its title, so
	// no backend was asked. wasLive: the posting started Live and ran triage.
	classify := func(key posting.Key, free, wasLive bool, err error) byte {
		if err != nil && ctx.Err() != nil {
			// Cut short by cancellation: neither unread nor failed.
			if stopped == "" || stopped == StopEarly {
				stopped, cancelErr = StopCancelled, ctx.Err()
			}
			return neutral
		}
		if err == nil && free {
			byTitle++
			return neutral
		}
		if errors.Is(err, ErrTriageUnavailable) {
			rep.Unread++
			if rep.Unread <= MaxUnreadExamples {
				warnf("advance %s: %v", key, err)
			}
			return wasUnread
		}
		if err == nil {
			partial := false
			if plan.PartialOutage != nil {
				partial = plan.PartialOutage(key)
			} else if wasLive && deps.Runner != nil && deps.Runner.Ledger != nil {
				if rec, ok := deps.Runner.Ledger.Get(key); ok {
					partial = strings.TrimSpace(rec.Annotations[ledger.AnnTriagePartialOutage]) != ""
				}
			}
			if partial {
				rep.PartialOutage++
				return wasPartialOutage
			}
			return wasRead
		}
		rep.Failed++
		ek := ErrorKey(strings.ReplaceAll(err.Error(), string(key), "<posting>"))
		switch c, seen := causes[ek]; {
		case seen:
			c.more++
		case len(causes) >= MaxDistinctCauses:
			uncounted++
		default:
			causes[ek] = &cause{first: key}
			order = append(order, ek)
			warnf("advance %s: %v", key, err)
		}
		return wasFailed
	}
	// count folds the posting dispatched i-th into the report and the stop rules.
	count := func(i int, key posting.Key, free, wasLive bool, err error) {
		outcomes[i] = classify(key, free, wasLive, err)
		fold(&unreadRun, i)
		fold(&failRun, i)
		fold(&partialRun, i)
		if stopped != "" && stopped != StopEarly {
			return
		}
		switch {
		case unreadRun.count >= MaxConsecutiveUnread:
			stopped = StopUnreadStreak
		case failRun.count >= MaxConsecutiveFailed:
			stopped = StopFailStreak
		case partialRun.count >= MaxConsecutivePartialOutage:
			stopped = StopPartialOutageStreak
		}
	}

	type result struct {
		idx      int
		key      posting.Key
		free     bool
		wasLive  bool
		err      error
		panicked bool
		value    any
	}
	// Buffered to workers, so a finished posting never blocks its goroutine.
	results := make(chan result, workers)
	inflight := 0
	var panicked *result
	for {
		for stopped == "" && panicked == nil && next < n && inflight < workers {
			if err := ctx.Err(); err != nil {
				stopped, cancelErr = StopCancelled, err
				break
			}
			if plan.StopEarly != nil && plan.StopEarly() {
				stopped = StopEarly
				break
			}
			idx, key := next, todo[next].Key
			// Decided here, before the posting advances and its status moves.
			free := plan.TitleDrop != nil && plan.TitleDrop(todo[next])
			wasLive := todo[next].Status == posting.Live
			next++
			inflight++
			rep.Attempted++
			if plan.Progress != nil {
				plan.Progress(rep.Attempted, limit, rep.Eligible)
			}
			go func() {
				// A panic is carried back and re-raised on the caller's
				// goroutine, where the daemon contains it as it did before
				// postings ran concurrently.
				defer func() {
					if p := recover(); p != nil {
						results <- result{idx: idx, key: key, panicked: true, value: p}
					}
				}()
				err := deps.Advance(ctx, key)
				results <- result{idx: idx, key: key, free: free, wasLive: wasLive, err: err}
			}()
		}
		if inflight == 0 {
			break
		}
		r := <-results
		inflight--
		if r.panicked {
			if panicked == nil {
				panicked = &r
			}
			continue
		}
		count(r.idx, r.key, r.free, r.wasLive, r.err)
		if stopped == "" && plan.StopEarly != nil && plan.StopEarly() {
			stopped = StopEarly
		}
		if plan.OnCounted != nil {
			plan.OnCounted(r.key, stopped != "")
		}
	}
	if panicked != nil {
		panic(fmt.Sprintf("advance %s: %v", panicked.key, panicked.value))
	}
	switch stopped {
	case StopCancelled:
		return done(StopCancelled), cancelErr
	case StopUnreadStreak:
		return done(StopUnreadStreak), fmt.Errorf("no decision backend read %d postings in a row; stopped advancing after %d (they stay live; see the backend errors above): %w",
			MaxConsecutiveUnread, rep.Attempted, ErrTriageUnavailable)
	case StopFailStreak:
		reportCauses()
		return done(StopFailStreak), fmt.Errorf("%d postings in a row failed a stage; stopped advancing after %d (they wait for the next run; see the errors above): %w",
			MaxConsecutiveFailed, rep.Attempted, ErrAdvanceFailing)
	case StopPartialOutageStreak:
		reportCauses()
		warnf("%d postings in a row had partial triage outages; stopped advancing after %d (run `vani retriage --partial` once the backend recovers)",
			MaxConsecutivePartialOutage, rep.Attempted)
		return done(StopPartialOutageStreak), nil
	}
	if stopped != StopEarly && len(todo) > limit && !plan.QuietCap {
		warnf("advance cap %d reached; %d posting(s) wait for the next run (advance_per_run)", limit, len(todo)-rep.Attempted)
	}
	reportCauses()
	if rep.PartialOutage > 0 {
		warnf("%d posting(s) had partial triage outages (run `vani retriage --partial` once the backend recovers)", rep.PartialOutage)
	}
	if byTitle > 0 {
		warnf("%d posting(s) dropped by title before triage (title_signals.read); no backend was asked", byTitle)
	}
	if rep.Unread > 0 {
		if rep.Unread == rep.Attempted-byTitle {
			return done(StopNoneRead), fmt.Errorf("no decision backend read any posting: %d of %d unread (they stay live; see the backend errors above): %w",
				rep.Unread, rep.Attempted, ErrTriageUnavailable)
		}
		warnf("%d posting(s) could not be read by any decision backend; they stay live for the next run", rep.Unread)
	}
	// Title drops asked no stage, so like the unread check above they neither
	// count as advancing nor hide a stage that failed everything else.
	if asked := rep.Attempted - byTitle; asked > 0 && rep.Unread+rep.Failed == asked {
		return done(StopNoneAdvanced), fmt.Errorf("no posting advanced: %d failed a stage and %d were unread, of %d attempted (they wait for the next run; see the errors above): %w",
			rep.Failed, rep.Unread, rep.Attempted, ErrAdvanceFailing)
	}
	if stopped == StopEarly {
		return done(StopEarly), nil
	}
	if rep.Attempted >= limit && rep.Attempted < rep.Eligible {
		return done(StopCap), nil
	}
	return done(""), nil
}
