//go:build !windows

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/kbsync"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// cpuTime is the user and system CPU so far of this process (self) and of the
// children it waited for (the rkb a request runs for the knowledge-base
// profile): under the load other work puts on the machine, wall time per op is
// not the cost, CPU is.
func cpuTime(b *testing.B) (self, children time.Duration) {
	var ru, rc syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		b.Fatal(err)
	}
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &rc); err != nil {
		b.Fatal(err)
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano()), time.Duration(rc.Utime.Nano() + rc.Stime.Nano())
}

// loopCPU runs body as b.Loop does and reports its CPU per op: cpu-ms/op is
// this process's, child-cpu-ms/op its children's.
func loopCPU(b *testing.B, body func()) {
	b.ReportAllocs()
	self0, child0 := cpuTime(b)
	n := 0
	for b.Loop() {
		body()
		n++
	}
	self, child := cpuTime(b)
	b.ReportMetric(float64(self-self0)/float64(n)/1e6, "cpu-ms/op")
	b.ReportMetric(float64(child-child0)/float64(n)/1e6, "child-cpu-ms/op")
}

// BenchmarkLiveServe is what `vani jobs serve` costs on a real state dir, by
// the request path itself (runOp and the response write; the pipe adds a copy
// of the reply): its first list (the Reader from the checkpoint and the facts
// store opened, then the list), and a warm request of each kind the Jobs tab
// sends. It reads the state dir as `jobs list` does, and saves the checkpoint
// and the facts store as `jobs list` would. Skipped unless VANI_BENCH_STATE
// names a state dir (VANI_BENCH_CONFIG a config file):
//
//	VANI_NO_KEYCHAIN=1 VANI_BENCH_STATE=<state> VANI_BENCH_CONFIG=<config.json> \
//	  go -C <repo> test -run '^$' -bench BenchmarkLiveServe -benchtime=5x -count=3 ./cmd/vani/
func BenchmarkLiveServe(b *testing.B) {
	state := os.Getenv("VANI_BENCH_STATE")
	if state == "" {
		b.Skip("VANI_BENCH_STATE is not set")
	}
	e := &env{stateDir: state, configPath: os.Getenv("VANI_BENCH_CONFIG"), stdout: io.Discard, stderr: os.Stderr}
	ask := func(b *testing.B, s *jobsServer, args ...string) {
		b.Helper()
		resp := s.runOp("bench", serveOps["list"], args)
		if !resp.OK {
			b.Fatalf("%v: %+v", args, resp.Error)
		}
		s.write(resp)
	}

	b.Run("first_list_new", func(b *testing.B) {
		loopCPU(b, func() {
			res, err := e.openJobsResident()
			if err != nil {
				b.Fatal(err)
			}
			ask(b, newJobsServer(e, res, io.Discard), "--view", "new")
			res.Close()
		})
	})

	res, err := e.openJobsResident()
	if err != nil {
		b.Fatal(err)
	}
	defer res.Close()
	s := newJobsServer(e, res, io.Discard)
	ask(b, s, "--view", "new")
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	b.Logf("heap in use after a list, resident Reader and facts store held: %d MiB", ms.HeapInuse>>20)

	for i, args := range [][]string{
		{"--view", "new"},
		{"--view", "all", "--sort", "company"},
		{"--view", "new", "--sort", "salary"},
		{"--view", "saved"},
		{"--view", "new", "--q", "engineer"},
	} {
		b.Run("warm_list_"+strconv.Itoa(i), func(b *testing.B) {
			loopCPU(b, func() { ask(b, s, args...) })
		})
	}
	b.Run("warm_stats_new", func(b *testing.B) {
		loopCPU(b, func() {
			resp := s.runOp("bench", serveOps["stats"], []string{"--view", "new"})
			if !resp.OK {
				b.Fatal(resp.Error)
			}
			s.write(resp)
		})
	})
	// Kept Blends (jobsblends.go): after the first list, a warm request should
	// compute none.
	b.Logf("kept Blends: %d asked for, %d computed (the first list's included)",
		res.blends.lookups.Load(), res.blends.misses.Load())
	// The kept read (jobsreadkeep.go): after the first list or two, a warm
	// request should miss none.
	r := &res.reads
	b.Logf("kept read, hits/misses: facts %d/%d, learn %d/%d, manual readings %d/%d",
		r.factsHits.Load(), r.factsMisses.Load(), r.learnHits.Load(), r.learnMisses.Load(),
		r.manualHits.Load(), r.manualMisses.Load())
}

