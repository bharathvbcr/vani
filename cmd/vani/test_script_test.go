package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// scripts/test.sh is the one gate runner (and what release.sh calls). These tests run it with fake `bun` and
// `swift` on PATH and a private run directory, so nothing real is built or run. They pin the rules that keep a
// check that could not run from reading like one that passed: a skip is named in the summary (and fails under
// --strict), a failure is a non-zero exit, a failure that did not reproduce serially is said so, and a refused
// argument never runs anything.

const fakeBun = `#!/bin/sh
# FAKE_BUN: pass | flaky (fails under --parallel, passes serially) | fail
case "$FAKE_BUN" in
  pass) echo "Ran 3 tests across 1 files. [0.10s]"; exit 0 ;;
  flaky)
    case "$*" in
      *--parallel*) echo "test/x.test.ts:"; echo "(fail) a timing edge [6000.00ms]"; exit 1 ;;
      *) echo "Ran 3 tests across 1 files. [0.10s]"; exit 0 ;;
    esac ;;
  *) echo "test/x.test.ts:"; echo "(fail) a real failure"; exit 1 ;;
esac
`

const fakeSwift = `#!/bin/sh
# build and a parallel pass always succeed; FAKE_SWIFT_ARGS names a file each test call is appended to; the serial pass (--filter) prints FAKE_SWIFT_SKIPS skipped tests.
case "$1" in
  build) exit 0 ;;
esac
[ -n "$FAKE_SWIFT_ARGS" ] && echo "$*" >> "$FAKE_SWIFT_ARGS"
case "$*" in
  *--filter*)
    n=${FAKE_SWIFT_SKIPS:-0}
    i=0
    while [ "$i" -lt "$n" ]; do
      echo "/x/S.swift:1: -[A.B t$i] : Test skipped - no Go vani at /x/vani; build it to run the contract test"
      echo "Test Case '-[A.B t$i]' skipped (0.001 seconds)."
      i=$((i + 1))
    done
    echo "	 Executed 5 tests, with $n tests skipped and 0 failures (0 unexpected) in 0.1 (0.1) seconds"
    exit ${FAKE_SWIFT_SERIAL_RC:-0} ;;
esac
exit 0
`

func testScript(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("scripts/test.sh is a bash script")
	}
	p, err := filepath.Abs("../../scripts/test.sh")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// runTestScript runs the script with fake bun and swift first on PATH and returns its output, exit code
// and the run directory.
func runTestScript(t *testing.T, env []string, args ...string) (out string, code int, runs string) {
	t.Helper()
	bin := t.TempDir()
	for name, body := range map[string]string{"bun": fakeBun, "swift": fakeSwift} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runs = t.TempDir()
	cmd := exec.Command(testScript(t), args...)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "VANI_TEST_RUNS="+runs)
	cmd.Env = append(cmd.Env, env...)
	b, err := cmd.CombinedOutput()
	code = 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(b), code, runs
}

func TestTestScriptRefusesBadArguments(t *testing.T) {
	for _, args := range [][]string{
		{"--suite", "rust"},
		{"--suite"},
		{"--suite", "go,,swift,nope"},
		{"--wat"},
		{"--keep", "many"},
		{"--keep"},
	} {
		out, code, runs := runTestScript(t, []string{"FAKE_BUN=pass"}, args...)
		if code != 2 {
			t.Errorf("%v: exit %d, want 2:\n%s", args, code, out)
		}
		if entries, _ := os.ReadDir(runs); len(entries) != 0 {
			t.Errorf("%v: a refused argument still made a run directory: %v", args, entries)
		}
	}
}

func TestTestScriptStatusWithoutARunIsRefused(t *testing.T) {
	out, code, _ := runTestScript(t, nil, "status")
	if code != 2 || !strings.Contains(out, "no run yet") {
		t.Fatalf("status with no run: exit %d, out %q", code, out)
	}
}

func TestTestScriptBunPassFailAndFlake(t *testing.T) {
	out, code, _ := runTestScript(t, []string{"FAKE_BUN=pass"}, "--suite", "bun")
	if code != 0 || !strings.Contains(out, "pass (Ran 3 tests") {
		t.Errorf("pass: exit %d:\n%s", code, out)
	}

	out, code, _ = runTestScript(t, []string{"FAKE_BUN=fail"}, "--suite", "bun")
	if code != 1 || !strings.Contains(out, "FAIL") || strings.Contains(out, "bun   pass") {
		t.Errorf("a real failure must exit 1 and say FAIL: exit %d:\n%s", code, out)
	}

	// Fails under --parallel, passes serially: not hidden (the summary says it did not reproduce), not a FAIL.
	out, code, _ = runTestScript(t, []string{"FAKE_BUN=flaky"}, "--suite", "bun")
	if code != 0 || !strings.Contains(out, "did not reproduce serially") {
		t.Errorf("flaky: exit %d:\n%s", code, out)
	}
	// ... but a retry that turned red green is not a clean pass for --strict.
	out, code, _ = runTestScript(t, []string{"FAKE_BUN=flaky"}, "--suite", "bun", "--strict")
	if code != 1 || !strings.Contains(out, "strict: bun") {
		t.Errorf("--strict must fail a run that only passed on a serial re-run: exit %d:\n%s", code, out)
	}
}

