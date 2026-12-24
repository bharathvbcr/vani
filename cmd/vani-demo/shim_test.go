package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// appCommands is every command line the Mac app starts vani with (the
// VaniProcess and DraftRunner callers and the residents in
// macos/Sources/VaniApplyKit), and how a demo answers it.
var appCommands = map[string]routeKind{
	"status --json":                                       routeLocal,
	"version --json":                                      routeLocal,
	"runs failures --json":                                routeLocal,
	"support bundle --json --out x.zip":                   routeLocal,
	"support bundle --diagnostic-stdin --json":            routeLocal,
	"config motivation":                                   routeLocal,
	"config motivation --set":                             routeLocal,
	"config target-summary --set":                         routeLocal,
	"config target-summary --set-words":                   routeLocal,
	"config exclude --set --revision r":                   routeLocal,
	"config models":                                       routeLocal,
	"config models --set --llm anthropic --model m":       routeLocal,
	"config models --add-provider p --base-url https://x": routeLocal,
	"config models --remove-provider p":                   routeLocal,
	"config models --catalog anthropic":                   routeScripted,
	"labels --json":                                       routeLocal,
	"watchlist list --json":                               routeLocal,
	"watchlist add --json --ats gh --token t --company c": routeLocal,
	"watchlist remove --json --ats gh --token t":          routeLocal,
	"impressions log --json --surface jobs --slate s":     routeLocal,
	"audit --json --blind --soft-overlays":                routeLocal,
	"audit answer --json --shown --key=k --verdict=yes":   routeLocal,
	"jobs list --json --view new --limit 5":               routeLocal,
	"jobs stats --json":                                   routeLocal,
	"jobs show --json k":                                  routeLocal,
	"jobs gaps --json":                                    routeLocal,
	"jobs export --json --view new":                       routeLocal,
	"jobs find --json --url u":                            routeLocal,
	"jobs mark --json k":                                  routeLocal,
	"jobs note --json k":                                  routeLocal,
	"jobs serve":                                          routeLocal,
	"jobs retriage --json --dry-run k":                    routeLocal,
	"jobs retriage --json --clear k":                      routeLocal,
	"jobs retriage --json k":                              routeScripted,
	"jobs retriage --json --dry-run=false k":              routeScripted,
	"jobs retriage --json --batch --dry-run k":            routeLocal,
	"jobs retriage --json --batch --skip-read k":          routeScripted,
	"jobs resume build --json --dry-run k":                routeScripted,
	"jobs resume build --json k":                          routeScripted,
	"jobs resume diff --json k v1 v2":                     routeLocal,
	"jobs resume current --json k v1":                     routeLocal,
	"jobs resume coverage --json k":                       routeScripted,
	"jobs resume gaps --json --dry-run k":                 routeScripted,
	"jobs resume render --json --fit k":                   routeScripted,
	"jobs resume show --json --no-check k":                routeLocal,
	"jobs resume show --json k":                           routeScripted,
	"jobs resume use --json k v1":                         routeScripted,
	"jobs resume revalidate --json k v1":                  routeScripted,
	"jobs cover build --json k":                           routeScripted,
	"jobs cover use --json k":                             routeLocal,
	"jobs ingest --json":                                  routeScripted,
	"doctor --json --dry-run":                             routeLocal,
	"doctor --last --json":                                routeLocal,
	"doctor --json --budget-usd 1.00":                     routeScripted,
	"run-once --advance 5":                                routeScripted,
	"run-request --json":                                  routeScripted,
	"draft":                                               routeScripted,
	"suggest":                                             routeScripted,
	"contacts":                                            routeScripted,
	"answers similar":                                     routeScripted,
	"answers serve --timeout 20s":                         routeScripted,
	"data export --json --out x":                          routeLocal,
	"track list":                                          routeLocal,
	"semantic status":                                     routeLocal,
}

var refusedCommands = []string{
	"", "daemon", "onboard", "source verify hm", "logos refresh", "watchlist discover", "data wipe --yes", "data wipe", "data wipe --dry-run --yes",
	"data export --out x --include-secrets", "data export --out x -include-secrets=true", "autofill issues", "mcp call x", "launchd plist", "jobs", "jobs resume", "jobs nope", "prefilter", "init",
	"config", "config path", "--reset", "; rm -rf /",
}

