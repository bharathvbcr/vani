package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/inbox"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/localserver"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
	"github.com/bharathvbcr/Vani/internal/sources/amazon"
	"github.com/bharathvbcr/Vani/internal/sources/apple"
	"github.com/bharathvbcr/Vani/internal/sources/ashby"
	"github.com/bharathvbcr/Vani/internal/sources/atlassian"
	"github.com/bharathvbcr/Vani/internal/sources/avature"
	"github.com/bharathvbcr/Vani/internal/sources/bamboohr"
	"github.com/bharathvbcr/Vani/internal/sources/breezy"
	"github.com/bharathvbcr/Vani/internal/sources/deshaw"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
	"github.com/bharathvbcr/Vani/internal/sources/eightfold"
	"github.com/bharathvbcr/Vani/internal/sources/feed"
	"github.com/bharathvbcr/Vani/internal/sources/gem"
	"github.com/bharathvbcr/Vani/internal/sources/google"
	"github.com/bharathvbcr/Vani/internal/sources/greenhouse"
	"github.com/bharathvbcr/Vani/internal/sources/hibob"
	"github.com/bharathvbcr/Vani/internal/sources/himalayas"
	"github.com/bharathvbcr/Vani/internal/sources/hirehive"
	"github.com/bharathvbcr/Vani/internal/sources/ibm"
	"github.com/bharathvbcr/Vani/internal/sources/icims"
	"github.com/bharathvbcr/Vani/internal/sources/jazzhr"
	"github.com/bharathvbcr/Vani/internal/sources/jibe"
	"github.com/bharathvbcr/Vani/internal/sources/jobvite"
	"github.com/bharathvbcr/Vani/internal/sources/lever"
	"github.com/bharathvbcr/Vani/internal/sources/manatal"
	"github.com/bharathvbcr/Vani/internal/sources/meta"
	"github.com/bharathvbcr/Vani/internal/sources/oraclehcm"
	"github.com/bharathvbcr/Vani/internal/sources/personio"
	"github.com/bharathvbcr/Vani/internal/sources/pinpoint"
	"github.com/bharathvbcr/Vani/internal/sources/recruitee"
	"github.com/bharathvbcr/Vani/internal/sources/remoteok"
	"github.com/bharathvbcr/Vani/internal/sources/rippling"
	"github.com/bharathvbcr/Vani/internal/sources/smartrecruiters"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
	"github.com/bharathvbcr/Vani/internal/sources/talentbrew"
	"github.com/bharathvbcr/Vani/internal/sources/teamtailor"
	"github.com/bharathvbcr/Vani/internal/sources/tiktok"
	"github.com/bharathvbcr/Vani/internal/sources/workable"
	"github.com/bharathvbcr/Vani/internal/sources/workday"
	"github.com/bharathvbcr/Vani/internal/sources/ziprecruiter"
	"github.com/bharathvbcr/decide"
)

// advanceKind names who asks for the advance phase. The callers share one
// engine (pipeline.Advance); what differs between them is the AdvancePlan
// advancePlan builds, so a difference is a named field set in one place.
type advanceKind int

const (
	kindRun             advanceKind = iota // the daily run (runOnce)
	kindInbox                              // the daemon's between-runs inbox poll (pollInbox)
	kindRescore                            // `vani rescore` (rescoreWith)
	kindRescoreCoverage                    // `vani rescore --coverage-unknown` (rescoreCoverageWith)
)

// baseAdvancePlan is the plan every caller starts from: the cap and
// concurrency it was given and the fixed differences of its kind.
//
//   - kindRun and kindInbox fill the funnel counts (fail-open and notes gate) and
//     warn when a check could not run; the run keeps them in its record.
//   - kindRescore advances exactly the rescorable records and never prints the
//     advance_per_run cap line (its cap is --limit).
//   - kindRescoreCoverage is kindRescore over the coverage-unknown records a
//     newer DevPrism may measure (pipeline.CoverageRescorable).
func baseAdvancePlan(kind advanceKind, limit, workers int, warn func(string, ...any)) pipeline.AdvancePlan {
	p := pipeline.AdvancePlan{
		Limit: limit, Workers: workers, Warn: warn,
		Order: func(todo, all []ledger.Record) { orderAdvance(todo, all, nil) },
	}
	switch kind {
	case kindRun, kindInbox:
		p.FillFunnel = true
	case kindRescore:
		p.Select, p.QuietCap = rescorable, true
	case kindRescoreCoverage:
		p.Select, p.QuietCap = pipeline.CoverageRescorable, true
	}
	return p
}

// advancePlan is the plan for a run or an inbox poll over what the wired app
// holds; policy is the runner's drop policy (its title rules). The differences
// between the two are all here:
//
//	field       kindRun                          kindInbox
//	Limit       the tuned cap, else advance_per_run   advance_per_run (a tune is not read)
//	Workers     the tuned --workers, else advance_concurrency   advance_concurrency
//	Skip        the tuned --list-only            never
//	Order       title rank, then the semantic    title rank only
//	            knowledge-base order when on
//	            US first: the tuned --us-first   US first: advance_us_first
//	            or advance_us_first
//	FillFunnel  yes (the run record + warnings)    yes (warnings; it keeps no record)
func (w *wired) advancePlan(kind advanceKind, policy pipeline.DropPolicy, protect func(posting.Key) bool) pipeline.AdvancePlan {
	w.mu.Lock()
	limit, workers := w.cfg.AdvanceLimit(), w.cfg.AdvanceWorkers()
	capOverride, workersOverride, listOnly := w.tuned.Advance, w.tuned.Workers, w.tuned.ListOnly
	usFirst := withUSFirst(w.tuned.USFirst || w.cfg.AdvanceUSFirst)
	inboxUSFirst := withUSFirst(w.cfg.AdvanceUSFirst)
	tuned := w.tuned
	w.mu.Unlock()
	rank := w.titleRank()
	p := baseAdvancePlan(kind, limit, workers, w.warnf)
	p.TitleDrop = policy.PrefilterDropperProtected(protect)
	switch kind {
	case kindRun:
		if capOverride > 0 {
			p.Limit = capOverride
		}
		if workersOverride > 0 {
			p.Workers = workersOverride
		}
		p.Skip = listOnly
		vis := w.visibilityOptions(now())
		p.Visibility = &vis
		// The semantic order reads the cache the warm before the advance phase
		// fills, so it is resolved when the phase orders, not when it is planned.
		slots := withSlots(p.Limit)
		p.Order = func(todo, all []ledger.Record) { orderAdvance(todo, all, rank, w.advanceOrder(), usFirst, slots) }
		scopeAdvance(&p, tuned, w.warnf)
	case kindInbox:
		// An inbox poll is not a run and takes no run options; the config's
		// advance_us_first orders it all the same.
		vis := w.visibilityOptions(now())
		p.Visibility = &vis
		slots := withSlots(p.Limit)
		p.Order = func(todo, all []ledger.Record) { orderAdvance(todo, all, rank, inboxUSFirst, slots) }
	}
	// Counts only. The callback has no posting key; an inbox or rescore with
	// no live run id is a no-op inside noteLive's writer.
	p.Progress = func(attempted, limit, eligible int) {
		var activeWorkers int
		if p.Workers > 1 {
			activeWorkers = p.Workers
		}
		w.noteLive(runProgress{Stage: progressAdvance, Attempted: attempted, Limit: limit, Eligible: eligible, Workers: activeWorkers})
	}
	return p
}

