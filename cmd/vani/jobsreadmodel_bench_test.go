package main

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobfacts"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Phase 0 of docs/JOBS_READ_MODEL_PLAN.md: what each piece of one `jobs list`
// costs on a real ledger, so the plan's per-request budget is measured, not
// assumed. It reads a state dir read-only (the same lock-free ReadSnapshot
// `jobs list` uses) and prints timings only, never a posting or a mark.
//
// It is skipped unless VANI_BENCH_STATE names a state dir (and, for the
// config-dependent parts, VANI_BENCH_CONFIG a config file):
//
//	VANI_NO_KEYCHAIN=1 VANI_BENCH_STATE=<state> VANI_BENCH_CONFIG=<config.json> \
//	  go -C <repo> test -run '^$' -bench BenchmarkLiveReadModel -benchmem -benchtime=3x -count=3 ./cmd/vani/

type liveFixture struct {
	e      *env
	cfg    config.Config
	cfgErr error
	snap   ledger.Snapshot
	m      map[posting.Key]marks.Entry
	full   *insight // newInsight as `jobs list` builds it
	err    error
}

var (
	liveOnce sync.Once
	live     liveFixture
)

func loadLive(b *testing.B) *liveFixture {
	b.Helper()
	state := os.Getenv("VANI_BENCH_STATE")
	if state == "" {
		b.Skip("VANI_BENCH_STATE is not set")
	}
	liveOnce.Do(func() {
		e := &env{stateDir: state, configPath: os.Getenv("VANI_BENCH_CONFIG"), stdout: os.Stderr, stderr: os.Stderr}
		live.e = e
		live.cfg, live.cfgErr = e.loadConfig()
		live.snap, live.m, live.err = e.jobsState()
		if live.err != nil {
			return
		}
		live.full, live.err = newInsightFor(live.cfg, live.cfgErr, state, jobinsight.DefaultScoreHalfLifeDays, live.snap, live.m)
	})
	if live.err != nil {
		b.Fatal(live.err)
	}
	if live.cfgErr != nil {
		b.Logf("config not read (%v): config-dependent parts run without it", live.cfgErr)
	}
	return &live
}

