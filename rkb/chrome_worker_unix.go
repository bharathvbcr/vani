//go:build darwin || linux || freebsd || netbsd || openbsd

package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const (
	workerSubdirName = "rkb-cw"
	workerSocketName = "w.sock"
	workerLockName   = "w.lock"
	maxUnixSockLen   = 95 // stay safely under macOS 104-byte sun_path limit
)

// workerExecutable returns the path to the rkb binary to spawn as a detached
// chrome-worker. Tests may override it.
var workerExecutable = os.Executable

// resolveWorkerPaths ensures a private 0700 directory for the worker socket and
// startup lock, falling back to a short hashed directory under os.TempDir() if
// baseDir would exceed the Unix sun_path length limit.
func resolveWorkerPaths(baseDir string) (dir, sockPath, lockPath string, err error) {
	if baseDir == "" {
		baseDir = defaultWorkerDir()
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", "", "", fmt.Errorf("worker dir: %v", err)
	}
	dir = filepath.Join(absBase, workerSubdirName)
	sockPath = filepath.Join(dir, workerSocketName)
	if len(sockPath) > maxUnixSockLen {
		sum := sha256.Sum256([]byte(absBase))
		short := hex.EncodeToString(sum[:6])
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("rkb-cw-%d-%s", os.Getuid(), short))
		sockPath = filepath.Join(dir, workerSocketName)
	}
	lockPath = filepath.Join(dir, workerLockName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", "", fmt.Errorf("mkdir worker dir: %v", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", "", "", fmt.Errorf("chmod worker dir: %v", err)
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return "", "", "", fmt.Errorf("stat worker dir: %v", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return "", "", "", fmt.Errorf("worker dir %s is not a real directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return "", "", "", fmt.Errorf("worker dir %s is not owned by current user", dir)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", "", "", fmt.Errorf("worker dir %s permissions %o are too permissive", dir, fi.Mode().Perm())
	}
	return dir, sockPath, lockPath, nil
}

type chromeWorkerServer struct {
	sockPath    string
	ln          net.Listener
	idleTimeout time.Duration
	sem         chan struct{}

	browserMu sync.Mutex
	browser   *cdpBrowser

	stateMu    sync.Mutex
	active     int
	lastActive time.Time

	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}
	wg       sync.WaitGroup
}

func startChromeWorkerServer(baseDir string, idleTimeout time.Duration, maxTabs int) (*chromeWorkerServer, error) {
	if idleTimeout <= 0 {
		idleTimeout = defaultIdleTimeout()
	}
	if maxTabs < 1 {
		maxTabs = defaultMaxTabs()
	}
	_, sockPath, _, err := resolveWorkerPaths(baseDir)
	if err != nil {
		return nil, err
	}
	// Remove any stale socket file before binding.
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %v", sockPath, err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return nil, fmt.Errorf("chmod socket: %v", err)
	}

	w := &chromeWorkerServer{
		sockPath:    sockPath,
		ln:          ln,
		idleTimeout: idleTimeout,
		sem:         make(chan struct{}, maxTabs),
		lastActive:  time.Now(),
		stopCh:      make(chan struct{}),
		doneCh:      make(chan struct{}),
	}

	go w.acceptLoop()
	go w.idleLoop()
	return w, nil
}

func (w *chromeWorkerServer) acceptLoop() {
	defer close(w.doneCh)
	for {
		conn, err := w.ln.Accept()
		if err != nil {
			select {
			case <-w.stopCh:
				return
			default:
				if errors.Is(err, net.ErrClosed) {
					return
				}
				time.Sleep(10 * time.Millisecond)
				continue
			}
		}
		w.wg.Add(1)
		go func(c net.Conn) {
			defer w.wg.Done()
			w.handleConn(c)
		}(conn)
	}
}

func (w *chromeWorkerServer) idleLoop() {
	interval := w.idleTimeout / 4
	if interval > 500*time.Millisecond {
		interval = 500 * time.Millisecond
	}
	if interval < 25*time.Millisecond {
		interval = 25 * time.Millisecond
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-w.stopCh:
			return
		case <-t.C:
			w.stateMu.Lock()
			idle := w.active == 0 && time.Since(w.lastActive) >= w.idleTimeout
			w.stateMu.Unlock()
			if idle {
				w.shutdown()
				return
			}
		}
	}
}

func (w *chromeWorkerServer) beginReq() {
	w.stateMu.Lock()
	w.active++
	w.lastActive = time.Now()
	w.stateMu.Unlock()
}

func (w *chromeWorkerServer) endReq() {
	w.stateMu.Lock()
	w.active--
	w.lastActive = time.Now()
	w.stateMu.Unlock()
}

