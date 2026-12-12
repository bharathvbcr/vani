package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/samecompany"
	"github.com/bharathvbcr/Vani/internal/semantic"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// Semantic matching only orders and explains postings (Rule 7): nothing here
// drops one, and no failure here fails a run. Everything it writes down is a
// count or a reason; the bank's text and the postings' text never reach a log,
// the run record or an error message.

// semanticWarmTimeout bounds one warm: loading the model and embedding. Tests
// shorten it.
var semanticWarmTimeout = 10 * time.Minute

// openEmbedder loads the configured embedding model and returns it with its
// closer. Tests replace it with a fake.
var openEmbedder = func(ctx context.Context, cfg config.Config) (semantic.Embedder, func() error, error) {
	t, err := semantic.OpenTessl(ctx, semantic.TesslConfig{Snapshot: cfg.Semantic.Snapshot})
	if err != nil {
		return nil, nil, err
	}
	return t, t.Close, nil
}

// errEmbedStillRunning is what a closer from openJoinedEmbedder returns when
// an Embed was still inside the model at the end of its join bound: the close
// was deferred until that call returns, never run under it.
var errEmbedStillRunning = errors.New("embedding still running")

// errEmbedCloseSlow is what an exit closer (openEmbedderForExit) returns when
// no Embed was running and the model's close had not returned within
// exitCloseBound: the close goes on by itself while the process replies and
// exits, and the OS reclaims the model.
var errEmbedCloseSlow = errors.New("embedding model close still running")

// exitCloseBound is the most an exit closer waits for the model's close before
// it returns errEmbedCloseSlow. The Mac app runs a reply-and-exit command with
// --timeout 5s and kills the process at 7 s, so the reply has 2 s after the
// timeout; 300 ms of that for the close leaves the rest for writing the reply
// on a loaded machine, and a close that has not finished by then is a native
// free under memory pressure, not one about to end. Tests shorten it.
var exitCloseBound = 300 * time.Millisecond

// embedLateCloses counts the deferred closes openJoinedEmbedder's closers have
// arranged (one per closer at most). Tests read it.
var embedLateCloses atomic.Int64

// embedLateCloseErrors counts the late closes whose inner close failed: a
// deferred close, or an exit close that outlived exitCloseBound.
// Each is also written as one line to embedLateCloseNotes. Tests read it.
var embedLateCloseErrors atomic.Int64

// embedLateCloseNotes is where a failed deferred close is reported: no caller
// is left to take the error, so it goes where the process writes background
// warnings. Read and written under its lock; tests swap it with
// setEmbedLateCloseNotes.
var embedLateCloseNotes = struct {
	sync.Mutex
	w io.Writer
}{w: os.Stderr}

// setEmbedLateCloseNotes points the late-close report at w and returns what
// restores the previous writer.
func setEmbedLateCloseNotes(w io.Writer) (restore func()) {
	embedLateCloseNotes.Lock()
	old := embedLateCloseNotes.w
	embedLateCloseNotes.w = w
	embedLateCloseNotes.Unlock()
	return func() {
		embedLateCloseNotes.Lock()
		embedLateCloseNotes.w = old
		embedLateCloseNotes.Unlock()
	}
}

// reportLateCloseError writes a failed deferred close as one bounded line (the
// model's own close error, nothing else) and then counts it, both under the
// notes lock, so a reader that sees the count sees the line.
func reportLateCloseError(err error) {
	embedLateCloseNotes.Lock()
	defer embedLateCloseNotes.Unlock()
	fmt.Fprintf(embedLateCloseNotes.w, "vani: embedding model: deferred close failed: %s\n", oneLine(err.Error(), 200))
	embedLateCloseErrors.Add(1)
}

// openJoinedEmbedder is how every caller opens the model: openEmbedder's
// embedder wrapped in a semantic.TrackedEmbedder, and a closer that first
// waits up to idleEmbedJoin (read when it runs) for an Embed that callEmbed
// abandoned when its context ended, then seals the tracker and calls the inner
// close. The seal is taken only when nothing is pinned or inside Embed, in the
// same step as that check (TrackedEmbedder.SealIfIdle), and a sealed tracker
// lets no Embed start: a later Embed through the returned embedder fails with
// semantic.ErrUnavailable instead of entering a model being closed. If an
// Embed is still inside after the bound, the closer returns
// errEmbedStillRunning for the caller to report and defers the close: the
// tracker seals at the instant the last Embed returns and then runs it
// (TrackedEmbedder.SealAtDrain), so a native model is never closed under a
// running call and is not left loaded either. Once the close is deferred, a
// later call of the closer does not wait out the join bound again: it returns
// errEmbedStillRunning while the late close has not started, and nil once it
// has run. The late close holds the closer's lock while the model's close
// runs, so a call made during that close waits for it and then returns nil:
// nil means closed. The join wait holds no lock, so neither another call nor
// the late close queues behind it; the inner close runs at most once and never
// twice at the same time, and an inner close that panics does not leave the
// closer's lock held. A late close that fails is counted (embedLateCloseErrors)
// and reported in one line (embedLateCloseNotes); it is not retried. With nothing in flight the closer closes before it returns, so
// the next model is never opened beside a half-freed one. A nil embedder is
// returned as an untyped nil.
func openJoinedEmbedder(ctx context.Context, cfg config.Config) (semantic.Embedder, func() error, error) {
	return openEmbedderJoining(ctx, cfg, func() time.Duration { return idleEmbedJoin })
}

// openEmbedderForExit is openJoinedEmbedder for a process that replies and
// exits right after it closes the model (a one-shot CLI command): its closer
// waits neither for an Embed a canceled call abandoned nor for a slow close.
// With an Embed still inside it defers the close at once (as in
// openJoinedEmbedder). With nothing in flight it seals the tracker, runs the
// close on its own goroutine and waits for it at most exitCloseBound: a close
// that returns in time returns its own error; one that does not is left
// running and the closer returns errEmbedCloseSlow (its error, if any, is
// reported like a deferred close's). Close is never entered under a running
// Embed and the reply is not held back; if the process exits first, the OS
// reclaims the model. Do not use it where the process goes on to open the
// model again.
func openEmbedderForExit(ctx context.Context, cfg config.Config) (semantic.Embedder, func() error, error) {
	return openEmbedderClosing(ctx, cfg, func() time.Duration { return 0 }, true)
}

// openEmbedderJoining is openJoinedEmbedder with the join bound join returns,
// read each time the closer runs; the close is synchronous.
func openEmbedderJoining(ctx context.Context, cfg config.Config, join func() time.Duration) (semantic.Embedder, func() error, error) {
	return openEmbedderClosing(ctx, cfg, join, false)
}

