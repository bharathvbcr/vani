package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// How many boards list at once. API boards on different hosts share
// boardListParallel. Boards on one host stay one at a time: a 429 blocks
// that host, and overlapping its boards would spend the retry budget before
// the block is known. Page boards also share one Lightpanda process, so only
// one of them runs. Reconcile stays on one goroutine, in watchlist order,
// because the ledger index assumes each board sees the writes of the boards
// before it. Tests lower boardListParallel.
const hostListParallel = 1

var boardListParallel = maxBoardListParallel

const (
	maxBoardListParallel = 16
	pageListParallel     = 1
	// familyListParallel is how many boards of one rate-limit family
	// (srcutil.RateFamily: Workday's tenants) list at once. Its value is a
	// judgement, not a measured limit: sixteen Workday tenants at once drew
	// 429s from the shared edge (2026-12-02 on), and four keeps a run's
	// Workday requests near a quarter of that while the pool's other slots
	// list other hosts.
	familyListParallel = 4
)

// familyRetryBudget is what one rate-limit family's boards may spend waiting
// to retry, together, out of the run's srcutil.RunRetryBudget, so a family
// that is throttled cannot leave every other host's 429 to fail at once.
const familyRetryBudget = srcutil.RunRetryBudget / 3

// Bounds on the run record's board report. Totals stay exact past them; only
// the per-board entries are cut, and the cut is counted (Unrecorded).
const (
	// maxRecordedBoards bounds boardsReport.Items.
	maxRecordedBoards = 500
	// maxBoardsBytes bounds the compact JSON of boardsReport.Items, so a
	// worst-case report cannot push the record past maxRunRecord.
	maxBoardsBytes = 48 << 10
	// maxBoardErrorRunes bounds one board's error line.
	maxBoardErrorRunes = 300
	// maxBoardNameRunes bounds a board's token and company as recorded.
	maxBoardNameRunes = 120
)

// reconcileFunc folds one board's listing into the ledger
// (pipeline.Reconciler.Reconcile).
type reconcileFunc func(ctx context.Context, b sources.Board, listed []posting.Posting, now time.Time) (pipeline.Summary, error)

