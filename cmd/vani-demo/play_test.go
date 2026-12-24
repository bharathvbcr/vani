package main

import (
	"context"
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testCatalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := embeddedCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func testScenario(steps ...Step) *Scenario {
	return &Scenario{Name: "test", Title: "Test", Steps: steps}
}

func writeScenario(t *testing.T, s *Scenario) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

var threeSteps = []Step{
	{Op: "show", Args: args{"surface": "home"}},
	{Op: "caption", Args: args{"text": "Hello"}},
	{Op: "clear"},
}

func TestPlayRecordsInOrder(t *testing.T) {
	l := newRoot(t)
	f := startFake(t, l, nil)
	code, e, out := runTool(t, t.Context(), "play", writeScenario(t, testScenario(threeSteps...)), "--record", "take", "--root", l.root, "--json")
	if code != exitOK || !e.OK {
		t.Fatalf("%d %s", code, out)
	}
	want := []string{"hello", "catalog", "record.start", "show", "caption", "clear", "record.stop"}
	if got := f.seen(); !slices.Equal(got, want) {
		t.Fatalf("ops = %v, want %v", got, want)
	}
	if _, err := os.Stat(filepath.Join(l.out(), "take.mp4")); err != nil {
		t.Fatal(err)
	}
}

// A play that stops half way stops the recorder and leaves no file under the
// name that was asked for.
func TestFailedPlayKeepsNoWholeRecording(t *testing.T) {
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	for name, reply := range map[string]func(fakeRequest) (string, bool){
		"refused":   func(r fakeRequest) (string, bool) { return errLine(r.ID, "not_available", "no"), r.Op == "caption" },
		"dies":      func(r fakeRequest) (string, bool) { return "", r.Op == "caption" },
		"oversized": func(r fakeRequest) (string, bool) { return strings.Repeat("x", maxReplyLine+1), r.Op == "caption" },
	} {
		t.Run(name, func(t *testing.T) {
			l := newRoot(t)
			f := startFake(t, l, reply)
			code, e, out := runTool(t, t.Context(), "play", writeScenario(t, testScenario(threeSteps...)), "--record", "take", "--root", l.root, "--json")
			if code == exitOK || e.OK || !strings.Contains(e.Error, "step 2 of 3") {
				t.Fatalf("%d %s", code, out)
			}
			if slices.Contains(f.seen(), "clear") {
				t.Fatal("it went on after the failed step")
			}
			if f.stops() != 1 {
				t.Fatalf("the recorder was stopped %d times", f.stops())
			}
			if _, err := os.Stat(filepath.Join(l.out(), "take.mp4")); err == nil {
				t.Fatal("a partial recording has the name of a whole one")
			}
			if _, err := os.Stat(filepath.Join(l.out(), "incomplete-take.mp4")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestInterruptedPlayStopsTheRecording(t *testing.T) {
	l := newRoot(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f := startFake(t, l, func(r fakeRequest) (string, bool) {
		if r.Op == "caption" {
			cancel() // Ctrl-C while a step is on screen
			time.Sleep(50 * time.Millisecond)
		}
		return "", false
	})
	code, e, out := runTool(t, ctx, "play", writeScenario(t, testScenario(threeSteps...)), "--record", "take", "--root", l.root, "--json")
	if code != exitInterrupted || e.Code != "interrupted" {
		t.Fatalf("%d %s", code, out)
	}
	if f.stops() != 1 {
		t.Fatalf("the recorder was stopped %d times", f.stops())
	}
}

func TestDeadAppIsNotASuccess(t *testing.T) {
	l := newRoot(t)
	var f *fakeApp
	f = startFake(t, l, func(r fakeRequest) (string, bool) {
		if r.Op == "caption" {
			_ = f.ln.Close()
			return "", true
		}
		return "", false
	})
	code, e, out := runTool(t, t.Context(), "play", writeScenario(t, testScenario(threeSteps...)), "--record", "take", "--root", l.root, "--json")
	if code == exitOK || !strings.Contains(e.Error, "could not be stopped") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestShortOrMissingRecordingFails(t *testing.T) {
	for name, line := range map[string]string{
		"refused":   `{"id":%d,"ok":false,"code":"recorder","error":"disk full"}`,
		"no frames": `{"id":%d,"ok":true,"result":{"path":"%s","duration_s":5,"frames":0}}`,
		"elsewhere": `{"id":%d,"ok":true,"result":{"path":"/etc/hosts","duration_s":5,"frames":9}}`,
	} {
		t.Run(name, func(t *testing.T) {
			l := newRoot(t)
			film := filepath.Join(l.out(), "take.mp4")
			if err := os.WriteFile(film, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			startFake(t, l, func(r fakeRequest) (string, bool) {
				return strings.NewReplacer("%d", string(rune('0'+r.ID)), "%s", film).Replace(line), r.Op == "record.stop"
			})
			if code, _, out := runTool(t, t.Context(), "play", writeScenario(t, testScenario(threeSteps...)), "--record", "take", "--root", l.root, "--json"); code == exitOK {
				t.Fatalf("no usable recording and exit 0: %s", out)
			}
		})
	}
}

func TestScenarioCheckSendsNothing(t *testing.T) {
	l := newRoot(t)
	f := startFake(t, l, nil)
	bad := map[string]*Scenario{
		"no steps":        testScenario(),
		"unknown op":      testScenario(Step{Op: "fly"}),
		"unknown surface": testScenario(Step{Op: "show", Args: args{"surface": "nope"}}),
		"unknown arg":     testScenario(Step{Op: "clear", Args: args{"x": 1}}),
		"records itself":  testScenario(Step{Op: "record.start", Args: args{"name": "x"}}),
		"quits":           testScenario(Step{Op: "quit"}),
		"long hold":       testScenario(Step{Op: "clear", HoldMS: 61_000}),
		"negative hold":   testScenario(Step{Op: "clear", HoldMS: -1}),
		"same snapshot":   testScenario(Step{Op: "snapshot", Args: args{"name": "a"}}, Step{Op: "snapshot", Args: args{"name": "a"}}),
	}
	// The last step is the bad one: nothing before it may run.
	for name, s := range bad {
		if len(s.Steps) > 0 {
			s.Steps = append([]Step{{Op: "show", Args: args{"surface": "home"}}}, s.Steps...)
		}
		if code, _, out := runTool(t, t.Context(), "play", writeScenario(t, s), "--root", l.root, "--json"); code == exitOK {
			t.Errorf("%s: played: %s", name, out)
		}
	}
	if got := f.seen(); len(got) > 0 {
		t.Fatalf("a scenario that does not check was sent: %v", got)
	}
	for name, raw := range map[string]string{"empty": "", "not json": "{", "unknown member": `{"name":"x","stepz":[]}`, "duplicate": `{"name":"x","name":"y"}`, "huge": strings.Repeat(" ", maxScenarioBytes+1)} {
		if _, err := parseScenario([]byte(raw)); err == nil {
			t.Errorf("%s parsed", name)
		}
	}
}

func TestBuiltInScenariosAndTours(t *testing.T) {
	c := testCatalog(t)
	all, err := builtinScenarios()
	if err != nil || len(all) < 2 {
		t.Fatalf("%d built-in scenarios, %v", len(all), err)
	}
	for name, s := range all {
		if err := s.check(c); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	shown := map[tourSet]map[string]bool{}
	for _, set := range []tourSet{tourPlain, tourLabs, tourAll} {
		s := buildTour(c, set, 100)
		if err := s.check(c); err != nil {
			t.Errorf("tour %d: %v", set, err)
		}
		shown[set] = map[string]bool{}
		for _, st := range s.Steps {
			if st.Op == "show" {
				shown[set][st.Args.str("surface")] = true
			}
		}
	}
	for _, v := range c.Surfaces {
		if !shown[tourAll][v.ID] {
			t.Errorf("tour --all leaves out %s", v.ID)
		}
		if shown[tourLabs][v.ID] != v.Labs || shown[tourPlain][v.ID] == v.Labs {
			t.Errorf("%s (labs %v) is in the wrong tour", v.ID, v.Labs)
		}
	}
	// A surface added to the catalog is in the tour with no other change.
	more := *c
	more.Surfaces = append(slices.Clone(c.Surfaces), Surface{ID: "home.new", Kind: "view", Title: "New", Parent: "home"})
	if !slices.ContainsFunc(buildTour(&more, tourPlain, 100).Steps, func(s Step) bool { return s.Args.str("surface") == "home.new" }) {
		t.Error("a new surface is not in the tour")
	}
}

// A tour goes on past a surface that has nothing to show, says so, and does not
// exit as if it had shown everything. Any other fault still stops it.
func TestTourLeavesOutWhatIsNotThere(t *testing.T) {
	for code, wantStops := range map[string]bool{"not_available": false, "internal": true} {
		t.Run(code, func(t *testing.T) {
			l := newRoot(t)
			f := startFake(t, l, func(r fakeRequest) (string, bool) {
				return errLine(r.ID, code, "nothing here"), r.Op == "show" && r.Args.str("surface") == "jobs"
			})
			exit, _, out := runTool(t, t.Context(), "tour", "--hold-ms", "0", "--record", "take", "--root", l.root, "--json")
			if exit == exitOK {
				t.Fatalf("exit 0: %s", out)
			}
			_, whole := os.Stat(filepath.Join(l.out(), "take.mp4"))
			if stopped := whole != nil; stopped != wantStops || f.stops() != 1 {
				t.Fatalf("stopped = %v, want %v: %.600s", stopped, wantStops, out)
			}
			if !wantStops && !strings.Contains(out, "nothing here") {
				t.Fatalf("the surface left out is not named: %.600s", out)
			}
		})
	}
}

// Every pane below the jobs list has the list its posting is in, and the list is
// as it was when the tour goes on.
func TestTourPutsTheListInPlaceAndBack(t *testing.T) {
	c := testCatalog(t)
	list := map[string]any{"jobs.view": "new", "jobs.sort": "default"}
	job, studio := any(nil), 0
	for _, st := range buildTour(c, tourAll, 0).Steps {
		if st.Op == "set" {
			list[st.Args.str("control")] = st.Args["value"]
		}
		if st.Op != "show" {
			continue
		}
		v, err := c.surface(st.Args.str("surface"))
		if err != nil {
			t.Fatal(err)
		}
		if j, ok := st.Args["job"]; ok {
			job = j
		}
		want := map[string]any{"jobs.view": "new", "jobs.sort": "default"}
		switch {
		case c.under(v, "studio"):
			studio++
			want["jobs.view"] = "applied"
			if !strings.HasPrefix(job.(string), "ab:demo-tidewatt:") {
				t.Errorf("%s is shown for %v, which has no tailored resume with versions", v.ID, job)
			}
		case c.under(v, "jobs.detail"):
			want["jobs.sort"] = "fresh"
			if job != "gh:demo-pinemoss:900002" {
				t.Errorf("%s is shown for %v", v.ID, job)
			}
		case v.ID == "jobs":
			continue
		}
		if !maps.Equal(list, want) {
			t.Errorf("%s is shown with the list at %v, want %v", v.ID, list, want)
		}
	}
	if studio < 4 {
		t.Fatalf("%d studio surfaces were looked at", studio)
	}
	if list["jobs.view"] != "new" || list["jobs.sort"] != "default" {
		t.Errorf("the tour leaves the list at %v", list)
	}
}

// A take that is not kept leaves an earlier good one of the same name alone, and
// the app is told what it needs to know for that.
func TestAFailedTakeLeavesTheEarlierOne(t *testing.T) {
	for name, tc := range map[string]struct {
		reply func(fakeRequest) (string, bool)
		play  time.Duration // how long the play seems to take
	}{
		"broke off": {reply: func(r fakeRequest) (string, bool) { return errLine(r.ID, "not_available", "no"), r.Op == "caption" }},
		"short":     {play: 200 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			l := newRoot(t)
			good := filepath.Join(l.out(), "take.mp4")
			if err := os.WriteFile(good, []byte("the good take"), 0o600); err != nil {
				t.Fatal(err)
			}
			startFake(t, l, tc.reply)
			at := time.Now()
			p := &player{c: mustConnect(t, l), l: l, speed: 1, record: "take", now: func() time.Time { return at },
				pause: func(context.Context, time.Duration) error { at = at.Add(tc.play); return nil }}
			if _, err := p.play(t.Context(), testScenario(threeSteps...)); err == nil {
				t.Fatal("the take passed")
			}
			if raw, err := os.ReadFile(good); err != nil || string(raw) != "the good take" {
				t.Fatalf("the earlier take is %q, %v", raw, err)
			}
			if _, err := os.Stat(filepath.Join(l.out(), "incomplete-take.mp4")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// An app that leaves the good name on a broken take, and a name that cannot be
// changed: the report says the file is not what it is called.
func TestAFailedRenameIsReported(t *testing.T) {
	l := newRoot(t)
	if err := os.MkdirAll(filepath.Join(l.out(), "incomplete-take.mp4", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	film := filepath.Join(l.out(), "take.mp4")
	startFake(t, l, func(r fakeRequest) (string, bool) {
		switch r.Op {
		case "caption":
			return errLine(r.ID, "not_available", "no"), true
		case "record.stop":
			if err := os.WriteFile(film, []byte("x"), 0o600); err != nil {
				panic(err)
			}
			return okLine(r.ID, map[string]any{"path": film, "duration_s": 5, "frames": 150}), true
		}
		return "", false
	})
	code, e, out := runTool(t, t.Context(), "play", writeScenario(t, testScenario(threeSteps...)), "--record", "take", "--root", l.root, "--json")
	if code == exitOK || !strings.Contains(e.Error, "step 2 of 3") || !strings.Contains(e.Error, "could not be renamed") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestDroppedFrames(t *testing.T) {
	for _, tc := range []struct {
		dropped    int
		warn, fail bool
	}{{0, false, false}, {36, false, false}, {37, true, false}, {180, true, false}, {181, true, true}, {900, true, true}} {
		t.Run(strconv.Itoa(tc.dropped), func(t *testing.T) {
			l := newRoot(t)
			startFake(t, l, func(r fakeRequest) (string, bool) {
				if r.Op != "record.stop" {
					return "", false
				}
				p := filepath.Join(l.out(), "take.mp4")
				if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
					panic(err)
				}
				return okLine(r.ID, map[string]any{"path": p, "duration_s": 60, "frames": 1800, "dropped": tc.dropped}), true
			})
			file := writeScenario(t, testScenario(threeSteps...))
			code, _, asJSON := runTool(t, t.Context(), "play", file, "--record", "take", "--root", l.root, "--json")
			if (code != exitOK) != tc.fail || strings.Contains(asJSON, `"warning"`) != tc.warn {
				t.Fatalf("exit %d: %s", code, asJSON)
			}
			if _, err := os.Stat(filepath.Join(l.out(), "take.mp4")); (err != nil) != tc.fail {
				t.Fatalf("take.mp4: %v", err)
			}
			if code, _, text := runTool(t, t.Context(), "play", file, "--record", "take", "--root", l.root); (code != exitOK) != tc.fail || strings.Contains(text, "WARNING") != tc.warn {
				t.Fatalf("exit %d: %s", code, text)
			}
		})
	}
}

func TestCatalogCheck(t *testing.T) {
	raw, err := os.ReadFile("catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseCatalog(raw); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]string{"empty": "", "no surfaces": `{"version":1,"surfaces":[],"controls":[],"actions":[],"anchors":[]}`,
		"duplicate": strings.Replace(string(raw), `{"id":"home"`, `{"id":"jobs"`, 1)} {
		if _, err := parseCatalog([]byte(bad)); err == nil {
			t.Errorf("%s: passed", name)
		}
	}
}