// notesDrainLimit explicitly bounds the pre-advance drain pass for
// budget-deferred notes per run so a misconfigured or nil Spend never runs
// unbounded.
const notesDrainLimit = 1000

// drainNotesPlan builds the AdvancePlan for the pre-advance notes drain pass:
// only scored postings deferred by an earlier day's notes budget, ordered by
// relevance and Score descending, stopping as soon as the notes gate sees
// decide.ErrBudget.
func (w *wired) drainNotesPlan(runner *pipeline.Runner) pipeline.AdvancePlan {
	w.mu.Lock()
	workers := w.cfg.AdvanceWorkers()
	workersOverride := w.tuned.Workers
	tuned := w.tuned
	w.mu.Unlock()
	if workersOverride > 0 {
		workers = workersOverride
	}
	sel := pipeline.NotesDeferredByBudget
	if tuned.scoped() {
		sc := tuned.scope()
		sel = func(r ledger.Record) bool {
			return pipeline.NotesDeferredByBudget(r) && sc.Keep(r.Posting)
		}
	}
	var stopEarly func() bool
	if runner != nil && runner.Notes != nil {
		stopEarly = runner.Notes.Exhausted
	}
	p := pipeline.AdvancePlan{
		Limit:     notesDrainLimit,
		Workers:   workers,
		Select:    sel,
		Order:     w.orderNotesDrain,
		QuietCap:  true,
		Warn:      w.warnf,
		StopEarly: stopEarly,
	}
	p.Progress = func(attempted, limit, eligible int) {
		var activeWorkers int
		if p.Workers > 1 {
			activeWorkers = p.Workers
		}
		w.noteLive(runProgress{Stage: progressAdvance, Attempted: attempted, Limit: limit, Eligible: eligible, Workers: activeWorkers})
	}
	return p
}

// orderNotesDrain sorts budget-deferred scored postings by relevance
// descending, then priority score descending, preserving ledger order on ties.
func (w *wired) orderNotesDrain(todo, all []ledger.Record) {
	if len(todo) <= 1 {
		return
	}
	mk, merr := marks.Read(marks.Dir(w.stateDir))
	if merr != nil {
		if w.warn != nil {
			w.warnf("notes drain: marks unreadable, continuing without marks: %v", merr)
		}
		mk = nil
	}
	var rc jobinsight.RankContext
	if in, err := newInsightFor(w.cfg, nil, w.stateDir, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: all}, mk); err == nil && in != nil {
		rc = in.rc
	} else {
		var marked map[posting.Key]marks.Mark
		if len(mk) > 0 {
			marked = make(map[posting.Key]marks.Mark, len(mk))
			for k, e := range mk {
				marked[k] = e.Mark
			}
		}
		rc = jobinsight.NewRankContext(all, marked, now())
		rc.AgeNeutral = jobinsight.AgeNeutralSet(w.cfg.AgeNeutralCompanies)
		rc.DropRules, rc.TitleRank = rankRules(w.cfg)
		rc.EscalateBelowP = rankEscalateBelowP(w.cfg)
		weights, _, warn := rankWeights(w.cfg)
		rc.Weights = weights
		if warn != "" && w.warn != nil {
			w.warnf("notes drain: %s", warn)
		}
	}
	type rankKey struct {
		known bool
		rel   float64
		score float64
	}
	keys := make(map[posting.Key]rankKey, len(todo))
	for _, r := range todo {
		res := rc.OrderOf(r)
		keys[r.Key] = rankKey{
			known: res.RelevanceKnown > 0,
			rel:   res.Relevance,
			score: res.Score,
		}
	}
	slices.SortStableFunc(todo, func(a, b ledger.Record) int {
		x, y := keys[a.Key], keys[b.Key]
		if c := cmp.Compare(boolInt(!x.known), boolInt(!y.known)); c != 0 {
			return c
		}
		if c := cmp.Compare(y.rel, x.rel); c != 0 {
			return c
		}
		return cmp.Compare(y.score, x.score)
	})
}

// drainDeferredNotes runs the bounded pre-advance drain pass over scored
// postings deferred by an earlier day's notes budget. When the notes budget is
// already exhausted or cannot be read, it fails closed and skips the pass with
// zero postings attempted.
func (w *wired) drainDeferredNotes(ctx context.Context, runner *pipeline.Runner) (pipeline.AdvanceReport, error) {
	if err := ctx.Err(); err != nil {
		return pipeline.AdvanceReport{}, err
	}
	if runner == nil || runner.SkipExplain || runner.Notes == nil || runner.Notes.Spend == nil {
		return pipeline.AdvanceReport{}, nil
	}
	if err := runner.Notes.Spend.Allow(ctx, runner.Notes.SpendKey); err != nil {
		if !errors.Is(err, decide.ErrBudget) {
			w.warnf("notes drain skipped: budget unreadable: %v", err)
		}
		return pipeline.AdvanceReport{}, nil
	}
	plan := w.drainNotesPlan(runner)
	recs := w.led.All()
	hasDeferred := false
	for _, r := range recs {
		if plan.Select(r) {
			hasDeferred = true
			break
		}
	}
	if !hasDeferred {
		return pipeline.AdvanceReport{}, nil
	}
	rep, err := pipeline.Advance(ctx, plan, pipeline.AdvanceDeps{Records: recs, Advance: runner.Advance, Runner: runner})
	if err != nil {
		if plan.Workers > 1 {
			rep.Workers = plan.Workers
		}
		pipeline.FillFunnelReport(&rep, runner, w.warnf)
	}
	return rep, err
}

// visibilityOptions builds the pipeline visibility options for this wired app
// at at, using the run's complete (untruncated) stale-board prefix set when
// available and falling back to <state>/boards/health.json on disk.
func (w *wired) visibilityOptions(at time.Time) pipeline.VisibilityOptions {
	w.mu.Lock()
	ttl := w.cfg.PartialFreshnessTTL()
	var stale map[string]bool
	if w.boards != nil && w.boards.stalePrefixes != nil {
		stale = w.boards.stalePrefixes
	}
	stateDir := w.stateDir
	w.mu.Unlock()
	watched := w.wholeWatchlist()
	if stale == nil {
		stale = readStaleBoardPrefixes(stateDir, watched, at)
	}
	return pipeline.VisibilityOptions{
		Now:                 at,
		StaleBoards:         stale,
		WatchedBoards:       pipeline.WatchedPrefixSet(watched),
		PartialFreshnessTTL: ttl,
	}
}

// skipsAdvance reports whether the run being started is a --list-only one (the
// tuned override), which never asks a decision backend anything.
func (w *wired) skipsAdvance() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.tuned.ListOnly
}