// listBoards lists every board and reconciles each listing in watchlist order.
// A board with no source is skipped (pageErr, when set, is why the careers-page
// source is disabled); a board whose listing fails is left unchanged in the
// ledger, because an unread board must never count as "every posting
// disappeared". Both are warnings, not a failed run. It returns an error only
// for cancellation or a reconcile (ledger) failure, and the report says what
// happened to every board tried before that, however it ended.
//
// Fetches of boards on different hosts run together, up to boardListParallel.
// One host is fetched by one board at a time, and page boards one at a time.
// A board waiting on a busy host does not block a later board whose host is
// free, and it does not hold a pool slot while it waits. A cancellation stops
// boards that have not started. A reconcile failure cancels fetches still in
// flight and does not apply them.
//
// The listing is bounded as a whole, not only board by board: every board's
// waiting to retry is charged to one run budget (srcutil.RunRetryBudget), and a
// host that kept answering 429 is remembered, within the run and, through
// cooldownFile, from one run to the next (srcutil.HostThrottle). The next run
// sends such a host one probe request and stops at once if it is still
// throttled. An empty cooldownFile keeps the memory to this run. None of this
// reaches the ledger: a board that is not asked is a board that failed.
func listBoards(ctx context.Context, watchlist []sources.Board, srcs map[posting.ATS]sources.Source, pageErr error,
	reconcile reconcileFunc, warnf func(string, ...any), cooldownFile string) (boardsReport, error) {
	throttle, saveThrottle := openHostThrottle(cooldownFile, warnf)
	starved, saveStarved := openStarved(starvedFile(cooldownFile), warnf)
	watchlist = starvedFirst(watchlist, starved) // boards a throttled host refused last run go first
	ctx, stop := context.WithCancel(ctx)
	// Cooldowns are saved after in-flight fetches return, so a 429 seen by a
	// board the run then stops is still remembered. Stop unblocks those fetches.
	// The launcher waits for the fetches it started; Add and Wait stay in that
	// one goroutine.
	var fetchWG sync.WaitGroup
	var triedMu sync.Mutex
	waiting := false
	var launcherDone chan struct{}
	defer saveThrottle()
	defer func() {
		stop()
		if waiting {
			<-launcherDone
		}
	}()
	ctx = srcutil.WithHostThrottle(srcutil.WithRunRetryBudget(ctx, srcutil.RunRetryBudget), throttle)
	ctx = page.WithRobotsCache(ctx, page.NewRobotsCache(page.DefaultMaxRobotsCacheHosts, page.DefaultMaxRobotsCacheBytes))
	tried := make([]boardReport, 0, len(watchlist))
	snapshot := func() []boardReport {
		triedMu.Lock()
		defer triedMu.Unlock()
		return append([]boardReport(nil), tried...)
	}
	appendTried := func(e boardReport) []boardReport {
		triedMu.Lock()
		defer triedMu.Unlock()
		tried = append(tried, e)
		return append([]boardReport(nil), tried...)
	}
	defer func() { saveStarved(snapshot()) }()
	report := func() boardsReport { return boardsReportOf(len(watchlist), snapshot()) }
	total := len(watchlist)
	if total == 0 {
		return report(), nil
	}

	results := make([]chan listFetch, total)
	for i := range results {
		results[i] = make(chan listFetch, 1)
	}
	gate := newListGate(boardListParallel)
	launcherDone = make(chan struct{})
	waiting = true
	go func() {
		defer close(launcherDone)
		defer gate.noteFamilyPaces(warnf)
		defer fetchWG.Wait()
		launchBoardFetches(ctx, watchlist, srcs, pageErr, warnf, gate, results, &fetchWG, snapshot)
	}()

	// abandon ends the run. The slot stays held until here, so stop is visible
	// before another board can take it. Later results are released and not
	// reconciled.
	abandon := func(res listFetch, from int) {
		stop()
		if res.release != nil {
			res.release()
		}
		for j := from; j < total; j++ {
			later := <-results[j]
			if later.release != nil {
				later.release()
			}
		}
	}
	for i, b := range watchlist {
		res := <-results[i]
		index := i + 1
		e := boardReport{ATS: string(b.ATS), Token: oneLine(b.Token, maxBoardNameRunes), Company: oneLine(b.Company, maxBoardNameRunes)}
		switch res.kind {
		case fetchNotStarted:
			err := ctx.Err()
			if err == nil {
				err = context.Canceled
			}
			abandon(res, i+1)
			return report(), err
		case fetchSkipped:
			e.Outcome, e.Error = boardSkipped, oneLine(res.why, maxBoardErrorRunes)
			emitListing(ctx, progressPhaseDone, index, total, b, appendTried(e), gate.active())
			continue
		case fetchFailedBeforeList:
			e.Outcome, e.Error = boardFailed, oneLine(res.err.Error(), maxBoardErrorRunes)
			e.endedRun = true
			emitListing(ctx, progressPhaseDone, index, total, b, appendTried(e), gate.active())
			err := ctx.Err()
			if err == nil {
				err = res.err
			}
			abandon(res, i+1)
			return report(), err
		}
		if res.err != nil {
			e.Outcome, e.Error = boardFailed, oneLine(res.err.Error(), maxBoardErrorRunes)
			next := "left unchanged"
			if errors.Is(res.err, srcutil.ErrRateLimited) {
				e.Outcome = boardRateLimited
				next = "left unchanged, will retry next run"
			} else if errors.Is(res.err, srcutil.ErrBoardNotFound) {
				e.BoardNotFound = true
			}
			// A later board can cancel the run after this listing returned, and a
			// single board's HTTP timeout wraps context.DeadlineExceeded while the
			// run's ctx is still live. Only this board's own run cancellation ends
			// the run here.
			if res.canceled {
				e.endedRun = true
				emitListing(ctx, progressPhaseDone, index, total, b, appendTried(e), gate.active())
				abandon(res, i+1)
				return report(), res.err
			}
			if res.release != nil {
				res.release()
			}
			emitListing(ctx, progressPhaseDone, index, total, b, appendTried(e), gate.active())
			warnf("board %s/%s: %v; %s", b.ATS, b.Token, res.err, next)
			continue
		}
		n := len(res.listed)
		e.Listed = &n
		emitListing(ctx, progressPhaseReconciling, index, total, b, snapshot(), gate.active())
		sum, err := reconcile(ctx, b, res.listed, now())
		if err != nil {
			e.Outcome, e.Error = boardFailed, oneLine("reconcile: "+err.Error(), maxBoardErrorRunes)
			e.endedRun = true
			emitListing(ctx, progressPhaseDone, index, total, b, appendTried(e), gate.active())
			abandon(res, i+1)
			return report(), fmt.Errorf("reconcile %s/%s: %w", b.ATS, b.Token, err)
		}
		e.Outcome, e.Reconcile = boardRead, reconcileCountsOf(sum)
		if res.release != nil {
			res.release()
		}
		emitListing(ctx, progressPhaseDone, index, total, b, appendTried(e), gate.active())
		warnf("board %s/%s: %+v", b.ATS, b.Token, sum)
		if sum.Mass && sum.MassMarked > 0 {
			warnf("board %s/%s: mass absence: %d listed, %d of %d open postings absent; %d newly held for the mass hold before they can die",
				b.ATS, b.Token, n, sum.Absent, sum.Open, sum.MassMarked)
		}
		if sum.ClockBehind {
			warnf("board %s/%s: %d open postings absent from this listing were not aged: the ledger holds events stamped ahead of this clock, up to %s",
				b.ATS, b.Token, sum.Absent, sum.ClockAhead.UTC().Format(time.RFC3339))
		}
		if sum.MassDead > 0 {
			warnf("board %s/%s: %d postings held by a mass absence died: the mass hold ended and the board still does not list them", b.ATS, b.Token, sum.MassDead)
		}
		if sum.UnreadableDead > 0 {
			warnf("board %s/%s: %d of those were held because rows the adapter could not read may have been them", b.ATS, b.Token, sum.UnreadableDead)
		}
		if sum.ShortDead > 0 {
			warnf("board %s/%s: %d postings held because its listing was short or windowed died: the hold ended and the board still does not list them", b.ATS, b.Token, sum.ShortDead)
		}
		if sum.Deferred > 0 {
			warnf("board %s/%s: %d deaths wait one more read: more than %s passed since those postings' last event", b.ATS, b.Token, sum.Deferred, pipeline.ClockWindow)
		}
	}
	return report(), nil
}

