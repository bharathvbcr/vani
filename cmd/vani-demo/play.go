package main

import (
	"context"
	"embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

//go:embed scenarios/*.json
var scenarioFiles embed.FS

const (
	maxScenarioBytes = 1 << 20
	maxSteps         = 600
	maxHold          = 60 * time.Second
	// maxRecording leaves a minute under the recorder's own 15.
	maxRecording = 14 * time.Minute
)

// Scenario is one scripted demo.
type Scenario struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Labs        bool   `json:"labs"`
	Window      *Size  `json:"window,omitempty"`
	Appearance  string `json:"appearance,omitempty"`
	Steps       []Step `json:"steps"`
}

type Size struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

type Step struct {
	Op     string `json:"op"`
	Args   args   `json:"args,omitempty"`
	HoldMS int    `json:"hold_ms,omitempty"`
	Note   string `json:"note,omitempty"`
	// skip is how many steps after this one a tour leaves out when the app says
	// the surface is not there now. A scenario file cannot ask for it: its author
	// chose each step, so there a missing surface is a fault.
	skip int
}

var scenarioName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

func parseScenario(raw []byte) (*Scenario, error) {
	if len(raw) > maxScenarioBytes {
		return nil, fmt.Errorf("scenario is over %d bytes", maxScenarioBytes)
	}
	var s Scenario
	if err := json.Unmarshal(raw, &s, json.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("scenario: %w", err)
	}
	return &s, nil
}

// check finds every fault, not the first: a scenario is fixed in one pass.
func (s *Scenario) check(c *Catalog) error {
	var errs []error
	if !scenarioName.MatchString(s.Name) {
		errs = append(errs, fmt.Errorf("name %q: want up to 48 of a-z, 0-9 and dash", s.Name))
	}
	if strings.TrimSpace(s.Title) == "" {
		errs = append(errs, errors.New("no title"))
	}
	if s.Window != nil {
		if err := checkOp(c, "window", s.Window.args()); err != nil {
			errs = append(errs, err)
		}
	}
	if s.Appearance != "" {
		if err := checkOp(c, "appearance", args{"mode": s.Appearance}); err != nil {
			errs = append(errs, err)
		}
	}
	if len(s.Steps) == 0 || len(s.Steps) > maxSteps {
		errs = append(errs, fmt.Errorf("%d steps, want 1 to %d", len(s.Steps), maxSteps))
	}
	snaps := map[string]bool{}
	for i, st := range s.Steps {
		bad := func(err error) { errs = append(errs, fmt.Errorf("step %d: %w", i+1, err)) }
		if spec, ok := opSpecs[st.Op]; ok && !spec.scenario {
			bad(fmt.Errorf("%s does not belong in a scenario", st.Op))
			continue
		}
		if err := checkOp(c, st.Op, st.Args); err != nil {
			bad(err)
		}
		if st.HoldMS < 0 || st.HoldMS > int(maxHold.Milliseconds()) {
			bad(fmt.Errorf("hold_ms %d, want 0 to %d", st.HoldMS, maxHold.Milliseconds()))
		}
		if n := st.Args.str("name"); st.Op == "snapshot" && n != "" {
			if snaps[n] {
				bad(fmt.Errorf("snapshot %q is taken twice; the second would replace the first", n))
			}
			snaps[n] = true
		}
	}
	return errors.Join(errs...)
}

func (z Size) args() args { return args{"width": z.Width, "height": z.Height} }

// duration is the least a play takes at speed: its holds, and the typing and
// scrolling the app does before it replies.
func (s *Scenario) duration(speed float64) time.Duration {
	var ms float64
	for _, st := range s.Steps {
		ms += float64(st.HoldMS)
		if n, ok := st.Args.num("typing_ms"); ok {
			ms += n
		}
		if n, ok := st.Args.num("duration_ms"); ok && st.Op == "scroll" {
			ms += n
		}
	}
	return time.Duration(ms / speed * float64(time.Millisecond))
}

