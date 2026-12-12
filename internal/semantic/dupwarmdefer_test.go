package semantic

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func dupDocs(from, to int) []Doc {
	var out []Doc
	for i := from; i < to; i++ {
		out = append(out, Doc{Key: fmt.Sprintf("dc:a:%d", i), Title: fmt.Sprintf("Role %d", i), Description: fmt.Sprintf("Duty %d", i)})
	}
	return out
}

func diskDupVectors(t *testing.T, dir string, e Embedder, docs []Doc) int {
	t.Helper()
	c, err := OpenVectorCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, d := range docs {
		if _, ok := CachedDupVector(c, e.Model(), d.Title, d.Description); ok {
			n++
		}
	}
	return n
}

// A deferred warm that ends cleanly writes nothing; the caller's Save writes
// every vector the deferred warms embedded, in one rewrite.
func TestWarmDupVectorsDeferSaveHoldsUntilSave(t *testing.T) {
	dir := t.TempDir()
	c, err := OpenVectorCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	e := NewFakeEmbedder(16, nil)
	docs := dupDocs(0, 6)
	for i := 0; i < len(docs); i += 2 {
		rep, err := WarmDupVectorsWith(context.Background(), e, c, docs[i:i+2], 2, WarmOptions{DeferSave: true})
		if err != nil || rep.Scored != 2 {
			t.Fatalf("chunk %d: rep=%+v err=%v", i, rep, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, vectorsFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a deferred warm wrote the vector file (stat err %v)", err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	if got := diskDupVectors(t, dir, e, docs); got != 6 {
		t.Fatalf("%d vectors on disk after Save, want 6", got)
	}
	// WarmDupVectors (no options) still saves on its own.
	more := dupDocs(6, 8)
	if _, err := WarmDupVectors(context.Background(), e, c, more, 10); err != nil {
		t.Fatal(err)
	}
	if got := diskDupVectors(t, dir, e, more); got != 2 {
		t.Fatalf("%d of 2 undeferred vectors on disk", got)
	}
}

// A deferred warm that ends with an error saves what the earlier deferred
// warms still held.
func TestWarmDupVectorsDeferSaveErrorSavesHeld(t *testing.T) {
	dir := t.TempDir()
	c, err := OpenVectorCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	e := NewFakeEmbedder(16, nil)
	held := dupDocs(0, 3)
	if _, err := WarmDupVectorsWith(context.Background(), e, c, held, 10, WarmOptions{DeferSave: true}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if rep, err := WarmDupVectorsWith(ctx, e, c, dupDocs(3, 5), 10, WarmOptions{DeferSave: true}); err == nil || !rep.Canceled {
		t.Fatalf("canceled warm: rep=%+v err=%v", rep, err)
	}
	if got := diskDupVectors(t, dir, e, held); got != 3 {
		t.Fatalf("%d of 3 held vectors on disk after a failed deferred warm", got)
	}
}

// A deferred warm that ends with an error does not wait out the vector lock on
// its own clock: its save waits only as long as the caller's context, so a
// canceled warm returns at once while another process holds the lock, and the
// held vectors stay in memory for the caller's bounded final save.
func TestWarmDupVectorsDeferSaveErrorSaveEndsWithContext(t *testing.T) {
	dir := t.TempDir()
	c, err := OpenVectorCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	e := NewFakeEmbedder(16, nil)
	held := dupDocs(0, 3)
	if _, err := WarmDupVectorsWith(context.Background(), e, c, held, 10, WarmOptions{DeferSave: true}); err != nil {
		t.Fatal(err)
	}
	oldWait := vectorLockWait
	vectorLockWait = 3 * time.Second
	t.Cleanup(func() { vectorLockWait = oldWait })
	unlock, err := lockVectorCache(context.Background(), dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	t0 := time.Now()
	rep, werr := WarmDupVectorsWith(ctx, e, c, dupDocs(3, 5), 10, WarmOptions{DeferSave: true})
	took := time.Since(t0)
	unlock()
	if werr == nil || !rep.Canceled {
		t.Fatalf("canceled warm: rep=%+v err=%v", rep, werr)
	}
	if took >= vectorLockWait/2 {
		t.Fatalf("a canceled deferred warm waited %v for the vector lock (lock wait %v): its save is not bounded by the caller", took, vectorLockWait)
	}
	for _, d := range held {
		if _, ok := CachedDupVector(c, e.Model(), d.Title, d.Description); !ok {
			t.Fatalf("held vector %q dropped from memory", d.Key)
		}
	}
	if got := diskDupVectors(t, dir, e, held); got != 0 {
		t.Fatalf("%d vectors on disk while the lock was held", got)
	}
	if err := c.SaveContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := diskDupVectors(t, dir, e, held); got != 3 {
		t.Fatalf("%d of 3 held vectors on disk after the caller's save", got)
	}
}

// SaveContext stops waiting for a held lock when its context ends, and keeps
// what it holds for the next Save.
func TestVectorCacheSaveContextEndsWithContext(t *testing.T) {
	dir := t.TempDir()
	c, err := OpenVectorCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	e := NewFakeEmbedder(16, nil)
	docs := dupDocs(0, 2)
	if _, err := WarmDupVectorsWith(context.Background(), e, c, docs, 10, WarmOptions{DeferSave: true}); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockVectorCache(context.Background(), dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.SaveContext(ctx); !errors.Is(err, context.Canceled) {
		unlock()
		t.Fatalf("SaveContext under a held lock with an ended context: %v", err)
	}
	unlock()
	if got := diskDupVectors(t, dir, e, docs); got != 0 {
		t.Fatalf("%d vectors on disk after a refused save", got)
	}
	if err := c.SaveContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := diskDupVectors(t, dir, e, docs); got != 2 {
		t.Fatalf("%d of 2 vectors on disk after the retry", got)
	}
}