type fetchKind int

const (
	fetchDone fetchKind = iota
	fetchSkipped
	fetchNotStarted
	fetchFailedBeforeList
)

// listFetch is one board's listing, sent in watchlist order.
type listFetch struct {
	kind     fetchKind
	listed   []posting.Posting
	err      error
	canceled bool
	why      string
	release  func() // returns the host and pool slots; nil when none were taken
}

// maxPanicRunes bounds the panic value in a board's error: at most 4 bytes a
// rune, so 512 bytes.
const maxPanicRunes = 128

// listOneBoard is one board's List, and the point where a panic on the
// adapter's own goroutine stops: it becomes that board's error, so the other
// boards finish and the caller still sends its one listFetch and releases the
// board's slots. The error carries the board and the panic value, bounded and
// on one line. The value is the adapter's own panic text, which may echo a row;
// it is bounded and never stored beyond the run report.
//
// What this does not cover: a panic in a goroutine the adapter itself starts
// cannot be recovered here (recover sees only its own goroutine) and ends the
// process. runtime.Goexit in List runs no recover; the caller's deferred send
// answers for it.
func listOneBoard(ctx context.Context, src sources.Source, b sources.Board) (listed []posting.Posting, err error) {
	defer func() {
		if r := recover(); r != nil {
			listed = nil
			err = fmt.Errorf("adapter %s/%s panicked: %s", b.ATS, oneLine(b.Token, maxBoardNameRunes), oneLine(panicText(r), maxPanicRunes))
		}
	}()
	listCtx, counted := srcutil.CountBadRows(srcutil.WithRetryBudget(ctx, srcutil.BoardRetryBudget))
	listed, err = src.List(listCtx, b)
	if err != nil {
		return listed, err
	}
	return storableListing(ctx, b, listed, counted())
}

// failsBoardOnBadRow is the adapters that keep failing their board on a row
// they pass that cannot be stored. They are the ones docs/FOLLOWUPS.md
// ("Skip-and-count bad rows: which listings convert") lists as not converted
// to skip-and-count: workable, bamboohr, apple and eightfold, avature,
// workday, smartrecruiters, oraclehcm, rippling, talentbrew and page. A row
// they list is already one they read a detail for or relocated from a stored
// posting, so it is not a malformed payload row to leave out. Ashby is not
// here: its main path converts, and its GraphQL fallback cannot be told apart
// at this seam, so an unstorable Ashby row is skipped and counted (held), which
// is the safe reading of either path.
var failsBoardOnBadRow = map[posting.ATS]bool{
	posting.Workable: true, posting.BambooHR: true, posting.Apple: true, posting.Eightfold: true,
	posting.Avature: true, posting.Workday: true, posting.SmartRecruiters: true, posting.OracleHCM: true,
	posting.Rippling: true, posting.TalentBrew: true, posting.SuccessFactors: true, posting.Meta: true, posting.Jobvite: true,
	posting.ICIMS: true, posting.JazzHR: true, posting.Page: true,
}

