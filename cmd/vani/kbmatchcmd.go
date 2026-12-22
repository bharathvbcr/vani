package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/decide/kbmatch"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
	"github.com/bharathvbcr/Vani/internal/track"
	"github.com/bharathvbcr/decide"
)

// `vani kbmatch` asks a model, for the postings that lead the Jobs list, whether
// the work each describes is the work in the owner's knowledge base
// (internal/decide/kbmatch). The answers are kept beside the ledger and only
// order and explain: the ranker reads them as one more part (Rule 7). It runs
// only when asked, because it sends the posting, the target summary and a
// bounded view of the knowledge base to the model's provider and spends from a
// daily cap; `--dry-run` says what it would send and cost.
//
// Three models can take part, each doing what it is good at:
//   - the embedding model (EmbeddingGemma, on this machine) picks, for each
//     posting, the knowledge-base lines closest to it, so the question carries
//     the evidence that bears on that posting and is shorter;
//   - the decision model (Liquid D over OpenRouter, kbmatch.backend
//     "openrouter") or the llm (kbmatch.backend "llm", on kbmatch.model, else
//     llm.triage_model, else llm.model) reads the duties and answers.

const (
	defaultKBMatchTop  = 40
	maxKBMatchTop      = 500
	kbMatchStopAfter   = 3  // consecutive unreachable or unusable answers before the run stops
	kbMatchSaveEvery   = 10 // answers between saves
	kbMatchMinWords    = 30 // a posting with fewer words is too thin to judge
	kbMatchBytesPerTok = 4  // the rough byte-per-token ratio of English text, for the estimate
	kbMatchOverhead    = 400
	kbMatchTypicalOut  = 150 // a typical reply, thinking included, for the typical-cost line
)

// The seams tests replace.
var (
	// kbmatchProvider builds the metered llm provider.
	kbmatchProvider = func(ctx context.Context, w *wired) (llm.Provider, error) {
		return w.providerFor(ctx, config.WorkflowKBMatch)
	}
	// kbmatchEndpoint points the decision model's client at a test server; empty is OpenRouter.
	kbmatchEndpoint string
	// kbmatchLockWait is how long a run waits for another run's lock before it
	// says the store is busy.
	kbmatchLockWait = 10 * time.Second
	// kbmatchAfterOpen runs once the store is open (a seam for tests; a real run
	// does nothing here).
	kbmatchAfterOpen = func() {}
	// kbmatchDoer is the egress client the decision model's backend uses.
	kbmatchDoer = func(cfg config.Config) (egress.Doer, error) {
		return egress.New(decisionEgressConfig(cfg.AllowedHosts))
	}
	// kbmatchDecider builds the decision chain for backend (config.KBMatchLLM or
	// config.KBMatchOpenRouter) through the central router factory.
	kbmatchDecider = func(ctx context.Context, w *wired, backend string) (decide.Decider, error) {
		switch backend {
		case config.KBMatchLLM:
			return w.buildDecisionRouter(ctx, decisionProfile{
				Name:         "kbmatch-llm",
				Tiers:        []decisionTier{tierLLM},
				ProviderFunc: kbmatchProvider,
				LLMModel:     cmp.Or(w.cfg.ResolveLLMWorkflow(config.WorkflowKBMatch).Model, w.cfg.KBMatchModel()),
				LogErrors:    true,
			})
		case config.KBMatchOpenRouter:
			return w.buildDecisionRouter(ctx, decisionProfile{
				Name:         "kbmatch-decision",
				Workflow:     config.WorkflowKBMatch,
				Tiers:        []decisionTier{tierDecision},
				Descriptions: kbmatch.Descriptions(),
				Instructions: kbmatch.Instructions(),
				Endpoint:     kbmatchEndpoint,
				DoerFunc:     kbmatchDoer,
				LogErrors:    true,
			})
		}
		return nil, fmt.Errorf("kbmatch: unknown backend %q", backend)
	}
	// kbmatchFocus opens the embedding model and returns the function that picks a
	// posting's closest knowledge-base lines, and what closes it. An error means
	// the run goes on with the full digest.
	// Its closer is openEmbedderForExit's (only `vani kbmatch run` reaches
	// here, and it exits when the run ends): errEmbedStillRunning means an Embed
	// a focus call abandoned was still running, and the close is deferred to its
	// return instead of held up; errEmbedCloseSlow means the close itself was
	// slow and is left to finish as the process exits.
	// When the score cache cannot be opened, nothing has embedded and the run
	// does not exit: it goes on with the full digest. The close is started at
	// once and waited for at most exitCloseBound; a slower close keeps running
	// in the background while the run continues (nothing else in the process
	// opens the model), and its eventual error goes to reportLateCloseError. A
	// non-nil close status is appended to the returned error (closeNote), which
	// keeps the cache error as its cause; a clean close returns the cache error
	// as it is.
	kbmatchFocus = func(ctx context.Context, cfg config.Config, stateDir string, prof semantic.Profile) (func(context.Context, posting.Posting) ([]kbmatch.Focus, error), func() error, error) {
		if !cfg.SemanticOn() {
			return nil, nil, errors.New("semantic matching is off (no semantic.snapshot or kb.bank)")
		}
		emb, closeEmb, err := openEmbedderForExit(ctx, cfg)
		if err != nil {
			return nil, nil, err
		}
		m, _, err := openScoreCache(emb, prof, semanticDir(stateDir))
		if err != nil {
			if cerr := closeEmb(); cerr != nil {
				return nil, nil, fmt.Errorf("%w; %s", err, closeNote(cerr))
			}
			return nil, nil, err
		}
		focus := func(ctx context.Context, p posting.Posting) ([]kbmatch.Focus, error) {
			ns, err := m.Nearest(ctx, semantic.Doc{Key: string(p.Key), Title: p.Title, Description: p.Description}, kbmatch.MaxFocus)
			if err != nil {
				return nil, err
			}
			out := make([]kbmatch.Focus, len(ns))
			for i, n := range ns {
				out[i] = kbmatch.Focus{Label: n.Label, Text: n.Text}
			}
			return out, nil
		}
		return focus, closeEmb, nil
	}
)