// sped is a with its on-screen durations divided by speed. timeout_ms stays: it
// is how long the app may take, not how long the viewer waits.
func sped(a args, speed float64) args {
	if speed == 1 {
		return a
	}
	out := make(args, len(a))
	for k, v := range a {
		if n, ok := a.num(k); ok && (k == "duration_ms" || k == "typing_ms") {
			v = int(math.Round(n / speed))
		}
		out[k] = v
	}
	return out
}

type playReport struct {
	Scenario  string         `json:"scenario"`
	Steps     int            `json:"steps"`
	Done      int            `json:"done"`
	Seconds   float64        `json:"seconds"`
	Snapshots []snapshotInfo `json:"snapshots,omitempty"`
	Recording *recording     `json:"recording,omitempty"`
	// Skipped are a tour's surfaces that had nothing to show.
	Skipped []skippedSurface `json:"skipped,omitempty"`
}

// skip notes a surface once: a tour asks for some more than once.
func (r *playReport) skip(surface, why string) {
	if !slices.ContainsFunc(r.Skipped, func(s skippedSurface) bool { return s.Surface == surface }) {
		r.Skipped = append(r.Skipped, skippedSurface{surface, why})
	}
}

type skippedSurface struct {
	Surface string `json:"surface"`
	Why     string `json:"why"`
}

func (r playReport) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d of %d steps in %.1f s\n", r.Scenario, r.Done, r.Steps, r.Seconds)
	for _, s := range r.Snapshots {
		fmt.Fprintf(&b, "snapshot: %s\n", s.Path)
	}
	for _, s := range r.Skipped {
		fmt.Fprintf(&b, "not shown: %s: %s\n", s.Surface, s.Why)
	}
	if r.Recording != nil {
		b.WriteString(r.Recording.text())
	}
	return b.String()
}

type recording struct {
	Path     string  `json:"path"`
	Duration float64 `json:"duration_s"`
	Frames   int64   `json:"frames"`
	Dropped  int64   `json:"dropped"`
	Width    float64 `json:"width"`
	Height   float64 `json:"height"`
	Backend  string  `json:"backend"`
	// Complete is false for the part that was recorded before a play failed, and
	// for a take that is not fit to be seen.
	Complete bool `json:"complete"`
	// Warning says what a viewer may notice in a take that passed.
	Warning string `json:"warning,omitempty"`
}

// A take loses a few frames to a busy machine. Above the first share a viewer may
// see it stutter; above the second it is not a video of anything. The app holds the
// second too (DemoRecorder.swift) and says so before it names the file.
const (
	warnDropped = 0.02
	failDropped = 0.10
)

func (r recording) text() string {
	kind := "recording"
	if !r.Complete {
		kind = "INCOMPLETE recording"
	}
	line := fmt.Sprintf("%s: %s (%.1f s, %d frames, %d dropped, %gx%g, %s)\n", kind, r.Path, r.Duration, r.Frames, r.Dropped, r.Width, r.Height, r.Backend)
	if r.Warning != "" {
		line += "WARNING: " + r.Warning + "\n"
	}
	return line
}

// stopRecording stops the recorder and checks the file it names is there and fit
// to be seen. a says what the app cannot know of the play (opSpecs).
func stopRecording(ctx context.Context, c controller, l layout, a args) (*recording, error) {
	raw, err := c.call(ctx, "record.stop", a, stopTimeout)
	if err != nil {
		return nil, err
	}
	var r recording
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("record.stop: %w", err)
	}
	if err := l.checkOutput(r.Path); err != nil {
		return nil, fmt.Errorf("record.stop: %w", err)
	}
	if r.Frames <= 0 || !(r.Duration > 0) {
		return &r, fmt.Errorf("record.stop: %s holds %d frames over %.2f s", r.Path, r.Frames, r.Duration)
	}
	lost := float64(r.Dropped) / float64(r.Frames)
	if lost > warnDropped {
		r.Warning = fmt.Sprintf("%d of %d frames were dropped (%.0f%%), so it may not move smoothly; record it again with less running", r.Dropped, r.Frames, 100*lost)
	}
	if a["partial"] == true {
		return &r, r.markIncomplete()
	}
	if lost > failDropped {
		return &r, errors.Join(fmt.Errorf("record.stop: %d of %d frames were dropped, over %.0f%%", r.Dropped, r.Frames, 100*failDropped), r.markIncomplete())
	}
	r.Complete = true
	return &r, nil
}

