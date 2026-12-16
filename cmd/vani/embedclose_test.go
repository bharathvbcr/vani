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
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// joinEmbedder is an embedding model whose Embed ignores its context and
// blocks until letGo: the shape of a native call that outlives the caller's
// deadline. Its close records whether it ran while an Embed was inside.
type joinEmbedder struct {
	entered      chan struct{} // one send per Embed that starts, while room
	release      chan struct{}
	once         sync.Once
	inside       atomic.Int32
	closes       atomic.Int32
	closedInside atomic.Int32
	closeErr     error // what the inner close returns
}

func newJoinEmbedder(t *testing.T) *joinEmbedder {
	t.Helper()
	j := &joinEmbedder{entered: make(chan struct{}, 16), release: make(chan struct{})}
	t.Cleanup(j.letGo) // a failing test must not leave Embed parked
	return j
}

func (j *joinEmbedder) letGo()        { j.once.Do(func() { close(j.release) }) }
func (j *joinEmbedder) Model() string { return "join/dim=4" }

func (j *joinEmbedder) Embed(_ context.Context, texts []string, _ semantic.Kind) ([][]float32, error) {
	j.inside.Add(1)
	defer j.inside.Add(-1)
	select {
	case j.entered <- struct{}{}:
	default:
	}
	<-j.release
	rows := make([][]float32, len(texts))
	for i := range rows {
		rows[i] = []float32{1, 0, 0, 0}
	}
	return rows, nil
}

func (j *joinEmbedder) close() error {
	if j.inside.Load() > 0 {
		j.closedInside.Add(1)
	}
	j.closes.Add(1)
	return j.closeErr
}

func (j *joinEmbedder) opener() func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
	return func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
		return j, j.close, nil
	}
}

// waitEntered waits, bounded, for an Embed to start.
func (j *joinEmbedder) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-j.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no Embed started within 5s")
	}
}

