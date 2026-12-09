package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// errCDPUnsupported signals that --remote-debugging-pipe cannot be used on this
// platform so callers can fall back cleanly.
var errCDPUnsupported = errors.New("cdp --remote-debugging-pipe unsupported on this platform")

const (
	// maxCDPFrameBytes bounds a single NUL-delimited CDP message (enough for a
	// multi-page base64 PDF response while preventing unbounded memory growth).
	maxCDPFrameBytes = 64 << 20
	// maxCDPSstderrBytes bounds captured Chrome stderr for error diagnostics.
	maxCDPStderrBytes = 8 << 10
	// cdpCloseGrace bounds how long Close waits for Browser.close before killing
	// the process group.
	cdpCloseGrace = 500 * time.Millisecond
)

type cappedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buf.Len() < c.max {
		rem := c.max - c.buf.Len()
		if len(p) > rem {
			_, _ = c.buf.Write(p[:rem])
		} else {
			_, _ = c.buf.Write(p)
		}
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.TrimSpace(c.buf.String())
}

type cdpRequest struct {
	ID        int64  `json:"id"`
	Method    string `json:"method"`
	Params    any    `json:"params,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
}

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data,omitempty"`
}

func (e *cdpError) Error() string {
	if e.Data != "" {
		return fmt.Sprintf("cdp error %d: %s (%s)", e.Code, e.Message, e.Data)
	}
	return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message)
}

type cdpMessage struct {
	ID        int64          `json:"id,omitempty"`
	Method    string         `json:"method,omitempty"`
	SessionID string         `json:"sessionId,omitempty"`
	Params    jsontext.Value `json:"params,omitempty"`
	Result    jsontext.Value `json:"result,omitempty"`
	Error     *cdpError      `json:"error,omitempty"`
}

type cdpResponse struct {
	result jsontext.Value
	err    error
}

// cdpSession drives a single headless Chrome instance over --remote-debugging-pipe
// using NUL-delimited JSON-RPC frames.
type cdpSession struct {
	cmd         *exec.Cmd
	cancelCmd   context.CancelFunc
	cleanupProf func()
	removeExit  func()
	writePipe   *os.File
	readPipe    *os.File
	stderr      *cappedBuffer

	sessionID string
	nextID    atomic.Int64

	writeMu sync.Mutex

	mu            sync.Mutex
	pending       map[int64]chan cdpResponse
	loadEvents    chan struct{}
	loadedLoaders map[string]struct{}
	loadSignal    chan struct{}
	closed        bool
	readErr       error

	readDone  chan struct{}
	closeOnce sync.Once
}

func chromeCDPArgs(prof string) []string {
	a := []string{
		"--headless=new",
		"--disable-gpu",
		"--hide-scrollbars",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--run-all-compositor-stages-before-draw",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-sync",
		"--disable-default-apps",
		"--no-pings",
		"--metrics-recording-only",
		"--disable-domain-reliability",
		"--remote-debugging-pipe",
		"--user-data-dir=" + prof,
		"--window-size=1100,1600",
	}
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		a = append(a, "--no-sandbox")
	}
	return append(a, "about:blank")
}