// openEmbedderClosing is the one implementation behind the openers. join is
// read when the closer runs; exit makes an idle close bounded by
// exitCloseBound instead of synchronous.
func openEmbedderClosing(ctx context.Context, cfg config.Config, join func() time.Duration, exit bool) (semantic.Embedder, func() error, error) {
	emb, closeEmb, err := openEmbedder(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	if emb == nil {
		if closeEmb == nil {
			closeEmb = func() error { return nil }
		}
		return nil, closeEmb, nil
	}
	if closeEmb == nil {
		closeEmb = func() error { return nil }
	}
	tracked := semantic.TrackEmbedder(emb)
	var (
		mu       sync.Mutex
		closed   bool  // the inner close has been started
		deferred error // the error every call returns once the close is deferred
	)
	// locked runs f with mu held and lets mu go even if f panics.
	locked := func(f func()) {
		mu.Lock()
		defer mu.Unlock()
		f()
	}
	// lateClose is run by the tracker once it has sealed at the drain.
	lateClose := func() {
		var err error
		locked(func() {
			if !closed {
				closed = true
				err = closeEmb()
			}
		})
		if err != nil {
			reportLateCloseError(err)
		}
	}
	return tracked, func() error {
		var (
			done bool
			err  error
		)
		locked(func() {
			switch {
			case closed:
				done = true
			case deferred != nil:
				done, err = true, deferred
			}
		})
		if done {
			return err
		}

		bound := join()
		tracked.Wait(bound) // a hint only: SealIfIdle below decides

		var async bool
		locked(func() {
			switch {
			case closed:
				return
			case deferred != nil:
				err = deferred
				return
			case tracked.SealIfIdle():
				closed = true
				if exit {
					async = true
					return
				}
				err = closeEmb()
				return
			}
			if bound <= 0 {
				deferred = fmt.Errorf("%w; model close deferred until it returns", errEmbedStillRunning)
			} else {
				deferred = fmt.Errorf("%w after %s; model close deferred until it returns", errEmbedStillRunning, bound)
			}
			err = deferred
			embedLateCloses.Add(1)
			// SealAtDrain never runs lateClose inline, so registering it with
			// mu held cannot deadlock.
			tracked.SealAtDrain(lateClose)
		})
		if async {
			return closeWithin(closeEmb, exitCloseBound)
		}
		return err
	}, nil
}

// closeNote is how a caller words its model closer's error in its one warning
// line: the two sentinels say what happened themselves, and any other error is
// the model's own close failing. The line is bounded and carries only that
// error.
func closeNote(err error) string {
	if errors.Is(err, errEmbedStillRunning) || errors.Is(err, errEmbedCloseSlow) {
		return oneLine(err.Error(), 300)
	}
	return "embedding model close failed: " + oneLine(err.Error(), 300)
}

// closeWithin runs closeFn on its own goroutine and returns its error if it
// returns within bound. Otherwise it returns errEmbedCloseSlow and leaves the
// close running; that close's error, when it comes, goes to
// reportLateCloseError.
func closeWithin(closeFn func() error, bound time.Duration) error {
	var (
		hmu  sync.Mutex
		gone bool // the caller has stopped waiting
	)
	result := make(chan error, 1)
	go func() {
		err := closeFn()
		hmu.Lock()
		late := gone
		if !late {
			result <- err
		}
		hmu.Unlock()
		if late && err != nil {
			reportLateCloseError(err)
		}
	}()
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case err := <-result:
		return err
	case <-timer.C:
	}
	hmu.Lock()
	gone = true
	hmu.Unlock()
	select {
	case err := <-result: // it finished as the bound ran out
		return err
	default:
		return fmt.Errorf("%w after %s; the process exits without waiting for it", errEmbedCloseSlow, bound)
	}
}

// semanticModelPrefix is the model id the configured snapshot's scores start
// with (semantic.TesslConfig.ModelPrefix); the cache-only lookup refuses scores
// another model wrote. Tests whose fake embedder has its own id replace it.
var semanticModelPrefix = func(cfg config.Config) string {
	return semantic.TesslConfig{Snapshot: cfg.Semantic.Snapshot}.ModelPrefix()
}

func semanticDir(stateDir string) string { return filepath.Join(stateDir, "semantic") }

// nearDupLoadTimeout bounds loading the model for the near-duplicate stage.
// The load sits outside the stage's own deadline (pipeline.NearDupDeadline).
// Tests shorten it.
var nearDupLoadTimeout = 2 * time.Minute

// nearDupSimilarity is the near-duplicate stage's optional second opinion: the
// cosine of two candidate postings' title and first kilobyte of description
// (semantic.NewTitledSimilarity, docs/SIMILARITY.md), and a finish func that
// saves the vector cache once and closes the model. Call finish after the
// stage, whatever the stage returned.
//
// With semantic matching off or a model that will not load, sim is nil: the
// stage then runs on shingles alone and its report says the similarity was not
// configured, so a reading that could not be taken never looks like one that
// was. A load failure is a warning line, never a failed run. An unusable
// vector cache is rebuilt, and failing that the cosine runs uncached.
func (w *wired) nearDupSimilarity(ctx context.Context) (sim func(context.Context, string, string) (float64, bool, error), finish func()) {
	sim, _, finish = w.nearDupSemantic(ctx)
	return sim, finish
}

// nearDupSemantic is nearDupSimilarity plus the cache-only vector lookup
// (semantic.NewCachedDupVectorLookup) used for same-country semantic candidate
// lookup on digested job-board postings.
func (w *wired) nearDupSemantic(ctx context.Context) (
	sim func(context.Context, string, string) (float64, bool, error),
	cachedVec func(title, desc string) ([]float32, bool),
	finish func(),
) {
	finish = func() {}
	// A previous run's cosine line must not leak into this one. Semantic
	// matching off is not a cosine that failed to load.
	w.mu.Lock()
	w.simOff, w.simNote = "", ""
	w.mu.Unlock()
	if !w.cfg.SemanticOn() || ctx.Err() != nil {
		return nil, nil, finish
	}
	lctx, cancel := context.WithTimeout(ctx, nearDupLoadTimeout)
	emb, closeEmb, err := openJoinedEmbedder(lctx, w.cfg)
	cancel()
	if err != nil {
		msg := "near-duplicate cosine off, shingles only: " + oneLine(err.Error(), 200)
		w.warnf("%s", msg)
		w.noteSimilarity(true, msg)
		return nil, nil, finish
	}
	dir := semanticDir(w.stateDir)
	cache, err := semantic.OpenVectorCache(dir, 0)
	if errors.Is(err, semantic.ErrCache) { // a cache holds nothing the model cannot recompute
		if rerr := semantic.ResetVectorCache(dir); rerr == nil {
			cache, err = semantic.OpenVectorCache(dir, 0)
		}
	}
	if err != nil {
		cache = nil // no caching this run; the cosine still works
		msg := "near-duplicate vector cache off: " + oneLine(err.Error(), 200)
		w.warnf("%s", msg)
		w.noteSimilarity(false, msg)
	}
	titles := semantic.NewTitleIndex()
	fillTitleIndex(titles, w.led.All(), w.warnf)
	return semantic.NewTitledSimilarity(emb, cache, titles), semantic.NewCachedDupVectorLookup(emb, cache), func() {
		if cache != nil {
			if err := cache.Save(); err != nil {
				msg := "near-duplicate vector cache not saved: " + oneLine(err.Error(), 200)
				w.warnf("%s", msg)
				w.noteSimilarity(false, msg)
			}
		}
		if err := closeEmb(); err != nil {
			w.warnf("near-duplicate cosine: %s", closeNote(err))
		}
	}
}