// storableListing is the one check every listed row passes before it can reach
// the ledger (srcutil.Storable). Fixes with one safe value (a title cleaned, a
// time outside years 1..9999 made unknown) are applied; a row that cannot be
// stored fails the board when its adapter is in failsBoardOnBadRow, and is
// otherwise skipped and counted through the run's BadRowSink, so the listing
// reconciles as a short one and the stored postings it left out are held, not
// aged. Without a sink, or past srcutil.MaxGone rows, the board fails. The
// bound is on the rows the adapter skipped and the rows skipped here together,
// out of every row the adapter's Rows counted, and is checked even when this
// call skips none. The sink adds to what the
// adapter itself reported for this listing: the rows are different rows, and
// this call reports only its own. The error names the row's position and the field, never
// the value.
func storableListing(ctx context.Context, b sources.Board, listed []posting.Posting, counted srcutil.ListingCount) ([]posting.Posting, error) {
	if len(listed) == 0 && counted.Skipped == 0 {
		return listed, nil
	}
	// The total is what the adapter's Rows saw (rows it dropped without
	// reporting, a prefilter, are in it), and never less than the rows now in
	// hand plus the ones it skipped. An adapter with no Rows has counted
	// nothing, so the listing itself is the total.
	total := max(counted.Total, len(listed)+counted.Skipped)
	rows := srcutil.NewRowsAfter(ctx, b, total, counted.Skipped)
	kept := make([]posting.Posting, 0, len(listed))
	for i, p := range listed {
		sp, err := srcutil.Storable(b, p)
		if err == nil {
			kept = append(kept, sp)
			continue
		}
		err = fmt.Errorf("row %d of %d: %w", i+1, len(listed), err)
		if failsBoardOnBadRow[b.ATS] {
			return nil, err
		}
		if err := rows.Bad(err); err != nil {
			return nil, err
		}
	}
	if err := rows.Done(); err != nil {
		return nil, err
	}
	return kept, nil
}

// skippedSource marks an adapter intentionally disabled for this run (for
// example a quarantined multi-employer board), so launchBoardFetches skips its
// boards cleanly with a clear warning instead of failing the run.
type skippedSource struct {
	ats posting.ATS
	why string
}

func (s skippedSource) ATS() posting.ATS { return s.ats }

func (s skippedSource) List(context.Context, sources.Board) ([]posting.Posting, error) {
	return nil, errors.New(s.why)
}

