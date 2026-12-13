package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/kbmatch"
	"github.com/bharathvbcr/Vani/internal/expyears"
	"github.com/bharathvbcr/Vani/internal/jobfacts"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/samecompany"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// jobsRead is the Jobs views' read of the state: the snapshot and marks
// jobsState returns, and the text facts (internal/jobfacts) of every record a
// view reads the text of. A record whose facts were stored and still match it
// keeps its description in the events file (BodyEvicted), so the read loads
// only the descriptions of postings that are new or changed since a read last
// derived them.
type jobsRead struct {
	snap  ledger.Snapshot
	m     map[posting.Key]marks.Entry
	facts *textFacts
	// gen is the resident Reader's generation snap was taken at
	// (jobsResident.read); 0 without a resident.
	gen uint64
	// cfg is the config this read was taken under (cfgErr why it could not
	// be read): the view's insight ranks under the same one, read once.
	cfg    config.Config
	cfgErr error
}

// textFacts is each in-scope record's facts for one read. The slices in a
// Facts are shared by every reader and never changed.
type textFacts struct {
	m map[posting.Key]jobfacts.Facts
	// Served is how many came from the store, Derived how many were derived
	// from text this read (and saved for the next).
	Served, Derived int
	// Store is how the store was found ("loaded", "empty: <why>"), Saved
	// what saving it did ("saved", "unchanged", "skipped: ...").
	Store, Saved string

	mu      sync.Mutex
	missing []posting.Key // lean records a deriver asked for (factsOf)
	noted   int           // every such ask, including those missing does not hold

	// kept is the resident's kept facts this read's m is (readKeep), nil when
	// m is this read's own. A kept m is shared and never changed.
	kept *keptFacts
}

// jobsFactsPath is where the Jobs views keep their facts: beside the ledger
// checkpoint.
func (e *env) jobsFactsPath() string { return filepath.Join(e.stateDir, "readmodel", "jobfacts") }

// jobsResident is what a long-lived Jobs reader (`vani jobs serve`) keeps
// between reads: one ledger Reader, advanced to the events file's end before
// each read, the facts store, opened once, and what was derived from the
// records alone while they stay unchanged (the company-history groups). A
// command run once has none and opens both for its one read.
//
// Nothing kept here is computed from the marks, the config's other settings,
// the clock or a request's flags: each read pairs the kept parts with its own.
type jobsResident struct {
	rd    *ledger.Reader
	store *jobfacts.Store

	// lookups keeps the opened semantic scores while their file is unchanged;
	// memo the per-title and per-place answers (rankMemo).
	lookups semantic.Lookups
	memo    *rankMemo

	// advanceMu serializes r.rd.Advance() and r.rd.Snapshot() so each
	// generation labels the exact records it counts without holding mu across
	// ledger I/O. Lock ordering: advanceMu is always acquired before mu, never
	// while holding mu.
	advanceMu sync.Mutex

	// mu is the short state lock guarding gen, finds, findBuilds, readGen,
	// refresh, refreshes, refreshErr, closed, warning state, and deferred
	// checkpoint tracking.
	mu  sync.Mutex
	gen uint64

	// sameMu guards the kept company-history groups: built from the records
	// of generation sameGen under the watchlist domains sameCo (Companies.Key).
	sameMu     sync.Mutex
	same       *samecompany.Groups
	sameGen    uint64
	sameCo     string
	sameBuilds int // how many Groups were built, for tests

	// rows keeps each record's static row fields per generation; blends each
	// posting's score Blend under what it read (jobsblends.go).
	rows   jobview.KeptRows
	blends blendKeep
	// reads keeps the facts map, the learned blurbs and the manual readings
	// of a Jobs view's read (jobsreadkeep.go).
	reads readKeep

	// finds is the find view (records and link index) of generation
	// finds.gen, guarded by mu; findBuilds counts the views built, for tests.
	finds      *findView
	findBuilds int
	// readGen is the generation the last view read (read) returned: a find
	// view older than it is refreshed before a find answers. refresh is the
	// find view's refresh in flight (findRefresh), refreshes how many were
	// started and refreshErr the last one's failure (for tests). closed is set
	// by Close. All guarded by mu.
	readGen    uint64
	refresh    *findRefresh
	refreshes  int
	refreshErr error
	closed     bool
	// clock is the time (nil: time.Now); refreshHook (nil: none) runs first in
	// every refresh, failing it with its error; closeWait (0: findCloseWait)
	// bounds Close's wait. Tests set them.
	clock       func() time.Time
	refreshHook func() error
	closeWait   time.Duration
	// stderr is where a failed refresh is said (noteRefresh); refreshSaid is
	// the failure said last, "" after a refresh that worked; saying is set
	// while a warning is being written; lastRefresh is the refresh started
	// last (for tests, which wait on its said). Guarded by mu.
	stderr      io.Writer
	refreshSaid string
	saying      bool
	lastRefresh *findRefresh
	// matchHook (nil: none) runs in each find just before its match, with mu
	// released; viewHook (nil: none) in a refresh between its snapshot and
	// its view's install, with mu released; advanceHook (nil: none) runs
	// inside advance() while advanceMu is held and mu is released. Tests set them.
	matchHook   func()
	viewHook    func()
	advanceHook func()

	// Deferred checkpoint state, guarded by mu. The resident opens its Reader
	// with SaveAfter: 0 so request-path Advance never runs gob encoding and
	// fsync inline; instead, foldedBytes accumulates r.rd.Info().Folded across
	// OpenReader and Advance calls, and once it reaches jobsCheckpointAfter an
	// idle timer (or Close) runs r.rd.SaveCheckpoint().
	checkpoint   bool
	foldedBytes  int64
	ckptTimer    *time.Timer
	ckptTimerGen uint64
	ckptSaving   bool
	ckptDone     chan struct{}
	ckptSaves    int
	ckptIdle     time.Duration // 0: ckptIdleWait; tests lower it

	// cfgMu guards cfg, the config a find read last (jobsResident.config), and
	// configReads, how many times a find read and validated the file.
	cfgMu       sync.Mutex
	cfg         *keptConfig
	configReads int
}

