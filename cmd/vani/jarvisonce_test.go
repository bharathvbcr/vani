package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// slowJarvisStore is a Jarvis contact store whose List takes a while, so
// concurrent first callers overlap the read.
type slowJarvisStore struct {
	inner     *afJarvisStore
	delay     time.Duration
	fail      atomic.Bool
	listCalls atomic.Int32
}

func (s *slowJarvisStore) List(ctx context.Context) ([]string, error) {
	s.listCalls.Add(1)
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if s.fail.Load() {
		return nil, errors.New("jarvis down")
	}
	return s.inner.List(ctx)
}

func (s *slowJarvisStore) Get(ctx context.Context, key string) (string, error) {
	return s.inner.Get(ctx, key)
}

// Concurrent first callers of one wired value read Jarvis once and all get
// the same strings; a failed read is not cached.
func TestJarvisOwnerStringsReadsJarvisOnceUnderConcurrency(t *testing.T) {
	store := &slowJarvisStore{
		inner: &afJarvisStore{
			keys:   []string{"given_name", "website"},
			values: map[string]string{"given_name": "Zqoncegiven", "website": "zqonceportfolio"},
		},
		delay: 50 * time.Millisecond,
	}
	setFakeJarvis(t, store, 5*time.Second)

	t.Run("failure is not cached", func(t *testing.T) {
		w := &wired{}
		store.fail.Store(true)
		if _, err := w.jarvisOwnerStrings(context.Background()); err == nil {
			t.Fatal("a failed Jarvis read returned no error")
		}
		store.fail.Store(false)
		got, err := w.jarvisOwnerStrings(context.Background())
		if err != nil || len(got) == 0 {
			t.Fatalf("retry after a failure: %v, %v", got, err)
		}
	})

	t.Run("concurrent first callers", func(t *testing.T) {
		store.listCalls.Store(0)
		w := &wired{}
		const callers = 8
		results := make([][]string, callers)
		errs := make([]error, callers)
		var wg sync.WaitGroup
		for i := range callers {
			wg.Go(func() { results[i], errs[i] = w.jarvisOwnerStrings(context.Background()) })
		}
		wg.Wait()
		if n := store.listCalls.Load(); n != 1 {
			t.Errorf("Jarvis was read %d times by %d concurrent callers, want once", n, callers)
		}
		for i := range callers {
			if errs[i] != nil {
				t.Fatalf("caller %d: %v", i, errs[i])
			}
			if len(results[i]) == 0 || !slices.Equal(results[i], results[0]) {
				t.Errorf("caller %d got %v, want %v", i, results[i], results[0])
			}
		}
		// Callers get copies: changing one does not change the cache.
		results[0][0] = "changed"
		again, _ := w.jarvisOwnerStrings(context.Background())
		if again[0] == "changed" {
			t.Error("the cached strings were shared with a caller")
		}
		if n := store.listCalls.Load(); n != 1 {
			t.Errorf("a cached read went to Jarvis again (%d reads)", n)
		}
	})
}