// launchBoardFetches starts each board's List as slots allow and sends one
// listFetch per board, so the caller can reconcile in watchlist order.
// A busy host parks that board and the scan continues, so a later board on a
// free host lists at the same time. Each result channel gets one send.
func launchBoardFetches(ctx context.Context, watchlist []sources.Board, srcs map[posting.ATS]sources.Source, pageErr error,
	warnf func(string, ...any), gate *listGate, results []chan listFetch, fetchWG *sync.WaitGroup, snapshot func() []boardReport) {
	total := len(watchlist)
	pending := make([]int, 0, total)
	for i, b := range watchlist {
		src, ok := srcs[b.ATS]
		if !ok {
			why := fmt.Sprintf("no adapter for %s", b.ATS)
			if b.ATS == posting.Page {
				why = "careers-page source disabled this run"
				if pageErr != nil {
					why += ": " + pageErr.Error()
				}
			}
			warnf("board %s/%s: %s; skipped", b.ATS, b.Token, why)
			results[i] <- listFetch{kind: fetchSkipped, why: why}
			continue
		}
		if sk, ok := src.(skippedSource); ok {
			warnf("board %s/%s: %s; skipped", b.ATS, b.Token, sk.why)
			results[i] <- listFetch{kind: fetchSkipped, why: sk.why}
			continue
		}
		pending = append(pending, i)
	}

	// freed counts slot releases. The scan records it under mu before looking
	// for work, and waits only while it is unchanged, so a release cannot be
	// missed between "nothing could start" and the wait.
	var mu sync.Mutex
	var freed int
	cond := sync.NewCond(&mu)
	stopWake := context.AfterFunc(ctx, func() {
		mu.Lock()
		cond.Broadcast()
		mu.Unlock()
	})
	defer stopWake()
	stopAll := func(items []int) {
		for _, i := range items {
			results[i] <- listFetch{kind: fetchNotStarted}
		}
	}

	for len(pending) > 0 {
		mu.Lock()
		baseline := freed
		mu.Unlock()
		if ctx.Err() != nil {
			stopAll(pending)
			return
		}
		var parked []int
		// A board that could not start holds its host for the rest of the pass:
		// a slot a finished fetch frees mid-scan goes to the earlier parked
		// board on the next pass, never to a later board of the same host.
		blockedHost := map[string]bool{}
		progressed := false
		halt := false
		for n, i := range pending {
			if ctx.Err() != nil {
				parked = append(parked, pending[n:]...)
				halt = true
				break
			}
			b := watchlist[i]
			host := listFetchHost(b)
			if blockedHost[host] {
				parked = append(parked, i)
				continue
			}
			give, ok := gate.tryAcquire(b)
			if !ok {
				blockedHost[host] = true
				if gate.parallel == 1 {
					// One at a time: the caller returns the slot, in watchlist
					// order, after it has read that board's result. A later
					// board started past this one would hold the only slot
					// while the caller waits for this one, which cannot start
					// until that slot is returned.
					parked = append(parked, pending[n:]...)
					break
				}
				parked = append(parked, i)
				continue
			}
			// In parallel mode (gate.parallel > 1), a finished fetch returns its
			// host and pool slots right away so an earlier slow board waiting to
			// reconcile cannot block later boards from fetching. In single-slot
			// mode or on cancellation, the caller releases after reconcile.
			var once sync.Once
			release := func() {
				once.Do(func() {
					give()
					mu.Lock()
					freed++
					cond.Signal()
					mu.Unlock()
				})
			}
			index := i + 1
			warnf("board %s/%s: reading (%d of %d)", b.ATS, b.Token, index, total)
			emitListing(ctx, progressPhaseListing, index, total, b, snapshot(), gate.active())
			if err := ctx.Err(); err != nil {
				release()
				results[i] <- listFetch{kind: fetchFailedBeforeList, err: err}
				parked = append(parked, pending[n+1:]...)
				halt = true
				break
			}
			fetchWG.Add(1)
			progressed = true
			go func(i int, b sources.Board, src sources.Source, release func()) {
				defer fetchWG.Done()
				// The one send and the release come from this defer when List
				// ended the goroutine (runtime.Goexit: a test's t.FailNow, an
				// adapter that exits) and never returned, so the consumer is not
				// left waiting on a listFetch that will not come.
				sent := false
				defer func() {
					if sent {
						return
					}
					release()
					results[i] <- listFetch{kind: fetchDone, err: fmt.Errorf("adapter %s/%s exited without returning", b.ATS, oneLine(b.Token, maxBoardNameRunes))}
				}()
				listed, err := listOneBoard(gate.withFamily(ctx, b), src, b)
				canceled := ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
				if gate.parallel > 1 && !canceled {
					release()
				}
				sent = true
				results[i] <- listFetch{kind: fetchDone, listed: listed, err: err, canceled: canceled, release: release}
			}(i, b, srcs[b.ATS], release)
		}
		if halt {
			stopAll(parked)
			return
		}
		pending = parked
		if len(pending) == 0 || progressed {
			continue
		}
		mu.Lock()
		for freed == baseline && ctx.Err() == nil {
			cond.Wait()
		}
		mu.Unlock()
	}
}

// listGate hands out fetch slots. The host slot is taken first, then the
// host's rate-limit family slot when it has one, then the shared pool, so a
// board waiting on a busy host or family does not hold a pool slot.
type listGate struct {
	parallel int
	global   chan struct{}
	page     chan struct{}
	inFlight atomic.Int32
	mu       sync.Mutex
	hosts    map[string]chan struct{}
	families map[string]chan struct{}
	budgets  map[string]*srcutil.SharedRetryBudget
	paces    map[string]*srcutil.FamilyPace
}

func newListGate(parallel int) *listGate {
	if parallel < 1 {
		parallel = 1
	}
	return &listGate{
		parallel: parallel,
		global:   make(chan struct{}, parallel),
		page:     make(chan struct{}, pageListParallel),
		hosts:    map[string]chan struct{}{},
		families: map[string]chan struct{}{},
		budgets:  map[string]*srcutil.SharedRetryBudget{},
		paces:    map[string]*srcutil.FamilyPace{},
	}
}

