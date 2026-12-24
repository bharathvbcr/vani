package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// request checks one op against the catalog, sends it and returns the reply.
func (t *tool) request(ctx context.Context, op string, a args) (any, error) {
	l, err := checkRoot(t.root)
	if err != nil {
		return nil, err
	}
	c, err := t.catalog()
	if err != nil {
		return nil, err
	}
	if err := checkOp(c, op, a); err != nil {
		return nil, usageError{err.Error()}
	}
	cl, _, err := connect(ctx, l)
	if err != nil {
		return nil, err
	}
	defer cl.Close()
	raw, err := cl.call(ctx, op, a, opTimeout(op, a))
	if err != nil {
		return nil, err
	}
	return pretty(raw), nil
}

// simple is a command that is one op whose arguments are its positionals.
func simple(name string, min, max int, build func(pos []string) (args, error)) func(context.Context, *tool, []string) (any, error) {
	return func(ctx context.Context, t *tool, argv []string) (any, error) {
		pos, err := t.parse(t.flags(name), argv, min, max)
		if err != nil {
			return nil, err
		}
		a, err := build(pos)
		if err != nil {
			return nil, err
		}
		return t.request(ctx, name, a)
	}
}

var (
	cmdAct        = simple("act", 1, 1, func(p []string) (args, error) { return args{"action": p[0]}, nil })
	cmdSelect     = simple("select", 1, 1, func(p []string) (args, error) { return args{"job": jobRef(p[0])}, nil })
	cmdClear      = simple("clear", 0, 0, func([]string) (args, error) { return args{}, nil })
	cmdAppearance = simple("appearance", 1, 1, func(p []string) (args, error) { return args{"mode": p[0]}, nil })
	cmdDismiss    = simple("dismiss", 0, 1, func(p []string) (args, error) {
		if len(p) == 0 {
			return args{}, nil
		}
		return args{"surface": p[0]}, nil
	})
	cmdWindow = simple("window", 2, 2, func(p []string) (args, error) {
		w, errW := strconv.Atoi(p[0])
		h, errH := strconv.Atoi(p[1])
		if errW != nil || errH != nil {
			return nil, usagef("window: want WIDTH HEIGHT in points")
		}
		return args{"width": w, "height": h}, nil
	})
)

func cmdShow(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("show")
	job := fs.String("job", "", "posting key or index to select first")
	pos, err := t.parse(fs, argv, 1, 1)
	if err != nil {
		return nil, err
	}
	a := args{"surface": pos[0]}
	if *job != "" {
		a["job"] = jobRef(*job)
	}
	return t.request(ctx, "show", a)
}

func cmdSet(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("set")
	typing := fs.Int("typing-ms", 0, "type the text visibly over this long")
	pos, err := t.parse(fs, argv, 2, 2)
	if err != nil {
		return nil, err
	}
	c, err := t.catalog()
	if err != nil {
		return nil, err
	}
	k, err := c.control(pos[0])
	if err != nil {
		return nil, usageError{err.Error()}
	}
	v, err := controlValue(k, pos[1])
	if err != nil {
		return nil, err
	}
	a := args{"control": k.ID, "value": v}
	if *typing > 0 {
		a["typing_ms"] = *typing
	}
	return t.request(ctx, "set", a)
}

func cmdScroll(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("scroll")
	dur := fs.Int("duration-ms", 0, "how long the scroll takes")
	pos, err := t.parse(fs, argv, 2, 2)
	if err != nil {
		return nil, err
	}
	a := args{"region": pos[0], "to": pos[1]}
	if n, err := strconv.ParseFloat(pos[1], 64); err == nil {
		a["to"] = n
	}
	return t.request(ctx, "scroll", withDuration(a, *dur))
}

func withDuration(a args, ms int) args {
	if ms != 0 {
		a["duration_ms"] = ms
	}
	return a
}

func cmdCaption(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("caption")
	style := fs.String("style", "", "lower or title")
	dur := fs.Int("duration-ms", 0, "take it down after this long")
	pos, err := t.parse(fs, argv, 1, 1)
	if err != nil {
		return nil, err
	}
	a := args{"text": pos[0]}
	if *style != "" {
		a["style"] = *style
	}
	return t.request(ctx, "caption", withDuration(a, *dur))
}