// askFind is one serve find of page, checked to answer and to match a job
// exactly when want says it should (a benchmark of a find that silently
// stopped matching would time the cheap path).
func askFind(b *testing.B, s *jobsServer, page string, want bool) jobFindJSON {
	b.Helper()
	resp := s.runOp("bench", serveOps["find"], []string{"--url", page})
	if !resp.OK {
		b.Fatalf("%+v", resp.Error)
	}
	var out jobFindJSON
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		b.Fatal(err)
	}
	if (out.Job != nil) != want {
		b.Fatalf("find: job %v, want a job: %v", out.Job != nil, want)
	}
	s.write(resp)
	return out
}

// BenchmarkServeFind is a warm `vani jobs serve` find (the request path:
// advance, the kept find view, the row's company read whole, its insight) on
// a synthetic ledger of scaleBenchN postings, for a page one posting claims
// and one no posting does. The find view is built by the first find, outside
// the timed loop.
//
//	VANI_NO_KEYCHAIN=1 go -C <repo> test -run '^$' -bench BenchmarkServeFind -benchmem -count=5 ./cmd/vani/
func BenchmarkServeFind(b *testing.B) {
	snap := scaleSnapshot(scaleBenchN)
	e := scaleState(b, snap)
	res, err := e.openJobsResident()
	if err != nil {
		b.Fatal(err)
	}
	defer res.Close()
	s := newJobsServer(e, res, io.Discard)
	matched := snap.Records[scaleBenchN/2].Posting.URL
	askFind(b, s, matched, true)
	for _, c := range []struct {
		name, page string
		want       bool
	}{{"matched", matched, true}, {"unmatched", "https://nothing.example/jobs/1", false}} {
		b.Run(c.name, func(b *testing.B) {
			loopCPU(b, func() { askFind(b, s, c.page, c.want) })
		})
	}
	if res.findBuilds != 1 {
		b.Fatalf("%d find views built over an unchanged ledger, want 1", res.findBuilds)
	}
}