const (
	// dupWarmMaxDocs bounds the working set warmed by warmDupVectors strictly
	// below semantic.DefaultVectorEntries (four fifths, matching
	// idleDupWorkingSet) so repeated CLI warm runs hit cache without evicting
	// previously warmed vectors or starving other VectorCache callers.
	dupWarmMaxDocs = semantic.DefaultVectorEntries * 4 / 5
)

type dupWarmIdx struct {
	idx       int
	firstSeen time.Time
}

// dupWarmPools selects the postings whose KindSimilarity DupText vectors feed
// same-country near-duplicate semantic candidate lookup, returning open
// employer postings and digested job-board postings as separate slices ordered
// newest first by FirstSeen (with deterministic Key tie-breaking), skipping
// evicted bodies. It sorts lightweight index entries in O(N log N) time.
func dupWarmPools(recs []ledger.Record) (openEmployer, digestedBoard []semantic.Doc) {
	var empIdx, boardIdx []dupWarmIdx
	for i := range recs {
		r := &recs[i]
		if r.BodyEvicted || r.Posting.Company == "" || r.Posting.Title == "" {
			continue
		}
		if r.Status == posting.Dead || r.Status == posting.Dropped || r.Status == posting.Duplicate {
			continue
		}
		if posting.SourceOfPosting(r.Key, r.Posting.SourceHost).Name != "" {
			if r.Status == posting.Digested {
				boardIdx = append(boardIdx, dupWarmIdx{idx: i, firstSeen: r.FirstSeen})
			}
		} else {
			empIdx = append(empIdx, dupWarmIdx{idx: i, firstSeen: r.FirstSeen})
		}
	}
	byNewest := func(a, b dupWarmIdx) int {
		if c := b.firstSeen.Compare(a.firstSeen); c != 0 {
			return c
		}
		return cmp.Compare(recs[a.idx].Key, recs[b.idx].Key)
	}
	slices.SortFunc(empIdx, byNewest)
	slices.SortFunc(boardIdx, byNewest)

	toDocs := func(idxs []dupWarmIdx) []semantic.Doc {
		out := make([]semantic.Doc, len(idxs))
		for i, entry := range idxs {
			r := &recs[entry.idx]
			out[i] = semantic.Doc{
				Key:         string(r.Key),
				Title:       r.Posting.Title,
				Description: srcutil.SourceText(r.Posting.Description),
			}
		}
		return out
	}
	return toDocs(empIdx), toDocs(boardIdx)
}

// dupWarmDocs returns dupWarmPools interleaved 1:1 newest-first for callers
// that walk a single combined sequence (such as idle warm's working-set scan).
func dupWarmDocs(recs []ledger.Record) []semantic.Doc {
	openEmployer, digestedBoard := dupWarmPools(recs)
	out := make([]semantic.Doc, 0, len(openEmployer)+len(digestedBoard))
	for i := 0; i < len(digestedBoard) || i < len(openEmployer); i++ {
		if i < len(digestedBoard) {
			out = append(out, digestedBoard[i])
		}
		if i < len(openEmployer) {
			out = append(out, openEmployer[i])
		}
	}
	return out
}

// boundDupWarmDocs caps an interleaved dupWarmDocs slice to at most limit docs
// (used to stay within the vector cache working set).
func boundDupWarmDocs(docs []semantic.Doc, limit int) []semantic.Doc {
	if limit > 0 && len(docs) > limit {
		return docs[:limit]
	}
	return docs
}

// boundDupWarmPools caps the combined working set of openEmployer and
// digestedBoard to at most limit docs while preserving boardShare (with
// bidirectional spillover) so repeated warm runs stay below VectorCache's
// eviction bound.
func boundDupWarmPools(openEmployer, digestedBoard []semantic.Doc, limit, boardShare int) ([]semantic.Doc, []semantic.Doc) {
	if limit <= 0 || len(openEmployer)+len(digestedBoard) <= limit {
		return openEmployer, digestedBoard
	}
	share := boardShare
	if share <= 0 {
		share = semantic.DefaultDupBoardShare
	} else if share < semantic.MinDupBoardShare {
		share = semantic.MinDupBoardShare
	} else if share > semantic.MaxDupBoardShare {
		share = semantic.MaxDupBoardShare
	}
	boardQuota := (limit*share + 50) / 100
	boardTake := min(len(digestedBoard), boardQuota)
	empTake := min(len(openEmployer), limit-boardTake)
	boardTake = min(len(digestedBoard), limit-empTake)
	return openEmployer[:empTake], digestedBoard[:boardTake]
}

// warmDupVectors pre-populates <stateDir>/semantic/semantic-vectors.json with
// KindSimilarity vectors for a bounded working set of open employer postings
// and digested job-board postings outside the 2-second near-duplicate stage
// deadline, using the configured board quota share.
func warmDupVectors(ctx context.Context, cfg config.Config, stateDir string, recs []ledger.Record, max int) (rep semanticReport) {
	return warmDupVectorsWithShare(ctx, cfg, stateDir, recs, max, cfg.SemanticDupBoardShare())
}

