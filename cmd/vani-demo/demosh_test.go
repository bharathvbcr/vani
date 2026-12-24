//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// demoSh is scripts/demo.sh in a tree of its own, with stand-ins for go, vani-demo
// and the bundle script that write down what they were asked.
type demoSh struct {
	t    *testing.T
	dir  string
	root string
}

const fakeGo = `#!/bin/bash
case " $* " in
  *" version "*) echo go1; exit ;;
  *" list "*) cat "$DEMOSH/inputs"; exit ;;
esac
echo "go build" >>"$DEMOSH/log"
mkdir -p "$DEMOSH/build/demo"
cp "$DEMOSH/fake-demo" "$DEMOSH/build/demo/vani-demo"
cp "$DEMOSH/fake-demo" "$DEMOSH/build/demo/vani"
`

const fakeDemo = `#!/bin/bash
echo "vani-demo $*" >>"$DEMOSH/log"
case " $* " in
  *" --dry-run "*|*" --print "*) case " $* " in *" nope "*) echo "no such scenario"; exit 2 ;; esac ;;
esac
case "$1" in
  status) if [ -f "$DEMOSH/pid" ]; then printf '{\n  "app": {\n    "pid": %s\n  },\n    "root": "%s",\n    "running": true\n}\n' "$(cat "$DEMOSH/pid")" "$DEMOSH/root"; else echo '{"running": false}'; fi ;;
  launch) if [ -f "$DEMOSH/pid" ]; then echo "already running"; else cp "$DEMOSH/next" "$DEMOSH/pid"; touch "$DEMOSH/root/control.sock"; echo "started it"; fi ;;
  quit) rm "$DEMOSH/pid" ;;
esac
`

const fakeBundle = `#!/bin/bash
echo bundle >>"$DEMOSH/log"
touch "$DEMOSH/build/demo/Vani Apply Demo.app/Contents/MacOS/VaniApplyDemo"
`

func newDemoSh(t *testing.T) *demoSh {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	if up, err := exec.Command("uname", "-s").Output(); err != nil || strings.TrimSpace(string(up)) != "Darwin" {
		t.Skip("demo.sh runs the app on a Mac")
	}
	d := &demoSh{t: t, dir: shortDir(t)}
	d.root = filepath.Join(d.dir, "root")
	src, err := os.ReadFile("../../scripts/demo.sh")
	if err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		"scripts/demo.sh": string(src), "bin/go": fakeGo, "fake-demo": fakeDemo, "macos/scripts/demo-bundle.sh": fakeBundle,
		"macos/Sources/a.swift": "", "macos/Support/x": "", "macos/Package.swift": "", "root/control.sock": "", "go.work": "",
		// The program behind a running app's pid: it ends when its stdin does.
		"build/demo/Vani Apply Demo.app/Contents/MacOS/VaniApplyDemo": "#!/bin/bash\nread -r _\n",
	} {
		p := filepath.Join(d.dir, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	d.write("tool.go", "")
	d.write("inputs", d.dir+"/tool.go\n")
	d.age("tool.go", time.Hour)
	d.age("go.work", time.Hour)
	d.age("macos", 3*time.Hour)
	d.age("build/demo/Vani Apply Demo.app/Contents/MacOS/VaniApplyDemo", 2*time.Hour)
	d.age("root/control.sock", time.Hour)
	d.write("next", d.app())
	return d
}

func (d *demoSh) write(name, text string) {
	d.t.Helper()
	if err := os.WriteFile(filepath.Join(d.dir, name), []byte(text), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

// age sets the times of everything at name.
func (d *demoSh) age(name string, by time.Duration) {
	d.t.Helper()
	at := time.Now().Add(-by)
	if err := filepath.WalkDir(filepath.Join(d.dir, name), func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, at, at)
	}); err != nil {
		d.t.Fatal(err)
	}
}

// app starts the stand-in bundle's program and returns its pid.
func (d *demoSh) app() string {
	d.t.Helper()
	cmd := exec.Command(filepath.Join(d.dir, "build/demo/Vani Apply Demo.app/Contents/MacOS/VaniApplyDemo"))
	in, err := cmd.StdinPipe()
	if err != nil {
		d.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { _ = in.Close(); _ = cmd.Wait() })
	return strconv.Itoa(cmd.Process.Pid)
}

// run gives what the stand-ins were asked, their status questions left out.
func (d *demoSh) run(args ...string) (log []string, out string, code int) {
	d.t.Helper()
	d.write("log", "")
	cmd := exec.CommandContext(d.t.Context(), "/bin/bash", append([]string{filepath.Join(d.dir, "scripts/demo.sh")}, args...)...)
	cmd.Env = []string{"PATH=" + filepath.Join(d.dir, "bin") + ":/usr/bin:/bin", "DEMOSH=" + d.dir}
	raw, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		d.t.Fatal(err)
	}
	asked, err := os.ReadFile(filepath.Join(d.dir, "log"))
	if err != nil {
		d.t.Fatal(err)
	}
	for line := range strings.Lines(string(asked)) {
		if line = strings.TrimSpace(line); !strings.HasPrefix(line, "vani-demo status") {
			log = append(log, line)
		}
	}
	return log, string(raw), cmd.ProcessState.ExitCode()
}

func has(log []string, prefix string) bool {
	return slices.ContainsFunc(log, func(s string) bool { return strings.HasPrefix(s, prefix) })
}