// waitIdle waits, bounded, until no Embed is inside.
func (j *joinEmbedder) waitIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for j.inside.Load() > 0 {
		if time.Now().After(deadline) {
			t.Fatal("Embed still inside 5s after letGo")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitFor polls cond until it holds and fails, instead of hanging, past limit.
func waitFor(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %v", what, limit)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitClosedOnce waits for the deferred close, leaves room for a second one,
// and checks there was exactly one and never under an Embed.
func (j *joinEmbedder) waitClosedOnce(t *testing.T) {
	t.Helper()
	waitFor(t, 5*time.Second, "the deferred close", func() bool { return j.closes.Load() > 0 })
	time.Sleep(50 * time.Millisecond)
	if n, in := j.closes.Load(), j.closedInside.Load(); n != 1 || in != 0 {
		t.Fatalf("%d closes (%d under a running Embed), want 1 (0)", n, in)
	}
}

// setEmbedJoin shortens the bound a closer waits for an abandoned Embed.
func setEmbedJoin(t *testing.T, d time.Duration) {
	t.Helper()
	old := idleEmbedJoin
	idleEmbedJoin = d
	t.Cleanup(func() { idleEmbedJoin = old })
}

func joinWarmRecs() []ledger.Record {
	return []ledger.Record{{Key: "gh:a:1", Status: posting.Explained, FirstSeen: jobsT0,
		Posting: posting.Posting{Title: "Infra", Description: "Run k8s clusters"}}}
}

// runWarmBounded runs warmSemantic and fails, instead of hanging, when it does
// not return within limit.
func runWarmBounded(t *testing.T, cfgPath, state string, limit time.Duration) (semanticReport, time.Duration) {
	t.Helper()
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan semanticReport, 1)
	start := time.Now()
	go func() { done <- warmSemantic(context.Background(), cfg, state, joinWarmRecs(), nil, 10) }()
	select {
	case rep := <-done:
		return rep, time.Since(start)
	case <-time.After(limit):
		t.Fatalf("warm did not return within %v", limit)
		return semanticReport{}, 0
	}
}

// A warm whose deadline abandons an Embed that is still inside the model when
// the join bound runs out does not close the model under it: the close is
// deferred and the report says so. The bound is respected. When the Embed
// returns the model is closed once, with no one calling the closer again.
func TestEmbedCloseWarmSkipsCloseUnderStuckEmbed(t *testing.T) {
	cfgPath, state := semanticSetup(t)
	j := newJoinEmbedder(t)
	openEmbedder = j.opener()
	semanticWarmTimeout = 100 * time.Millisecond
	setEmbedJoin(t, 300*time.Millisecond)

	rep, took := runWarmBounded(t, cfgPath, state, 10*time.Second)
	if n := j.closedInside.Load(); n != 0 {
		t.Fatalf("the model was closed %d time(s) while an Embed was inside", n)
	}
	if n := j.closes.Load(); n != 0 {
		t.Fatalf("closed %d time(s) with an Embed still running", n)
	}
	if !strings.Contains(rep.Note, "model close deferred until it returns") {
		t.Errorf("report note %q does not say the close was deferred", rep.Note)
	}
	if took < 300*time.Millisecond || took > 5*time.Second {
		t.Errorf("warm took %v, want the 100ms deadline plus about the 300ms join", took)
	}
	j.letGo()
	j.waitIdle(t)
	j.waitClosedOnce(t)
}

// An abandoned Embed that returns within the join bound is waited for, and
// the model is then closed exactly once, never under it.
func TestEmbedCloseWarmClosesOnceAfterEmbedReturns(t *testing.T) {
	cfgPath, state := semanticSetup(t)
	j := newJoinEmbedder(t)
	openEmbedder = j.opener()
	semanticWarmTimeout = 100 * time.Millisecond
	setEmbedJoin(t, 10*time.Second)
	go func() {
		select {
		case <-j.entered:
			time.Sleep(400 * time.Millisecond) // well past the warm's deadline
		case <-time.After(5 * time.Second):
		}
		j.letGo()
	}()

	rep, took := runWarmBounded(t, cfgPath, state, 15*time.Second)
	if !rep.Canceled {
		t.Fatalf("warm was not canceled by its deadline (note %q): the Embed returned before the abandonment path ran", rep.Note)
	}
	if n := j.closedInside.Load(); n != 0 {
		t.Fatalf("the model was closed %d time(s) while an Embed was inside", n)
	}
	if n := j.closes.Load(); n != 1 {
		t.Fatalf("closed %d times, want 1", n)
	}
	if strings.Contains(rep.Note, "model close deferred") {
		t.Errorf("note %q: the close was not deferred", rep.Note)
	}
	if took > 5*time.Second {
		t.Errorf("warm took %v: it waited past the Embed's return", took)
	}
}

// The near-duplicate stage's finish joins an Embed a timed-out pair left
// running before it closes the model; when it cannot, it says so and the close
// runs once that Embed returns.
func TestEmbedCloseNearDupFinishSkipsCloseUnderStuckEmbed(t *testing.T) {
	f := ndSetup(t)
	j := newJoinEmbedder(t)
	openEmbedder = j.opener()
	setEmbedJoin(t, 200*time.Millisecond)

	sim, finish := f.w.nearDupSimilarity(context.Background())
	if sim == nil {
		t.Fatalf("no similarity; warnings: %s", f.warn.String())
	}
	cctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	_, _, err := sim(cctx, "", "first synthetic pair text", "", "second synthetic pair text")
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("pair error %v, want the pair's deadline", err)
	}
	j.waitEntered(t)

	done := make(chan struct{})
	go func() { finish(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("finish did not return within 5s")
	}
	if n := j.closedInside.Load(); n != 0 {
		t.Fatalf("the model was closed %d time(s) while an Embed was inside", n)
	}
	if n := j.closes.Load(); n != 0 {
		t.Fatalf("closed %d time(s) with an Embed still running", n)
	}
	if !strings.Contains(f.warn.String(), "model close deferred until it returns") {
		t.Errorf("no warning line about the deferred close: %q", f.warn.String())
	}
	j.letGo()
	j.waitIdle(t)
	j.waitClosedOnce(t)
}

// openJoined opens the model through openJoinedEmbedder and fails the test on
// an error.
func openJoined(t *testing.T) (semantic.Embedder, func() error) {
	t.Helper()
	emb, closeEmb, err := openJoinedEmbedder(context.Background(), config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return emb, closeEmb
}

// closeBounded calls closeEmb and fails, instead of hanging, past limit.
func closeBounded(t *testing.T, closeEmb func() error, limit time.Duration) (error, time.Duration) {
	t.Helper()
	type res struct {
		err  error
		took time.Duration
	}
	done := make(chan res, 1)
	start := time.Now()
	go func() { err := closeEmb(); done <- res{err, time.Since(start)} }()
	select {
	case r := <-done:
		return r.err, r.took
	case <-time.After(limit):
		t.Fatalf("close did not return within %v", limit)
		return nil, 0
	}
}

// abandonOne starts one Embed through a context-bounded semantic call and
// returns once that call has given up on it, leaving the Embed running.
func abandonOne(t *testing.T, emb semantic.Embedder, j *joinEmbedder) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, _, err := semantic.NewSimilarity(emb, nil)(ctx, "", "one synthetic text", "", "another synthetic text")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("call error %v, want its deadline", err)
	}
	j.waitEntered(t)
}

// With nothing in flight the closer closes at once, even under a long join
// bound, and a second call does not close again: a normal run is unchanged.
func TestEmbedCloseNothingInFlightClosesAtOnce(t *testing.T) {
	j := newJoinEmbedder(t)
	j.letGo()
	old := openEmbedder
	t.Cleanup(func() { openEmbedder = old })
	openEmbedder = j.opener()
	setEmbedJoin(t, time.Hour)

	lateBefore := embedLateCloses.Load()
	emb, closeEmb := openJoined(t)
	defer func() {
		if n := embedLateCloses.Load() - lateBefore; n != 0 {
			t.Errorf("%d deferred close(s) arranged with nothing in flight", n)
		}
	}()
	cos, ok, err := semantic.NewSimilarity(emb, nil)(context.Background(), "", "one synthetic text", "", "another synthetic text")
	if err != nil || !ok || cos != 1 {
		t.Fatalf("a call with no deadline: cos %v ok %v err %v", cos, ok, err)
	}
	err, took := closeBounded(t, closeEmb, 5*time.Second)
	if err != nil || j.closes.Load() != 1 {
		t.Fatalf("close err %v, %d closes", err, j.closes.Load())
	}
	if took > time.Second {
		t.Errorf("close with nothing in flight took %v under a 1h join", took)
	}
	if err, _ := closeBounded(t, closeEmb, 5*time.Second); err != nil || j.closes.Load() != 1 {
		t.Fatalf("second close: err %v, %d closes", err, j.closes.Load())
	}
}

// A closer that finds an abandoned Embed still inside after its bound defers
// Close and says so, within the bound; once the Embed returns the model is
// closed exactly once with no second call, and later calls close nothing.
func TestEmbedCloseDeferredThenClosesOnceOnReturn(t *testing.T) {
	j := newJoinEmbedder(t)
	old := openEmbedder
	t.Cleanup(func() { openEmbedder = old })
	openEmbedder = j.opener()
	setEmbedJoin(t, 150*time.Millisecond)

	emb, closeEmb := openJoined(t)
	abandonOne(t, emb, j)
	err, took := closeBounded(t, closeEmb, 5*time.Second)
	if !errors.Is(err, errEmbedStillRunning) || !strings.Contains(err.Error(), "model close deferred until it returns") {
		t.Fatalf("close err %v, want errEmbedStillRunning", err)
	}
	if j.closes.Load() != 0 || j.closedInside.Load() != 0 {
		t.Fatalf("%d closes (%d under a running Embed)", j.closes.Load(), j.closedInside.Load())
	}
	if took+20*time.Millisecond < 150*time.Millisecond || took > 3*time.Second {
		t.Errorf("close gave up after %v, want about the 150ms bound", took)
	}

	j.letGo()
	j.waitIdle(t)
	j.waitClosedOnce(t)
	for i := 0; i < 2; i++ {
		if err, _ := closeBounded(t, closeEmb, 5*time.Second); err != nil {
			t.Fatalf("close %d after the Embed returned: %v", i, err)
		}
	}
	if j.closes.Load() != 1 || j.closedInside.Load() != 0 {
		t.Fatalf("%d closes (%d under a running Embed), want 1 (0)", j.closes.Load(), j.closedInside.Load())
	}
}

// A closer started while the abandoned Embed is inside waits for it and
// closes right after it returns: the order is Embed out, then Close.
func TestEmbedCloseWaitsThenClosesAfterReturn(t *testing.T) {
	j := newJoinEmbedder(t)
	old := openEmbedder
	t.Cleanup(func() { openEmbedder = old })
	openEmbedder = j.opener()
	setEmbedJoin(t, 10*time.Second)

	emb, closeEmb := openJoined(t)
	abandonOne(t, emb, j)
	type res struct{ err error }
	done := make(chan res, 1)
	go func() { done <- res{closeEmb()} }()
	select {
	case r := <-done:
		t.Fatalf("close returned (%v) while the Embed was inside", r.err)
	case <-time.After(200 * time.Millisecond):
	}
	if j.closes.Load() != 0 {
		t.Fatal("closed while the Embed was inside")
	}
	j.letGo()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("close err %v", r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("close did not return within 5s of the Embed returning")
	}
	if j.closes.Load() != 1 || j.closedInside.Load() != 0 {
		t.Fatalf("%d closes (%d under a running Embed), want 1 (0)", j.closes.Load(), j.closedInside.Load())
	}
}

// A load error passes through; a nil embedder stays an untyped nil (a typed
// nil would pass the nil checks downstream); a nil inner close is tolerated.
func TestEmbedCloseOpenEdges(t *testing.T) {
	old := openEmbedder
	t.Cleanup(func() { openEmbedder = old })
	boom := errors.New("load refused")
	openEmbedder = func(context.Context, config.Config) (semantic.Embedder, func() error, error) { return nil, nil, boom }
	if _, _, err := openJoinedEmbedder(context.Background(), config.Config{}); !errors.Is(err, boom) {
		t.Fatalf("err %v, want the load error", err)
	}
	openEmbedder = func(context.Context, config.Config) (semantic.Embedder, func() error, error) { return nil, nil, nil }
	emb, closeEmb := openJoined(t)
	if emb != nil {
		t.Fatalf("a nil embedder came back as %T", emb)
	}
	if err := closeEmb(); err != nil {
		t.Fatalf("close of a nil embedder: %v", err)
	}
	openEmbedder = func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
		return semantic.NewFakeEmbedder(8, nil), nil, nil
	}
	if _, closeEmb := openJoined(t); closeEmb() != nil {
		t.Fatal("a nil inner close failed")
	}
}

