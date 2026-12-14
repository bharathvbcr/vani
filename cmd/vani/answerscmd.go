package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// maxSimilarInput caps the request read from stdin: MaxSimilarTexts wordings of
// MaxSimilarTextBytes each, as JSON escapes them, plus slack.
const maxSimilarInput = 8 << 20

// similarDefaultTimeout is the whole run, model load included. The Mac app waits
// 15 s (SimilarLabels.timeout) and kills the child after that, so this answers
// first, with a reason; finished batches stay cached for the next run.
const similarDefaultTimeout = 12 * time.Second

// similarTiers tiers a reply's pairs (semantic.TierPairs). Tests replace it to
// expire the deadline during the tier pass.
var similarTiers = semantic.TierPairs

// answersInput is where `vani answers similar` reads its request. Tests replace it.
var answersInput io.Reader = os.Stdin

// cmdAnswers is `vani answers similar` and `vani answers serve` (answersserve.go).
func (e *env) cmdAnswers(args []string) error {
	if len(args) == 0 {
		return usagef("answers: expected subcommand \"similar\" or \"serve\"")
	}
	switch args[0] {
	case "similar":
		return e.cmdAnswersSimilar(args[1:])
	case "serve":
		return e.cmdAnswersServe(args[1:])
	}
	return usagef("answers: unknown subcommand %q (want similar or serve)", args[0])
}

type similarRequest struct {
	Texts  []string `json:"texts"`
	MinCos *float64 `json:"min_cos"`
	// Split, when set, asks for the pairs that cross it only (semantic.SimilarCross).
	Split *int `json:"split"`
	// Private texts are embedded without the vector cache: nothing is read from it or written to it.
	Private bool `json:"private"`
}

type similarPairJSON struct {
	A    int     `json:"a"`
	B    int     `json:"b"`
	Cos  float64 `json:"cos"`
	Tier string  `json:"tier"`
}

// similarReply is the one JSON object `vani answers similar` writes. Pairs is
// always an array. It names indexes, never the wordings.
type similarReply struct {
	Available bool              `json:"available"`
	Reason    string            `json:"reason,omitempty"`
	Model     string            `json:"model,omitempty"`
	Pairs     []similarPairJSON `json:"pairs"`
	// Truncated counts wordings cut to semantic.MaxSimilarTextBytes.
	Truncated int `json:"truncated,omitempty"`
	// Note says what happened that the pairs alone do not: a cache started again.
	Note string `json:"note,omitempty"`
	// Split and Private repeat what the request asked for, so a caller can tell this vani honoured them: an older
	// one ignores both fields, compares every pair and caches every text.
	Split   int  `json:"split,omitempty"`
	Private bool `json:"private,omitempty"`
}

func unavailableSimilar(reason string, err error) similarReply {
	if err != nil {
		reason += ": " + oneLine(err.Error(), 200)
	}
	return similarReply{Reason: reason, Pairs: []similarPairJSON{}}
}

func (e *env) cmdAnswersSimilar(args []string) error {
	fs := e.newFlags("answers similar")
	fs.Bool("json", true, "accepted for the caller's sake: the reply is always one JSON object")
	timeout := fs.Duration("timeout", similarDefaultTimeout, fmt.Sprintf("whole run, model load included (1s to %v)", semantic.SimilarDeadline))
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), `usage: vani answers similar [--json] [--timeout D]

Which question wordings read alike, by embedding. Reads one JSON object on stdin:
  {"texts":["LinkedIn profile URL", ...], "min_cos": 0.88}
and writes one on stdout:
  {"available":true, "model":"...", "pairs":[{"a":0,"b":3,"cos":0.97,"tier":"likely"}, ...]}
  {"available":false, "reason":"...", "pairs":[]}
a and b index texts (a < b). The texts are embedded and cached on disk (state dir
semantic/), so send question keys and labels only, unless the request is private.

"split": k (1 to len(texts)-1) returns only the pairs with a < k <= b: the first k texts
are compared with the rest, never with each other. "private": true neither reads nor
writes the vector cache, so a saved answer value (Fill picking an option) is embedded
and then forgotten. The reply repeats both ("split", "private") when it honoured them.

tier is "likely" at cos >= %.2f unless the two wordings differ by one content word or a
contrast word (first/last, current/previous, now/future, ...; semantic.LexicalVeto), and
"possible" otherwise, down to min_cos. No false merge on the calibration fixture, which is
not a proof. A missing min_cos is %.2f. The pairs are
for a person to review; nothing is merged here.

Bounds: at most %d texts; a text over %d bytes is cut there at a rune boundary
(reply field "truncated"); at most %d pairs (raise min_cos past that); the run ends at
--timeout, with available:false and its reason. available:false is never "no pairs":
it covers a vani built without -tags tessl, no semantic.snapshot, a model that will not
load or answers badly, and a run out of time. Malformed input is {"error":...,"code":"runtime"} and exit 1.
`, semantic.LikelyCos, semantic.PossibleCos, semantic.MaxSimilarTexts, semantic.MaxSimilarTextBytes, semantic.MaxSimilarPairs)
	}
	if err := parse(fs, args); err != nil {
		return err
	}
	if *timeout < time.Second || *timeout > semantic.SimilarDeadline {
		return usagef("answers similar: --timeout must be between 1s and %v", semantic.SimilarDeadline)
	}
	reply, err := e.similarOnce(*timeout)
	return e.reply(true, reply, err, nil)
}