// startCDPSession launches one headless Chrome process with --remote-debugging-pipe,
// opens a clean page target, attaches with flattened session routing, and enables Page events.
func startCDPSession() (*cdpSession, error) {
	bin, err := chromePath()
	if err != nil {
		return nil, err
	}
	prof, cleanupProf, err := scratchDir("rkb-chrome-")
	if err != nil {
		return nil, fmt.Errorf("chrome profile dir: %w", err)
	}

	cmdCtx, cancelCmd := context.WithCancel(rootContext())
	// bin is resolved solely by chromePath() from trusted local config, RKB_CHROME,
	// or PATH lookup (never from untrusted HTML or web content) and invoked directly
	// without a shell.
	// nosemgrep: go.lang.security.audit.dangerous-exec-command
	cmd := exec.CommandContext(cmdCtx, bin, chromeCDPArgs(prof)...)
	stderr := &cappedBuffer{max: maxCDPStderrBytes}
	cmd.Stderr = stderr
	ownGroup(cmd)
	cmd.WaitDelay = killGrace

	writePipe, readPipe, closeChildEnds, err := attachCDPPipes(cmd)
	if err != nil {
		cancelCmd()
		cleanupProf()
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		closeChildEnds()
		_ = writePipe.Close()
		_ = readPipe.Close()
		cancelCmd()
		cleanupProf()
		return nil, fmt.Errorf("start chrome cdp: %w", err)
	}
	closeChildEnds()
	trackGroup(cmd)

	s := &cdpSession{
		cmd:           cmd,
		cancelCmd:     cancelCmd,
		cleanupProf:   cleanupProf,
		writePipe:     writePipe,
		readPipe:      readPipe,
		stderr:        stderr,
		pending:       make(map[int64]chan cdpResponse),
		loadEvents:    make(chan struct{}, 1),
		loadedLoaders: make(map[string]struct{}),
		loadSignal:    make(chan struct{}, 1),
		readDone:      make(chan struct{}),
	}
	// Register Close with exitNow so die() or signals terminate Chrome before
	// scratchDir removes the temporary profile directory (exitCleanups runs LIFO).
	s.removeExit = addExitCleanup(func() { _ = s.Close() })
	go s.readLoop()

	ctx, cancel := context.WithTimeout(rootContext(), timeoutChrome)
	defer cancel()

	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := s.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
		_ = s.Close()
		return nil, s.wrapErr("chrome cdp Target.createTarget failed", err)
	}
	if created.TargetID == "" {
		_ = s.Close()
		return nil, s.wrapErr("chrome cdp returned empty targetId", errors.New("empty targetId"))
	}

	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := s.call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": created.TargetID,
		"flatten":  true,
	}, &attached); err != nil {
		_ = s.Close()
		return nil, s.wrapErr("chrome cdp Target.attachToTarget failed", err)
	}
	if attached.SessionID == "" {
		_ = s.Close()
		return nil, s.wrapErr("chrome cdp returned empty sessionId", errors.New("empty sessionId"))
	}
	s.sessionID = attached.SessionID

	if err := s.call(ctx, s.sessionID, "Page.enable", nil, nil); err != nil {
		_ = s.Close()
		return nil, s.wrapErr("chrome cdp Page.enable failed", err)
	}
	if err := s.call(ctx, s.sessionID, "Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}, nil); err != nil {
		_ = s.Close()
		return nil, s.wrapErr("chrome cdp Page.setLifecycleEventsEnabled failed", err)
	}
	return s, nil
}

func (s *cdpSession) wrapErr(prefix string, err error) error {
	if msg := s.stderr.String(); msg != "" {
		return fmt.Errorf("%s: %w (chrome stderr: %s)", prefix, err, squash(truncate(msg, 300)))
	}
	return fmt.Errorf("%s: %w", prefix, err)
}

