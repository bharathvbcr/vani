package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
)

var (
	errChromeDead        = errors.New("chrome process exited")
	errCDPUnsupported    = errors.New("cdp pipe transport is not supported on this platform")
	cdpMaxMessageBytes   = 64 << 20 // 64 MiB ceiling for large base64 PDFs
)

// cdpChromeArgs returns flags for a persistent headless Chrome instance driven
// over --remote-debugging-pipe (without batch-mode --virtual-time-budget).
func cdpChromeArgs(profileDir string) []string {
	a := []string{
		"--headless=new",
		"--disable-gpu",
		"--hide-scrollbars",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-sync",
		"--disable-default-apps",
		"--no-pings",
		"--metrics-recording-only",
		"--disable-domain-reliability",
		"--remote-debugging-pipe",
		"--user-data-dir=" + profileDir,
	}
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		a = append(a, "--no-sandbox")
	}
	return a
}

type cdpRequest struct {
	ID        int64  `json:"id"`
	SessionID string `json:"sessionId,omitempty"`
	Method    string `json:"method"`
	Params    any    `json:"params,omitempty"`
}

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpError) Error() string {
	return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message)
}

type cdpIncoming struct {
	ID        int64          `json:"id"`
	SessionID string         `json:"sessionId"`
	Method    string         `json:"method"`
	Params    jsontext.Value `json:"params"`
	Result    jsontext.Value `json:"result"`
	Error     *cdpError      `json:"error"`
}

type cdpResp struct {
	result jsontext.Value
	err    error
}

type cdpEvent struct {
	method string
	params jsontext.Value
}

// cdpBrowser manages a single headless Chrome child process communicating over
// NUL-delimited JSON-RPC pipes (--remote-debugging-pipe).
type cdpBrowser struct {
	cmd        *exec.Cmd
	profileDir string
	w          io.WriteCloser
	r          io.ReadCloser

	writeMu sync.Mutex
	nextID  atomic.Int64

	pendingMu sync.Mutex
	pending   map[int64]chan cdpResp

	eventsMu sync.Mutex
	events   map[string]chan cdpEvent

	done      chan struct{}
	doneOnce  sync.Once
	exited    chan struct{}
	closeOnce sync.Once
	readErr   error
	errMu     sync.Mutex
}

func newCDPBrowser(cmd *exec.Cmd, profileDir string, w io.WriteCloser, r io.ReadCloser) *cdpBrowser {
	b := &cdpBrowser{
		cmd:        cmd,
		profileDir: profileDir,
		w:          w,
		r:          r,
		pending:    make(map[int64]chan cdpResp),
		events:     make(map[string]chan cdpEvent),
		done:       make(chan struct{}),
		exited:     make(chan struct{}),
	}
	go b.readLoop()
	go b.waitLoop()
	return b
}

func (b *cdpBrowser) pid() int {
	if b == nil || b.cmd == nil || b.cmd.Process == nil {
		return 0
	}
	return b.cmd.Process.Pid
}

func (b *cdpBrowser) alive() bool {
	if b == nil {
		return false
	}
	select {
	case <-b.done:
		return false
	default:
		return true
	}
}

func (b *cdpBrowser) markDead(err error) {
	b.doneOnce.Do(func() {
		if err != nil {
			b.errMu.Lock()
			b.readErr = err
			b.errMu.Unlock()
		}
		close(b.done)
		b.pendingMu.Lock()
		for id, ch := range b.pending {
			ch <- cdpResp{err: b.deadError()}
			delete(b.pending, id)
		}
		b.pendingMu.Unlock()
	})
}

func (b *cdpBrowser) deadError() error {
	b.errMu.Lock()
	err := b.readErr
	b.errMu.Unlock()
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: %v", errChromeDead, err)
	}
	return errChromeDead
}