func (e *env) kbmatchPath() string { return filepath.Join(e.stateDir, kbmatch.FileName) }

func (e *env) cmdKBMatch(args []string) error {
	if len(args) == 0 {
		return usagef("kbmatch: expected subcommand \"run\" or \"status\"")
	}
	switch args[0] {
	case "run":
		return e.kbmatchRun(args[1:])
	case "status":
		return e.kbmatchStatus(args[1:])
	}
	return usagef("kbmatch: unknown subcommand %q", args[0])
}

// kbmatchSetup is what a run and a status both need: the config, the knowledge
// base's profile and digest, and the normalized target summary. send is true
// for a path that may send the digest (a run, a dry run included): it refuses a
// missing identifying-words file unless allowMissing. words is that file's
// state as the reply records it.
func (e *env) kbmatchSetup(send, allowMissing bool) (cfg config.Config, prof semantic.Profile, d kbmatch.Digest, summary, words string, err error) {
	cfg, err = e.loadConfig()
	if err != nil {
		return cfg, semantic.Profile{}, kbmatch.Digest{}, "", "", err
	}
	w, words, err := kbmatchWords(cfg, e.stateDir, send, allowMissing)
	if err != nil {
		return cfg, semantic.Profile{}, kbmatch.Digest{}, "", words, err
	}
	prof, d, summary, err = kbmatchDigest(cfg, w)
	return cfg, prof, d, summary, words, err
}

// The identifying-words file's state, as kb_match replies record it
// (identifying_words): loaded (the owner's terms and the built-in list),
// empty (the file has no terms: the built-in list alone; a send path refuses it
// as it does a missing file, and with the flag records empty_allowed), missing (no file:
// the built-in list alone; a send path refuses it unless
// --allow-missing-identifying-words, and then records missing_allowed).
const (
	kbWordsLoaded         = "loaded"
	kbWordsEmpty          = "empty"
	kbWordsMissing        = "missing"
	kbWordsMissingAllowed = "missing_allowed"
	kbWordsEmptyAllowed   = "empty_allowed"
)

// kbAllowMissingFlag is the flag a send path takes to send with the built-in
// list alone when the owner's file does not exist or has no terms. It never lifts an unreadable,
// oversized or malformed file: that refuses whatever the flag says, since the
// file may be the owner's list cut short.
const kbAllowMissingFlag = "allow-missing-identifying-words"

// kbmatchWords loads the identifying-word list the knowledge base is redacted
// with: the owner's track.WordsFile in the tracks directory on top of the
// built-in list. An unreadable file is an error everywhere. A missing one is an
// error on a send path unless allowMissing; a read-only path (the ranking's
// lookup, kbmatch status) uses the built-in list alone, which is what such a
// send would have used, so their digests agree.
func kbmatchWords(cfg config.Config, stateDir string, send, allowMissing bool) (track.Words, string, error) {
	dir := track.Dir(cfg, stateDir)
	w, err := track.LoadWords(dir)
	if err != nil {
		return track.Words{}, "", fmt.Errorf("kbmatch: the identifying-words list: %w; the knowledge base is not sent without it", err)
	}
	// A file that exists but holds no terms (blank, or only comments) removes
	// exactly what a missing one does, so a send path treats the two alike.
	switch {
	case w.Personal:
		return w, kbWordsLoaded, nil
	case send && !allowMissing && w.Missing:
		return track.Words{}, kbWordsMissing, fmt.Errorf("kbmatch: there is no %s in %s, so the owner's identifying terms cannot be removed from the knowledge base; nothing is sent (add the file, or pass --%s to send with the built-in list alone)",
			track.WordsFile, dir, kbAllowMissingFlag)
	case send && !allowMissing:
		return track.Words{}, kbWordsEmpty, fmt.Errorf("kbmatch: %s in %s has no terms (blank or only comments), so the owner's identifying terms cannot be removed from the knowledge base; nothing is sent (add the terms, or pass --%s to send with the built-in list alone)",
			track.WordsFile, dir, kbAllowMissingFlag)
	case send && w.Missing:
		return w, kbWordsMissingAllowed, nil
	case send:
		return w, kbWordsEmptyAllowed, nil
	case w.Missing:
		return w, kbWordsMissing, nil
	}
	return w, kbWordsEmpty, nil
}