// warmDupVectorsWithShare is warmDupVectors with an explicit board quota share
// percentage (10..90; 0 uses semantic.DefaultDupBoardShare).
func warmDupVectorsWithShare(ctx context.Context, cfg config.Config, stateDir string, recs []ledger.Record, max, boardShare int) (rep semanticReport) {
	if strings.TrimSpace(cfg.Semantic.Snapshot) == "" {
		return notRun(rep, "semantic.snapshot is not set", nil)
	}
	wctx, cancel := context.WithTimeout(ctx, semanticWarmTimeout)
	defer cancel()
	emb, closeEmb, err := openJoinedEmbedder(wctx, cfg)
	if err != nil {
		return notRun(rep, "the embedding model could not be loaded", err)
	}
	defer func() {
		if cerr := closeEmb(); cerr != nil && rep.Note == "" {
			rep.Note = closeNote(cerr)
		}
	}()
	dir := semanticDir(stateDir)
	cache, err := semantic.OpenVectorCache(dir, 0)
	if errors.Is(err, semantic.ErrCache) {
		if rerr := semantic.ResetVectorCache(dir); rerr == nil {
			cache, err = semantic.OpenVectorCache(dir, 0)
			if err == nil {
				rep.Rebuilt = true
			}
		}
	}
	if err != nil {
		return notRun(rep, "the vector cache could not be opened", err)
	}
	rep.Ran = true
	openEmployer, digestedBoard := dupWarmPools(recs)
	openEmployer, digestedBoard = boundDupWarmPools(openEmployer, digestedBoard, dupWarmMaxDocs, boardShare)
	wrep, werr := semantic.WarmDupPools(wctx, emb, cache, openEmployer, digestedBoard, max, boardShare)
	rep.fromWarm(wrep)
	if werr != nil {
		rep.Note = oneLine(werr.Error(), 200)
	}
	return rep
}

// fillTitleIndex records each record's title under the description text the
// stage hands the similarity. A closed record has no resident text
// (BodyEvicted) and Add skips a blank one. The index is only asked about texts
// of postings the near-duplicate pass still considers, which leaves out Dead,
// Dropped and Duplicate ones. A full index is said once, through warnf: the
// postings past its bound are embedded without a title, a weaker reading.
func fillTitleIndex(titles *semantic.TitleIndex, recs []ledger.Record, warnf func(string, ...any)) {
	for _, r := range recs {
		titles.Add(r.Posting.Title, srcutil.SourceText(r.Posting.Description))
	}
	if titles.Full() {
		warnf("near-duplicate title index is full: postings past its bound are embedded without a title")
	}
}

// semanticProfile cuts the configured bank into the profile to embed, and to
// digest for kbmatch's questions to a model: only the bullets the owner's
// selections list and kbsync.Eligible passes (eligibleBank), never the whole
// bank. With no selections or no rkb it is an error, so semantic matching reads
// "not run" instead of ranking by retired wording.
func semanticProfile(ctx context.Context, cfg config.Config) (semantic.Profile, error) {
	b, _, el, err := eligibleBank(ctx, cfg)
	if err != nil {
		return semantic.Profile{}, err
	}
	p, err := semantic.ProfileFromBank(el.Restrict(b), cfg.TargetSummary)
	if errors.Is(err, semantic.ErrEmpty) {
		return semantic.Profile{}, fmt.Errorf("%w (%s)", err, eligibleSummary(cfg, el))
	}
	return p, err
}

// profileFunc is the knowledge-base profile of one config (semanticProfile).
type profileFunc func() (semantic.Profile, error)

// onceProfile is semanticProfile(cfg), built on its first call and answered
// from then on: one read builds the profile once for its semantic lookup and
// its kbmatch lookup (each runs rkb).
func onceProfile(cfg config.Config) profileFunc {
	var once sync.Once
	var p semantic.Profile
	var err error
	return func() (semantic.Profile, error) {
		once.Do(func() {
			ctx, cancel := boundedKBContext()
			defer cancel()
			p, err = semanticProfile(ctx, cfg)
		})
		return p, err
	}
}

// boundedKBContext is a context for callers that hold none of their own: the
// ranking views read the profile to find their cache.
func boundedKBContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), eligibleKBTimeout)
}

// semanticReport is what one warm did, for the run record and the CLI. Note is
// empty when the warm ran to its end; otherwise it says why it did not, in the
// words "semantic matching not run: ..." when nothing could be scored.
type semanticReport struct {
	Ran     bool `json:"ran"`
	Scored  int  `json:"scored"`
	Cached  int  `json:"cached"`
	Failed  int  `json:"failed"`
	Skipped int  `json:"skipped"`
	// Rescored: postings scored from stored chunk vectors with no embedding.
	// Scored is what the model embedded, and only Scored spends warm_per_run.
	Rescored    int  `json:"rescored,omitempty"`
	Unavailable bool `json:"unavailable,omitempty"`
	Canceled    bool `json:"canceled,omitempty"`
	// GenericTarget: target_summary is empty, so the profile's target is the
	// generic default and the ranking is not against the owner's roles.
	GenericTarget bool `json:"generic_target,omitempty"`
	// Rebuilt: the score cache could not be read and was started again.
	Rebuilt bool `json:"cache_rebuilt,omitempty"`
	// The chunk-vector log (semantic.Report's Vectors* fields). VectorsRebuilt
	// is its own flag: losing the log costs a re-embed, unlike the score cache.
	VectorsRebuilt   bool   `json:"vectors_rebuilt,omitempty"`
	VectorsStale     int    `json:"vectors_stale,omitempty"`
	VectorsCorrupt   int    `json:"vectors_corrupt,omitempty"`
	VectorsTornBytes int64  `json:"vectors_torn_bytes,omitempty"`
	VectorsAppended  int    `json:"vectors_appended,omitempty"`
	VectorsRefused   int    `json:"vectors_refused,omitempty"`
	VectorsEvicted   int    `json:"vectors_evicted,omitempty"`
	VectorsCompacted bool   `json:"vectors_compacted,omitempty"`
	VectorsCount     int    `json:"vectors_count,omitempty"`
	VectorsBytes     int64  `json:"vectors_bytes,omitempty"`
	VectorsErr       string `json:"vectors_error,omitempty"`
	// The score cache: entries evicted to stay within its bounds, and how many of
	// those were still browsable (the cache is smaller than the live set).
	ScoresEvicted     int `json:"scores_evicted,omitempty"`
	ScoresEvictedLive int `json:"scores_evicted_live,omitempty"`

	// Per-pool duplicate-vector warm counts (populated by --dup-vectors).
	EmployerPool *semantic.DupPoolReport `json:"employer_pool,omitempty"`
	BoardPool    *semantic.DupPoolReport `json:"board_pool,omitempty"`

	Note string `json:"note,omitempty"`
}

