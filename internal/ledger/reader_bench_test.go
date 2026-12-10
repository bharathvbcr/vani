package ledger

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// appendSynthEvents appends n synthetic postings (each ~4.3 KB) to dir/events.jsonl
// starting from index startIdx.
func appendSynthEvents(tb testing.TB, dir string, startIdx, n int) int64 {
	tb.Helper()
	f, err := os.OpenFile(filepath.Join(dir, eventsName), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		tb.Fatal(err)
	}
	w := bufio.NewWriterSize(f, 256<<10)
	at := time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	desc := fmt.Sprintf("%0*d", 4000, 0)
	var written int64
	for j := range n {
		i := startIdx + j
		key, err := posting.GreenhouseKey(fmt.Sprintf("co%03d", i%40), fmt.Sprint(i))
		if err != nil {
			tb.Fatal(err)
		}
		p := posting.Posting{
			Key: key, ATS: posting.Greenhouse, Company: fmt.Sprintf("Company %03d", i%40),
			Title: fmt.Sprintf("Engineer %d", i), Location: "Remote",
			URL: "https://example.test/" + string(key), Description: desc, SeenAt: at,
		}
		e := Event{
			V: SchemaVersion, At: at, Key: key, Status: posting.Triaged, Posting: &p,
			Annotations: map[string]string{"triage.fit": "yes", "score.total": "70", "triage.role_fit": "partial_fit"},
		}
		line, err := json.Marshal(e)
		if err != nil {
			tb.Fatal(err)
		}
		line = append(line, '\n')
		nw, err := w.Write(line)
		if err != nil {
			tb.Fatal(err)
		}
		written += int64(nw)
	}
	if err := w.Flush(); err != nil {
		tb.Fatal(err)
	}
	if err := f.Close(); err != nil {
		tb.Fatal(err)
	}
	return written
}

// BenchmarkReaderConcurrentReadDuringFoldAndCheckpoint measures concurrent
// read latency (Body and BodyFP) while Advance folds an 8+ MiB tail and
// triggers a checkpoint save on a 30k-record ledger.
func BenchmarkReaderConcurrentReadDuringFoldAndCheckpoint(b *testing.B) {
	const baseN = 30_000
	const tailN = 2_000 // ~8.6 MiB of JSONL events

	var maxReadNS, p99ReadNS, advanceNS int64
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		stateDir := b.TempDir()
		ledgerDir := filepath.Join(stateDir, "ledger")
		if err := os.MkdirAll(ledgerDir, 0o700); err != nil {
			b.Fatal(err)
		}
		// Build base ledger in ledgerDir.
		tmpDir := benchOpenDir(b, baseN)
		if err := os.Rename(filepath.Join(tmpDir, eventsName), filepath.Join(ledgerDir, eventsName)); err != nil {
			b.Fatal(err)
		}
		ckpt := filepath.Join(stateDir, "readmodel", "ledger.ckpt")
		r, err := OpenReader(ledgerDir, ReaderOptions{Checkpoint: ckpt, SaveAfter: 8 << 20})
		if err != nil {
			b.Fatal(err)
		}
		snap := r.Snapshot()
		probeKey := snap.Records[0].Key

		// Append >8 MiB of events so Advance crosses SaveAfter.
		written := appendSynthEvents(b, ledgerDir, baseN, tailN)
		if written < 8<<20 {
			b.Fatalf("appended only %d bytes, want >= 8 MiB", written)
		}

		var stop atomic.Bool
		var lats []int64
		var latMu sync.Mutex
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				t0 := time.Now()
				if _, err := r.Body(probeKey); err != nil {
					b.Errorf("Body: %v", err)
					return
				}
				if _, ok := r.BodyFP(probeKey); !ok {
					b.Errorf("BodyFP missing for %s", probeKey)
					return
				}
				dt := time.Since(t0).Nanoseconds()
				latMu.Lock()
				lats = append(lats, dt)
				latMu.Unlock()
			}
		}()

		// Give reader goroutine a moment to start polling.
		time.Sleep(2 * time.Millisecond)

		b.StartTimer()
		tAdv := time.Now()
		changed, err := r.Advance()
		advanceNS += time.Since(tAdv).Nanoseconds()
		b.StopTimer()

		stop.Store(true)
		wg.Wait()
		r.Close()

		if err != nil || !changed {
			b.Fatalf("Advance: changed=%v err=%v", changed, err)
		}
		if len(lats) == 0 {
			b.Fatal("no concurrent reads completed during Advance")
		}
		slices.Sort(lats)
		maxReadNS += lats[len(lats)-1]
		p99ReadNS += lats[int(float64(len(lats)-1)*0.99)]
	}
	b.ReportMetric(float64(maxReadNS)/float64(b.N)/1e6, "max-read-ms")
	b.ReportMetric(float64(p99ReadNS)/float64(b.N)/1e6, "p99-read-ms")
	b.ReportMetric(float64(advanceNS)/float64(b.N)/1e6, "advance-ms")
}

// BenchmarkReaderTailAdvanceMemory60k measures retained heap across repeated
// small tail advances on a 60,000-record ledger to verify copy-on-write
// structural sharing avoids full map cloning and RSS doubling.
func BenchmarkReaderTailAdvanceMemory60k(b *testing.B) {
	const baseN = 60_000
	const rounds = 20
	const perRound = 25

	dir := benchOpenDir(b, baseN)
	r, err := OpenReader(dir, ReaderOptions{})
	if err != nil {
		b.Fatal(err)
	}
	defer r.Close()
	snap := r.Snapshot()
	if len(snap.Records) != baseN {
		b.Fatalf("got %d records, want %d", len(snap.Records), baseN)
	}
	probeKey := snap.Records[0].Key

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	b.ResetTimer()
	b.ReportAllocs()
	nextIdx := baseN
	for i := 0; i < b.N; i++ {
		for range rounds {
			b.StopTimer()
			appendSynthEvents(b, dir, nextIdx, perRound)
			nextIdx += perRound
			b.StartTimer()
			if _, err := r.Advance(); err != nil {
				b.Fatal(err)
			}
			if _, err := r.Body(probeKey); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.StopTimer()

	runtime.GC()
	runtime.ReadMemStats(&after)
	b.ReportMetric(float64(before.HeapInuse)/(1<<20), "heap-before-MiB")
	b.ReportMetric(float64(after.HeapInuse)/(1<<20), "heap-after-MiB")
	b.ReportMetric(float64(int64(after.HeapInuse)-int64(before.HeapInuse))/(1<<20), "heap-delta-MiB")
	runtime.KeepAlive(r)
}
