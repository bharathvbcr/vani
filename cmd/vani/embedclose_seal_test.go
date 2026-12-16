package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// slowCloser makes j's close block until letClose: a native free that takes
// its time. closeErr is what the close returns after.
type slowCloser struct {
	j        *joinEmbedder
	release  chan struct{}
	once     sync.Once
	entered  chan struct{}
	enterOne sync.Once
}

func newSlowCloser(t *testing.T, j *joinEmbedder) *slowCloser {
	t.Helper()
	s := &slowCloser{j: j, release: make(chan struct{}), entered: make(chan struct{})}
	t.Cleanup(s.letClose)
	return s
}

func (s *slowCloser) letClose() { s.once.Do(func() { close(s.release) }) }

func (s *slowCloser) close() error {
	s.enterOne.Do(func() { close(s.entered) })
	<-s.release
	return s.j.close()
}

func (s *slowCloser) opener() func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
	return func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
		return s.j, s.close, nil
	}
}

// setExitCloseBound shortens how long an exit closer waits for the close.
func setExitCloseBound(t *testing.T, d time.Duration) {
	t.Helper()
	old := exitCloseBound
	exitCloseBound = d
	t.Cleanup(func() { exitCloseBound = old })
}

// embedOnce runs one similarity call with no deadline through emb.
func embedOnce(emb semantic.Embedder) error {
	_, _, err := semantic.NewSimilarity(emb, nil)(context.Background(), "", "one synthetic text", "", "another synthetic text")
	return err
}

// After the closer returns nil, an Embed through the embedder it closed fails
// with ErrUnavailable and never reaches the model; the model was closed once.
func TestEmbedCloseSealedEmbedderRefusesLaterEmbeds(t *testing.T) {
	for _, name := range []string{"joined", "exit"} {
		t.Run(name, func(t *testing.T) {
			j := newJoinEmbedder(t)
			j.letGo()
			old := openEmbedder
			t.Cleanup(func() { openEmbedder = old })
			openEmbedder = j.opener()
			setEmbedJoin(t, time.Hour)
			open := openJoinedEmbedder
			if name == "exit" {
				open = openEmbedderForExit
			}
			emb, closeEmb, err := open(context.Background(), config.Config{})
			if err != nil {
				t.Fatal(err)
			}
			if err := embedOnce(emb); err != nil {
				t.Fatal(err)
			}
			if err, _ := closeBounded(t, closeEmb, 5*time.Second); err != nil {
				t.Fatalf("close err %v", err)
			}
			for len(j.entered) > 0 {
				<-j.entered
			}
			if err := embedOnce(emb); !errors.Is(err, semantic.ErrUnavailable) {
				t.Fatalf("embed after close: err %v, want ErrUnavailable", err)
			}
			if len(j.entered) != 0 {
				t.Fatal("an Embed after the close reached the model")
			}
			if n, in := j.closes.Load(), j.closedInside.Load(); n != 1 || in != 0 {
				t.Fatalf("%d closes (%d under an Embed), want 1 (0)", n, in)
			}
		})
	}
}

// Callers that keep embedding while the closer runs never see the model
// closed under an Embed: the close decision and the end of new Embeds are one
// step.
func TestEmbedCloseNeverClosesUnderConcurrentEmbeds(t *testing.T) {
	j := newJoinEmbedder(t)
	j.letGo()
	emb, closeEmb := openWithJoin(t, j, func() time.Duration { return 20 * time.Millisecond })
	stop := make(chan struct{})
	var (
		wg       sync.WaitGroup
		stopOnce sync.Once
	)
	stopWorkers := func() { stopOnce.Do(func() { close(stop); wg.Wait() }) }
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := embedOnce(emb); err != nil && !errors.Is(err, semantic.ErrUnavailable) {
					t.Errorf("embed: %v", err)
					return
				}
			}
		}()
	}
	defer stopWorkers() // every exit path, a t.Fatal included
	time.Sleep(10 * time.Millisecond)
	err, _ := closeBounded(t, closeEmb, 5*time.Second)
	if err != nil && !errors.Is(err, errEmbedStillRunning) {
		t.Fatalf("close err %v", err)
	}
	waitFor(t, 5*time.Second, "the close", func() bool { return j.closes.Load() > 0 })
	stopWorkers()
	if n, in := j.closes.Load(), j.closedInside.Load(); n != 1 || in != 0 {
		t.Fatalf("%d closes (%d under a running Embed), want 1 (0)", n, in)
	}
}