// kbmatch's real focus (not a test double): a focus call whose context ends
// leaves its Embed running, and the closer kbmatch defers neither closes the
// model under it nor waits past the bound; once the Embed returns the deferred
// close runs exactly once.
func TestEmbedCloseKBMatchFocusJoinsAbandonedEmbed(t *testing.T) {
	cfgPath, state := semanticSetup(t)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	prof, err := semanticProfile(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	j := newJoinEmbedder(t)
	openEmbedder = j.opener()
	setEmbedJoin(t, 150*time.Millisecond)

	focus, closeFocus, err := kbmatchFocus(context.Background(), cfg, state, prof)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	_, ferr := focus(ctx, posting.Posting{Key: "gh:a:1", Title: "Infra", Description: "Run k8s clusters"})
	cancel()
	if !errors.Is(ferr, context.DeadlineExceeded) {
		t.Fatalf("focus error %v, want its deadline", ferr)
	}
	j.waitEntered(t)
	err, took := closeBounded(t, closeFocus, 5*time.Second)
	if !errors.Is(err, errEmbedStillRunning) || j.closes.Load() != 0 || j.closedInside.Load() != 0 {
		t.Fatalf("close err %v, %d closes (%d under a running Embed)", err, j.closes.Load(), j.closedInside.Load())
	}
	if took > 3*time.Second {
		t.Errorf("close took %v past a 150ms bound", took)
	}
	j.letGo()
	j.waitIdle(t)
	j.waitClosedOnce(t)
	if err, _ := closeBounded(t, closeFocus, 5*time.Second); err != nil || j.closes.Load() != 1 || j.closedInside.Load() != 0 {
		t.Fatalf("after the Embed returned: err %v, %d closes (%d under it)", err, j.closes.Load(), j.closedInside.Load())
	}
}

// A manual closer call racing the Embed's return and the deferred close still
// closes the model exactly once, never under the Embed. Run under -race.
func TestEmbedCloseManualCallRacesDeferredClose(t *testing.T) {
	j := newJoinEmbedder(t)
	old := openEmbedder
	t.Cleanup(func() { openEmbedder = old })
	openEmbedder = j.opener()
	setEmbedJoin(t, 50*time.Millisecond)

	emb, closeEmb := openJoined(t)
	abandonOne(t, emb, j)
	if err, _ := closeBounded(t, closeEmb, 5*time.Second); !errors.Is(err, errEmbedStillRunning) {
		t.Fatalf("first close err %v, want errEmbedStillRunning", err)
	}
	if j.closes.Load() != 0 {
		t.Fatal("closed while the Embed was inside")
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); <-start; j.letGo() }()
	var manual error
	go func() { defer wg.Done(); <-start; manual = closeEmb() }()
	close(start)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the racing close did not return within 5s")
	}
	if manual != nil && !errors.Is(manual, errEmbedStillRunning) {
		t.Fatalf("racing close err %v", manual)
	}
	j.waitIdle(t)
	j.waitClosedOnce(t)
}