// runOnce lists every board, reconciles it, then advances postings. It fails
// as a whole only when no board could be read or the ledger fails; a single
// bad board is a warning, and its postings are left untouched (an unread
// board must never count as "every posting disappeared"). What happened to
// each board reaches the run record (listBoards). The order of the stages is
// pipeline.Run's; this assembles what each stage does.
func (w *wired) runOnce(ctx context.Context) error {
	var (
		d       *egress.Client
		runner  *pipeline.Runner
		protect func(posting.Key) bool
	)
	return pipeline.Run(ctx, pipeline.RunStages{
		Start: func(ctx context.Context) (func(), error) {
			w.noteLive(runProgress{Stage: progressPreparing})
			var stop func()
			var err error
			d, runner, stop, err = w.startRun(ctx, !w.skipsAdvance())
			return stop, err
		},
		Drain: func(ctx context.Context) {
			w.noteLive(runProgress{Stage: progressInbox})
			_, _ = w.drainSpool(ctx)
		},
		Boards: func(ctx context.Context) (pipeline.BoardCounts, error) {
			protect = w.markProtector()
			runner.Protect = protect
			return w.readBoards(ctx, d, runner.Policy, protect)
		},
		NearDups: func(ctx context.Context) error {
			w.noteLive(runProgress{Stage: progressNearDup})
			_, err := w.annotateNearDups(ctx, protect, time.Now())
			return err
		},
		Exclusions: func(ctx context.Context) error {
			w.noteLive(runProgress{Stage: progressExclusions})
			return w.applyExclusions(ctx, runner.Policy, protect, time.Now(), runner.FailOpen)
		},
		Logos: func(ctx context.Context) {
			w.noteLive(runProgress{Stage: progressLogos})
			w.refreshLogos(ctx)
		},
		Plan: func() pipeline.AdvancePlan { return w.advancePlan(kindRun, runner.Policy, protect) },
		Warm: func(ctx context.Context) {
			w.noteLive(runProgress{Stage: progressWarm})
			w.warmBeforeAdvance(ctx, w.led.All(), runner.Policy.PrefilterDropperProtected(protect))
		},
		DrainNotes: func(ctx context.Context) (pipeline.AdvanceReport, error) {
			return w.drainDeferredNotes(ctx, runner)
		},
		Deps: func() pipeline.AdvanceDeps {
			return pipeline.AdvanceDeps{Records: w.led.All(), Advance: runner.Advance, Runner: runner}
		},
		Advanced: func(rep pipeline.AdvanceReport) {
			w.mu.Lock()
			w.advance = &rep
			w.mu.Unlock()
			w.warnShadowNotes(runner)
		},
		Backfill: func(ctx context.Context) {
			w.noteLive(runProgress{Stage: progressBackfill})
			w.escalateBackfill(ctx, runner)
		},
	})
}

