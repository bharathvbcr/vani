package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/semantic"
)

// `vani answers serve` answers `vani answers similar` requests from one process that keeps the embedding model
// loaded between them, so a Fill's meaning checks do not each pay a process start and a model load. The Mac app's
// agent starts it on the first request and talks to it over stdin and stdout (macos SimilarResident.swift).
//
// The wire is `vani jobs serve`'s (jobsserve.go): NDJSON, one request per line and exactly one response line per
// request, with its error shape and codes, and a hello op:
//
//	{"id":"7","op":"similar","params":{"texts":[...],"split":1,"private":true,"min_cos":0.5}}
//	{"id":"7","ok":true,"result":{...},"warm":true}
//	{"id":"7","ok":false,"error":{"code":"E_BAD_REQUEST","message":"...","reply":{"error":"...","code":"runtime"}}}
//
// params is exactly the request `answers similar` reads on stdin, and result is exactly the reply it prints: both
// run checkSimilar and embedSimilar, so the bytes are the same (TestAnswersServeRepliesAsTheOneShotDoes). warm says
// whether the model was already loaded when the request arrived. A malformed request is E_BAD_REQUEST with the
// one-shot's own failure reply in error.reply.
//
// Unlike jobs serve it answers one request at a time: the model runs one batch at a time anyway, and a second
// request while one is running is refused E_BUSY (retryable) rather than queued, so a caller never waits behind a
// stuck one. Each request has --timeout, as the one-shot has, and is answered by it: a pass still running then is
// the one-shot's "ran out of time" reply. A pass that ignores its deadline is answered answersServeBackstop later
// with that reply anyway; the process takes no other request until it returns (E_BUSY).
//
// A pass that ran out of time can leave an Embed running: semantic's callEmbed returns at the deadline and leaves the
// model's call to finish on its own goroutine (semantic.go callEmbed), and the model takes no context once loaded. A
// second call into that model would run beside it, so the process does not take another request after one: the
// request's answer is written, the model's close is deferred until that Embed returns (openEmbedderJoining with no
// join wait) and the process ends, so the caller starts a fresh one.
//
// The model is opened on the first request that needs one (openJoinedEmbedder), kept, and closed once, by its
// joined closer, when the process ends: stdin closing (after the request in flight is answered), a signal, or
// answersServeIdle with no request. A request whose config names another snapshot than the open model's is refused
// E_RESTART and the process ends, so a caller starts a fresh one; it never holds two models. So is a request whose
// pass the model failed (unavailable, a bad answer, a panic: embedSimilar's modelFailed), with the model's reply in
// error.reply: the one-shot loads a fresh model each run, and the next process does too. A pass that ran out of
// time, or a request refused for its own input, is answered as the one-shot answers it and the model is kept.
//
// A private request leaves nothing behind it: no vector cache read or write (embedSimilar), no log line, and the
// server keeps nothing of a request once it is answered. The only lines on stderr are a failed model close and an
// internal defect, which carry no request text.

// answersServeProtocol is the wire's major version (jobsServeProtocol's rule).
const answersServeProtocol = 1

// answersServeIdle is how long the process waits for a request before it closes the model and exits. The model is
// about 1.1 GB resident while loaded. One Fill asks a few meaning checks within seconds, and the steps of one
// multi-page application (Next, then the next page's Fill) come a minute or so apart, so two minutes keeps the model
// warm across one application and gives the memory back two minutes after the last one.
const answersServeIdle = 120 * time.Second

// answersServeMaxLine bounds a request line: a whole `answers similar` request (maxSimilarInput) and its envelope.
const answersServeMaxLine = maxSimilarInput + 64<<10

// answersServeBackstop is how long past a request's deadline its answer waits for a pass that ignores the deadline
// before the "ran out of time" reply is written without it. The Mac agent runs serve with --timeout 5s
// (SimilarOp.vaniSeconds) and stops waiting 7 s after it sent the request (SimilarOp.processSeconds), so the backstop
// reply comes at 5 + 1 = 6 s, a second before the caller's hard limit, and the caller still has that second for
// its one-shot fallback's floor (SimilarLabels.minFallbackSeconds).
const answersServeBackstop = 1 * time.Second

// answersServeAbandonWait is how long a request that ran out of time waits for an Embed it left running to return
// before the process treats the model as busy for good and ends after answering. It is inside the backstop
// (0.5 s < answersServeBackstop), so the answer is still the worker's.
const answersServeAbandonWait = 500 * time.Millisecond

// serveErrRestart refuses a request this process cannot answer with its open model (another snapshot configured, or
// the model failed during the pass: unavailable, a bad answer, a panic); the process ends after it, and the caller
// starts a new one. Retryable.
const serveErrRestart = "E_RESTART"