func TestTestScriptSkippedSwiftTestsAreNamedAndStrictFails(t *testing.T) {
	// --ui: the window tests are run, so only the fake's three skips are in play.
	out, code, runs := runTestScript(t, []string{"FAKE_SWIFT_SKIPS=3"}, "--suite", "swift", "--ui")
	if code != 0 {
		t.Fatalf("skips without --strict: exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, "3 tests SKIPPED") || strings.Contains(out, "swift  pass (") || strings.Contains(out, "NOT RUN") {
		t.Errorf("a skip must not read as a plain pass (and --ui leaves nothing NOT RUN):\n%s", out)
	}
	if !strings.Contains(out, "no Go vani at /x/vani") {
		t.Errorf("the skip reason is missing from the summary:\n%s", out)
	}
	latest, err := filepath.EvalSymlinks(filepath.Join(runs, "latest"))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(latest, "swift.skipped")); err != nil || strings.TrimSpace(string(b)) != "3" {
		t.Errorf("swift.skipped = %q, %v; release.sh reads this", b, err)
	}

	out, code, _ = runTestScript(t, []string{"FAKE_SWIFT_SKIPS=3"}, "--suite", "swift", "--ui", "--strict")
	if code != 1 || !strings.Contains(out, "strict") {
		t.Errorf("--strict with skips: exit %d:\n%s", code, out)
	}

	out, code, _ = runTestScript(t, []string{"FAKE_SWIFT_SKIPS=0"}, "--suite", "swift", "--ui", "--strict")
	if code != 0 || !strings.Contains(out, "swift  pass (") {
		t.Errorf("no skips under --strict: exit %d:\n%s", code, out)
	}
}

// Without --ui the window tests (they launch a host macOS makes the active app) are never run, and the summary
// says so instead of reading as a pass; the serial pass must not have been asked for them.
func TestTestScriptUITestsAreNotRunByDefault(t *testing.T) {
	out, code, runs := runTestScript(t, []string{"FAKE_SWIFT_SKIPS=0"}, "--suite", "swift")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, "UI tests NOT RUN") || !strings.Contains(out, "--ui") || strings.Contains(out, "swift  pass (") {
		t.Errorf("not running the UI tests must not read as a pass:\n%s", out)
	}
	latest, err := filepath.EvalSymlinks(filepath.Join(runs, "latest"))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(latest, "swift.skipped")); err != nil || strings.TrimSpace(string(b)) == "0" || strings.TrimSpace(string(b)) == "" {
		t.Errorf("swift.skipped = %q, %v; NOT RUN tests count as skipped for release.sh and --strict", b, err)
	}
	_, code, _ = runTestScript(t, []string{"FAKE_SWIFT_SKIPS=0"}, "--suite", "swift", "--strict")
	if code != 1 {
		t.Errorf("--strict must fail a run that did not run the UI tests, exit %d", code)
	}
}

// A class that can skip but runs in the parallel pass would report its skip as a pass, so every XCTSkip-throwing
// test class must be derived, including one that inherits from a shared base (ResumeStudioViewsTests: StudioFakeCase),
// and the window classes (opt-in with --ui) must not be.
func TestTestScriptDerivesEverySkipCapableClass(t *testing.T) {
	out, code, _ := runTestScript(t, nil, "--print-skip-classes")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got := map[string]bool{}
	for _, c := range strings.Split(strings.TrimSpace(out), "|") {
		got[c] = true
	}
	// Every class declared in a Swift test file that throws XCTSkip, read independently of the script.
	var want []string
	classRe := regexp.MustCompile(`class ([A-Za-z0-9_]+) *: *[A-Za-z0-9_]+`)
	window := map[string]bool{"JobsGapsPanelTests": true, "JobsControlsTests": true, "JobsBackToTopTests": true, "JobsTabInvisibleTests": true, "AccessibilityRegressionTests": true, "JobsTabHost": true, "ResumeStudioHost": true}
	_ = filepath.WalkDir("../../macos/Tests", func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".swift") {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil || !strings.Contains(string(b), "XCTSkip") {
			return nil
		}
		for _, m := range classRe.FindAllStringSubmatch(string(b), -1) {
			if !window[m[1]] {
				want = append(want, m[1])
			}
		}
		return nil
	})
	if len(want) < 10 {
		t.Fatalf("found only %d skip-capable classes in macos/Tests: the check did not run", len(want))
	}
	for _, c := range want {
		if !got[c] {
			t.Errorf("%s throws XCTSkip but is not in the serial pass; a skip there would read as a pass", c)
		}
	}
	for c := range window {
		if got[c] {
			t.Errorf("window class %s must stay out of the default run (it launches the UI host)", c)
		}
	}
	if !got["ResumeStudioViewsTests"] {
		t.Error("ResumeStudioViewsTests (a StudioFakeCase subclass with two XCTSkips) is missing")
	}
}

