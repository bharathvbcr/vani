package ledger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestEvictRetainsDescriptionHash(t *testing.T) {
	dir := t.TempDir()
	f := mustOpen(t, dir)
	desc := "  We build   distributed\tsystems\nin Go.  "
	wantHash := posting.Posting{Description: desc}.DescriptionHash()

	appendAll(t, f,
		bodyEvent("gh:a:1", posting.Live, t0, desc),
		ev("gh:a:1", posting.Dropped, t0.Add(time.Minute)),
	)

	checkEvicted := func(label string, f *File) {
		t.Helper()
		all := f.All()
		if len(all) != 1 {
			t.Fatalf("%s: got %d records", label, len(all))
		}
		r := all[0]
		if !r.BodyEvicted || r.Posting.Description != "" {
			t.Fatalf("%s: want evicted empty description, got %+v", label, r)
		}
		if r.DescriptionHash != wantHash {
			t.Fatalf("%s: DescriptionHash = %q, want %q", label, r.DescriptionHash, wantHash)
		}
		// DescriptionHash must not serialize to JSON (json:"-").
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("%s: marshal: %v", label, err)
		}
		if bytes.Contains(b, []byte(wantHash)) {
			t.Fatalf("%s: DescriptionHash leaked into JSON: %s", label, b)
		}
		// Get and Hydrate restore the body and clear DescriptionHash.
		g, ok := f.Get("gh:a:1")
		if !ok || g.BodyEvicted || g.Posting.Description != desc || g.DescriptionHash != "" {
			t.Fatalf("%s: Get = %+v", label, g)
		}
		h, err := f.Hydrate("gh:a:1")
		if err != nil || h.BodyEvicted || h.Posting.Description != desc || h.DescriptionHash != "" {
			t.Fatalf("%s: Hydrate = %+v, %v", label, h, err)
		}
	}

	checkEvicted("after append", f)

	// A follow-up annotation event while still Dropped keeps DescriptionHash.
	appendAll(t, f, Event{V: SchemaVersion, At: t0.Add(2 * time.Minute), Key: "gh:a:1", Status: posting.Dropped, Annotations: map[string]string{"note": "x"}})
	checkEvicted("after dropped update", f)

	// Replay after reopen retains DescriptionHash.
	f.Close()
	f = mustOpen(t, dir)
	checkEvicted("after reopen", f)

	// Reopening clears DescriptionHash and restores Description.
	appendAll(t, f, ev("gh:a:1", posting.Live, t0.Add(3*time.Minute)))
	if r := f.All()[0]; r.BodyEvicted || r.DescriptionHash != "" || r.Posting.Description != desc {
		t.Fatalf("after reopen to Live: %+v", r)
	}
	f.Close()
}