// Three closer calls while the Embed is stuck arrange one deferred close, and
// it runs once after the Embed returns.
func TestEmbedCloseThreeCallsWhileStuckOneDeferredClose(t *testing.T) {
	j := newJoinEmbedder(t)
	old := openEmbedder
	t.Cleanup(func() { openEmbedder = old })
	openEmbedder = j.opener()
	setEmbedJoin(t, 30*time.Millisecond)

	emb, closeEmb := openJoined(t)
	abandonOne(t, emb, j)
	before := embedLateCloses.Load()
	for i := 0; i < 3; i++ {
		if err, _ := closeBounded(t, closeEmb, 5*time.Second); !errors.Is(err, errEmbedStillRunning) {
			t.Fatalf("close %d err %v, want errEmbedStillRunning", i, err)
		}
	}
	if n := embedLateCloses.Load() - before; n != 1 {
		t.Fatalf("%d deferred closes arranged by three calls, want 1", n)
	}
	if j.closes.Load() != 0 {
		t.Fatal("closed while the Embed was inside")
	}
	j.letGo()
	j.waitIdle(t)
	j.waitClosedOnce(t)
}

// A deferred close whose inner close fails does not panic and is not tried
// again, by itself or by a later closer call.
func TestEmbedCloseDeferredCloseErrorIsNotRetried(t *testing.T) {
	j := newJoinEmbedder(t)
	j.closeErr = errors.New("synthetic close failure")
	old := openEmbedder
	t.Cleanup(func() { openEmbedder = old })
	openEmbedder = j.opener()
	setEmbedJoin(t, 30*time.Millisecond)

	emb, closeEmb := openJoined(t)
	abandonOne(t, emb, j)
	if err, _ := closeBounded(t, closeEmb, 5*time.Second); !errors.Is(err, errEmbedStillRunning) {
		t.Fatalf("close err %v, want errEmbedStillRunning", err)
	}
	j.letGo()
	j.waitIdle(t)
	j.waitClosedOnce(t)
	time.Sleep(100 * time.Millisecond)
	if err, _ := closeBounded(t, closeEmb, 5*time.Second); err != nil || j.closes.Load() != 1 {
		t.Fatalf("a later call: err %v, %d closes, want nil and 1", err, j.closes.Load())
	}
}