// readBoards assembles the board sources of a run and lists and reconciles every
// configured board through them. The careers-page browser and its proxy live
// for this listing only. The board report is kept for the run record.
func (w *wired) readBoards(ctx context.Context, d egress.Doer, policy pipeline.DropPolicy, protect func(posting.Key) bool) (pipeline.BoardCounts, error) {
	// A board taken off the watchlist is never listed again, so its open
	// postings close here, before the ledger is snapshotted for the listing.
	removed, err := w.closeRemovedBoards(ctx, now())
	if err != nil {
		return pipeline.BoardCounts{}, err // the warn lines name what closed
	}
	// Browser-scraped postings (pg:*-scrape:*) are folded through
	// ReconcilePartial with no absence pass, so unrefreshed, unmarked scrapes
	// expire here before boards and near-duplicates run.
	if err := w.expireScrapes(ctx, protect, now()); err != nil {
		return pipeline.BoardCounts{}, err
	}
	// Snapshot the sorted ledger once so concurrent detail-fetching boards
	// (Workday, SmartRecruiters, Oracle HCM, Rippling, TalentBrew, Avature)
	// binary-search their prefix in O(log N) instead of cloning and sorting
	// the entire ledger on every board. If a prefix is ever reconciled before
	// another board with the same prefix lists, storedFor falls back to w.storedFor.
	initialRecs := w.led.All()
	// The listing-time drops of this read feed the audit's prefilter sample,
	// saved once the boards are done, however the read ended.
	w.openPrefilterSample()
	defer w.savePrefilterSample()
	var prefixMu sync.Mutex
	dirtyPrefix := map[string]bool{}
	var unusable unusableKeys
	storedFor := func(b sources.Board) []posting.Posting {
		prefix := b.KeyPrefix()
		prefixMu.Lock()
		dirty := dirtyPrefix[prefix]
		prefixMu.Unlock()
		recs := initialRecs
		if dirty {
			recs = w.led.All()
		}
		out, unreadable := storedByPrefix(w.led, recs, b)
		unusable.add(unreadable)
		return out
	}

	srcs := apiSources(d)
	gh, err := w.greenhouseSource(d)
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.Greenhouse] = gh
	ab, err := w.ashbySourceWith(d, policy, storedFor, unusable.has)
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.Ashby] = ab
	// Workday costs a detail request per posting: stored postings are reused
	// and new ones the title rule drops are never fetched, so a large board
	// spends at most workday.MaxDetails requests a run.
	wd, err := workday.NewWith(d, workday.Options{
		Stored:     storedFor,
		Unusable:   unusable.has,
		DropListed: w.listedDrops(policy),
		Report: func(b sources.Board, st workday.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, workdayFetch(st))
		},
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.Workday] = wd
	// SmartRecruiters is the same shape: a detail request per posting, so the
	// same bounds (stored postings reused, listed rows prefiltered, at most
	// smartrecruiters.MaxDetails requests a board a run).
	sr, err := smartrecruiters.NewWith(d, smartrecruiters.Options{
		Stored:     storedFor,
		Unusable:   unusable.has,
		DropListed: w.listedDrops(policy),
		Report: func(b sources.Board, st smartrecruiters.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, smartRecruitersFetch(st))
		},
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.SmartRecruiters] = sr
	// ZipRecruiter's search serves at most 30 rows, so its listing is a window
	// (ziprecruiter.Stats.Windowed): the report carries that to reconcileBoard.
	zr, err := ziprecruiter.NewWith(d, ziprecruiter.Options{
		Report: func(b sources.Board, st ziprecruiter.Stats) { w.noteBoardFetch(b, zipRecruiterFetch(st)) },
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.ZipRecruiter] = zr
	// Remote OK's one page of recent jobs is a window (remoteok.Stats.Windowed),
	// carried to reconcileBoard the same way.
	ro, err := remoteok.NewWith(d, remoteok.Options{
		Report: func(b sources.Board, st remoteok.Stats) { w.noteBoardFetch(b, remoteOKFetch(st)) },
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.RemoteOK] = ro
	// Himalayas uses an optional Bearer API key (environment, else login
	// Keychain) and reports tolerated shortfall rows so reconcileBoard can
	// apply ReconcileShort when pages drift past the listed count.
	srcs[posting.Himalayas] = himalayas.NewWith(d, himalayas.Options{
		Credentials: w.himalayasCredentials,
		Report:      func(b sources.Board, st himalayas.Stats) { w.noteBoardFetch(b, himalayasFetch(st)) },
	})
	// Dice is SmartRecruiters' shape over MCP: a get_job_details call per new
	// posting, bounded the same way (stored postings reused, listed rows
	// prefiltered, at most dice.MaxDetails calls a board a run), and a window
	// when the board limits it by age (dice.Stats.Windowed).
	dc, err := dice.NewWith(d, dice.Options{
		Stored:     storedFor,
		Unusable:   unusable.has,
		DropListed: w.listedDrops(policy),
		Report: func(b sources.Board, st dice.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			if line := diceShortLine(b, st); line != "" {
				w.warnf("%s", line)
			}
			w.noteBoardFetch(b, diceFetch(st))
		},
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.Dice] = dc
	// Adzuna is read with the owner's own app id and key (adzunaCredentials:
	// environment, else the login Keychain), and its listing is a window when
	// the board limits it by age (adzuna.Stats.Windowed).
	adz, err := adzuna.NewWith(d, adzuna.Options{
		Credentials: w.adzunaCredentials,
		Stored:      storedFor,
		Report:      func(b sources.Board, st adzuna.Stats) { w.noteBoardFetch(b, adzunaFetch(st)) },
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.Adzuna] = adz
	// Oracle HCM costs a detail request per posting too, bounded the same way.
	oc, err := oraclehcm.NewWith(d, oraclehcm.Options{
		Stored:   storedFor,
		Unusable: unusable.has,
		Report: func(b sources.Board, st oraclehcm.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, oracleFetch(st))
		},
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.OracleHCM] = oc
	// IBM lists in one step; its report carries only the rows its searches
	// counted and did not list.
	srcs[posting.IBM] = ibm.NewWith(d, ibm.Options{
		Report: func(b sources.Board, st ibm.Stats) { w.noteBoardFetch(b, ibmFetch(st)) },
	})
	// Rippling's list has no description either: the same bounds as
	// SmartRecruiters (stored postings reused, listed rows prefiltered, at most
	// rippling.MaxDetails requests a board a run).
	rp, err := rippling.NewWith(d, rippling.Options{
		Stored:     storedFor,
		Unusable:   unusable.has,
		DropListed: w.listedDrops(policy),
		Report: func(b sources.Board, st rippling.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, ripplingFetch(st))
		},
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.Rippling] = rp
	// Workable's widget has no description either: the same bounds again (stored
	// postings reused, listed rows prefiltered, at most workable.MaxDetails
	// requests a board a run).
	wk, err := workable.NewWith(d, workable.Options{
		Stored:     storedFor,
		Unusable:   unusable.has,
		DropListed: w.listedDrops(policy),
		Report: func(b sources.Board, st workable.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, workableFetch(st))
		},
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.Workable] = wk
	// A TalentBrew job page is up to 700 KB and the sitemap names nothing else,
	// so every posting costs one: bounded as Rippling's is, at
	// talentbrew.MaxDetails pages a board a run.
	tb, err := talentbrew.NewWith(d, talentbrew.Options{
		Stored:     storedFor,
		Unusable:   unusable.has,
		DropListed: w.listedDrops(policy),
		Report: func(b sources.Board, st talentbrew.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, talentBrewFetch(st))
		},
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.TalentBrew] = tb
	// Meta's sitemap names only job pages of about 560 KB each: bounded the
	// same way, at meta.MaxDetails pages a run. A listed row has no title, so
	// there is no DropListed.
	mt, err := meta.NewWith(d, meta.Options{
		Stored:   storedFor,
		Unusable: unusable.has,
		Report: func(b sources.Board, st meta.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, metaFetch(st))
		},
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.Meta] = mt
	// A Jobvite list names title and place but no text: a page per new job,
	// the title rule first, at most jobvite.MaxDetails a run.
	jv, err := jobvite.NewWith(d, jobvite.Options{
		Stored:     storedFor,
		Unusable:   unusable.has,
		DropListed: w.listedDrops(policy),
		Report: func(b sources.Board, st jobvite.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, jobviteFetch(st))
		},
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.Jobvite] = jv
	// Classic iCIMS sitemaps name job pages only: bounded as TalentBrew and
	// Jobvite are, at icims.MaxDetails pages a board a run.
	ic, err := icims.NewWith(d, icims.Options{
		Stored:     storedFor,
		Unusable:   unusable.has,
		DropListed: w.listedDrops(policy),
		Report: func(b sources.Board, st icims.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, icimsFetch(st))
		},
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.ICIMS] = ic
	// JazzHR /apply lists titles and links without descriptions: bounded at
	// jazzhr.MaxDetails detail pages a board a run.
	jz, err := jazzhr.NewWith(d, jazzhr.Options{
		Stored:     storedFor,
		Unusable:   unusable.has,
		DropListed: w.listedDrops(policy),
		Report: func(b sources.Board, st jazzhr.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, jazzhrFetch(st))
		},
	})
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	srcs[posting.JazzHR] = jz
	// Eightfold costs a detail request per position too: stored postings are
	// reused (re-read on their turn) and new ones the title rule drops are
	// never fetched, so a run asks for its search pages and the new details.
	srcs[posting.Eightfold] = eightfold.NewWith(d, eightfold.Options{
		Stored:     storedFor,
		Unusable:   unusable.has,
		DropListed: w.listedDrops(policy),
		Report: func(b sources.Board, st eightfold.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, eightfoldFetch(st))
		},
	})
	// Avature: a detail page per posting, bounded like Workday's (stored
	// postings reused, listed rows prefiltered, at most avature.MaxDetails
	// requests a board a run).
	srcs[posting.Avature] = avature.NewWith(d, avature.Options{
		Stored:     storedFor,
		Unusable:   unusable.has,
		DropListed: w.listedDrops(policy),
		Report: func(b sources.Board, st avature.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, avatureFetch(st))
		},
	})
	// BambooHR's careers list has no description: stored postings are reused
	// (re-read on their turn), new ones DropListed drops are never fetched, and
	// at most bamboohr.MaxDetails detail requests go out per board per run.
	srcs[posting.BambooHR] = bamboohr.NewWith(d, bamboohr.Options{
		Stored:     storedFor,
		Unusable:   unusable.has,
		DropListed: w.listedDrops(policy),
		Report: func(b sources.Board, st srcutil.DetailStats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, detailFetch(st))
		},
	})
	// Apple renders its details pages slowly (appleTimeout): when d is a real
	// egress.Client, Apple gets a client of its own with a longer timeout under
	// the same allowlist; in tests injecting a fake egress.Doer, reuse d.
	var appleDoer egress.Doer = d
	if _, isClient := d.(*egress.Client); isClient {
		ad, err := egress.New(appleEgressConfig(w.cfg.AllowedHosts))
		if err != nil {
			return pipeline.BoardCounts{}, fmt.Errorf("egress for apple: %w", err)
		}
		appleDoer = ad
	}
	srcs[posting.Apple] = apple.NewWith(appleDoer, apple.Options{
		Stored:   storedFor,
		Unusable: unusable.has,
		Report: func(b sources.Board, st apple.Stats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, appleFetch(st))
		},
	})
	// Quarantined multi-employer boards (such as ZipRecruiter until verified
	// via `vani source verify`) are skipped cleanly so they do not fail a
	// healthy run.
	for _, r := range loadBoardReadiness(w.stateDir) {
		if r.Tier == sources.ReadinessQuarantined {
			srcs[r.ATS] = skippedSource{
				ats: r.ATS,
				why: fmt.Sprintf("%s adapter is quarantined; run 'vani source verify %s' to verify and enable it", r.ATS, r.ATS),
			}
		}
	}
	var pageErr error
	if w.hasPageBoard() {
		client, ok := d.(*egress.Client)
		if !ok {
			pageErr = errors.New("careers-page boards require an egress.Client")
			w.warnf("careers-page boards disabled: %v", pageErr)
		} else if src, stop, err := w.pageSource(ctx, client); err != nil {
			// Page boards are skipped with a warning below; API boards still run.
			w.warnf("careers-page boards disabled: %v", err)
			pageErr = err
		} else {
			defer stop()
			srcs[posting.Page] = src
		}
	}

	// One index of the ledger for the whole loop: only Reconcile writes to the
	// ledger here (the adapters read it), as Reconciler requires.
	rec, finish, err := w.runReconciler(protect, now())
	if err != nil {
		return pipeline.BoardCounts{}, err
	}
	defer finish()
	reconcile := func(ctx context.Context, b sources.Board, listed []posting.Posting, now time.Time) (pipeline.Summary, error) {
		prefixMu.Lock()
		dirtyPrefix[b.KeyPrefix()] = true
		prefixMu.Unlock()
		return w.reconcileBoard(ctx, rec, b, listed, now)
	}
	// Before the first board: added is 0, not an unreported count.
	w.noteLive(runProgress{Stage: progressListing, Total: len(w.cfg.Watchlist), Added: progressCount(0)})
	ctx = withListingTick(ctx, func(tk listingTick) {
		w.noteLive(runProgress{
			Stage: progressListing, Phase: tk.Phase, Index: tk.Index, Total: tk.Total,
			Done: tk.Done, Read: tk.Read, Failed: tk.Failed, RateLimited: tk.RateLimited,
			Skipped: tk.Skipped, Listed: tk.Listed, Added: progressCount(tk.Added),
			ATS: string(tk.Board.ATS), Token: tk.Board.Token, Company: tk.Board.Company,
			Outcome: tk.Outcome, InFlight: tk.InFlight,
		})
	})
	// A row an adapter cannot read is skipped and counted as a shortfall,
	// which reconcileBoard folds as a short listing (badrows.go).
	ctx = srcutil.WithBadRowSink(ctx, w.badRowSink)
	health := openBoardHealth(w.stateDir, w.warnf) // reporting only: nothing below reads it back into reconcile
	boards, err := listBoards(ctx, w.cfg.Watchlist, srcs, pageErr, reconcile, w.warnf, filepath.Join(w.stateDir, "hosts", "cooldown.json"))
	// Every board the listing finished feeds health, whether or not the run
	// then ended on a cancel or a ledger error (those leave out only the board
	// they ended on): a run that keeps ending early must not freeze health and
	// read as "no stale board". Only a listing that reached every board prunes,
	// and only against the config's whole watchlist, never this run's cut.
	at := now()
	if health != nil {
		health.fetches = w.fetchSnapshot()
	}
	boards.Stale, boards.StaleCount, boards.HealthError = health.record(w.watchedBoards(), boards.all, err == nil, at, w.warnf)
	if health != nil {
		boards.stalePrefixes = stalePrefixesOf(health.doc, w.watchedBoards(), at)
	}
	for _, s := range boards.Stale {
		w.warnf("stale board: %s", staleBoardLine(s, at))
	}
	// A board that listed nothing though the ledger holds postings of its that
	// died or wait out a mass hold: named from the ledger, not from health.
	recs := w.led.All()
	boards.Empty, boards.EmptyCount = emptyBoardsOf(recs, boards.all)
	for _, b := range boards.Empty {
		w.warnf("empty board: %s", emptyBoardLine(b))
	}
	// Postings waiting out a mass hold, on any board, named every run while any
	// is held (an attention line, not a failure).
	boards.MassHeld, boards.MassHeldCount, boards.MassHeldPostings = massHeldOf(recs, w.watchedBoards(), rec.Liveness(), at)
	boards.MassHoldHours = int(rec.Liveness().MassHold / time.Hour)
	if l := massHeldLine(boards.MassHeld, boards.MassHeldCount, boards.MassHeldPostings); l != "" {
		w.warnf("%s", l)
	}
	boards.Removed = removed
	w.mu.Lock()
	w.applyFetchesLocked(&boards)
	applyBacklogLocked(&boards, health)
	boards.PrefilteredByRule = w.prefilterRulesLocked()
	w.boards = &boards
	w.mu.Unlock()
	return pipeline.BoardCounts{Configured: boards.Configured, Read: boards.Read}, err
}

