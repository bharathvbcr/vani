package pipeline

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

// Funnel holds the spend and fail-open hooks of the triage funnel. Every
// field is optional; the zero value is the plain pipeline.
type Funnel struct {
	// FailOpen counts postings kept because a check could not run.
	FailOpen *FailOpen
	// Cache lets a posting inherit the reading of a matching one. It needs
	// ModelID: with none, nothing is inherited.
	Cache *ReadCache
	// ModelID names the model and prompt context a reading is made under
	// (backends, target summary). A reading is only reused under the same id.
	ModelID string
	// MinDescriptionRunes: a description with fewer non-space runes skips the
	// paid triage call and keeps the posting unread. Zero skips only a blank one.
	MinDescriptionRunes int
	// Notes gates the paid notes call. nil asks for every scored posting.
	Notes *NotesGate
	// ScoreFirst runs DevPrism concurrently with triage so coverage is known by
	// the time a kept posting is triaged without blocking triage dispatch. It
	// is never a gate: a failed score does not stop triage, and a low or zero
	// coverage does not drop or skip anything.
	ScoreFirst bool
}

// readResult is the outcome of the triage step for one live posting.
type readResult struct {
	ans            decide.Answer
	status         posting.Status
	reason         string
	semanticUnsure bool
	ann            map[string]string
	// pre are the scoring annotations made before triage; kept unless dropped.
	pre map[string]string
}

// descriptionTooShort reports whether p has too little description to pay a
// model to read.
func (r *Runner) descriptionTooShort(p posting.Posting) bool {
	n := 0
	for _, c := range strings.Fields(p.Description) {
		n += utf8.RuneCountInString(c)
	}
	return n == 0 || n < r.MinDescriptionRunes
}

// preScoreHandle tracks a background preScore goroutine launched to overlap
// with triage. Every handle is resolved via wait (for kept postings) or abort
// (for dropped postings, errors, or panics) before Runner.read returns.
type preScoreHandle struct {
	cancel context.CancelFunc
	done   <-chan preScoreResult
	waited bool
}

// preScoreResult is what the background pre-score produced, or the value it
// panicked with: the panic is re-raised on the goroutine that owns the handle,
// where the advance phase's recovery can see it.
type preScoreResult struct {
	ann      map[string]string
	panicked bool
	value    any
}

func (res preScoreResult) get() map[string]string {
	if res.panicked {
		panic(res.value)
	}
	return res.ann
}

func (r *Runner) startPreScore(ctx context.Context, rec ledger.Record) *preScoreHandle {
	if !r.ScoreFirst || r.SkipScoring || r.Scorer == nil || strings.TrimSpace(rec.Posting.Description) == "" {
		return nil
	}
	preCtx, cancel := context.WithCancel(ctx)
	done := make(chan preScoreResult, 1)
	go func() {
		var res preScoreResult
		defer func() {
			if v := recover(); v != nil {
				res = preScoreResult{panicked: true, value: v}
			}
			done <- res
		}()
		res.ann = r.preScore(preCtx, rec)
	}()
	return &preScoreHandle{cancel: cancel, done: done}
}

func (h *preScoreHandle) wait() map[string]string {
	if h == nil || h.waited {
		return nil
	}
	h.waited = true
	res := <-h.done
	h.cancel()
	return res.get()
}

func (h *preScoreHandle) abort() {
	if h == nil || h.waited {
		return
	}
	h.waited = true
	h.cancel()
	(<-h.done).get()
}

func (r *Runner) protectionMode(key posting.Key) ProtectionMode {
	if r.ProtectMode != nil {
		return r.ProtectMode(key)
	}
	if r.Protect != nil && r.Protect(key) {
		return ProtectionMarked
	}
	return ProtectionNone
}

func (r *Runner) noteBypass(out PolicyEvalOutcome) {
	if !out.Bypassed || out.Protection != ProtectionFailOpen {
		return
	}
	switch out.BypassedBackend {
	case ExcludeBackend:
		r.FailOpen.Note(CauseMarksUnreadableExclude)
	case TitleBackend:
		r.FailOpen.Note(CauseMarksUnreadableTitle)
	}
}

func attachBypassAnnotations(ann map[string]string, out PolicyEvalOutcome) {
	if !out.Bypassed || ann == nil {
		return
	}
	ann[AnnPrefilterBypassed] = string(out.Protection)
	ann[AnnPrefilterBypassedBackend] = out.BypassedBackend
	ann[AnnPrefilterBypassedReason] = out.BypassedReason
}