func TestDemoShForwards(t *testing.T) {
	d := newDemoSh(t)
	for line, want := range map[string]string{
		"record status":                "vani-demo record status",
		"record stop":                  "vani-demo record stop",
		"record start x --fps 60":      "vani-demo record start x --fps 60",
		"record --json status":         "vani-demo record --json status",
		"record status --root D":       "vani-demo record --root D status",
		"tour -h":                      "vani-demo tour -h",
		"record x --help":              "vani-demo record -h",
		"tour --labs --print --root=D": "vani-demo tour --root D --labs --print --record tour-labs",
		"record x --dry-run":           "vani-demo play --record x --dry-run x",
		"show jobs --root D --job k":   "vani-demo show --root D jobs --job k",
		"caption --root D -- --root":   "vani-demo caption --root D -- --root",
		"scenarios list --json":        "vani-demo scenarios list --json",
	} {
		log, out, code := d.run(strings.Fields(line)...)
		if code != 0 || len(log) == 0 || log[len(log)-1] != want {
			t.Errorf("demo.sh %s: exit %d, asked %q, want %q\n%s", line, code, log, want, out)
		}
		if has(log, "vani-demo launch") || has(log, "bundle") {
			t.Errorf("demo.sh %s started the app: %q", line, log)
		}
	}
	// What vani-demo refuses is refused before the app is built or started.
	for _, line := range []string{"record nope", "record nope --speed 2"} {
		if log, out, code := d.run(strings.Fields(line)...); code != 2 || has(log, "vani-demo launch") || !strings.Contains(out, "no such scenario") {
			t.Errorf("demo.sh %s: exit %d, asked %q: %s", line, code, log, out)
		}
	}
	for _, line := range []string{"record", "record-all x", "snap-all x", "up --nope", "record x --name", "x --root"} {
		if log, _, code := d.run(strings.Fields(line)...); code == 0 || has(log, "vani-demo launch") {
			t.Errorf("demo.sh %s: exit %d, asked %q", line, code, log)
		}
	}
	log, out, code := d.run("record", "x", "--root", "D", "--name", "n", "--json")
	if code != 0 || log[len(log)-1] != "vani-demo play --root D --record n x --json" || !has(log, "vani-demo launch") {
		t.Errorf("record: exit %d, asked %q\n%s", code, log, out)
	}
}

// A Go build can wait in line for a long time on a busy Mac, so a recording asks for
// one only when what the tools are built from has changed.
func TestDemoShBuildsGoOnlyWhenItChanged(t *testing.T) {
	d := newDemoSh(t)
	built := func(what string, want bool, args ...string) {
		t.Helper()
		log, out, code := d.run(args...)
		if code != 0 || has(log, "go build") != want {
			t.Errorf("%s: exit %d, built %v, want %v\n%s", what, code, !want, want, out)
		}
	}
	list := []string{"scenarios", "list"}
	built("first use", true, list...)
	built("nothing changed", false, list...)
	built("record, nothing changed", false, "record", "x")
	built("build is asked for", true, "build")
	d.age("tool.go", -time.Minute)
	built("a file is newer", true, list...)
	d.age("tool.go", time.Hour)
	d.write("other.go", "")
	d.age("other.go", 2*time.Hour)
	d.write("inputs", d.dir+"/other.go\n"+d.dir+"/tool.go\n")
	built("an old file joined", true, list...)
	built("nothing changed again", false, list...)
	if err := os.Remove(filepath.Join(d.dir, "other.go")); err != nil {
		t.Fatal(err)
	}
	built("a file is gone", true, list...)
	d.write("inputs", "")
	built("no files are listed", true, list...)
	if err := os.Remove(filepath.Join(d.dir, "build/demo/vani")); err != nil {
		t.Fatal(err)
	}
	built("a tool is gone", true, list...)
}

// An app from an older build is never filmed in silence.
func TestDemoShFilmsTheCurrentBuild(t *testing.T) {
	record := []string{"record", "x"}
	t.Run("current", func(t *testing.T) {
		d := newDemoSh(t)
		d.write("pid", d.app())
		if log, out, code := d.run(record...); code != 0 || has(log, "vani-demo quit") || has(log, "bundle") || !has(log, "vani-demo play --record x x") {
			t.Fatalf("exit %d, asked %q\n%s", code, log, out)
		}
	})
	for name, old := range map[string]func(*demoSh){
		"newer sources":   func(d *demoSh) { d.age("macos/Sources/a.swift", 0) },
		"rebuilt since":   func(d *demoSh) { d.age("root/control.sock", 150*time.Minute) },
		"another build's": func(d *demoSh) { d.write("pid", strconv.Itoa(os.Getpid())) },
	} {
		t.Run(name+", someone else's", func(t *testing.T) {
			for _, cmd := range [][]string{record, {"tour"}, {"snap-all"}, {"record-all"}} {
				d := newDemoSh(t)
				d.write("pid", d.app())
				old(d)
				log, out, code := d.run(cmd...)
				if code == 0 || has(log, "vani-demo quit") || has(log, "vani-demo launch") || !strings.Contains(out, "did not start it") {
					t.Fatalf("%v: exit %d, asked %q\n%s", cmd, code, log, out)
				}
			}
		})
	}
	t.Run("its own", func(t *testing.T) {
		d := newDemoSh(t)
		if log, out, code := d.run("up"); code != 0 || !has(log, "vani-demo launch") {
			t.Fatalf("up: exit %d, asked %q\n%s", code, log, out)
		}
		d.age("root/control.sock", time.Hour)
		d.age("macos/Sources/a.swift", 0)
		d.write("next", d.app())
		log, out, code := d.run(record...)
		quit, built, up := slices.IndexFunc(log, func(s string) bool { return strings.HasPrefix(s, "vani-demo quit") }), slices.Index(log, "bundle"),
			slices.IndexFunc(log, func(s string) bool { return strings.HasPrefix(s, "vani-demo launch") })
		if code != 0 || quit < 0 || built < quit || up < built {
			t.Fatalf("exit %d, asked %q\n%s", code, log, out)
		}
	})
}
