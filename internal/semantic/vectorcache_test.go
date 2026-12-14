package semantic

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/testutil/ownermode"
)

func hotVec(dim, hot int) []float32 {
	v := make([]float32, dim)
	v[hot%dim] = 1
	return v
}

func openVC(t *testing.T, dir string, max int) *VectorCache {
	t.Helper()
	c, err := OpenVectorCache(dir, max)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestVectorCacheRoundTripAndKeys(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "semantic")
	c := openVC(t, dir, 0)
	if _, ok := c.Get("m", KindSimilarity, "x"); ok {
		t.Fatal("hit in an empty cache")
	}
	if err := c.Put("m", KindSimilarity, "LinkedIn", []float32{3, 4}); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	c2 := openVC(t, dir, 0)
	v, ok := c2.Get("m", KindSimilarity, "LinkedIn")
	if !ok || len(v) != 2 || math.Abs(float64(v[0])-0.6) > 1e-6 || math.Abs(float64(v[1])-0.8) > 1e-6 {
		t.Fatalf("round trip: %v %v (want the normalized vector)", v, ok)
	}
	for name, miss := range map[string]func() bool{
		"other model": func() bool { _, ok := c2.Get("m2", KindSimilarity, "LinkedIn"); return ok },
		"other kind":  func() bool { _, ok := c2.Get("m", KindQuery, "LinkedIn"); return ok },
		"other text":  func() bool { _, ok := c2.Get("m", KindSimilarity, "LinkedIn "); return ok },
		"no model":    func() bool { _, ok := c2.Get("", KindSimilarity, "LinkedIn"); return ok },
	} {
		if miss() {
			t.Errorf("%s: hit", name)
		}
	}
	// Get returns a copy.
	v[0] = 9
	if w, _ := c2.Get("m", KindSimilarity, "LinkedIn"); w[0] == 9 {
		t.Error("Get exposed the cached slice")
	}
	if fi, err := os.Stat(filepath.Join(dir, vectorsFileName)); err != nil || (ownermode.Enforced(t) && fi.Mode().Perm() != 0o600) {
		t.Errorf("file: %v %v", fi, err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(dir, ".*tmp*"))
	if len(leftovers) != 0 {
		t.Errorf("temp files left: %v", leftovers)
	}
}

func TestVectorCacheRefusesBadVectors(t *testing.T) {
	c := openVC(t, t.TempDir(), 0)
	nan := float32(math.NaN())
	for name, v := range map[string][]float32{
		"nan": {1, nan}, "inf": {float32(math.Inf(1)), 0}, "zero": {0, 0}, "empty": nil,
		"too wide": make([]float32, maxVectorDim+1),
	} {
		if len(v) > 0 && name == "too wide" {
			v[0] = 1
		}
		if err := c.Put("m", KindSimilarity, "t", v); err == nil {
			t.Errorf("%s: stored", name)
		}
	}
	if err := c.Put("", KindSimilarity, "t", []float32{1}); !errors.Is(err, ErrCache) {
		t.Errorf("empty model id: %v", err)
	}
	if err := c.Put("a|b", KindSimilarity, "t", []float32{1}); !errors.Is(err, ErrCache) {
		t.Errorf("model id with the key separator: %v", err)
	}
	if c.Len() != 0 {
		t.Errorf("%d vectors stored from bad input", c.Len())
	}
}

func TestVectorCacheEvictsOldestPastEntryCap(t *testing.T) {
	dir := t.TempDir()
	c := openVC(t, dir, 5)
	for i := 0; i < 8; i++ {
		if err := c.Put("m", KindSimilarity, fmt.Sprint("t", i), hotVec(4, i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	c2 := openVC(t, dir, 5)
	if c2.Len() != 5 {
		t.Fatalf("%d entries, want 5", c2.Len())
	}
	for i := 0; i < 8; i++ {
		_, ok := c2.Get("m", KindSimilarity, fmt.Sprint("t", i))
		if want := i >= 3; ok != want {
			t.Errorf("t%d: present=%v, want %v (oldest go first)", i, ok, want)
		}
	}
	// A reopened cache keeps counting: new writes are newer than the survivors.
	if err := c2.Put("m", KindSimilarity, "t8", hotVec(4, 0)); err != nil {
		t.Fatal(err)
	}
	if err := c2.Save(); err != nil {
		t.Fatal(err)
	}
	c3 := openVC(t, dir, 5)
	if _, ok := c3.Get("m", KindSimilarity, "t3"); ok {
		t.Error("t3 (oldest) survived")
	}
	if _, ok := c3.Get("m", KindSimilarity, "t8"); !ok {
		t.Error("t8 (newest) was evicted")
	}
}

func TestVectorCacheByteCap(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a cache past 64 MiB")
	}
	dir := t.TempDir()
	c := openVC(t, dir, 1<<20)
	const dim = 2048
	n := MaxCacheBytes/(dim*4*4/3) + 2000 // base64 grows 4/3: well past the cap
	for i := 0; i < n; i++ {
		v := make([]float32, dim)
		v[i%dim], v[(i*7+1)%dim] = 1, float32(i%5)
		if err := c.Put("m", KindSimilarity, fmt.Sprint("t", i), v); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, vectorsFileName))
	if err != nil || fi.Size() > MaxCacheBytes {
		t.Fatalf("file %v %v, want at most %d bytes", fi, err, MaxCacheBytes)
	}
	c2 := openVC(t, dir, 1<<20)
	if c2.Len() == 0 || c2.Len() >= n {
		t.Fatalf("%d of %d entries kept", c2.Len(), n)
	}
	if _, ok := c2.Get("m", KindSimilarity, fmt.Sprint("t", n-1)); !ok {
		t.Error("the newest vector was evicted for size")
	}
	if _, ok := c2.Get("m", KindSimilarity, "t0"); ok {
		t.Error("the oldest vector survived a size eviction")
	}
}

func TestVectorCacheFailsClosed(t *testing.T) {
	good := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		c := openVC(t, dir, 0)
		if err := c.Put("m", KindSimilarity, "a", []float32{1, 0}); err != nil {
			t.Fatal(err)
		}
		if err := c.Save(); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, vectorsFileName))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	raw := good(t)
	vec := raw[strings.Index(raw, `"v":"`)+5:]
	vec = vec[:strings.Index(vec, `"`)]
	key := raw[strings.Index(raw, `"m|`)+1:]
	key = key[:strings.Index(key, `"`)]
	nanB64 := encodeVec([]float32{float32(math.NaN()), 1})
	cases := map[string]string{
		"not json":      "{",
		"trailing":      raw + "{}",
		"version 0":     strings.Replace(raw, `"version":1`, `"version":0`, 1),
		"version 2":     strings.Replace(raw, `"version":1`, `"version":2`, 1),
		"bad key":       strings.Replace(raw, key, "nokey", 1),
		"bad base64":    strings.Replace(raw, vec, "!!!!", 1),
		"nan vector":    strings.Replace(raw, vec, nanB64, 1),
		"odd length":    strings.Replace(raw, vec, "AAAA", 1), // 3 bytes
		"empty vector":  strings.Replace(raw, vec, "", 1),
		"unknown shape": `[]`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, vectorsFileName), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenVectorCache(dir, 0); !errors.Is(err, ErrCache) {
				t.Fatalf("got %v, want ErrCache", err)
			}
		})
	}
	t.Run("oversized file", func(t *testing.T) {
		dir := t.TempDir()
		big := make([]byte, MaxCacheBytes+1)
		for i := range big {
			big[i] = ' '
		}
		if err := os.WriteFile(filepath.Join(dir, vectorsFileName), big, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenVectorCache(dir, 0); !errors.Is(err, ErrCache) {
			t.Fatalf("got %v, want ErrCache", err)
		}
	})
	t.Run("reset then reopen", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, vectorsFileName), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := ResetVectorCache(dir); err != nil {
			t.Fatal(err)
		}
		if c, err := OpenVectorCache(dir, 0); err != nil || c.Len() != 0 {
			t.Fatalf("%v %v", c, err)
		}
		if err := ResetVectorCache(dir); err != nil { // nothing to remove is not an error
			t.Fatal(err)
		}
	})
	t.Run("no directory", func(t *testing.T) {
		if _, err := OpenVectorCache("", 0); !errors.Is(err, ErrCache) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestVectorCacheSaveOnlyWhenChanged(t *testing.T) {
	dir := t.TempDir()
	c := openVC(t, dir, 0)
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, vectorsFileName)); err == nil {
		t.Fatal("wrote a file with nothing to save")
	}
	_ = c.Put("m", KindSimilarity, "a", []float32{1, 0})
	_ = c.Save()
	if err := os.Remove(filepath.Join(dir, vectorsFileName)); err != nil {
		t.Fatal(err)
	}
	_ = c.Put("m", KindSimilarity, "a", []float32{1, 0}) // identical: not a change
	_ = c.Save()
	if _, err := os.Stat(filepath.Join(dir, vectorsFileName)); err == nil {
		t.Fatal("rewrote the file for an identical Put")
	}
}