// answersServeStdin is the request stream; a test replaces it.
var answersServeStdin io.Reader = os.Stdin

// answersHello is hello's result.
type answersHello struct {
	Protocol   int                     `json:"protocol"`
	Ops        []string                `json:"ops"`
	OpLimits   map[string]serveOpLimit `json:"op_limits"`
	IdleExitMS int64                   `json:"idle_exit_ms"`
	MaxLine    int                     `json:"max_line"`
}

// answersResponse is serveResponse with warm, which only a similar answer carries.
type answersResponse struct {
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *serveError     `json:"error,omitempty"`
	Warm   *bool           `json:"warm,omitempty"`
}

func (e *env) cmdAnswersServe(args []string) error {
	fs := e.newFlags("answers serve")
	timeout := fs.Duration("timeout", similarDefaultTimeout, fmt.Sprintf("each request's deadline, a model load included (1s to %v)", semantic.SimilarDeadline))
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), `usage: vani answers serve [--timeout D]

Answers vani answers similar requests as NDJSON on stdin and stdout, keeping the embedding model
loaded between them (about 1.1 GB). One request per line:
  {"id":"1","op":"similar","params":{"texts":[...]}}   params: the request answers similar reads
  {"id":"2","op":"hello"}
and one response line per request:
  {"id":"1","ok":true,"result":{...},"warm":false}     result: the reply answers similar prints
  {"id":"1","ok":false,"error":{"code":"E_BUSY","message":"...","retryable":true}}
One request runs at a time (another is E_BUSY); each is answered by --timeout. The model loads on
the first request and the process exits when stdin closes or after %v with no request.
`, answersServeIdle)
	}
	if err := parse(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("answers serve: takes no arguments (requests arrive on stdin)")
	}
	if *timeout < time.Second || *timeout > semantic.SimilarDeadline {
		return usagef("answers serve: --timeout must be between 1s and %v", semantic.SimilarDeadline)
	}
	ctx, stop := signalContext()
	defer stop()
	return newAnswersServer(e, *timeout, e.stdout).serve(ctx, answersServeStdin)
}

// answersServer is one `vani answers serve` process. Only serve's goroutine writes responses.
type answersServer struct {
	base    *env
	timeout time.Duration
	idle    time.Duration
	// after is the idle clock: a channel that fires once d has passed. Tests replace it.
	after func(d time.Duration) <-chan time.Time
	out   *bufio.Writer
	errw  io.Writer

	mu       sync.Mutex
	emb      semantic.Embedder
	closeEmb func() error
	snapshot string
	closed   bool // the model is closed for good; a model opened after this is closed at once
	// ending is set when an Embed was left running: the close then defers to its return instead of waiting for it.
	ending bool
}

func newAnswersServer(e *env, timeout time.Duration, out io.Writer) *answersServer {
	return &answersServer{base: e, timeout: timeout, idle: answersServeIdle, after: time.After,
		out: bufio.NewWriter(out), errw: &lockedWriter{w: e.stderr}}
}

// answersLine is one request line read, or why reading stopped.
type answersLine struct {
	line []byte
	err  error
}

// answersDone is a similar request's outcome, from its worker.
type answersDone struct {
	id   string
	resp answersResponse
	// restart ends the process once resp is written: another snapshot is configured, or an Embed was left running.
	restart bool
}

