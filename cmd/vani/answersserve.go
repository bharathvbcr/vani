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
// with that reply anyway.
//
// The process keeps its model only after a pass that finished (embedSimilar's similarFinished: pairs, or a request
// refused for its own input), or a request answered before any pass (checkSimilar's and similarConfig's early
// replies). Every other request is answered and then the process ends, so the caller's next request starts a fresh
// process with a fresh model:
//   - a pass that ran out of time, or one the backstop answered: a loaded model finishes a call it has begun whatever
//     its caller's context says (the Tessl binding releases its caller at the deadline and keeps its worker busy until
//     the work stops), so a next request would queue behind that work, invisible to the embedder's tracker;
//   - a model that could not be opened, or whose open ran out of time;
//   - a model that failed during the pass (unavailable, a bad answer, a panic): refused E_RESTART, with the model's
//     reply in error.reply, so the caller runs its one-shot now;
//   - a config naming another snapshot than the open model's: refused E_RESTART; the process never holds two models;
//   - a panic in the pass outside the model (an internal defect): answered E_INTERNAL, since the pass did not finish.
//
// The model is opened on the first request that needs one, kept, and closed once when the process ends: stdin
// closing (after the request in flight is answered), a signal, answersServeIdle with no request, or one of the ends
// above. That close never holds the exit (openEmbedderForExit): with an Embed still inside it is deferred until that
// Embed returns, and otherwise it runs for at most exitCloseBound, so native work the tracker cannot see does not keep
// the process (and its 1.1 GB) alive.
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
the first request and the process exits when stdin closes, after %v with no request, and
after answering a request whose pass did not finish (out of time, a model that failed or did
not load): the next request needs a fresh process.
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
	vc       *semantic.VectorCache // reused across non-private requests; reloaded only when file changes
	// vcMu serializes vectorCache, so concurrent requests open, reload or replace the shared cache one at a time
	// (s.mu is not held for that file I/O, so isWarm and closeModel never wait on it).
	vcMu   sync.Mutex
	closed bool // the model is closed for good; a model opened after this is closed at once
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
	// restart ends the process once resp is written: the pass did not finish (similarOutcome), the model did not
	// open, or another snapshot is configured.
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
			// The pass is still running: answer as the one-shot would, then end with it unjoined.
			r := unavailableSimilar(fmt.Sprintf("the similarity pass ran out of time (%v)", s.timeout), nil)
			s.write(s.similarResult(inFlight, r, warm))
			return nil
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
			// A pass that panicked did not finish: answer, then end the process rather than keep its model.
			d.resp, d.restart = answersResponse{ID: id, Error: &serveError{Code: serveErrInternal, Message: fmt.Sprintf("internal defect: %v", p)}}, true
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
		return openEmbedderForExit(ctx, cfg)
	})
	switch {
	case errors.Is(err, errOtherSnapshot):
		d.resp = answersResponse{ID: id, Error: &serveError{Code: serveErrRestart, Retryable: true,
			Message: "the configured embedding model changed; this process ends, start another"}}
		d.restart = true
		return d
	case err != nil:
		d.resp = s.similarResult(id, unavailableSimilar("the embedding model could not be loaded", err), warm)
		d.restart = true
		return d
	}
	var cache *semantic.VectorCache
	var cacheNote string
	if !job.private {
		cache, cacheNote = s.vectorCache()
	}
	reply, outcome := s.base.embedSimilar(ctx, s.timeout, emb, cache, cacheNote, job)
	d.resp = s.similarResult(id, reply, warm)
	d.restart = outcome != similarFinished
	if outcome == similarModelFailed {
		// The one-shot would load a fresh model next time; so does the caller's next process. This request is
		// E_RESTART, so the caller runs its one-shot now; error.reply is what this model answered.
		se := &serveError{Code: serveErrRestart, Retryable: true,
			Message: "the embedding model failed; this process ends, start another"}
		if d.resp.OK {
			se.Reply = d.resp.Result
		}
		d.resp = answersResponse{ID: id, Error: se}
	}
	return d
}

// errOtherSnapshot is model's answer for a snapshot other than the open model's.
var errOtherSnapshot = errors.New("another snapshot is configured")

// model is the open model, opened by open on the first call. A failed open is not kept (serve then ends the process).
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

// vectorCache returns the server's resident VectorCache for non-private
// requests, opening it lazily on first use and calling ReloadIfChanged on
// subsequent requests so external updates are picked up without reopening an
// unchanged file.
func (s *answersServer) vectorCache() (*semantic.VectorCache, string) {
	s.vcMu.Lock()
	defer s.vcMu.Unlock()
	s.mu.Lock()
	vc := s.vc
	s.mu.Unlock()
	if vc != nil {
		err := vc.ReloadIfChanged()
		if err == nil {
			return vc, ""
		}
		if errors.Is(err, semantic.ErrCache) {
			vc, note := s.base.similarCache()
			s.mu.Lock()
			if !s.closed {
				s.vc = vc
			}
			s.mu.Unlock()
			return vc, note
		}
		s.mu.Lock()
		s.vc = nil
		s.mu.Unlock()
		return nil, "the vector cache could not be opened, so nothing is cached: " + oneLine(err.Error(), 120)
	}
	vc, note := s.base.similarCache()
	s.mu.Lock()
	if !s.closed {
		s.vc = vc
	}
	s.mu.Unlock()
	return vc, note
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
	s.closed, s.emb, s.closeEmb, s.vc = true, nil, nil, nil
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
		_ = writeJSON(&b, answersResponse{ID: resp.ID, Error: &serveError{Code: serveErrInternal, Message: "response did not encode: " + err.Error()}})
	}
	_, _ = s.out.Write(b.Bytes())
	if err := s.out.Flush(); err != nil {
		fmt.Fprintf(s.errw, "vani: answers serve: write a response: %v\n", err)
	}
}