// BenchmarkLiveServeFind is serve find on a real state dir: the resident
// opened (from the jobs checkpoint), its first find (which builds the find
// view), then warm finds alternating the pages VANI_BENCH_FIND_URLS names (one
// per line; the first must match a posting, the second must not), alone and
// from three callers at once, with wall time per find (min, median, max), the
// matched company's record count (what a matched find reads whole), the live
// heap after a collection and the process's peak RSS. The heap limit is set
// as serve sets it. It reads the state as `jobs serve` does, and the
// resident may save the jobs checkpoint as serve does; point it at a copy of
// the state. Skipped unless VANI_BENCH_STATE and VANI_BENCH_FIND_URLS are set:
//
//	VANI_NO_KEYCHAIN=1 VANI_BENCH_STATE=<state copy> VANI_BENCH_CONFIG=<config.json> VANI_BENCH_FIND_URLS=$'<matched>\n<unmatched>' \
//	  go -C <repo> test -run '^$' -bench BenchmarkLiveServeFind -benchtime=1x ./cmd/vani/
func BenchmarkLiveServeFind(b *testing.B) {
	state, urls := os.Getenv("VANI_BENCH_STATE"), strings.Fields(os.Getenv("VANI_BENCH_FIND_URLS"))
	if state == "" || len(urls) < 2 {
		b.Skip("VANI_BENCH_STATE or VANI_BENCH_FIND_URLS (two pages) is not set")
	}
	e := &env{stateDir: state, configPath: os.Getenv("VANI_BENCH_CONFIG"), stdout: io.Discard, stderr: os.Stderr}
	pages := []struct {
		page string
		want bool
	}{{urls[0], true}, {urls[1], false}}
	for b.Loop() {
		t0 := time.Now()
		res, err := e.openJobsResident()
		if err != nil {
			b.Fatal(err)
		}
		opened := time.Since(t0)
		s := newJobsServer(e, res, io.Discard)
		s.limit = serveLimitFunc(os.Getenv)
		t1 := time.Now()
		got := askFind(b, s, pages[0].page, pages[0].want)
		first := time.Since(t1)
		s.limitAfter("find") // as compute does once a find has answered
		res.mu.Lock()
		rows := len(res.finds.ix.company[companyKey(got.Job.Company)])
		res.mu.Unlock()
		b.Logf("open %s, first find (builds the find view) %s; %d records; the matched company has %d",
			opened.Round(time.Millisecond), first.Round(time.Millisecond), got.Records, rows)
		// What a rebuild of the find view costs, in its two parts (min of 3).
		var snapD, ixD []time.Duration
		for range 3 {
			res.mu.Lock()
			t := time.Now()
			snap := res.rd.Snapshot()
			snapD = append(snapD, time.Since(t))
			t = time.Now()
			newLinkIndex(snap.Records)
			ixD = append(ixD, time.Since(t))
			res.mu.Unlock()
		}
		b.Logf("find view rebuild: snapshot %s, link index %s", spread(snapD), spread(ixD))

		const n = 20
		var alone, hit, miss []time.Duration
		for i := range n {
			p := pages[i%2]
			t := time.Now()
			askFind(b, s, p.page, p.want)
			d := time.Since(t)
			alone = append(alone, d)
			if p.want {
				hit = append(hit, d)
			} else {
				miss = append(miss, d)
			}
		}
		b.Logf("warm, one caller, %d finds alternating: %s; matched %s; unmatched %s", n, spread(alone), spread(hit), spread(miss))

		var mu sync.Mutex
		var together []time.Duration
		var wg sync.WaitGroup
		for c := range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range n {
					p := pages[(i+c)%2]
					t := time.Now()
					askFind(b, s, p.page, p.want)
					d := time.Since(t)
					mu.Lock()
					together = append(together, d)
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		b.Logf("warm, three callers, %d finds: %s", len(together), spread(together))

		// A find that pays for a changed ledger: the view rebuilt first (the
		// generation bumped by hand: an append's fold costs little more, and
		// a find pays it at most once per findRefreshAfter).
		var rebuilt []time.Duration
		for range 5 {
			res.mu.Lock()
			res.gen++
			res.readGen = res.gen // as after a view's read: the next find refreshes first
			res.mu.Unlock()
			t := time.Now()
			askFind(b, s, pages[0].page, pages[0].want)
			rebuilt = append(rebuilt, time.Since(t))
		}
		b.Logf("a matched find that rebuilds the find view: %s", spread(rebuilt))
		// The same with three callers: two wait on the one rebuilding.
		var queued []time.Duration
		for range 5 {
			res.mu.Lock()
			res.gen++
			res.readGen = res.gen // as after a view's read: the next find refreshes first
			res.mu.Unlock()
			var wg sync.WaitGroup
			for range 3 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					t := time.Now()
					askFind(b, s, pages[0].page, pages[0].want)
					d := time.Since(t)
					mu.Lock()
					queued = append(queued, d)
					mu.Unlock()
				}()
			}
			wg.Wait()
		}
		b.Logf("three callers at once on a rebuild: %s", spread(queued))
		benchKBProfile(b, e)
		var ru syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
			b.Fatal(err)
		}
		runtime.GC()
		live := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
		metrics.Read(live)
		b.Logf("find views built %d; live heap after GC %d MiB; heap limit %d MiB; peak RSS %d MiB (ru_maxrss); facts store %d postings (%s), config read %d times",
			res.findBuilds, live[0].Value.Uint64()>>20, debug.SetMemoryLimit(-1)>>20, maxRSSBytes(ru)>>20, res.store.Len(), res.store.Info(), res.configReads)
		res.Close()
	}
}