// expireScrapes closes open, unmarked, unworked-on browser-scraped postings
// (pg:*-scrape:*) whose latest sighting exceeds the configured staleness
// window. It logs aggregate counts and clock/store warnings only, never
// posting titles, URLs, or personal data.
func (w *wired) expireScrapes(ctx context.Context, protect func(posting.Key) bool, at time.Time) error {
	w.mu.Lock()
	maxAge := w.cfg.Liveness.ScrapeExpiry()
	labelDirs := w.cfg.EvalLabelsDirs
	w.mu.Unlock()
	worked := readWorkedOn(w.stateDir, w.led.All(), labelDirs)
	rep, err := pipeline.ExpireScrapes(ctx, w.led, at, pipeline.ScrapeExpiryOptions{
		MaxAge:    maxAge,
		Protected: protect,
		WorkedOn:  func(k posting.Key) bool { return worked.protects(k, "") },
	})
	if note := worked.note(); note != "" {
		w.warnf("scrape expiry: %s", note)
	}
	if err != nil {
		return fmt.Errorf("scrape expiry: %w", err)
	}
	if rep.ClockBehind {
		w.warnf("scrape expiry: skipped (clock behind newest ledger event %s)", rep.ClockAhead.UTC().Format(time.RFC3339))
		return nil
	}
	if rep.Expired > 0 || rep.Deferred > 0 {
		w.warnf("scrape expiry: %d expired, %d deferred, %d protected (%d open)", rep.Expired, rep.Deferred, rep.Protected, rep.Open)
	}
	return nil
}

// annotateNearDups runs the near-duplicate stage over the ledger, with the
// embedding cosine as its optional second opinion (nearDupSimilarity). The
// shingle rules decide every status; the cosine is only an annotation, and
// without it the stage is the shingle stage alone. protect (the marks) guards
// every posting; what the owner worked on (readWorkedOn) also guards a
// digested job-board posting, and a store it could not read guards them all
// and is named on the summary (WorkedOnUnread).
func (w *wired) annotateNearDups(ctx context.Context, protect func(posting.Key) bool, now time.Time) (pipeline.NearDupReport, error) {
	sim, cachedVec, finish := w.nearDupSemantic(ctx)
	repairedN, err := pipeline.RepairWrongWayFolds(ctx, w.led, now, protect)
	var nd pipeline.NearDupReport
	var worked *workedOn
	if err == nil {
		worked = readWorkedOn(w.stateDir, w.led.All(), w.cfg.EvalLabelsDirs)
		nd, err = pipeline.AnnotateNearDuplicates(ctx, w.led, now, pipeline.NearDupOptions{
			Protected:    protect,
			WorkedOn:     worked.protects,
			CarryOver:    worked.carryOver,
			Similarity:   sim,
			CachedVector: cachedVec,
			SkipRepair:   true,
		})
	} else {
		nd.SimilarityConfigured = sim != nil || cachedVec != nil
	}
	nd.WrongWayRepaired += repairedN
	nd.Written += repairedN
	finish() // saves the vector cache once, whatever the stage returned
	if err != nil {
		err = fmt.Errorf("near-duplicates: %w", err)
	}
	s := summarizeNearDup(nd, err)
	if worked != nil {
		if s.WorkedOnUnread = worked.note(); s.WorkedOnUnread != "" {
			w.warnf("near-duplicates: %s", s.WorkedOnUnread)
		}
		s.WorkedOnTolerated = worked.tolerated()
	}
	w.finishSimilarity(s)
	w.mu.Lock()
	w.nearDup = s
	w.mu.Unlock()
	if err != nil {
		return nd, err
	}
	w.warnf("near-duplicates: %+v", nd)
	return nd, nil
}