func TestShimRoutes(t *testing.T) {
	for line, want := range appCommands {
		r, _, err := pickRoute(strings.Fields(line))
		if err != nil || r.kind != want {
			t.Errorf("vani %s: route %v, %v; want %v", line, r.kind, err, want)
		}
	}
	for _, line := range refusedCommands {
		if r, _, err := pickRoute(strings.Fields(line)); err == nil {
			t.Errorf("vani %s: not refused (%s)", line, r.path)
		}
	}
	for _, r := range shimRoutes() {
		if (r.kind == routeScripted) != (r.script != nil) || r.kind != routeScripted && r.why == "" {
			t.Errorf("route %q is not whole", r.path)
		}
	}
}

// TestLocalRoutesAreWholeCommands holds the passthrough list to the one that was
// read against vani's code. A command added to it is read first, then added here.
func TestLocalRoutesAreWholeCommands(t *testing.T) {
	want := strings.Split("audit,audit answer,config check,config exclude,config models,config motivation,config target-summary,data export,data wipe,doctor,impressions log,"+
		"jobs cover use,jobs export,jobs find,jobs gaps,jobs list,jobs mark,jobs note,jobs resume current,jobs resume diff,jobs resume show,jobs retriage,jobs serve,jobs show,jobs stats,"+
		"labels,runs failures,runs list,runs show,semantic status,status,support bundle,track,version,watchlist add,watchlist domain,watchlist list,watchlist remove", ",")
	var got []string
	for _, r := range shimRoutes() {
		if r.kind == routeLocal {
			got = append(got, r.path)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("passthrough = %q", got)
	}
}

func TestShimEnvironmentIsItsOwn(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-not-for-you")
	t.Setenv("VANI_CONFIG", "/owner/config.json")
	l := layout{"/tmp/x"}
	env := strings.Join(shimEnv(l), "\n")
	for _, bad := range []string{"sk-not", "/owner/", os.Getenv("HOME") + "\n"} {
		if strings.Contains(env, bad) {
			t.Errorf("the environment has %q", bad)
		}
	}
	for _, want := range []string{"VANI_NO_KEYCHAIN=1", "VANI_CONFIG=" + l.config(), "VANI_STATE_DIR=" + l.state(), "HOME=" + l.home()} {
		if !strings.Contains(env, want) {
			t.Errorf("the environment lacks %s", want)
		}
	}
}

func TestShimRefusesOutsideARoot(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(dir, "bin", "vani"+exeSuffix())
	if err := copyProgram(self, shim); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(shim, "status", "--json").Output()
	if err == nil || !bytes.Contains(out, []byte(`"error"`)) {
		t.Fatalf("a shim with no root answered: %v %s", err, out)
	}
}

func seededRoot(t *testing.T) layout {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the shim runs vani in the macOS sandbox")
	}
	vani := realVani(t)
	root := filepath.Join(shortDir(t), "r")
	if code, _, out := runTool(t, t.Context(), "setup", "--vani", vani, "--root", root); code != exitOK {
		t.Fatalf("setup: %s", out)
	}
	return layout{root}
}

// ask runs the installed shim as the app does.
func ask(t *testing.T, l layout, stdin string, args ...string) map[string]any {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), l.shim(), args...)
	cmd.Env = append(os.Environ(), "VANI_DEMO_FAST=1")
	cmd.Stdin = strings.NewReader(stdin)
	var errw bytes.Buffer
	cmd.Stderr = &errw
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("vani %v: %v: %s%s", args, err, out, errw.Bytes())
	}
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	var v map[string]any
	if err := json.Unmarshal(lines[len(lines)-1], &v); err != nil && len(out) > 0 {
		t.Fatalf("vani %v: %v: %.300s", args, err, out)
	}
	return v
}

func at(v any, path ...any) any {
	for _, p := range path {
		switch p := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[p]
		case int:
			a, _ := v.([]any)
			if p >= len(a) {
				return nil
			}
			v = a[p]
		}
	}
	return v
}

