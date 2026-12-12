package pipeline

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// getCountingLedger wraps a ledger.Ledger and counts Get calls (the hook
// ledger.Full uses to hydrate an evicted description from events.jsonl).
type getCountingLedger struct {
	ledger.Ledger
	gets atomic.Int64
}

func (c *getCountingLedger) Get(k posting.Key) (ledger.Record, bool) {
	c.gets.Add(1)
	return c.Ledger.Get(k)
}

// benchEvictedDroppedLedger writes n Dropped postings with page-sized
// descriptions, exclusion annotations, DescHashKey, and inheritable triage
// annotations directly to events.jsonl and opens the ledger so all bodies are
// evicted on open.
func benchEvictedDroppedLedger(tb testing.TB, n int) *ledger.File {
	tb.Helper()
	dir := tb.TempDir()
	f, err := os.Create(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		tb.Fatal(err)
	}
	w := bufio.NewWriter(f)
	at := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	pad := strings.Repeat("a", 4000)
	for i := range n {
		key, err := posting.GreenhouseKey("acme", fmt.Sprint(i))
		if err != nil {
			tb.Fatal(err)
		}
		desc := fmt.Sprintf("Role %d description %s", i, pad)
		p := posting.Posting{
			Key:         key,
			ATS:         posting.Greenhouse,
			Company:     "Acme",
			Title:       fmt.Sprintf("Software Engineer Intern %d", i),
			Location:    "Remote",
			URL:         "https://example.test/" + string(key),
			Description: desc,
			SeenAt:      at,
		}
		e := ledger.Event{
			V:       ledger.SchemaVersion,
			At:      at,
			Key:     key,
			Status:  posting.Dropped,
			Posting: &p,
			Annotations: map[string]string{
				DescHashKey:                        p.DescriptionHash(),
				AnnExcluded:                        `title matches "intern"`,
				AnnTriageModel:                     "m1",
				ledger.AnnTriagePrefix + "backend": "d1-ultra",
				ledger.AnnTriagePrefix + "remote":  "onsite",
				ledger.AnnTriagePrefix + "remote" + ledger.AnnTriageSuffixReading: "yes",
				ledger.AnnTriagePrefix + "remote" + ledger.AnnTriageSuffixP:       "0.95",
			},
			Reason: `excluded: title matches "intern"`,
		}
		line, err := json.Marshal(e)
		if err != nil {
			tb.Fatal(err)
		}
		if _, err := w.Write(append(line, '\n')); err != nil {
			tb.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		tb.Fatal(err)
	}
	if err := f.Close(); err != nil {
		tb.Fatal(err)
	}
	l, err := ledger.Open(dir)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { l.Close() })
	return l
}

func BenchmarkApplyExclusionsEvictedDropped(b *testing.B) {
	l := &getCountingLedger{Ledger: benchEvictedDroppedLedger(b, 2000)}
	now := time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	p := DropPolicy{
		Exclude: func(post posting.Posting) (string, bool) {
			if strings.Contains(strings.ToLower(post.Title), "intern") {
				return `title matches "intern"`, true
			}
			return "", false
		},
		ExcludeReadsDescriptions: func() bool { return false },
	}
	b.ReportAllocs()
	l.gets.Store(0)
	b.ResetTimer()
	for b.Loop() {
		if _, err := ApplyExclusions(context.Background(), l, now, p, nil, nil, nil); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(l.gets.Load())/float64(b.N), "gets/op")
}

func BenchmarkReadCacheSeedEvictedDropped(b *testing.B) {
	l := &getCountingLedger{Ledger: benchEvictedDroppedLedger(b, 2000)}
	b.ReportAllocs()
	l.gets.Store(0)
	b.ResetTimer()
	for b.Loop() {
		c := NewReadCache()
		c.seed(l, "m1")
	}
	b.ReportMetric(float64(l.gets.Load())/float64(b.N), "gets/op")
}