func (w *chromeWorkerServer) getBrowser(ctx context.Context) (*cdpBrowser, error) {
	w.browserMu.Lock()
	defer w.browserMu.Unlock()
	select {
	case <-w.stopCh:
		return nil, errors.New("worker shutting down")
	default:
	}
	if w.browser != nil && w.browser.alive() {
		return w.browser, nil
	}
	if w.browser != nil {
		w.browser.close()
		w.browser = nil
	}
	b, err := startCDPBrowser(ctx)
	if err != nil {
		return nil, err
	}
	w.browser = b
	return b, nil
}

func (w *chromeWorkerServer) evictBrowser(dead *cdpBrowser) {
	w.browserMu.Lock()
	defer w.browserMu.Unlock()
	if w.browser == dead && w.browser != nil {
		w.browser.close()
		w.browser = nil
	}
}

func (w *chromeWorkerServer) currentBrowserInfo() (pid int, prof string) {
	w.browserMu.Lock()
	defer w.browserMu.Unlock()
	if w.browser != nil && w.browser.alive() {
		return w.browser.pid(), w.browser.profileDir
	}
	return 0, ""
}

func (w *chromeWorkerServer) handleConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	w.beginReq()
	defer w.endReq()

	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	br := bufio.NewReaderSize(conn, 64<<10)
	line, err := br.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return
	}
	var req workerRequest
	if err := json.Unmarshal(line, &req); err != nil {
		w.writeResp(conn, workerResponse{OK: false, Error: fmt.Sprintf("bad request: %v", err)})
		return
	}

	switch req.Op {
	case "ping":
		pid, prof := w.currentBrowserInfo()
		w.writeResp(conn, workerResponse{
			OK:         true,
			WorkerPID:  os.Getpid(),
			ChromePID:  pid,
			ProfileDir: prof,
		})
	case "shutdown":
		w.writeResp(conn, workerResponse{OK: true, WorkerPID: os.Getpid()})
		go w.shutdown()
	case "fit":
		if req.Spec == nil {
			w.writeResp(conn, workerResponse{OK: false, Error: "missing fit spec"})
			return
		}
		timeout := timeoutChrome
		if req.TimeoutMS > 0 {
			timeout = time.Duration(req.TimeoutMS) * time.Millisecond
		}
		_ = conn.SetDeadline(time.Now().Add(timeout + 5*time.Second))
		resp := w.handleFit(timeout, *req.Spec)
		w.writeResp(conn, resp)
	default:
		w.writeResp(conn, workerResponse{OK: false, Error: fmt.Sprintf("unknown op %q", req.Op)})
	}
}

func (w *chromeWorkerServer) handleFit(timeout time.Duration, spec fitSpec) workerResponse {
	ctx, cancel := context.WithTimeout(rootContext(), timeout)
	defer cancel()

	// Enforce bounded tab concurrency.
	select {
	case w.sem <- struct{}{}:
		defer func() { <-w.sem }()
	case <-ctx.Done():
		return workerResponse{OK: false, Error: "timed out waiting for Chrome tab slot"}
	case <-w.stopCh:
		return workerResponse{OK: false, Error: "worker shutting down"}
	}

	// Attempt fit; if Chrome crashed mid-request, restart Chrome once and retry.
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return workerResponse{OK: false, Error: ctx.Err().Error()}
		}
		b, err := w.getBrowser(ctx)
		if err != nil {
			return workerResponse{OK: false, Error: err.Error()}
		}
		res, err := fitWithCDP(ctx, b, spec)
		if err == nil {
			rep := res.Report
			return workerResponse{
				OK:               true,
				WorkerPID:        os.Getpid(),
				ChromePID:        res.ChromePID,
				ProfileDir:       b.profileDir,
				BrowserContextID: res.BrowserContextID,
				Report:           &rep,
				PDFBase64:        base64.StdEncoding.EncodeToString(res.PDF),
				FinalHTML:        res.FinalHTML,
			}
		}
		lastErr = err
		if errors.Is(err, errChromeDead) && ctx.Err() == nil {
			w.evictBrowser(b)
			continue
		}
		break
	}
	return workerResponse{OK: false, Error: lastErr.Error()}
}

func (w *chromeWorkerServer) writeResp(conn net.Conn, resp workerResponse) {
	b, err := json.Marshal(resp, writeOpts)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = conn.Write(b)
}

func (w *chromeWorkerServer) shutdown() {
	w.stopOnce.Do(func() {
		close(w.stopCh)
		_ = w.ln.Close()
		_ = os.Remove(w.sockPath)
		w.browserMu.Lock()
		b := w.browser
		w.browser = nil
		w.browserMu.Unlock()
		if b != nil {
			b.close()
		}
	})
}

