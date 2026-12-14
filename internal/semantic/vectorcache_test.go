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

func TestDecodeAnyVecParity(t *testing.T) {
	// Valid vectors with diverse bit patterns (including negative values and -0.0).
	validVecs := [][]float32{
		{1},
		{0.6, 0.8},
		{-0.5, 0.5, float32(math.Copysign(0, -1)), 0.70710677},
		hotVec(768, 42),
	}
	for idx, want := range validVecs {
		wire := encodeVec(want)
		gotAny, err := decodeAnyVec(wire)
		if err != nil {
			t.Fatalf("valid[%d] decodeAnyVec: %v", idx, err)
		}
		gotFixed, err := decodeVec(wire, len(want))
		if err != nil {
			t.Fatalf("valid[%d] decodeVec: %v", idx, err)
		}
		gotScratch, _, _, err := decodeAnyVecScratch(wire, nil, nil)
		if err != nil {
			t.Fatalf("valid[%d] decodeAnyVecScratch: %v", idx, err)
		}
		if len(gotAny) != len(want) || len(gotFixed) != len(want) || len(gotScratch) != len(want) {
			t.Fatalf("valid[%d] len mismatch: any=%d fixed=%d scratch=%d want=%d", idx, len(gotAny), len(gotFixed), len(gotScratch), len(want))
		}
		for i := range want {
			wb := math.Float32bits(want[i])
			if math.Float32bits(gotAny[i]) != wb || math.Float32bits(gotFixed[i]) != wb || math.Float32bits(gotScratch[i]) != wb {
				t.Fatalf("valid[%d][%d] bit mismatch: any=%#x fixed=%#x scratch=%#x want=%#x",
					idx, i, math.Float32bits(gotAny[i]), math.Float32bits(gotFixed[i]), math.Float32bits(gotScratch[i]), wb)
			}
		}
	}

	// Error cases where both decodeAnyVec and decodeVec must fail with matching reasons.
	tooWide := make([]float32, maxVectorDim+1)
	tooWide[0] = 1
	badCases := []struct {
		name      string
		wire      string
		fixedDim  int
		sameError bool
	}{
		{"malformed base64", "!!!!", 1, true},
		{"empty", "", 1, false},
		{"odd length 3 bytes", "AAAA", 1, false},
		{"nan", encodeVec([]float32{float32(math.NaN()), 1}), 2, true},
		{"pos inf", encodeVec([]float32{float32(math.Inf(1)), 0}), 2, true},
		{"neg inf", encodeVec([]float32{float32(math.Inf(-1)), 1}), 2, true},
		{"zero vector", encodeVec([]float32{0, 0, 0}), 3, true},
		{"above maxVectorDim", encodeVec(tooWide), maxVectorDim, false},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, errAny := decodeAnyVec(tc.wire)
			_, _, _, errScratch := decodeAnyVecScratch(tc.wire, nil, nil)
			_, errFixed := decodeVec(tc.wire, tc.fixedDim)
			if errAny == nil || errScratch == nil || errFixed == nil {
				t.Fatalf("expected errors: any=%v scratch=%v fixed=%v", errAny, errScratch, errFixed)
			}
			if errAny.Error() != errScratch.Error() {
				t.Errorf("decodeAnyVec=%q != decodeAnyVecScratch=%q", errAny.Error(), errScratch.Error())
			}
			if tc.sameError && errAny.Error() != errFixed.Error() {
				t.Errorf("decodeAnyVec=%q != decodeVec=%q", errAny.Error(), errFixed.Error())
			}
		})
	}
}

