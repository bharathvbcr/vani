package semantic

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestDupVectorLogRoundTrip(t *testing.T) {
	dir := t.TempDir()
	const model = "test-model-v1"

	log1, err := OpenDupVectorLog(dir, model)
	if err != nil {
		t.Fatalf("OpenDupVectorLog empty: %v", err)
	}
	if log1.Len() != 0 {
		t.Fatalf("empty log len = %d, want 0", log1.Len())
	}
	// Empty log does not create a file until Save/Flush.
	if _, err := os.Stat(filepath.Join(dir, DupVectorLogFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no file before Save, got err=%v", err)
	}

	e := NewFakeEmbedder(32, nil)
	docs := []Doc{
		{Key: "gh:acme:1", Title: "Staff Engineer", Description: "Build distributed storage in Go."},
		{Key: "dc:acme:2", Title: "Staff Developer", Description: "Design distributed storage systems in Golang."},
		{Key: "dc:acme:3", Title: "Blank", Description: "   "},
	}
	logModel, err := OpenDupVectorLog(dir, e.Model())
	if err != nil {
		t.Fatalf("OpenDupVectorLog: %v", err)
	}
	rep, err := WarmDupVectors(context.Background(), e, logModel, docs, 10)
	if err != nil {
		t.Fatalf("WarmDupVectors: %v", err)
	}
	if rep.Scored != 2 || rep.Cached != 0 || rep.Skipped != 1 || rep.Failed != 0 {
		t.Fatalf("first warm report = %+v", rep)
	}

	// Reopen from disk and verify exact round-trip via cache-only lookup.
	log2, err := OpenDupVectorLog(dir, e.Model())
	if err != nil {
		t.Fatalf("reopen DupVectorLog: %v", err)
	}
	if log2.Len() != 2 {
		t.Fatalf("reopened len = %d, want 2", log2.Len())
	}
	lookup := NewCachedDupVectorLookup(e, log2)
	if lookup == nil {
		t.Fatal("NewCachedDupVectorLookup returned nil")
	}
	for i := 0; i < 2; i++ {
		v1, ok1 := logModel.Get(e.Model(), KindSimilarity, DupText(docs[i].Title, docs[i].Description))
		v2, ok2 := lookup(docs[i].Title, docs[i].Description)
		if !ok1 || !ok2 || !equalVec(v1, v2) {
			t.Fatalf("doc %d vector mismatch: ok1=%v ok2=%v", i, ok1, ok2)
		}
	}
	// Wrong kind or wrong model misses.
	if _, ok := log2.Get(e.Model(), Kind("document"), DupText(docs[0].Title, docs[0].Description)); ok {
		t.Fatal("expected miss for non-KindSimilarity kind")
	}
	if _, ok := log2.Get("other-model", KindSimilarity, DupText(docs[0].Title, docs[0].Description)); ok {
		t.Fatal("expected miss for different model")
	}

	// Second warm hits cache for both docs without embedding.
	rep2, err := WarmDupVectors(context.Background(), e, log2, docs, 10)
	if err != nil {
		t.Fatalf("second WarmDupVectors: %v", err)
	}
	if rep2.Cached != 2 || rep2.Scored != 0 || rep2.Skipped != 1 {
		t.Fatalf("second warm report = %+v", rep2)
	}
}

func TestDupVectorLogCorruptionAndReset(t *testing.T) {
	const model = "corrupt-test-model"

	makeValid := func(t *testing.T) (string, string) {
		t.Helper()
		dir := t.TempDir()
		l, err := OpenDupVectorLog(dir, model)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.Put(model, KindSimilarity, "hello world", []float32{1, 0, 0, 0}); err != nil {
			t.Fatal(err)
		}
		if err := l.Save(); err != nil {
			t.Fatal(err)
		}
		return dir, filepath.Join(dir, DupVectorLogFileName)
	}

	t.Run("bad magic", func(t *testing.T) {
		dir, path := makeValid(t)
		raw, _ := os.ReadFile(path)
		raw[0] = 'X'
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenDupVectorLog(dir, model); !errors.Is(err, ErrCache) {
			t.Fatalf("bad magic err = %v, want ErrCache", err)
		}
	})

	t.Run("unknown format", func(t *testing.T) {
		dir, path := makeValid(t)
		raw, _ := os.ReadFile(path)
		binary.LittleEndian.PutUint32(raw[len(dupVecMagic):], 99)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenDupVectorLog(dir, model); !errors.Is(err, ErrCache) {
			t.Fatalf("unknown format err = %v, want ErrCache", err)
		}
	})

	t.Run("truncated header", func(t *testing.T) {
		dir, path := makeValid(t)
		if err := os.WriteFile(path, []byte("VANIDUP"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenDupVectorLog(dir, model); !errors.Is(err, ErrCache) {
			t.Fatalf("truncated header err = %v, want ErrCache", err)
		}
	})

	t.Run("bad crc", func(t *testing.T) {
		dir, path := makeValid(t)
		raw, _ := os.ReadFile(path)
		// Flip a byte inside the record payload (before the final 4-byte CRC).
		raw[len(raw)-8] ^= 0xff
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenDupVectorLog(dir, model); !errors.Is(err, ErrCache) {
			t.Fatalf("bad crc err = %v, want ErrCache", err)
		}
		// ResetDupVectorLog clears it so a subsequent open starts empty.
		if err := ResetDupVectorLog(dir); err != nil {
			t.Fatalf("ResetDupVectorLog: %v", err)
		}
		rebuilt, err := OpenDupVectorLog(dir, model)
		if err != nil || rebuilt.Len() != 0 {
			t.Fatalf("rebuilt open: len=%d err=%v", rebuilt.Len(), err)
		}
	})

	t.Run("truncated record", func(t *testing.T) {
		dir, path := makeValid(t)
		raw, _ := os.ReadFile(path)
		if err := os.WriteFile(path, raw[:len(raw)-5], 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenDupVectorLog(dir, model); !errors.Is(err, ErrCache) {
			t.Fatalf("truncated record err = %v, want ErrCache", err)
		}
	})

	t.Run("model switch rewrites cleanly", func(t *testing.T) {
		dir, _ := makeValid(t)
		l2, err := OpenDupVectorLog(dir, "other-model-v2")
		if err != nil {
			t.Fatalf("open with new model: %v", err)
		}
		if l2.Len() != 0 {
			t.Fatalf("expected 0 entries on model switch, got %d", l2.Len())
		}
		if err := l2.Put("other-model-v2", KindSimilarity, "new text", []float32{0, 1, 0, 0}); err != nil {
			t.Fatal(err)
		}
		if err := l2.Save(); err != nil {
			t.Fatalf("save after model switch: %v", err)
		}
		l3, err := OpenDupVectorLog(dir, "other-model-v2")
		if err != nil {
			t.Fatalf("reopen after model switch: %v", err)
		}
		if l3.Len() != 1 {
			t.Fatalf("reopened len = %d, want 1", l3.Len())
		}
	})
}

func TestDupVectorLogLiveSetCompactionPast15000(t *testing.T) {
	dir := t.TempDir()
	const (
		model     = "compact-model"
		liveCount = 15500
		deadCount = 500
		total     = liveCount + deadCount
	)
	l, err := OpenDupVectorLog(dir, model)
	if err != nil {
		t.Fatal(err)
	}
	live := make(map[[32]byte]bool, liveCount)
	vec := []float32{1, 0, 0, 0, 0, 0, 0, 0}
	for i := 0; i < total; i++ {
		text := fmt.Sprintf("posting-text-%05d", i)
		if err := l.Put(model, KindSimilarity, text, vec); err != nil {
			t.Fatalf("Put %d: %v", i, err)
		}
		if i < liveCount {
			live[DupTextHash(text)] = true
		}
	}
	if err := l.Flush(context.Background()); err != nil {
		t.Fatalf("Flush %d entries: %v", total, err)
	}
	if l.Len() != total {
		t.Fatalf("before compact len = %d, want %d", l.Len(), total)
	}

	stats, err := l.Compact(context.Background(), live)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if !stats.Compacted || stats.Kept != liveCount || stats.Evicted != deadCount {
		t.Fatalf("compact stats = %+v, want Kept=%d Evicted=%d", stats, liveCount, deadCount)
	}
	if stats.BytesAfter >= stats.BytesBefore {
		t.Fatalf("expected file to shrink: before=%d after=%d", stats.BytesBefore, stats.BytesAfter)
	}

	// Reopen from disk and verify all 15,500 live entries survive (no 10k FIFO cap)
	// and all 500 dead entries were dropped.
	reopened, err := OpenDupVectorLog(dir, model)
	if err != nil {
		t.Fatalf("reopen after compact: %v", err)
	}
	if reopened.Len() != liveCount {
		t.Fatalf("reopened len = %d, want %d", reopened.Len(), liveCount)
	}
	for _, i := range []int{0, 1000, 10000, liveCount - 1} {
		text := fmt.Sprintf("posting-text-%05d", i)
		if _, ok := reopened.Get(model, KindSimilarity, text); !ok {
			t.Fatalf("expected live entry %d to survive compaction", i)
		}
	}
	for _, i := range []int{liveCount, liveCount + 250, total - 1} {
		text := fmt.Sprintf("posting-text-%05d", i)
		if _, ok := reopened.Get(model, KindSimilarity, text); ok {
			t.Fatalf("expected dead entry %d to be dropped by compaction", i)
		}
	}
}

func TestDupVectorLogConcurrentMultiHandleAppends(t *testing.T) {
	dir := t.TempDir()
	const (
		model      = "concurrent-model"
		writers    = 8
		perWriter  = 50
		totalItems = writers * perWriter
	)

	var wg sync.WaitGroup
	errCh := make(chan error, writers)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			h, err := OpenDupVectorLog(dir, model)
			if err != nil {
				errCh <- fmt.Errorf("writer %d open: %w", id, err)
				return
			}
			for j := 0; j < perWriter; j++ {
				text := fmt.Sprintf("writer-%02d-item-%03d", id, j)
				v := []float32{float32(id + 1), float32(j + 1), 1, 0}
				if err := h.Put(model, KindSimilarity, text, v); err != nil {
					errCh <- fmt.Errorf("writer %d put %d: %w", id, j, err)
					return
				}
				// Flush in small batches to maximize lock contention and tail-scanning.
				if (j+1)%10 == 0 {
					if err := h.Flush(context.Background()); err != nil {
						errCh <- fmt.Errorf("writer %d flush %d: %w", id, j, err)
						return
					}
				}
			}
			if err := h.Flush(context.Background()); err != nil {
				errCh <- fmt.Errorf("writer %d final flush: %w", id, err)
				return
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	final, err := OpenDupVectorLog(dir, model)
	if err != nil {
		t.Fatalf("final OpenDupVectorLog: %v", err)
	}
	if final.Len() != totalItems {
		t.Fatalf("final len = %d, want %d (lost vectors under concurrent appends)", final.Len(), totalItems)
	}
	for w := 0; w < writers; w++ {
		for j := 0; j < perWriter; j++ {
			text := fmt.Sprintf("writer-%02d-item-%03d", w, j)
			if _, ok := final.Get(model, KindSimilarity, text); !ok {
				t.Fatalf("missing vector for %s", text)
			}
		}
	}
}