// kbmatchDigest is the knowledge base as a kb_match question carries it, read
// only through eligibleBank (semanticProfile), which fails closed, redacted with
// w (kbmatch.DigestOf), and the normalized target summary. `vani kbmatch`,
// `vani teacher --task kb_match` and the ranking's lookup all build it here, so
// the digest a stored answer was asked under is the digest the lookup finds.
func kbmatchDigest(cfg config.Config, w track.Words) (semantic.Profile, kbmatch.Digest, string, error) {
	if track.Blank(cfg.TargetSummary) {
		return semantic.Profile{}, kbmatch.Digest{}, "", errors.New("kbmatch: the config has no target_summary to judge the postings against")
	}
	summary, err := jdtriage.NormalizeSummary(cfg.TargetSummary)
	if err != nil {
		return semantic.Profile{}, kbmatch.Digest{}, "", err
	}
	ctx, cancel := boundedKBContext()
	defer cancel()
	prof, err := semanticProfile(ctx, cfg)
	if err != nil {
		return semantic.Profile{}, kbmatch.Digest{}, "", fmt.Errorf("kbmatch: the knowledge base: %w", err)
	}
	d, err := kbmatch.DigestOf(prof, w)
	if err != nil {
		return semantic.Profile{}, kbmatch.Digest{}, "", err
	}
	return prof, d, summary, nil
}

// kbmatchCandidate is a posting to ask about and where it stands.
type kbmatchCandidate struct {
	rec      ledger.Record
	priority float64
	text     string // kbmatch.TextSHA256
}

// kbmatchCandidates are the browsable postings the model has not read in their
// current form, best first by priority, at most top. A mismatch reading, a
// posting too thin to judge and one already answered under the same text and
// digest are left out; the counts say how many were left out why.
func kbmatchCandidates(snap ledger.Snapshot, m map[posting.Key]marks.Entry, in *insight, st *kbmatch.Store, d kbmatch.Digest, summary string, top int) (out []kbmatchCandidate, mismatch, thin, current int) {
	for _, r := range snap.Records {
		if !jobview.InView("all", r, m[r.Key].Mark) {
			continue
		}
		// The fit the ranking uses (SlotFor), so a mismatch the escalation overturned
		// is asked about and one it found is not.
		if strings.HasPrefix(in.rc.SlotFor(r, "role_fit").Value, "mismatch_") {
			mismatch++
			continue
		}
		if len(strings.Fields(r.Posting.Description)) < kbMatchMinWords {
			thin++
			continue
		}
		text := kbmatch.TextSHA256(r.Posting, summary, d)
		if _, ok := st.Lookup(string(r.Key), d.SHA256, text); ok {
			current++
			continue
		}
		out = append(out, kbmatchCandidate{rec: r, priority: in.rc.ScoreOf(r).Score, text: text})
	}
	slices.SortStableFunc(out, func(a, b kbmatchCandidate) int {
		return cmp.Or(cmp.Compare(b.priority, a.priority), cmp.Compare(a.rec.Key, b.rec.Key))
	})
	if len(out) > top {
		out = out[:top]
	}
	return out, mismatch, thin, current
}

// kbmatchPrices are the per-token prices (nano-USD) the llm backend would be
// metered at for model: the provider's own table when it publishes one for the
// model, else the configured prices (which meter the configured model, and any
// model the table does not know). source says which.
func kbmatchPrices(cfg config.Config, model string) (in, out int64, source string, err error) {
	p, prov, fromTable, err := resolvePrices(cfg, model)
	if err != nil {
		return 0, 0, "the configured llm prices", err
	}
	if fromTable {
		return p.Rates.Input, p.Rates.Output, fmt.Sprintf("%s's published rates for %s", providerDisplayName(prov), model), nil
	}
	return p.Rates.Input, p.Rates.Output, "the configured llm prices", nil
}

func (e *env) kbmatchRun(args []string) error {
	fs := e.newFlags("kbmatch run")
	top := fs.Int("top", defaultKBMatchTop, fmt.Sprintf("ask about at most this many postings, best first by priority (1-%d)", maxKBMatchTop))
	dry := fs.Bool("dry-run", false, "say what would be sent and the most it could cost, and ask nothing")
	backendFlag := fs.String("backend", "", "llm, or openrouter for the decision model (default kbmatch.backend, else llm)")
	modelFlag := fs.String("model", "", "the llm model that answers (default kbmatch.model, else llm.triage_model, else llm.model)")
	noRetrieve := fs.Bool("no-retrieve", false, "do not have the embedding model pick the closest knowledge-base lines; send the full digest")
	allowMissing := fs.Bool(kbAllowMissingFlag, false, "send with the built-in identifying-words list alone when the tracks directory has no "+track.WordsFile+", or one with no terms (without it, either refuses)")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout: the plan, the estimate and what was asked (the text goes to stderr)")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *top < 1 || *top > maxKBMatchTop {
		return usagef("kbmatch run: --top must be 1-%d", maxKBMatchTop)
	}
	jr := &kbmatchRunReply{DryRun: *dry}
	err := e.textToStderr(*asJSON, func() error {
		return e.kbmatchRunBody(jr, *top, *dry, *backendFlag, *modelFlag, *noRetrieve, *allowMissing)
	})
	if !*asJSON {
		return err
	}
	return e.reply(true, jr, err, nil)
}