func TestVectorCacheSaveSkipsReloadWhenUnchanged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "semantic")
	c := openVC(t, dir, 0)
	if err := c.Put("m", KindSimilarity, "k0", hotVec(8, 0)); err != nil {
		t.Fatal(err)
	}
	before := vectorCacheLoads.Load()
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	if loads := vectorCacheLoads.Load() - before; loads != 0 {
		t.Fatalf("first Save on unchanged missing file performed %d loads, want 0", loads)
	}

	// Consecutive saves from the same handle must perform zero reloads.
	for i := 1; i <= 5; i++ {
		if err := c.Put("m", KindSimilarity, fmt.Sprintf("k%d", i), hotVec(8, i)); err != nil {
			t.Fatal(err)
		}
		before = vectorCacheLoads.Load()
		if err := c.Save(); err != nil {
			t.Fatalf("Save #%d: %v", i, err)
		}
		if loads := vectorCacheLoads.Load() - before; loads != 0 {
			t.Fatalf("consecutive Save #%d performed %d loads, want 0", i, loads)
		}
	}

	// A second handle writes concurrently under semantic-vectors.lock.
	other := openVC(t, dir, 0)
	if err := other.Put("m", KindSimilarity, "from-other", hotVec(8, 7)); err != nil {
		t.Fatal(err)
	}
	if err := other.Save(); err != nil {
		t.Fatal(err)
	}

	// Now c saves a new local key: it must detect the changed file identity,
	// reload once, and merge without losing "from-other".
	if err := c.Put("m", KindSimilarity, "from-c-after-other", hotVec(8, 6)); err != nil {
		t.Fatal(err)
	}
	before = vectorCacheLoads.Load()
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	if loads := vectorCacheLoads.Load() - before; loads != 1 {
		t.Fatalf("Save after concurrent external write performed %d loads, want 1", loads)
	}

	reopened := openVC(t, dir, 0)
	for _, k := range []string{"k0", "k1", "k5", "from-other", "from-c-after-other"} {
		if !reopened.Has("m", KindSimilarity, k) {
			t.Errorf("key %q missing after reload-and-merge save", k)
		}
	}
}

func TestVectorCacheWireStringParity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "semantic")
	c := openVC(t, dir, 0)
	inputs := map[string][]float32{
		"a": {3, 4, -5, 0.25},
		"b": {0.1, -0.2, 0.3, -0.4},
		"c": hotVec(16, 9),
	}
	for k, v := range inputs {
		if err := c.Put("m", KindSimilarity, k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}

	// Reopen, mutate one new key, and save again through the fast path (the
	// file is unchanged since this handle read it), so every stored entry is
	// re-encoded from its decoded vector.
	c2 := openVC(t, dir, 0)
	orig := make(map[string][]float32, len(inputs))
	for k := range inputs {
		v, ok := c2.Get("m", KindSimilarity, k)
		if !ok {
			t.Fatalf("key %q missing after first reopen", k)
		}
		orig[k] = v
	}
	if err := c2.Put("m", KindSimilarity, "d", []float32{-1, 2, -3, 4}); err != nil {
		t.Fatal(err)
	}
	if err := c2.Save(); err != nil {
		t.Fatal(err)
	}
	wantD, ok := c2.Get("m", KindSimilarity, "d")
	if !ok {
		t.Fatal("key d missing")
	}
	orig["d"] = wantD

	// Reopen again and verify exact math.Float32bits parity for every entry.
	c3 := openVC(t, dir, 0)
	for k, want := range orig {
		got, ok := c3.Get("m", KindSimilarity, k)
		if !ok || len(got) != len(want) {
			t.Fatalf("key %q: ok=%v len=%d want=%d", k, ok, len(got), len(want))
		}
		for i := range want {
			if math.Float32bits(got[i]) != math.Float32bits(want[i]) {
				t.Fatalf("key %q[%d]: got %#x, want %#x", k, i, math.Float32bits(got[i]), math.Float32bits(want[i]))
			}
		}
	}
}

