package main

import (
	"context"
	"errors"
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
// the same identity; a failed read is not cached; reload forgets the identity.
// (Was the jarvisOwnerStrings test; ownerIdentity is the one cache now.)
func TestOwnerIdentityReadsJarvisOnceUnderConcurrency(t *testing.T) {
	store := &slowJarvisStore{
		inner: &afJarvisStore{
			keys:   []string{"given_name", "website"},
			values: map[string]string{"given_name": "Zqoncegiven", "website": "zqonceportfolio"},
		},
		delay: 50 * time.Millisecond,
	}
	setFakeJarvis(t, store, 5*time.Second)

	t.Run("failure is not cached", func(t *testing.T) {
		w := &wired{stateDir: t.TempDir()}
		store.fail.Store(true)
		if _, err := w.ownerIdentity(context.Background()); err == nil {
			t.Fatal("a failed Jarvis read returned no error")
		}
		store.fail.Store(false)
		got, err := w.ownerIdentity(context.Background())
		if err != nil || !got.HasIdentifying("hello Zqoncegiven") {
			t.Fatalf("retry after a failure: %v, %v", got, err)
		}
	})

	t.Run("concurrent first callers", func(t *testing.T) {
		store.listCalls.Store(0)
		w := &wired{stateDir: t.TempDir()}
		const callers = 8
		results := make([]*ownerIdentity, callers)
		errs := make([]error, callers)
		var wg sync.WaitGroup
		for i := range callers {
			wg.Go(func() { results[i], errs[i] = w.ownerIdentity(context.Background()) })
		}
		wg.Wait()
		if n := store.listCalls.Load(); n != 1 {
			t.Errorf("Jarvis was read %d times by %d concurrent callers, want once", n, callers)
		}
		for i := range callers {
			if errs[i] != nil {
				t.Fatalf("caller %d: %v", i, errs[i])
			}
			if results[i] != results[0] || !results[i].HasIdentifying("see zqonceportfolio") {
				t.Errorf("caller %d got a different or empty identity", i)
			}
		}
		if _, err := w.ownerIdentity(context.Background()); err != nil {
			t.Fatal(err)
		}
		if n := store.listCalls.Load(); n != 1 {
			t.Errorf("a cached read went to Jarvis again (%d reads)", n)
		}
		w.reload(w.cfg)
		if _, err := w.ownerIdentity(context.Background()); err != nil {
			t.Fatal(err)
		}
		if n := store.listCalls.Load(); n != 2 {
			t.Errorf("reload kept the old identity (%d reads, want 2)", n)
		}
	})
}
