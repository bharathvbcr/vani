package main

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func seedTestRoot(t *testing.T, now time.Time) layout {
	t.Helper()
	l := newRoot(t)
	if err := seed(t.Context(), l, now); err != nil {
		t.Fatal(err)
	}
	return l
}

// The real vani reads every part of a seeded root.
func TestSeedIsReadByVani(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the demo runs on a Mac")
	}
	vani := realVani(t)
	l := seedTestRoot(t, time.Now())
	read := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), vani, args...)
		cmd.Env = shimEnv(l)
		out, err := cmd.Output()
		if err != nil {
			t.Errorf("vani %s: %v: %.400s", strings.Join(args, " "), err, out)
		}
		return out
	}
	for _, view := range []string{"new", "saved", "applied", "hidden", "all", "pending"} {
		var v struct {
			Jobs []struct {
				Key string `json:"key"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(read("jobs", "list", "--json", "--view", view), &v); err != nil || len(v.Jobs) == 0 {
			t.Errorf("view %s has %d jobs, %v", view, len(v.Jobs), err)
			continue
		}
		read("jobs", "show", "--json", v.Jobs[0].Key)
	}
	for _, c := range []struct{ line, want string }{
		{"status --json", `"state":"ok"`},
		{"config check", "ok:"},
		{"jobs stats --json", `"strong_fit"`},
		{"jobs gaps --json", `"gaps":[{`},
		{"runs list", "cancelled"},
		{"runs failures --json", deadBoardCompany},
		{"audit --list", "audit draw"},
		{"labels --json", `"fit"`},
		{"watchlist list --json", "Osprelle Maps"},
		{"track list", ""},
		{"semantic status", ""},
		{"doctor --last --json", `"wrong_drop"`},
		{"jobs resume show --json --no-check gh:demo-pinemoss:900021", `"version":3`},
	} {
		if out := read(strings.Fields(c.line)...); !bytes.Contains(out, []byte(c.want)) {
			t.Errorf("vani %s lacks %q: %.300s", c.line, c.want, out)
		}
	}
}

func TestSeedIsRichAndFresh(t *testing.T) {
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	l := seedTestRoot(t, now)
	snap, err := ledger.ReadSnapshot(filepath.Join(l.state(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	status, newest := map[posting.Status]int{}, time.Time{}
	for _, r := range snap.Records {
		status[r.Status]++
		if r.Posting.SeenAt.After(newest) {
			newest = r.Posting.SeenAt
		}
		if r.Posting.SeenAt.After(now) {
			t.Errorf("%s was seen in the future", r.Key)
		}
	}
	for _, st := range []posting.Status{posting.Live, posting.Triaged, posting.Unsure, posting.Scored, posting.Explained, posting.Digested, posting.Dropped, posting.Dead} {
		if status[st] == 0 {
			t.Errorf("no posting is %s", st)
		}
	}
	if now.Sub(newest) > day {
		t.Errorf("the newest posting is %v old", now.Sub(newest))
	}
	for _, f := range []string{"bank.json", "activity.jsonl", "draft-settings.json", "fill-reports.jsonl", "resumes/index.json", "letters/index.json"} {
		if st, err := os.Stat(filepath.Join(l.store(), f)); err != nil || st.Size() == 0 {
			t.Errorf("store/%s: %v", f, err)
		}
	}
}

// Nothing in a seeded root may name a real host, address or number.
func TestSeedIsInvented(t *testing.T) {
	l := seedTestRoot(t, time.Now())
	host := regexp.MustCompile(`https?://([A-Za-z0-9.-]+)`)
	mail := regexp.MustCompile(`[A-Za-z0-9._-]+@([A-Za-z0-9.-]+\.[a-z]+)`)
	err := filepath.WalkDir(l.root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, re := range []*regexp.Regexp{host, mail} {
			for _, m := range re.FindAllSubmatch(raw, -1) {
				if h := string(m[1]); !strings.HasSuffix(h, "example.com") && !slices.Contains([]string{"openrouter.ai", "api.anthropic.com"}, h) {
					t.Errorf("%s names %s", p, m[0])
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSetupTwice(t *testing.T) {
	l := seededRoot(t)
	mark := filepath.Join(l.state(), "marks", "kept-by-the-test")
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	vani := realVani(t)
	if code, e, out := runTool(t, t.Context(), "setup", "--vani", vani, "--root", l.root, "--json"); code != exitOK || at(e.Result, "seeded") != false {
		t.Fatalf("%d %s", code, out)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatalf("a second setup touched the data: %v", err)
	}
	// A setup that died before its config is said to be partial, not used.
	if err := os.Remove(l.config()); err != nil {
		t.Fatal(err)
	}
	if code, e, _ := runTool(t, t.Context(), "setup", "--vani", vani, "--root", l.root, "--json"); code != exitFailed || !strings.Contains(e.Error, "--reset") {
		t.Fatalf("%d %+v", code, e)
	}
	if code, e, out := runTool(t, t.Context(), "setup", "--reset", "--vani", vani, "--root", l.root, "--json"); code != exitOK || at(e.Result, "seeded") != true {
		t.Fatalf("%d %s", code, out)
	}
}

func TestPDFIsWhole(t *testing.T) {
	raw := makePDF("t (1)", append(slices.Repeat([]pdfLine{{Text: "A line \u2022 with (brackets) and \u5b57", Size: 12}}, 120), pdfLine{}))
	for _, want := range []string{"%PDF-1.4", "/Count 3", `\(brackets\)`, "%%EOF"} {
		if !bytes.Contains(raw, []byte(want)) {
			t.Errorf("no %q", want)
		}
	}
	i := bytes.LastIndex(raw, []byte("startxref\n"))
	if !bytes.HasPrefix(raw[bytes.LastIndex(raw[:i], []byte("xref\n0 ")):], []byte("xref")) {
		t.Error("the cross-reference table is not where it says")
	}
}

func TestLaunchChecksTheBundle(t *testing.T) {
	if got := openArgs("/a.app", "/r", false); !slices.Contains(got, "-g") || !slices.Contains(got, "-n") {
		t.Errorf("a quiet launch would take the focus: %v", got)
	}
	if got := openArgs("/a.app", "/r", true); slices.Contains(got, "-g") {
		t.Errorf("--activate: %v", got)
	}
	if runtime.GOOS != "darwin" {
		t.Skip("plutil is a Mac program")
	}
	app := filepath.Join(t.TempDir(), "X.app")
	if err := os.MkdirAll(filepath.Join(app, "Contents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := checkBundle(t.Context(), app); err == nil {
		t.Error("a bundle with no Info.plist passed")
	}
	plist := `<?xml version="1.0"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>dev.vbcr.vani.apply</string></dict></plist>`
	if err := os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), []byte(plist), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkBundle(t.Context(), app); err == nil {
		t.Error("the owner's own app would have been started")
	}
}