// player plays one scenario over one connection.
type player struct {
	c      controller
	l      layout
	log    io.Writer
	speed  float64
	record string // file name, or "" to play without recording
	// redial opens a fresh connection when the play's own is spent, so a
	// recording is stopped even after a timeout broke it.
	redial func(context.Context) (controller, func(), error)
	pause  func(context.Context, time.Duration) error
	now    func() time.Time
}

func (p *player) play(ctx context.Context, s *Scenario) (playReport, error) {
	rep := playReport{Scenario: s.Name, Steps: len(s.Steps)}
	began := p.now()
	defer func() { rep.Seconds = p.now().Sub(began).Seconds() }()
	if s.Window != nil {
		a := s.Window.args()
		if _, err := p.c.call(ctx, "window", a, opTimeout("window", a)); err != nil {
			return rep, err
		}
	}
	if s.Appearance != "" {
		a := args{"mode": s.Appearance}
		if _, err := p.c.call(ctx, "appearance", a, opTimeout("appearance", a)); err != nil {
			return rep, err
		}
	}
	if p.record == "" {
		err := p.steps(ctx, s, &rep)
		rep.Seconds = p.now().Sub(began).Seconds()
		return rep, err
	}
	start := args{"name": p.record}
	if _, err := p.c.call(ctx, "record.start", start, opTimeout("record.start", start)); err != nil {
		var ce *controlError
		if errors.As(err, &ce) && ce.Code != "timeout" {
			return rep, err // refused: nothing is recording, or another's recording is
		}
		// No answer: the recorder may be running all the same.
		rep.Recording, err = p.abandon(ctx, err)
		return rep, err
	}
	started := p.now()
	err := p.steps(ctx, s, &rep)
	played := p.now().Sub(started).Seconds()
	rep.Seconds = p.now().Sub(began).Seconds()
	if err != nil {
		rep.Recording, err = p.abandon(ctx, err)
		return rep, err
	}
	// A file much shorter than the play lost part of it, whatever the recorder says
	// of itself. The app is told, so that such a file does not take the name.
	least := max(0, math.Floor(10*(0.8*played-1))/10)
	rec, err := stopRecording(ctx, p.c, p.l, args{"at_least_s": least})
	if err != nil {
		var ce *controlError
		if errors.As(err, &ce) || rec != nil {
			rep.Recording = rec
			return rep, fmt.Errorf("every step played, but there is no usable recording: %w", err)
		}
		rep.Recording, err = p.abandon(ctx, err)
		return rep, err
	}
	rep.Recording = rec
	if rec.Duration < least {
		return rep, errors.Join(fmt.Errorf("the recording is %.1f s of a %.1f s play", rec.Duration, played), rec.markIncomplete())
	}
	return rep, nil
}

func (p *player) steps(ctx context.Context, s *Scenario, rep *playReport) error {
	for i := 0; i < len(s.Steps); i++ {
		st := s.Steps[i]
		if p.log != nil {
			fmt.Fprintf(p.log, "%3d/%d %s %s\n", i+1, len(s.Steps), st.Op, describe(st))
		}
		fail := func(err error) error { return fmt.Errorf("step %d of %d (%s): %w", i+1, len(s.Steps), st.Op, err) }
		if st.Op == "snapshot" {
			info, err := takeSnapshot(ctx, p.c, p.l, st.Args.str("name"))
			if err != nil {
				return fail(err)
			}
			rep.Snapshots = append(rep.Snapshots, info)
		} else {
			a := sped(st.Args, p.speed)
			if _, err := p.c.call(ctx, st.Op, a, opTimeout(st.Op, a)); err != nil {
				var ce *controlError
				if st.skip > 0 && errors.As(err, &ce) && ce.Code == "not_available" {
					rep.skip(st.Args.str("surface"), ce.Msg)
					i += st.skip
					continue
				}
				return fail(err)
			}
		}
		hold := time.Duration(float64(st.HoldMS) / p.speed * float64(time.Millisecond))
		if err := p.pause(ctx, hold); err != nil {
			return fail(err)
		}
		rep.Done++
	}
	return nil
}