// A class that drives the Jobs tab through JobsTabSession launches the JobsTabHost window process, and one that
// drives Resume Studio through ResumeStudioSession launches ResumeStudioHost; macOS makes either the active app.
// Such a class must be named in WINDOW_TESTS, or a default run (no --ui) runs it in the parallel pass and takes
// the keyboard on the owner's screen. The host entry points themselves (an XCTestCase that runs
// NSApplication.shared.run()) are listed too, so a default run neither reports their environment skip nor starts
// them. Read independently of the script: every test class in a Swift file that constructs either session, and
// every class in a file that runs an NSApplication.
func TestTestScriptWindowTestsCoverEveryJobsTabSessionClass(t *testing.T) {
	script, err := os.ReadFile(testScript(t))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^WINDOW_TESTS='([^']*)'`).FindSubmatch(script)
	if m == nil {
		t.Fatal("scripts/test.sh has no WINDOW_TESTS='...' line")
	}
	listed := map[string]bool{}
	for _, c := range strings.Split(string(m[1]), "|") {
		listed[c] = true
	}
	classRe := regexp.MustCompile(`class ([A-Za-z0-9_]+) *: *XCTestCase`)
	found := map[string]int{}
	walkErr := filepath.WalkDir("../../macos/Tests", func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".swift") {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		src := string(b)
		for _, kind := range []string{"JobsTabSession(", "ResumeStudioSession(", "NSApplication.shared.run()"} {
			if !strings.Contains(src, kind) {
				continue
			}
			for _, c := range classRe.FindAllStringSubmatch(src, -1) {
				found[kind]++
				if !listed[c[1]] {
					t.Errorf("%s (%s) uses %s, so it drives or is a window host, but is not in WINDOW_TESTS: a default run would launch the host and take focus", c[1], filepath.Base(p), kind)
				}
			}
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walking macos/Tests: %v", walkErr)
	}
	if found["JobsTabSession("] < 4 {
		t.Fatalf("found only %d JobsTabSession test classes in macos/Tests: the check did not run", found["JobsTabSession("])
	}
	if found["ResumeStudioSession("] < 1 {
		t.Fatalf("found no ResumeStudioSession test class in macos/Tests: the check did not run")
	}
	if found["NSApplication.shared.run()"] < 2 {
		t.Fatalf("found only %d window host classes (JobsTabHost, ResumeStudioHost) in macos/Tests: the check did not run", found["NSApplication.shared.run()"])
	}
}

// The class list also names helper classes, one as short as V. As a bare pattern that matched every
// VaniApplyUITests test, so a default run launched the window tests it reports as not run.
func TestTestScriptMatchesWholeSwiftClassNames(t *testing.T) {
	args := filepath.Join(t.TempDir(), "args")
	if out, code, _ := runTestScript(t, []string{"FAKE_SWIFT_ARGS=" + args}, "--suite", "swift"); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	b, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--skip", "--filter"} {
		m := regexp.MustCompile("(?m) " + flag + " (\\S+)$").FindStringSubmatch(string(b))
		if m == nil {
			t.Fatalf("no %s pattern in:\n%s", flag, b)
		}
		re := regexp.MustCompile(m[1])
		if !re.MatchString("VaniApplyUITests.DemoRecorderTests/testX") {
			t.Errorf("%s %s misses a class it lists", flag, m[1])
		}
		if re.MatchString("VaniApplyUITests.FeedbackCoordinatorTests/testX") {
			t.Errorf("%s %s matches a class it does not list", flag, m[1])
		}
		if got := re.MatchString("VaniApplyUITests.JobsTabInvisibleTests/testX"); got != (flag == "--skip") {
			t.Errorf("%s %s matches a window test: %v", flag, m[1], got)
		}
	}
}

