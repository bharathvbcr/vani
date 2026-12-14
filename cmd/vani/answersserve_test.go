package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// modelCounter replaces openEmbedder with emb and counts the opens and the closes.
type modelCounter struct {
	opens, closes atomic.Int32
}

func countModel(t *testing.T, emb semantic.Embedder) *modelCounter {
	t.Helper()
	c := &modelCounter{}
	openEmbedder = func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
		c.opens.Add(1)
		return emb, func() error { c.closes.Add(1); return nil }, nil
	}
	return c
}

// ansServe is one running answers server: requests go in through pw, responses come out of out, idle fires its
// idle clock, and done has serve's return.
type ansServe struct {
	t      *testing.T
	pw     *io.PipeWriter
	out    *lineReader
	idle   chan time.Time
	done   chan struct{} // closed when serve has returned err
	err    error
	stderr *syncBuffer
	cancel context.CancelFunc
}

func startAnswersServe(t *testing.T, timeout time.Duration) *ansServe {
	t.Helper()
	e := &env{configPath: os.Getenv("VANI_CONFIG"), stateDir: os.Getenv("VANI_STATE_DIR"), stdout: io.Discard}
	a := &ansServe{t: t, out: newLineReader(t), idle: make(chan time.Time), done: make(chan struct{}), stderr: &syncBuffer{}}
	e.stderr = a.stderr
	var pr *io.PipeReader
	pr, a.pw = io.Pipe()
	s := newAnswersServer(e, timeout, a.out.w)
	s.after = func(time.Duration) <-chan time.Time { return a.idle }
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	go func() {
		a.err = s.serve(ctx, pr)
		close(a.done)
	}()
	// The server ends before the test's other cleanups put back the globals it reads (openEmbedder, similarTiers,
	// idleEmbedJoin).
	t.Cleanup(func() {
		cancel()
		a.pw.Close()
		select {
		case <-a.done:
		case <-time.After(10 * time.Second):
			t.Error("serve did not end at the test's end")
		}
	})
	return a
}

func (a *ansServe) send(line string) {
	a.t.Helper()
	if _, err := fmt.Fprintln(a.pw, line); err != nil {
		a.t.Fatal(err)
	}
}

func (a *ansServe) next() (answersResponse, string) {
	a.t.Helper()
	raw := a.out.nextRaw(a.t)
	var r answersResponse
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		a.t.Fatalf("%q: %v", raw, err)
	}
	return r, raw
}

// ask sends one similar request and returns its response.
func (a *ansServe) ask(id string, params string) answersResponse {
	a.t.Helper()
	a.send(fmt.Sprintf(`{"id":%q,"op":"similar","params":%s}`, id, params))
	r, raw := a.next()
	if r.ID != id {
		a.t.Fatalf("response for %q, want %q: %s", r.ID, id, raw)
	}
	return r
}

// ended waits for serve to return.
func (a *ansServe) ended(within time.Duration) error {
	a.t.Helper()
	select {
	case <-a.done:
		return a.err
	case <-time.After(within):
		a.t.Fatalf("serve did not end within %v", within)
	}
	return nil
}

func simReplyOf(t *testing.T, r answersResponse) simReply {
	t.Helper()
	if !r.OK {
		t.Fatalf("not ok: %+v", r.Error)
	}
	var s simReply
	if err := json.Unmarshal(r.Result, &s); err != nil {
		t.Fatalf("%s: %v", r.Result, err)
	}
	return s
}

// Every request serve answers is the one-shot's reply byte for byte, the malformed ones included (as error.reply).
func TestAnswersServeRepliesAsTheOneShotDoes(t *testing.T) {
	similarSetup(t)
	many := make([]string, semantic.MaxSimilarTexts+1)
	for i := range many {
		many[i] = fmt.Sprint("w", i)
	}
	tooMany, _ := json.Marshal(map[string]any{"texts": many})
	long := strings.Repeat("字", 300)
	cases := []string{
		`{"texts":["LinkedIn profile URL","Years of experience","LinkedIn URL","","LinkedIn profile URL"]}`,
		`{"texts":["LinkedIn profile URL","LinkedIn URL","LinkedIn profile","Years of experience"],"split":1,"min_cos":0.5}`,
		`{"texts":["Master's degree","Masters","Bachelors"],"split":1,"private":true,"min_cos":0.1}`,
		`{"texts":["alpha beta","gamma delta"],"min_cos":-1}`,
		`{"texts":[]}`,
		`{"texts":["only one"],"private":true}`,
		`{"texts":["",""]}`,
		fmt.Sprintf(`{"texts":[%q,%q,"other"]}`, long, long+"x"),
		string(tooMany),
	}
	malformed := []string{
		`{"texts":["a","b","c"],"split":3}`,
		`{"texts":["a","b"],"min_cos":2}`,
		`{"texts":"no"}`,
	}
	a := startAnswersServe(t, similarDefaultTimeout)
	for i, c := range cases {
		_, want, _ := askSimilar(t, c, 0)
		got := a.ask(fmt.Sprint("c", i), c)
		if !got.OK || got.Warm == nil {
			t.Fatalf("case %d: %+v", i, got)
		}
		if string(got.Result) != strings.TrimSpace(want) {
			t.Errorf("case %d:\nserve:    %s\none-shot: %s", i, got.Result, strings.TrimSpace(want))
		}
	}
	for i, c := range malformed {
		_, want, _ := askSimilar(t, c, 1)
		got := a.ask(fmt.Sprint("m", i), c)
		if got.OK || got.Error == nil || got.Error.Code != serveErrBadRequest || string(got.Error.Reply) != strings.TrimSpace(want) {
			t.Errorf("malformed %d: %+v\none-shot: %s", i, got.Error, want)
		}
	}
}