// A process that replies and exits has nothing to gain from waiting for an
// Embed that outlived its --timeout: `answers similar` returns its explained
// reply at the timeout, however long the join bound for a daemon is. The model
// is never closed under the running Embed; the one deferred close runs when
// that Embed returns.
func TestEmbedCloseAnswersSimilarRepliesAtTimeoutUnderStuckEmbed(t *testing.T) {
	_, _ = semanticSetup(t)
	j := newJoinEmbedder(t)
	openEmbedder = j.opener()
	setEmbedJoin(t, time.Hour)
	// A regression waits for the join: this releases the Embed so the test
	// fails with a message instead of hanging for an hour.
	var rescued atomic.Bool
	rescue := time.AfterFunc(4*time.Second, func() { rescued.Store(true); j.letGo() })
	defer rescue.Stop()

	lateBefore := embedLateCloses.Load()
	start := time.Now()
	r, out, errOut := askSimilar(t, reqJSON(t, []string{"LinkedIn URL", "LinkedIn profile URL"}, nil), 0, "--timeout", "1s")
	took := time.Since(start)
	if rescued.Load() || took > 3*time.Second {
		t.Fatalf("the reply took %v with --timeout 1s (held back by the join: %v)\n%s", took, rescued.Load(), out)
	}
	if r.Available || !strings.Contains(r.Reason, "ran out of time") {
		t.Fatalf("reply %s", out)
	}
	if n, in := j.closes.Load(), j.closedInside.Load(); n != 0 || in != 0 {
		t.Fatalf("%d closes (%d under a running Embed) while the Embed was inside", n, in)
	}
	if got := strings.Count(errOut, "model close deferred until it returns"); got != 1 {
		t.Errorf("stderr has %d deferred-close lines, want 1: %q", got, errOut)
	}
	if strings.Contains(errOut, "after 0s") {
		t.Errorf("stderr names a zero wait: %q", errOut)
	}
	if n := embedLateCloses.Load() - lateBefore; n != 1 {
		t.Errorf("%d deferred closes arranged, want 1", n)
	}
	j.letGo()
	j.waitIdle(t)
	j.waitClosedOnce(t)
}