// fromWarm copies a semantic.Report's counts into the report.
func (s *semanticReport) fromWarm(r semantic.Report) {
	s.Scored, s.Cached, s.Failed, s.Skipped, s.Rescored = r.Scored, r.Cached, r.Failed, r.Skipped, r.Rescored
	s.Unavailable, s.Canceled = r.Unavailable, r.Canceled
	s.VectorsRebuilt, s.VectorsStale, s.VectorsCorrupt, s.VectorsTornBytes = r.VectorsRebuilt, r.VectorsStale, r.VectorsCorrupt, r.VectorsTornBytes
	s.VectorsAppended, s.VectorsRefused, s.VectorsEvicted, s.VectorsCompacted = r.VectorsAppended, r.VectorsRefused, r.VectorsEvicted, r.VectorsCompacted
	s.VectorsCount, s.VectorsBytes, s.VectorsErr = r.VectorsCount, r.VectorsBytes, oneLine(r.VectorsErr, 200)
	s.ScoresEvicted, s.ScoresEvictedLive = r.ScoresEvicted, r.ScoresEvictedLive
	if r.EmployerPool != nil {
		p := *r.EmployerPool
		s.EmployerPool = &p
	}
	if r.BoardPool != nil {
		p := *r.BoardPool
		s.BoardPool = &p
	}
}

// countsLine is the warm's counts as one line. Rescored is shown only when
// there was one: a zero says nothing a reader needs.
func (s *semanticReport) countsLine() string {
	line := fmt.Sprintf("scored %d, cached %d, failed %d, skipped %d", s.Scored, s.Cached, s.Failed, s.Skipped)
	if s.EmployerPool != nil || s.BoardPool != nil {
		var parts []string
		if s.EmployerPool != nil {
			parts = append(parts, fmt.Sprintf("employer: scored %d, cached %d, failed %d, skipped %d", s.EmployerPool.Scored, s.EmployerPool.Cached, s.EmployerPool.Failed, s.EmployerPool.Skipped))
		}
		if s.BoardPool != nil {
			parts = append(parts, fmt.Sprintf("board: scored %d, cached %d, failed %d, skipped %d", s.BoardPool.Scored, s.BoardPool.Cached, s.BoardPool.Failed, s.BoardPool.Skipped))
		}
		line += " (" + strings.Join(parts, "; ") + ")"
	}
	if s.Rescored > 0 {
		line += fmt.Sprintf(", rescored %d from stored vectors", s.Rescored)
	}
	if s.ScoresEvicted > 0 {
		line += fmt.Sprintf(", evicted %d cached score(s)", s.ScoresEvicted)
		if s.ScoresEvictedLive > 0 {
			line += fmt.Sprintf(" (%d still browsable: the score cache is smaller than the live set, and they will be scored again)", s.ScoresEvictedLive)
		}
	}
	return line
}

// vectorsLine says what the chunk-vector log did and how big it is, or "" when
// it holds nothing and did nothing. A log that could not be used says so: that
// must not read like one that was.
func (s *semanticReport) vectorsLine() string {
	var parts []string
	if s.VectorsCount > 0 {
		parts = append(parts, fmt.Sprintf("%d posting(s), %.1f MB", s.VectorsCount, float64(s.VectorsBytes)/(1<<20)))
	}
	if s.VectorsRebuilt {
		parts = append(parts, "the log was unreadable and was started again (postings are re-embedded as warm_per_run allows)")
	}
	if s.VectorsTornBytes > 0 {
		parts = append(parts, fmt.Sprintf("cut %d bytes of an incomplete tail", s.VectorsTornBytes))
	}
	if s.VectorsCorrupt > 0 {
		parts = append(parts, fmt.Sprintf("%d corrupt record(s)", s.VectorsCorrupt))
	}
	if s.VectorsStale > 0 {
		parts = append(parts, fmt.Sprintf("%d stale set(s) (the posting now chunks differently)", s.VectorsStale))
	}
	if s.VectorsRefused > 0 {
		parts = append(parts, fmt.Sprintf("%d posting(s) not stored (log full of higher-ranked postings, or unwritable)", s.VectorsRefused))
	}
	if s.VectorsEvicted > 0 {
		parts = append(parts, fmt.Sprintf("evicted %d", s.VectorsEvicted))
	}
	if s.VectorsErr != "" {
		parts = append(parts, "problem: "+s.VectorsErr)
	}
	if len(parts) == 0 {
		return ""
	}
	return "vectors: " + strings.Join(parts, "; ")
}

func notRun(rep semanticReport, why string, err error) semanticReport {
	rep.Note = "semantic matching not run: " + why
	if err != nil {
		rep.Note += ": " + oneLine(err.Error(), 200)
	}
	rep.Unavailable = errors.Is(err, semantic.ErrUnavailable)
	return rep
}

// warmOrder is the order a warm embeds in, for a cfg: the best Score first
// (RankContext.OrderOf with no semantic reading, the rank context the advance
// phase and kbmatch's candidates use, so the posting most worth reading is
// scored first), freshness as the tiebreak. Order only (Rule 7): a warm that
// the budget cuts short leaves the lowest-ranked postings for the next one.
func warmOrder(cfg config.Config) []orderOption {
	return warmOrderFor(cfg, "", nil, nil)
}

// warmOrderFor is warmOrder backed by the shared RankContext factory so warm
// ordering and vector-log eviction priorities apply fitted weights, calibration,
// user marks, kbmatch, and manual readings alongside config rules.
func warmOrderFor(cfg config.Config, stateDir string, mk map[posting.Key]marks.Mark, warnf func(string, ...any)) []orderOption {
	built := newRankContext(cfg, stateDir, nil, mk, rankContextOpts{IncludeSemantic: false})
	if warn := built.warningString(); warn != "" && warnf != nil {
		warnf("warm order: %s", warn)
	}
	return []orderOption{withWarmPriority(), withRankContext(built.rc)}
}

// warmDocs are the postings the Jobs views can list (kept, or marked). With no
// opts they go freshest first by the one freshness rule (orderAdvance,
// jobinsight.FreshAge); warmOrder's opts put the best Score first, so a capped
// warm scores what the owner is about to read.
func warmDocs(recs []ledger.Record, mk map[posting.Key]marks.Mark, opts ...orderOption) []semantic.Doc {
	todo, _ := warmRecords(recs, mk, opts...)
	return recordDocs(todo)
}

// warmRecords are the records warmDocs embeds, in opts' order, with the Score
// they were ordered by (orderAdvance's, nil when opts read no Score).
func warmRecords(recs []ledger.Record, mk map[posting.Key]marks.Mark, opts ...orderOption) ([]ledger.Record, map[posting.Key]float64) {
	var todo []ledger.Record
	for _, r := range recs {
		// A closed job someone marked has no resident text (ledger.Record.BodyEvicted):
		// embedding its title alone would score a different text than the Jobs views
		// look up, so it is left out rather than warmed wrongly.
		if jobview.InView("all", r, mk[r.Key]) && !r.BodyEvicted {
			todo = append(todo, r)
		}
	}
	scores := orderAdvance(todo, recs, nil, opts...)
	return todo, scores
}