// similarOnce runs one request. A non-nil error is a malformed request; whatever
// stops the check from running is in the reply as available:false.
func (e *env) similarOnce(timeout time.Duration) (similarReply, error) {
	raw, err := io.ReadAll(io.LimitReader(answersInput, maxSimilarInput+1))
	if err != nil {
		return similarReply{}, fmt.Errorf("answers similar: read request: %w", err)
	}
	job, early, err := checkSimilar(raw)
	if err != nil || early != nil {
		return deref(early), err
	}
	cfg, early := e.similarConfig()
	if early != nil {
		return *early, nil
	}
	ctx, stop := signalContext()
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// The process replies and exits: the close never waits for an Embed that
	// outlived --timeout (openEmbedderForExit).
	emb, closeEmb, err := openEmbedderForExit(ctx, cfg)
	if err != nil {
		return unavailableSimilar("the embedding model could not be loaded", err), nil
	}
	defer func() {
		if err := closeEmb(); err != nil {
			fmt.Fprintf(e.stderr, "vani: answers similar: %s\n", closeNote(err))
		}
	}()
	reply, _ := e.embedSimilar(ctx, timeout, emb, job) // a one-shot opens a fresh model every run
	return reply, nil
}

// similarJob is a request as checked: its texts clipped (truncated of them were cut), the floor, the split (0: none)
// and whether it is private.
type similarJob struct {
	texts     []string
	minCos    float64
	split     int
	private   bool
	truncated int
}

// checkSimilar reads one request, as `vani answers similar` and `vani answers serve` both do. A non-nil error is a
// malformed request; a non-nil reply answers it without a model (too many texts, fewer than two).
func checkSimilar(raw []byte) (similarJob, *similarReply, error) {
	if len(raw) > maxSimilarInput {
		return similarJob{}, nil, fmt.Errorf("answers similar: request larger than %d bytes", maxSimilarInput)
	}
	var req similarRequest
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&req); err != nil {
		return similarJob{}, nil, fmt.Errorf("answers similar: request is not {\"texts\":[...]}: %w", err)
	}
	minCos := semantic.PossibleCos
	if req.MinCos != nil {
		minCos = *req.MinCos
	}
	if math.IsNaN(minCos) || minCos < -1 || minCos > 1 {
		return similarJob{}, nil, fmt.Errorf("answers similar: min_cos %v is outside -1..1", minCos)
	}
	if len(req.Texts) > semantic.MaxSimilarTexts {
		r := unavailableSimilar(fmt.Sprintf("%d texts sent, at most %d are compared", len(req.Texts), semantic.MaxSimilarTexts), nil)
		return similarJob{}, &r, nil
	}
	split := 0
	if req.Split != nil {
		split = *req.Split
		if split < 1 || split >= len(req.Texts) {
			return similarJob{}, nil, fmt.Errorf("answers split %d is outside 1..%d", split, len(req.Texts)-1)
		}
	}
	if len(req.Texts) < 2 {
		// Nothing to compare: the answer needs no model.
		return similarJob{}, &similarReply{Available: true, Pairs: []similarPairJSON{}, Private: req.Private}, nil
	}
	truncated := 0
	for i, t := range req.Texts {
		var cut bool
		if req.Texts[i], cut = semantic.ClipSimilarText(t); cut {
			truncated++
		}
	}
	return similarJob{texts: req.Texts, minCos: minCos, split: split, private: req.Private, truncated: truncated}, nil, nil
}

// deref is *r, or the zero reply for nil.
func deref(r *similarReply) similarReply {
	if r == nil {
		return similarReply{}
	}
	return *r
}

