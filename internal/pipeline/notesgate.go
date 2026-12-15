package pipeline

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// AnnNotesDeferred marks a scored posting whose note was held back, with why
// (unknown relevance, or the notes budget was spent). It is not "explained":
// the posting stays Scored and a later run asks again.
const AnnNotesDeferred = "notes.deferred"

// AnnNotesSkipped marks a posting explained without a note because its
// relevance was below the floor. The reason is the annotation's value.
const AnnNotesSkipped = "notes.skipped"

// Deferral reasons carried by AnnNotesDeferred.
const (
	DeferUnknownRelevance     = "relevance unknown"
	DeferRelevanceUnavailable = "relevance unavailable"
	DeferBudget               = "notes budget spent"
	DeferPaused               = "notes paused"
)

// MaxConsecutiveNotesFailed is how many consecutive explainer failures in one
// run pause paid notes for the rest of that run so healthy triage and scoring
// continue without tripping StopFailStreak.
const MaxConsecutiveNotesFailed = 3

// NotesDeferred reports whether r is a scored posting whose note is waiting.
func NotesDeferred(r ledger.Record) bool {
	return r.Status == posting.Scored && r.Annotations[AnnNotesDeferred] != ""
}

// NotesDeferredByBudget reports whether r is a scored posting whose note was
// deferred because the daily notes budget was spent.
func NotesDeferredByBudget(r ledger.Record) bool {
	return r.Status == posting.Scored && r.Annotations[AnnNotesDeferred] == DeferBudget
}

// NotesDeferredRetryable reports whether r is a scored posting whose note was
// deferred for a retryable reason (daily notes budget spent, paid notes paused,
// or a transient relevance-context failure).
func NotesDeferredRetryable(r ledger.Record) bool {
	if r.Status != posting.Scored {
		return false
	}
	switch r.Annotations[AnnNotesDeferred] {
	case DeferBudget, DeferPaused, DeferRelevanceUnavailable:
		return true
	}
	return false
}

// RelevanceKind classifies what a relevance reader returned for a record.
type RelevanceKind int

const (
	// RelevanceUnavailable means the ranking context could not be built (a
	// transient failure) or no relevance reader was configured; the gate defers
	// the note so a later run retries.
	RelevanceUnavailable RelevanceKind = iota
	// RelevanceKnown means a usable relevance value was computed.
	RelevanceKnown
	// RelevanceUnknown means the ranking context was built cleanly, but this
	// record has no known relevance signal (RelevanceKnown == 0); the gate
	// explains the posting without a note rather than stranding it in Scored.
	RelevanceUnknown
)

// NotesCounts is what the gate did this run.
type NotesCounts struct {
	// Below is postings explained without a note: relevance under the floor.
	Below int `json:"below_floor,omitempty"`
	// UnknownRelevance is postings whose note was deferred: no usable rank.
	UnknownRelevance int `json:"unknown_relevance,omitempty"`
	// BudgetSpent is postings whose note was deferred: the notes budget was spent.
	BudgetSpent int `json:"budget_spent,omitempty"`
	// Paused is postings whose note was deferred: paid notes were paused for
	// the rest of the run after explainer failures.
	Paused int `json:"paused,omitempty"`
}

// NotesGate decides, before the paid notes call, whether a scored posting gets
// a note. Notes run only for relevance at or above MinRelevance, and draw on
// their own daily budget so they cannot starve triage.
type NotesGate struct {
	// MinRelevance is the relevance floor, 0-100.
	MinRelevance float64
	// Relevance reads the age-free relevance the Jobs ranking uses
	// (jobinsight.Relevance); ok false means it cannot be computed. nil reads
	// every posting as unknown, so a gate built without one defers rather
	// than guesses. DevPrism coverage is not read here: a coverage of 0 is
	// only an input to relevance, never "unknown".
	Relevance func(ledger.Record) (v float64, ok bool)
	// RelevanceState, when set, takes precedence over Relevance and
	// distinguishes a healthy ranking context with no known relevance signal
	// (RelevanceUnknown: explained without a note) from a transient context
	// build error (RelevanceUnavailable: deferred for retry).
	RelevanceState func(ledger.Record) (v float64, state RelevanceKind)
	// Spend is the notes' own daily cap, checked before each call. nil means
	// the notes backend meters itself.
	Spend decide.Spend
	// SpendKey is the key Spend is asked about.
	SpendKey string
	// OnPause, when set, is called once (outside the gate's lock) when the
	// gate transitions into the run-scoped paused state.
	OnPause func(reason string)

	mu          sync.Mutex
	c           NotesCounts
	exhausted   bool
	paused      bool
	pauseReason string
	failStreak  int
}

// Counts is what the gate did so far.
func (g *NotesGate) Counts() NotesCounts {
	if g == nil {
		return NotesCounts{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.c
}

// Exhausted reports whether the gate has seen the daily notes budget spent.
func (g *NotesGate) Exhausted() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.exhausted
}

// Paused reports whether paid notes have been paused for the rest of this run.
func (g *NotesGate) Paused() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.paused
}

// PauseReason returns the reason paid notes were paused for this run, or "".
func (g *NotesGate) PauseReason() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pauseReason
}

// Pause trips the run-scoped paused state so above-floor scored postings are
// deferred without calling the explainer for the rest of the run. It returns
// true if this call transitioned the gate into the paused state.
func (g *NotesGate) Pause(reason string) bool {
	if g == nil {
		return false
	}
	if reason == "" {
		reason = DeferPaused
	}
	g.mu.Lock()
	if g.paused {
		g.mu.Unlock()
		return false
	}
	g.paused = true
	g.pauseReason = reason
	onPause := g.OnPause
	g.mu.Unlock()
	if onPause != nil {
		onPause(reason)
	}
	return true
}

