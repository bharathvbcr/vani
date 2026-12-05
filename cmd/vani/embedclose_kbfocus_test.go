package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// kbFocusFixture is a semantic config and profile, and a state dir whose
// score cache cannot be opened (the state dir is a regular file). Set
// openEmbedder after it: semanticSetup sets its own.
type kbFocusFixture struct {
	cfg    config.Config
	prof   semantic.Profile
	notDir string
}

func newKBFocusFixture(t *testing.T) kbFocusFixture {
	t.Helper()
	cfgPath, _ := semanticSetup(t)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	prof, err := semanticProfile(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	notDir := filepath.Join(t.TempDir(), "state-is-a-file")
	if err := os.WriteFile(notDir, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	return kbFocusFixture{cfg: cfg, prof: prof, notDir: notDir}
}

// cacheFails calls kbmatchFocus on the fixture and returns its error, how
// long the call took, and the cache error itself (the same open, with no
// close status).
func (f kbFocusFixture) cacheFails(t *testing.T) (error, time.Duration, error) {
	t.Helper()
	cfg, prof, notDir := f.cfg, f.prof, f.notDir
	type res struct {
		err  error
		took time.Duration
	}
	done := make(chan res, 1)
	start := time.Now()
	go func() {
		_, _, ferr := kbmatchFocus(context.Background(), cfg, notDir, prof)
		done <- res{ferr, time.Since(start)}
	}()
	var got res
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("kbmatchFocus did not return within 10s")
	}
	if got.err == nil {
		t.Fatal("kbmatchFocus opened a score cache under a regular file")
	}
	_, _, cacheErr := openScoreCache(semantic.NewFakeEmbedder(8, nil), prof, semanticDir(notDir))
	if cacheErr == nil {
		t.Fatal("setup: the score cache opened under a regular file")
	}
	return got.err, got.took, cacheErr
}

// A score cache that cannot be opened and a model close that fails: the
// returned error keeps the cache error as its cause and names the close.
func TestEmbedCloseKBMatchFocusCacheFailCarriesCloseError(t *testing.T) {
	j := newJoinEmbedder(t)
	j.letGo()
	j.closeErr = errors.New("synthetic focus close failure")
	f := newKBFocusFixture(t)
	openEmbedder = j.opener()
	err, _, cacheErr := f.cacheFails(t)
	if !strings.Contains(err.Error(), cacheErr.Error()) || !strings.Contains(err.Error(), "synthetic focus close failure") {
		t.Fatalf("error %q, want the cache error %q and the close failure", err, cacheErr)
	}
	if errors.Unwrap(err) == nil || !strings.HasPrefix(err.Error(), cacheErr.Error()) ||
		!errors.Is(cacheErr, semantic.ErrCache) || !errors.Is(err, semantic.ErrCache) {
		t.Fatalf("error %q does not wrap the cache error", err)
	}
	if n := j.closes.Load(); n != 1 {
		t.Fatalf("%d closes, want 1", n)
	}
}

// A score cache that cannot be opened and a close slower than
// exitCloseBound: kbmatchFocus returns at the bound with the slow close named,
// and the close's late error still reaches the late-close notes.
func TestEmbedCloseKBMatchFocusCacheFailSlowClose(t *testing.T) {
	notes := &lockedBuffer{}
	t.Cleanup(setEmbedLateCloseNotes(notes))
	j := newJoinEmbedder(t)
	j.letGo()
	j.closeErr = errors.New("synthetic late focus close failure")
	s := newSlowCloser(t, j)
	f := newKBFocusFixture(t)
	openEmbedder = s.opener()
	setExitCloseBound(t, 50*time.Millisecond)
	var rescued atomic.Bool
	rescue := time.AfterFunc(4*time.Second, func() { rescued.Store(true); s.letClose() })
	defer rescue.Stop()
	before := embedLateCloseErrors.Load()

	err, took, cacheErr := f.cacheFails(t)
	if rescued.Load() || took > time.Second {
		t.Fatalf("kbmatchFocus took %v on a slow close (held until the rescue: %v)", took, rescued.Load())
	}
	if !strings.HasPrefix(err.Error(), cacheErr.Error()) || !strings.Contains(err.Error(), errEmbedCloseSlow.Error()) {
		t.Fatalf("error %q, want the cache error and the slow close", err)
	}
	s.letClose()
	waitFor(t, 5*time.Second, "the late close error", func() bool { return embedLateCloseErrors.Load()-before == 1 })
	if !strings.Contains(notes.String(), "synthetic late focus close failure") {
		t.Fatalf("late-close notes %q do not name the close failure", notes.String())
	}
}

// A score cache that cannot be opened and a close that succeeds: the error
// is the cache error, unchanged.
func TestEmbedCloseKBMatchFocusCacheFailCleanClose(t *testing.T) {
	j := newJoinEmbedder(t)
	j.letGo()
	f := newKBFocusFixture(t)
	openEmbedder = j.opener()
	err, _, cacheErr := f.cacheFails(t)
	if err.Error() != cacheErr.Error() {
		t.Fatalf("error %q, want exactly the cache error %q", err, cacheErr)
	}
	if n := j.closes.Load(); n != 1 {
		t.Fatalf("%d closes, want 1", n)
	}
}