// similarConfig reads the config a request is answered under, or the reply that says why it cannot be.
func (e *env) similarConfig() (config.Config, *similarReply) {
	cfg, err := e.loadConfig()
	if err != nil {
		r := unavailableSimilar("the config could not be read", err)
		return config.Config{}, &r
	}
	if cfg.Semantic.Snapshot == "" {
		r := unavailableSimilar("semantic.snapshot is not set in the config", nil)
		return config.Config{}, &r
	}
	return cfg, nil
}

// similarOutcome is how one similarity pass ended.
type similarOutcome int

const (
	// similarFinished: the pass answered, or refused the request for its own input (semantic.ErrBounds). The model
	// is idle.
	similarFinished similarOutcome = iota
	// similarOutOfTime: the pass's deadline ended it. The model may still be working: a loaded model finishes a call
	// it has begun whatever its caller's context says.
	similarOutOfTime
	// similarModelFailed: the model was unavailable, answered badly or panicked, or the pass did not run.
	similarModelFailed
)

// embedSimilar answers a checked request with an open model, within ctx (whose deadline is timeout, named in the
// reason when it runs out). A private request neither reads nor writes the vector cache, and its reason does not
// count wordings kept for the next run: none are. The outcome says how the pass ended, for a process that keeps the
// model (answers serve), which uses it again only after similarFinished.
func (e *env) embedSimilar(ctx context.Context, timeout time.Duration, emb semantic.Embedder, job similarJob) (reply similarReply, outcome similarOutcome) {
	return e.embedSimilarWithCache(ctx, timeout, emb, job, e.similarCache)
}

func (e *env) embedSimilarWithCache(ctx context.Context, timeout time.Duration, emb semantic.Embedder, job similarJob, openCache func() (*semantic.VectorCache, string)) (reply similarReply, outcome similarOutcome) {
	var note string
	var cache *semantic.VectorCache
	if !job.private {
		cache, note = openCache()
	}

	var pairs []semantic.Pair
	var rep semantic.Report
	var err error
	if job.split > 0 {
		pairs, rep, err = semantic.SimilarCross(ctx, emb, cache, job.texts, job.split, job.minCos)
	} else {
		pairs, rep, err = semantic.SimilarPairs(ctx, emb, cache, job.texts, job.minCos)
	}
	var tiers []string
	if err == nil {
		tiers, err = similarTiers(ctx, job.texts, pairs)
	}
	if err != nil {
		reason := "the similarity pass did not run"
		outcome = similarModelFailed
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			reason = fmt.Sprintf("the similarity pass ran out of time (%v)", timeout)
			if !job.private {
				reason += fmt.Sprintf("; %d of its wordings were embedded and are kept for the next run", rep.Scored)
			}
			err, outcome = nil, similarOutOfTime
		case errors.Is(err, semantic.ErrUnavailable):
			reason = "the embedding model is unavailable"
		case errors.Is(err, semantic.ErrBounds):
			reason = "the request is over a bound"
			outcome = similarFinished
		case errors.Is(err, semantic.ErrEmbed):
			reason = "the embedding model answered badly"
		}
		r := unavailableSimilar(reason, err)
		r.Model, r.Truncated = emb.Model(), job.truncated
		return r, outcome
	}
	if rep.Err != "" {
		note = oneLine(joinNote(note, rep.Err), 200)
	}
	out := make([]similarPairJSON, len(pairs))
	for i, p := range pairs {
		tier := tiers[i]
		if tier == "" {
			tier = "possible" // below the standard floor because min_cos asked for it
		}
		out[i] = similarPairJSON{A: p.A, B: p.B, Cos: p.Cos, Tier: tier}
	}
	return similarReply{Available: true, Model: emb.Model(), Pairs: out, Truncated: job.truncated, Note: note, Split: job.split, Private: job.private}, similarFinished
}

// similarCache opens the shared vector cache, starting an unreadable one again. A cache that cannot be opened
// is no cache (nil), and the note says so: the pass still runs, it only embeds everything.
func (e *env) similarCache() (*semantic.VectorCache, string) {
	dir := semanticDir(e.stateDir)
	cache, err := semantic.OpenVectorCache(dir, 0)
	note := ""
	if errors.Is(err, semantic.ErrCache) {
		// A cache holds nothing the model cannot recompute: start it again, and say so.
		if rerr := semantic.ResetVectorCache(dir); rerr == nil {
			cache, err = semantic.OpenVectorCache(dir, 0)
			note = "the vector cache was unreadable and was started again"
		}
	}
	if err != nil {
		cache, note = nil, "the vector cache could not be opened, so nothing is cached: "+oneLine(err.Error(), 120)
	}
	return cache, note
}

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}
