package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain lets the test binary stand in for the shim: setup copies the running
// program to bin/vani, and started under that name it is the shim.
func TestMain(m *testing.M) {
	if isShimName(os.Args[0]) {
		os.Exit(shimMain(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// shortDir is a directory whose socket path fits: t.TempDir is too long on a Mac.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "vd")
	if err != nil {
		t.Skipf("no short temp directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newRoot(t *testing.T) layout {
	t.Helper()
	l, err := createRoot(filepath.Join(shortDir(t), "r"))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

var vaniOnce = sync.OnceValues(func() (string, error) {
	if p := os.Getenv("VANI_DEMO_TEST_VANI"); p != "" {
		return p, nil
	}
	dir, err := os.MkdirTemp("", "vani-demo-test")
	if err != nil {
		return "", err
	}
	out := filepath.Join(dir, "vani"+exeSuffix())
	if msg, err := exec.Command("go", "build", "-o", out, "../vani").CombinedOutput(); err != nil {
		return "", fmt.Errorf("build vani: %w: %s", err, msg)
	}
	return out, nil
})

// realVani is the vani of this checkout. The tests that need it are the ones that
// show the seeded files and scripted replies fit it.
func realVani(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds vani; not in -short")
	}
	p, err := vaniOnce()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// tool runs a command line and returns its exit code and JSON envelope.
func runTool(t *testing.T, ctx context.Context, args ...string) (int, envelope, string) {
	t.Helper()
	var out, errw bytes.Buffer
	code := run(ctx, args, &out, &errw)
	var e envelope
	if bytes.HasPrefix(bytes.TrimSpace(out.Bytes()), []byte("{")) {
		if err := json.Unmarshal(out.Bytes(), &e); err != nil {
			t.Fatalf("%v: %v in %s", args, err, out.Bytes())
		}
	}
	return code, e, out.String() + errw.String()
}

type fakeRequest struct {
	ID   int64  `json:"id"`
	Op   string `json:"op"`
	Args args   `json:"args"`
}

// fakeApp answers the control protocol in this process. reply may return a raw
// line to break the protocol with; "" closes the connection.
type fakeApp struct {
	l     layout
	ln    net.Listener
	reply func(fakeRequest) (line string, handled bool)

	mu        sync.Mutex
	ops       []string
	recording string
	stopped   int
}

func startFake(t *testing.T, l layout, reply func(fakeRequest) (string, bool)) *fakeApp {
	t.Helper()
	ln, err := net.Listen("unix", l.socket())
	if err != nil {
		t.Skipf("no unix sockets here: %v", err)
	}
	f := &fakeApp{l: l, ln: ln, reply: reply}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeApp) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	in := bufio.NewScanner(c)
	in.Buffer(nil, maxRequestLine)
	for in.Scan() {
		var r fakeRequest
		if json.Unmarshal(in.Bytes(), &r) != nil {
			return
		}
		f.mu.Lock()
		f.ops = append(f.ops, r.Op)
		f.mu.Unlock()
		line, handled := "", false
		if f.reply != nil {
			line, handled = f.reply(r)
		}
		if !handled {
			line = f.answer(r)
		}
		if line == "" {
			return
		}
		if _, err := c.Write([]byte(line + "\n")); err != nil {
			return
		}
	}
	// The client never sends a line over the limit, so one here is its fault.
	if err := in.Err(); errors.Is(err, bufio.ErrTooLong) {
		panic(err)
	}
}

func okLine(id int64, result any) string {
	raw, err := json.Marshal(map[string]any{"id": id, "ok": true, "result": result})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func errLine(id int64, code, msg string) string {
	return fmt.Sprintf(`{"id":%d,"ok":false,"code":%q,"error":%q}`, id, code, msg)
}

func (f *fakeApp) answer(r fakeRequest) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Op {
	case "hello":
		return okLine(r.ID, map[string]any{"protocol": 1, "app_version": "test", "pid": os.Getpid(), "root": f.l.root, "recorder": map[string]any{"backend": "none"}})
	case "catalog":
		raw, err := os.ReadFile("catalog.json")
		if err != nil {
			panic(err)
		}
		return okLine(r.ID, jsontext.Value(raw))
	case "record.start":
		f.recording = r.Args.str("name")
		return okLine(r.ID, map[string]any{})
	case "record.stop":
		if f.recording == "" {
			return errLine(r.ID, "not_available", "nothing is recording")
		}
		// As the app does: what broke off, or is too short, never gets the good name.
		name := f.recording + ".mp4"
		least, _ := r.Args.num("at_least_s")
		short := least > 60
		if r.Args["partial"] == true || short {
			name = "incomplete-" + name
		}
		p := filepath.Join(f.l.out(), name)
		f.recording = ""
		f.stopped++
		if err := os.WriteFile(p, []byte("film"), 0o600); err != nil {
			panic(err)
		}
		if short {
			return errLine(r.ID, "recorder", "the take is 60 s and the play was longer")
		}
		return okLine(r.ID, map[string]any{"path": p, "duration_s": 60, "frames": 1800, "width": 1280, "height": 800, "backend": "test"})
	case "snapshot":
		p := filepath.Join(f.l.out(), r.Args.str("name")+".png")
		if err := os.WriteFile(p, []byte("png"), 0o600); err != nil {
			panic(err)
		}
		return okLine(r.ID, map[string]any{"path": p, "width": 1280, "height": 800})
	}
	return okLine(r.ID, map[string]any{})
}

func (f *fakeApp) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ops...)
}

func (f *fakeApp) stops() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopped
}

func mustConnect(t *testing.T, l layout) *client {
	t.Helper()
	c, _, err := connect(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestClientFaults(t *testing.T) {
	cases := map[string]struct {
		reply string // "" closes the connection
		want  string
	}{
		"dies":        {"", "closed the connection"},
		"not json":    {"hello there", "not a control reply"},
		"wrong id":    {`{"id":99,"ok":true}`, "does not answer request"},
		"no id":       {`{"ok":true}`, "does not answer request"},
		"no ok":       {`{"id":2}`, "does not answer request"},
		"dup members": {`{"id":2,"ok":true,"ok":false}`, "not a control reply"},
		"oversized":   {`{"id":2,"ok":true,"result":"` + strings.Repeat("x", maxReplyLine) + `"}`, "longer than"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			l := newRoot(t)
			startFake(t, l, func(r fakeRequest) (string, bool) { return tc.reply, r.Op == "state" })
			c := mustConnect(t, l)
			_, err := c.call(t.Context(), "state", nil, 5*time.Second)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			// The connection is spent: a later reply could be the earlier one's.
			if _, err := c.call(t.Context(), "clear", nil, time.Second); err == nil || !strings.Contains(err.Error(), "already failed") {
				t.Fatalf("the broken connection was used again: %v", err)
			}
		})
	}
}

func TestClientTimeoutAndRefusal(t *testing.T) {
	l := newRoot(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	startFake(t, l, func(r fakeRequest) (string, bool) {
		switch r.Op {
		case "state":
			<-release
			return "", true
		case "show":
			return errLine(r.ID, "unknown_surface", "no such surface"), true
		}
		return "", false
	})
	c := mustConnect(t, l)
	var ce *controlError
	if _, err := c.call(t.Context(), "show", args{"surface": "x"}, time.Second); !errors.As(err, &ce) || ce.Code != "unknown_surface" {
		t.Fatalf("err = %v", err)
	}
	// A refusal leaves the connection good.
	if _, err := c.call(t.Context(), "clear", nil, time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := c.call(t.Context(), "state", nil, 50*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	c2 := mustConnect(t, l)
	if _, err := c2.call(t.Context(), "caption", args{"text": strings.Repeat("x", maxRequestLine)}, time.Second); err == nil {
		t.Fatal("an oversized request was sent")
	}
}

func TestConnectRefusesAnotherRootOrProtocol(t *testing.T) {
	for name, h := range map[string]map[string]any{
		"root":     {"protocol": 1, "root": "/somewhere/else", "pid": 1},
		"protocol": {"protocol": 2, "root": "", "pid": 1},
	} {
		t.Run(name, func(t *testing.T) {
			l := newRoot(t)
			startFake(t, l, func(r fakeRequest) (string, bool) { return okLine(r.ID, h), true })
			if _, _, err := connect(t.Context(), l); err == nil {
				t.Fatal("connected")
			}
		})
	}
}

func TestExitCodes(t *testing.T) {
	l := newRoot(t)
	ctx := t.Context()
	if code, e, _ := runTool(t, ctx, "state-of-things"); code != exitUsage {
		t.Fatalf("unknown command: %d %+v", code, e)
	}
	if code, e, _ := runTool(t, ctx, "dismiss", "--root", l.root, "--json"); code != exitNotRunning || e.Code != "not_running" || e.OK {
		t.Fatalf("no app: %d %+v", code, e)
	}
	startFake(t, l, func(r fakeRequest) (string, bool) {
		return errLine(r.ID, "busy", "a sheet is closing"), r.Op == "dismiss"
	})
	if code, e, _ := runTool(t, ctx, "dismiss", "--root", l.root, "--json"); code != exitRefused || e.Code != "busy" {
		t.Fatalf("refused: %d %+v", code, e)
	}
	if code, _, out := runTool(t, ctx, "clear", "--root", l.root, "--json"); code != exitOK {
		t.Fatalf("clear: %d %s", code, out)
	}
	if code, e, _ := runTool(t, ctx, "show", "no.such.pane", "--root", l.root, "--json"); code == exitOK {
		t.Fatalf("an unknown surface was sent: %+v", e)
	}
	if code, e, _ := runTool(t, ctx, "reset", "--root", l.root, "--json"); code != exitFailed || !strings.Contains(e.Error, "running") {
		t.Fatalf("reset under a running app: %d %+v", code, e)
	}
	if _, err := os.Stat(l.marker()); err != nil {
		t.Fatal(err)
	}
}

func TestSnapAllReportsEachFailure(t *testing.T) {
	l := newRoot(t)
	startFake(t, l, func(r fakeRequest) (string, bool) {
		return errLine(r.ID, "not_available", "not now"), r.Op == "show" && r.Args.str("surface") == "home"
	})
	code, e, out := runTool(t, t.Context(), "snap", "--all", "--root", l.root, "--json")
	if code == exitOK || e.OK || !strings.Contains(out, "not now") {
		t.Fatalf("one surface failed and snap --all said %d: %.400s", code, out)
	}
	files, err := os.ReadDir(l.out())
	if err != nil || len(files) < 10 {
		t.Fatalf("the other surfaces were not taken: %d files, %v", len(files), err)
	}
}

// Some surfaces show something for one posting in one list only: every surface has
// a picture when that list is put up, and the list is as it was afterwards.
func TestSnapAllPutsTheListInPlace(t *testing.T) {
	l := newRoot(t)
	var mu sync.Mutex
	sort, job := "default", ""
	want := tourStages()[1]
	startFake(t, l, func(r fakeRequest) (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Op == "set" && r.Args.str("control") == "jobs.sort":
			sort = r.Args.str("value")
		case r.Op == "show" && r.Args.str("job") != "":
			job = r.Args.str("job")
		case r.Op == "show" && r.Args.str("surface") == "jobs.detail.postings" && (sort != want.sort || job != want.job):
			return errLine(r.ID, "not_available", "nothing to show"), true
		}
		return "", false
	})
	if code, _, out := runTool(t, t.Context(), "snap", "--all", "--root", l.root, "--json"); code != exitOK {
		t.Fatalf("exit %d: %.600s", code, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if sort != plainList.sort {
		t.Errorf("the list was left sorted by %q", sort)
	}
}

func TestOwnershipAndPlatform(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no owners on Windows")
	}
	st, err := os.Stat("/")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getuid() != 0 && checkOwner("/", st) == nil {
		t.Fatal("/ passed for this user's own")
	}
}
