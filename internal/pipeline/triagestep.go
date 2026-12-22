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
	// EscalateEnabled, EscalateBelowP, and EscalateModel carry the active
	// escalation shadow cache policy independently of ModelID. When
	// EscalateEnabled is true, ReadCache copies only non-outage "escalate"
	// shadows matching EscalateModel whose primary slot probability is below
	// EscalateBelowP. When EscalateEnabled is false, ReadCache omits all
	// "escalate" shadows so disabled runs never inherit stale shadows.
	EscalateEnabled bool
	EscalateBelowP  float64
	EscalateModel   string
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
	// DropShadow, when set, runs drop-candidate shadow checks on a ReadCache
	// hit so inherited primary readings still trigger drop_candidates shadow
	// checks without re-asking the primary backend or altering the drop.
	DropShadow func(ctx context.Context, p posting.Posting, ans decide.Answer) decide.Answer
	// OnTriaged, when set, is called after Runner.Advance finishes advancing a
	// posting that was freshly triaged by a backend, so asynchronous shadow
	// sampling can enqueue the posting without blocking primary triage or
	// racing with status transitions.
	OnTriaged func(p posting.Posting, ans decide.Answer)
	// DrainShadow, when set, closes and drains the asynchronous shadow worker
	// queue bounded by its configured shutdown drain timeout.
	DrainShadow func(ctx context.Context)
	// ShadowSampler holds the optional asynchronous shadow sampler attached to
	// this runner (opaque to pipeline; inspected by cmd/vani reporting).
	ShadowSampler any

	// Lexical is the optional Stage 1 pure-Go BM25/TF-IDF screening gate run
	// before paid triage. nil disables lexical screening.
	Lexical *LexicalGate
	// Escalate, when non-nil, runs the escalation tier against a primary
	// reading served from Cache. It only ever adds to Answer.Shadow and never
	// alters primary Slots or DropPolicy verdicts (Rule 7).
	Escalate func(ctx context.Context, p posting.Posting, ans decide.Answer) decide.Answer
}

