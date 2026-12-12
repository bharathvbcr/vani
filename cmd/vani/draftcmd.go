package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/draft"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/kbsync"
	"github.com/bharathvbcr/Vani/internal/suggest"
	"github.com/bharathvbcr/Vani/internal/track"
)

// maxDraftInput caps the request read from stdin. It carries a posting of
// draft.MaxPostingRunes in the worst UTF-8 case (4 bytes a rune), the same cap
// as `vani suggest`.
const maxDraftInput = 256 << 10

// draftInput is where `vani draft` reads its request. Tests replace it.
var draftInput io.Reader = os.Stdin

// draftProvider builds the metered provider for a draft. Tests replace it.
var draftProvider = func(ctx context.Context, w *wired) (llm.Provider, error) { return w.provider(ctx) }

// draftReply is the one JSON object `vani draft` writes.
type draftReply struct {
	Draft         string `json:"draft,omitempty"`
	Model         string `json:"model,omitempty"`
	EvidenceItems int    `json:"evidence_items,omitempty"`
	Error         string `json:"error,omitempty"`
	Code          string `json:"code,omitempty"`
	// Kind says what a draft.CodeUngrounded refusal found unbacked (draft.Kind*).
	Kind string `json:"kind,omitempty"`
	// Category is what a not_drafted refusal read the question as
	// (fieldtriage's work_authorization, self_identification, legal_consent).
	Category string `json:"category,omitempty"`
	// CompanyCheck is named, skipped, or empty. Skipped means the company was
	// empty, so the check did not run. Note says that in a sentence.
	CompanyCheck string `json:"company_check,omitempty"`
	Note         string `json:"note,omitempty"`
}

// Codes `vani draft` adds to draft's own.
const (
	codeConfig = "config"
	codeKB     = draft.CodeKB
)

// cmdDraft reads one draft request (JSON) on stdin and writes one reply (JSON)
// on stdout: {"draft","model","evidence_items"} or {"error","code"}. It spends
// from the same daily LLM ledger as the pipeline, so decide.daily_usd.llm caps
// both together.
func (e *env) cmdDraft(args []string) error {
	fs := e.newFlags("draft")
	if err := parse(fs, args); err != nil {
		return err
	}
	start := time.Now()
	res, code, err := e.draftOnce()
	reply := draftReply{Draft: res.Draft, Model: res.Model, EvidenceItems: res.EvidenceItems, CompanyCheck: res.CompanyCheck}
	if res.CompanyCheck == draft.CompanySkipped {
		reply.Note = draft.CompanySkippedNote
	}
	if err != nil {
		reply = draftReply{Error: err.Error(), Code: code, Kind: draft.KindOf(err), Category: draft.CategoryOf(err)}
	}
	e.recordOutcome(suggest.DraftOutcome(start, res, err, code))
	return e.writeReply(reply, err)
}

// recordOutcome appends one counts-only outcome to the state dir's
// suggest/outcomes.jsonl. It never fails a command: a log that cannot be
// written is a warning on stderr.
func (e *env) recordOutcome(o suggest.Outcome) {
	if err := suggest.AppendOutcome(e.stateDir, o); err != nil {
		fmt.Fprintf(e.stderr, "vani: outcome not recorded: %v\n", err)
	}
}

// errAlreadyReported exits 1 without a second message: the JSON reply carried
// it. `vani draft` and `vani suggest` share it.
var errAlreadyReported = errors.New("failed (reported on stdout as JSON)")

func (e *env) draftOnce() (draft.Result, string, error) {
	raw, err := io.ReadAll(io.LimitReader(draftInput, maxDraftInput+1))
	if err != nil {
		return draft.Result{}, draft.CodeBadRequest, fmt.Errorf("draft: read request: %w", err)
	}
	if len(raw) > maxDraftInput {
		return draft.Result{}, draft.CodeBadRequest, fmt.Errorf("draft: request larger than %d bytes", maxDraftInput)
	}
	var req draft.Request
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return draft.Result{}, draft.CodeBadRequest, fmt.Errorf("draft: request is not a draft request: %w", err)
	}
	if err := req.Validate(); err != nil {
		// bad_request, or not_drafted for a question Vani never drafts: refused
		// here, before the config is read or a provider is built.
		code := draft.CodeBadRequest
		var de *draft.Error
		if errors.As(err, &de) {
			code = de.Code
		}
		return draft.Result{}, code, err
	}

	cfg, err := e.loadPromptConfig(false)
	if err != nil {
		return draft.Result{}, codeConfig, err
	}
	if cfg.LLM.Provider == "" || cfg.LLM.Model == "" {
		return draft.Result{}, codeConfig, errors.New("draft: no llm provider is configured")
	}
	ctx, cancel := signalContext()
	defer cancel()

	w := &wired{cfg: cfg, stateDir: e.stateDir, warn: e.stderr}
	p, err := draftProvider(ctx, w)
	if err != nil {
		return draft.Result{}, codeConfig, err
	}
	d, code, err := e.drafterWith(ctx, cfg, p, 0)
	if err != nil {
		return draft.Result{}, code, err
	}
	res, err := d.Draft(ctx, req)
	if err != nil {
		code := draft.CodeProvider
		var de *draft.Error
		if errors.As(err, &de) {
			code = de.Code
		}
		return draft.Result{}, code, err
	}
	return res, "", nil
}