func TestVectorCacheReloadIfChanged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "semantic")
	c := openVC(t, dir, 0)
	if err := c.Put("m", KindSimilarity, "k1", hotVec(4, 0)); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}

	// Unchanged file: ReloadIfChanged must do zero loads.
	before := vectorCacheLoads.Load()
	if err := c.ReloadIfChanged(); err != nil {
		t.Fatalf("ReloadIfChanged unchanged: %v", err)
	}
	if loads := vectorCacheLoads.Load() - before; loads != 0 {
		t.Fatalf("ReloadIfChanged on unchanged file performed %d loads, want 0", loads)
	}

	// External write: ReloadIfChanged reloads once and exposes the new key.
	other := openVC(t, dir, 0)
	if err := other.Put("m", KindSimilarity, "external", hotVec(4, 1)); err != nil {
		t.Fatal(err)
	}
	if err := other.Save(); err != nil {
		t.Fatal(err)
	}

	before = vectorCacheLoads.Load()
	if err := c.ReloadIfChanged(); err != nil {
		t.Fatalf("ReloadIfChanged after external write: %v", err)
	}
	if loads := vectorCacheLoads.Load() - before; loads != 1 {
		t.Fatalf("ReloadIfChanged after external write performed %d loads, want 1", loads)
	}
	if !c.Has("m", KindSimilarity, "external") {
		t.Fatal("ReloadIfChanged did not load external key")
	}

	// Corrupt external write: ReloadIfChanged returns ErrCache and keeps prior state intact.
	if err := os.WriteFile(filepath.Join(dir, vectorsFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.ReloadIfChanged(); !errors.Is(err, ErrCache) {
		t.Fatalf("ReloadIfChanged on corrupt file = %v, want ErrCache", err)
	}
	if !c.Has("m", KindSimilarity, "k1") {
		t.Fatal("ReloadIfChanged clobbered in-memory entries on error")
	}
}

func seedBenchVectorCache(b *testing.B, dir string, count, dim int) {
	b.Helper()
	c, err := OpenVectorCache(dir, count)
	if err != nil {
		b.Fatal(err)
	}
	v := make([]float32, dim)
	for i := 0; i < count; i++ {
		v[i%dim] = 1
		v[(i*7+1)%dim] = float32(i%13 + 1)
		if err := c.Put("bench-model", KindSimilarity, fmt.Sprintf("bench-text-%06d", i), v); err != nil {
			b.Fatal(err)
		}
		v[i%dim] = 0
		v[(i*7+1)%dim] = 0
	}
	if err := c.Save(); err != nil {
		b.Fatal(err)
	}
}

func BenchmarkVectorCacheOpen(b *testing.B) {
	const (
		count = 25000
		dim   = 768
	)
	dir := filepath.Join(b.TempDir(), "semantic")
	seedBenchVectorCache(b, dir, count, dim)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c, err := OpenVectorCache(dir, count)
		if err != nil {
			b.Fatal(err)
		}
		if c.Len() != count {
			b.Fatalf("Len() = %d, want %d", c.Len(), count)
		}
	}
}

func BenchmarkVectorCacheSaveUnchanged(b *testing.B) {
	const (
		count     = 25000
		dim       = 768
		mutations = 10
	)
	dir := filepath.Join(b.TempDir(), "semantic")
	seedBenchVectorCache(b, dir, count, dim)

	c, err := OpenVectorCache(dir, count)
	if err != nil {
		b.Fatal(err)
	}
	mutVecs := make([][]float32, mutations)
	for j := 0; j < mutations; j++ {
		v := make([]float32, dim)
		v[j%dim] = 1
		v[(j*11+3)%dim] = 2
		mutVecs[j] = v
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for j := 0; j < mutations; j++ {
			mutVecs[j][(i+j)%dim] = float32((i % 17) + 1)
			if err := c.Put("bench-model", KindSimilarity, fmt.Sprintf("bench-text-%06d", j), mutVecs[j]); err != nil {
				b.Fatal(err)
			}
			mutVecs[j][(i+j)%dim] = 0
		}
		if err := c.Save(); err != nil {
			b.Fatal(err)
		}
	}
}
