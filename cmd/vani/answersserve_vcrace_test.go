package main

import (
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/semantic"
)

// Concurrent requests share one vector cache: the first opens it, the rest wait and reuse that handle
// instead of each opening (and possibly resetting) the file and overwriting the shared pointer.
func TestAnswersServerVectorCacheOpensOnceUnderConcurrentRequests(t *testing.T) {
	stateDir, _ := similarSetup(t)
	var opens atomic.Int32
	oldOpen := openVectorCache
	openVectorCache = func(d string, max int) (*semantic.VectorCache, error) {
		opens.Add(1)
		time.Sleep(20 * time.Millisecond) // widen the window two unserialized opens would race in
		return semantic.OpenVectorCache(d, max)
	}
	t.Cleanup(func() { openVectorCache = oldOpen })

	s := newAnswersServer(&env{stateDir: stateDir, stdout: io.Discard, stderr: io.Discard}, similarDefaultTimeout, io.Discard)
	const n = 8
	got := make([]*semantic.VectorCache, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			got[i], _ = s.vectorCache()
		})
	}
	close(start)
	wg.Wait()
	if o := opens.Load(); o != 1 {
		t.Fatalf("%d concurrent requests opened the vector cache %d times, want 1", n, o)
	}
	for i, vc := range got {
		if vc == nil || vc != got[0] {
			t.Fatalf("request %d got cache %p, want the shared %p", i, vc, got[0])
		}
	}
}