// TestScriptedWorkShowsUp checks the promise of the scripted commands: what they
// say they did is what the real vani then reads.
func TestScriptedWorkShowsUp(t *testing.T) {
	l := seededRoot(t)
	const key = "gh:demo-osprelle:900004"
	t.Run("resume", func(t *testing.T) {
		if got := ask(t, l, "", "jobs", "resume", "build", "--json", key); at(got, "version") != 1.0 || at(got, "current") != true {
			t.Fatalf("build = %v", got)
		}
		edit := `{"sections":[{"title":"Summary","bullets":["sum-systems"]},{"title":"Experience","entries":[{"entry":"exp-marrowgate","bullets":["mg-deploy"]}]}]}`
		if got := ask(t, l, edit, "jobs", "resume", "render", "--json", "--fit", "--from", "v1", key); at(got, "version") != 2.0 || at(got, "parent") != 1.0 {
			t.Fatalf("render = %v", got)
		}
		if got := ask(t, l, "", "jobs", "resume", "build", "--json", "--from=v2", "--lock=Summary", "--instruction=Shorter", key); at(got, "selection", "sections", 0, "bullets", 0) != "sum-systems" {
			t.Fatalf("the locked section moved: %v", at(got, "selection", "sections", 0))
		}
		got := ask(t, l, "", "jobs", "resume", "show", "--json", key)
		if n := len(at(got, "versions").([]any)); n != 3 || at(got, "eligibility_checked") != true || at(got, "pool", "entries", 0, "id") != "exp-marrowgate" {
			t.Fatalf("show has %d versions: %v", n, got["pool"])
		}
		used := ask(t, l, "", "jobs", "resume", "use", "--json", key, "v3")
		if raw, err := os.ReadFile(at(used, "pdf_path").(string)); err != nil || !bytes.HasPrefix(raw, []byte("%PDF-")) {
			t.Fatalf("use = %v, %v", used, err)
		}
	})
	t.Run("retriage", func(t *testing.T) {
		const k = "gh:demo-pinemoss:900008"
		got := ask(t, l, "", "jobs", "retriage", "--json", k)
		if at(got, "after", "slots", "role_fit", "value") != "strong_fit" || at(got, "before", "slots", "role_fit", "value") != "partial_fit" {
			t.Fatalf("retriage = %v", got)
		}
		if at(ask(t, l, "", "jobs", "show", "--json", k), "manual_triage", "slots", "role_fit") != "strong_fit" {
			t.Fatal("jobs show does not have the new reading")
		}
		if sum := ask(t, l, "", "jobs", "retriage", "--json", "--batch", "--skip-read", k, key); at(sum, "summary", "kept") != 1.0 || at(sum, "summary", "skipped") != 1.0 {
			t.Fatalf("batch = %v", sum)
		}
	})
	t.Run("run", func(t *testing.T) {
		before := ask(t, l, "", "status", "--json")
		cmd := exec.CommandContext(t.Context(), l.shim(), "run-once", "--advance", "2")
		cmd.Env = []string{"VANI_DEMO_FAST=1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		after := ask(t, l, "", "status", "--json")
		if at(after, "last_run", "state") != "ok" || at(after, "last_run", "advance", "attempted") != 2.0 || at(after, "last_run", "options", "advance") != 2.0 {
			t.Fatalf("last_run = %v", at(after, "last_run"))
		}
		if a, b := at(after, "ledger", "total").(float64), at(before, "ledger", "total").(float64); a <= b {
			t.Fatalf("the run found nothing: %v then %v", b, a)
		}
		if _, err := os.Stat(filepath.Join(l.state(), "runs", "progress.json")); !os.IsNotExist(err) {
			t.Fatalf("progress is still there: %v", err)
		}
	})
	// Nothing on screen says a key or a program is missing: a demo needs neither.
	t.Run("models are set up", func(t *testing.T) {
		got := ask(t, l, "", "config", "models")
		for _, part := range []any{at(got, "decision", "readiness"), at(got, "llm", "readiness"), at(got, "autofill")} {
			m, _ := part.(map[string]any)
			if m["configured"] != true || m["ready"] != true || m["detail"] != nil {
				t.Errorf("a model is not set up: %v", part)
			}
		}
	})
	t.Run("chrome is installed", func(t *testing.T) {
		if st, err := os.Stat(filepath.Join(l.home(), "Library", "Application Support", "Google", "Chrome")); err != nil || !st.IsDir() {
			t.Fatalf("the Browsers pane has no Chrome to connect: %v", err)
		}
	})
	t.Run("doctor", func(t *testing.T) {
		got := ask(t, l, "", "doctor", "--json", "--budget-usd", "2.00")
		if at(got, "sent") != true || at(ask(t, l, "", "doctor", "--last", "--json"), "report") != got["report"] {
			t.Fatalf("doctor = %v", got["report"])
		}
	})
	t.Run("cover", func(t *testing.T) {
		if got := ask(t, l, "", "jobs", "cover", "build", "--json", key); at(got, "version") != 1.0 {
			t.Fatalf("cover = %v", got)
		}
		if got := ask(t, l, "", "jobs", "cover", "use", "--json", key); at(got, "pdf") != true {
			t.Fatalf("cover use = %v", got)
		}
	})
}

// A run shows its progress while it goes, and a stop leaves a cancelled run and
// no progress file.
func TestRunProgressAndStop(t *testing.T) {
	l := seededRoot(t)
	cmd := exec.Command(l.shim(), "run-once")
	cmd.Env = []string{}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	seen := false
	deadline := time.Now().Add(30 * time.Second)
	for !seen && time.Now().Before(deadline) {
		st := ask(t, l, "", "status", "--json")
		if at(st, "last_run", "state") == "running" && at(st, "last_run", "progress", "ok") == true && at(st, "last_run", "progress", "stage") == "listing" {
			seen = true
		}
	}
	// Only the child this test started.
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Error("a stopped run exited 0")
	}
	if !seen {
		t.Error("status never showed the run's progress")
	}
	st := ask(t, l, "", "status", "--json")
	if got := at(st, "last_run", "state"); got != "cancelled" {
		t.Errorf("state = %v", got)
	}
	if at(st, "last_run", "progress") != nil {
		t.Error("the stopped run still has progress")
	}
}