// applyExclusions drops the kept postings the configured exclusions now match
// and reopens the excluded ones they no longer match, before anything is
// advanced, so editing exclude takes effect on the whole ledger at the next
// run. Marked postings are never dropped. A Live posting a location rule could
// not read is kept and counted on fo (pipeline.CauseLocationUnreadable).
func (w *wired) applyExclusions(ctx context.Context, p pipeline.DropPolicy, protect func(posting.Key) bool, now time.Time, fo *pipeline.FailOpen) error {
	// An excluded posting the exclusions no longer match waits, still dropped,
	// for its board's next full listing (the pending reopens `vani retriage`
	// keeps, applied by reopenOnSighting). The run holds the ledger lock, which
	// serialises the set's writers. A set that cannot be read is never taken for
	// an empty one nor overwritten: this run marks into a throwaway set, so a
	// watched posting still lets nothing back at once.
	path := filepath.Join(w.stateDir, pipeline.PendingReopenFile)
	pending, perr := pipeline.LoadPendingReopens(path, now)
	if perr != nil {
		w.warnf("exclusions: pending reopens not kept this run: %v", perr)
		pending = pipeline.NewPendingReopens()
	}
	whole := w.wholeWatchlist() // a run limited to some boards still watches the rest
	if perr == nil && len(whole) > 0 {
		pending.ClearUnwatched(pipeline.WatchedBy(whole))
	}
	sc := reopenScope(w.cfg)
	sc.Watched = pipeline.WatchedBy(whole)
	sc.Defer, sc.Pending = sc.Watched, pending
	goneBefore := pending.GoneLen()
	ch, err := pipeline.ApplyExclusions(ctx, w.led, now, p, protect, fo, &sc)
	if perr == nil && (ch.Deferred > 0 || ch.Unqueued > 0 || pending.Expired > 0 || pending.GoneLen() != goneBefore) {
		if serr := pending.Save(path, time.Now()); serr != nil {
			err = errors.Join(err, fmt.Errorf("pending reopens: %w", serr))
		}
	}
	w.mu.Lock()
	w.exclusions = summarizeExclusions(ch)
	w.mu.Unlock()
	if err != nil {
		return fmt.Errorf("exclusions: %w", err)
	}
	if ch.BodyUnavailable > 0 {
		w.warnf("exclusions: %d posting(s) left as they are because their stored description could not be read back", ch.BodyUnavailable)
	}
	if len(ch.Drop) > 0 || ch.Reopened > 0 || ch.Deferred > 0 || ch.OverCap > 0 || ch.Gone > 0 {
		w.warnf("exclusions: dropped %d posting(s), returned %d to live; %d waiting for their board to list them again (%d already), %d on a board no longer watched left dropped, %d not listed for %s and left dropped until their board lists them, %d left out over the bound of %d (%d for exclusions)",
			len(ch.Drop), ch.Reopened, ch.Deferred, ch.AlreadyPending, ch.Stale, ch.Gone, pipeline.PendingReopenExpiry, ch.OverCap, pipeline.MaxPendingReopens, pipeline.MaxPendingExclusions)
	}
	return nil
}

// startRun readies what one pass over the ledger needs to triage: the egress
// client, the decision stages and, when configured, the local decision model's
// server. stop ends the server; call it when the pass is done. advance says
// whether the pass will ask a decision backend anything: one that will fails
// here, before any board is read, when none can be built (runnerFor); a
// --list-only run does not need one.
func (w *wired) startRun(ctx context.Context, advance bool) (*egress.Client, *pipeline.Runner, func(), error) {
	// The run's report is cleared before anything here can refuse the run, so
	// a run that fails to start reports nothing rather than the last run's.
	// A local decision model configured with a server is started for this run
	// only, and only when the run will ask a backend something: a list-only
	// run (advance false) never does, and loading a model for it costs seconds
	// and gigabytes for nothing. If it does not come up, the run goes on without
	// the shadow. The endpoint lives exactly as long as its server: a daemon
	// reuses w, and a failed start must never inherit the last run's stopped
	// address.
	w.localEndpoint = ""
	w.mu.Lock()
	w.setReportLocked(reportState{BackendErrs: newBackendErrors()})
	// Written here, before any board is read and before runnerFor asks a
	// backend. noteExplain and noteShadow read it from that goroutine.
	w.recordGaps = advance
	// A new run retries a Keychain read that failed in the last one (keychain.go).
	w.keychainRun++
	// This run's llm budget file is today's UTC day. The daemon keeps one
	// wired across days; leaving the day where the first run pinned it bills
	// every later run against that file. budgetLedgerPath will not move it
	// again until the next run, so a pass that crosses UTC midnight stays on
	// one ledger.
	w.day = budgetClock().UTC().Format("2006-01-02")
	w.mu.Unlock()
	d, err := egress.New(runEgressConfig(w.cfg.AllowedHosts))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("egress: %w", err)
	}
	stop := func() {}
	if l := w.cfg.Decide.Local; advance && l != nil && l.Server != nil {
		srv, err := localserver.Start(ctx, localserver.Config{
			Binary: l.Server.Binary, Model: l.Server.ModelPath, ContextSize: l.Server.ContextSize,
			StartTimeout: time.Duration(l.Server.StartTimeoutMS) * time.Millisecond,
			BatchSize:    l.Server.BatchSize, Parallel: l.Server.Parallel,
		})
		if err != nil {
			w.warnf("local decision model not started; running without the shadow: %v", err)
			w.mu.Lock()
			w.shadow = &shadowNote{Local: oneLine(err.Error(), maxStageNote)}
			w.mu.Unlock()
		} else {
			stop = func() { w.localEndpoint = ""; srv.Stop() }
			w.localEndpoint = srv.Endpoint
		}
	}
	runner, err := w.runnerFor(ctx, d, advance)
	if err != nil {
		stop()
		return nil, nil, nil, err
	}
	return d, runner, stop, nil
}