func (s *cdpSession) readLoop() {
	defer close(s.readDone)
	r := bufio.NewReaderSize(s.readPipe, 64<<10)
	for {
		frame, err := readNullFrame(r, maxCDPFrameBytes)
		if err != nil {
			s.failPending(err)
			return
		}
		if len(frame) == 0 {
			continue
		}
		var msg cdpMessage
		if err := json.Unmarshal(frame, &msg, jsontext.AllowInvalidUTF8(true)); err != nil {
			continue
		}
		if msg.ID != 0 {
			s.mu.Lock()
			ch, ok := s.pending[msg.ID]
			if ok {
				delete(s.pending, msg.ID)
			}
			s.mu.Unlock()
			if ok {
				var respErr error
				if msg.Error != nil {
					respErr = msg.Error
				}
				ch <- cdpResponse{result: msg.Result, err: respErr}
			}
			continue
		}
		switch msg.Method {
		case "Page.lifecycleEvent":
			var ev struct {
				LoaderID string `json:"loaderId"`
				Name     string `json:"name"`
			}
			if len(msg.Params) == 0 || json.Unmarshal(msg.Params, &ev, jsontext.AllowInvalidUTF8(true)) != nil {
				continue
			}
			if ev.Name != "load" || ev.LoaderID == "" {
				continue
			}
			s.mu.Lock()
			match := s.sessionID == "" || msg.SessionID == "" || msg.SessionID == s.sessionID
			if match {
				if s.loadedLoaders == nil {
					s.loadedLoaders = make(map[string]struct{})
				}
				s.loadedLoaders[ev.LoaderID] = struct{}{}
			}
			sig := s.loadSignal
			s.mu.Unlock()
			if match && sig != nil {
				select {
				case sig <- struct{}{}:
				default:
				}
			}
		case "Page.loadEventFired":
			s.mu.Lock()
			match := s.sessionID == "" || msg.SessionID == "" || msg.SessionID == s.sessionID
			ch := s.loadEvents
			s.mu.Unlock()
			if match && ch != nil {
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}
	}
}

func readNullFrame(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice(0)
		if len(chunk) > 0 {
			if len(buf)+len(chunk) > limit {
				return nil, fmt.Errorf("cdp frame exceeded %d bytes", limit)
			}
			buf = append(buf, chunk...)
		}
		if err == nil {
			// Strip trailing NUL delimiter.
			if len(buf) > 0 && buf[len(buf)-1] == 0 {
				buf = buf[:len(buf)-1]
			}
			return buf, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return nil, err
	}
}

func (s *cdpSession) failPending(err error) {
	if err == nil {
		err = io.EOF
	}
	s.mu.Lock()
	s.closed = true
	if s.readErr == nil {
		s.readErr = err
	}
	pending := s.pending
	s.pending = make(map[int64]chan cdpResponse)
	s.mu.Unlock()
	for _, ch := range pending {
		ch <- cdpResponse{err: fmt.Errorf("chrome cdp pipe closed: %w", err)}
	}
}

func (s *cdpSession) call(ctx context.Context, sessionID, method string, params any, out any) error {
	id := s.nextID.Add(1)
	ch := make(chan cdpResponse, 1)

	s.mu.Lock()
	if s.closed {
		rerr := s.readErr
		s.mu.Unlock()
		return fmt.Errorf("chrome cdp session closed: %w", rerr)
	}
	s.pending[id] = ch
	s.mu.Unlock()

	payload, err := marshalNoEscape(cdpRequest{
		ID:        id,
		Method:    method,
		Params:    params,
		SessionID: sessionID,
	})
	if err != nil {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
		return err
	}
	payload = append(payload, 0)

	s.writeMu.Lock()
	_, werr := s.writePipe.Write(payload)
	s.writeMu.Unlock()
	if werr != nil {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
		return fmt.Errorf("write cdp %s: %w", method, werr)
	}

	select {
	case resp := <-ch:
		if resp.err != nil {
			return resp.err
		}
		if out != nil && len(resp.result) > 0 {
			if err := json.Unmarshal(resp.result, out, jsontext.AllowInvalidUTF8(true)); err != nil {
				return fmt.Errorf("decode cdp %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("chrome cdp %s did not finish within %s", method, timeoutChrome)
		}
		return ctx.Err()
	}
}

// Navigate loads htmlPath once and waits for both Page.loadEventFired and document.fonts.ready.
func (s *cdpSession) Navigate(htmlPath string) error {
	ctx, cancel := context.WithTimeout(rootContext(), timeoutChrome)
	defer cancel()

	abs, err := filepath.Abs(htmlPath)
	if err != nil {
		return err
	}
	fileURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}).String()

	// Drain any stale load event before navigating so we match this navigation.
	s.mu.Lock()
	loadCh := make(chan struct{}, 1)
	s.loadEvents = loadCh
	s.mu.Unlock()

	var nav struct {
		LoaderID  string `json:"loaderId"`
		ErrorText string `json:"errorText"`
	}
	if err := s.call(ctx, s.sessionID, "Page.navigate", map[string]any{"url": fileURL}, &nav); err != nil {
		return s.wrapErr("chrome navigate failed", err)
	}
	if nav.ErrorText != "" {
		return fmt.Errorf("chrome navigate failed: %s", nav.ErrorText)
	}

	if nav.LoaderID != "" {
		for {
			s.mu.Lock()
			_, loaded := s.loadedLoaders[nav.LoaderID]
			s.mu.Unlock()
			if loaded {
				break
			}
			select {
			case <-s.loadSignal:
			case <-s.readDone:
				s.mu.Lock()
				rerr := s.readErr
				s.mu.Unlock()
				return s.wrapErr("chrome exited before page load", rerr)
			case <-ctx.Done():
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return fmt.Errorf("chrome page load did not finish within %s", timeoutChrome)
				}
				return ctx.Err()
			}
		}
	} else {
		select {
		case <-loadCh:
		case <-s.readDone:
			s.mu.Lock()
			rerr := s.readErr
			s.mu.Unlock()
			return s.wrapErr("chrome exited before page load", rerr)
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("chrome page load did not finish within %s", timeoutChrome)
			}
			return ctx.Err()
		}
	}

	// Wait for web/system fonts to finish loading instead of --virtual-time-budget.
	var evalRes struct {
		ExceptionDetails jsontext.Value `json:"exceptionDetails"`
	}
	if err := s.call(ctx, s.sessionID, "Runtime.evaluate", map[string]any{
		"expression":    `document.fonts ? document.fonts.ready.then(() => true) : Promise.resolve(true)`,
		"awaitPromise":  true,
		"returnByValue": true,
	}, &evalRes); err != nil {
		return s.wrapErr("chrome wait for document.fonts.ready failed", err)
	}
	if len(evalRes.ExceptionDetails) > 0 {
		return fmt.Errorf("chrome document.fonts.ready threw an exception")
	}
	return nil
}