// warmRanked is the postings a warm embeds in warmOrder, with the priority the
// chunk-vector log keeps their vectors by: the same Score that ordered them, so
// what a warm embeds first is what a full log evicts last.
func warmRanked(recs []ledger.Record, mk map[posting.Key]marks.Mark, cfg config.Config) ([]semantic.Doc, map[string]float64) {
	return warmRankedIn(recs, mk, cfg, "", nil)
}

// warmRankedIn is warmRanked using stateDir for kbmatch and manual lookups.
func warmRankedIn(recs []ledger.Record, mk map[posting.Key]marks.Mark, cfg config.Config, stateDir string, warnf func(string, ...any)) ([]semantic.Doc, map[string]float64) {
	todo, scores := warmRecords(recs, mk, warmOrderFor(cfg, stateDir, mk, warnf)...)
	return recordDocs(todo), vectorRanks(todo, scores)
}

// recordDocs are recs as the warm's input, in recs' order.
func recordDocs(recs []ledger.Record) []semantic.Doc {
	docs := make([]semantic.Doc, len(recs))
	for i, r := range recs {
		docs[i] = semantic.Doc{Key: string(r.Key), Title: r.Posting.Title, Description: r.Posting.Description}
	}
	return docs
}

// vectorRanks are the TextHashes of recs, each with its Score: the postings
// whose vectors the chunk-vector log keeps before it evicts anything else, and
// how long it keeps them (semantic.Matcher.SetVectorPriority; the higher Score
// lasts longer). One text under several postings takes the best Score. A posting
// without a Score (scores nil) ranks 0, so age decides among them. The result is
// never nil: an empty one names an empty live set.
func vectorRanks(recs []ledger.Record, scores map[posting.Key]float64) map[string]float64 {
	ranks := make(map[string]float64, len(recs))
	for _, r := range recs {
		h := semantic.TextHash(r.Posting.Title, r.Posting.Description)
		s := scores[r.Key]
		if old, ok := ranks[h]; !ok || s > old {
			ranks[h] = s
		}
	}
	return ranks
}

// openScoreCache opens the score cache for the model. A cache file that cannot
// be read holds nothing the model cannot recompute, so it is removed and
// started again; rebuilt says so.
func openScoreCache(emb semantic.Embedder, p semantic.Profile, dir string) (m *semantic.Matcher, rebuilt bool, err error) {
	m, err = semantic.NewMatcher(emb, p, dir)
	if err == nil || !errors.Is(err, semantic.ErrCache) {
		return m, false, err
	}
	for _, name := range []string{"semantic-profile.json", "semantic-scores.json"} {
		if rerr := os.Remove(filepath.Join(dir, name)); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			return nil, false, errors.Join(err, rerr)
		}
	}
	m, err = semantic.NewMatcher(emb, p, dir)
	return m, err == nil, err
}

// warmSemantic scores up to max of recs' browsable postings against the
// owner's knowledge base and caches the scores under stateDir. It never returns
// an error: whatever stopped it is in the report.
func warmSemantic(ctx context.Context, cfg config.Config, stateDir string, recs []ledger.Record, mk map[posting.Key]marks.Mark, max int) semanticReport {
	docs, ranks := warmRankedIn(recs, mk, cfg, stateDir, nil)
	return warmSemanticWith(ctx, cfg, stateDir, docs, ranks, max)
}

// withMarkedText returns recs with the description of every record warmDocs
// would embed but All() left empty: a closed job (Dead, Dropped, Duplicate) the
// owner marked has its text evicted from memory (ledger.Record.BodyEvicted),
// and without it the job would lose its semantic score. Only those records are
// read back from l, never every closed job.
func withMarkedText(l ledger.Ledger, recs []ledger.Record, mk map[posting.Key]marks.Mark) []ledger.Record {
	for i, r := range recs {
		if r.BodyEvicted && jobview.InView("all", r, mk[r.Key]) {
			recs[i] = ledger.Full(l, r)
		}
	}
	return recs
}

// unreadableMarked counts the records warmDocs would embed but whose stored
// text is still evicted after withMarkedText (the ledger could not read it
// back): they are left out of the warm, and the run says how many.
func unreadableMarked(recs []ledger.Record, mk map[posting.Key]marks.Mark) int {
	n := 0
	for _, r := range recs {
		if r.BodyEvicted && jobview.InView("all", r, mk[r.Key]) {
			n++
		}
	}
	return n
}

// noteUnreadable adds the count of marked postings left out of the warm to the
// report's note. A count only, never any text.
func (r *semanticReport) noteUnreadable(n int) {
	if n == 0 {
		return
	}
	msg := fmt.Sprintf("%d marked posting(s) not warmed: stored description unreadable", n)
	if r.Note != "" {
		msg = r.Note + "; " + msg
	}
	r.Note = msg
}

// noteMarks records that the Jobs marks could not be read, so the warm saw
// kept postings only. The marks clause stays even when the earlier note is
// already long. A nil error changes nothing.
func noteMarks(r *semanticReport, err error) {
	if r == nil || err == nil {
		return
	}
	clause := "marks could not be read: " + oneLine(err.Error(), maxStageNote)
	if r.Note == "" {
		r.Note = clause
		return
	}
	joined := r.Note + "; " + clause
	if utf8.RuneCountInString(joined) <= 2*maxStageNote {
		r.Note = joined
		return
	}
	r.Note = oneLine(r.Note, maxStageNote) + "; " + clause
}

// warmSemanticRun is warmSemantic as the daily run calls it; a variable only so
// a test can see the records the run hands the warm.
var warmSemanticRun = warmSemantic

// The daily run spends semantic.warm_per_run (L) in two warms, so the posting
// the decision model reads first is already scored and the digest's kept
// postings are too. Before the advance phase it may embed up to
// L - L/4 live postings (they feed triage, so they go first); after it, the
// kept postings get whatever L the first warm did not use, at least L/4 when
// the first warm spends all it may. Cached postings cost nothing in either.
func preAdvanceBudget(limit int) int { return limit - limit/4 }

// postAdvanceBudget is what the first warm left of limit. Only the postings it
// embedded (Scored) were spent: Rescored ones came from stored vectors, cost no
// embedding, and are not counted against warm_per_run in either warm.
func postAdvanceBudget(limit int, pre *semanticReport) int {
	if pre == nil {
		return limit
	}
	return max(limit-pre.Scored, 0)
}