// benchKBProfile logs what each input of the knowledge-base profile a matched
// find builds (semanticProfile, through eligibleBank) costs on the bench's
// config, wall time, min/median/max of three: the bank's parse, the
// selections', and rkb's claims (a subprocess over the code root).
func benchKBProfile(b *testing.B, e *env) {
	cfg, err := e.loadConfig()
	if err != nil || cfg.KB.Bank == "" || cfg.KB.RKB == "" {
		b.Logf("knowledge-base profile not measured: config %v, kb.bank %q, kb.rkb %q", err, cfg.KB.Bank, cfg.KB.RKB)
		return
	}
	var bank, sels, claims []time.Duration
	for range 3 {
		t := time.Now()
		if _, err := kbsync.Load(cfg.KB.Bank); err != nil {
			b.Fatal(err)
		}
		bank = append(bank, time.Since(t))
		t = time.Now()
		if _, err := kbsync.LoadSelections(cfg.KB.Selections); err != nil {
			b.Fatal(err)
		}
		sels = append(sels, time.Since(t))
		ctx, cancel := boundedKBContext()
		t = time.Now()
		_, err := kbsync.RKB{Binary: cfg.KB.RKB, CodeRoot: cfg.KB.CodeRoot, Runner: rkbRunner}.Claims(ctx)
		claims = append(claims, time.Since(t))
		cancel()
		if err != nil {
			b.Fatal(err)
		}
	}
	b.Logf("knowledge-base profile inputs: bank parse %s; selections %s; rkb claims %s", spread(bank), spread(sels), spread(claims))
}