// drainSpool folds the spooled extension batches into the ledger and reports
// what it did. A failure is a warning: the batch stays spooled and is folded
// next time, and the run's boards do not depend on it. It returns what the
// drain left Live, for a caller that advances them itself.
func (w *wired) drainSpool(ctx context.Context) (drainResult, error) {
	res, err := drainInbox(ctx, w.led, w.stateDir, w.markProtector())
	if res.Report.Folded > 0 {
		w.warnf("%s", inboxFoldLine(res))
	}
	if n := len(res.Report.Bad); n > 0 {
		w.warnf("inbox: %d unreadable file(s) moved to %s; they are not retried", n, filepath.Join(w.stateDir, inbox.Dir, inbox.BadDir))
	}
	if res.Report.Unreadable > 0 {
		w.warnf("inbox: %d file(s) could not be read; they stay for the next drain", res.Report.Unreadable)
	}
	if res.Report.Remaining > 0 {
		w.warnf("inbox: %d more file(s) wait for the next drain", res.Report.Remaining)
	}
	if err != nil && ctx.Err() == nil {
		w.warnf("inbox: drain stopped, the rest waits: %v", err)
	}
	return res, err
}

// pollInbox is the daemon's between-runs pass: fold what the extension
// spooled and advance the postings that landed Live, bounded by
// advance_per_run, through the same pipeline.Advance the daily run uses. The caller
// serialises it with the daily run (one ledger writer at a time).
func (w *wired) pollInbox(ctx context.Context) (err error) {
	st := inboxStatus{At: now().UTC()}
	defer func() {
		if werr := writeInboxStatus(w.stateDir, st); werr != nil {
			w.warnf("inbox: could not record the poll: %s", oneLine(werr.Error(), maxStageNote))
		}
	}()
	n, err := inbox.Pending(filepath.Join(w.stateDir, inbox.Dir))
	if err != nil {
		st.Error = err.Error()
		return err
	}
	if n == 0 {
		return nil
	}
	res, derr := w.drainSpool(ctx)
	st.Folded, st.Bad, st.Unreadable = res.Report.Folded, len(res.Report.Bad), res.Report.Unreadable
	st.Remaining, st.New, st.Duplicate, st.Live = res.Report.Remaining, res.New, res.Duplicate, len(res.Live)
	st.Jobs, st.ListedDuplicate, st.Known = res.Report.Jobs, res.ListedDuplicate, res.Known
	st.Invalid, st.Repeated, st.Unaccounted = res.Invalid, res.Repeated, res.unaccounted()
	if derr != nil && ctx.Err() == nil {
		st.Error = derr.Error()
	}
	if len(res.Live) == 0 {
		if ctx.Err() != nil && st.Error == "" {
			st.Error = ctx.Err().Error()
		}
		return ctx.Err()
	}
	recs := make([]ledger.Record, 0, len(res.Live))
	for _, k := range res.Live {
		if r, ok := w.led.Get(k); ok {
			recs = append(recs, r)
		}
	}
	if testHookAdvanceNew != nil {
		err = testHookAdvanceNew(ctx, recs)
		if err != nil {
			st.Error = err.Error()
		}
		return err
	}
	// startRun clears the run-scoped report. The poll is not a daily run: what
	// the last daily run reported stays readable (App.RunReport) after it.
	defer w.restoreReport(w.saveReport())
	_, runner, stop, err := w.startRun(ctx, true)
	if err != nil {
		// No backend, no egress: the postings stay Live for the next run.
		w.warnf("inbox: %d new job(s) wait for the next run: %v", len(recs), err)
		st.Error = err.Error()
		return nil
	}
	defer stop()
	protect := w.markProtector()
	runner.Protect = protect
	_, err = pipeline.Advance(ctx, w.advancePlan(kindInbox, runner.Policy, protect), pipeline.AdvanceDeps{Records: recs, Advance: runner.Advance, Runner: runner})
	w.warnShadowNotes(runner)
	if err != nil {
		st.Error = err.Error()
	}
	return err
}

// reportState is the run-scoped report: the ONE list of the wired fields a
// run owns and runReport reads. startRun resets it (setReportLocked with a
// fresh reportState), saveReport and restoreReport copy it, so a field added
// here is reset, saved and restored together, and one added to wired but not
// here is outside the report. Fields are exported so the owner test can fill
// every one by reflection.
type reportState struct {
	BackendErrs *backendErrors
	Boards      *boardsReport
	Advance     *pipeline.AdvanceReport
	SemPre      *semanticReport
	Backfill    *escalateBackfillReport
	NearDup     *nearDupSummary
	Exclusions  *exclusionSummary
	Logos       *logoSummary
	Shadow      *shadowNote
	Explain     *explainNote
	Fetches     map[boardKey]boardFetch
	SimOff      string
	SimNote     string
}

// reportLocked reads the report fields; w.mu must be held.
func (w *wired) reportLocked() reportState {
	return reportState{w.backendErrs, w.boards, w.advance, w.semPre, w.backfill, w.nearDup, w.exclusions,
		w.logos, w.shadow, w.explain, w.fetches, w.simOff, w.simNote}
}

// setReportLocked replaces the report fields; w.mu must be held. It is the
// only writer of them as a set.
func (w *wired) setReportLocked(s reportState) {
	w.backendErrs, w.boards, w.advance, w.semPre, w.backfill = s.BackendErrs, s.Boards, s.Advance, s.SemPre, s.Backfill
	w.nearDup, w.exclusions, w.logos, w.shadow, w.explain = s.NearDup, s.Exclusions, s.Logos, s.Shadow, s.Explain
	w.fetches, w.simOff, w.simNote = s.Fetches, s.SimOff, s.SimNote
}

// saveReport returns the report as it stands, for a pass that must not leave
// its own in its place (pollInbox).
func (w *wired) saveReport() reportState {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reportLocked()
}

// restoreReport puts back what saveReport returned.
func (w *wired) restoreReport(s reportState) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.setReportLocked(s)
}

// testHookAdvanceNew, set only by tests, replaces pollInbox's advance phase
// with a function that receives the records it would have advanced.
var testHookAdvanceNew func(ctx context.Context, recs []ledger.Record) error

// markProtector says which postings the user marked, which dedupe must never
// demote to Duplicate (protectMarked).
func (w *wired) markProtector() func(posting.Key) bool { return protectMarked(w.stateDir, w.warnf) }

// storedFor is every posting the ledger holds under b, whatever its status:
// what an adapter may reuse instead of fetching again.
func (w *wired) storedFor(b sources.Board) []posting.Posting {
	out, _ := storedByPrefix(w.led, w.led.All(), b)
	return out
}

// storedByPrefix is the postings of recs (the ledger's records in key order)
// that b's key prefix covers, each with its text, and the keys of those whose
// text could not be read back. A closed record's text is not resident, and an
// adapter that reuses a stored posting hands it back as the listed row, so the
// text is read back here. A posting whose text cannot be read back stays in the
// result with an empty description: an adapter's guards ask whether a posting is
// stored, so leaving it out would let a missed detail age it as absent. Its key
// is returned beside it, the adapter's Options.Unusable mark, so the detail
// planner reads it again and never reuses it. A posting that is stored with a
// genuinely empty description is not marked.
func storedByPrefix(l ledger.Ledger, recs []ledger.Record, b sources.Board) ([]posting.Posting, []posting.Key) {
	prefix := b.KeyPrefix()
	start := sort.Search(len(recs), func(i int) bool { return string(recs[i].Key) >= prefix })
	var out []posting.Posting
	var unusable []posting.Key
	for i := start; i < len(recs) && strings.HasPrefix(string(recs[i].Key), prefix); i++ {
		p, ok := storedPosting(l, recs[i])
		out = append(out, p)
		if !ok {
			unusable = append(unusable, p.Key)
		}
	}
	return out, unusable
}