func (b *cdpBrowser) readLoop() {
	br := bufio.NewReaderSize(b.r, 64<<10)
	var buf bytes.Buffer
	for {
		chunk, err := br.ReadSlice(0)
		if err == bufio.ErrBufferFull {
			if buf.Len()+len(chunk) > cdpMaxMessageBytes {
				b.markDead(fmt.Errorf("cdp message exceeded %d bytes", cdpMaxMessageBytes))
				return
			}
			buf.Write(chunk)
			continue
		}
		if len(chunk) > 0 {
			if chunk[len(chunk)-1] == 0 {
				chunk = chunk[:len(chunk)-1]
			}
			buf.Write(chunk)
		}
		if buf.Len() > 0 {
			var msg cdpIncoming
			if uerr := json.Unmarshal(buf.Bytes(), &msg); uerr == nil {
				b.dispatch(msg)
			}
			buf.Reset()
		}
		if err != nil {
			b.markDead(err)
			return
		}
	}
}

func (b *cdpBrowser) dispatch(msg cdpIncoming) {
	if msg.ID != 0 {
		b.pendingMu.Lock()
		ch, ok := b.pending[msg.ID]
		if ok {
			delete(b.pending, msg.ID)
		}
		b.pendingMu.Unlock()
		if ok {
			if msg.Error != nil {
				ch <- cdpResp{err: msg.Error}
			} else {
				ch <- cdpResp{result: msg.Result}
			}
		}
		return
	}
	if msg.Method != "" && msg.SessionID != "" {
		b.eventsMu.Lock()
		ch := b.events[msg.SessionID]
		b.eventsMu.Unlock()
		if ch != nil {
			select {
			case ch <- cdpEvent{method: msg.Method, params: msg.Params}:
			default:
			}
		}
	}
}

func (b *cdpBrowser) waitLoop() {
	defer close(b.exited)
	_ = b.cmd.Wait()
	// Reap any surviving Chrome helper processes in the group.
	killGroup(b.cmd)
	untrackGroup(b.cmd)
	b.markDead(errChromeDead)
}

func (b *cdpBrowser) subscribe(sessionID string) (<-chan cdpEvent, func()) {
	ch := make(chan cdpEvent, 64)
	b.eventsMu.Lock()
	b.events[sessionID] = ch
	b.eventsMu.Unlock()
	return ch, func() {
		b.eventsMu.Lock()
		if b.events[sessionID] == ch {
			delete(b.events, sessionID)
		}
		b.eventsMu.Unlock()
	}
}

func (b *cdpBrowser) call(ctx context.Context, sessionID, method string, params any, out any) error {
	if !b.alive() {
		return b.deadError()
	}
	id := b.nextID.Add(1)
	raw, err := json.Marshal(cdpRequest{
		ID:        id,
		SessionID: sessionID,
		Method:    method,
		Params:    params,
	}, writeOpts)
	if err != nil {
		return err
	}
	raw = append(raw, 0)

	ch := make(chan cdpResp, 1)
	b.pendingMu.Lock()
	if !b.alive() {
		b.pendingMu.Unlock()
		return b.deadError()
	}
	b.pending[id] = ch
	b.pendingMu.Unlock()

	b.writeMu.Lock()
	_, werr := b.w.Write(raw)
	b.writeMu.Unlock()
	if werr != nil {
		b.pendingMu.Lock()
		delete(b.pending, id)
		b.pendingMu.Unlock()
		b.markDead(werr)
		return b.deadError()
	}

	select {
	case resp := <-ch:
		if resp.err != nil {
			return resp.err
		}
		if out != nil && len(resp.result) > 0 {
			if err := json.Unmarshal(resp.result, out); err != nil {
				return fmt.Errorf("cdp %s decode: %v", method, err)
			}
		}
		return nil
	case <-b.done:
		return b.deadError()
	case <-ctx.Done():
		b.pendingMu.Lock()
		delete(b.pending, id)
		b.pendingMu.Unlock()
		return ctx.Err()
	}
}

// close terminates Chrome and its entire process group, waits for exit, and
// removes the temporary 0700 profile directory.
func (b *cdpBrowser) close() {
	if b == nil {
		return
	}
	b.closeOnce.Do(func() {
		_ = b.w.Close()
		_ = b.r.Close()
		killGroup(b.cmd)
		<-b.exited
		if b.profileDir != "" {
			_ = os.RemoveAll(b.profileDir)
		}
	})
}