// read advances the Reader to the events file's end and snapshots it, with the
// generation the snapshot belongs to. A find after it reads these records or
// newer (readGen).
func (r *jobsResident) read() (ledger.Snapshot, uint64, error) {
	r.advanceMu.Lock()
	defer r.advanceMu.Unlock()
	gen, err := r.advance()
	if err != nil {
		return ledger.Snapshot{}, 0, err
	}
	snap := r.rd.Snapshot()
	r.mu.Lock()
	if gen > r.readGen {
		r.readGen = gen
	}
	if r.ckptTimer != nil {
		r.armCkptTimerLocked()
	}
	r.mu.Unlock()
	return snap, gen, nil
}

// advance advances the Reader to the events file's end, counting a change in
// gen and accumulating folded bytes for deferred checkpointing. Caller holds
// r.advanceMu and must NOT hold r.mu.
func (r *jobsResident) advance() (uint64, error) {
	if r.advanceHook != nil {
		r.advanceHook()
	}
	changed, err := r.rd.Advance()
	if err != nil {
		return 0, fmt.Errorf("jobs: read the ledger: %w", err)
	}
	folded := r.rd.Info().Folded
	r.mu.Lock()
	if changed {
		r.gen++
	}
	gen := r.gen
	r.noteFoldedLocked(folded)
	r.mu.Unlock()
	return gen, nil
}

// idleWait is how long the resident waits without requests before writing a
// deferred checkpoint.
func (r *jobsResident) idleWait() time.Duration {
	if r.ckptIdle > 0 {
		return r.ckptIdle
	}
	return ckptIdleWait
}

// noteFoldedLocked adds folded bytes from OpenReader or Advance and arms (or
// resets) the idle checkpoint timer once the cumulative threshold is reached.
// Caller holds r.mu.
func (r *jobsResident) noteFoldedLocked(folded int64) {
	if folded > 0 {
		r.foldedBytes += folded
	}
	if r.checkpoint && !r.closed && !r.ckptSaving && r.foldedBytes >= jobsCheckpointAfter {
		r.armCkptTimerLocked()
	}
}

// armCkptTimerLocked schedules (or resets) the deferred checkpoint idle timer.
// Caller holds r.mu.
func (r *jobsResident) armCkptTimerLocked() {
	if r.closed || !r.checkpoint || r.ckptSaving || r.foldedBytes < jobsCheckpointAfter {
		return
	}
	r.stopCkptTimerLocked()
	r.ckptTimerGen++
	gen := r.ckptTimerGen
	r.ckptTimer = time.AfterFunc(r.idleWait(), func() {
		r.saveCheckpointDeferred(gen)
	})
}

// stopCkptTimerLocked cancels any pending idle checkpoint timer and invalidates
// any callback already racing on r.mu. Caller holds r.mu.
func (r *jobsResident) stopCkptTimerLocked() {
	r.ckptTimerGen++
	if r.ckptTimer != nil {
		r.ckptTimer.Stop()
		r.ckptTimer = nil
	}
}