// kbmatchRunReply is `vani kbmatch run --json`. Plan is set once the
// candidates are chosen; Result once questions were asked (a dry run never
// has one). A run that stopped carries the failure beside them.
type kbmatchRunReply struct {
	DryRun bool `json:"dry_run"`
	// IdentifyingWords is the identifying-words file's state (kbWords*), set
	// whenever the file was looked at, a refusal included; Redactions is how
	// many terms the digest had removed (never which).
	IdentifyingWords string            `json:"identifying_words,omitempty"`
	Redactions       int               `json:"redactions"`
	Plan             *kbmatchPlanJSON  `json:"plan,omitempty"`
	Result           *kbmatchAskResult `json:"result,omitempty"`
	failure
}

type kbmatchPlanJSON struct {
	Candidates int    `json:"candidates"`
	Mismatch   int    `json:"left_out_mismatch"`
	Thin       int    `json:"left_out_thin"`
	Current    int    `json:"left_out_answered"`
	Backend    string `json:"backend"`
	Model      string `json:"model"`
	Retrieve   bool   `json:"retrieve"`
	// InputTokens is the most the questions carry; a focused one is shorter.
	InputTokens int64 `json:"input_tokens"`
	// The llm backend's estimate, when its prices are known: TypicalUSD at a
	// typical reply, MaxUSD at every reply's full budget. PriceSource names
	// where the prices came from.
	TypicalUSD  *float64 `json:"typical_usd,omitempty"`
	MaxUSD      *float64 `json:"max_usd,omitempty"`
	PriceSource string   `json:"price_source,omitempty"`
	DailyCapUSD float64  `json:"daily_cap_usd"`
}

// kbmatchAskResult is what kbmatchAsk did.
type kbmatchAskResult struct {
	Asked    int            `json:"asked"`
	Answered int            `json:"answered"`
	ByValue  map[string]int `json:"by_value"`
	NotRead  int            `json:"not_read"`
	Focused  int            `json:"focused"`
	Stopped  string         `json:"stopped,omitempty"`
	// Dropped is how many of the oldest stored answers were let go to keep the
	// store under its byte limit; absent when none were.
	Dropped int `json:"dropped,omitempty"`
}

// warnProfileIssues surfaces silent profile truncation or invalid stack fields
// on stderr so knowledge-base data loss is never hidden.
func warnProfileIssues(w io.Writer, prof semantic.Profile) {
	if prof.Truncated {
		fmt.Fprintf(w, "vani: knowledge-base profile exceeded %d chunks (%d dropped); some entries will not be embedded or digested\n",
			semantic.MaxProfileChunks, prof.DroppedChunks)
	}
	if len(prof.SkippedStacks) > 0 {
		parts := make([]string, 0, len(prof.SkippedStacks))
		for _, s := range prof.SkippedStacks {
			parts = append(parts, fmt.Sprintf("%s: %s", s.EntryID, s.Err))
		}
		fmt.Fprintf(w, "vani: knowledge-base profile skipped %d invalid stack field(s) (%s)\n",
			len(prof.SkippedStacks), strings.Join(parts, "; "))
	}
}