// RecordSuccess resets the consecutive explainer failure streak after a
// successful explanation.
func (g *NotesGate) RecordSuccess() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.failStreak = 0
	g.mu.Unlock()
}

// RecordFailure notes an explainer failure and pauses paid notes for the rest
// of the run once MaxConsecutiveNotesFailed failures occur in a row. It returns
// true if this call tripped the paused state. The caller decides what is
// cancellation, by the run's own context: an error that wraps
// context.DeadlineExceeded is often one call's own timeout (http.Client.Timeout
// reports it so) while the run goes on, which is an outage like a 503, so the
// error's type is not read here.
func (g *NotesGate) RecordFailure(err error) bool {
	if g == nil || err == nil {
		return false
	}
	g.mu.Lock()
	if g.paused {
		g.mu.Unlock()
		return false
	}
	g.failStreak++
	if g.failStreak < MaxConsecutiveNotesFailed {
		g.mu.Unlock()
		return false
	}
	reason := fmt.Sprintf("notes paused after %d consecutive explainer failures: %v", g.failStreak, err)
	g.paused = true
	g.pauseReason = reason
	onPause := g.OnPause
	g.mu.Unlock()
	if onPause != nil {
		onPause(reason)
	}
	return true
}

type notesVerdict int

const (
	notesRun   notesVerdict = iota // ask for the note
	notesBelow                     // explained without a note
	notesDefer                     // stays scored, asked again later
)

// relevance reads r's relevance through the gate's reader; a missing reader or
// a non-finite value reads as unavailable. The third return value is the
// deferral reason to record when state is RelevanceUnavailable.
func (g *NotesGate) relevance(r ledger.Record) (float64, RelevanceKind, string) {
	if g.RelevanceState != nil {
		v, state := g.RelevanceState(r)
		switch state {
		case RelevanceUnknown:
			return 0, RelevanceUnknown, ""
		case RelevanceKnown:
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return 0, RelevanceUnavailable, DeferRelevanceUnavailable
			}
			return v, RelevanceKnown, ""
		default:
			return 0, RelevanceUnavailable, DeferRelevanceUnavailable
		}
	}
	if g.Relevance == nil {
		return 0, RelevanceUnavailable, DeferUnknownRelevance
	}
	v, ok := g.Relevance(r)
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, RelevanceUnavailable, DeferUnknownRelevance
	}
	return v, RelevanceKnown, ""
}

// check returns the verdict for r and the reason to record. An error means the
// budget could not be read: the note is not asked for and the stage fails.
func (g *NotesGate) check(ctx context.Context, r ledger.Record) (notesVerdict, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	rel, state, unavailReason := g.relevance(r)
	switch {
	case state == RelevanceUnknown:
		return notesBelow, DeferUnknownRelevance, nil
	case state != RelevanceKnown:
		g.c.UnknownRelevance++
		return notesDefer, unavailReason, nil
	case rel < g.MinRelevance:
		g.c.Below++
		return notesBelow, fmt.Sprintf("relevance %.1f below notes floor %.1f", rel, g.MinRelevance), nil
	case g.paused:
		g.c.Paused++
		return notesDefer, DeferPaused, nil
	case g.exhausted:
		g.c.BudgetSpent++
		return notesDefer, DeferBudget, nil
	case g.Spend == nil:
		return notesRun, "", nil
	}
	err := g.Spend.Allow(ctx, g.SpendKey)
	switch {
	case err == nil:
		return notesRun, "", nil
	case errors.Is(err, decide.ErrBudget):
		g.exhausted = true
		g.c.BudgetSpent++
		return notesDefer, DeferBudget, nil
	}
	return notesRun, "", fmt.Errorf("notes budget: %w", err)
}

// gateNotes runs the gate for a scored record. handled is true when the
// posting needs no notes call this time: it was explained without a note
// (below the floor or skipped for an empty description) or its note was deferred.
func (r *Runner) gateNotes(ctx context.Context, rec ledger.Record) (handled bool, err error) {
	// A posting whose triage was skipped for an empty or too-short
	// description has nothing for a note to read: it is explained without
	// one, with or without a gate, before the gate's relevance, budget or
	// counters are consulted.
	if rec.Annotations[AnnTriageSkipped] == CauseEmptyDescription {
		return true, r.emit(ctx, rec.Key, posting.Explained, "notes skipped: "+CauseEmptyDescription,
			map[string]string{AnnNotesSkipped: CauseEmptyDescription, AnnNotesDeferred: ""})
	}
	if r.Notes == nil {
		return false, nil
	}
	v, reason, err := r.Notes.check(ctx, rec)
	if err != nil {
		return false, err
	}
	switch v {
	case notesBelow:
		return true, r.emit(ctx, rec.Key, posting.Explained, "notes skipped: "+reason,
			map[string]string{AnnNotesSkipped: reason, AnnNotesDeferred: ""})
	case notesDefer:
		if rec.Annotations[AnnNotesDeferred] == reason || (reason == DeferPaused && rec.Annotations[AnnNotesDeferred] == DeferBudget) {
			return true, nil // already recorded; do not grow the ledger or lose budget-drain priority
		}
		return true, r.emit(ctx, rec.Key, posting.Scored, "notes deferred: "+reason, map[string]string{AnnNotesDeferred: reason})
	}
	return false, nil
}