// saveCheckpointDeferred writes the checkpoint when the idle timer fires.
func (r *jobsResident) saveCheckpointDeferred(timerGen uint64) {
	r.mu.Lock()
	if r.closed || !r.checkpoint || r.ckptSaving || r.ckptTimerGen != timerGen || r.foldedBytes < jobsCheckpointAfter {
		r.mu.Unlock()
		return
	}
	r.ckptTimer = nil
	r.ckptSaving = true
	done := make(chan struct{})
	r.ckptDone = done
	foldedBefore := r.foldedBytes
	r.mu.Unlock()

	err := r.rd.SaveCheckpoint()

	r.mu.Lock()
	r.ckptSaving = false
	r.ckptDone = nil
	if err == nil {
		r.foldedBytes = max(0, r.foldedBytes-foldedBefore)
		r.ckptSaves++
		if !r.closed && r.foldedBytes >= jobsCheckpointAfter {
			r.armCkptTimerLocked()
		}
	}
	r.mu.Unlock()
	close(done)
}

// now is the resident's clock.
func (r *jobsResident) now() time.Time {
	if r.clock != nil {
		return r.clock()
	}
	return time.Now()
}

// A find under `vani jobs serve` answers from a find view that may be stale
// (stale-while-revalidate), so that the daemon's appends never put a rebuild
// (about 0.4 s on a 150k-record ledger, more with a checkpoint save) in a
// find's path:
//   - a view taken findRefreshAfter ago or less is served as it is;
//   - an older one, up to findStaleMax, is served as it is too, and a refresh
//     (advance the Reader, rebuild the view when the records changed) starts
//     in the background;
//   - with no view, one older than findStaleMax, one older than the records a
//     view read (list, show...) returned, or a clock that went back, the find
//     waits for a refresh, and a refresh that failed is its error;
//   - --fresh waits for a refresh started after the find arrived.
//
// One refresh runs at a time: finds that need one join it. A posting
// appended, moved or removed is therefore found or missed as before for at
// most findStaleMax, and usually about findRefreshAfter plus a refresh's
// time. Marks and the config are read per find, whatever the view's age.
const (
	findRefreshAfter = 5 * time.Second
	findStaleMax     = 60 * time.Second
	// findCloseWait bounds how long Close waits for a refresh or deferred
	// checkpoint save in flight.
	findCloseWait = 30 * time.Second
	// ckptIdleWait is how long serve sits idle after folding at least
	// jobsCheckpointAfter bytes before writing a deferred checkpoint.
	ckptIdleWait = 10 * time.Second
)

// errResidentClosed is what a refresh after Close returns.
var errResidentClosed = errors.New("jobs: the server is shutting down")

// findRefresh is one refresh of the find view: done closes when it ended, err
// is why it failed, and said closes once its failure is written to stderr
// (at once when it says nothing), after done.
type findRefresh struct {
	done chan struct{}
	err  error
	said chan struct{}
}

// startRefresh is the refresh in flight, or a new one started in the
// background. r.mu is held.
func (r *jobsResident) startRefresh() *findRefresh {
	if r.refresh != nil {
		return r.refresh
	}
	f := &findRefresh{done: make(chan struct{}), said: make(chan struct{})}
	r.refresh, r.lastRefresh = f, f
	r.refreshes++
	go func() {
		defer close(f.said)
		err := r.refreshView()
		r.mu.Lock()
		f.err, r.refreshErr, r.refresh = err, err, nil
		say := r.noteRefresh(err)
		r.mu.Unlock()
		close(f.done)
		// Said after the refresh ended and outside mu: a stderr that blocks
		// (a pipe nobody reads) holds up no find and no later refresh, only
		// this goroutine, and at most one such write is in flight (saying).
		if say == "" {
			return
		}
		if r.stderr != nil {
			fmt.Fprintf(r.stderr, "vani: jobs serve: the find view was not refreshed, and finds answer from the one before it (at most %s old, then they fail): %s\n", findStaleMax, say)
		}
		r.mu.Lock()
		r.saying = false
		r.mu.Unlock()
	}()
	return f
}