func describe(st Step) string {
	if st.Note != "" {
		return st.Note
	}
	b, err := json.Marshal(st.Args, json.Deterministic(true))
	if err != nil {
		return ""
	}
	if r := []rune(string(b)); len(r) > 100 {
		return string(r[:100]) + "..."
	}
	return string(b)
}

// abandon stops the recording of a play that failed with cause. It runs after a
// Ctrl-C too, so it must not use the ended context, only be bounded by its own.
// What was recorded has another name: a file with the asked-for name is a whole play.
func (p *player) abandon(ctx context.Context, cause error) (*recording, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	part := args{"partial": true}
	rec, err := stopRecording(ctx, p.c, p.l, part)
	var ce *controlError
	if err != nil && !errors.As(err, &ce) && p.redial != nil {
		c, done, derr := p.redial(ctx)
		if derr != nil {
			return nil, errors.Join(cause, fmt.Errorf("the recording could not be stopped: %w", derr))
		}
		defer done()
		rec, err = stopRecording(ctx, c, p.l, part)
	}
	if err != nil && rec == nil {
		return nil, errors.Join(cause, fmt.Errorf("the recording was not kept: %w", err))
	}
	return rec, errors.Join(cause, err)
}

const incompletePrefix = "incomplete-"

// markIncomplete gives a partial or poor recording a name nothing takes for a whole
// one's, if the app has not. A file that keeps the good name is an error of its own:
// whoever looks in the folder would take it for the video.
func (r *recording) markIncomplete() error {
	r.Complete = false
	base := filepath.Base(r.Path)
	if strings.HasPrefix(base, incompletePrefix) {
		return nil
	}
	to := filepath.Join(filepath.Dir(r.Path), incompletePrefix+base)
	if err := os.Rename(r.Path, to); err != nil {
		return fmt.Errorf("%s is NOT a whole recording and could not be renamed to say so: %w", r.Path, err)
	}
	r.Path = to
	return nil
}

func builtinScenarios() (map[string]*Scenario, error) {
	entries, err := scenarioFiles.ReadDir("scenarios")
	if err != nil {
		return nil, err
	}
	out := map[string]*Scenario{}
	for _, e := range entries {
		raw, err := scenarioFiles.ReadFile(path.Join("scenarios", e.Name()))
		if err != nil {
			return nil, err
		}
		s, err := parseScenario(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if s.Name+".json" != e.Name() {
			return nil, fmt.Errorf("%s holds a scenario named %q", e.Name(), s.Name)
		}
		out[s.Name] = s
	}
	return out, nil
}

// findScenario is a file when ref looks like a path, else a built-in name.
func findScenario(ref string) (*Scenario, error) {
	if strings.ContainsRune(ref, filepath.Separator) || strings.HasSuffix(ref, ".json") {
		f, err := os.Open(ref)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", ref)
		}
		raw, err := io.ReadAll(io.LimitReader(f, maxScenarioBytes+1))
		if err != nil {
			return nil, err
		}
		s, err := parseScenario(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ref, err)
		}
		return s, nil
	}
	all, err := builtinScenarios()
	if err != nil {
		return nil, err
	}
	if s, ok := all[ref]; ok {
		return s, nil
	}
	return nil, usagef("no built-in scenario %q (vani-demo scenarios list; a file needs its .json)", ref)
}

func checkSpeed(speed float64) error {
	if !(speed >= 0.25 && speed <= 8) {
		return usagef("speed %v: want 0.25 to 8", speed)
	}
	return nil
}

func cmdPlay(ctx context.Context, t *tool, argv []string) (any, error) {
	fs := t.flags("play")
	record := fs.String("record", "", "record the play into out/NAME")
	speed := fs.Float64("speed", 1, "divide every hold and animation by this")
	dry := fs.Bool("dry-run", false, "check the scenario and send nothing")
	pos, err := t.parse(fs, argv, 1, 1)
	if err != nil {
		return nil, err
	}
	s, err := findScenario(pos[0])
	if err != nil {
		return nil, err
	}
	return t.playScenario(ctx, s, *record, *speed, *dry)
}