func TestVectorCacheConcurrent(t *testing.T) {
	c := openVC(t, t.TempDir(), 0)
	done := make(chan struct{})
	for g := 0; g < 8; g++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for i := 0; i < 50; i++ {
				_ = c.Put("m", KindSimilarity, fmt.Sprint("t", g, i), hotVec(4, i))
				c.Get("m", KindSimilarity, fmt.Sprint("t", g, i))
				if i%10 == 0 {
					_ = c.Save()
				}
			}
		}()
	}
	for g := 0; g < 8; g++ {
		<-done
	}
	if c.Len() != 400 {
		t.Fatalf("%d entries", c.Len())
	}
}

func TestVectorCacheConcurrentHandlesMerge(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "semantic")
	// Seed an initial entry on disk.
	seed := openVC(t, dir, 0)
	if err := seed.Put("m", KindSimilarity, "seed", hotVec(4, 0)); err != nil {
		t.Fatal(err)
	}
	if err := seed.Save(); err != nil {
		t.Fatal(err)
	}

	// Open two separate handles on the same directory, mutate distinct keys on
	// each, and save both sequentially: neither may overwrite the other.
	h1 := openVC(t, dir, 0)
	h2 := openVC(t, dir, 0)
	if err := h1.Put("m", KindSimilarity, "from-h1-a", hotVec(4, 1)); err != nil {
		t.Fatal(err)
	}
	if err := h1.Put("m", KindSimilarity, "from-h1-b", hotVec(4, 2)); err != nil {
		t.Fatal(err)
	}
	if err := h2.Put("m", KindSimilarity, "from-h2-a", hotVec(4, 3)); err != nil {
		t.Fatal(err)
	}
	if err := h1.Save(); err != nil {
		t.Fatalf("h1.Save: %v", err)
	}
	if err := h2.Save(); err != nil {
		t.Fatalf("h2.Save: %v", err)
	}

	reopened := openVC(t, dir, 0)
	for _, key := range []string{"seed", "from-h1-a", "from-h1-b", "from-h2-a"} {
		if !reopened.Has("m", KindSimilarity, key) {
			t.Errorf("key %q missing after two-handle save", key)
		}
	}

	// Also stress concurrent saves from multiple independent handles in parallel.
	const workers = 6
	const perWorker = 10
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			h, err := OpenVectorCache(dir, 0)
			if err != nil {
				errs <- err
				return
			}
			for i := 0; i < perWorker; i++ {
				if err := h.Put("m", KindSimilarity, fmt.Sprintf("w%d-k%d", w, i), hotVec(4, i)); err != nil {
					errs <- err
					return
				}
			}
			if err := h.Save(); err != nil {
				errs <- err
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent handle save failed: %v", err)
	}
	final := openVC(t, dir, 0)
	wantTotal := 4 + workers*perWorker
	if final.Len() != wantTotal {
		t.Fatalf("final cache has %d entries, want %d", final.Len(), wantTotal)
	}
	for w := 0; w < workers; w++ {
		for i := 0; i < perWorker; i++ {
			k := fmt.Sprintf("w%d-k%d", w, i)
			if !final.Has("m", KindSimilarity, k) {
				t.Errorf("concurrent key %q lost", k)
			}
		}
	}
}