// An exit closer with nothing in flight does not wait on a slow close past
// exitCloseBound: it returns errEmbedCloseSlow and the close completes once
// after. A joined closer with the same model waits for the close, on purpose.
func TestEmbedCloseExitDoesNotWaitOnSlowClose(t *testing.T) {
	t.Run("exit", func(t *testing.T) {
		j := newJoinEmbedder(t)
		j.letGo()
		s := newSlowCloser(t, j)
		old := openEmbedder
		t.Cleanup(func() { openEmbedder = old })
		openEmbedder = s.opener()
		setEmbedJoin(t, time.Hour)
		setExitCloseBound(t, 50*time.Millisecond)
		var rescued atomic.Bool
		rescue := time.AfterFunc(4*time.Second, func() { rescued.Store(true); s.letClose() })
		defer rescue.Stop()

		emb, closeEmb, err := openEmbedderForExit(context.Background(), config.Config{})
		if err != nil {
			t.Fatal(err)
		}
		if err := embedOnce(emb); err != nil {
			t.Fatal(err)
		}
		err, took := closeBounded(t, closeEmb, 10*time.Second)
		if rescued.Load() || took > time.Second {
			t.Fatalf("the exit closer took %v on a slow close (held until the rescue: %v)", took, rescued.Load())
		}
		if !errors.Is(err, errEmbedCloseSlow) || errors.Is(err, errEmbedStillRunning) {
			t.Fatalf("close err %v, want errEmbedCloseSlow", err)
		}
		if err, took := closeBounded(t, closeEmb, 5*time.Second); err != nil || took > time.Second {
			t.Fatalf("a repeat call: err %v after %v", err, took)
		}
		s.letClose()
		j.waitClosedOnce(t)
	})
	t.Run("joined waits", func(t *testing.T) {
		j := newJoinEmbedder(t)
		j.letGo()
		s := newSlowCloser(t, j)
		old := openEmbedder
		t.Cleanup(func() { openEmbedder = old })
		openEmbedder = s.opener()
		setEmbedJoin(t, time.Hour)
		setExitCloseBound(t, 50*time.Millisecond)
		emb, closeEmb := openJoined(t)
		if err := embedOnce(emb); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- closeEmb() }()
		select {
		case <-s.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the close did not start")
		}
		select {
		case err := <-done:
			t.Fatalf("the joined closer returned (%v) before the close did", err)
		case <-time.After(200 * time.Millisecond):
		}
		s.letClose()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("close err %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the joined closer did not return after the close")
		}
		if n := j.closes.Load(); n != 1 {
			t.Fatalf("%d closes, want 1", n)
		}
	})
}

// answers similar replies within its --timeout when the model's close is
// slow, says so in one stderr line, and the close completes once after.
func TestEmbedCloseAnswersSimilarRepliesOnSlowClose(t *testing.T) {
	_, _ = semanticSetup(t)
	j := newJoinEmbedder(t)
	j.letGo()
	s := newSlowCloser(t, j)
	openEmbedder = s.opener()
	setEmbedJoin(t, time.Hour)
	setExitCloseBound(t, 50*time.Millisecond)
	var rescued atomic.Bool
	rescue := time.AfterFunc(4*time.Second, func() { rescued.Store(true); s.letClose() })
	defer rescue.Stop()

	start := time.Now()
	r, out, errOut := askSimilar(t, reqJSON(t, []string{"LinkedIn URL", "LinkedIn profile URL"}, nil), 0, "--timeout", "1s")
	took := time.Since(start)
	if rescued.Load() || took > 3*time.Second {
		t.Fatalf("the reply took %v (held by the close: %v)\n%s", took, rescued.Load(), out)
	}
	if !r.Available {
		t.Fatalf("reply %s", out)
	}
	if got := strings.Count(errOut, "vani: answers similar: "); got != 1 || !strings.Contains(errOut, errEmbedCloseSlow.Error()) {
		t.Fatalf("stderr %q, want one line naming the slow close", errOut)
	}
	s.letClose()
	j.waitClosedOnce(t)
}