// The model opens on the first request that needs one and is kept: hello and a request of fewer than two texts open
// nothing, and warm says whether the model was loaded when the request arrived.
func TestAnswersServeOpensTheModelLazilyAndOnce(t *testing.T) {
	_, emb := similarSetup(t)
	c := countModel(t, emb)
	a := startAnswersServe(t, similarDefaultTimeout)
	a.send(`{"id":"h","op":"hello"}`)
	h, raw := a.next()
	var hello answersHello
	if err := json.Unmarshal(h.Result, &hello); err != nil || !h.OK || hello.Protocol != answersServeProtocol ||
		hello.IdleExitMS != answersServeIdle.Milliseconds() || hello.OpLimits["similar"].DeadlineMS != similarDefaultTimeout.Milliseconds() {
		t.Fatalf("hello %s (%v)", raw, err)
	}
	if r := a.ask("1", `{"texts":["one"]}`); !r.OK || *r.Warm {
		t.Fatalf("%+v", r)
	}
	if c.opens.Load() != 0 {
		t.Fatalf("opened %d times before a request needed the model", c.opens.Load())
	}
	r := a.ask("2", `{"texts":["LinkedIn URL","LinkedIn profile URL"]}`)
	if s := simReplyOf(t, r); !s.Available || *r.Warm {
		t.Fatalf("first: %+v warm %v", s, *r.Warm)
	}
	for i := range 3 {
		r := a.ask(fmt.Sprint("w", i), `{"texts":["Years of experience","LinkedIn URL"],"private":true}`)
		if s := simReplyOf(t, r); !s.Available || !*r.Warm {
			t.Fatalf("warm request %d: %+v warm %v", i, s, *r.Warm)
		}
	}
	if c.opens.Load() != 1 || c.closes.Load() != 0 {
		t.Fatalf("opens %d closes %d, want 1 and 0 while serving", c.opens.Load(), c.closes.Load())
	}
	a.pw.Close()
	if err := a.ended(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if c.closes.Load() != 1 {
		t.Errorf("closed %d times at the end of input, want 1", c.closes.Load())
	}
}

// A model that fails to open, or whose open runs out of time, is not kept and the process does not try again: the
// request is answered as the one-shot answers it, and the process ends, so the next request starts a fresh one.
func TestAnswersServeEndsAfterAFailedOpen(t *testing.T) {
	for name, open := range map[string]func(context.Context, config.Config) (semantic.Embedder, func() error, error){
		"fails": func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
			return nil, nil, fmt.Errorf("%w: synthetic load failure", semantic.ErrUnavailable)
		},
		"runs out of time": func(ctx context.Context, _ config.Config) (semantic.Embedder, func() error, error) {
			<-ctx.Done()
			return nil, nil, ctx.Err()
		},
	} {
		t.Run(name, func(t *testing.T) {
			similarSetup(t)
			var opens atomic.Int32
			openEmbedder = func(ctx context.Context, cfg config.Config) (semantic.Embedder, func() error, error) {
				opens.Add(1)
				return open(ctx, cfg)
			}
			a := startAnswersServe(t, time.Second)
			if s := simReplyOf(t, a.ask("1", `{"texts":["a b","c d"]}`)); s.Available || !strings.Contains(s.Reason, "could not be loaded") {
				t.Fatalf("%+v", s)
			}
			if err := a.ended(2 * time.Second); err != nil {
				t.Fatal(err)
			}
			if opens.Load() != 1 {
				t.Errorf("opens %d, want 1", opens.Load())
			}
		})
	}
}

