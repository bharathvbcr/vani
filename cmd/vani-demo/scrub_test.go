package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestScrub(t *testing.T) {
	s := scrubber{pairs: []scrubPair{{"/Users/anna/Caches/VaniDemo/r", shownRoot}, {"/Users/anna", "~"}}}
	for in, want := range map[string]string{
		"open /Users/anna/Caches/VaniDemo/r/state/x: no": "open ~/Vani Demo/state/x: no",
		"/Users/anna/Caches/VaniDemo/r.":                 "~/Vani Demo.",
		"/Users/anna/Caches/VaniDemo/r2/x":               "~/Caches/VaniDemo/r2/x",
		"/Users/anna/Caches/VaniDemo/r.old/x":            "~/Caches/VaniDemo/r.old/x",
		"/Users/annabel/x and /Users/anna":               "/Users/annabel/x and ~",
		"/Users/anna/a:/Users/anna/b":                    "~/a:~/b",
		"":                                               "",
	} {
		if got := s.text(in); got != want {
			t.Errorf("text(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		// Only the strings change: spacing, numbers, order and escapes stay.
		`{ "n": 1.50, "error": "in /Users/anna/Caches/VaniDemo/r/x\n<b>", "z":[ "/Users/anna" ,1e3] }`: `{ "n": 1.50, "error": "in ~/Vani Demo/x\n<b>", "z":[ "~" ,1e3] }`,
		// A file the app opens keeps its path, and a sentence under that name does not.
		`{"log":"/Users/anna/Caches/VaniDemo/r/a.log","path":"no /Users/anna/Caches/VaniDemo/r/a","log2":"/Users/anna/Caches/VaniDemo/r/a.log"}`: `{"log":"/Users/anna/Caches/VaniDemo/r/a.log","path":"no ~/Vani Demo/a","log2":"~/Vani Demo/a.log"}`,
		`{"path":"/Users/anna/secret"}`:              `{"path":"~/secret"}`,
		`{"a":{"path":1},"b":"/Users/anna"}`:         `{"a":{"path":1},"b":"~"}`,
		`{"path":["/Users/anna/Caches/VaniDemo/r"]}`: `{"path":["/Users/anna/Caches/VaniDemo/r"]}`,
		"{\"a\":1}\n{\"b\":\"/Users/anna\"}\n":       "{\"a\":1}\n{\"b\":\"~\"}\n",
		`{"a":"/Users/anna`:                          `{"a":"~`, // not JSON: text
		"vani: /Users/anna/x\n":                      "vani: ~/x\n",
	} {
		if got := string(s.reply([]byte(in))); got != want {
			t.Errorf("reply(%s)\n got %s\nwant %s", in, got, want)
		}
	}
	w := &lineWriter{w: s.writer(new(bytes.Buffer))}
	out := new(bytes.Buffer)
	w.w = s.writer(out)
	for _, part := range []string{`{"a":"/Users/an`, "na/x\"}\n{\"b\"", ":2}"} {
		if _, err := w.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.flush(); err != nil || out.String() != "{\"a\":\"~/x\"}\n{\"b\":2}" {
		t.Fatalf("%q, %v", out, err)
	}
}

// texts calls f with every string of a reply and the member it is in.
func texts(raw []byte, f func(name, text string)) {
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	name := ""
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			break
		}
		if tok.Kind() != '"' {
			continue
		}
		if kind, n := dec.StackIndex(dec.StackDepth()); kind == '{' && n%2 == 1 {
			name = tok.String()
		}
		f(name, tok.String())
	}
}

// TestNoReplyNamesTheRootOrHome runs every command line the app has, on real keys,
// and reads every text that comes back, errors and stderr too.
func TestNoReplyNamesTheRootOrHome(t *testing.T) {
	l := seededRoot(t)
	home, err := accountHome()
	if err != nil {
		t.Fatal(err)
	}
	secret := []string{l.root, strings.TrimPrefix(l.root, "/private"), home}
	named := func(s string) bool {
		return slices.ContainsFunc(secret, func(p string) bool { return strings.Contains(s, p) })
	}
	const key, resume = "gh:demo-osprelle:900004", "ab:demo-tidewatt:00000000-0000-4000-8000-000000900025"
	lines := []string{"audit --json --blind --soft-overlays --disagree=5 --yes-neighbours=5", "jobs show --json " + resume, "jobs resume show --json --no-check " + resume,
		"jobs resume use --json " + resume + " v1", "support bundle --json --out " + l.out() + "/b.zip", "data export --json --out " + l.out() + "/all",
		"jobs show --json " + l.root, "nope " + l.root, "config check", "data wipe --dry-run --json"}
	for line := range appCommands {
		words := strings.Fields(line)
		for i, w := range words {
			switch w {
			case "k":
				words[i] = key
			case "x.zip":
				words[i] = l.out() + "/x.zip"
			}
		}
		lines = append(lines, strings.Join(words, " "))
	}
	slices.Sort(lines) // audit before the answers, and the same order every time
	opened := 0
	for _, line := range lines {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		cmd := exec.CommandContext(ctx, l.shim(), strings.Fields(line)...)
		cmd.Env = append(os.Environ(), "VANI_DEMO_FAST=1", "VANI_RUN_LOG="+filepath.Join(l.state(), "runs", "manual.log"))
		cmd.Stdin = strings.NewReader(`{"id":"1","op":"jobs","params":{"args":["list","--json"]}}` + "\n")
		var out, errw bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errw
		_ = cmd.Run() // a refusal is a text too
		cancel()
		if out.Len()+errw.Len() == 0 {
			t.Errorf("vani %s said nothing", line)
		}
		if named(errw.String()) {
			t.Errorf("vani %s: stderr %.300q", line, errw.String())
		}
		if !jsontext.Value(bytes.TrimSpace(out.Bytes())).IsValid() {
			if named(out.String()) && !strings.HasPrefix(out.String(), "{") {
				t.Errorf("vani %s: %.300q", line, out.String())
			}
		}
		texts(out.Bytes(), func(name, text string) {
			if !named(text) {
				return
			}
			if slices.Contains(openedPaths, name) && strings.HasPrefix(text, l.root) {
				if _, err := os.Lstat(text); err == nil {
					opened++
					return
				}
			}
			t.Errorf("vani %s: %s: %.300q", line, name, text)
		})
	}
	if opened == 0 {
		t.Error("no reply held a path the app opens, so this saw less than it should")
	}
}

// The demo has no models for two of the audit's overlays. A draw does not ask for
// them, and has nothing to excuse.
func TestAuditDrawIsWhole(t *testing.T) {
	l := seededRoot(t)
	for _, more := range [][]string{nil, {"--disagree=5", "--yes-neighbours=5"}} {
		got := ask(t, l, "", append([]string{"audit", "--json", "--blind", "--soft-overlays"}, more...)...)
		picks, _ := got["picks"].([]any)
		if skipped, ok := got["skipped"].([]any); !ok || len(skipped) > 0 || len(picks) < 5 {
			t.Errorf("%v: %d picks, skipped %v", more, len(picks), got["skipped"])
		}
	}
}