func scriptShim(in string, args ...string) (*shim, *bytes.Buffer) {
	var out bytes.Buffer
	return &shim{ctx: context.Background(), l: layout{"/nonexistent"}, args: args, in: strings.NewReader(in), out: &out, err: &bytes.Buffer{}, fast: true, now: time.Now}, &out
}

func TestScriptsRefuseBadInput(t *testing.T) {
	for name, tc := range map[string]struct {
		script func(*shim) error
		in     string
		args   []string
	}{
		"draft empty":     {scriptDraft, "", nil},
		"draft no text":   {scriptDraft, `{"question":" "}`, nil},
		"draft huge":      {scriptDraft, strings.Repeat(" ", maxShimInput+1), nil},
		"draft flag":      {scriptDraft, `{"question":"x"}`, []string{"--turbo"}},
		"suggest none":    {scriptSuggest, `{"fields":[]}`, nil},
		"contacts op":     {scriptContacts, `{"op":"wipe"}`, nil},
		"catalog unknown": {scriptModelCatalog, "", []string{"--catalog", "nope"}},
		"build no key":    {scriptResumeBuild, "", nil},
		"build lock":      {scriptResumeBuild, "", []string{"--lock", "Summary", "k"}},
		"use version":     {scriptResumeUse, "", []string{"k", "3"}},
		"run list-only":   {scriptRunOnce, "", []string{"--list-only", "--advance", "3"}},
		"run no config":   {scriptRunOnce, "", nil},
		"similar":         {scriptSimilar, "[]", nil},
	} {
		s, out := scriptShim(tc.in, tc.args...)
		err := tc.script(s)
		if err == nil {
			t.Errorf("%s: went through", name)
			continue
		}
		if code := s.finish(err); code != exitFailed || !strings.Contains(out.String(), `"error"`) {
			t.Errorf("%s: exit %d, reply %q", name, code, out)
		}
	}
	for _, edit := range []string{"", "{}", `{"sections":[{"title":"x","bullets":["nope"]}]}`, `{"sections":[{"title":"x","bullets":["mg-pg","mg-pg"]}]}`, `{"sections":[{"title":"x","entries":[{"entry":"nope","bullets":["mg-pg"]}]}]}`} {
		if _, err := parseSelection([]byte(edit)); err == nil {
			t.Errorf("edit %q passed", edit)
		}
	}
}

func TestAnswersServe(t *testing.T) {
	in := `{"id":"1","op":"hello"}` + "\n" + "nonsense\n" + `{"id":"3","op":"similar","params":{"texts":["Phone number","Your phone number"],"split":1}}` + "\n" + `{"id":"4","op":"fly"}` + "\n"
	s, out := scriptShim(in, "--timeout", "5s")
	if err := scriptAnswersServe(s); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 || !strings.Contains(lines[0], `"protocol":1`) || !strings.Contains(lines[1], `"ok":false`) || !strings.Contains(lines[2], `"tier":"likely"`) || !strings.Contains(lines[3], "E_UNKNOWN_OP") {
		t.Fatalf("%s", out)
	}
}