func (g *listGate) active() int {
	return max(int(g.inFlight.Load()), 0)
}

// tryAcquire takes the host slot and then the pool without waiting. The caller
// parks the board when ok is false and tries a later one, so a busy host does
// not fill the pool with waiters.
func (g *listGate) tryAcquire(b sources.Board) (release func(), ok bool) {
	name := listFetchHost(b)
	host := g.host(name)
	if !tryTake(host) {
		return nil, false
	}
	family := g.family(srcutil.RateFamily(name))
	if family != nil && !tryTake(family) {
		giveSlot(host)
		return nil, false
	}
	pool := g.global
	if b.ATS == posting.Page {
		pool = g.page
	}
	if !tryTake(pool) {
		if family != nil {
			giveSlot(family)
		}
		giveSlot(host)
		return nil, false
	}
	g.inFlight.Add(1)
	return func() {
		g.inFlight.Add(-1)
		giveSlot(pool)
		if family != nil {
			giveSlot(family)
		}
		giveSlot(host)
	}, true
}

// family is the slot pool of rate-limit family name, nil for "" (no family).
func (g *listGate) family(name string) chan struct{} {
	if name == "" {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	ch := g.families[name]
	if ch == nil {
		ch = make(chan struct{}, familyListParallel)
		g.families[name] = ch
	}
	return ch
}

// withFamily returns ctx carrying what b's rate-limit family shares, each made
// on first use: its retry budget, under ctx's (the run's), so the family's
// boards share familyRetryBudget of it, and its request pace
// (srcutil.FamilyPace), so they send as one host would. A board in no family
// gets ctx.
func (g *listGate) withFamily(ctx context.Context, b sources.Board) context.Context {
	name := srcutil.RateFamily(listFetchHost(b))
	if name == "" {
		return ctx
	}
	g.mu.Lock()
	fb := g.budgets[name]
	if fb == nil {
		fb = srcutil.NewSharedRetryBudget(ctx, familyRetryBudget, name+" family")
		g.budgets[name] = fb
	}
	fp := g.paces[name]
	if fp == nil {
		fp = srcutil.NewFamilyPace(name, srcutil.FamilyPaceEvery)
		g.paces[name] = fp
	}
	g.mu.Unlock()
	return fp.With(fb.With(ctx))
}

// noteFamilyPaces says, once the run's fetches are done, which families a 429
// slowed and to what gap, so a run whose family boards read slowly says why.
func (g *listGate) noteFamilyPaces(warnf func(string, ...any)) {
	g.mu.Lock()
	names := make([]string, 0, len(g.paces))
	for name := range g.paces {
		names = append(names, name)
	}
	g.mu.Unlock()
	slices.Sort(names)
	for _, name := range names {
		p := g.paces[name]
		if n := p.Slowed(); n > 0 {
			warnf("%s family: %d rate-limited answer(s) slowed its requests to one every %s", name, n, p.Every())
		}
	}
}

func (g *listGate) host(name string) chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	ch := g.hosts[name]
	if ch == nil {
		ch = make(chan struct{}, hostListParallel)
		g.hosts[name] = ch
	}
	return ch
}

func tryTake(sem chan struct{}) bool {
	select {
	case sem <- struct{}{}:
		return true
	default:
		return false
	}
}

func giveSlot(sem chan struct{}) { <-sem }

// listFetchHost is the host whose in-flight listing this board shares.
// Per-tenant ATSs (Workday, Oracle HCM, Eightfold, Jibe, Avature, TalentBrew,
// Recruitee, Pinpoint, BambooHR, Personio, Feed, Page) resolve to their tenant
// host via config.BoardHost so different companies on those ATSs list in
// parallel; boards on a shared ATS API host (Greenhouse, Ashby, Lever, etc.)
// share that host slot. Tenants of a rate-limit family (Workday's) still list
// in parallel, but only familyListParallel of them at once (listGate).
func listFetchHost(b sources.Board) string {
	if h, ok := config.BoardHost(b); ok && h != "" {
		return strings.ToLower(h)
	}
	if h := strings.ToLower(strings.TrimSpace(b.Host)); h != "" {
		return h
	}
	if b.ATS == posting.Page || b.ATS == posting.Feed {
		if u, err := url.Parse(strings.TrimSpace(b.URL)); err == nil {
			if h := strings.ToLower(u.Hostname()); h != "" {
				return h
			}
		}
	}
	if r := strings.ToLower(strings.TrimSpace(b.Region)); r != "" {
		return "ats:" + string(b.ATS) + ":" + r
	}
	return "ats:" + string(b.ATS)
}