func (e *env) kbmatchRunBody(jr *kbmatchRunReply, top int, dry bool, backendFlag, modelFlag string, noRetrieve, allowMissing bool) error {
	cfg, prof, digest, summary, words, err := e.kbmatchSetup(true, allowMissing)
	jr.IdentifyingWords = words
	if err != nil {
		return err
	}
	warnProfileIssues(e.stderr, prof)
	jr.Redactions = digest.Redactions
	// Every question shares the summary and the digest: a term surviving in
	// either stops the run here, a dry run included, before anything is asked.
	if err := kbmatch.CheckOwner(summary, digest); err != nil {
		return err
	}
	if backendFlag != "" {
		// EffectiveBackend reads the old name "jev" as openrouter.
		b := config.KBMatch{Backend: backendFlag}.EffectiveBackend()
		if b != config.KBMatchLLM && b != config.KBMatchOpenRouter {
			return usagef("kbmatch run: --backend must be %q or %q", config.KBMatchLLM, config.KBMatchOpenRouter)
		}
		cfg.KBMatch.Backend = b
	}
	if modelFlag != "" {
		cfg.KBMatch.Model = modelFlag
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("kbmatch: %w", err)
	}
	backend, model := cfg.KBMatch.EffectiveBackend(), ""
	if backendFlag == "" {
		if wf := cfg.ResolveWorkflow(config.WorkflowKBMatch); wf.Overridden {
			switch wf.BackendKind {
			case config.BackendKindDecision:
				backend = config.KBMatchOpenRouter
			case config.BackendKindLLM:
				backend = config.KBMatchLLM
			}
		}
	}
	switch backend {
	case config.KBMatchLLM:
		kbLLM := cfg.ResolveLLMWorkflow(config.WorkflowKBMatch)
		if !kbLLM.Configured() {
			return errors.New("kbmatch: no llm provider is configured (or use --backend openrouter)")
		}
		model = kbLLM.Model
		if modelFlag != "" {
			model = modelFlag
		}
	case config.KBMatchOpenRouter:
		model = cfg.ResolveDecisionWorkflow(config.WorkflowKBMatch).Model
	}

	snap, m, err := e.jobsState()
	if err != nil {
		return err
	}
	// A run that will ask takes the run lock before it reads the store, so what it
	// reads is what no other run can change before it saves, and the corrupt-store
	// removal only ever happens under the lock. A dry run takes no lock, removes
	// nothing and starts from an empty store in memory.
	ctx, cancel := signalContext()
	defer cancel()
	var store *kbmatch.Store
	var recovered error
	if dry {
		store, err = kbmatch.OpenStore(e.kbmatchPath())
		if errors.Is(err, kbmatch.ErrCorrupt) {
			recovered = err
			store, err = kbmatch.NewStore(e.kbmatchPath()), nil
		}
	} else {
		var unlock func()
		store, unlock, recovered, err = kbmatch.OpenLocked(ctx, e.kbmatchPath(), kbmatchLockWait)
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return fmt.Errorf("kbmatch: interrupted while waiting for another run to release the store; nothing was asked: %w", err)
		}
		if errors.Is(err, kbmatch.ErrBusy) {
			return fmt.Errorf("kbmatch: another run is using the store (waited %s); try again when it finishes: %w", kbmatchLockWait, err)
		}
		if err == nil {
			defer unlock()
		}
	}
	if err != nil {
		return err
	}
	if recovered != nil {
		// Nothing in it is irreplaceable: the model can be asked again.
		if dry {
			fmt.Fprintf(e.stderr, "vani: kbmatch store unreadable (%v); a real run would start it again\n", recovered)
		} else {
			fmt.Fprintf(e.stderr, "vani: kbmatch store unreadable (%v); starting it again\n", recovered)
		}
	}
	kbmatchAfterOpen()
	in, err := e.newInsight(jobinsight.DefaultScoreHalfLifeDays, snap, m)
	if err != nil {
		return err
	}
	cands, mismatch, thin, current := kbmatchCandidates(snap, m, in, store, digest, summary, top)

	var inBytes int
	for _, c := range cands {
		// Prepare, like a send: the estimate is of the bytes that would go.
		q, _, perr := kbmatch.Prepare(c.rec.Posting, summary, digest, nil)
		if perr != nil {
			return perr
		}
		inBytes += len(q.Context) + len(q.Prompt) + kbMatchOverhead
	}
	inTok := int64(inBytes / kbMatchBytesPerTok)
	retrieve := !noRetrieve && cfg.SemanticOn()
	jr.Plan = &kbmatchPlanJSON{Candidates: len(cands), Mismatch: mismatch, Thin: thin, Current: current, Backend: backend, Model: model,
		Retrieve: retrieve, InputTokens: inTok, DailyCapUSD: cfg.Decide.DailyUSD.LLM}
	if backend == config.KBMatchOpenRouter {
		jr.Plan.DailyCapUSD = cfg.Decide.DailyUSD.OpenRouter
	}
	fmt.Fprintf(e.stdout, "kbmatch: %d postings to ask about (left out: %d mismatch readings, %d too thin, %d already answered)\n", len(cands), mismatch, thin, current)
	where := cfg.LLM.Provider + " model " + model
	if backend == config.KBMatchOpenRouter {
		where = decisionWhere(cfg.Decide) + " decision model " + model
	}
	view := fmt.Sprintf("a %d-byte digest of your knowledge base", len(digest.Text))
	if retrieve {
		view = fmt.Sprintf("a %d-byte compact digest of your knowledge base plus up to %d lines of it that the embedding model finds closest to that posting", len(digest.Compact), kbmatch.MaxFocus)
	}
	fmt.Fprintf(e.stdout, "kbmatch: each question carries the posting, your target summary and %s (titles, stack terms and bullets, with employers, dates, places and contact details already removed), sent to %s\n", view, where)
	fmt.Fprintf(e.stdout, "kbmatch: %d identifying term(s) were removed from the knowledge base before sending (identifying-words file: %s)\n", digest.Redactions, words)
	switch backend {
	case config.KBMatchOpenRouter:
		fmt.Fprintf(e.stdout, "kbmatch: about %d input tokens at most (focused questions are shorter); charged to the openrouter cap ($%.2f a day)\n", inTok, cfg.Decide.DailyUSD.OpenRouter)
	default:
		pin, pout, source, perr := kbmatchPrices(cfg, model)
		if perr == nil {
			capUSD := float64(inTok*pin+int64(len(cands))*int64(llmbackend.DefaultMaxTokens+llmbackend.ReasoningHeadroom)*pout) / 1e9
			typical := float64(inTok*pin+int64(len(cands))*kbMatchTypicalOut*pout) / 1e9
			jr.Plan.TypicalUSD, jr.Plan.MaxUSD, jr.Plan.PriceSource = &typical, &capUSD, source
			fmt.Fprintf(e.stdout, "kbmatch: about %d input tokens at most (focused questions are shorter); %s: typically about $%.3f, at most $%.3f counting every reply at its full budget (daily cap $%.2f)\n", inTok, source, typical, capUSD, cfg.Decide.DailyUSD.LLM)
		}
	}
	if dry || len(cands) == 0 {
		return nil
	}

	w := &wired{cfg: cfg, stateDir: e.stateDir, warn: e.stderr}
	d, err := kbmatchDecider(ctx, w, backend)
	if err != nil {
		return err
	}
	var rec *kbmatchRecorder
	if cfg.KBMatch.RecordReadings {
		var release func()
		if rec, release, err = newKBMatchRecorder(ctx, e.stateDir, summary, digest, model, d); err != nil {
			return err
		}
		defer release()
		d = rec
		fmt.Fprintf(e.stdout, "kbmatch: each reading is also kept as a teacher row (hashes and the reading only, no posting or knowledge-base text) in %s\n", eval.TeacherFile)
	}
	j := kbmatch.Judge{D: d, Target: summary, Digest: digest}
	if retrieve {
		focus, closeFocus, ferr := kbmatchFocus(ctx, cfg, e.stateDir, prof)
		if ferr != nil {
			fmt.Fprintf(e.stderr, "vani: the embedding model could not pick evidence (%s); sending the full digest\n", oneLine(ferr.Error(), 600))
		} else {
			defer func() {
				if err := closeFocus(); err != nil {
					fmt.Fprintf(e.stderr, "vani: kbmatch: %s\n", closeNote(err))
				}
			}()
			j.Focus = focus
		}
	}
	jr.Result = &kbmatchAskResult{}
	return e.kbmatchAsk(ctx, j, store, cands, digest, backend, model, rec, jr.Result)
}