// read decides what triage says about a live posting, in order: a title read
// that a rule drops, a description too short to read (kept, no paid call), a
// reading inherited from a matching posting, then the backends.
func (r *Runner) read(ctx context.Context, key posting.Key, rec ledger.Record) (readResult, error) {
	p := rec.Posting
	if r.Policy.ReadTitle != nil && strings.TrimSpace(p.Title) == "" {
		r.FailOpen.Note(CauseTitleUnread)
	}
	mode := r.protectionMode(key)
	// An exclusion, or a title reading that a drop rule drops, ends triage
	// before any backend is asked; every other title reading is discarded and
	// the backends read the posting as before. When the description is too
	// short to read, exclusions and non-staff title drops still run for
	// unprotected postings, while a staff_plus title reading abstains so the
	// posting fails open as Unsure. A protected posting (marked, or marks
	// unreadable) bypasses both exclusions and title drops and records bypass
	// telemetry.
	if r.descriptionTooShort(p) {
		out := r.Policy.evaluatePostingWithProtection(p, "", mode)
		if out.Dropped {
			return readResult{ans: out.Answer, status: posting.Dropped, reason: out.Reason, ann: triageAnnotations(out.Answer)}, nil
		}
		r.noteBypass(out)
		r.FailOpen.Note(CauseEmptyDescription)
		reason := "description empty or too short to read; triage skipped, kept unread"
		ann := map[string]string{AnnTriageSkipped: CauseEmptyDescription}
		attachBypassAnnotations(ann, out)
		return readResult{status: posting.Unsure, reason: reason, semanticUnsure: false, ann: ann}, nil
	}
	out := r.Policy.EvaluatePostingWithProtection(p, mode)
	if out.Dropped {
		return readResult{ans: out.Answer, status: posting.Dropped, reason: out.Reason, ann: triageAnnotations(out.Answer)}, nil
	}
	r.noteBypass(out)

	var (
		k      string
		leader bool
		ans    decide.Answer
		ok     bool
	)
	if r.Cache != nil && r.ModelID != "" {
		k = readKey(p, r.ModelID)
		cached, from, hit, lead, err := r.Cache.lookup(ctx, r.Ledger, key, k, r.ModelID)
		if err != nil {
			return readResult{}, err
		}
		if hit {
			// The drop rule runs again on the copied reading under today's
			// policy (the description guarding a staff_plus reading); an answer it
			// would now call unsure or partial-outage is asked afresh.
			if st, reason, _ := r.Policy.evaluate(cached, p.Description); st != posting.Unsure && len(partialOutageSlots(cached)) == 0 {
				ann := triageAnnotations(cached)
				ann[AnnTriageInheritedFrom] = string(from)
				ann[AnnTriageModel] = r.ModelID
				var pre map[string]string
				if st != posting.Dropped {
					attachBypassAnnotations(ann, out)
					pre = r.preScore(ctx, rec)
				}
				return readResult{ans: cached, status: st, reason: reason, ann: ann, pre: pre}, nil
			}
		}
		leader = lead
		if leader {
			// Release the waiters whatever happens below.
			defer func() { r.Cache.finish(k, key, ans, ok) }()
		}
	}

	// Overlap DevPrism scoring with the triage call so parallel workers do not
	// serialize behind DevPrism before dispatching triage, and cancel promptly
	// if triage drops the posting or fails.
	pre := r.startPreScore(ctx, rec)
	defer pre.abort()

	var err error
	ans, err = r.Triager.Triage(ctx, p)
	if err != nil {
		return readResult{}, fmt.Errorf("pipeline: triage %s: %w", key, err)
	}
	if noReading(ans) {
		return readResult{}, fmt.Errorf("%w: %s", ErrTriageUnavailable, key)
	}
	st, reason, semantic := r.Policy.evaluate(ans, p.Description)
	ok = st != posting.Unsure && len(partialOutageSlots(ans)) == 0
	ann := triageAnnotations(ans)
	if r.ModelID != "" {
		ann[AnnTriageModel] = r.ModelID
	}
	// The backends (and any in-line shadow) were asked about p itself: bind the
	// reading to that exact text. A copied reading above is not bound here, and
	// Advance forgets an earlier binding it does not set.
	bindText(ann, p, ledger.AnnTriageDescSHA256, ledger.AnnTriageTitleSHA256, ledger.AnnTriageLocationSHA256)
	if st == posting.Dropped {
		return readResult{ans: ans, status: st, reason: reason, ann: ann}, nil
	}
	attachBypassAnnotations(ann, out)
	return readResult{ans: ans, status: st, reason: reason, semanticUnsure: semantic, ann: ann, pre: pre.wait()}, nil
}

// preScore runs DevPrism ahead of or concurrently with triage when ScoreFirst
// is set. It returns the scoring annotations, or nil when scoring is off,
// cancelled, or failed; a non-cancellation failure is counted and never stops
// triage, and the score stage tries again later.
func (r *Runner) preScore(ctx context.Context, rec ledger.Record) map[string]string {
	if !r.ScoreFirst || r.SkipScoring || r.Scorer == nil || strings.TrimSpace(rec.Posting.Description) == "" {
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	ann, err := r.scoreAnnotations(ctx, rec)
	if err != nil {
		if ctx.Err() == nil {
			r.FailOpen.Note(CausePrescoreFailed)
		}
		return nil
	}
	return ann
}

// scoreStage is the Triaged/Unsure stage: the annotations and reason for the
// scored event. A posting already scored before triage is not scored twice;
// one with no description has nothing to score, and is left unranked rather
// than ranked zero.
func (r *Runner) scoreStage(ctx context.Context, rec ledger.Record) (map[string]string, string, error) {
	if r.ScoreFirst && (rec.Annotations[ledger.AnnCoverage] != "" || ledger.CoverageUnknown(rec)) {
		return nil, "scored", nil
	}
	if strings.TrimSpace(rec.Posting.Description) == "" {
		return nil, "scoring skipped: no description", nil
	}
	ann, err := r.scoreAnnotations(ctx, rec)
	return ann, "scored", err
}