// bodyReader is a ledger that reads an evicted body back and says when it
// cannot (ledger.File).
type bodyReader interface {
	Hydrate(k posting.Key) (ledger.Record, error)
}

// storedPosting is r's posting with its text, and whether the text could be read
// back. A record whose body is not resident is read with the ledger's
// error-returning read, so a failure is told from a body that is really empty;
// a ledger without one is asked as ledger.Full does.
func storedPosting(l ledger.Ledger, r ledger.Record) (posting.Posting, bool) {
	if !r.BodyEvicted {
		return r.Posting, true
	}
	if h, ok := l.(bodyReader); ok {
		full, err := h.Hydrate(r.Key)
		if err != nil {
			return r.Posting, false
		}
		return full.Posting, true
	}
	full := ledger.Full(l, r)
	return full.Posting, !full.BodyEvicted
}

// unusableKeys is the set of stored keys whose text could not be read back,
// filled as boards ask for their stored postings and read by adapters' Options.Unusable
// while they list. It is safe for the concurrent boards of one read.
type unusableKeys struct {
	mu   sync.Mutex
	keys map[posting.Key]bool
}

func (u *unusableKeys) add(keys []posting.Key) {
	if len(keys) == 0 {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.keys == nil {
		u.keys = map[posting.Key]bool{}
	}
	for _, k := range keys {
		u.keys[k] = true
	}
}

func (u *unusableKeys) has(k posting.Key) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.keys[k]
}

// ashbySource is the Ashby adapter with the application-form read. The posting
// API has no form; the job page does, at a request per posting. A stored form is
// reused while a posting's text is unchanged, a posting the policy drops is
// never asked, and a board spends at most ashby.MaxFormsPerBoard requests a run.
func (w *wired) ashbySource(d egress.Doer, policy pipeline.DropPolicy) (sources.Source, error) {
	return w.ashbySourceWith(d, policy, w.storedFor, nil)
}

func (w *wired) ashbySourceWith(d egress.Doer, policy pipeline.DropPolicy, stored func(sources.Board) []posting.Posting, unusable func(posting.Key) bool) (sources.Source, error) {
	return ashby.NewWithForms(d, ashby.FormOptions{
		Known: func(k posting.Key) (posting.Posting, bool) {
			r, ok := w.led.Get(k)
			return r.Posting, ok
		},
		Skip:      policy.ListedDrops(),
		KeepsBody: w.keepsBody,
		Report: func(b sources.Board, st ashby.FormStats) {
			w.warnf("board %s/%s: forms %+v", b.ATS, b.Token, st)
		},
		Stored:     stored,
		Unusable:   unusable,
		DropListed: w.listedDrops(policy),
		DetailReport: func(b sources.Board, st srcutil.DetailStats) {
			w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
			w.noteBoardFetch(b, detailFetch(st))
		},
	})
}

// greenhouseSource is the Greenhouse adapter with structured pay: a request per
// new or changed posting, none for a posting whose stored pay check stands or
// whose record keeps its stored body (keepsBody), within a run budget.
func (w *wired) greenhouseSource(d egress.Doer) (sources.Source, error) {
	resolved := ""
	if w.stateDir != "" {
		// Completed pay checks (empty answer or 404). A skip is not recorded,
		// so the next run asks for it. Absent when this process has no state dir.
		resolved = filepath.Join(w.stateDir, "sources", "greenhouse-pay.json")
	}
	return greenhouse.NewWithPay(d, greenhouse.Pay{
		Known: func(k posting.Key) (posting.Posting, bool) {
			r, ok := w.led.Get(k)
			return r.Posting, ok
		},
		KeepsBody: w.keepsBody,
		Report: func(b sources.Board, st greenhouse.PayStats) {
			w.warnf("board %s/%s: pay %+v", b.ATS, b.Token, st)
			// NotFound is a closed posting, not a fetch that failed.
			w.noteBoardFetch(b, boardFetch{PayFailed: st.Failed, PaySkipped: st.Skipped, PayError: st.FirstError})
		},
		Resolved: resolved,
		Warn:     w.warnf,
	})
}

// keepsBody reports a stored posting whose record keeps its stored posting over
// an unchanged listing (pipeline.KeepsStoredBody: dropped, or a duplicate).
// Pay lines or a form an adapter read for it would be thrown away by reconcile,
// so the adapter does not ask. It is asked only for postings an adapter would
// otherwise request, so the lookup costs no more than the request it saves.
func (w *wired) keepsBody(k posting.Key) bool {
	r, ok := w.led.Get(k)
	return ok && pipeline.KeepsStoredBody(r)
}

// titleRank orders triage by the configured title signals, or is nil (ledger
// order) when none are configured.
func (w *wired) titleRank() func(posting.Posting) int {
	s := w.cfg.TitleSignals
	if len(s.Include) == 0 && len(s.Exclude) == 0 {
		return nil
	}
	return func(p posting.Posting) int { return s.Rank(p.Title) }
}

// apiSources are the adapters for every board kind but careers pages, which
// need a per-run proxy and browser.
func apiSources(d egress.Doer) map[posting.ATS]sources.Source {
	return map[posting.ATS]sources.Source{
		posting.Greenhouse:      greenhouse.New(d),
		posting.Lever:           lever.New(d),
		posting.Ashby:           ashby.New(d),
		posting.Workday:         workday.New(d),
		posting.Amazon:          amazon.New(d),
		posting.Google:          google.New(d),
		posting.Apple:           apple.New(d),
		posting.Eightfold:       eightfold.New(d),
		posting.Jibe:            jibe.New(d),
		posting.Gem:             gem.New(d),
		posting.SmartRecruiters: smartrecruiters.New(d),
		posting.IBM:             ibm.New(d),
		posting.Avature:         avature.New(d),
		posting.DEShaw:          deshaw.New(d),
		posting.Atlassian:       atlassian.New(d),
		posting.Meta:            meta.New(d),
		posting.Jobvite:         jobvite.New(d),
		posting.OracleHCM:       oraclehcm.New(d),
		posting.Rippling:        rippling.New(d),
		posting.Workable:        workable.New(d),
		posting.Recruitee:       recruitee.New(d),
		posting.Pinpoint:        pinpoint.New(d),
		posting.BambooHR:        bamboohr.New(d),
		posting.Personio:        personio.New(d),
		posting.Breezy:          breezy.New(d),
		posting.Teamtailor:      teamtailor.New(d),
		posting.HireHive:        hirehive.New(d),
		posting.HiBob:           hibob.New(d),
		posting.Manatal:         manatal.New(d),
		posting.JazzHR:          jazzhr.New(d),
		posting.ICIMS:           icims.New(d),
		posting.TikTok:          tiktok.New(d),
		posting.TalentBrew:      talentbrew.New(d),
		posting.Himalayas:       himalayas.New(d),
		posting.RemoteOK:        remoteok.New(d),
		posting.ZipRecruiter:    ziprecruiter.New(d),
		posting.Adzuna:          adzuna.New(d),
		posting.Dice:            dice.New(d),
		posting.Feed:            feed.New(d),
	}
}