// kbmatchRecorder is a decide.Decider that keeps the question and answer of
// the call in flight, so kbmatchAsk can file the reading as a teacher row. It
// asks one question at a time (kbmatchAsk is sequential) and selects fullTask
// or focusedTask based on the layout of the question actually sent.
type kbmatchRecorder struct {
	inner       decide.Decider
	store       *eval.TeacherStore
	fullTask    eval.TeacherTask
	focusedTask eval.TeacherTask
	model       string
	p           posting.Posting
	q           decide.Question
	a           decide.Answer
	got         bool
	recorded    int
}

// newKBMatchRecorder opens the teacher readings log under its run lock. Both
// full-digest and compact-plus-focus prompt hashes are prepared so each reading
// is tagged with the exact layout sent. release drops the lock.
func newKBMatchRecorder(ctx context.Context, stateDir, summary string, d kbmatch.Digest, model string, inner decide.Decider) (*kbmatchRecorder, func(), error) {
	fullTask, err := teacherKBMatchTask(summary, d, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("kbmatch: record readings: %w", err)
	}
	focusedPrompt, err := teacherKBMatchPromptHash(d, summary, true)
	if err != nil {
		return nil, nil, fmt.Errorf("kbmatch: record readings: %w", err)
	}
	focusedTask := fullTask
	focusedTask.Prompt = focusedPrompt
	path := filepath.Join(stateDir, eval.TeacherFile)
	unlock, err := eval.LockTeacher(ctx, path, teacherLockWait)
	if err != nil {
		return nil, nil, fmt.Errorf("kbmatch: record readings: %w", err)
	}
	store, err := eval.OpenTeacherStore(path)
	if err != nil {
		unlock()
		return nil, nil, fmt.Errorf("kbmatch: record readings: %w", err)
	}
	return &kbmatchRecorder{inner: inner, store: store, fullTask: fullTask, focusedTask: focusedTask, model: model}, unlock, nil
}

func (r *kbmatchRecorder) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	a, err := r.inner.Decide(ctx, q)
	if err == nil {
		r.q, r.a, r.got = q, a, true
	}
	return a, err
}

// begin starts a posting's question. A nil recorder does nothing.
func (r *kbmatchRecorder) begin(p posting.Posting) {
	if r != nil {
		r.p, r.got = p, false
	}
}

// commit files the reading the backend gave for the posting begun, an
// abstention included, unless the same reading is already stored. Nothing was
// asked (a refusal before sending, a backend error) means nothing to file.
func (r *kbmatchRecorder) commit() error {
	if r == nil || !r.got {
		return nil
	}
	r.got = false
	task := r.fullTask
	if kbmatch.IsFocusedQuestion(r.q) {
		task = r.focusedTask
	}
	if r.store.Has(r.p.Key, task.Ident(r.p, r.model)) {
		return nil
	}
	if err := r.store.Append(task.Row(r.p, r.model, r.q, r.a, now())); err != nil {
		return fmt.Errorf("kbmatch: record reading: %w", err)
	}
	r.recorded++
	return nil
}