// A reply-then-exit closer with nothing in flight closes at once, before
// similarOnce returns, and arranges no deferred close.
func TestEmbedCloseAnswersSimilarNothingInFlightClosesBeforeReply(t *testing.T) {
	_, _ = semanticSetup(t)
	j := newJoinEmbedder(t)
	j.letGo()
	openEmbedder = j.opener()
	setEmbedJoin(t, time.Hour)

	lateBefore := embedLateCloses.Load()
	r, out, errOut := askSimilar(t, reqJSON(t, []string{"LinkedIn URL", "LinkedIn profile URL"}, nil), 0)
	if !r.Available {
		t.Fatalf("reply %s", out)
	}
	if n := j.closes.Load(); n != 1 || j.closedInside.Load() != 0 {
		t.Fatalf("%d closes (%d under an Embed) by the time the reply returned, want 1 (0)", n, j.closedInside.Load())
	}
	if n := embedLateCloses.Load() - lateBefore; n != 0 || strings.Contains(errOut, "deferred") {
		t.Errorf("%d deferred closes, stderr %q", n, errOut)
	}
}

// With a zero bound the closer does not wait for an abandoned Embed at all,
// defers the close once, and its message does not read as a zero-second wait.
func TestEmbedCloseZeroBoundDefersWithoutWaiting(t *testing.T) {
	j := newJoinEmbedder(t)
	old := openEmbedder
	t.Cleanup(func() { openEmbedder = old })
	openEmbedder = j.opener()
	setEmbedJoin(t, time.Hour)

	emb, closeEmb, err := openEmbedderForExit(context.Background(), config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	abandonOne(t, emb, j)
	err, took := closeBounded(t, closeEmb, 5*time.Second)
	if !errors.Is(err, errEmbedStillRunning) || strings.Contains(err.Error(), "0s") ||
		!strings.Contains(err.Error(), "embedding still running; model close deferred until it returns") {
		t.Fatalf("close err %v", err)
	}
	if took > time.Second {
		t.Errorf("a zero bound waited %v", took)
	}
	if j.closes.Load() != 0 {
		t.Fatal("closed while the Embed was inside")
	}
	j.letGo()
	j.waitIdle(t)
	j.waitClosedOnce(t)
}
