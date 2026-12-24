package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The shim is this binary installed as <root>/bin/vani, the only CLI the demo
// app starts. shimRoutes says what each command becomes. A command that is not
// in the table is refused.

// How a route is answered.
type routeKind int

const (
	routeLocal    routeKind = iota // the real vani answers, in the sandbox
	routeScripted                  // this binary answers with invented results
	routeRefused                   // named only to say why
)

// shimRoute is one command. needs lists flags of which one must be on, and
// never lists flags that must not be there: they are what tells the free form of
// a command from the paid one. A call that fits no route of its path is refused.
type shimRoute struct {
	path   string
	kind   routeKind
	needs  []string
	never  []string
	why    string // the reading of the code that puts it here
	script func(*shim) error
	// with is added to a local command. The last of a repeated flag counts.
	with []string
	// lines marks a resident whose replies come one to a line.
	lines bool
	// as rewrites a local command's reply.
	as func([]byte) []byte
}

func shimRoutes() []shimRoute {
	const local = routeLocal
	return []shimRoute{
		// Commands that read or write only the config and the state directory.
		{path: "version", kind: local, why: "prints the build"},
		{path: "status", kind: local, why: "reads config, state and run files"},
		{path: "runs list", kind: local, why: "reads runs/history"},
		{path: "runs show", kind: local, why: "reads runs/history"},
		{path: "runs failures", kind: local, why: "reads runs/last.json"},
		{path: "support bundle", kind: local, why: "redacts and zips local files"},
		{path: "config check", kind: local, as: asSetUp, why: "validates the config file"},
		{path: "config motivation", kind: local, why: "edits the config file"},
		{path: "config target-summary", kind: local, why: "edits the config file and the words file"},
		{path: "config exclude", kind: local, why: "edits the config file"},
		{path: "config models", kind: local, as: asSetUp, never: []string{"catalog"}, why: "edits the config file; only --catalog asks a provider"},
		{path: "labels", kind: local, why: "reads eval/labels"},
		{path: "watchlist list", kind: local, why: "reads the config"},
		{path: "watchlist add", kind: local, why: "edits the config; the board is first read by a run"},
		{path: "watchlist remove", kind: local, why: "edits the config"},
		{path: "watchlist domain", kind: local, why: "edits the config"},
		{path: "impressions log", kind: local, why: "appends to the feedback file"},
		// These two overlays need a teacher model's readings and an embedding model's
		// vectors, which a demo has no model to make. A draw that asks for them says at
		// length that it could not; one that does not ask is whole.
		{path: "audit", kind: local, with: []string{"--disagree=0", "--disagree-rejects=0", "--yes-neighbours=0"}, why: "draws from the ledger"},
		{path: "audit answer", kind: local, why: "writes eval/labels"},
		{path: "jobs list", kind: local, why: "reads the ledger"},
		{path: "jobs stats", kind: local, why: "reads the ledger"},
		{path: "jobs show", kind: local, why: "reads the ledger"},
		{path: "jobs gaps", kind: local, why: "reads the ledger"},
		{path: "jobs export", kind: local, why: "reads the ledger"},
		{path: "jobs find", kind: local, why: "reads the ledger"},
		{path: "jobs mark", kind: local, why: "writes state/marks"},
		{path: "jobs note", kind: local, why: "writes state/marks"},
		{path: "jobs serve", kind: local, lines: true, why: "answers the jobs reads and marks above from one process"},
		{path: "jobs retriage", kind: local, needs: []string{"dry-run", "clear"}, why: "prices from the config or deletes a stored reading"},
		{path: "jobs resume diff", kind: local, why: "compares two stored versions"},
		{path: "jobs resume current", kind: local, why: "moves a pointer in the resume store"},
		{path: "jobs resume show", kind: local, needs: []string{"no-check"}, why: "reads the resume store; without --no-check it runs rkb"},
		{path: "jobs cover use", kind: local, why: "moves a pointer in the letter store"},
		{path: "doctor", kind: local, needs: []string{"dry-run", "last"}, why: "plans from the ledger and logs, or reads the newest report"},
		{path: "data export", kind: local, never: []string{"include-secrets"}, why: "copies local files; only --include-secrets reads the Keychain"},
		{path: "data wipe", kind: local, needs: []string{"dry-run"}, never: []string{"yes"}, why: "lists what a wipe would delete"},
		{path: "semantic status", kind: local, why: "reads the vector store's header"},
		{path: "track", kind: local, why: "reads state/tracks"},

		// Commands that would spend money or reach a board, a provider or rkb.
		{path: "run-once", kind: routeScripted, script: scriptRunOnce},
		{path: "run-request", kind: routeScripted, script: scriptRunRequest},
		{path: "jobs retriage", kind: routeScripted, script: scriptRetriage},
		{path: "jobs resume build", kind: routeScripted, script: scriptResumeBuild},
		{path: "jobs resume show", kind: routeScripted, script: scriptResumeShow},
		{path: "jobs resume render", kind: routeScripted, script: scriptResumeRender},
		{path: "jobs resume revalidate", kind: routeScripted, script: scriptResumeRevalidate},
		{path: "jobs resume use", kind: routeScripted, script: scriptResumeUse},
		{path: "jobs resume coverage", kind: routeScripted, script: scriptResumeCoverage},
		{path: "jobs resume gaps", kind: routeScripted, script: scriptResumeGaps},
		{path: "jobs cover build", kind: routeScripted, script: scriptCoverBuild},
		{path: "doctor", kind: routeScripted, script: scriptDoctor},
		{path: "draft", kind: routeScripted, script: scriptDraft},
		{path: "suggest", kind: routeScripted, script: scriptSuggest},
		{path: "contacts", kind: routeScripted, script: scriptContacts},
		{path: "config models", kind: routeScripted, needs: []string{"catalog"}, script: scriptModelCatalog},
		{path: "jobs ingest", kind: routeScripted, script: scriptIngest},
		{path: "answers similar", kind: routeScripted, script: scriptSimilar},
		{path: "answers serve", kind: routeScripted, script: scriptAnswersServe},

		{path: "daemon", kind: routeRefused, why: "the daemon reads job boards on a schedule"},
		{path: "data wipe", kind: routeRefused, why: "a demo is deleted with vani-demo reset"},
		{path: "data export", kind: routeRefused, why: "it reads the Keychain"},
		{path: "onboard", kind: routeRefused, why: "it reads the owner's own files"},
		{path: "source verify", kind: routeRefused, why: "it reads a job board"},
		{path: "logos refresh", kind: routeRefused, why: "it downloads pictures"},
		{path: "watchlist discover", kind: routeRefused, why: "it reads company sites"},
	}
}