// drafterWith loads the knowledge-base evidence (when configured) and builds a
// drafter on p. timeout 0 is the package default. On failure it returns the
// reply code to report.
func (e *env) drafterWith(ctx context.Context, cfg config.Config, p llm.Provider, timeout time.Duration) (*draft.Drafter, string, error) {
	// Whichever way cfg was built, its note is checked before a prompt can be.
	if err := checkMotivationNotes(cfg.MotivationNotes); err != nil {
		return nil, codeConfig, err
	}
	hasIdent, code, err := e.loadIdentifyingMatcher(ctx, cfg, "draft")
	if err != nil {
		return nil, code, err
	}
	return e.drafterWithMatcher(ctx, cfg, p, timeout, hasIdent)
}

func (e *env) drafterWithMatcher(ctx context.Context, cfg config.Config, p llm.Provider, timeout time.Duration, hasIdent func(string) bool) (*draft.Drafter, string, error) {
	// Whichever way cfg was built, its note is checked before a prompt can be.
	if err := checkMotivationNotes(cfg.MotivationNotes); err != nil {
		return nil, codeConfig, err
	}
	var evidence []draft.Evidence
	if cfg.KB.Bank != "" && cfg.KB.RKB != "" {
		b, claims, el, err := eligibleBank(ctx, cfg)
		if err != nil {
			return nil, codeKB, fmt.Errorf("draft: %w", err)
		}
		fmt.Fprintf(e.stderr, "vani: draft: %s\n", eligibleSummary(cfg, el))
		evidence = draft.FromResolved(kbsync.ResolveBank(b, claims), el)
	} else {
		fmt.Fprintln(e.stderr, "vani: draft: kb.bank and kb.rkb are not configured; drafting without knowledge-base evidence")
	}
	d, err := draft.New(p, draft.Config{Model: cfg.LLM.Model, TargetSummary: cfg.TargetSummary, MotivationNotes: cfg.MotivationNotes, Timeout: timeout, HasIdentifying: hasIdent}, evidence)
	if err != nil {
		return nil, codeConfig, err
	}
	return d, "", nil
}

// loadIdentifyingMatcher loads owner identifying terms from track.WordsFile
// and merges them with Jarvis contact identifying words when Jarvis is
// configured. Fails closed with jarvisio.CodeUnavailable on Jarvis errors.
func (e *env) loadIdentifyingMatcher(ctx context.Context, cfg config.Config, cmd string) (func(string) bool, string, error) {
	words, err := track.LoadWords(track.Dir(cfg, e.stateDir))
	if err != nil {
		return nil, codeConfig, fmt.Errorf("%s: %w", cmd, err)
	}
	jarvisContacts, err := loadJarvisContacts(ctx, cmd)
	if err != nil {
		return nil, jarvisio.CodeUnavailable, err
	}
	return ownerWordsMatcher(words, jarvisContacts), "", nil
}

// ownerWordsMatcher returns a predicate matching the owner's identifying terms
// from track.WordsFile and any Jarvis contact identifying words, or nil when
// neither has terms.
func ownerWordsMatcher(words track.Words, jarvisContacts []autofill.Answer) func(string) bool {
	owner := words.OwnerOnly()
	jarvisMatch := autofill.IdentifyingMatcher(jarvisContacts)
	switch {
	case !owner.Personal && jarvisMatch == nil:
		return nil
	case !owner.Personal:
		return jarvisMatch
	case jarvisMatch == nil:
		return func(s string) bool { return len(owner.Found(s)) > 0 }
	default:
		return func(s string) bool { return len(owner.Found(s)) > 0 || jarvisMatch(s) }
	}
}