// preAdvanceDocs are the live postings the title rule would not drop: the ones
// the advance phase may hand to the decision model. They go in titleRank and
// opts order (matching advancePlan when called with titleRank, warmOrderFor,
// and withUSFirst).
func preAdvanceDocs(recs []ledger.Record, drop func(ledger.Record) bool, titleRank func(posting.Posting) int, opts ...orderOption) []semantic.Doc {
	var todo []ledger.Record
	for _, r := range recs {
		if r.Status == posting.Live && (drop == nil || !drop(r)) {
			todo = append(todo, r)
		}
	}
	orderAdvance(todo, recs, titleRank, opts...)
	return recordDocs(todo)
}

// warmBeforeAdvance scores the live postings pipeline.Advance may triage so that
// advanceOrder can put the best matches first. It only orders (Rule 7) and
// never fails the run: whatever stopped it is in the report kept for the run
// record, and the advance phase goes on regardless.
func (w *wired) warmBeforeAdvance(ctx context.Context, recs []ledger.Record, drop func(ledger.Record) bool) {
	if !w.cfg.SemanticOn() || ctx.Err() != nil {
		return
	}
	w.mu.Lock()
	usFirst := w.tuned.USFirst || w.cfg.AdvanceUSFirst
	w.mu.Unlock()
	rank := w.titleRank()

	// The live set (what a compaction of the vector log keeps first) is every
	// browsable posting, ranked by Score, so it needs the marks. Marks that cannot
	// be read give no live set at all, never a partial one: the log then evicts by
	// age alone rather than treat a marked posting as closed.
	mk, merr := marks.ReadMarks(marks.Dir(w.stateDir))
	if merr != nil {
		w.warnf("before advance: marks could not be read: %s", oneLine(merr.Error(), maxStageNote))
		mk = nil
	}
	warmOpts := warmOrderFor(w.cfg, w.stateDir, mk, w.warnf)
	var ranks map[string]float64
	if merr == nil {
		todo, scores := warmRecords(recs, mk, warmOpts...)
		ranks = vectorRanks(todo, scores)
	}
	preOpts := append(append([]orderOption(nil), warmOpts...), withUSFirst(usFirst))
	rep := warmSemanticWith(ctx, w.cfg, w.stateDir, preAdvanceDocs(recs, drop, rank, preOpts...), ranks, preAdvanceBudget(w.cfg.SemanticWarmLimit()))
	w.mu.Lock()
	w.semPre = &rep
	w.mu.Unlock()
	if rep.Note != "" {
		w.warnf("before advance: %s", rep.Note)
	}
}

// advanceOrder is the order option that ranks the advance phase by knowledge-base
// match, or nil (title rank, freshness, ledger order) when there is no cache.
func (w *wired) advanceOrder() orderOption {
	if !w.cfg.SemanticOn() {
		return nil
	}
	mk := readMarksForRanking(w.stateDir, w.warnf)
	built := newRankContext(w.cfg, w.stateDir, nil, mk, rankContextOpts{IncludeSemantic: true})
	if warn := built.warningString(); warn != "" {
		w.warnf("advance order: %s", warn)
	}
	return withRankContext(built.rc)
}

// warmSemanticDocs scores up to max of docs, naming no live set for the
// chunk-vector log (age alone decides what a compaction evicts).
func warmSemanticDocs(ctx context.Context, cfg config.Config, stateDir string, docs []semantic.Doc, max int) semanticReport {
	return warmSemanticWith(ctx, cfg, stateDir, docs, nil, max)
}

// warmSemanticWith scores up to max of docs; warmSemantic's body. ranks is the
// Score of each posting still browsable, by TextHash (nil names none): a
// compaction of the vector log evicts the vectors of the rest first, then the
// lowest Score (semantic.Matcher.SetVectorPriority).
func warmSemanticWith(ctx context.Context, cfg config.Config, stateDir string, docs []semantic.Doc, ranks map[string]float64, max int) (rep semanticReport) {
	if !cfg.SemanticOn() {
		return notRun(rep, "semantic.snapshot and kb.bank are not both set", nil)
	}
	prof, err := semanticProfile(ctx, cfg)
	if err != nil {
		return notRun(rep, "the knowledge base profile could not be built", err)
	}
	rep.GenericTarget = prof.GenericTarget
	if len(docs) == 0 {
		rep.Ran = true
		return rep
	}
	wctx, cancel := context.WithTimeout(ctx, semanticWarmTimeout)
	defer cancel()
	emb, closeEmb, err := openJoinedEmbedder(wctx, cfg)
	if err != nil {
		return notRun(rep, "the embedding model could not be loaded", err)
	}
	// A close deferred past a running Embed, or a close that failed, is a
	// fault the report carries.
	defer func() {
		if err := closeEmb(); err != nil {
			rep.Note = strings.TrimPrefix(rep.Note+"; semantic: "+closeNote(err), "; ")
		}
	}()
	m, rebuilt, err := openScoreCache(emb, prof, semanticDir(stateDir))
	if err != nil {
		return notRun(rep, "the score cache could not be opened", err)
	}
	m.SetVectorPriority(pinLabelled(ranks, stateDir))
	r, werr := m.Warm(wctx, docs, max)
	rep.Ran = true
	rep.fromWarm(r)
	rep.Rebuilt = rebuilt
	switch {
	case errors.Is(werr, semantic.ErrWarmBusy):
		rep.Ran = false
		rep.Note = werr.Error()
	case werr != nil && r.Unavailable:
		rep.Ran = false
		rep.Note = "semantic matching not run: " + oneLine(werr.Error(), 200)
	case werr != nil:
		rep.Note = "semantic matching stopped early: " + oneLine(werr.Error(), 200)
	}
	return rep
}

// logSemantic writes the report as one or two stderr lines of counts and reasons.
func (e *env) logSemantic(rep semanticReport) {
	if rep.Ran {
		fmt.Fprintf(e.stderr, "vani: semantic: %s\n", rep.countsLine())
	}
	if rep.GenericTarget {
		fmt.Fprintf(e.stderr, "vani: semantic: target_summary is empty: ranking against the generic default target (%q), not your roles; set target_summary in the config, or apply a track (vani track use)\n", semantic.DefaultTarget)
	}
	if rep.Rebuilt {
		fmt.Fprintln(e.stderr, "vani: semantic: the score cache was unreadable and was started again")
	}
	if l := rep.vectorsLine(); l != "" {
		fmt.Fprintf(e.stderr, "vani: semantic: %s\n", l)
	}
	if rep.Note != "" {
		fmt.Fprintf(e.stderr, "vani: %s\n", rep.Note)
	}
}

// semanticLookup opens the cache-only matcher for cfg, loading no model. It
// returns nil when semantic matching is off, has no scores yet, or cannot be
// opened; warning says why in the last two cases. Unknown stays unknown: the
// ranker takes its prior, never a score of 0.
func semanticLookup(cfg config.Config, stateDir string) (m *semantic.Matcher, warning string) {
	return semanticLookupKept(cfg, stateDir, nil, nil)
}