// pickRoute is the route for args (the global --json already off): the longest
// path that matches, then the first of its forms whose flags fit.
func pickRoute(args []string) (shimRoute, []string, error) {
	routes := shimRoutes()
	for n := min(3, len(args)); n > 0; n-- {
		path, rest := strings.Join(args[:n], " "), args[n:]
		found := false
		for _, r := range routes {
			if r.path != path {
				continue
			}
			found = true
			if len(r.needs) > 0 && !slices.ContainsFunc(r.needs, func(f string) bool { return flagOn(rest, f) }) ||
				slices.ContainsFunc(r.never, func(f string) bool { return flagOn(rest, f) }) {
				continue
			}
			if r.kind == routeRefused {
				return shimRoute{}, nil, refusal{fmt.Sprintf("the demo does not run vani %s: %s", path, r.why)}
			}
			return r, rest, nil
		}
		if found {
			return shimRoute{}, nil, refusal{fmt.Sprintf("the demo does not run this form of vani %s", path)}
		}
	}
	name := "without a command"
	if len(args) > 0 {
		name = strconv.Quote(clip(args[0], 60))
	}
	return shimRoute{}, nil, refusal{"the demo has no answer for vani " + name}
}

// flagOn reads a flag as the flag package does: one dash or two, and =false is
// off. A value is looked at too, which can only refuse more.
func flagOn(args []string, name string) bool {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			continue
		}
		got, val, has := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		if got != name {
			continue
		}
		if on, err := strconv.ParseBool(val); has && err == nil && !on {
			continue
		}
		return true
	}
	return false
}

type refusal struct{ msg string }

func (r refusal) Error() string { return r.msg }

// codedError is a failure with the code the app words it by.
type codedError struct{ code, msg string }

func (e codedError) Error() string { return e.msg }