func (w *chromeWorkerServer) wait() {
	<-w.doneCh
	w.wg.Wait()
	w.shutdown()
}

// cmdChromeWorker runs the persistent headless Chrome daemon listening on a
// private Unix domain socket until idle timeout or SIGINT/SIGTERM.
func cmdChromeWorker(a *args) {
	workerDir := a.get("worker-dir", defaultWorkerDir())
	idle := defaultIdleTimeout()
	if s := a.get("idle-timeout", ""); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			die("--idle-timeout %q: expected a positive duration (e.g. 5m, 30s)", s)
		}
		idle = d
	}
	maxTabs := a.intFlag("max-tabs", defaultMaxTabs(), 1, 16)

	srv, err := startChromeWorkerServer(workerDir, idle, maxTabs)
	if err != nil {
		die("chrome-worker: %v", err)
	}
	removeCleanup := addExitCleanup(func() {
		srv.shutdown()
	})
	defer removeCleanup()
	srv.wait()
}

// ---------------------------------------------------------------- client

func callWorker(ctx context.Context, sockPath string, req workerRequest) (workerResponse, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return workerResponse{}, err
	}
	defer func() { _ = conn.Close() }()

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	b, err := json.Marshal(req, writeOpts)
	if err != nil {
		return workerResponse{}, err
	}
	b = append(b, '\n')
	if _, err := conn.Write(b); err != nil {
		return workerResponse{}, err
	}
	br := bufio.NewReaderSize(conn, 64<<10)
	line, err := br.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return workerResponse{}, err
	}
	var resp workerResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return workerResponse{}, fmt.Errorf("worker response decode: %v", err)
	}
	return resp, nil
}

func pingWorker(sockPath string) (workerResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return callWorker(ctx, sockPath, workerRequest{Op: "ping"})
}

func ensureWorkerRunning(ctx context.Context, baseDir string) (string, error) {
	_, sockPath, lockPath, err := resolveWorkerPaths(baseDir)
	if err != nil {
		return "", err
	}
	// Fast path: worker already listening.
	if resp, err := pingWorker(sockPath); err == nil && resp.OK {
		return sockPath, nil
	}

	release, err := lockFile(lockPath, 15*time.Second)
	if err != nil {
		return "", err
	}
	defer release()

	// Re-check after acquiring startup lock: another caller may have spawned it.
	if resp, err := pingWorker(sockPath); err == nil && resp.OK {
		return sockPath, nil
	}

	exe, err := workerExecutable()
	if err != nil {
		return "", fmt.Errorf("rkb executable: %v", err)
	}

	_ = os.Remove(sockPath)
	cmd := exec.Command(exe, "chrome-worker", "--worker-dir", baseDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Detach stdio so parent runners capturing stdout/stderr never block on the daemon.
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("spawn chrome-worker: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	deadline := time.Now().Add(10 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	for time.Now().Before(deadline) {
		if resp, err := pingWorker(sockPath); err == nil && resp.OK {
			return sockPath, nil
		}
		select {
		case werr := <-exited:
			return "", fmt.Errorf("chrome-worker exited during startup: %v", werr)
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("chrome-worker did not become ready at %s", sockPath)
}

func fitViaWorker(ctx context.Context, baseDir string, spec fitSpec) (cdpFitResult, error) {
	sockPath, err := ensureWorkerRunning(ctx, baseDir)
	if err != nil {
		return cdpFitResult{}, err
	}
	timeoutMS := timeoutChrome.Milliseconds()
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl).Milliseconds(); rem > 0 && rem < timeoutMS {
			timeoutMS = rem
		}
	}
	resp, err := callWorker(ctx, sockPath, workerRequest{
		Op:        "fit",
		Spec:      &spec,
		TimeoutMS: timeoutMS,
	})
	if err != nil {
		return cdpFitResult{}, err
	}
	if !resp.OK || resp.Report == nil {
		return cdpFitResult{}, fmt.Errorf("chrome-worker fit failed: %s", resp.Error)
	}
	pdfBytes, err := base64.StdEncoding.DecodeString(resp.PDFBase64)
	if err != nil || len(pdfBytes) == 0 {
		return cdpFitResult{}, fmt.Errorf("chrome-worker returned invalid PDF: %v", err)
	}
	return cdpFitResult{
		Report:           *resp.Report,
		PDF:              pdfBytes,
		FinalHTML:        resp.FinalHTML,
		ChromePID:        resp.ChromePID,
		BrowserContextID: resp.BrowserContextID,
	}, nil
}