func cmdSpotlight(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("spotlight")
	dur := fs.Int("duration-ms", 0, "take it down after this long")
	pos, err := t.parse(fs, argv, 1, 1)
	if err != nil {
		return nil, err
	}
	return t.request(ctx, "spotlight", withDuration(args{"anchor": pos[0]}, *dur))
}

func cmdCursor(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("cursor")
	click := fs.Bool("click", false, "draw a click when it arrives")
	pos, err := t.parse(fs, argv, 1, 1)
	if err != nil {
		return nil, err
	}
	a := args{"anchor": pos[0]}
	if *click {
		a["click"] = true
	}
	return t.request(ctx, "cursor", a)
}

func cmdWait(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("wait")
	timeout := fs.Int("timeout-ms", 15000, "give up after this long")
	pos, err := t.parse(fs, argv, 1, 2)
	if err != nil {
		return nil, err
	}
	a := args{"until": pos[0], "timeout_ms": *timeout}
	if len(pos) == 2 {
		a["surface"] = pos[1]
	}
	return t.request(ctx, "wait", a)
}

func cmdCall(ctx context.Context, t *tool, argv []string) (any, error) {
	pos, err := t.parse(t.flags("call"), argv, 1, 2)
	if err != nil {
		return nil, err
	}
	var a args
	if len(pos) == 2 {
		if a, err = parseArgs(pos[1]); err != nil {
			return nil, err
		}
	}
	return t.request(ctx, pos[0], a)
}

func cmdCatalog(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("catalog")
	live := fs.Bool("live", false, "ask the running app, which says what is mounted")
	if _, err := t.parse(fs, argv, 0, 0); err != nil {
		return nil, err
	}
	if *live {
		return t.request(ctx, "catalog", nil)
	}
	return t.catalog()
}

func cmdRecord(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("record")
	fps := fs.Int("fps", 0, "frames a second (the app's default is 30)")
	codec := fs.String("codec", "", "h264 or hevc")
	pos, err := t.parse(fs, argv, 1, 2)
	if err != nil {
		return nil, err
	}
	if (pos[0] == "start") != (len(pos) == 2) {
		return nil, usagef("record: want start NAME, stop or status")
	}
	switch pos[0] {
	case "start":
		a := args{"name": pos[1]}
		if *fps != 0 {
			a["fps"] = *fps
		}
		if *codec != "" {
			a["codec"] = *codec
		}
		return t.request(ctx, "record.start", a)
	case "status":
		return t.request(ctx, "record.status", nil)
	case "stop":
		l, err := checkRoot(t.root)
		if err != nil {
			return nil, err
		}
		cl, _, err := connect(ctx, l)
		if err != nil {
			return nil, err
		}
		defer cl.Close()
		rec, err := stopRecording(ctx, cl, l, nil)
		if rec == nil {
			return nil, err
		}
		return *rec, err
	}
	return nil, usagef("record: unknown subcommand %q", pos[0])
}

// snapReport is snap --all. A surface that could not be shown is named, and the
// command fails: a folder with a hole in it is not a set of every surface.
type snapReport struct {
	Surfaces int            `json:"surfaces"`
	Saved    []snapshotInfo `json:"saved"`
	Failed   []snapFailure  `json:"failed"`
}

type snapshotInfo struct {
	Surface string  `json:"surface,omitempty"`
	Path    string  `json:"path"`
	Width   float64 `json:"width"`
	Height  float64 `json:"height"`
	Backend string  `json:"backend"`
}

type snapFailure struct {
	Surface string `json:"surface"`
	Code    string `json:"code"`
	Error   string `json:"error"`
}

func (r snapReport) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d of %d surfaces saved\n", len(r.Saved), r.Surfaces)
	for _, f := range r.Failed {
		fmt.Fprintf(&b, "not saved: %s: %s\n", f.Surface, f.Error)
	}
	return b.String()
}