// refreshView advances the Reader and, when the records changed, builds the
// find view of the new generation outside mu (finds go on reading the old one
// meanwhile) and installs it. An unchanged ledger only renews the view's age.
// After Close it touches nothing.
func (r *jobsResident) refreshView() error {
	if r.refreshHook != nil {
		if err := r.refreshHook(); err != nil {
			return err
		}
	}
	// Advance and Snapshot run under advanceMu (not mu), so stale-while-revalidate
	// finds can pick r.finds under mu without waiting on an active Advance.
	r.advanceMu.Lock()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.advanceMu.Unlock()
		return errResidentClosed
	}
	at := r.now()
	r.mu.Unlock()
	gen, err := r.advance()
	if err != nil {
		r.advanceMu.Unlock()
		return err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.advanceMu.Unlock()
		return errResidentClosed
	}
	if r.finds != nil && r.finds.gen == gen {
		v := *r.finds
		v.at = at
		r.finds = &v
		r.mu.Unlock()
		r.advanceMu.Unlock()
		return nil
	}
	r.mu.Unlock()
	snap := r.rd.Snapshot()
	r.advanceMu.Unlock()
	if r.viewHook != nil {
		r.viewHook()
	}
	v := newFindView(snap, gen)
	v.at = at
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errResidentClosed
	}
	r.finds = &v
	r.findBuilds++
	return nil
}

// find matches page against the find view, under the age rules above (fresh:
// --fresh). mu is held only to pick the view; the descriptions the match reads
// back are the Reader's, which a refresh may have advanced past the view (the
// view's age bounds that too). The matched company's facts come from the
// resident's facts store (fileFacts), derived only for records it holds none
// current for; wholeText (the config's exclusions read descriptions) reads
// every one of them whole.
func (r *jobsResident) findViewSnapshot(fresh bool) (findView, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return findView{}, errResidentClosed
	}
	if r.ckptTimer != nil {
		r.armCkptTimerLocked()
	}
	now := r.now()
	v := r.finds
	switch {
	case fresh || v == nil || v.gen < r.readGen || now.Before(v.at) || now.Sub(v.at) > findStaleMax:
		for round := 0; ; round++ {
			if (fresh || round > 0) && r.refresh != nil {
				prev := r.refresh
				r.mu.Unlock()
				<-prev.done
				r.mu.Lock()
			}
			f := r.startRefresh()
			r.mu.Unlock()
			<-f.done
			if f.err != nil {
				return findView{}, f.err
			}
			r.mu.Lock()
			if round > 0 || r.closed || r.finds == nil || r.finds.gen >= r.readGen {
				break
			}
		}
	case now.Sub(v.at) > findRefreshAfter:
		r.startRefresh()
	}
	if r.closed || r.finds == nil {
		r.mu.Unlock()
		return findView{}, errResidentClosed
	}
	view := *r.finds
	r.mu.Unlock()
	return view, nil
}

func (r *jobsResident) find(page string, m map[posting.Key]marks.Entry, wholeText, fresh bool) (findView, jobFindJSON, []ledger.Record, *textFacts, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return findView{}, jobFindJSON{}, nil, nil, errResidentClosed
	}
	if r.ckptTimer != nil {
		r.armCkptTimerLocked()
	}
	now := r.now()
	v := r.finds
	switch {
	case fresh || v == nil || v.gen < r.readGen || now.Before(v.at) || now.Sub(v.at) > findStaleMax:
		for round := 0; ; round++ {
			if (fresh || round > 0) && r.refresh != nil {
				// It may have read the events file before this find arrived.
				prev := r.refresh
				r.mu.Unlock()
				<-prev.done
				r.mu.Lock()
			}
			f := r.startRefresh()
			r.mu.Unlock()
			<-f.done
			if f.err != nil {
				return findView{}, jobFindJSON{}, nil, nil, f.err
			}
			r.mu.Lock()
			// A view's read that advanced the Reader while the refresh built
			// its view outside mu leaves that view older than the records the
			// read returned. Once more, then, with a refresh started now,
			// whose advance comes after that read: two rounds at most. A read
			// that lands while the second round builds its view too leaves
			// the find answering one generation behind it: a window that
			// needs a read during each of two refreshes in a row, closes with
			// the next find, and stays inside findStaleMax. It is kept rather
			// than failing the find or looping while reads keep landing.
			if round > 0 || r.closed || r.finds == nil || r.finds.gen >= r.readGen {
				break
			}
		}
	case now.Sub(v.at) > findRefreshAfter:
		r.startRefresh()
	}
	if r.closed || r.finds == nil {
		r.mu.Unlock()
		return findView{}, jobFindJSON{}, nil, nil, errResidentClosed
	}
	view, hook := *r.finds, r.matchHook
	r.mu.Unlock()
	// The match needs no mu: a view's records and index are never written
	// (a refresh installs a new view), the Reader and the facts store lock
	// themselves, and rows and facts are this find's own. So finds match at
	// once, and a view's read (list, show...) never waits on one. A Close
	// that lands during the match fails it with the Reader's ErrClosed.
	if hook != nil {
		hook()
	}
	out, rows, tf, err := view.match(r.rd, page, r.store, m, wholeText)
	return view, out, rows, tf, err
}