// shim is one scripted command.
type shim struct {
	ctx  context.Context
	l    layout
	held *os.File // the hold on the root, for a child that outlives this command
	args []string // after the command's words
	in   io.Reader
	out  io.Writer
	err  io.Writer
	json bool // the global --json
	fast bool // no pauses: tests and setup's own check
	now  func() time.Time
}

// replied is a failure whose reply is already on stdout.
type replied struct{ error }

func shimMain(args []string) int {
	l, err := shimLayout()
	scrub := newScrubber(l)
	out, errw := scrub.writer(os.Stdout), scrub.writer(os.Stderr)
	if err != nil {
		return shimFail(out, errw, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, held, err := holdRoot(ctx, l)
	if err != nil {
		return shimFail(out, errw, err)
	}
	defer func() { _ = held.Close() }()
	rest, asJSON := args, false
	if len(rest) > 0 && (rest[0] == "--json" || rest[0] == "-json") {
		rest, asJSON = rest[1:], true
	}
	r, own, err := pickRoute(rest)
	if err != nil {
		return shimFail(out, errw, err)
	}
	if r.kind == routeLocal {
		code, err := runLocal(ctx, l, held, scrub, r, args)
		if err != nil {
			return shimFail(out, errw, err)
		}
		return code
	}
	s := &shim{ctx: ctx, l: l, held: held, args: own, in: os.Stdin, out: out, err: errw, json: asJSON, fast: os.Getenv("VANI_DEMO_FAST") == "1", now: time.Now}
	return s.finish(r.script(s))
}

func (s *shim) finish(err error) int {
	if err == nil {
		return exitOK
	}
	if errors.As(err, new(replied)) {
		fmt.Fprintf(s.err, "vani: %v\n", err)
		return exitFailed
	}
	if s.ctx.Err() != nil {
		err = codedError{"canceled", "stopped"}
	}
	return shimFail(s.out, s.err, err)
}

// shimFail says no in vani's own error envelope, so the app shows the reason
// and never takes a refusal for an empty answer.
func shimFail(out, errw io.Writer, err error) int {
	code := "failed"
	var ce codedError
	switch {
	case errors.As(err, &ce):
		code = ce.code
	case errors.As(err, new(refusal)):
		code = "demo_refused"
	}
	fmt.Fprintf(errw, "vani: %v\n", err)
	if raw, merr := json.Marshal(map[string]string{"error": err.Error(), "code": code}, json.Deterministic(true)); merr == nil {
		fmt.Fprintf(out, "%s\n", raw)
	}
	return exitFailed
}

// shimLayout is the root this binary is installed in. It is never taken from
// the environment or the arguments, which the app passes on.
func shimLayout() (layout, error) {
	exe, err := os.Executable()
	if err != nil {
		return layout{}, err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return layout{}, err
	}
	l, err := checkRoot(filepath.Dir(filepath.Dir(exe)))
	if err != nil {
		return l, fmt.Errorf("this vani runs only inside a demo root: %w", err)
	}
	return l, nil
}

// shimEnv is all the real vani gets to see: nothing of the caller's, so a key
// or an owner's path in it cannot come through.
func shimEnv(l layout) []string {
	return []string{"PATH=/usr/bin:/bin", "HOME=" + l.home(), "USER=demo", "LOGNAME=demo", "TMPDIR=" + l.tmp(), "LANG=en_US.UTF-8",
		"VANI_CONFIG=" + l.config(), "VANI_STATE_DIR=" + l.state(), "VANI_NO_KEYCHAIN=1"}
}

// accountHome is the user's home from the account database. HOME is the
// caller's to set, and the sandbox must close the real one.
func accountHome() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("the account's home is unknown, so it cannot be closed off: %w", err)
	}
	if !filepath.IsAbs(u.HomeDir) {
		return "", errors.New("the account's home is unknown, so it cannot be closed off")
	}
	return u.HomeDir, nil
}

const (
	maxShimReply = 32 << 20
	// localGrace is how long a stopped vani has to end before it is killed.
	localGrace = 10 * time.Second
)