func TestTestScriptSwiftSerialFailureFails(t *testing.T) {
	out, code, _ := runTestScript(t, []string{"FAKE_SWIFT_SERIAL_RC=1"}, "--suite", "swift")
	if code != 1 || !strings.Contains(out, "FAIL (parallel rc=0, serial rc=1") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

// fakeGoForGate stands in for go in the go suite: one root package, one cmd/vani test, and a nested-module
// test run that fails when FAKE_GO_NESTED_FAIL names the module directory's last element. FAKE_GO_ARGS names a
// file each call's arguments are appended to.
const fakeGoForGate = `#!/bin/sh
dir=.
[ "$1" = -C ] && { dir=$2; shift 2; }
[ -n "$FAKE_GO_ARGS" ] && echo "$*" >> "$FAKE_GO_ARGS"
case "$1 $2" in
  "vet ./...")
    if [ "$GOOS" = windows ] && [ -n "$FAKE_GO_WINVET_FAIL" ] && [ "$(basename "$dir")" = "$FAKE_GO_WINVET_FAIL" -o "$FAKE_GO_WINVET_FAIL" = root -a "$(basename "$dir")" != decide -a "$(basename "$dir")" != rkb ]; then
      echo "vet: pkg/x_test.go:7:3: undefined: syscall.Kill"; exit 1
    fi
    echo "ok  	example.invalid/$(basename "$dir")	vet GOOS=$GOOS" ;;
  "list -m") echo "${FAKE_GO_DECIDE_DIR:-$dir/decide}" ;;
  "list ./...") echo "example.invalid/vani/pkg"; echo "example.invalid/vani/cmd/vani" ;;
  "test -list") echo "TestOne" ;;
  *)
    case "$*" in
      *"-run ^(TestOne)\$"*) echo "--- PASS: TestOne (0.00s)" ;;
      *./...*)
        if [ -n "$FAKE_GO_NESTED_FAIL" ] && [ "$(basename "$dir")" = "$FAKE_GO_NESTED_FAIL" ]; then
          echo "--- FAIL: TestNested (0.00s)"; echo "FAIL"; exit 1
        fi
        echo "ok  	example.invalid/$(basename "$dir")	0.01s GOWORK=$GOWORK" ;;
      *) echo "ok  	example.invalid/vani/pkg	0.01s" ;;
    esac ;;
esac
exit 0
`

// runGoGate runs `test.sh --suite go` with the fake go first on PATH and returns the output, exit code and
// the go suite's log.
func runGoGate(t *testing.T, env ...string) (string, int, string) {
	t.Helper()
	return runGoGateArgs(t, nil, env...)
}

// runGoGateArgs is runGoGate with more script arguments.
func runGoGateArgs(t *testing.T, args []string, env ...string) (string, int, string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(fakeGoForGate), 0o755); err != nil {
		t.Fatal(err)
	}
	runs := t.TempDir()
	cmd := exec.Command(testScript(t), append([]string{"--suite", "go"}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "VANI_TEST_RUNS="+runs)
	cmd.Env = append(cmd.Env, env...)
	b, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(filepath.Join(runs, "latest", "go.log"))
	return string(b), code, string(log)
}

// The nested modules (decide, rkb) are outside the root module's ./..., so the go suite tests each on its
// own, without the workspace. A nested module that is missing or fails must fail the suite, never pass it.
func TestTestScriptGoSuiteNestedModules(t *testing.T) {
	out, code, log := runGoGate(t, "VANI_TEST_GO_NESTED=decide rkb")
	if code != 0 || !strings.Contains(out, "pass (") {
		t.Fatalf("all green: exit %d:\n%s\n%s", code, out, log)
	}
	for _, m := range []string{"decide", "rkb"} {
		if !strings.Contains(log, "example.invalid/"+m+"\t0.01s GOWORK=off") {
			t.Errorf("nested module %s not tested outside the workspace; go.log:\n%s", m, log)
		}
	}

	out, code, log = runGoGate(t, "VANI_TEST_GO_NESTED=decide no-such-module")
	if code != 1 || !strings.Contains(out, "nested modules rc=1") || !strings.Contains(log, "no-such-module: no go.mod") {
		t.Fatalf("a missing nested module must fail the suite: exit %d:\n%s\n%s", code, out, log)
	}

	out, code, _ = runGoGate(t, "VANI_TEST_GO_NESTED=decide rkb", "FAKE_GO_NESTED_FAIL=rkb")
	if code != 1 || !strings.Contains(out, "nested modules rc=1") {
		t.Fatalf("a failing nested module must fail the suite: exit %d:\n%s", code, out)
	}
}

// Every test process of the go suite has a limit, so a hang ends. A race run's is longer: on GitHub's runner a
// cmd/vani shard under the race detector takes more than the plain run's 15 minutes.
func TestTestScriptGoSuiteTimeLimits(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		limit string
	}{
		{nil, "-timeout 15m "},
		{[]string{"--race"}, "-timeout 30m "},
	} {
		calls := filepath.Join(t.TempDir(), "calls")
		out, code, log := runGoGateArgs(t, tc.args, "VANI_TEST_GO_NESTED=decide rkb", "FAKE_GO_ARGS="+calls)
		if code != 0 {
			t.Fatalf("%v: exit %d:\n%s\n%s", tc.args, code, out, log)
		}
		b, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		runs := 0
		for line := range strings.Lines(string(b)) {
			if !strings.HasPrefix(line, "test ") || strings.HasPrefix(line, "test -list") {
				continue
			}
			runs++
			if !strings.Contains(line, tc.limit) || strings.Contains(line, " -race") != (tc.args != nil) {
				t.Errorf("%v: want %q in: go %s", tc.args, tc.limit, line)
			}
		}
		// the other packages, one cmd/vani shard (the fake lists one test), decide and rkb
		if runs != 4 {
			t.Errorf("%v: %d test runs recorded, want 4:\n%s", tc.args, runs, b)
		}
	}
}