// An exit close that finishes late with an error is counted and reported once.
func TestEmbedCloseExitLateCloseErrorReported(t *testing.T) {
	notes := &lockedBuffer{}
	t.Cleanup(setEmbedLateCloseNotes(notes))
	j := newJoinEmbedder(t)
	j.letGo()
	j.closeErr = errors.New("synthetic slow close failure")
	s := newSlowCloser(t, j)
	old := openEmbedder
	t.Cleanup(func() { openEmbedder = old })
	openEmbedder = s.opener()
	setExitCloseBound(t, 30*time.Millisecond)
	_, closeEmb, err := openEmbedderForExit(context.Background(), config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	before := embedLateCloseErrors.Load()
	var rescued atomic.Bool
	rescue := time.AfterFunc(4*time.Second, func() { rescued.Store(true); s.letClose() })
	defer rescue.Stop()
	if err, _ := closeBounded(t, closeEmb, 10*time.Second); !errors.Is(err, errEmbedCloseSlow) || rescued.Load() {
		t.Fatalf("close err %v (rescued %v), want errEmbedCloseSlow", err, rescued.Load())
	}
	s.letClose()
	waitFor(t, 5*time.Second, "the late close error", func() bool { return embedLateCloseErrors.Load()-before == 1 })
	time.Sleep(50 * time.Millisecond)
	if n := embedLateCloseErrors.Load() - before; n != 1 || strings.Count(notes.String(), "synthetic slow close failure") != 1 {
		t.Fatalf("%d counted, notes %q; want 1 and one line", n, notes.String())
	}
}

// A close that panics leaves the closer usable: a later call returns at once
// instead of deadlocking on a mutex the panic left locked.
func TestEmbedClosePanickingCloseLeavesCloserUsable(t *testing.T) {
	j := newJoinEmbedder(t)
	j.letGo()
	old := openEmbedder
	t.Cleanup(func() { openEmbedder = old })
	openEmbedder = func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
		return j, func() error { panic("synthetic close panic") }, nil
	}
	setEmbedJoin(t, time.Hour)
	_, closeEmb := openJoined(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the close did not panic")
			}
		}()
		_ = closeEmb()
	}()
	if err, took := closeBounded(t, closeEmb, 5*time.Second); err != nil || took > time.Second {
		t.Fatalf("a call after the panic: err %v after %v", err, took)
	}
}

// An Embed attempted from inside the model's close, through the embedder the
// closer returned, is refused and never reaches the model: on the idle path
// and on the deferred path. The close decision and the end of new Embeds are
// one step, not two observations.
func TestEmbedCloseEmbedDuringCloseIsRefused(t *testing.T) {
	for _, path := range []string{"idle", "deferred"} {
		t.Run(path, func(t *testing.T) {
			j := newJoinEmbedder(t)
			if path == "idle" {
				j.letGo()
			}
			var (
				emb       semantic.Embedder
				during    error
				reached   atomic.Bool
				closeDone = make(chan struct{})
			)
			old := openEmbedder
			t.Cleanup(func() { openEmbedder = old })
			openEmbedder = func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
				return j, func() error {
					for len(j.entered) > 0 {
						<-j.entered
					}
					during = embedOnce(emb)
					reached.Store(len(j.entered) > 0)
					err := j.close()
					close(closeDone)
					return err
				}, nil
			}
			e, closeEmb, err := openEmbedderJoining(context.Background(), config.Config{}, func() time.Duration { return 30 * time.Millisecond })
			if err != nil {
				t.Fatal(err)
			}
			emb = e
			if path == "deferred" {
				abandonOne(t, emb, j)
				if err, _ := closeBounded(t, closeEmb, 5*time.Second); !errors.Is(err, errEmbedStillRunning) {
					t.Fatalf("close err %v, want errEmbedStillRunning", err)
				}
				j.letGo()
			} else if err, _ := closeBounded(t, closeEmb, 5*time.Second); err != nil {
				t.Fatalf("close err %v", err)
			}
			select {
			case <-closeDone:
			case <-time.After(5 * time.Second):
				t.Fatal("the close did not run within 5s")
			}
			if reached.Load() || !errors.Is(during, semantic.ErrUnavailable) {
				t.Fatalf("an Embed during the close: err %v, reached the model %v; want ErrUnavailable and not reached", during, reached.Load())
			}
		})
	}
}