// kbmatchAsk asks about each candidate in turn, keeps what was answered and
// saves as it goes. It stops when the context ends or after kbMatchStopAfter
// answers in a row went unread because the backend was unreachable or gave
// nothing usable (a spent budget, a revoked key): the rest would fail the same
// way. A model that abstained on one thin posting is not such a failure.
func (e *env) kbmatchAsk(ctx context.Context, j kbmatch.Judge, st *kbmatch.Store, cands []kbmatchCandidate, d kbmatch.Digest, backend, model string, rec *kbmatchRecorder, res *kbmatchAskResult) error {
	counts := map[string]int{}
	var asked, answered, unread, streak, sinceSave, focused int
	var stopped string
	// Whatever the run's end (an error return included, which --json still
	// prints), the result says what was asked, answered and kept; and when Save
	// let paid answers go, the store reports it and the owner is told here, to
	// the stream the other progress lines use (stderr under --json) and in the
	// JSON result.
	defer func() {
		*res = kbmatchAskResult{Asked: asked, Answered: answered, ByValue: counts, NotRead: unread, Focused: focused, Stopped: stopped}
		if n := st.Dropped(); n > 0 {
			res.Dropped = n
			fmt.Fprintf(e.stdout, "kbmatch: dropped %d oldest answer(s) to keep the store under %d MiB\n", n, kbmatch.MaxFileBytes>>20)
		}
	}()
	save := func() error {
		if sinceSave == 0 {
			return nil
		}
		sinceSave = 0
		return st.Save()
	}
	// keep puts an answer into the store and counts it; it is the one place an
	// answer is kept, whether the run goes on or stops on a teacher-row failure.
	keep := func(c kbmatchCandidate, v kbmatch.Verdict) error {
		mode := kbmatch.ModeFull
		if v.Focused {
			mode = kbmatch.ModeFocused
		}
		if err := st.Put(string(c.rec.Key), kbmatch.Entry{Value: v.Value, Model: model, KB: d.SHA256, Text: c.text, At: now(), P: v.P, Backend: backend, Mode: mode}); err != nil {
			return err
		}
		sinceSave++
		answered++
		counts[v.Value]++
		if v.Focused {
			focused++
		}
		return nil
	}
	for _, c := range cands {
		if ctx.Err() != nil {
			stopped = "interrupted"
			break
		}
		asked++
		rec.begin(c.rec.Posting)
		v, err := j.Ask(ctx, c.rec.Posting)
		if rerr := rec.commit(); rerr != nil {
			// The model answered and was paid: keep that answer before
			// stopping on the teacher row, so the next run does not ask again.
			if err == nil {
				if kerr := keep(c, v); kerr != nil {
					return errors.Join(rerr, kerr)
				}
			} else {
				unread++
			}
			if serr := save(); serr != nil {
				return errors.Join(rerr, serr)
			}
			return rerr
		}
		var ident *kbmatch.IdentifyingError
		if errors.Is(err, kbmatch.ErrNoRedactor) || errors.As(err, &ident) {
			// Not sent. Keep what was answered and stop: it is not a backend
			// outage to count toward the streak, and the next question would carry
			// the same knowledge base.
			asked--
			if serr := save(); serr != nil {
				return serr
			}
			return err
		}
		if err != nil {
			unread++
			if rd, ok := kbmatch.ReadingOf(err); ok && rd == decide.Abstained {
				streak = 0
				continue
			}
			if streak++; streak >= kbMatchStopAfter {
				stopped = fmt.Sprintf("the last %d questions got no usable answer (see the warnings above)", streak)
				break
			}
			continue
		}
		streak = 0
		if err := keep(c, v); err != nil {
			return err
		}
		if sinceSave >= kbMatchSaveEvery {
			if err := save(); err != nil {
				return err
			}
		}
	}
	if err := save(); err != nil {
		return err
	}
	var parts []string
	for _, o := range jobinsight.KBMatchOrder {
		parts = append(parts, fmt.Sprintf("%s %d", o, counts[o]))
	}
	fmt.Fprintf(e.stdout, "kbmatch: asked %d, answered %d (%s), not read %d; %d of the questions carried embedding-picked evidence\n", asked, answered, strings.Join(parts, ", "), unread, focused)
	if rec != nil {
		fmt.Fprintf(e.stdout, "kbmatch: kept %d new teacher row(s) in %s\n", rec.recorded, eval.TeacherFile)
	}
	if stopped != "" {
		fmt.Fprintf(e.stdout, "kbmatch: stopped: %s\n", stopped)
		return errors.New("kbmatch: " + stopped)
	}
	return nil
}

// kbmatchStatusReply is `vani kbmatch status --json`. Current counts the
// answers that still hold for a listed posting, by answer value; Stale is the
// rest of what is kept.
type kbmatchStatusReply struct {
	Kept         int            `json:"kept"`
	Current      int            `json:"current"`
	ByValue      map[string]int `json:"by_value"`
	Stale        int            `json:"stale"`
	DigestSHA256 string         `json:"digest_sha256"`
	DigestBytes  int            `json:"digest_bytes"`
	// IdentifyingWords and Redactions are as in kbmatchRunReply: the digest
	// status compares against is the redacted one a run would send.
	IdentifyingWords string `json:"identifying_words"`
	Redactions       int    `json:"redactions"`
}