func BenchmarkLiveReadModel(b *testing.B) {
	f := loadLive(b)
	hl := jobinsight.DefaultScoreHalfLifeDays
	inView := 0
	for _, r := range f.snap.Records {
		if jobview.InView("all", r, f.m[r.Key].Mark) {
			inView++
		}
	}
	b.Logf("records %d, in view all %d, marks %d", len(f.snap.Records), inView, len(f.m))

	// Today's costs, which the plan removes or caches.
	b.Run("fold_ReadSnapshot+marks+exclude", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := f.e.jobsState(); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("insight_full", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := newInsightFor(f.cfg, f.cfgErr, f.e.stateDir, hl, f.snap, f.m); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("learn_tokenize_only", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			in := &insight{vocab: f.full.vocab}
			in.learn(f.snap, f.m, "")
		}
	})

	// What stays per request in a resident serve.
	b.Run("insight_without_learn", func(b *testing.B) {
		// Every newInsight step except tokenising: rank context, company
		// history, semantic, kbmatch, resumes, manual readings, logos. serve
		// would cache the file-backed ones, so this is an upper bound.
		b.ReportAllocs()
		for b.Loop() {
			if _, err := newInsightScoped(f.cfg, f.cfgErr, f.e.stateDir, hl, f.snap, f.m, "\x00no company"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("boilerplate_from_cached_hits", func(b *testing.B) {
		var companies []string
		var all [][]jobinsight.Hit
		for _, r := range f.snap.Records {
			if h, ok := f.full.hits[r.Key]; ok {
				companies, all = append(companies, r.Posting.Company), append(all, h)
			}
		}
		b.ReportAllocs()
		for b.Loop() {
			jobinsight.Boilerplate(companies, all)
		}
	})
	b.Run("rank_context", func(b *testing.B) {
		marked := make(map[posting.Key]marks.Mark, len(f.m))
		for k, e := range f.m {
			marked[k] = e.Mark
		}
		b.ReportAllocs()
		for b.Loop() {
			jobinsight.NewRankContext(f.snap.Records, marked, f.full.now)
		}
	})
	b.Run("same_company", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			newSameCompany(f.cfg, f.cfgErr, f.snap, f.m, f.full.now)
		}
	})
	for _, c := range []struct{ view, sort string }{{"new", "default"}, {"all", "default"}, {"all", "company"}} {
		b.Run("buildlist_"+c.view+"_"+c.sort, func(b *testing.B) {
			o := jobview.Opts{View: c.view, Sort: c.sort, HalfLife: hl}
			b.ReportAllocs()
			for b.Loop() {
				jobview.BuildList(f.snap, f.m, &o, f.full, f.full.info, listKeywords, defaultJobsLimit)
			}
		})
	}
	b.Run("json_encode_list_new", func(b *testing.B) {
		o := jobview.Opts{View: "new", Sort: "default", HalfLife: hl}
		l := jobview.BuildList(f.snap, f.m, &o, f.full, f.full.info, listKeywords, defaultJobsLimit)
		b.ReportAllocs()
		for b.Loop() {
			if _, err := json.Marshal(l); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("marks_read", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := marks.Read(marks.Dir(f.e.stateDir)); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("config_load", func(b *testing.B) {
		if f.cfgErr != nil {
			b.Skip("no config")
		}
		b.ReportAllocs()
		for b.Loop() {
			if _, err := f.e.loadConfig(); err != nil {
				b.Fatal(err)
			}
		}
	})

	// Phase 3's question: is opening the stored facts (one gob decode of every
	// in-scope posting's hits, hashes and pay) clearly cheaper than what it
	// replaces, the reading back of every description (Hydrate) and its
	// tokenising (learn)?
	b.Run("reader_snapshot_only", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			rd, err := ledger.OpenReader(filepath.Join(f.e.stateDir, "ledger"), f.e.jobsReaderOptions())
			if err != nil {
				b.Fatal(err)
			}
			rd.Snapshot()
			rd.Close()
		}
	})
	b.Run("reader_snapshot_hydrate_text_scope", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			rd, err := ledger.OpenReader(filepath.Join(f.e.stateDir, "ledger"), f.e.jobsReaderOptions())
			if err != nil {
				b.Fatal(err)
			}
			snap := rd.Snapshot()
			if err := rd.Hydrate(snap.Records, jobsTextScope(f.m)); err != nil {
				b.Fatal(err)
			}
			rd.Close()
		}
	})
	b.Run("facts_open", func(b *testing.B) {
		rd, err := ledger.OpenReader(filepath.Join(f.e.stateDir, "ledger"), ledger.ReaderOptions{})
		if err != nil {
			b.Fatal(err)
		}
		v := f.full.vocab
		path := filepath.Join(b.TempDir(), "facts")
		ver := jobfacts.Version(v)
		s := jobfacts.Open(path, ver)
		keep := jobsTextScope(f.m)
		for _, r := range f.snap.Records {
			fp, ok := rd.BodyFP(r.Key)
			if !ok || r.BodyEvicted || !keep(r) {
				continue
			}
			s.Put(r.Key, jobfacts.InputOf(r.Posting, fp), jobfacts.Derive(v, r.Posting))
		}
		rd.Close()
		if err := s.Save(); err != nil {
			b.Fatal(err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		for b.Loop() {
			if got := jobfacts.Open(path, ver); got.Info() != "loaded" {
				b.Fatal(got.Info())
			}
		}
		// After the loop: b.Loop resets the timer, which clears reported metrics.
		b.ReportMetric(float64(fi.Size())/(1<<20), "MiB")
		b.ReportMetric(float64(s.Len()), "postings")
	})

	// A checkpoint candidate: the lean records (descriptions left in the log),
	// gob-encoded. Decode time is the cold-start load; strings are not interned.
	b.Run("checkpoint_gob_decode_lean", func(b *testing.B) {
		lean := make([]ledger.Record, len(f.snap.Records))
		copy(lean, f.snap.Records)
		for i := range lean {
			lean[i].Posting.Description = ""
		}
		var buf bytes.Buffer
		if err := gob.NewEncoder(&buf).Encode(lean); err != nil {
			b.Fatal(err)
		}
		raw := buf.Bytes()
		b.ReportAllocs()
		for b.Loop() {
			var out []ledger.Record
			if err := gob.NewDecoder(bytes.NewReader(raw)).Decode(&out); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(len(raw))/(1<<20), "MiB") // after the loop, which clears metrics
	})
}

// BenchmarkScopedReadCheckpointVsFull compares uncheckpointed
// ledger.ReadSnapshotScoped against checkpointed
// ledger.ReadSnapshotScopedWithOptions on a fixed synthetic ledger fixture
// (2,000 checkpointed postings with ~8 KiB descriptions plus 10 newly appended
// tail postings). It reports wall latency, allocations, and folded bytes per op.
func BenchmarkScopedReadCheckpointVsFull(b *testing.B) {
	const (
		baseN = 2000
		tailN = 10
	)
	state := b.TempDir()
	dir := filepath.Join(state, "ledger")
	l, err := ledger.Open(dir)
	if err != nil {
		b.Fatal(err)
	}
	desc := strings.Repeat("Distributed systems and Go backend engineering role. ", 160) // ~8 KiB
	appendRange := func(start, count int) posting.Key {
		var last posting.Key
		for i := start; i < start+count; i++ {
			k := posting.Key(fmt.Sprintf("gh:co%02d:%05d", i%40, i))
			p := posting.Posting{
				Key:         k,
				ATS:         posting.Greenhouse,
				Company:     fmt.Sprintf("Company %02d", i%40),
				Title:       fmt.Sprintf("Software Engineer %d", i),
				URL:         fmt.Sprintf("https://boards.greenhouse.io/co%02d/jobs/%d", i%40, i),
				Location:    "Remote - US",
				Description: desc,
			}
			if err := l.Append(context.Background(), ledger.Event{
				V: 1, At: jobsT0.Add(time.Duration(i) * time.Second), Key: k, Status: posting.Live, Posting: &p,
			}); err != nil {
				b.Fatal(err)
			}
			last = k
		}
		return last
	}
	appendRange(1, baseN)
	evPath := filepath.Join(dir, "events.jsonl")
	baseStat, err := os.Stat(evPath)
	if err != nil {
		b.Fatal(err)
	}
	ckpt := filepath.Join(state, "readmodel", "ledger.ckpt")
	r, err := ledger.OpenReader(dir, ledger.ReaderOptions{Checkpoint: ckpt, SaveAfter: 1})
	if err != nil {
		b.Fatal(err)
	}
	if err := r.Close(); err != nil {
		b.Fatal(err)
	}
	tailKey := appendRange(baseN+1, tailN)
	if err := l.Close(); err != nil {
		b.Fatal(err)
	}
	endStat, err := os.Stat(evPath)
	if err != nil {
		b.Fatal(err)
	}
	fullBytes := float64(endStat.Size())
	tailBytes := float64(endStat.Size() - baseStat.Size())
	ckptOpts := ledger.ReaderOptions{Checkpoint: ckpt, SaveAfter: 0}
	oneScope := rowScope(func(ledger.Snapshot) (posting.Key, bool) { return tailKey, true })

	b.Run("status_nil_scope/uncheckpointed", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := ledger.ReadSnapshotScoped(dir, nil); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(fullBytes, "folded_B/op")
	})
	b.Run("status_nil_scope/checkpointed", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := ledger.ReadSnapshotScopedWithOptions(dir, ckptOpts, nil); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(tailBytes, "folded_B/op")
	})
	b.Run("row_scope/uncheckpointed", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := ledger.ReadSnapshotScoped(dir, oneScope); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(fullBytes, "folded_B/op")
	})
	b.Run("row_scope/checkpointed", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := ledger.ReadSnapshotScopedWithOptions(dir, ckptOpts, oneScope); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(tailBytes, "folded_B/op")
	})
}