// sameGroups is the company-history groups of generation gen's records under
// co: the kept ones when they were built from that generation under domains
// that resolve alike, or new ones from recs, which are then kept. recs must be
// generation gen's records; Groups copies what it reads of them.
func (r *jobsResident) sameGroups(gen uint64, co *samecompany.Companies, recs []ledger.Record) *samecompany.Groups {
	key := co.Key()
	r.sameMu.Lock()
	defer r.sameMu.Unlock()
	if r.same != nil && r.sameGen == gen && r.sameCo == key {
		return r.same
	}
	r.same, r.sameGen, r.sameCo = samecompany.NewGroups(recs, co), gen, key
	r.sameBuilds++
	return r.same
}

// openJobsResident opens the ledger Reader (from the jobs checkpoint, with
// inline checkpoint saves disabled so serve defers them to idle/Close) and the
// facts store for e's state.
func (e *env) openJobsResident() (*jobsResident, error) {
	opts := e.jobsReaderOptions()
	opts.SaveAfter = 0
	rd, err := ledger.OpenReader(filepath.Join(e.stateDir, "ledger"), opts)
	if err != nil {
		return nil, fmt.Errorf("jobs: read the ledger: %w", err)
	}
	v, err := jobinsight.Default()
	if err != nil {
		rd.Close()
		return nil, err
	}
	res := &jobsResident{
		rd:         rd,
		store:      jobfacts.Open(e.jobsFactsPath(), jobfacts.Version(v)),
		memo:       newRankMemo(),
		stderr:     e.stderr,
		checkpoint: opts.Checkpoint != "",
	}
	res.mu.Lock()
	res.noteFoldedLocked(rd.Info().Folded)
	res.mu.Unlock()
	return res, nil
}

// noteRefresh is the failure of a refresh that just ended to say on stderr,
// or "": a failure is said once, not again by the refreshes that fail alike
// after it (every find past findRefreshAfter starts one), and said again
// only after a refresh worked or with a different error. Shutdown is not a
// failure. While a warning is still being written (saying) nothing more is
// said or recorded, so writes never pile up behind a stderr that blocks, and
// a different failure met meanwhile is said by the next refresh that fails
// so once the write is done. The caller clears saying after its write.
// r.mu is held.
func (r *jobsResident) noteRefresh(err error) string {
	switch {
	case err == nil:
		r.refreshSaid = ""
		return ""
	case errors.Is(err, errResidentClosed) || err.Error() == r.refreshSaid || r.saying:
		return ""
	}
	r.refreshSaid, r.saying = err.Error(), true
	return r.refreshSaid
}

// Close stops the find view's refreshes, flushes any pending deferred
// checkpoint, and releases the events file, within closeWait (findCloseWait)
// in all: a refresh holds advanceMu through its advance, and the Reader's own
// lock through any checkpoint save, neither of which can be interrupted. A
// refresh that has not begun its work finds the resident closed and does none;
// one in the Reader finishes there, installs nothing, and the Reader saves any
// pending checkpoint and closes after it. When the bound passes first Close
// returns an error, and the events file is released when that work ends.
func (r *jobsResident) Close() error {
	deprecationSeen.Delete(r) // what its finds warned of (warnDeprecatedOnceAs)
	done := make(chan error, 1)
	go func() {
		r.mu.Lock()
		r.closed = true
		r.stopCkptTimerLocked()
		f := r.refresh
		ckptDone := r.ckptDone
		r.mu.Unlock()
		if f != nil {
			<-f.done
		}
		if ckptDone != nil {
			<-ckptDone
		}
		r.mu.Lock()
		needSave := r.checkpoint && r.foldedBytes >= jobsCheckpointAfter
		foldedBefore := r.foldedBytes
		r.mu.Unlock()
		if needSave {
			if err := r.rd.SaveCheckpoint(); err == nil {
				r.mu.Lock()
				r.foldedBytes = max(0, r.foldedBytes-foldedBefore)
				r.ckptSaves++
				r.mu.Unlock()
			}
		}
		done <- r.rd.Close()
	}()
	wait := r.closeWait
	if wait <= 0 {
		wait = findCloseWait
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case err := <-done:
		return err
	case <-t.C:
		return fmt.Errorf("jobs: a find refresh or a ledger read still ran %s after shutdown began; the events file is released when it ends", wait)
	}
}