func cmdSnap(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("snap")
	all := fs.Bool("all", false, "one picture of every surface in the catalog, named by its id")
	pos, err := t.parse(fs, argv, 0, 1)
	if err != nil {
		return nil, err
	}
	if *all == (len(pos) == 1) {
		return nil, usagef("snap: want a NAME or --all")
	}
	l, err := checkRoot(t.root)
	if err != nil {
		return nil, err
	}
	cat, err := t.catalog()
	if err != nil {
		return nil, err
	}
	if !*all {
		if err := checkFileName(pos[0]); err != nil {
			return nil, err
		}
	}
	cl, _, err := connect(ctx, l)
	if err != nil {
		return nil, err
	}
	defer func() { cl.Close() }()
	if !*all {
		info, err := takeSnapshot(ctx, cl, l, pos[0])
		if err != nil {
			return nil, err
		}
		return info, nil
	}
	rep := snapReport{Surfaces: len(cat.Surfaces), Saved: []snapshotInfo{}, Failed: []snapFailure{}}
	stages, on := tourStages(), -1
	for _, s := range cat.Surfaces {
		// Some surfaces have something to show for one posting only, as in a tour.
		i := cat.stageOf(stages, s)
		job := ""
		if i != on {
			on = i
			st := plainList
			if i >= 0 {
				st, job = stages[i], stages[i].job
			}
			if err := putUp(ctx, cl, st); err != nil {
				return rep, fmt.Errorf("stopped before %s: %w", s.ID, err)
			}
		}
		info, err := snapSurface(ctx, cl, l, s, job)
		if err == nil {
			rep.Saved = append(rep.Saved, info)
			continue
		}
		var ce *controlError
		if !errors.As(err, &ce) {
			// The app is gone or the connection is: the rest cannot be tried.
			return rep, fmt.Errorf("stopped at %s: %w", s.ID, err)
		}
		rep.Failed = append(rep.Failed, snapFailure{Surface: s.ID, Code: ce.Code, Error: ce.Error()})
	}
	if on >= 0 {
		if err := putUp(ctx, cl, plainList); err != nil {
			return rep, fmt.Errorf("putting the list back: %w", err)
		}
	}
	if len(rep.Failed) > 0 {
		return rep, fmt.Errorf("%d of %d surfaces could not be saved", len(rep.Failed), rep.Surfaces)
	}
	return rep, nil
}

// putUp puts a stage's list up. One the app refuses is not the end: the surface
// that needed it then says what it lacks.
func putUp(ctx context.Context, c controller, st tourStage) error {
	for _, step := range st.steps() {
		_, err := c.call(ctx, step.Op, step.Args, opTimeout(step.Op, step.Args))
		var ce *controlError
		if err != nil && !errors.As(err, &ce) {
			return err
		}
	}
	return nil
}

func snapSurface(ctx context.Context, c controller, l layout, s Surface, job string) (snapshotInfo, error) {
	show := args{"surface": s.ID}
	if job != "" {
		show["job"] = job
	}
	if _, err := c.call(ctx, "show", show, opTimeout("show", show)); err != nil {
		return snapshotInfo{}, err
	}
	wait := args{"until": "idle", "timeout_ms": 15000}
	if _, err := c.call(ctx, "wait", wait, opTimeout("wait", wait)); err != nil {
		return snapshotInfo{}, err
	}
	info, err := takeSnapshot(ctx, c, l, strings.ToLower(s.ID))
	info.Surface = s.ID
	return info, err
}

// takeSnapshot asks for a picture and checks there is one.
func takeSnapshot(ctx context.Context, c controller, l layout, name string) (snapshotInfo, error) {
	a := args{"name": name}
	raw, err := c.call(ctx, "snapshot", a, opTimeout("snapshot", a))
	if err != nil {
		return snapshotInfo{}, err
	}
	var info snapshotInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return info, fmt.Errorf("snapshot: %w", err)
	}
	if err := l.checkOutput(info.Path); err != nil {
		return info, fmt.Errorf("snapshot %s: %w", name, err)
	}
	return info, nil
}

// checkOutput is a non-empty regular file the app says it wrote.
func (l layout) checkOutput(path string) error {
	real, err := l.insideOut(path)
	if err != nil {
		return err
	}
	st, err := os.Lstat(real)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() == 0 {
		return fmt.Errorf("%s is not a finished file (%s, %d bytes)", path, st.Mode().Type(), st.Size())
	}
	return nil
}

