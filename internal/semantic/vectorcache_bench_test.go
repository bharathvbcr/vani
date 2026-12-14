package semantic

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func benchVec768(seed int) []float32 {
	const dim = 768
	v := make([]float32, dim)
	var sq float64
	for i := range v {
		x := float32(math.Sin(float64(seed*31+i+1) * 0.01))
		v[i] = x
		sq += float64(x) * float64(x)
	}
	inv := float32(1.0 / math.Sqrt(sq))
	for i := range v {
		v[i] *= inv
	}
	return v
}

func seedBenchVectorCache(b *testing.B, n int) string {
	b.Helper()
	dir := filepath.Join(b.TempDir(), "semantic")
	c, err := OpenVectorCache(dir, DefaultVectorEntries)
	if err != nil {
		b.Fatal(err)
	}
	// Pre-generate a small pool of distinct 768-dim unit vectors to keep setup fast.
	const poolSize = 64
	pool := make([][]float32, poolSize)
	for i := range pool {
		pool[i] = benchVec768(i)
	}
	for i := range n {
		if err := c.Put("bench-model", KindSimilarity, fmt.Sprintf("bench-text-%06d", i), pool[i%poolSize]); err != nil {
			b.Fatal(err)
		}
	}
	if err := c.Save(); err != nil {
		b.Fatal(err)
	}
	return dir
}

func BenchmarkVectorCacheOpen(b *testing.B) {
	dir := seedBenchVectorCache(b, DefaultVectorEntries)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		c, err := OpenVectorCache(dir, DefaultVectorEntries)
		if err != nil {
			b.Fatal(err)
		}
		if c.Len() != DefaultVectorEntries {
			b.Fatalf("Len() = %d, want %d", c.Len(), DefaultVectorEntries)
		}
	}
}

func BenchmarkVectorCacheSaveIncremental(b *testing.B) {
	dir := seedBenchVectorCache(b, DefaultVectorEntries)
	c, err := OpenVectorCache(dir, DefaultVectorEntries)
	if err != nil {
		b.Fatal(err)
	}
	mutVecs := make([][]float32, 10)
	for i := range mutVecs {
		mutVecs[i] = benchVec768(1000 + i)
	}
	snapPath := filepath.Join(dir, vectorsFileName)
	journalPath := filepath.Join(dir, "semantic-vectors.journal")

	fileSize := func(p string) int64 {
		fi, err := os.Stat(p)
		if err != nil {
			return 0
		}
		return fi.Size()
	}
	fileInfo := func(p string) os.FileInfo {
		fi, err := os.Stat(p)
		if err != nil {
			return nil
		}
		return fi
	}

	var totalDiskBytes int64
	b.ReportAllocs()
	b.ResetTimer()
	for iter := range b.N {
		for j := range 10 {
			if err := c.Put("bench-model", KindSimilarity, fmt.Sprintf("inc-mut-%d-%d", iter, j), mutVecs[j]); err != nil {
				b.Fatal(err)
			}
		}
		snapBefore := fileInfo(snapPath)
		jSizeBefore := fileSize(journalPath)
		if err := c.Save(); err != nil {
			b.Fatal(err)
		}
		snapAfter := fileInfo(snapPath)
		jSizeAfter := fileSize(journalPath)
		if snapAfter != nil && (snapBefore == nil || !os.SameFile(snapBefore, snapAfter) || !snapBefore.ModTime().Equal(snapAfter.ModTime())) {
			totalDiskBytes += snapAfter.Size()
		}
		if jSizeAfter > jSizeBefore {
			totalDiskBytes += jSizeAfter - jSizeBefore
		} else if jSizeAfter > 0 && jSizeAfter < jSizeBefore {
			// Journal was compacted and replaced with an empty header.
			totalDiskBytes += jSizeAfter
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(totalDiskBytes)/float64(b.N), "disk-B/op")
}
