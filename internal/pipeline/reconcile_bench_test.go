package pipeline

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// benchLedger writes a ledger of boards*perBoard Greenhouse postings, each
// with a page-sized description and a few annotations, straight to
// events.jsonl (appending through File would fsync every line), and opens it.
func benchLedger(tb testing.TB, boards, perBoard int) (*ledger.File, []sources.Board, [][]posting.Posting) {
	tb.Helper()
	dir := tb.TempDir()
	f, err := os.Create(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		tb.Fatal(err)
	}
	w := bufio.NewWriter(f)
	at := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	desc := fmt.Sprintf("%0*d", 4000, 0)
	bs := make([]sources.Board, boards)
	listed := make([][]posting.Posting, boards)
	for b := range boards {
		bs[b] = sources.Board{ATS: posting.Greenhouse, Token: fmt.Sprintf("co%03d", b), Company: fmt.Sprintf("Company %03d", b)}
		for i := range perBoard {
			key, err := posting.GreenhouseKey(bs[b].Token, fmt.Sprint(i))
			if err != nil {
				tb.Fatal(err)
			}
			p := posting.Posting{Key: key, ATS: posting.Greenhouse, Company: bs[b].Company, Title: fmt.Sprintf("Engineer %d", i),
				Location: "Remote", URL: "https://example.test/" + string(key), Description: desc, SeenAt: at}
			e := ledger.Event{V: ledger.SchemaVersion, At: at, Key: key, Status: posting.Triaged, Posting: &p,
				Annotations: map[string]string{DescHashKey: p.DescriptionHash(), "triage.fit": "yes", "score.total": "70"}}
			line, err := json.Marshal(e)
			if err != nil {
				tb.Fatal(err)
			}
			w.Write(append(line, '\n'))
			listed[b] = append(listed[b], p)
		}
	}
	if err := w.Flush(); err != nil {
		tb.Fatal(err)
	}
	f.Close()
	l, err := ledger.Open(dir)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { l.Close() })
	return l, bs, listed
}

// BenchmarkReconcileRun is one run's reconcile of every board against a
// 20k-record ledger, every board listing its postings unchanged (the common
// day: nothing new, nothing gone), so no event is written.
//
//	go -C <repo> test -run '^$' -bench BenchmarkReconcileRun -benchmem ./internal/pipeline/
func BenchmarkReconcileRun(b *testing.B) {
	l, boards, listed := benchLedger(b, 40, 500)
	now := time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	b.ReportAllocs()
	for b.Loop() {
		if err := reconcileAll(context.Background(), l, boards, listed, now); err != nil {
			b.Fatal(err)
		}
	}
}

// memLedger is an in-memory ledger.Ledger for isolated index tests and benchmarks.
type memLedger struct {
	recs map[posting.Key]ledger.Record
}

func (m *memLedger) Append(context.Context, ledger.Event) error        { return nil }
func (m *memLedger) AppendBatch(context.Context, []ledger.Event) error { return nil }
func (m *memLedger) Close() error                                      { return nil }
func (m *memLedger) Get(k posting.Key) (ledger.Record, bool) {
	r, ok := m.recs[k]
	return r, ok
}
func (m *memLedger) All() []ledger.Record {
	out := make([]ledger.Record, 0, len(m.recs))
	for _, r := range m.recs {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b ledger.Record) int {
		if a.Key < b.Key {
			return -1
		}
		if a.Key > b.Key {
			return 1
		}
		return 0
	})
	return out
}

// BenchmarkLedgerIndexRefresh measures ledgerIndex.refresh at live ledger scale
// (N = 150,000 records, M = 10,000 touched keys: 9,000 updated existing keys
// and 1,000 newly inserted keys).
//
//	go test -run '^$' -bench BenchmarkLedgerIndexRefresh -benchmem ./internal/pipeline/
func BenchmarkLedgerIndexRefresh(b *testing.B) {
	const (
		totalRecords = 150_000
		touchedCount = 10_000
		newCount     = 1_000
		updateCount  = touchedCount - newCount
	)
	baseTime := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	l := &memLedger{recs: make(map[posting.Key]ledger.Record, totalRecords+newCount)}

	existingKeys := make([]posting.Key, totalRecords)
	for i := range totalRecords {
		k := posting.Key(fmt.Sprintf("gh:co%03d:%06d", i%500, i))
		existingKeys[i] = k
		t := baseTime.Add(time.Duration(i%10_000) * time.Second)
		l.recs[k] = ledger.Record{
			Key:       k,
			Status:    posting.Live,
			FirstSeen: t,
			LastEvent: t,
			Posting: posting.Posting{
				Key:      k,
				ATS:      posting.Greenhouse,
				Company:  fmt.Sprintf("Company %03d", i%500),
				Title:    fmt.Sprintf("Engineer %d", i),
				Location: "Remote",
			},
		}
	}

	idx := buildIndex(l)
	baseKeys := slices.Clone(idx.keys)
	baseEvents := slices.Clone(idx.events)

	// Pick updateCount existing keys spread across the ledger.
	updateKeys := make([]posting.Key, updateCount)
	baseUpdatedRecs := make([]ledger.Record, updateCount)
	stride := totalRecords / updateCount
	for i := range updateCount {
		k := existingKeys[i*stride]
		updateKeys[i] = k
		baseUpdatedRecs[i] = l.recs[k]
	}

	// Prepare newCount new keys interleaved lexicographically with existing keys.
	newKeys := make([]posting.Key, newCount)
	newRecs := make([]ledger.Record, newCount)
	for i := range newCount {
		k := posting.Key(fmt.Sprintf("gh:co%03d:%06d-new", i%500, i*150))
		newKeys[i] = k
		t := baseTime.Add(time.Duration(20_000+i) * time.Second)
		newRecs[i] = ledger.Record{
			Key:       k,
			Status:    posting.Live,
			FirstSeen: t,
			LastEvent: t,
			Posting: posting.Posting{
				Key:      k,
				ATS:      posting.Greenhouse,
				Company:  fmt.Sprintf("Company %03d", i%500),
				Title:    fmt.Sprintf("New Engineer %d", i),
				Location: "Remote",
			},
		}
		l.recs[k] = newRecs[i]
	}

	b.ReportAllocs()
	for iter := 0; b.Loop(); iter++ {
		b.StopTimer()
		// Restore index and ledger state for the touched keys so every iteration
		// runs the exact same N=150,000, M=10,000 workload.
		for _, k := range newKeys {
			idx.remove(k)
			delete(idx.info, k)
		}
		for i, k := range updateKeys {
			orig := baseUpdatedRecs[i]
			idx.remove(k)
			idx.add(k, infoOf(orig))
			updated := orig
			updated.LastEvent = baseTime.Add(time.Duration(30_000+iter*updateCount+i) * time.Second)
			l.recs[k] = updated
		}
		idx.keys = append(idx.keys[:0], baseKeys...)
		idx.events = append(idx.events[:0], baseEvents...)
		clear(idx.touched)
		for _, k := range updateKeys {
			idx.touched[k] = true
		}
		for _, k := range newKeys {
			idx.touched[k] = true
		}
		b.StartTimer()

		idx.refresh(l)
	}
}