type statusReport struct {
	Root    string      `json:"root"`
	Seeded  bool        `json:"seeded"`
	Running bool        `json:"running"`
	App     *helloReply `json:"app,omitempty"`
	State   pretty      `json:"state,omitempty"`
	Record  pretty      `json:"record,omitempty"`
	// NoRecorder is why this app cannot record.
	NoRecorder string   `json:"no_recorder,omitempty"`
	Files      []string `json:"files"`
}

func (r statusReport) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "root: %s (seeded: %v)\n", r.Root, r.Seeded)
	if !r.Running {
		b.WriteString("app: not running\n")
	} else {
		rec := r.NoRecorder
		if rec == "" {
			rec = r.Record.text()
		}
		fmt.Fprintf(&b, "app: %s, pid %d, recorder %s\nstate: %s\nrecording: %s\n", r.App.AppVersion, r.App.PID, r.App.Recorder.Backend, r.State.text(), rec)
	}
	fmt.Fprintf(&b, "out: %d file(s)\n", len(r.Files))
	return b.String()
}

func cmdStatus(ctx context.Context, t *tool, argv []string) (any, error) {
	if _, err := t.parse(t.flags("status"), argv, 0, 0); err != nil {
		return nil, err
	}
	l, err := checkRoot(t.root)
	if err != nil {
		return nil, err
	}
	rep := statusReport{Root: l.root, Seeded: l.seeded(), Files: []string{}}
	names, err := os.ReadDir(l.out())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return rep, err
	}
	for _, n := range names {
		rep.Files = append(rep.Files, filepath.Join(l.out(), n.Name()))
	}
	slices.Sort(rep.Files)
	cl, h, err := connect(ctx, l)
	if errors.Is(err, errNotRunning) {
		return rep, nil // a state to report, not a failure
	}
	if err != nil {
		return rep, err
	}
	defer cl.Close()
	rep.Running, rep.App = true, &h
	for _, q := range []struct {
		op string
		to *pretty
	}{{"state", &rep.State}, {"record.status", &rep.Record}} {
		raw, err := cl.call(ctx, q.op, nil, callTimeout)
		var ce *controlError
		if errors.As(err, &ce) && q.op == "record.status" {
			rep.NoRecorder = ce.Msg // a build without one is a state, not a failure
			continue
		}
		if err != nil {
			return rep, err
		}
		*q.to = pretty(raw)
	}
	return rep, nil
}

func cmdQuit(ctx context.Context, t *tool, argv []string) (any, error) {
	if _, err := t.parse(t.flags("quit"), argv, 0, 0); err != nil {
		return nil, err
	}
	l, err := checkRoot(t.root)
	if err != nil {
		return nil, err
	}
	cl, h, err := connect(ctx, l)
	if err != nil {
		return nil, err
	}
	defer cl.Close()
	if _, err := cl.call(ctx, "quit", nil, callTimeout); err != nil {
		return nil, err
	}
	// The reply comes before the app is gone; reset and launch need it gone.
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := dial(ctx, l)
		if errors.Is(err, errNotRunning) {
			return fmt.Sprintf("quit pid %d", h.PID), nil
		}
		if err == nil {
			c.Close()
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the app (pid %d) said it would quit and still listens after 10 s", h.PID)
		}
		if err := pause(ctx, 100*time.Millisecond); err != nil {
			return nil, err
		}
	}
}

func cmdReset(ctx context.Context, t *tool, argv []string) (any, error) {
	if _, err := t.parse(t.flags("reset"), argv, 0, 0); err != nil {
		return nil, err
	}
	if err := refuseRunning(ctx, t.root); err != nil {
		return nil, err
	}
	if err := resetRoot(ctx, layout{t.root}, false); err != nil {
		return nil, err
	}
	if err := os.Remove(t.root); err != nil {
		return nil, err
	}
	return "deleted " + t.root, nil
}

// refuseRunning stops a deletion under a running app, which would go on writing
// into files that are gone.
func refuseRunning(ctx context.Context, root string) error {
	l, err := checkRoot(root)
	if err != nil {
		return err
	}
	c, err := dial(ctx, l)
	if errors.Is(err, errNotRunning) {
		return nil
	}
	if err != nil {
		return err
	}
	c.Close()
	return errors.New("the demo app is running on that root; vani-demo quit first")
}

// pause sleeps, or returns early when ctx ends.
func pause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