// semanticLookupKept is semanticLookup that opens through kept (a resident
// reader's, semantic.Lookups), so an unchanged score file is not decoded
// again; nil opens it now.
func semanticLookupKept(cfg config.Config, stateDir string, kept *semantic.Lookups, profile profileFunc) (m *semantic.Matcher, warning string) {
	if !cfg.SemanticOn() {
		return nil, ""
	}
	if profile == nil {
		profile = onceProfile(cfg)
	}
	prof, err := profile()
	if err != nil {
		return nil, "knowledge-base matching is off: the profile could not be built: " + oneLine(err.Error(), 200)
	}
	if kept != nil {
		m, err = kept.Open(prof, semanticDir(stateDir), semanticModelPrefix(cfg))
	} else {
		m, err = semantic.OpenLookupFor(prof, semanticDir(stateDir), semanticModelPrefix(cfg))
	}
	if errors.Is(err, semantic.ErrModelMismatch) {
		return nil, "knowledge-base scores are from another model; run `vani semantic warm`"
	}
	if err != nil {
		return nil, "knowledge-base matching is off: the score cache could not be read: " + oneLine(err.Error(), 200)
	}
	if m.Len() == 0 {
		return nil, "knowledge-base matching has no scores yet; run `vani semantic warm`"
	}
	return m, ""
}

// semanticScore is the Lookup keyed the way Warm stores: posting key and the
// hash of the text that was scored.
func semanticScore(m *semantic.Matcher, r ledger.Record) (semantic.Match, bool) {
	return m.Lookup(string(r.Key), semantic.TextHash(r.Posting.Title, r.Posting.Description))
}

// semanticRank is jobinsight.RankContext.Semantic over m; nil for no matcher.
func semanticRank(m *semantic.Matcher) func(ledger.Record) (float64, bool) {
	if m == nil {
		return nil
	}
	return func(r ledger.Record) (float64, bool) {
		mt, ok := semanticScore(m, r)
		// A thin match rests on too little text to rank by: unknown, so the
		// ranker takes its prior rather than a confident number.
		return mt.Score, ok && !mt.Thin
	}
}

// digestOptions are the digest's ranking inputs for cfg; the warning is for the
// caller to print.
func digestOptions(cfg config.Config, stateDir string) (digest.Options, string) {
	built := newRankContext(cfg, stateDir, nil, nil, rankContextOpts{IncludeSemantic: true})
	return digest.Options{
		Semantic:            built.rc.Semantic,
		Rules:               built.rc.DropRules,
		TitleRank:           built.rc.TitleRank,
		KBMatch:             built.rc.KBMatch,
		AgeNeutral:          built.rc.AgeNeutral,
		HalfLifeDays:        built.rc.HalfLifeDays,
		Weights:             built.rc.Weights,
		EscalateBelowP:      built.rc.EscalateBelowP,
		Manual:              built.rc.Manual,
		TopOpen:             cfg.DigestTopOpen(),
		ExploreBelowFold:    cfg.DigestExploreBelowFold(),
		ExploreDropped:      cfg.DigestExploreDropped(),
		StaleBoards:         readStaleBoardPrefixes(stateDir, cfg.Watchlist, now()),
		WatchedBoards:       pipeline.WatchedPrefixSet(cfg.Watchlist),
		PartialFreshnessTTL: cfg.PartialFreshnessTTL(),
		TopOpenMaxAge:       cfg.DigestTopOpenMaxAge(),
		Companies:           samecompany.NewCompanies(cfg.Watchlist),
	}, built.warningString()
}

// attachSemantic opens the lookup matcher into in and wires in.rc.Semantic.
func (in *insight) attachSemantic(cfg config.Config, stateDir string, profile profileFunc) {
	fn, warning := in.attachSemanticLookup(cfg, stateDir, profile)
	in.warn(warning)
	in.rc.Semantic = fn
}

// attachSemanticLookup opens the lookup matcher into in (jobsinsight.go
// newInsightWith) and returns the RankContext.Semantic callback and any warning.
// A failure leaves semantic unknown.
func (in *insight) attachSemanticLookup(cfg config.Config, stateDir string, profile profileFunc) (func(ledger.Record) (float64, bool), string) {
	var kept *semantic.Lookups
	if in.res != nil {
		kept = &in.res.lookups
	}
	m, warning := semanticLookupKept(cfg, stateDir, kept, profile)
	in.sem = m
	if m == nil {
		return nil, warning
	}
	// semanticRank's rule over the memoized match, which semanticInto shares.
	return func(r ledger.Record) (float64, bool) {
		mt, ok := in.semanticMatch(r)
		return mt.Score, ok && !mt.Thin
	}, warning
}

// semanticInto fills j's semantic match when one is cached for r.
func (in *insight) semanticInto(j *jobview.Job, r ledger.Record) {
	if mt, ok := in.semanticMatch(r); ok {
		j.Semantic = &jobview.Semantic{Score: mt.Score, Evidence: mt.Evidence, Thin: mt.Thin}
	}
}

// semanticMatch is semanticScore over in.sem, remembered per posting: a listed
// job's match is read for its rank and again for its row, and each read hashes
// the whole posting text. A remembered match is reused only while the posting's
// title and description are the text it was looked up for. Evidence is shared
// between the rank and the row; neither changes it.
func (in *insight) semanticMatch(r ledger.Record) (semantic.Match, bool) {
	if in.sem == nil {
		return semantic.Match{}, false
	}
	p := r.Posting
	in.semMemo.mu.Lock()
	e, hit := in.semMemo.m[r.Key]
	in.semMemo.mu.Unlock()
	if hit && e.title == p.Title && e.description == p.Description {
		return e.mt, e.ok
	}
	mt, ok := in.sem.Lookup(string(r.Key), in.textHashOf(r)) // semanticScore, by the read's facts
	in.semMemo.mu.Lock()
	if in.semMemo.m == nil {
		in.semMemo.m = map[posting.Key]semMemoEntry{}
	}
	in.semMemo.m[r.Key] = semMemoEntry{title: p.Title, description: p.Description, mt: mt, ok: ok}
	in.semMemo.mu.Unlock()
	return mt, ok
}

// semMemo holds semanticMatch's answers for one insight (one snapshot), one per
// posting asked. Safe for concurrent use; the zero value is ready.
type semMemo struct {
	mu sync.Mutex
	m  map[posting.Key]semMemoEntry
}

type semMemoEntry struct {
	title, description string
	mt                 semantic.Match
	ok                 bool
}