// SetDensityVars updates :root CSS custom properties in-place without reloading the page.
func (s *cdpSession) SetDensityVars(vars map[string]string) error {
	ctx, cancel := context.WithTimeout(rootContext(), timeoutChrome)
	defer cancel()

	varsJSON, err := marshalNoEscape(vars)
	if err != nil {
		return err
	}
	expr := fmt.Sprintf(`(() => {
  const fitStyle = document.getElementById('fit');
  if (fitStyle) fitStyle.remove();
  const vars = %s;
  const root = document.documentElement;
  for (const [k, v] of Object.entries(vars)) {
    root.style.setProperty(k, v);
  }
  return true;
})()`, string(varsJSON))

	var evalRes struct {
		ExceptionDetails jsontext.Value `json:"exceptionDetails"`
	}
	if err := s.call(ctx, s.sessionID, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
	}, &evalRes); err != nil {
		return s.wrapErr("chrome set density vars failed", err)
	}
	if len(evalRes.ExceptionDetails) > 0 {
		return fmt.Errorf("chrome set density vars threw an exception")
	}
	return nil
}

// PrintToPDF renders the current page state to pdfPath using CSS @page sizing.
func (s *cdpSession) PrintToPDF(pdfPath string) error {
	ctx, cancel := context.WithTimeout(rootContext(), timeoutChrome)
	defer cancel()

	_ = os.Remove(pdfPath)
	var res struct {
		Data string `json:"data"`
	}
	if err := s.call(ctx, s.sessionID, "Page.printToPDF", map[string]any{
		"preferCSSPageSize":   true,
		"printBackground":     true,
		"displayHeaderFooter": false,
	}, &res); err != nil {
		return s.wrapErr("chrome printToPDF failed", err)
	}
	if res.Data == "" {
		return errors.New("chrome printToPDF returned empty PDF data")
	}
	pdfBytes, err := base64.StdEncoding.DecodeString(res.Data)
	if err != nil {
		return fmt.Errorf("decode chrome printToPDF base64: %w", err)
	}
	if len(pdfBytes) == 0 {
		return errors.New("chrome printToPDF produced empty PDF")
	}
	return os.WriteFile(pdfPath, pdfBytes, 0o644)
}