// With no request for answersServeIdle the process closes the model once and ends; a request in flight holds the
// idle exit off until it is answered.
func TestAnswersServeExitsWhenIdle(t *testing.T) {
	_, emb := similarSetup(t)
	c := countModel(t, emb)
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	emb.hook = func(ctx context.Context, _ []string) ([][]float32, error, bool) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, nil, false
	}
	a := startAnswersServe(t, 10*time.Second)
	a.send(`{"id":"1","op":"similar","params":{"texts":["a b","c d"],"private":true}}`)
	<-entered
	select {
	case a.idle <- time.Now(): // the idle clock fires with a request in flight: ignored
	case <-time.After(5 * time.Second):
		t.Fatal("serve is not waiting on its idle clock")
	}
	select {
	case <-a.done:
		t.Fatalf("serve ended with a request in flight: %v", a.err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	r, _ := a.next()
	if s := simReplyOf(t, r); !s.Available {
		t.Fatalf("%+v", s)
	}
	a.idle <- time.Now()
	if err := a.ended(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if c.opens.Load() != 1 || c.closes.Load() != 1 {
		t.Errorf("opens %d closes %d, want 1 and 1", c.opens.Load(), c.closes.Load())
	}
}

// The idle bound is the constant the docs name, and the real clock is what serve uses outside tests.
func TestAnswersServeIdleIsTwoMinutes(t *testing.T) {
	if answersServeIdle != 120*time.Second {
		t.Fatalf("answersServeIdle %v; docs/RUNTIME.md and the Mac app's comments say 120 s", answersServeIdle)
	}
	s := newAnswersServer(&env{stderr: io.Discard}, time.Second, io.Discard)
	if s.idle != answersServeIdle || s.after == nil {
		t.Fatalf("idle %v", s.idle)
	}
}

// The end of input waits for the request in flight, answers it, and closes the model once; a model never opened is
// never closed.
func TestAnswersServeStdinCloseAnswersThenClosesOnce(t *testing.T) {
	t.Run("in flight", func(t *testing.T) {
		_, emb := similarSetup(t)
		c := countModel(t, emb)
		a := startAnswersServe(t, similarDefaultTimeout)
		if r := a.ask("0", `{"texts":["x y","z w"]}`); !r.OK {
			t.Fatalf("%+v", r)
		}
		release := make(chan struct{})
		emb.hook = func(ctx context.Context, _ []string) ([][]float32, error, bool) {
			<-release
			return nil, nil, false
		}
		a.send(`{"id":"1","op":"similar","params":{"texts":["a b","c d"],"private":true}}`)
		a.pw.Close()
		time.Sleep(50 * time.Millisecond)
		close(release)
		r, _ := a.next()
		if r.ID != "1" || !r.OK {
			t.Fatalf("%+v", r)
		}
		if err := a.ended(5 * time.Second); err != nil {
			t.Fatal(err)
		}
		if c.closes.Load() != 1 {
			t.Errorf("closes %d, want 1", c.closes.Load())
		}
	})
	t.Run("never opened", func(t *testing.T) {
		_, emb := similarSetup(t)
		c := countModel(t, emb)
		a := startAnswersServe(t, similarDefaultTimeout)
		a.pw.Close()
		if err := a.ended(5 * time.Second); err != nil {
			t.Fatal(err)
		}
		if c.opens.Load() != 0 || c.closes.Load() != 0 {
			t.Errorf("opens %d closes %d", c.opens.Load(), c.closes.Load())
		}
	})
	t.Run("a signal", func(t *testing.T) {
		_, emb := similarSetup(t)
		c := countModel(t, emb)
		a := startAnswersServe(t, similarDefaultTimeout)
		a.ask("0", `{"texts":["x y","z w"]}`)
		a.cancel()
		if err := a.ended(5 * time.Second); err != nil {
			t.Fatal(err)
		}
		if c.closes.Load() != 1 {
			t.Errorf("closes %d, want 1", c.closes.Load())
		}
	})
}

// A deadline that passes inside the model or inside the tier pass is the one-shot's "ran out of time" reply, at the
// deadline; a private request's reason keeps nothing for the next run.
func TestAnswersServeDeadline(t *testing.T) {
	inEmbed := func(t *testing.T) {
		_, emb := similarSetup(t)
		emb.hook = func(ctx context.Context, _ []string) ([][]float32, error, bool) {
			<-ctx.Done()
			return nil, ctx.Err(), true
		}
	}
	inTiers := func(t *testing.T) {
		similarSetup(t)
		old := similarTiers
		similarTiers = func(ctx context.Context, _ []string, _ []semantic.Pair) ([]string, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		t.Cleanup(func() { similarTiers = old })
	}
	for name, arrange := range map[string]func(*testing.T){"embed": inEmbed, "tiering": inTiers} {
		t.Run(name, func(t *testing.T) {
			arrange(t)
			// A pass that ran out of time ends the process, so each request has a process of its own.
			for _, private := range []bool{false, true} {
				a := startAnswersServe(t, time.Second)
				start := time.Now()
				r := a.ask(fmt.Sprint(private), fmt.Sprintf(`{"texts":["LinkedIn URL","LinkedIn profile URL"],"private":%v}`, private))
				if d := time.Since(start); d > 4*time.Second {
					t.Fatalf("answered after %v with a 1 s deadline", d)
				}
				s := simReplyOf(t, r)
				if s.Available || !strings.Contains(s.Reason, "ran out of time (1s)") {
					t.Fatalf("%+v", s)
				}
				if kept := strings.Contains(s.Reason, "kept for the next run"); kept == private {
					t.Errorf("private %v: reason %q", private, s.Reason)
				}
				if err := a.ended(2 * time.Second); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// An Embed that never returns (it ignores its context) is never joined by a second one: the request is answered at
// its deadline, and the process then ends by itself (no stdin close, no idle clock) instead of taking the next
// request into the same model. The close is not run under that Embed: it is deferred until it returns.
func TestAnswersServeEndsAfterAnEmbedItLeftRunning(t *testing.T) {
	_, emb := similarSetup(t)
	c := countModel(t, emb)
	shortJoin(t, 10*time.Second) // the ending process must not wait this out
	var notes syncBuffer
	t.Cleanup(setEmbedLateCloseNotes(&notes))
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	var embeds atomic.Int32
	emb.hook = func(context.Context, []string) ([][]float32, error, bool) {
		embeds.Add(1)
		<-release
		return nil, errors.New("released"), true
	}
	a := startAnswersServe(t, time.Second)
	start := time.Now()
	s := simReplyOf(t, a.ask("0", `{"texts":["a b","c d"],"private":true}`))
	if d := time.Since(start); d > time.Second+answersServeBackstop+time.Second || s.Available || !strings.Contains(s.Reason, "ran out of time") {
		t.Fatalf("after %v: %+v", d, s)
	}
	if err := a.ended(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	if n := embeds.Load(); n != 1 {
		t.Fatalf("%d Embed calls entered the model, want 1", n)
	}
	if !strings.Contains(a.stderr.String(), "embedding still running") {
		t.Errorf("stderr %q, want the deferred close named", a.stderr.String())
	}
	if c.closes.Load() != 0 {
		t.Fatalf("closed under a running Embed")
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for c.closes.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if c.closes.Load() != 1 {
		t.Errorf("closes %d after the Embed returned, want 1", c.closes.Load())
	}
}

// A pass the model fails (an error, a panic) is E_RESTART with the model's reply in error.reply, and the process
// closes the model and ends: the next request starts a fresh process with a fresh model, as a one-shot would load one.
func TestAnswersServeEndsAfterTheModelFails(t *testing.T) {
	for name, hook := range map[string]func(context.Context, []string) ([][]float32, error, bool){
		"error": func(context.Context, []string) ([][]float32, error, bool) {
			return nil, errors.New("synthetic poisoned runtime"), true
		},
		"panic": func(context.Context, []string) ([][]float32, error, bool) { panic("synthetic native panic") },
		"bad rows": func(context.Context, []string) ([][]float32, error, bool) {
			return [][]float32{{1, 0}}, nil, true
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, emb := similarSetup(t)
			c := countModel(t, emb)
			emb.hook = hook
			a := startAnswersServe(t, similarDefaultTimeout)
			r := a.ask("1", `{"texts":["a b","c d"],"private":true}`)
			if r.OK || r.Error == nil || r.Error.Code != serveErrRestart || !r.Error.Retryable {
				t.Fatalf("%+v", r)
			}
			var reply simReply
			if err := json.Unmarshal(r.Error.Reply, &reply); err != nil || reply.Available || reply.Reason == "" {
				t.Fatalf("error.reply %s (%v)", r.Error.Reply, err)
			}
			if err := a.ended(5 * time.Second); err != nil {
				t.Fatal(err)
			}
			if c.opens.Load() != 1 || c.closes.Load() != 1 {
				t.Errorf("opens %d closes %d, want 1 and 1", c.opens.Load(), c.closes.Load())
			}
		})
	}
}

// The model is kept only after a pass that finished, or a request answered before any pass. A finished pass, an early
// reply (fewer than two texts), a malformed request, and a request over a bound for its own input (semantic.ErrBounds)
// all leave the process serving with the one model. A pass whose Embed came back only after the deadline (it was late,
// not stuck) did not finish: it is answered "ran out of time" and the process ends. This replaces the test that a late
// Embed kept the process serving: the tracker sees such an Embed return, but a native model keeps working after its
// caller's deadline in ways the tracker cannot see, so a pass that ran out of time never keeps the model.
func TestAnswersServeKeepsTheModelOnlyAfterAPassThatFinished(t *testing.T) {
	_, emb := similarSetup(t)
	c := countModel(t, emb)
	var late atomic.Bool
	emb.hook = func(ctx context.Context, _ []string) ([][]float32, error, bool) {
		if !late.Load() {
			return nil, nil, false
		}
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		return nil, ctx.Err(), true
	}
	oldBounds := similarTiers
	similarTiers = func(ctx context.Context, texts []string, pairs []semantic.Pair) ([]string, error) {
		if len(texts) == 3 && texts[2] == "over a bound" {
			return nil, fmt.Errorf("%w: synthetic", semantic.ErrBounds)
		}
		return oldBounds(ctx, texts, pairs)
	}
	t.Cleanup(func() { similarTiers = oldBounds })
	a := startAnswersServe(t, time.Second)
	if s := simReplyOf(t, a.ask("finished", `{"texts":["LinkedIn URL","LinkedIn profile URL"]}`)); !s.Available {
		t.Fatalf("%+v", s)
	}
	if s := simReplyOf(t, a.ask("early", `{"texts":["only one"]}`)); !s.Available {
		t.Fatalf("%+v", s)
	}
	if r := a.ask("malformed", `{"texts":"no"}`); r.OK || r.Error.Code != serveErrBadRequest {
		t.Fatalf("%+v", r)
	}
	if s := simReplyOf(t, a.ask("bound", `{"texts":["a b","c d","over a bound"]}`)); s.Available || !strings.Contains(s.Reason, "over a bound") {
		t.Fatalf("%+v", s)
	}
	select {
	case <-a.done:
		t.Fatalf("serve ended after a request that finished: %v", a.err)
	default:
	}
	late.Store(true)
	if s := simReplyOf(t, a.ask("late", `{"texts":["Start date","Available from"]}`)); s.Available || !strings.Contains(s.Reason, "ran out of time") {
		t.Fatalf("%+v", s)
	}
	if err := a.ended(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	// The late Embed was still inside the model at the end, so its close ran when it returned.
	deadline := time.Now().Add(2 * time.Second)
	for c.closes.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if c.opens.Load() != 1 || c.closes.Load() != 1 {
		t.Errorf("opens %d closes %d, want 1 and 1", c.opens.Load(), c.closes.Load())
	}
}

// The Tessl binding's shape: Embed returns context.DeadlineExceeded at its deadline while its native worker keeps
// going, so the tracker drains, and Close blocks until that work stops. The pass is answered "ran out of time" and the
// process ends within a bound well under a second, though the model's close is still blocked, and takes no other
// request.
func TestAnswersServeEndsAfterAPassThatRanOutOfTimeWithNativeWorkBusy(t *testing.T) {
	_, emb := similarSetup(t)
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	var embeds, closeEntered, closes atomic.Int32
	emb.hook = func(ctx context.Context, _ []string) ([][]float32, error, bool) {
		embeds.Add(1)
		native := make(chan struct{})
		go func() { <-release; close(native) }() // the worker, which nothing interrupts
		select {
		case <-native:
			return nil, nil, false
		case <-ctx.Done():
			return nil, ctx.Err(), true // the caller is released; the worker is not
		}
	}
	openEmbedder = func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
		return emb, func() error { closeEntered.Add(1); <-release; closes.Add(1); return nil }, nil
	}
	a := startAnswersServe(t, time.Second)
	s := simReplyOf(t, a.ask("1", `{"texts":["a b","c d"],"private":true}`))
	answered := time.Now()
	if s.Available || !strings.Contains(s.Reason, "ran out of time") {
		t.Fatalf("%+v", s)
	}
	if err := a.ended(time.Second); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(answered); d > exitCloseBound+300*time.Millisecond {
		t.Errorf("serve took %v after its answer to end; the close must not hold it", d)
	}
	if n := embeds.Load(); n != 1 {
		t.Fatalf("%d Embed calls, want 1: no request may queue behind the busy model", n)
	}
	// Entered and still blocked: the exit path ran the close, and did not wait for it. When the pass's goroutine is
	// released a moment after serve ends, the close is the deferred one and starts on a goroutine of its own, so it
	// gets a bounded wait to be entered.
	for entered := time.Now().Add(2 * time.Second); closeEntered.Load() == 0 && time.Now().Before(entered); {
		time.Sleep(5 * time.Millisecond)
	}
	if n := closeEntered.Load(); n != 1 {
		t.Fatalf("the model's close was entered %d times within 2s of serve ending, want 1", n)
	}
	if closes.Load() != 0 {
		t.Fatalf("the model's close returned while its native work was busy")
	}
}

// A pass that panics is answered as an internal defect, and the process then ends rather than keep the model that pass
// was using: the model is kept only after a pass that finished.
func TestAnswersServeEndsAfterAPassThatPanics(t *testing.T) {
	_, emb := similarSetup(t)
	c := countModel(t, emb)
	old := similarTiers
	similarTiers = func(context.Context, []string, []semantic.Pair) ([]string, error) {
		panic("synthetic defect")
	}
	t.Cleanup(func() { similarTiers = old })
	a := startAnswersServe(t, time.Second)
	r := a.ask("1", `{"texts":["LinkedIn URL","LinkedIn profile URL"]}`)
	if r.OK || r.Error == nil || r.Error.Code != serveErrInternal || !strings.Contains(r.Error.Message, "synthetic defect") {
		t.Fatalf("%+v", r)
	}
	if err := a.ended(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	if c.opens.Load() != 1 || c.closes.Load() != 1 {
		t.Errorf("opens %d closes %d, want 1 and 1", c.opens.Load(), c.closes.Load())
	}
}

// A pass that ignores its deadline is answered answersServeBackstop after it, and the process ends then, without
// waiting for that pass. Its warm is the model's state when the request was accepted: cold here, though the pass
// opened the model before it stuck.
func TestAnswersServeBackstopAnswersAPassThatIgnoresItsDeadline(t *testing.T) {
	similarSetup(t)
	release := make(chan struct{})
	entered := make(chan struct{}) // the pass has read similarTiers, which the cleanup puts back
	old := similarTiers
	similarTiers = func(_ context.Context, texts []string, pairs []semantic.Pair) ([]string, error) {
		close(entered)
		<-release
		return old(context.Background(), texts, pairs)
	}
	t.Cleanup(func() { similarTiers = old })
	a := startAnswersServe(t, time.Second)
	t.Cleanup(func() { close(release) })
	start := time.Now()
	r1 := a.ask("1", `{"texts":["LinkedIn URL","LinkedIn profile URL"]}`)
	s := simReplyOf(t, r1)
	if d := time.Since(start); d < time.Second || d > time.Second+answersServeBackstop+time.Second || s.Available || !strings.Contains(s.Reason, "ran out of time") {
		t.Fatalf("after %v: %+v", d, s)
	}
	if *r1.Warm {
		t.Errorf("backstop reply says warm; the model was cold when the request was accepted")
	}
	if err := a.ended(time.Second); err != nil {
		t.Fatal(err)
	}
	select { // the cleanup must not restore similarTiers before the pass has read it
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the pass never read similarTiers")
	}
}

// Bad lines are refused as values and the session answers what follows them.
func TestAnswersServeRefusesBadRequests(t *testing.T) {
	_, emb := similarSetup(t)
	c := countModel(t, emb)
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	a := startAnswersServe(t, 10*time.Second)

	a.send(`not json`)
	if r, _ := a.next(); r.Error == nil || r.Error.Code != serveErrBadRequest || r.ID != "" {
		t.Fatalf("%+v", r)
	}
	a.send(`{"op":"similar","params":{"texts":[]}}`)
	if r, _ := a.next(); r.Error == nil || r.Error.Code != serveErrBadRequest {
		t.Fatalf("no id: %+v", r)
	}
	a.send(`{"id":"u","op":"list"}`)
	if r, _ := a.next(); r.ID != "u" || r.Error == nil || r.Error.Code != serveErrBadRequest || !strings.Contains(r.Error.Message, "unknown op") {
		t.Fatalf("unknown op: %+v", r)
	}
	big := fmt.Sprintf(`{"id":"big","op":"similar","params":{"texts":[%q]}}`, strings.Repeat("a", answersServeMaxLine))
	a.send(big)
	if r, _ := a.next(); r.ID != "big" || r.Error == nil || r.Error.Code != serveErrTooLarge {
		t.Fatalf("oversized: %+v", r)
	}
	if r := a.ask("e", `{"texts":[]}`); !r.OK || !simReplyOf(t, r).Available {
		t.Fatalf("empty texts: %+v", r)
	}
	if r := a.ask("p", `{"texts":["a","b"],"min_cos":"x"}`); r.Error == nil || r.Error.Code != serveErrBadRequest {
		t.Fatalf("bad params: %+v", r)
	}
	many := make([]string, semantic.MaxSimilarTexts+1)
	for i := range many {
		many[i] = "w"
	}
	b, _ := json.Marshal(map[string]any{"texts": many})
	if s := simReplyOf(t, a.ask("many", string(b))); s.Available || !strings.Contains(s.Reason, "at most") {
		t.Fatalf("over MaxSimilarTexts: %+v", s)
	}

	// While one request runs: the same id again is refused as a duplicate, another id is E_BUSY, hello answers.
	emb.hook = func(ctx context.Context, _ []string) ([][]float32, error, bool) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return nil, nil, false
	}
	a.send(`{"id":"run","op":"similar","params":{"texts":["a b","c d"],"private":true}}`)
	<-entered
	a.send(`{"id":"run","op":"similar","params":{"texts":["a b","c d"]}}`)
	if r, _ := a.next(); r.ID != "run" || r.Error == nil || r.Error.Code != serveErrBadRequest || !strings.Contains(r.Error.Message, "already running") {
		t.Fatalf("duplicate id: %+v", r)
	}
	a.send(`{"id":"other","op":"similar","params":{"texts":["a b","c d"]}}`)
	if r, _ := a.next(); r.ID != "other" || r.Error == nil || r.Error.Code != serveErrBusy {
		t.Fatalf("busy: %+v", r)
	}
	a.send(`{"id":"h","op":"hello"}`)
	if r, _ := a.next(); r.ID != "h" || !r.OK {
		t.Fatalf("hello while busy: %+v", r)
	}
	close(release)
	if r, _ := a.next(); r.ID != "run" || !r.OK {
		t.Fatalf("%+v", r)
	}
	// An id already answered may be used again.
	emb.hook = nil
	if r := a.ask("run", `{"texts":["a b","c d"]}`); !r.OK {
		t.Fatalf("%+v", r)
	}
	if c.opens.Load() != 1 {
		t.Errorf("opens %d", c.opens.Load())
	}
}

// A private request leaves nothing behind it: no vector cache, no line on stderr, nothing a later request can find.
func TestAnswersServePrivateLeavesNothingBehind(t *testing.T) {
	stateDir, emb := similarSetup(t)
	a := startAnswersServe(t, similarDefaultTimeout)
	secret := []string{"Synthetic saved value one", "Synthetic saved value two", "Synthetic option"}
	priv, _ := json.Marshal(map[string]any{"texts": secret, "split": 2, "private": true, "min_cos": 0.1})
	r := a.ask("p", string(priv))
	var got struct {
		simReply
		Private bool `json:"private"`
	}
	if err := json.Unmarshal(r.Result, &got); err != nil || !got.Available || !got.Private {
		t.Fatalf("%s", r.Result)
	}
	n := emb.count()
	if _, err := os.Stat(filepath.Join(semanticDir(stateDir), "semantic-vectors.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a private request wrote the vector cache (stat err %v)", err)
	}
	// The same texts asked again, private or not, are embedded again: nothing of the first is kept.
	a.ask("p2", string(priv))
	if emb.count() == n {
		t.Error("a second private request was served from something kept")
	}
	n = emb.count()
	plain, _ := json.Marshal(map[string]any{"texts": secret})
	a.ask("o", string(plain))
	if emb.count() == n {
		t.Error("an ordinary request found the private texts kept")
	}
	a.pw.Close()
	if err := a.ended(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	for _, s := range secret {
		if strings.Contains(a.stderr.String(), s) || strings.Contains(r.String(), s) {
			t.Errorf("%q is in stderr or the reply", s)
		}
	}
	if a.stderr.String() != "" {
		t.Errorf("stderr %q, want nothing", a.stderr.String())
	}
}

// String is the response as the test saw it, for a containment check.
func (r answersResponse) String() string {
	b, _ := json.Marshal(r)
	return string(b)
}

// A request under another configured snapshot is refused E_RESTART and the process ends: it never holds two models.
func TestAnswersServeEndsWhenTheSnapshotChanges(t *testing.T) {
	_, emb := similarSetup(t)
	c := countModel(t, emb)
	a := startAnswersServe(t, similarDefaultTimeout)
	a.ask("1", `{"texts":["a b","c d"]}`)
	cfgPath := os.Getenv("VANI_CONFIG")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Semantic.Snapshot = filepath.Join(t.TempDir(), "other-snapshot")
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	r := a.ask("2", `{"texts":["a b","c d"]}`)
	if r.OK || r.Error.Code != serveErrRestart || !r.Error.Retryable {
		t.Fatalf("%+v", r)
	}
	if err := a.ended(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if c.opens.Load() != 1 || c.closes.Load() != 1 {
		t.Errorf("opens %d closes %d", c.opens.Load(), c.closes.Load())
	}
}

func TestAnswersServeFlags(t *testing.T) {
	setup(t)
	for _, args := range [][]string{{"answers", "serve", "extra"}, {"answers", "serve", "--timeout", "0s"}, {"answers", "serve", "--timeout", "3m"}, {"answers", "bogus"}} {
		mustCode(t, 2, args...)
	}
}

// shortJoin shortens the joined closer's wait for an abandoned Embed.
func shortJoin(t *testing.T, d time.Duration) {
	t.Helper()
	old := idleEmbedJoin
	idleEmbedJoin = d
	t.Cleanup(func() { idleEmbedJoin = old })
}

// answersServer opens VectorCache once on the first non-private request, reuses
// that handle on subsequent non-private requests, reloads when another process
// updates semantic-vectors.json, and never touches VectorCache on private
// requests.
func TestAnswersServeReusesVectorCacheAndReloadsOnExternalChange(t *testing.T) {
	stateDir, emb := similarSetup(t)
	dir := semanticDir(stateDir)
	var vcOpens atomic.Int32
	oldOpen := openVectorCache
	openVectorCache = func(d string, max int) (*semantic.VectorCache, error) {
		vcOpens.Add(1)
		return semantic.OpenVectorCache(d, max)
	}
	t.Cleanup(func() { openVectorCache = oldOpen })

	a := startAnswersServe(t, similarDefaultTimeout)

	// 1. Private request first: must never open or create semantic-vectors.json.
	r := a.ask("priv1", `{"texts":["Secret salary expectation","Another private value"],"private":true}`)
	if s := simReplyOf(t, r); !s.Available {
		t.Fatalf("priv1: %+v", s)
	}
	if got := vcOpens.Load(); got != 0 {
		t.Fatalf("private request opened VectorCache %d times, want 0", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "semantic-vectors.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private request created semantic-vectors.json: %v", err)
	}

	// 2. Multiple non-private requests: must open VectorCache exactly once and reuse it.
	for i := range 3 {
		r := a.ask(fmt.Sprintf("np%d", i), `{"texts":["LinkedIn profile URL","LinkedIn URL"]}`)
		if s := simReplyOf(t, r); !s.Available {
			t.Fatalf("np%d: %+v", i, s)
		}
	}
	if got := vcOpens.Load(); got != 1 {
		t.Fatalf("3 non-private requests opened VectorCache %d times, want 1", got)
	}

	// 3. External writer updates semantic-vectors.json with a new text vector.
	extText := "Externally pre-cached question wording"
	extVecs, err := emb.Embed(context.Background(), []string{extText}, semantic.KindSimilarity)
	if err != nil || len(extVecs) != 1 {
		t.Fatalf("embed external text: %v", err)
	}
	extVC, err := semantic.OpenVectorCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := extVC.Put(emb.Model(), semantic.KindSimilarity, extText, extVecs[0]); err != nil {
		t.Fatal(err)
	}
	if err := extVC.Save(); err != nil {
		t.Fatal(err)
	}

	// Ask about the externally cached text + already cached text: ReloadIfChanged
	// should pick up the new file without calling OpenVectorCache again and with
	// zero new Embed calls.
	emb.mu.Lock()
	callsBefore := emb.calls
	emb.mu.Unlock()
	r = a.ask("after-ext", fmt.Sprintf(`{"texts":[%q,"LinkedIn URL"]}`, extText))
	if s := simReplyOf(t, r); !s.Available {
		t.Fatalf("after-ext: %+v", s)
	}
	if got := vcOpens.Load(); got != 1 {
		t.Fatalf("request after external write called OpenVectorCache %d times, want 1 (ReloadIfChanged)", got)
	}
	emb.mu.Lock()
	callsDelta := emb.calls - callsBefore
	emb.mu.Unlock()
	if callsDelta != 0 {
		t.Fatalf("request after external write made %d Embed calls, want 0 (should hit reloaded cache)", callsDelta)
	}

	// 4. Another private request: must not cache its text or open VectorCache.
	r = a.ask("priv2", `{"texts":["Private answer alpha","Private answer beta"],"private":true}`)
	if s := simReplyOf(t, r); !s.Available {
		t.Fatalf("priv2: %+v", s)
	}
	if got := vcOpens.Load(); got != 1 {
		t.Fatalf("second private request opened VectorCache: total=%d, want 1", got)
	}
	checkVC, err := semantic.OpenVectorCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if checkVC.Has(emb.Model(), semantic.KindSimilarity, "Private answer alpha") {
		t.Fatal("private text leaked into VectorCache on disk")
	}
}