func TestHydrateBatch(t *testing.T) {
	dir := t.TempDir()
	f := mustOpen(t, dir)
	const n = 20
	keys := make([]posting.Key, 0, n)
	wantDesc := make(map[posting.Key]string, n)
	for i := range n {
		k := posting.Key(fmt.Sprintf("gh:a:%02d", i))
		keys = append(keys, k)
		d := body(200, fmt.Sprintf("body-%02d-", i))
		wantDesc[k] = d
		st := posting.Dropped
		if i%5 == 0 {
			st = posting.Live // mix resident and evicted records
		}
		appendAll(t, f, bodyEvent(k, posting.Live, t0.Add(time.Duration(i)*time.Second), d))
		if st == posting.Dropped {
			appendAll(t, f, ev(string(k), st, t0.Add(time.Hour+time.Duration(i)*time.Second)))
		}
	}
	f.Close()
	f = mustOpen(t, dir)
	defer f.Close()

	// Empty keys returns nil.
	if got := f.HydrateBatch(nil); got != nil {
		t.Fatalf("HydrateBatch(nil) = %v, want nil", got)
	}

	// Request in reverse order with duplicates and a missing key.
	req := slices.Clone(keys)
	slices.Reverse(req)
	req = append(req, keys[0], "gh:a:missing")
	got := f.HydrateBatch(req)
	if len(got) != n {
		t.Fatalf("HydrateBatch returned %d records, want %d", len(got), n)
	}
	for _, k := range keys {
		r, ok := got[k]
		if !ok || r.BodyEvicted || r.Posting.Description != wantDesc[k] || r.DescriptionHash != "" {
			t.Fatalf("key %s: got %+v, want desc %q", k, r, wantDesc[k])
		}
	}
	// Resident slots must stay evicted after HydrateBatch.
	for _, r := range f.All() {
		if r.Status == posting.Dropped && (!r.BodyEvicted || r.Posting.Description != "") {
			t.Fatalf("HydrateBatch mutated resident slot %s", r.Key)
		}
	}

	// Corrupt one evicted record's body on disk: only that record stays BodyEvicted.
	badKey := posting.Key("gh:a:03")
	raw, err := os.ReadFile(eventsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	garbled := bytes.Replace(raw, []byte("body-03-"), []byte("XXXX-03-"), 1)
	if err := os.WriteFile(eventsPath(dir), garbled, 0o600); err != nil {
		t.Fatal(err)
	}
	got2 := FullBatch(f, keys)
	if !got2[badKey].BodyEvicted || got2[badKey].Posting.Description != "" {
		t.Fatalf("corrupted key %s should remain BodyEvicted, got %+v", badKey, got2[badKey])
	}
	for _, k := range keys {
		if k == badKey {
			continue
		}
		if got2[k].BodyEvicted || got2[k].Posting.Description != wantDesc[k] {
			t.Fatalf("readable key %s failed alongside corrupt key: %+v", k, got2[k])
		}
	}

	// Closed file returns BodyEvicted without panicking, matching Get.
	f.Close()
	closedGot := f.HydrateBatch([]posting.Key{"gh:a:01"})
	if r, ok := closedGot["gh:a:01"]; !ok || !r.BodyEvicted || r.Posting.Description != "" {
		t.Fatalf("closed HydrateBatch = %+v", closedGot)
	}
}

type fallbackLedger struct {
	Ledger
	gets int
}

func (l *fallbackLedger) Get(k posting.Key) (Record, bool) {
	l.gets++
	return l.Ledger.Get(k)
}

func TestFullBatchFallsBackToGetOnWrapperLedger(t *testing.T) {
	f := mustOpen(t, t.TempDir())
	defer f.Close()
	appendAll(t, f, bodyEvent("gh:a:1", posting.Live, t0, "hello"), ev("gh:a:1", posting.Dropped, t0.Add(time.Minute)))
	w := &fallbackLedger{Ledger: f}
	got := FullBatch(w, []posting.Key{"gh:a:1", "gh:a:1"})
	if w.gets != 1 {
		t.Fatalf("gets = %d, want 1 (deduplicated)", w.gets)
	}
	if r := got["gh:a:1"]; r.BodyEvicted || r.Posting.Description != "hello" {
		t.Fatalf("got %+v", r)
	}
}

func BenchmarkHydrateBatchVsFull(b *testing.B) {
	const n = 2000
	dir := benchOpenDir(b, n)
	f, err := Open(dir)
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	var keys []posting.Key
	for _, r := range f.All() {
		if r.BodyEvicted {
			keys = append(keys, r.Key)
		}
	}
	// Request in reverse order to exercise offset sorting.
	slices.Reverse(keys)

	b.Run("PerRecordFull", func(b *testing.B) {
		all := f.All()
		var evicted []Record
		for _, r := range all {
			if r.BodyEvicted {
				evicted = append(evicted, r)
			}
		}
		slices.Reverse(evicted)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			for _, r := range evicted {
				_ = Full(f, r)
			}
		}
	})

	b.Run("HydrateBatch", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = f.HydrateBatch(keys)
		}
	})
}