// jobsReader is the ledger Reader for one Jobs read, its snapshot and its
// release: the resident one, advanced to the events file's end (with the
// snapshot's generation, jobsResident.read), or a new one (generation 0).
func (e *env) jobsReader() (*ledger.Reader, ledger.Snapshot, uint64, func(), error) {
	if e.resident != nil {
		snap, gen, err := e.resident.read()
		if err != nil {
			return nil, ledger.Snapshot{}, 0, nil, err
		}
		return e.resident.rd, snap, gen, func() {}, nil
	}
	rd, err := ledger.OpenReader(filepath.Join(e.stateDir, "ledger"), e.jobsReaderOptions())
	if err != nil {
		return nil, ledger.Snapshot{}, 0, nil, fmt.Errorf("jobs: read the ledger: %w", err)
	}
	return rd, rd.Snapshot(), 0, func() { rd.Close() }, nil
}

// jobsFactsStore is the facts store for one Jobs read: the resident one, or
// the one on disk opened now.
func (e *env) jobsFactsStore(v *jobinsight.Vocab) *jobfacts.Store {
	if e.resident != nil {
		return e.resident.store
	}
	return jobfacts.Open(e.jobsFactsPath(), jobfacts.Version(v))
}

// jobsListRead is jobsState for the Jobs views (list, stats, gaps): the same
// snapshot, marks and exclusions, with text facts in place of descriptions
// wherever the stored facts still describe the posting.
//
// A record is read whole (its description loaded) when it is in jobsTextScope
// and has no current stored facts, or when the config's exclusions read
// descriptions (config.Exclude.ReadsDescriptions): then every in-scope record
// is read whole, as jobsState reads it, because an exclusion or the prefilter
// must match its text. Facts derived here are saved for the next read, and the
// store forgets postings no view reads.
func (e *env) jobsListRead() (jobsRead, error) {
	rd, snap, gen, release, err := e.jobsReader()
	if err != nil {
		return jobsRead{}, err
	}
	defer release()
	m, err := marks.Read(marks.Dir(e.stateDir))
	if err != nil {
		return jobsRead{}, fmt.Errorf("jobs: read marks: %w", err)
	}
	cfg, cfgErr := e.loadConfig()
	wholeText := cfgErr == nil && cfg.Exclude.ReadsDescriptions()
	v, err := jobinsight.Default()
	if err != nil {
		return jobsRead{}, err
	}
	tf, err := e.listFacts(rd, snap, gen, m, wholeText, v)
	if err != nil {
		return jobsRead{}, err
	}
	if cfgErr == nil {
		hideExcluded(snap.Records, m, cfg.Exclude)
	}
	e.lastFacts = tf
	return jobsRead{snap: snap, m: m, facts: tf, gen: gen, cfg: cfg, cfgErr: cfgErr}, nil
}

// listFacts is the text facts of snap's records in jobsTextScope(m): served
// from the facts store where they still describe the posting, else derived
// from the text, which it loads into snap (and saves to the store). Under
// `vani jobs serve` it reuses the facts map a read of the same generation,
// marks and store kept (readKeep).
func (e *env) listFacts(rd *ledger.Reader, snap ledger.Snapshot, gen uint64, m map[posting.Key]marks.Entry, wholeText bool, v *jobinsight.Vocab) (*textFacts, error) {
	store := e.jobsFactsStore(v)
	var reads *readKeep
	var key factsKey
	if e.resident != nil && !wholeText {
		reads = &e.resident.reads
		key = factsKey{gen: gen, changes: store.Changes(), vocab: v.Fingerprint()}
		key.marked, key.nMarked = reads.markedKey(m, snap.Records)
		if kf := reads.keptFactsFor(key); kf != nil {
			// The store is as it was after the kept read's own save, so a
			// read now would need no text and Save would have nothing to write.
			return &textFacts{m: kf.m, Served: kf.served, Store: store.Info(), Saved: "saved or unchanged", kept: kf}, nil
		}
	}
	tf := &textFacts{m: map[posting.Key]jobfacts.Facts{}, Store: store.Info()}

	keep := jobsTextScope(m)
	read, err := fileFacts(rd, store, v, snap.Records, keep, wholeText, tf)
	if err != nil {
		return nil, err
	}
	inScope := make(map[posting.Key]bool, len(snap.Records))
	for _, r := range snap.Records {
		if keep(r) {
			inScope[r.Key] = true
		}
	}
	store.Prune(func(k posting.Key) bool { return inScope[k] })
	saveErr := store.Save()
	switch {
	case saveErr == nil:
		tf.Saved = "saved or unchanged"
	case errors.Is(saveErr, jobfacts.ErrBusy):
		tf.Saved = "skipped: another read is saving"
	case errors.Is(saveErr, jobfacts.ErrNewerFormat):
		tf.Saved = "skipped: the store is a newer format (" + store.Info() + ")"
	default:
		// A cache that cannot be written costs the next read time, never an
		// answer: say so, and list.
		tf.Saved = "not saved: " + saveErr.Error()
		fmt.Fprintf(e.stderr, "vani: jobs: text facts not saved (the next list derives them again): %v\n", saveErr)
	}
	// Kept only when no other read edited the store between the lookups and
	// this save (the edit count is the one sampled before them), the read
	// loaded no text, and the store has nothing left unsaved.
	if reads != nil && read == 0 && saveErr == nil && store.Changes() == key.changes && !store.Dirty() {
		kf := &keptFacts{key: key, m: tf.m, served: tf.Served}
		reads.keepFacts(kf)
		tf.kept = kf
	}
	return tf, nil
}