// bulletMeasureJS mirrors the measurement script in rkb/assets/resume_template.html:L112-L127.
const bulletMeasureJS = `(() => {
  const out = [];
  for (const li of document.querySelectorAll('li')) {
    const r = document.createRange(); r.selectNodeContents(li);
    const rects = Array.from(r.getClientRects()).filter(x => x.width > 0.5).sort((a, b) => a.top - b.top);
    const lines = [];
    for (const x of rects) {
      const l = lines[lines.length - 1];
      if (l && Math.abs(l.top - x.top) < 3) { l.left = Math.min(l.left, x.left); l.right = Math.max(l.right, x.right); }
      else lines.push({top: x.top, left: x.left, right: x.right});
    }
    const box = li.getBoundingClientRect(), last = lines[lines.length - 1];
    out.push({id: li.dataset.id || '', text: li.innerText.slice(0, 70), lines: lines.length,
              last_line_fill: last ? +((last.right - box.left) / (box.right - box.left)).toFixed(3) : 0});
  }
  return JSON.stringify(out);
})()`

// MeasureBullets evaluates the bullet line-count and last-line-fill metrics in the active tab.
func (s *cdpSession) MeasureBullets() ([]bulletMetric, error) {
	ctx, cancel := context.WithTimeout(rootContext(), timeoutChrome)
	defer cancel()

	var evalRes struct {
		Result struct {
			Type  string         `json:"type"`
			Value jsontext.Value `json:"value"`
		} `json:"result"`
		ExceptionDetails jsontext.Value `json:"exceptionDetails"`
	}
	if err := s.call(ctx, s.sessionID, "Runtime.evaluate", map[string]any{
		"expression":    bulletMeasureJS,
		"returnByValue": true,
	}, &evalRes); err != nil {
		return nil, fmt.Errorf("chrome bullet measurement failed: %w", err)
	}
	if len(evalRes.ExceptionDetails) > 0 {
		return nil, errors.New("chrome bullet measurement threw a JavaScript exception")
	}
	if evalRes.Result.Type != "string" || len(evalRes.Result.Value) == 0 {
		return nil, errors.New("no measurement returned by Chrome Runtime.evaluate")
	}
	var raw string
	if err := json.Unmarshal(evalRes.Result.Value, &raw, jsontext.AllowInvalidUTF8(true)); err != nil {
		return nil, fmt.Errorf("the measurement string did not decode: %w", err)
	}
	var bm []bulletMetric
	if err := json.Unmarshal([]byte(raw), &bm, jsontext.AllowInvalidUTF8(true)); err != nil {
		return nil, fmt.Errorf("the measurement did not parse: %w", err)
	}
	return bm, nil
}

// Close shuts down the Chrome process group and removes its temporary profile directory.
func (s *cdpSession) Close() error {
	s.closeOnce.Do(func() {
		// Best-effort graceful Browser.close before tearing down pipes and process group.
		closeCtx, cancel := context.WithTimeout(context.Background(), cdpCloseGrace)
		_ = s.call(closeCtx, "", "Browser.close", nil, nil)
		cancel()

		_ = s.writePipe.Close()
		_ = s.readPipe.Close()
		s.cancelCmd()

		// Wait briefly for the leader to exit cleanly, then kill the whole group so
		// no renderer helpers survive.
		done := make(chan struct{})
		go func() {
			_ = s.cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(cdpCloseGrace):
			killGroup(s.cmd)
			<-done
		}
		killGroup(s.cmd)
		untrackGroup(s.cmd)
		<-s.readDone
		s.cleanupProf()
		if s.removeExit != nil {
			s.removeExit()
		}
	})
	return nil
}