// BenchmarkLiveServeFindGrowing is warm serve finds on a state copy whose
// ledger grows under them, as the daemon's appends grow the live one: a
// synthetic posting appended every 100 ms, after 9 MiB of them appended
// first, so the first find past the bound folds them and saves the jobs
// checkpoint (jobsCheckpointAfter). It writes to the state's ledger, so it
// runs only on a copy: with VANI_BENCH_APPEND=1, and an events file that is
// a regular file outside the app's state.
func BenchmarkLiveServeFindGrowing(b *testing.B) {
	state, urls := os.Getenv("VANI_BENCH_STATE"), strings.Fields(os.Getenv("VANI_BENCH_FIND_URLS"))
	if os.Getenv("VANI_BENCH_APPEND") != "1" || state == "" || len(urls) == 0 {
		b.Skip("VANI_BENCH_APPEND=1, VANI_BENCH_STATE (a copy) and VANI_BENCH_FIND_URLS are not all set")
	}
	dir := filepath.Join(state, "ledger")
	events := filepath.Join(dir, "events.jsonl")
	for _, p := range []string{dir, events} {
		fi, err := os.Lstat(p)
		if err != nil {
			b.Fatal(err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			b.Fatalf("%s is a symlink: this bench appends to the ledger, so it runs only on a copy", p)
		}
	}
	if real, err := filepath.EvalSymlinks(events); err != nil || strings.Contains(real, filepath.Join("Application Support", "Vani")) {
		b.Fatalf("%s resolves to %q (%v): not a copy", events, real, err)
	}
	ckpt := filepath.Join(state, "readmodel", "ledger.ckpt")
	e := &env{stateDir: state, configPath: os.Getenv("VANI_BENCH_CONFIG"), stdout: io.Discard, stderr: os.Stderr}
	desc := strings.Repeat("Synthetic posting text for the growth bench, nothing more. ", 35)
	for b.Loop() {
		res, err := e.openJobsResident()
		if err != nil {
			b.Fatal(err)
		}
		s := newJobsServer(e, res, io.Discard)
		askFind(b, s, urls[0], true)
		s.limitAfter("find")
		l, err := ledger.Open(dir)
		if err != nil {
			b.Fatal(err)
		}
		var n atomic.Int64
		add := func() {
			i := n.Add(1)
			c := findCase{key: fmt.Sprintf("gh:benchgrow:%d", i), company: "BenchGrow", url: fmt.Sprintf("https://boards.greenhouse.io/benchgrow/jobs/%d", i), desc: desc}
			if err := l.Append(context.Background(), findFixtureEvent(c, time.Now())); err != nil {
				b.Error(err)
			}
		}
		for w := 0; w < 9<<20; w += len(desc) + 300 {
			add()
		}
		before, err := os.Stat(ckpt)
		if err != nil {
			b.Fatal(err)
		}
		stop := make(chan struct{})
		var writer sync.WaitGroup
		writer.Add(1)
		go func() {
			defer writer.Done()
			tick := time.NewTicker(100 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-stop:
					return
				case <-tick.C:
					add()
				}
			}
		}()
		// paced asks the matched page every gap, for the given number of finds
		// per caller (flags: more find flags, as --fresh).
		paced := func(callers, finds int, gap time.Duration, flags ...string) []time.Duration {
			var mu sync.Mutex
			var ds []time.Duration
			var wg sync.WaitGroup
			for range callers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for range finds {
						t := time.Now()
						if r := s.runOp("b", serveOps["find"], append([]string{"--url", urls[0]}, flags...)); !r.OK {
							b.Errorf("find %v: %+v", flags, r.Error)
						}
						d := time.Since(t)
						mu.Lock()
						ds = append(ds, d)
						mu.Unlock()
						time.Sleep(gap - min(d, gap))
					}
				}()
			}
			wg.Wait()
			return ds
		}
		res.mu.Lock()
		builds0, refreshes0 := res.findBuilds, res.refreshes
		res.mu.Unlock()
		// The view is older than findRefreshAfter by now: the first find
		// starts the refresh that folds the 9 MiB (and saves the checkpoint).
		catchUp := paced(1, 5, time.Second)
		settleRefresh := func() {
			res.mu.Lock()
			f := res.refresh
			res.mu.Unlock()
			if f != nil {
				<-f.done
			}
		}
		settleRefresh()
		after, err := os.Stat(ckpt)
		if err != nil {
			b.Fatal(err)
		}
		const slow = findRefreshAfter + time.Second
		one := paced(1, 25, time.Second)
		three := paced(3, 8, time.Second)
		oneSlow := paced(1, 6, slow)
		threeSlow := paced(3, 6, slow)
		fresh := paced(1, 5, time.Second, "--fresh")
		close(stop)
		writer.Wait()
		settleRefresh()
		over := 0
		for _, d := range slices.Concat(one, three, oneSlow, threeSlow) {
			if d > time.Second {
				over++
			}
		}
		res.mu.Lock()
		builds, refreshes := res.findBuilds-builds0, res.refreshes-refreshes0
		res.mu.Unlock()
		b.Logf("catching up on 9 MiB appended, a find a second (the checkpoint saved meanwhile: %t): %s", !after.ModTime().Equal(before.ModTime()), spread(catchUp))
		b.Logf("warm, a posting appended every 100 ms: a find a second: one caller %s; three callers %s", spread(one), spread(three))
		b.Logf("warm, a posting appended every 100 ms: a find every %s: one caller %s; three callers %s", slow, spread(oneSlow), spread(threeSlow))
		b.Logf("--fresh, a find a second: %s", spread(fresh))
		b.Logf("%d warm plain finds over 1 s of %d; %d postings appended; %d refreshes, %d find views built", over, len(one)+len(three)+len(oneSlow)+len(threeSlow), n.Load(), refreshes, builds)
		l.Close()
		res.Close()
	}
}