// readResult is the outcome of the triage step for one live posting.
type readResult struct {
	ans            decide.Answer
	status         posting.Status
	reason         string
	semanticUnsure bool
	askedBackend   bool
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

// read decides what triage says about a live posting, in order: a title read
// that a rule drops, a description too short to read (kept, no paid call), a
// reading inherited from a matching posting, then the backends.
func (r *Runner) read(ctx context.Context, key posting.Key, rec ledger.Record) (readResult, error) {
	p := rec.Posting
	if r.Policy.ReadTitle != nil && strings.TrimSpace(p.Title) == "" {
		r.FailOpen.Note(CauseTitleUnread)
	}
	// An exclusion, or a title reading that a drop rule drops, ends triage
	// before any backend is asked; every other title reading is discarded and
	// the backends read the posting as before. When the description is too
	// short to read, exclusions and non-staff title drops still run, while a
	// staff_plus title reading abstains so the posting fails open as Unsure.
	// A protected posting (marked, or marks unreadable) skips exclusions and
	// title drops.
	if r.descriptionTooShort(p) {
		if r.Protect == nil || !r.Protect(key) {
			if why, ok := r.Policy.excluded(p); ok {
				ans := decide.Answer{Backend: ExcludeBackend}
				return readResult{ans: ans, status: posting.Dropped, reason: why, ann: triageAnnotations(ans)}, nil
			}
			if ans, reason, dropped := r.Policy.EvaluateTitle(p.Title, ""); dropped {
				return readResult{ans: ans, status: posting.Dropped, reason: reason, ann: triageAnnotations(ans)}, nil
			}
		}
		r.FailOpen.Note(CauseEmptyDescription)
		reason := "description empty or too short to read; triage skipped, kept unread"
		return readResult{status: posting.Unsure, reason: reason, semanticUnsure: false,
			ann: map[string]string{AnnTriageSkipped: CauseEmptyDescription}}, nil
	}
	if ans, reason, dropped := r.Policy.EvaluatePostingProtected(key, p, r.Protect); dropped {
		return readResult{ans: ans, status: posting.Dropped, reason: reason, ann: triageAnnotations(ans)}, nil
	}

	var (
		lexicalHoldout bool
		lexicalScore   float64
	)
	if r.Lexical != nil {
		dec := r.Lexical.Evaluate(key, p, r.Protect)
		switch dec.Outcome {
		case LexicalFailOpen:
			r.FailOpen.Note(dec.FailOpenCause)
		case LexicalScreened:
			return readResult{
				status:         posting.Unsure,
				reason:         dec.Reason,
				semanticUnsure: false,
				ann: map[string]string{
					AnnTriageSkipped: CauseLexicalScreened,
					AnnLexicalScore:  formatLexicalScore(dec.Score),
					AnnLexicalScreen: "screened",
				},
			}, nil
		case LexicalHoldout:
			lexicalHoldout = true
			lexicalScore = dec.Score
		}
	}

	var (
		k      string
		leader bool
		ans    decide.Answer
		ok     bool
	)
	if r.Cache != nil && r.ModelID != "" && !lexicalHoldout {
		k = readKey(p, r.ModelID)
		escPolicy := escalateCachePolicy{
			Enabled: r.EscalateEnabled,
			BelowP:  r.EscalateBelowP,
			Model:   r.EscalateModel,
		}
		cached, from, hit, lead, err := r.Cache.lookup(ctx, r.Ledger, key, k, r.ModelID, escPolicy)
		if err != nil {
			return readResult{}, err
		}
		if hit {
			// The drop rule runs again on the copied reading under today's
			// policy (the description guarding a staff_plus reading); an answer it
			// would now call unsure, partial-outage, failed, or missing a required
			// ranking slot is asked afresh.
			if st, reason, _ := r.Policy.evaluate(cached, p.Description); cacheableAnswer(r.Policy, cached, st) {
				if r.DropShadow != nil {
					cached = r.DropShadow(ctx, p, cached)
				}
				if r.Escalate != nil {
					cached = r.Escalate(ctx, p, cached)
				}
				ann := triageAnnotations(cached)
				ann[AnnTriageInheritedFrom] = string(from)
				ann[AnnTriageModel] = r.ModelID
				var pre map[string]string
				if st != posting.Dropped {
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
	ok = cacheableAnswer(r.Policy, ans, st) && !ans.EscalationCapped && !ans.Uncacheable
	ann := triageAnnotations(ans)
	if ans.EscalationCapped {
		ann[ledger.AnnTriageEscalationCapped] = "true"
	}
	if r.ModelID != "" {
		ann[AnnTriageModel] = r.ModelID
	}
	if ans.Uncacheable {
		ann[ledger.AnnTriageCacheSkip] = "true"
	}
	if lexicalHoldout {
		ann[AnnLexicalScore] = formatLexicalScore(lexicalScore)
		ann[AnnLexicalScreen] = "holdout"
		ann[AnnLexicalHoldout] = "true"
	}
	// The backends (and any in-line shadow) were asked about p itself: bind the
	// reading to that exact text. A copied reading above is not bound here, and
	// Advance forgets an earlier binding it does not set.
	bindText(ann, p, ledger.AnnTriageDescSHA256, ledger.AnnTriageTitleSHA256, ledger.AnnTriageLocationSHA256)
	if st == posting.Dropped {
		return readResult{ans: ans, status: st, reason: reason, askedBackend: true, ann: ann}, nil
	}
	return readResult{ans: ans, status: st, reason: reason, semanticUnsure: semantic, askedBackend: true, ann: ann, pre: pre.wait()}, nil
}

// hasFailedSlotAnswer reports whether any primary slot in a has a Failed reading.
func hasFailedSlotAnswer(a decide.Answer) bool {
	for _, sr := range a.Slots {
		if sr.Reading == decide.Failed {
			return true
		}
	}
	return false
}

// requiredSlotsComplete reports whether every slot in p.RequiredSlots is either
// Answered or structurally NotAsked in a.
func (p DropPolicy) requiredSlotsComplete(a decide.Answer) bool {
	for _, slot := range p.RequiredSlots {
		if slot == "" {
			continue
		}
		sr, ok := a.Slots[slot]
		if !ok {
			return false
		}
		if structuralNotAsked(sr) {
			continue
		}
		if sr.Reading != decide.Answered {
			return false
		}
	}
	return true
}

// cacheableAnswer reports whether a triage answer is complete enough to cache
// in memory or inherit from ReadCache: not Unsure, no partial outage, no Failed
// slot, and every required ranking slot complete (or structurally NotAsked).
func cacheableAnswer(p DropPolicy, a decide.Answer, st posting.Status) bool {
	if st == posting.Unsure || len(partialOutageSlots(a)) > 0 {
		return false
	}
	if hasFailedSlotAnswer(a) {
		return false
	}
	return p.requiredSlotsComplete(a)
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