func (t *tool) playScenario(ctx context.Context, s *Scenario, record string, speed float64, dry bool) (any, error) {
	if err := checkSpeed(speed); err != nil {
		return nil, err
	}
	c, err := t.catalog()
	if err != nil {
		return nil, err
	}
	if err := s.check(c); err != nil {
		return nil, fmt.Errorf("scenario %s was not played:\n%w", s.Name, err)
	}
	if record != "" {
		if err := checkFileName(record); err != nil {
			return nil, err
		}
		if d := s.duration(speed); d > maxRecording {
			return nil, usagef("%s takes at least %v at speed %v; a recording holds %v (raise --speed or shorten the holds)", s.Name, d.Round(time.Second), speed, maxRecording)
		}
	}
	if dry {
		return playReport{Scenario: s.Name, Steps: len(s.Steps)}, nil
	}
	l, err := checkRoot(t.root)
	if err != nil {
		return nil, err
	}
	cl, _, err := connect(ctx, l)
	if err != nil {
		return nil, err
	}
	defer cl.Close()
	raw, err := cl.call(ctx, "catalog", nil, callTimeout)
	if err != nil {
		return nil, err
	}
	if err := checkLive(raw, s); err != nil {
		return nil, err
	}
	p := &player{c: cl, l: l, speed: speed, record: record, pause: pause, now: time.Now,
		redial: func(ctx context.Context) (controller, func(), error) {
			c, _, err := connect(ctx, l)
			if err != nil {
				return nil, nil, err
			}
			return c, c.Close, nil
		}}
	if !t.json {
		p.log = t.err
	}
	return p.play(ctx, s)
}

// checkLive checks s against the running app's own catalog: an app built from
// another commit would fail half way through a recording instead.
func checkLive(raw jsontext.Value, s *Scenario) error {
	var c Catalog
	if err := json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	if err := s.check(&c); err != nil {
		return fmt.Errorf("the running app does not have what %s needs (was it built from this checkout?):\n%w", s.Name, err)
	}
	return nil
}

type scenarioInfo struct {
	Name        string  `json:"name"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Labs        bool    `json:"labs"`
	Steps       int     `json:"steps"`
	Seconds     float64 `json:"min_seconds"`
	Error       string  `json:"error,omitempty"`
}

type scenarioList []scenarioInfo

func (l scenarioList) text() string {
	var b strings.Builder
	for _, s := range l {
		state := ""
		if s.Error != "" {
			state = "  BAD: " + s.Error
		}
		fmt.Fprintf(&b, "%-24s %3d steps, %3.0f s  %s%s\n", s.Name, s.Steps, s.Seconds, s.Title, state)
	}
	return b.String()
}

func cmdScenarios(_ context.Context, t *tool, argv []string) (any, error) {
	pos, err := t.parse(t.flags("scenarios"), argv, 1, -1)
	if err != nil {
		return nil, err
	}
	if pos[0] != "check" && (pos[0] != "list" || len(pos) > 1) {
		return nil, usagef("scenarios: want list, or check [FILE...]")
	}
	cat, err := t.catalog()
	if err != nil {
		return nil, err
	}
	var list scenarioList
	bad := 0
	add := func(name string, s *Scenario, err error) {
		info := scenarioInfo{Name: name}
		if err == nil {
			err = s.check(cat)
			info = scenarioInfo{Name: s.Name, Title: s.Title, Description: s.Description, Labs: s.Labs, Steps: len(s.Steps), Seconds: s.duration(1).Seconds()}
		}
		if err != nil {
			bad++
			info.Error = err.Error()
		}
		list = append(list, info)
	}
	if len(pos) > 1 {
		for _, f := range pos[1:] {
			s, err := findScenario(f)
			add(f, s, err)
		}
	} else {
		all, err := builtinScenarios()
		if err != nil {
			return nil, err
		}
		for _, s := range all {
			add(s.Name, s, nil)
		}
		slices.SortFunc(list, func(a, b scenarioInfo) int { return strings.Compare(a.Name, b.Name) })
	}
	if bad > 0 {
		return list, fmt.Errorf("%d of %d scenarios are not valid", bad, len(list))
	}
	return list, nil
}