// listingTick is one moment of listBoards, carried on the context so the
// existing callers keep their signature. Counts exclude the board still in
// flight: they are tallied from the boards already appended.
type listingTick struct {
	Phase                                            string
	Index, Total                                     int
	Board                                            sources.Board
	Done, Read, Failed, RateLimited, Skipped, Listed int
	// Added is the sum of reconcile.new on boards already appended, including
	// zero. The board still in flight is not in it.
	Added int
	// Outcome is set only for phase done, and only when the last appended
	// report is this board. Empty while the board is still in flight.
	Outcome string
	// InFlight is how many board fetches hold a gate slot at this moment.
	InFlight int
}

type listingTickFunc func(listingTick)

type listingTickKey struct{}

func withListingTick(ctx context.Context, fn listingTickFunc) context.Context {
	if fn == nil || ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, listingTickKey{}, fn)
}

// listingTickMu serialises progress callbacks. Fetches emit a listing tick
// from their launcher while reconcile emits from the caller.
var listingTickMu sync.Mutex

func noteListing(ctx context.Context, tk listingTick) {
	if ctx == nil {
		return
	}
	fn, _ := ctx.Value(listingTickKey{}).(listingTickFunc)
	if fn == nil {
		return
	}
	listingTickMu.Lock()
	defer listingTickMu.Unlock()
	fn(tk)
}

func tallyTried(tried []boardReport) (done, read, failed, limited, skipped, listed, added int) {
	for _, e := range tried {
		done++
		switch e.Outcome {
		case boardRead:
			read++
			if e.Listed != nil {
				listed += *e.Listed
			}
			if e.Reconcile != nil {
				added += e.Reconcile.New
			}
		case boardFailed:
			failed++
		case boardRateLimited:
			failed++
			limited++
		case boardSkipped:
			skipped++
		}
	}
	return
}

func emitListing(ctx context.Context, phase string, index, total int, b sources.Board, tried []boardReport, inFlight int) {
	done, read, failed, limited, skipped, listed, added := tallyTried(tried)
	tk := listingTick{
		Phase: phase, Index: index, Total: total, Board: b,
		Done: done, Read: read, Failed: failed, RateLimited: limited, Skipped: skipped, Listed: listed,
		Added: added, InFlight: inFlight,
	}
	if phase == progressPhaseDone && len(tried) > 0 {
		last := tried[len(tried)-1]
		if last.ATS == string(b.ATS) && last.Token == oneLine(b.Token, maxBoardNameRunes) {
			tk.Outcome = last.Outcome
		}
	}
	noteListing(ctx, tk)
}

// boardsClock is the time the host cooldowns are read and stamped by; a
// variable only so tests can set it.
var boardsClock = time.Now

// openHostThrottle loads the cooldowns the last run left in path (none when path
// is empty) and returns the run's throttle and the function that writes the
// cooldowns back. A file that cannot be used is a warning, not a failed run, and
// the write replaces it. Nothing is written when nothing changed.
func openHostThrottle(path string, warnf func(string, ...any)) (*srcutil.HostThrottle, func()) {
	var prior map[string]srcutil.HostCooldown
	var loadWarn string
	if path != "" {
		prior, loadWarn = srcutil.LoadCooldowns(path, boardsClock())
		if loadWarn != "" {
			warnf("%s", loadWarn)
		}
	}
	throttle := srcutil.NewHostThrottle(prior, boardsClock)
	return throttle, func() {
		if path == "" {
			return
		}
		after := throttle.Cooldowns()
		same := maps.EqualFunc(prior, after, func(a, b srcutil.HostCooldown) bool {
			return a.Runs == b.Runs && a.Last.Equal(b.Last) && a.Until.Equal(b.Until)
		})
		if same && loadWarn == "" {
			return
		}
		if err := srcutil.SaveCooldowns(path, after, boardsClock()); err != nil {
			warnf("host cooldowns not saved: %v", err)
		}
	}
}