// serve answers requests from r until it ends, ctx ends, or answersServeIdle passes with no request, and then
// closes the model. A read error other than the end of input is returned.
func (s *answersServer) serve(ctx context.Context, r io.Reader) error {
	defer s.closeModel()
	stop := make(chan struct{})
	defer close(stop)
	lines := make(chan answersLine)
	go func() {
		defer close(lines)
		br := bufio.NewReaderSize(r, 64<<10)
		for {
			line, err := readServeLineMax(br, answersServeMaxLine)
			select {
			case lines <- answersLine{line: line, err: err}:
			case <-stop:
				return
			}
			var big lineTooLarge
			if err != nil && !errors.As(err, &big) {
				return
			}
		}
	}()

	var (
		inFlight string             // the id of the request being answered, "" when none
		warm     bool               // whether the model was open when inFlight was accepted
		worker   <-chan answersDone // its outcome
		backstop <-chan time.Time   // its last moment
		running  bool               // a worker has not returned (it may outlive its answer)
		results  = make(chan answersDone, 1)
		idle     = s.after(s.idle)
		eof      bool
	)
	for {
		if eof && inFlight == "" {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-idle:
			if inFlight != "" {
				idle = s.after(s.idle)
				continue
			}
			return nil
		case d := <-worker:
			running, worker = false, nil
			if d.id == inFlight {
				inFlight, backstop = "", nil
				s.write(d.resp)
			}
			if d.restart {
				return nil
			}
			idle = s.after(s.idle)
		case <-backstop:
			r := unavailableSimilar(fmt.Sprintf("the similarity pass ran out of time (%v)", s.timeout), nil)
			s.write(s.similarResult(inFlight, r, warm))
			inFlight, backstop = "", nil
			idle = s.after(s.idle)
		case l, ok := <-lines:
			if !ok {
				eof, lines = true, nil
				continue
			}
			if errors.Is(l.err, io.EOF) {
				eof, lines = true, nil
				continue
			}
			var big lineTooLarge
			if errors.As(l.err, &big) {
				s.write(answersResponse{ID: recoverServeID(big.head), Error: &serveError{Code: serveErrTooLarge,
					Message: fmt.Sprintf("request line exceeds %d bytes", answersServeMaxLine)}})
				continue
			}
			if l.err != nil {
				return fmt.Errorf("answers serve: read a request: %w", l.err)
			}
			if len(bytes.TrimSpace(l.line)) == 0 {
				continue
			}
			idle = s.after(s.idle)
			var req serveRequest
			if err := json.Unmarshal(l.line, &req); err != nil {
				s.write(answersResponse{Error: badServeRequest("malformed request line: %v", err)})
				continue
			}
			switch {
			case req.ID == "":
				s.write(answersResponse{Error: badServeRequest("request has no id; a response the host cannot route looks like a hang")})
			case req.ID == inFlight:
				s.write(answersResponse{ID: req.ID, Error: badServeRequest("request %s is already running", req.ID)})
			case req.Op == "hello":
				s.write(s.hello(req.ID))
			case req.Op != "similar":
				s.write(answersResponse{ID: req.ID, Error: badServeRequest("unknown op %q", req.Op)})
			case inFlight != "" || running:
				s.write(answersResponse{ID: req.ID, Error: &serveError{Code: serveErrBusy, Retryable: true,
					Message: "a request is already running"}})
			default:
				inFlight, running, warm = req.ID, true, s.isWarm()
				worker = results
				backstop = time.After(s.timeout + answersServeBackstop)
				go func(id string, params json.RawMessage) { results <- s.similar(ctx, id, params) }(req.ID, req.Params)
			}
		}
	}
}

// similar answers one similar request, as `answers similar` would with params on its stdin.
func (s *answersServer) similar(ctx context.Context, id string, params json.RawMessage) (d answersDone) {
	d.id = id
	defer func() {
		if p := recover(); p != nil {
			fmt.Fprintf(s.errw, "vani: answers serve: internal defect: %v\n%s\n", p, debug.Stack())
			d.resp, d.restart = answersResponse{ID: id, Error: &serveError{Code: serveErrInternal, Message: fmt.Sprintf("internal defect: %v", p)}}, false
		}
	}()
	warm := s.isWarm()
	job, early, err := checkSimilar(params)
	if err != nil {
		d.resp = answersResponse{ID: id, Error: s.malformed(err)}
		return d
	}
	if early != nil {
		d.resp = s.similarResult(id, *early, warm)
		return d
	}
	cfg, early := s.base.similarConfig()
	if early != nil {
		d.resp = s.similarResult(id, *early, warm)
		return d
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	emb, err := s.model(ctx, cfg.Semantic.Snapshot, func(ctx context.Context) (semantic.Embedder, func() error, error) {
		return openEmbedderJoining(ctx, cfg, s.joinBound)
	})
	switch {
	case errors.Is(err, errOtherSnapshot):
		d.resp = answersResponse{ID: id, Error: &serveError{Code: serveErrRestart, Retryable: true,
			Message: "the configured embedding model changed; this process ends, start another"}}
		d.restart = true
		return d
	case err != nil:
		d.resp = s.similarResult(id, unavailableSimilar("the embedding model could not be loaded", err), warm)
		return d
	}
	reply, modelFailed := s.base.embedSimilar(ctx, s.timeout, emb, job)
	d.resp = s.similarResult(id, reply, warm)
	if modelFailed {
		// The one-shot would load a fresh model next time; so does the caller's next process. This request is
		// E_RESTART, so the caller runs its one-shot now; error.reply is what this model answered.
		se := &serveError{Code: serveErrRestart, Retryable: true,
			Message: "the embedding model failed; this process ends, start another"}
		if d.resp.OK {
			se.Reply = d.resp.Result
		}
		d.resp = answersResponse{ID: id, Error: se}
		d.restart = true
	}
	if embedLeftRunning(emb, answersServeAbandonWait) {
		s.mu.Lock()
		s.ending = true
		s.mu.Unlock()
		d.restart = true
	}
	return d
}

// embedLeftRunning reports whether an Embed is still inside emb after waiting up to wait for it: one that callEmbed
// left behind at its deadline. emb is the tracker openEmbedderJoining returns; any other embedder has no record of
// its calls, and reads as none running.
func embedLeftRunning(emb semantic.Embedder, wait time.Duration) bool {
	t, ok := emb.(*semantic.TrackedEmbedder)
	return ok && !t.Wait(wait)
}

// joinBound is how long the model's close waits for an Embed still inside it: idleEmbedJoin, or nothing once one was
// left running (the close then runs when it returns, and the process does not wait).
func (s *answersServer) joinBound() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ending {
		return 0
	}
	return idleEmbedJoin
}

