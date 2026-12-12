package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// dupOnlyFixture is an idle fixture whose backlog is n digested job-board
// postings with their scores already warm, so a window warms duplicate vectors
// only.
func dupOnlyFixture(t *testing.T, n int) *idleFixture {
	t.Helper()
	f := newIdleFixture(t, 0)
	for i := 0; i < n; i++ {
		f.addDupPosting(fmt.Sprintf("dc:acme:s%03d", i), posting.Digested, "Acme", fmt.Sprintf("Role %d", i), fmt.Sprintf("Distinct duty %d for the vector save test", i))
	}
	if rep := warmSemantic(context.Background(), f.cfg, f.state, f.led.All(), nil, n+10); rep.Note != "" {
		t.Fatalf("setup warmSemantic: %+v", rep)
	}
	return f
}

// vectorFileVersions counts how many times semantic-vectors.json was replaced,
// as seen once per duplicate-vector embed call (before that chunk's own save,
// so it sees every save of the chunks before it).
func vectorFileVersions(f *idleFixture, versions *atomic.Int32, onChunk func(chunk int32)) {
	path := filepath.Join(semanticDir(f.state), "semantic-vectors.json")
	var last os.FileInfo
	var chunks atomic.Int32
	f.emb.hook = func(_ context.Context, texts []string) ([][]float32, error, bool) {
		for _, tx := range texts {
			if !strings.Contains(tx, "vector save test") {
				continue
			}
			if fi, err := os.Stat(path); err == nil && (last == nil || !os.SameFile(last, fi) || !fi.ModTime().Equal(last.ModTime())) {
				last = fi
				versions.Add(1)
			}
			if onChunk != nil {
				onChunk(chunks.Add(1))
			}
			break
		}
		return nil, nil, false
	}
}

func cachedDupVectors(t *testing.T, f *idleFixture) int {
	t.Helper()
	vc, err := semantic.OpenVectorCache(semanticDir(f.state), 0)
	if err != nil {
		t.Fatal(err)
	}
	lookup := semantic.NewCachedDupVectorLookup(f.emb, vc)
	n := 0
	for _, r := range f.led.All() {
		if _, ok := lookup(r.Posting.Title, r.Posting.Description); ok {
			n++
		}
	}
	return n
}

// A window of many duplicate-vector chunks does not rewrite the whole vector
// file after every chunk (each save reloads and rewrites every retained
// vector: quadratic in the file's size). It saves on the interval and once
// when the window ends, so the next look finds every vector.
func TestIdleWarmDefersDupVectorSavesAcrossChunks(t *testing.T) {
	f := dupOnlyFixture(t, 40)
	idleChunkDocs = 1 // 40 chunks, well under idleDupSaveEvery
	var versions atomic.Int32
	vectorFileVersions(f, &versions, nil)
	f.w.step(context.Background())
	if st := f.state_(t); st.Kind != idleDone || st.Last.DupWarmed != 40 {
		t.Fatalf("state %+v\n%s", st, f.log.String())
	}
	if v := versions.Load(); v > 1 {
		t.Errorf("the vector file was replaced %d times between chunks of one window, want at most 1", v)
	}
	if got := cachedDupVectors(t, f); got != 40 {
		t.Errorf("%d duplicate vectors on disk after the window, want 40", got)
	}
}

// The interval still saves partway through a long window, so a crash loses at
// most idleDupSaveEvery vectors.
func TestIdleWarmSavesDupVectorsOnTheInterval(t *testing.T) {
	f := dupOnlyFixture(t, 40)
	idleChunkDocs = 1
	old := idleDupSaveEvery
	idleDupSaveEvery = 10
	t.Cleanup(func() { idleDupSaveEvery = old })
	var versions atomic.Int32
	vectorFileVersions(f, &versions, nil)
	f.w.step(context.Background())
	// Saves after chunks 10, 20 and 30 are seen by the next chunk's embed; the
	// save after 40 and the final flush (a no-op then) are not.
	if v := versions.Load(); v < 3 || v > 4 {
		t.Errorf("the vector file was replaced %d times in 40 chunks with a save every 10, want 3 or 4", v)
	}
	if got := cachedDupVectors(t, f); got != 40 {
		t.Errorf("%d duplicate vectors on disk after the window, want 40", got)
	}
}

// Whichever way a window ends early, the vectors its finished chunks embedded
// are on disk by the time the gate is released.
func TestIdleWarmSavesDeferredDupVectorsWhenItYields(t *testing.T) {
	t.Run("context cancel", func(t *testing.T) {
		f := dupOnlyFixture(t, 30)
		idleChunkDocs = 2
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var versions atomic.Int32
		vectorFileVersions(f, &versions, func(chunk int32) {
			if chunk == 6 {
				cancel()
			}
		})
		f.w.step(ctx)
		st := f.state_(t)
		if st.Total.DupWarmed < 10 || st.Total.DupWarmed >= 30 {
			t.Fatalf("the window did not stop partway: %+v", st)
		}
		if got := cachedDupVectors(t, f); got != st.Total.DupWarmed {
			t.Errorf("%d duplicate vectors on disk, the window warmed %d", got, st.Total.DupWarmed)
		}
		if f.closes.Load() != f.opens.Load() {
			t.Errorf("model opened %d times, closed %d", f.opens.Load(), f.closes.Load())
		}
	})
	t.Run("power leaves", func(t *testing.T) {
		f := dupOnlyFixture(t, 30)
		idleChunkDocs = 2
		var versions atomic.Int32
		vectorFileVersions(f, &versions, func(chunk int32) {
			if chunk == 5 {
				f.power.Store(int32(powerBattery))
			}
		})
		f.w.step(context.Background())
		st := f.state_(t)
		if st.Kind != idleBattery || st.Last.DupWarmed != 10 {
			t.Fatalf("state %+v", st)
		}
		if got := cachedDupVectors(t, f); got != 10 {
			t.Errorf("%d duplicate vectors on disk, the window warmed 10", got)
		}
		if versions.Load() > 1 {
			t.Errorf("vector file replaced %d times before the yield", versions.Load())
		}
	})
}