// withHostThrottle loads persisted host cooldowns from e.stateDir (none when
// e.stateDir is empty), attaches the resulting HostThrottle to ctx, and returns
// the derived context along with a deferred save function.
func (e *env) withHostThrottle(ctx context.Context) (context.Context, func()) {
	warnf := func(format string, args ...any) {
		fmt.Fprintf(e.stderr, "warning: "+format+"\n", args...)
	}
	cooldownFile := ""
	if e.stateDir != "" {
		cooldownFile = filepath.Join(e.stateDir, "hosts", "cooldown.json")
	}
	throttle, save := openHostThrottle(cooldownFile, warnf)
	return srcutil.WithHostThrottle(ctx, throttle), save
}

func reconcileCountsOf(s pipeline.Summary) *reconcileCounts {
	return &reconcileCounts{New: s.New, Changed: s.Changed, Rerendered: s.Rerendered, Kept: s.Kept, Redated: s.Redated,
		Refreshed: s.Refreshed, Revived: s.Revived, Unchanged: s.Unchanged,
		Reappeared: s.Reappeared, Missed: s.Missed, Dead: s.Dead, Duplicate: s.Duplicate, ListedDuplicate: s.ListedDuplicate, Reopened: s.Reopened, Invalid: s.Invalid,
		Open: s.Open, Absent: s.Absent, Held: s.Held, Mass: s.Mass, MassMarked: s.MassMarked, ClockBehind: s.ClockBehind, ClockSetBack: s.ClockSetBack,
		ClockAhead: s.ClockAhead, Deferred: s.Deferred, MassDead: s.MassDead, ShortDead: s.ShortDead, UnreadableDead: s.UnreadableDead}
}

// recordFirst is whether a board's entry is kept before plain read ones when
// the report's bounds cut Items: it is why the report exists.
func recordFirst(e boardReport) bool {
	if e.Outcome != boardRead {
		return true
	}
	return e.Reconcile != nil && (e.Reconcile.MassMarked > 0 || e.Reconcile.ClockBehind || e.Reconcile.MassDead > 0 || e.Reconcile.ShortDead > 0)
}

// boardsReportOf totals the tried boards out of configured and keeps as many
// entries as the bounds allow: failed and skipped boards first (they are why
// the report exists), then read ones, each group in watchlist order. Items
// keeps watchlist order.
func boardsReportOf(configured int, tried []boardReport) boardsReport {
	r := boardsReport{Configured: configured, NotReached: max(configured-len(tried), 0), Items: []boardReport{}, all: tried}
	added := 0
	for _, e := range tried {
		if e.Reconcile != nil {
			added += e.Reconcile.New
			r.Held += e.Reconcile.Held
			r.MassMarked += e.Reconcile.MassMarked
			if e.Reconcile.MassMarked > 0 { // a listing that only carries earlier marks is not news
				r.Mass++
			}
			switch {
			case e.Reconcile.ClockBehind && e.Reconcile.ClockSetBack:
				r.ClockSetBack++ // a freeze that kills nothing: attention, not a failure
			case e.Reconcile.ClockBehind:
				r.ClockBehind++
			}
			r.MassDead += e.Reconcile.MassDead
			r.ShortDead += e.Reconcile.ShortDead
			r.DeathsDeferred += e.Reconcile.Deferred
		}
		switch e.Outcome {
		case boardRead:
			r.Read++
			if e.Listed != nil {
				r.Listed += *e.Listed
			}
		case boardFailed:
			r.Failed++
		case boardRateLimited:
			r.Failed++
			r.RateLimited++
		case boardSkipped:
			r.Skipped++
		}
	}
	// Every tried board, not the cut Items. Zero is a real total.
	r.Added = progressCount(added)
	// The first entry that does not fit ends the selection, so a read board is
	// never kept while a failed or skipped one is cut.
	keep := make([]bool, len(tried))
	kept, size := 0, 0
fill:
	for _, readPass := range []bool{false, true} {
		for i, e := range tried {
			if recordFirst(e) == readPass {
				continue
			}
			raw, err := json.Marshal(e)
			if err != nil || kept >= maxRecordedBoards || size+len(raw)+1 > maxBoardsBytes {
				break fill // the rest are counted below as unrecorded
			}
			keep[i], kept, size = true, kept+1, size+len(raw)+1
		}
	}
	for i, e := range tried {
		if keep[i] {
			r.Items = append(r.Items, e)
		} else {
			r.Unrecorded++
		}
	}
	return r
}