// errOtherSnapshot is model's answer for a snapshot other than the open model's.
var errOtherSnapshot = errors.New("another snapshot is configured")

// model is the open model, opened by open on the first call. A failed open is not kept: the next call tries again.
// The model of another snapshot is never opened beside it (errOtherSnapshot).
func (s *answersServer) model(ctx context.Context, snapshot string, open func(context.Context) (semantic.Embedder, func() error, error)) (semantic.Embedder, error) {
	s.mu.Lock()
	if s.emb != nil {
		emb, same := s.emb, s.snapshot == snapshot
		s.mu.Unlock()
		if !same {
			return nil, errOtherSnapshot
		}
		return emb, nil
	}
	s.mu.Unlock()
	// Only one request runs at a time, so no other open races this one; the close may.
	emb, closeEmb, err := open(ctx)
	if err != nil {
		return nil, err
	}
	if emb == nil {
		if closeEmb != nil {
			s.reportClose(closeEmb())
		}
		return nil, fmt.Errorf("%w: no embedder", semantic.ErrUnavailable)
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.reportClose(closeEmb())
		return nil, fmt.Errorf("%w: the process is ending", semantic.ErrUnavailable)
	}
	s.emb, s.closeEmb, s.snapshot = emb, closeEmb, snapshot
	s.mu.Unlock()
	return emb, nil
}

// isWarm reports whether the model is open.
func (s *answersServer) isWarm() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.emb != nil
}

// closeModel closes the model once, with its joined closer, and keeps any later open from staying open.
func (s *answersServer) closeModel() {
	s.mu.Lock()
	closeEmb := s.closeEmb
	s.closed, s.emb, s.closeEmb = true, nil, nil
	s.mu.Unlock()
	if closeEmb != nil {
		s.reportClose(closeEmb())
	}
}

// reportClose writes a failed close as one line; it carries the model's error only, never a request's text.
func (s *answersServer) reportClose(err error) {
	if err != nil {
		fmt.Fprintf(s.errw, "vani: answers serve: %s\n", closeNote(err))
	}
}

// malformed is a request the one-shot would refuse: E_BAD_REQUEST, with the one-shot's own failure reply.
func (s *answersServer) malformed(err error) *serveError {
	se := badServeRequest("%v", err)
	var b bytes.Buffer
	if writeJSON(&b, errorReply{err.Error(), envelopeCode(err)}) == nil {
		se.Reply = json.RawMessage(bytes.TrimSpace(b.Bytes()))
	}
	return se
}

// similarResult is a similar answer: r encoded exactly as the one-shot prints it, and warm.
func (s *answersServer) similarResult(id string, r similarReply, warm bool) answersResponse {
	var b bytes.Buffer
	if err := writeJSON(&b, r); err != nil {
		return answersResponse{ID: id, Error: &serveError{Code: serveErrInternal, Message: "the reply did not encode: " + err.Error()}}
	}
	return answersResponse{ID: id, OK: true, Result: json.RawMessage(bytes.TrimSpace(b.Bytes())), Warm: &warm}
}

func (s *answersServer) hello(id string) answersResponse {
	h := answersHello{Protocol: answersServeProtocol, Ops: []string{"hello", "similar"},
		OpLimits:   map[string]serveOpLimit{"similar": {DeadlineMS: s.timeout.Milliseconds()}},
		IdleExitMS: s.idle.Milliseconds(), MaxLine: answersServeMaxLine}
	b, err := json.Marshal(h)
	if err != nil {
		return answersResponse{ID: id, Error: &serveError{Code: serveErrInternal, Message: err.Error()}}
	}
	return answersResponse{ID: id, OK: true, Result: b}
}

// write writes one response line, encoded as the commands encode their replies.
func (s *answersServer) write(resp answersResponse) {
	var b bytes.Buffer
	if err := writeJSON(&b, resp); err != nil {
		b.Reset()
		writeJSON(&b, answersResponse{ID: resp.ID, Error: &serveError{Code: serveErrInternal, Message: "response did not encode: " + err.Error()}})
	}
	s.out.Write(b.Bytes())
	if err := s.out.Flush(); err != nil {
		fmt.Fprintf(s.errw, "vani: answers serve: write a response: %v\n", err)
	}
}