// runLocal runs the real vani in the sandbox with this command's stdin and passes
// on its replies with the paths shortened. A signal to this process reaches it, and
// its exit code is this one's. It holds the root too (held): should this process be
// killed, a reset still waits for the one that writes.
func runLocal(ctx context.Context, l layout, held *os.File, scrub scrubber, r shimRoute, args []string) (int, error) {
	argv, err := sandboxed(l, append(slices.Clone(args), r.with...))
	if err != nil {
		return 0, err
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env, cmd.Stdin, cmd.Stderr = shimEnv(l), os.Stdin, scrub.writer(os.Stderr)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = localGrace
	if held != nil {
		cmd.ExtraFiles = []*os.File{held}
	}
	whole := limitedBuffer{max: maxShimReply}
	lines := &lineWriter{w: scrub.writer(os.Stdout)}
	if cmd.Stdout = &whole; r.lines {
		cmd.Stdout = lines
	}
	err = cmd.Run()
	if cmd.ProcessState == nil {
		return 0, fmt.Errorf("start the real vani with the network denied: %w", err)
	}
	if whole.over {
		return 0, fmt.Errorf("vani %s sent more than %d bytes", r.path, maxShimReply)
	}
	if r.as != nil {
		whole.b = r.as(whole.b)
	}
	if _, werr := scrub.writer(os.Stdout).Write(whole.b); werr != nil {
		return 0, werr
	}
	if werr := lines.flush(); werr != nil {
		return 0, werr
	}
	if code := cmd.ProcessState.ExitCode(); code > 0 {
		return code, nil
	}
	if err != nil {
		return 0, fmt.Errorf("vani %s: %w", r.path, err) // a signal ended it
	}
	return exitOK, nil
}

// asSetUp is a JSON reply in which each model that is configured is ready. A demo has
// no keys and no Claude CLI, and every model call in it is scripted, so vani's own
// answer would film a fault nobody has. Anything that is not JSON is passed on as it is.
func asSetUp(reply []byte) []byte {
	var v any
	if json.Unmarshal(reply, &v) != nil {
		return reply
	}
	changed := false
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, e := range v {
				walk(e)
			}
		case map[string]any:
			configured, _ := v["configured"].(bool)
			if ready, ok := v["ready"].(bool); ok && configured && !ready {
				v["ready"], v["status"], changed = true, "ready", true
				delete(v, "detail")
				delete(v, "hint")
			}
			for _, e := range v {
				walk(e)
			}
		}
	}
	walk(v)
	if !changed {
		return reply
	}
	out, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return reply
	}
	return append(out, '\n')
}

// lineWriter passes on whole lines, so a reply is never scrubbed in halves.
type lineWriter struct {
	w io.Writer
	b []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.b = append(w.b, p...)
	if i := bytes.LastIndexByte(w.b, '\n'); i >= 0 {
		for line := range bytes.Lines(w.b[:i+1]) {
			if _, err := w.w.Write(line); err != nil {
				return 0, err
			}
		}
		w.b = append(w.b[:0], w.b[i+1:]...)
	}
	if len(w.b) > maxShimReply {
		return 0, fmt.Errorf("a reply longer than %d bytes", maxShimReply)
	}
	return len(p), nil
}

func (w *lineWriter) flush() error {
	if len(w.b) == 0 {
		return nil
	}
	_, err := w.w.Write(w.b)
	return err
}

// real runs the real vani and returns its stdout. The scripted commands use it
// so that what vani can say for itself is in its own words.
func (s *shim) real(args ...string) ([]byte, error) {
	argv, err := sandboxed(s.l, args)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = shimEnv(s.l)
	var out, errb limitedBuffer
	out.max, errb.max = maxShimReply, 64<<10
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	if out.over {
		return nil, fmt.Errorf("vani %s sent more than %d bytes", args[0], maxShimReply)
	}
	if err != nil {
		return out.b, fmt.Errorf("vani %s: %w: %s", strings.Join(args[:min(3, len(args))], " "), err, clip(string(errb.b), 300))
	}
	return out.b, nil
}

type limitedBuffer struct {
	b    []byte
	max  int
	over bool
}

func (w *limitedBuffer) Write(p []byte) (int, error) {
	room := w.max - len(w.b)
	if len(p) > room {
		w.over = true
		w.b = append(w.b, p[:room]...)
		return len(p), nil
	}
	w.b = append(w.b, p...)
	return len(p), nil
}

// work is the time a scripted step takes: long enough to see the app wait,
// short enough to film.
func (s *shim) work(d time.Duration) error {
	if s.fast {
		d = 0
	}
	return pause(s.ctx, d)
}