// The go suite also vets the root module and each nested module for windows/amd64, so a test file that uses a
// unix-only syscall without a build constraint fails the suite (with the compiler's message in go.log) instead
// of passing here and breaking the Windows build.
func TestTestScriptGoSuiteVetsForWindows(t *testing.T) {
	out, code, log := runGoGate(t, "VANI_TEST_GO_NESTED=decide rkb")
	if code != 0 {
		t.Fatalf("all green: exit %d:\n%s\n%s", code, out, log)
	}
	// the fake go names the directory it vetted: the repo root's name varies, the nested modules' do not
	if n := strings.Count(log, "\tvet GOOS=windows"); n != 3 {
		t.Errorf("want the root, decide and rkb vetted for windows (3 runs), got %d; go.log:\n%s", n, log)
	}
	for _, m := range []string{"decide", "rkb"} {
		if !strings.Contains(log, "example.invalid/"+m+"\tvet GOOS=windows") {
			t.Errorf("nested module %s not vetted for windows; go.log:\n%s", m, log)
		}
	}
	for _, failing := range []string{"root", "decide", "rkb"} {
		out, code, log = runGoGate(t, "VANI_TEST_GO_NESTED=decide rkb", "FAKE_GO_WINVET_FAIL="+failing)
		if code != 1 || !strings.Contains(out, "windows vet rc=1") || !strings.Contains(log, "undefined: syscall.Kill") {
			t.Fatalf("a windows vet failure in %s must fail the suite: exit %d:\n%s\n%s", failing, code, out, log)
		}
	}
}

// A go.work that still uses an outside decide checkout would test the root module against that copy; the
// go suite refuses before running anything.
func TestTestScriptGoSuiteRefusesOutsideDecide(t *testing.T) {
	out, code, log := runGoGate(t, "VANI_TEST_GO_NESTED=decide rkb", "FAKE_GO_DECIDE_DIR=/")
	if code != 1 || !strings.Contains(out, "decide resolves outside this repo") ||
		!strings.Contains(log, "decide resolves to /, not") || strings.Contains(log, "example.invalid/vani/pkg") {
		t.Fatalf("an outside decide must fail the go suite before testing: exit %d:\n%s\n%s", code, out, log)
	}
}

func TestTestScriptKeepsOnlyTheNewestRuns(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "bun"), []byte(fakeBun), 0o755); err != nil {
		t.Fatal(err)
	}
	runs := t.TempDir()
	for i := 0; i < 4; i++ {
		cmd := exec.Command(testScript(t), "--suite", "bun", "--keep", "2")
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "VANI_TEST_RUNS="+runs, "FAKE_BUN=pass")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("run %d: %v\n%s", i, err, b)
		}
	}
	// The new run's directory is made first, then everything past the newest --keep is removed.
	dirs, _ := filepath.Glob(filepath.Join(runs, "2*"))
	if len(dirs) != 2 {
		t.Errorf("%d run directories kept after 4 runs with --keep 2, want 2: %v", len(dirs), dirs)
	}
	if _, err := os.Stat(filepath.Join(runs, "latest", "exit")); err != nil {
		t.Errorf("latest must point at a finished run (exit file): %v", err)
	}
}