func (e *env) kbmatchStatus(args []string) error {
	fs := e.newFlags("kbmatch status")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout")
	if err := parse(fs, args); err != nil {
		return err
	}
	out, err := e.kbmatchStatusOf()
	return e.reply(*asJSON, out, err, func() {
		var parts []string
		for _, o := range jobinsight.KBMatchOrder {
			parts = append(parts, fmt.Sprintf("%s %d", o, out.ByValue[o]))
		}
		fmt.Fprintf(e.stdout, "kbmatch: %d answers kept, %d current (%s), %d out of date or for postings no longer listed\n", out.Kept, out.Current, strings.Join(parts, ", "), out.Stale)
		fmt.Fprintf(e.stdout, "knowledge-base digest %s (%d bytes), %d identifying term(s) removed (identifying-words file: %s)\n", out.DigestSHA256[:12], out.DigestBytes, out.Redactions, out.IdentifyingWords)
	})
}

func (e *env) kbmatchStatusOf() (kbmatchStatusReply, error) {
	// Status sends nothing: a missing words file reads with the built-in list,
	// as a run allowed to proceed without it would.
	_, prof, digest, summary, words, err := e.kbmatchSetup(false, false)
	if err != nil {
		return kbmatchStatusReply{}, err
	}
	warnProfileIssues(e.stderr, prof)
	st, err := kbmatch.OpenStore(e.kbmatchPath())
	if err != nil {
		return kbmatchStatusReply{}, err
	}
	snap, m, err := e.jobsState()
	if err != nil {
		return kbmatchStatusReply{}, err
	}
	var current int
	byValue := map[string]int{}
	for _, r := range snap.Records {
		if !jobview.InView("all", r, m[r.Key].Mark) {
			continue
		}
		if en, ok := st.Lookup(string(r.Key), digest.SHA256, kbmatch.TextSHA256(r.Posting, summary, digest)); ok {
			current++
			byValue[en.Value]++
		}
	}
	for _, o := range jobinsight.KBMatchOrder {
		byValue[o] += 0 // every value appears, a zero included
	}
	return kbmatchStatusReply{Kept: st.Len(), Current: current, ByValue: byValue, Stale: st.Len() - current,
		DigestSHA256: digest.SHA256, DigestBytes: len(digest.Text), IdentifyingWords: words, Redactions: digest.Redactions}, nil
}

// kbmatchLookupBy is kbmatchLookupKeyed with no profile, identifying a record's text with hash
// (insight.kbHashOf, which reads the read's stored facts, so a posting held
// without its description is looked up as if it were read whole); nil hashes
// the resident text.
func kbmatchLookupBy(cfg config.Config, stateDir string, hash func(ledger.Record, string, kbmatch.Digest) string) (func(ledger.Record) (jobinsight.Slot, bool), string) {
	f, warn, _ := kbmatchLookupKeyed(cfg, stateDir, hash, nil)
	return f, warn
}

// kbmatchLookupKeyed is kbmatchLookupBy and what its lookups read besides the
// store and the record: the knowledge-base profile's digest and the normalized
// target summary ("" when the lookup is nil). profile builds the knowledge-base
// profile (a caller shares one with its semantic lookup); nil builds it here.
func kbmatchLookupKeyed(cfg config.Config, stateDir string, hash func(ledger.Record, string, kbmatch.Digest) string, profile profileFunc) (func(ledger.Record) (jobinsight.Slot, bool), string, string) {
	const notUsed = "language-model reads of your work not used: "
	path := filepath.Join(stateDir, kbmatch.FileName)
	st, err := kbmatch.OpenStore(path)
	if err != nil {
		return nil, notUsed + oneLine(err.Error(), 200), ""
	}
	if st.Len() == 0 {
		return nil, "", ""
	}
	summary, err := jdtriage.NormalizeSummary(cfg.TargetSummary)
	if err != nil {
		return nil, notUsed + oneLine(err.Error(), 200), ""
	}
	if profile == nil {
		profile = onceProfile(cfg)
	}
	prof, err := profile()
	if err != nil {
		return nil, notUsed + oneLine(err.Error(), 200), ""
	}
	// The digest the stored answers were asked under is the redacted one, so the
	// lookup redacts with the same list (a read-only path: a missing file means
	// the built-in list, as a run allowed to proceed without it used).
	w, _, err := kbmatchWords(cfg, stateDir, false, false)
	if err != nil {
		return nil, notUsed + oneLine(err.Error(), 200), ""
	}
	digest, err := kbmatch.DigestOf(prof, w)
	if err != nil {
		return nil, notUsed + oneLine(err.Error(), 200), ""
	}
	id := fmt.Sprintf("%s %q", digest.SHA256, summary)
	return func(r ledger.Record) (jobinsight.Slot, bool) {
		var text string
		if hash != nil {
			text = hash(r, summary, digest)
		} else {
			text = kbmatch.TextSHA256(r.Posting, summary, digest)
		}
		en, ok := st.Lookup(string(r.Key), digest.SHA256, text)
		if !ok {
			return jobinsight.Slot{}, false
		}
		return jobinsight.Slot{Value: en.Value, Answered: true, P: en.P, HasP: en.P > 0}, true
	}, "", id
}