func TestVectorCacheSaveLockTimeoutAndSeparateLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "semantic")
	c := openVC(t, dir, 0)
	if err := c.Put("m", KindSimilarity, "initial", hotVec(4, 0)); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}

	// Hold semantic-vectors.lock externally and verify Save fails without overwriting.
	oldWait := vectorLockWait
	vectorLockWait = 120 * time.Millisecond
	t.Cleanup(func() { vectorLockWait = oldWait })

	lockPath := filepath.Join(dir, vectorLockFileName)
	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := filelock.TryLock(f, true); err != nil {
		f.Close()
		t.Fatalf("acquire test lock: %v", err)
	}

	c2 := openVC(t, dir, 0)
	if err := c2.Put("m", KindSimilarity, "blocked-key", hotVec(4, 1)); err != nil {
		f.Close()
		t.Fatal(err)
	}
	err = c2.Save()
	_ = filelock.Unlock(f)
	_ = f.Close()
	if !errors.Is(err, ErrVectorCacheBusy) || !errors.Is(err, ErrCache) {
		t.Fatalf("Save while locked = %v, want ErrVectorCacheBusy (wrapping ErrCache)", err)
	}
	// On-disk file must not have been overwritten while locked.
	check := openVC(t, dir, 0)
	if check.Has("m", KindSimilarity, "blocked-key") {
		t.Fatal("blocked-key was written despite semantic-vectors.lock being held")
	}

	// Holding semantic.lock (Matcher.Warm's lock) must NOT block VectorCache.Save.
	semLock, err := os.OpenFile(filepath.Join(dir, lockFileName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer semLock.Close()
	if err := filelock.TryLock(semLock, true); err != nil {
		t.Fatalf("acquire semantic.lock: %v", err)
	}
	defer func() { _ = filelock.Unlock(semLock) }()

	if err := c2.Save(); err != nil {
		t.Fatalf("Save blocked on semantic.lock: %v", err)
	}
	check2 := openVC(t, dir, 0)
	if !check2.Has("m", KindSimilarity, "initial") || !check2.Has("m", KindSimilarity, "blocked-key") {
		t.Fatal("retry Save after unlock did not persist both keys")
	}
}

func TestVectorCacheHasAndModels(t *testing.T) {
	c := openVC(t, t.TempDir(), 0)
	if got := c.Models(""); len(got) != 0 {
		t.Fatalf("empty cache models = %v", got)
	}
	_ = c.Put("tessl/embeddinggemma-2@rev1/f32/d768", KindSimilarity, "a", hotVec(4, 0))
	_ = c.Put("tessl/embeddinggemma-2@rev2/f32/d768", KindSimilarity, "b", hotVec(4, 1))
	if !c.Has("tessl/embeddinggemma-2@rev1/f32/d768", KindSimilarity, "a") {
		t.Error("Has returned false for stored key")
	}
	if c.Has("tessl/embeddinggemma-2@rev1/f32/d768", KindQuery, "a") {
		t.Error("Has returned true for wrong kind")
	}
	if got := c.Models("tessl/embeddinggemma-2@rev1/"); !slices.Equal(got, []string{"tessl/embeddinggemma-2@rev1/f32/d768"}) {
		t.Errorf("Models(rev1) = %v", got)
	}
	if got := c.Models(""); len(got) != 2 {
		t.Errorf("Models(\"\") = %v, want 2", got)
	}
}

func TestVectorCacheGetReadOnly(t *testing.T) {
	c := openVC(t, t.TempDir(), 0)
	if v, ok := c.GetReadOnly("m", KindSimilarity, "missing"); ok || v != nil {
		t.Fatalf("missing key: v=%v ok=%v", v, ok)
	}
	if v, ok := c.GetReadOnly("", KindSimilarity, "x"); ok || v != nil {
		t.Fatalf("empty model: v=%v ok=%v", v, ok)
	}
	if err := c.Put("m", KindSimilarity, "hello", []float32{3, 4}); err != nil {
		t.Fatal(err)
	}
	v1, ok := c.GetReadOnly("m", KindSimilarity, "hello")
	if !ok || len(v1) != 2 {
		t.Fatalf("GetReadOnly: v=%v ok=%v", v1, ok)
	}
	v2, ok := c.GetReadOnly("m", KindSimilarity, "hello")
	if !ok || &v1[0] != &v2[0] {
		t.Fatal("GetReadOnly copied the vector instead of returning the cached slice")
	}
	copied, ok := c.Get("m", KindSimilarity, "hello")
	if !ok || &copied[0] == &v1[0] {
		t.Fatal("Get did not return a defensive copy")
	}

	// CachedDupVectorReadOnly returns zero-copy slice and handles edge inputs.
	if _, ok := CachedDupVectorReadOnly(nil, "m", "T", "desc"); ok {
		t.Fatal("nil cache hit")
	}
	if _, ok := CachedDupVectorReadOnly(c, "", "T", "desc"); ok {
		t.Fatal("empty model hit")
	}
	if _, ok := CachedDupVectorReadOnly(c, "m", "T", "   "); ok {
		t.Fatal("blank desc hit")
	}
	if err := c.Put("m", KindSimilarity, DupText("Eng", "Build Go services."), []float32{1, 0}); err != nil {
		t.Fatal(err)
	}
	r1, ok := CachedDupVectorReadOnly(c, "m", "Eng", "Build Go services.")
	r2, ok2 := CachedDupVectorReadOnly(c, "m", "Eng", "Build Go services.")
	if !ok || !ok2 || &r1[0] != &r2[0] {
		t.Fatalf("CachedDupVectorReadOnly did not return zero-copy slice: ok=%v ok2=%v", ok, ok2)
	}

	// Concurrent readers and writers must be race-free under RWMutex.
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := range 50 {
				if g == 0 {
					_ = c.Put("m", KindSimilarity, fmt.Sprintf("k-%d", i), hotVec(8, i))
				} else {
					_, _ = c.GetReadOnly("m", KindSimilarity, "hello")
					_ = c.Has("m", KindSimilarity, "hello")
					_ = c.Len()
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestVectorCacheJournalRoundTripParity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "semantic")
	snapPath := filepath.Join(dir, vectorsFileName)
	journalPath := filepath.Join(dir, vectorsJournalFileName)

	// 1. Seed initial baseline snapshot.
	c := openVC(t, dir, 0)
	baseVec := []float32{0.1234567, -0.7654321, 0.33333334, 0.5432109}
	if err := c.Put("m", KindSimilarity, "baseline", baseVec); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	baseStored, ok := c.Get("m", KindSimilarity, "baseline")
	if !ok {
		t.Fatal("baseline missing after initial Save")
	}
	snapBefore, err := os.Stat(snapPath)
	if err != nil {
		t.Fatalf("stat snapshot: %v", err)
	}

	// 2. Append incremental vectors to the binary journal without rewriting the JSON snapshot.
	incInputs := map[string][]float32{
		"journal-a": {0.25, -0.5, 0.75, -0.125, 0.0625, 0.875, -0.3125, 0.4375},
		"journal-b": {-1.5, 2.25, -3.75, 4.125, 0.00012207031, -0.99999994, 0.5, 0.25},
		"journal-c": {1e-7, -1e-7, 1.0, -0.5, 0.25, -0.125, 0.0625, -0.03125},
	}
	expected := map[string][]float32{"baseline": baseStored}
	for k, v := range incInputs {
		if err := c.Put("m", KindSimilarity, k, v); err != nil {
			t.Fatal(err)
		}
		got, ok := c.Get("m", KindSimilarity, k)
		if !ok {
			t.Fatalf("%s missing after Put", k)
		}
		expected[k] = got
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}

	// Snapshot file must be untouched; journal file must have grown past the header.
	snapAfterInc, err := os.Stat(snapPath)
	if err != nil {
		t.Fatalf("stat snapshot after incremental save: %v", err)
	}
	if !os.SameFile(snapBefore, snapAfterInc) || snapBefore.Size() != snapAfterInc.Size() {
		t.Fatalf("incremental save rewrote semantic-vectors.json (size %d -> %d)", snapBefore.Size(), snapAfterInc.Size())
	}
	jAfterInc, err := os.Stat(journalPath)
	if err != nil || jAfterInc.Size() <= vecJournalHdrSize {
		t.Fatalf("expected non-empty journal after incremental save, stat=%v err=%v", jAfterInc, err)
	}

	// Reopen from snapshot + journal and verify bit-for-bit float32 parity.
	assertBitParity := func(label string, vc *VectorCache) {
		t.Helper()
		for k, want := range expected {
			got, ok := vc.Get("m", KindSimilarity, k)
			if !ok {
				t.Fatalf("%s: key %q missing", label, k)
			}
			if len(got) != len(want) {
				t.Fatalf("%s: key %q len=%d, want %d", label, k, len(got), len(want))
			}
			for i := range want {
				if math.Float32bits(got[i]) != math.Float32bits(want[i]) {
					t.Fatalf("%s: key %q[%d] bits=%#08x, want %#08x", label, k, i, math.Float32bits(got[i]), math.Float32bits(want[i]))
				}
			}
		}
	}
	reopenedJournal := openVC(t, dir, 0)
	assertBitParity("journal replay", reopenedJournal)

	// 3. Trigger compaction and verify bit-for-bit parity from compacted JSON snapshot.
	oldMaxRecs := vectorJournalMaxRecords
	vectorJournalMaxRecords = 2
	t.Cleanup(func() { vectorJournalMaxRecords = oldMaxRecs })

	compactVec := []float32{0.6, -0.8, 0.1, -0.2, 0.3, -0.4, 0.5, -0.7}
	if err := reopenedJournal.Put("m", KindSimilarity, "compact-trigger", compactVec); err != nil {
		t.Fatal(err)
	}
	expected["compact-trigger"], _ = reopenedJournal.Get("m", KindSimilarity, "compact-trigger")
	if err := reopenedJournal.Save(); err != nil {
		t.Fatal(err)
	}

	snapAfterCompact, err := os.Stat(snapPath)
	if err != nil {
		t.Fatalf("stat snapshot after compaction: %v", err)
	}
	if os.SameFile(snapBefore, snapAfterCompact) {
		t.Fatal("compaction did not replace semantic-vectors.json")
	}
	jAfterCompact, err := os.Stat(journalPath)
	if err != nil || jAfterCompact.Size() != vecJournalHdrSize {
		t.Fatalf("expected reset empty journal (%d bytes) after compaction, got %v err=%v", vecJournalHdrSize, jAfterCompact, err)
	}

	reopenedCompact := openVC(t, dir, 0)
	assertBitParity("compacted snapshot", reopenedCompact)
}

func TestVectorCacheJournalTornTail(t *testing.T) {
	seedWithJournal := func(t *testing.T) (dir, journalPath string, validOff int64) {
		t.Helper()
		dir = filepath.Join(t.TempDir(), "semantic")
		journalPath = filepath.Join(dir, vectorsJournalFileName)
		c := openVC(t, dir, 0)
		if err := c.Put("m", KindSimilarity, "base", hotVec(8, 0)); err != nil {
			t.Fatal(err)
		}
		if err := c.Save(); err != nil {
			t.Fatal(err)
		}
		if err := c.Put("m", KindSimilarity, "good-1", hotVec(8, 1)); err != nil {
			t.Fatal(err)
		}
		if err := c.Put("m", KindSimilarity, "good-2", hotVec(8, 2)); err != nil {
			t.Fatal(err)
		}
		if err := c.Save(); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(journalPath)
		if err != nil {
			t.Fatal(err)
		}
		validOff = fi.Size()

		if err := c.Put("m", KindSimilarity, "tail-victim", hotVec(8, 3)); err != nil {
			t.Fatal(err)
		}
		if err := c.Save(); err != nil {
			t.Fatal(err)
		}
		return dir, journalPath, validOff
	}

	t.Run("truncated final bytes", func(t *testing.T) {
		dir, journalPath, _ := seedWithJournal(t)
		raw, err := os.ReadFile(journalPath)
		if err != nil {
			t.Fatal(err)
		}
		// Truncate 7 bytes off the end of the last record.
		if err := os.WriteFile(journalPath, raw[:len(raw)-7], 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := OpenVectorCache(dir, 0)
		if err != nil {
			t.Fatalf("OpenVectorCache on truncated tail returned error: %v", err)
		}
		for _, k := range []string{"base", "good-1", "good-2"} {
			if !c.Has("m", KindSimilarity, k) {
				t.Errorf("valid key %q lost after torn tail recovery", k)
			}
		}
		if c.Has("m", KindSimilarity, "tail-victim") {
			t.Error("truncated tail record should not have been replayed")
		}
		// Subsequent SaveContext must truncate the torn tail and persist cleanly.
		if err := c.Put("m", KindSimilarity, "after-recovery", hotVec(8, 4)); err != nil {
			t.Fatal(err)
		}
		if err := c.Save(); err != nil {
			t.Fatalf("Save after torn tail failed: %v", err)
		}
		c2 := openVC(t, dir, 0)
		for _, k := range []string{"base", "good-1", "good-2", "after-recovery"} {
			if !c2.Has("m", KindSimilarity, k) {
				t.Errorf("key %q missing after recovery Save", k)
			}
		}
	})

	t.Run("corrupted trailing crc32", func(t *testing.T) {
		dir, journalPath, _ := seedWithJournal(t)
		raw, err := os.ReadFile(journalPath)
		if err != nil {
			t.Fatal(err)
		}
		// Flip bits in the trailing CRC32 of the last record.
		raw[len(raw)-1] ^= 0xff
		if err := os.WriteFile(journalPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := OpenVectorCache(dir, 0)
		if err != nil {
			t.Fatalf("OpenVectorCache on corrupted trailing CRC32 returned error: %v", err)
		}
		for _, k := range []string{"base", "good-1", "good-2"} {
			if !c.Has("m", KindSimilarity, k) {
				t.Errorf("valid key %q lost after bad trailing CRC32", k)
			}
		}
		if c.Has("m", KindSimilarity, "tail-victim") {
			t.Error("record with corrupted trailing CRC32 should not have been replayed")
		}
		if err := c.Put("m", KindSimilarity, "after-crc-recovery", hotVec(8, 5)); err != nil {
			t.Fatal(err)
		}
		if err := c.Save(); err != nil {
			t.Fatalf("Save after corrupted trailing CRC32 failed: %v", err)
		}
		c2 := openVC(t, dir, 0)
		for _, k := range []string{"base", "good-1", "good-2", "after-crc-recovery"} {
			if !c2.Has("m", KindSimilarity, k) {
				t.Errorf("key %q missing after CRC recovery Save", k)
			}
		}
	})

	t.Run("mid-journal corruption fails closed", func(t *testing.T) {
		dir, journalPath, validOff := seedWithJournal(t)
		raw, err := os.ReadFile(journalPath)
		if err != nil {
			t.Fatal(err)
		}
		// Flip a byte inside an earlier record (before tail-victim).
		raw[validOff-2] ^= 0xff
		if err := os.WriteFile(journalPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenVectorCache(dir, 0); !errors.Is(err, ErrCache) {
			t.Fatalf("mid-journal corruption got %v, want ErrCache", err)
		}
	})

	t.Run("torn journal header recovers cleanly", func(t *testing.T) {
		dir, journalPath, _ := seedWithJournal(t)
		// Leave only the first 6 bytes of the magic header.
		if err := os.WriteFile(journalPath, []byte(vecJournalMagic[:6]), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := OpenVectorCache(dir, 0)
		if err != nil {
			t.Fatalf("OpenVectorCache on torn header returned error: %v", err)
		}
		if !c.Has("m", KindSimilarity, "base") {
			t.Fatal("baseline entry missing after torn journal header")
		}
		if err := c.Put("m", KindSimilarity, "fresh-after-torn-hdr", hotVec(8, 6)); err != nil {
			t.Fatal(err)
		}
		if err := c.Save(); err != nil {
			t.Fatalf("Save after torn header failed: %v", err)
		}
		c2 := openVC(t, dir, 0)
		if !c2.Has("m", KindSimilarity, "base") || !c2.Has("m", KindSimilarity, "fresh-after-torn-hdr") {
			t.Fatal("entries missing after torn header recovery Save")
		}
	})
}

func TestVectorCacheJournalConcurrentWriters(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "semantic")
	oldMaxRecs := vectorJournalMaxRecords
	vectorJournalMaxRecords = 5 // force frequent generation-bumping compactions
	t.Cleanup(func() { vectorJournalMaxRecords = oldMaxRecs })

	// Seed baseline snapshot.
	seed := openVC(t, dir, 0)
	if err := seed.Put("m", KindSimilarity, "seed", hotVec(8, 0)); err != nil {
		t.Fatal(err)
	}
	if err := seed.Save(); err != nil {
		t.Fatal(err)
	}

	// Two handles interleave incremental appends and a generation-bumping compaction.
	h1 := openVC(t, dir, 0)
	h2 := openVC(t, dir, 0)

	// Incremental appends from h1 and h2.
	for i := range 3 {
		if err := h1.Put("m", KindSimilarity, fmt.Sprintf("h1-inc-%d", i), hotVec(8, i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := h1.Save(); err != nil {
		t.Fatalf("h1 incremental save: %v", err)
	}

	for i := range 2 {
		if err := h2.Put("m", KindSimilarity, fmt.Sprintf("h2-inc-%d", i), hotVec(8, i+3)); err != nil {
			t.Fatal(err)
		}
	}
	if err := h2.Save(); err != nil {
		t.Fatalf("h2 incremental save: %v", err)
	}

	// h1 triggers compaction (journal already at 5 records).
	if err := h1.Put("m", KindSimilarity, "h1-compact-trigger", hotVec(8, 6)); err != nil {
		t.Fatal(err)
	}
	if err := h1.Save(); err != nil {
		t.Fatalf("h1 compact save: %v", err)
	}

	// h2 (still holding stale generation) saves another mutation after h1 compacted.
	if err := h2.Put("m", KindSimilarity, "h2-after-compact", hotVec(8, 7)); err != nil {
		t.Fatal(err)
	}
	if err := h2.Save(); err != nil {
		t.Fatalf("h2 save after compaction: %v", err)
	}

	// Now stress parallel goroutines across multiple compactions.
	const workers = 4
	const rounds = 4
	var wg sync.WaitGroup
	errs := make(chan error, workers*rounds)
	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			h, err := OpenVectorCache(dir, 0)
			if err != nil {
				errs <- err
				return
			}
			for r := range rounds {
				k := fmt.Sprintf("par-w%d-r%d", w, r)
				if err := h.Put("m", KindSimilarity, k, hotVec(8, w+r)); err != nil {
					errs <- err
					return
				}
				if err := h.Save(); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("parallel writer failed: %v", err)
	}

	final := openVC(t, dir, 0)
	wantKeys := []string{
		"seed", "h1-inc-0", "h1-inc-1", "h1-inc-2",
		"h2-inc-0", "h2-inc-1", "h1-compact-trigger", "h2-after-compact",
	}
	for w := range workers {
		for r := range rounds {
			wantKeys = append(wantKeys, fmt.Sprintf("par-w%d-r%d", w, r))
		}
	}
	if final.Len() != len(wantKeys) {
		t.Fatalf("final Len() = %d, want %d", final.Len(), len(wantKeys))
	}
	for _, k := range wantKeys {
		if !final.Has("m", KindSimilarity, k) {
			t.Errorf("key %q lost across concurrent appends and compactions", k)
		}
	}
}

func TestVectorCacheJournalRefreshAndLegacyV1(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "semantic")
	snapPath := filepath.Join(dir, vectorsFileName)
	journalPath := filepath.Join(dir, vectorsJournalFileName)

	// 1. Write a legacy v1 semantic-vectors.json with no "generation" field and no journal.
	k0, _ := vectorKey("m", KindSimilarity, "legacy-0")
	legacyJSON := fmt.Sprintf(`{"version":1,"next_seq":1,"entries":{%q:{"v":%q,"s":0}}}`, k0, encodeVec([]float32{1, 0}))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	reader := openVC(t, dir, 0)
	if !reader.Has("m", KindSimilarity, "legacy-0") {
		t.Fatal("failed to read legacy v1 semantic-vectors.json")
	}

	// 2. Writer appends to journal on top of legacy v1 snapshot; reader tails via Refresh().
	writer := openVC(t, dir, 0)
	if err := writer.Put("m", KindSimilarity, "inc-1", []float32{0, 1}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Save(); err != nil {
		t.Fatal(err)
	}
	if err := reader.Refresh(); err != nil {
		t.Fatalf("reader.Refresh after journal append: %v", err)
	}
	if !reader.Has("m", KindSimilarity, "inc-1") {
		t.Fatal("reader.Refresh did not tail newly appended journal record")
	}

	// 3. Writer compacts; reader picks up new generation via Refresh() while keeping unsaved local Put.
	oldMaxRecs := vectorJournalMaxRecords
	vectorJournalMaxRecords = 1
	t.Cleanup(func() { vectorJournalMaxRecords = oldMaxRecs })

	if err := reader.Put("m", KindSimilarity, "reader-unsaved", []float32{0.6, 0.8}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Put("m", KindSimilarity, "compacted-2", []float32{1, 0}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Save(); err != nil {
		t.Fatal(err)
	}
	if err := reader.Refresh(); err != nil {
		t.Fatalf("reader.Refresh after compaction: %v", err)
	}
	for _, k := range []string{"legacy-0", "inc-1", "compacted-2", "reader-unsaved"} {
		if !reader.Has("m", KindSimilarity, k) {
			t.Errorf("key %q missing after Refresh across compaction", k)
		}
	}

	// 4. ResetVectorCache removes both snapshot and journal.
	if err := ResetVectorCache(dir); err != nil {
		t.Fatalf("ResetVectorCache: %v", err)
	}
	if _, err := os.Stat(snapPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("semantic-vectors.json still exists after ResetVectorCache: %v", err)
	}
	if _, err := os.Stat(journalPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("semantic-vectors.journal still exists after ResetVectorCache: %v", err)
	}
}