// fileFacts puts in tf the facts of the records of recs that keep admits:
// served from store where they still describe the posting, else derived from
// the text, which it loads into recs, and put in store (saving the store is
// the caller's). With wholeText every admitted record is read whole, its
// facts current or not, for the exclusions to match its text. It returns how
// many records it read whole. The one owner of "facts for these records" for
// the list views (listFacts) and a find under `vani jobs serve`
// (findView.match).
func fileFacts(rd *ledger.Reader, store *jobfacts.Store, v *jobinsight.Vocab, recs []ledger.Record, keep func(ledger.Record) bool, wholeText bool, tf *textFacts) (int, error) {
	need := map[posting.Key]bool{}
	for _, r := range recs {
		if !keep(r) {
			continue
		}
		if fp, ok := rd.BodyFP(r.Key); ok {
			if !r.BodyEvicted {
				// A record that kept its text (a line the Reader could not
				// cut it from) is looked up under that text's fingerprint,
				// which is older than the Reader's when the read is.
				fp = descriptionFP(r.Posting.Description)
			}
			if f, ok := store.Get(r.Key, jobfacts.InputOf(r.Posting, fp)); ok {
				tf.m[r.Key] = f
				tf.Served++
				if !wholeText {
					continue
				}
			}
		}
		need[r.Key] = true
	}
	if len(need) > 0 {
		if err := rd.Hydrate(recs, func(r ledger.Record) bool { return need[r.Key] }); err != nil {
			return 0, fmt.Errorf("jobs: read the ledger: %w", err)
		}
	}
	for _, r := range recs {
		if !need[r.Key] || r.BodyEvicted {
			continue
		}
		if _, ok := tf.m[r.Key]; ok {
			continue // read whole for the exclusions; its facts were current
		}
		fp, ok := rd.BodyFP(r.Key)
		if !ok {
			continue // no event carried a posting: nothing to file it under
		}
		f := jobfacts.Derive(v, r.Posting)
		tf.m[r.Key] = f
		tf.Derived++
		// Filed only under the fingerprint of the text derived from, and only
		// while that is still the Reader's: a record may carry an older text
		// than the Reader holds now (a find's view is older than the Reader,
		// and a read's advance may land between its Hydrate and here). Such
		// facts answer this read alone; a read of the current text files them.
		if fp == descriptionFP(r.Posting.Description) {
			store.Put(r.Key, jobfacts.InputOf(r.Posting, fp), f)
		}
	}
	return len(need), nil
}

// descriptionFP is ledger.BodyFingerprint of desc as the ledger's writer
// encodes it (json.Marshal, which the Reader's fingerprints are of).
func descriptionFP(desc string) [16]byte {
	b, _ := json.Marshal(desc) // a string always marshals
	return ledger.BodyFingerprint(b[1 : len(b)-1])
}

// jobsView is jobsListRead and its insight, for one Jobs view command. The
// command calls in.facts.err() once it has built its reply.
func (e *env) jobsView(halfLife float64) (jobsRead, *insight, error) {
	rd, err := e.jobsListRead()
	if err != nil {
		return jobsRead{}, nil, err
	}
	in, err := e.newListInsight(halfLife, rd)
	if err != nil {
		return jobsRead{}, nil, err
	}
	return rd, in, nil
}