// spread is "min/median/max" of ds.
func spread(ds []time.Duration) string {
	if len(ds) == 0 {
		return "none"
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	r := func(d time.Duration) string {
		if d < 10*time.Millisecond {
			return d.Round(time.Microsecond).String() // an unmatched find takes well under one
		}
		return d.Round(time.Millisecond).String()
	}
	return r(s[0]) + "/" + r(s[len(s)/2]) + "/" + r(s[len(s)-1]) + " (min/median/max, n=" + strconv.Itoa(len(s)) + ")"
}

// appendTailBytes appends at least minBytes of synthetic ledger events to
// stateDir/ledger/events.jsonl without per-line fsync.
func appendTailBytes(tb testing.TB, stateDir string, startIdx int, minBytes int64) int {
	tb.Helper()
	eventsPath := filepath.Join(stateDir, "ledger", "events.jsonl")
	f, err := os.OpenFile(eventsPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()
	w := bufio.NewWriterSize(f, 256<<10)
	desc := strings.Repeat("Synthetic tail posting text for the 8 MiB fold benchmark. ", 100)
	var written int64
	idx := startIdx
	for written < minBytes {
		k := posting.Key(fmt.Sprintf("gh:tail:%06d", idx))
		p := posting.Posting{
			Key:         k,
			Company:     "TailCo",
			Title:       "Systems Engineer",
			Description: desc,
			URL:         fmt.Sprintf("https://boards.greenhouse.io/tail/jobs/%06d", idx),
		}
		line, err := json.Marshal(ledger.Event{
			V:           ledger.SchemaVersion,
			At:          jobsT0,
			Key:         k,
			Status:      posting.Dropped, // out of text scope so list measures fold+checkpoint, not fact derivation
			Posting:     &p,
			Annotations: map[string]string{"triage.role_fit": "partial_fit"},
		})
		if err != nil {
			tb.Fatal(err)
		}
		line = append(line, '\n')
		n, err := w.Write(line)
		if err != nil {
			tb.Fatal(err)
		}
		written += int64(n)
		idx++
	}
	if err := w.Flush(); err != nil {
		tb.Fatal(err)
	}
	return idx
}

// BenchmarkServeTailFold8MiB measures list and concurrent find latency in
// `vani jobs serve` across an 8+ MiB append to events.jsonl (past
// jobsCheckpointAfter). Before deferring checkpoints and splitting
// jobsResident.mu, Advance wrote the checkpoint inline under jobsResident.mu,
// stalling both list and concurrent stale-while-revalidate find requests.
//
//	VANI_NO_KEYCHAIN=1 go -C <repo> test -run '^$' -bench BenchmarkServeTailFold8MiB -benchtime=5x ./cmd/vani/
func BenchmarkServeTailFold8MiB(b *testing.B) {
	b.Run("list_8MiB_fold", func(b *testing.B) {
		snap := scaleSnapshot(scaleBenchN)
		e := scaleState(b, snap)
		res, err := e.openJobsResident()
		if err != nil {
			b.Fatal(err)
		}
		defer res.Close()
		s := newJobsServer(e, res, io.Discard)
		if r := s.runOp("warm", serveOps["list"], []string{"--view", "new"}); !r.OK {
			b.Fatal(r.Error)
		}
		idx := 0
		var ds []time.Duration
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			idx = appendTailBytes(b, e.stateDir, idx, jobsCheckpointAfter+(1<<20))
			b.StartTimer()
			t0 := time.Now()
			r := s.runOp("bench", serveOps["list"], []string{"--view", "new"})
			d := time.Since(t0)
			if !r.OK {
				b.Fatal(r.Error)
			}
			ds = append(ds, d)
		}
		b.StopTimer()
		b.Logf("list across 8+ MiB fold: %s", spread(ds))
	})

	b.Run("find_during_8MiB_fold", func(b *testing.B) {
		snap := scaleSnapshot(scaleBenchN)
		e := scaleState(b, snap)
		res, err := e.openJobsResident()
		if err != nil {
			b.Fatal(err)
		}
		defer res.Close()
		s := newJobsServer(e, res, io.Discard)
		idx := 0
		var findDs []time.Duration
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			// Ensure the find view is caught up with readGen so the timed find
			// takes the stale-while-revalidate fast path while res.read() advances.
			askFind(b, s, "https://nothing.example/jobs/1", false)
			idx = appendTailBytes(b, e.stateDir, idx, jobsCheckpointAfter+(1<<20))
			done := make(chan error, 1)
			go func() {
				_, _, err := res.read()
				done <- err
			}()
			// Give res.read() a brief moment to enter Advance before firing find.
			time.Sleep(5 * time.Millisecond)
			b.StartTimer()
			t0 := time.Now()
			askFind(b, s, "https://nothing.example/jobs/1", false)
			d := time.Since(t0)
			b.StopTimer()
			if err := <-done; err != nil {
				b.Fatal(err)
			}
			findDs = append(findDs, d)
		}
		b.Logf("stale-while-revalidate find during 8+ MiB fold: %s", spread(findDs))
	})
}