// get is k's facts for this read.
func (tf *textFacts) get(k posting.Key) (jobfacts.Facts, bool) {
	if tf == nil {
		return jobfacts.Facts{}, false
	}
	f, ok := tf.m[k]
	return f, ok
}

// noteMissing records a lean record a deriver was asked about: its text is
// neither loaded nor stored, so any answer would be one about an empty
// description. jobsListRead loads or files the text of every record in its
// scope, so this is a read that let one through; err reports it.
func (tf *textFacts) noteMissing(k posting.Key) {
	tf.mu.Lock()
	defer tf.mu.Unlock()
	tf.noted++
	if len(tf.missing) < 8 {
		tf.missing = append(tf.missing, k)
	}
}

// missingCount is how many times a record was noted missing so far (missing
// holds only the first few); 0 for no facts read.
func (tf *textFacts) missingCount() int {
	if tf == nil {
		return 0
	}
	tf.mu.Lock()
	defer tf.mu.Unlock()
	return tf.noted
}

// err is non-nil when a deriver was asked about a record with no text. A nil
// tf is a read without facts (a find run once reads every row whole), which
// has none to miss.
func (tf *textFacts) err() error {
	if tf == nil {
		return nil
	}
	tf.mu.Lock()
	defer tf.mu.Unlock()
	if len(tf.missing) == 0 {
		return nil
	}
	return fmt.Errorf("jobs: the text of %s was neither read nor stored (a read-model bug: run `vani jobs list` again, and report it if it repeats)", tf.missing[0])
}

// storedFacts is r's facts from this insight's read, which every deriver site
// (hitsOf, payOf, textHashOf, the manual-reading state) asks first. With a
// facts read (jobsListRead) a record in its scope always has them; a lean
// record without them is noted (textFacts.err, which fails the command) and
// answered from its empty text, as a read without facts answers it. Without a
// facts read every site derives from the record's text.
func (in *insight) storedFacts(r ledger.Record) (jobfacts.Facts, bool) {
	if in.facts == nil {
		return jobfacts.Facts{}, false
	}
	if f, ok := in.facts.get(r.Key); ok {
		return f, true
	}
	if r.BodyEvicted {
		in.facts.noteMissing(r.Key)
	}
	return jobfacts.Facts{}, false
}

// hitsOf is r's keyword hits over title and description.
func (in *insight) hitsOf(r ledger.Record) []jobinsight.Hit {
	if f, ok := in.storedFacts(r); ok {
		return f.Hits
	}
	return in.vocab.Extract(r.Posting.Title + "\n" + r.Posting.Description)
}

// belowStaffOf is the level r's stated years imply under a staff reading
// (jobinsight.RankContext.BelowStaff), from the stored fact when there is one,
// so a record read without its text ranks as the same record read whole.
// Without a fact it derives from the text the record carries, which is empty
// only for a lean record without facts, and that is noted as missing.
func (in *insight) belowStaffOf(r ledger.Record) (string, bool) {
	if f, ok := in.storedFacts(r); ok {
		return f.StaffLevel, f.StaffLevel != ""
	}
	if r.BodyEvicted {
		return "", false
	}
	return expyears.BelowStaff(r.Posting.Description)
}

// payOf is r's stated pay.
func (in *insight) payOf(r ledger.Record) []jobinsight.Pay {
	if f, ok := in.storedFacts(r); ok {
		return f.Pay
	}
	return jobinsight.PostingPay(r.Posting)
}

// kbHashOf is r's knowledge-base match identity (kbmatch.TextSHA256) under
// summary and d, finished from the stored posting half when there is one. A
// stored half that does not resume is a damaged fact: a lean record is then
// noted as missing, as one with no facts is.
func (in *insight) kbHashOf(r ledger.Record, summary string, d kbmatch.Digest) string {
	if f, ok := in.storedFacts(r); ok {
		if h, err := kbmatch.TextSHA256Of(f.KBText, summary, d); err == nil {
			return h
		}
		if r.BodyEvicted {
			in.facts.noteMissing(r.Key)
		}
	}
	return kbmatch.TextSHA256(r.Posting, summary, d)
}

// textHashOf is r's semantic text hash (semantic.TextHash).
func (in *insight) textHashOf(r ledger.Record) string {
	if f, ok := in.storedFacts(r); ok {
		return f.TextHash
	}
	return semantic.TextHash(r.Posting.Title, r.Posting.Description)
}
