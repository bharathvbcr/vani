package datalife

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/vault"
)

type fakeExitErr int

func (e fakeExitErr) Error() string { return "exit error" }
func (e fakeExitErr) ExitCode() int { return int(e) }

// fakeVaultRunner is the whole Keychain these tests see: no security(1) runs.
type fakeVaultRunner struct {
	items    map[string]string // "service\x00account" -> val
	deleted  []string
	deadline []time.Duration // time left on each delete call's context
	denyAll  bool            // every delete exits 51
	hang     bool            // every delete blocks until its context ends
}

func (f *fakeVaultRunner) Run(ctx context.Context, _ string, args ...string) ([]byte, error) {
	var svc, acct string
	for i := 1; i < len(args)-1; i++ {
		if args[i] == "-s" {
			svc = args[i+1]
		}
		if args[i] == "-a" {
			acct = args[i+1]
		}
	}
	key := svc + "\x00" + acct
	switch args[0] {
	case "find-generic-password":
		v, ok := f.items[key]
		if !ok {
			return nil, fakeExitErr(44)
		}
		return []byte(v + "\n"), nil
	case "delete-generic-password":
		f.deleted = append(f.deleted, svc+"/"+acct)
		if dl, ok := ctx.Deadline(); ok {
			f.deadline = append(f.deadline, time.Until(dl))
		}
		if f.hang {
			<-ctx.Done()
			return nil, fakeExitErr(-1)
		}
		if f.denyAll {
			return nil, fakeExitErr(51)
		}
		if _, ok := f.items[key]; !ok {
			return nil, fakeExitErr(44)
		}
		delete(f.items, key)
		return nil, nil
	}
	return nil, fakeExitErr(1)
}

// fakeCmdRunner stands in for rkb: it writes the archive rkb data export would.
type fakeCmdRunner struct {
	calls   [][]string
	files   map[string][]byte // archive entries to write
	err     error
	hang    bool
	garbage bool
}

func (f *fakeCmdRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	if f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.err != nil {
		return nil, f.err
	}
	out := ""
	for i, a := range args {
		if a == "--out" && i+1 < len(args) {
			out = args[i+1]
		}
	}
	if out == "" {
		return nil, errors.New("no --out")
	}
	if f.garbage {
		return nil, os.WriteFile(out, []byte("not a gzip"), 0o600)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, data := range f.files {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data))})
		_, _ = tw.Write(data)
	}
	_ = tw.Close()
	_ = gz.Close()
	return nil, os.WriteFile(out, buf.Bytes(), 0o600)
}

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func buildFixtureEnv(t *testing.T) (Env, *fakeVaultRunner, *fakeCmdRunner) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	cfgPath := filepath.Join(root, "config", "config.json")
	stateDir := filepath.Join(root, "state")
	appGroupDir := filepath.Join(root, "group", config.AppGroup(), "apply")
	rkbRoot := filepath.Join(root, "rkb-root")
	extSnap := filepath.Join(root, "ext-snapshot.json")

	writeFixture(t, filepath.Join(home, "Documents", "keep.txt"), "the home directory")
	writeFixture(t, cfgPath, `{"version":1}`)
	writeFixture(t, filepath.Join(stateDir, "ledger", "events.jsonl"), `{"v":1}`+"\n")
	writeFixture(t, filepath.Join(stateDir, "marks", "m1.json"), `{"stage":"saved"}`)
	writeFixture(t, filepath.Join(stateDir, "tracks", "t1.json"), `{"name":"swe"}`)
	writeFixture(t, filepath.Join(stateDir, "identifying-words.txt"), "example-word\n")
	writeFixture(t, filepath.Join(stateDir, "resumes", "r1.json"), `{"v":1}`)
	writeFixture(t, filepath.Join(stateDir, "covers", "c1.txt"), "cover letter body")
	writeFixture(t, filepath.Join(stateDir, "boards", "health.json"), `{"ok":true}`)
	writeFixture(t, filepath.Join(appGroupDir, "bank.json"), `{"rev":3,"bank":{"answers":{}}}`)
	writeFixture(t, filepath.Join(appGroupDir, "bank.sqlite"), "sqlite")
	writeFixture(t, filepath.Join(appGroupDir, "bank.sqlite-wal"), "wal")
	writeFixture(t, filepath.Join(appGroupDir, "bank.sqlite-shm"), "shm")
	writeFixture(t, filepath.Join(appGroupDir, "activity.jsonl"), `{"event":"fill"}`+"\n")
	writeFixture(t, filepath.Join(appGroupDir, "draft-settings.json"), `{"vaniConfig":""}`)
	writeFixture(t, filepath.Join(appGroupDir, "jarvis.json"), `{"binary":"/usr/local/bin/jarvis","root":"/tmp/jarvis"}`)
	writeFixture(t, filepath.Join(appGroupDir, "resumes", "index.json"), `{"version":1,"entries":{}}`)
	writeFixture(t, filepath.Join(appGroupDir, "letters", "index.json"), `{"version":1,"entries":{}}`)
	writeFixture(t, extSnap, `{"vaniBank":{"answers":{}},"vaniBankHome":"mac-app"}`)
	// The career repository: only rkb data wipe may touch it.
	writeFixture(t, filepath.Join(rkbRoot, "bank.json"), `{"bullets":{}}`)
	writeFixture(t, filepath.Join(rkbRoot, "resumes", "swe.json"), `{"meta":{"pages":1}}`)

	vr := &fakeVaultRunner{items: map[string]string{
		"vani\x00name":                        "Jane Q Example",
		"vani\x00email":                       "jane@example.invalid",
		vault.OpenRouterService + "\x00alice": "synthetic-or-val",
		vault.GeminiService + "\x00alice":     "synthetic-gem-val",
	}}
	cr := &fakeCmdRunner{files: map[string][]byte{"bank.json": []byte(`{"bullets":{}}`), "resumes/swe.json": []byte("{}")}}
	env := Env{
		Home:                home,
		Account:             "alice",
		ConfigPath:          cfgPath,
		StateDir:            stateDir,
		AppGroupDir:         appGroupDir,
		RKBRoot:             rkbRoot,
		RKBBinary:           "rkb",
		ExtensionExportPath: extSnap,
		Vault:               vault.NewWithRunner(vr),
		Cmd:                 cr,
		Now:                 func() time.Time { return time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC) },
	}
	return env, vr, cr
}

func readArchive(t *testing.T, path string) (Manifest, map[string][]byte) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	files := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		if hdr.Mode&0o077 != 0 {
			t.Errorf("archive entry %s has non-owner permissions %o", hdr.Name, hdr.Mode)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read %s: %v", hdr.Name, err)
		}
		files[hdr.Name] = b
	}
	raw, ok := files["manifest.json"]
	if !ok {
		t.Fatalf("archive missing manifest.json")
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	return m, files
}

func TestExportAllEightStoresAndVerifyChecksums(t *testing.T) {
	env, _, cr := buildFixtureEnv(t)
	out := filepath.Join(t.TempDir(), "nested", "vani-backup.tar.gz")
	m, err := Export(context.Background(), env, ExportOptions{OutPath: out})
	if err != nil {
		t.Fatalf("Export failed: %v", err)
	}
	if st, err := os.Stat(out); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("archive stat %v err %v, want 0600", st, err)
	}
	archived, files := readArchive(t, out)
	if len(archived.Stores) != len(AllStores) {
		t.Fatalf("manifest has %d stores, want %d", len(archived.Stores), len(AllStores))
	}
	for _, sm := range archived.Stores {
		if sm.Status != "included" || sm.FileCount == 0 {
			t.Errorf("store %s status=%s count=%d, want included with files", sm.Name, sm.Status, sm.FileCount)
		}
	}
	if len(archived.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", archived.Warnings)
	}
	for _, want := range []string{"app_group_bank/bank.sqlite-wal", "app_group_bank/bank.sqlite-shm", "app_group_bank/bank.sqlite", "rkb/bank.json"} {
		if _, ok := files[want]; !ok {
			t.Errorf("archive missing %s", want)
		}
	}
	if _, has := files["profile_vault/secrets.json"]; has {
		t.Fatalf("secrets.json must not be included without IncludeSecrets")
	}
	if _, has := files["profile_vault/profile.json"]; !has {
		t.Fatalf("profile.json missing from archive")
	}
	for _, fe := range m.Files {
		data, ok := files[fe.ArchivePath]
		if !ok {
			t.Errorf("manifest lists %s but archive is missing it", fe.ArchivePath)
			continue
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != fe.SHA256 {
			t.Errorf("sha256 mismatch for %s", fe.ArchivePath)
		}
	}
	if len(cr.calls) != 1 || cr.calls[0][1] != "data" || cr.calls[0][2] != "export" {
		t.Errorf("rkb was called as %v, want one data export", cr.calls)
	}
}

func TestExportIncludeSecrets(t *testing.T) {
	env, _, _ := buildFixtureEnv(t)
	out := filepath.Join(t.TempDir(), "with-secrets.tar.gz")
	m, err := Export(context.Background(), env, ExportOptions{OutPath: out, IncludeSecrets: true})
	if err != nil {
		t.Fatalf("Export with secrets failed: %v", err)
	}
	if !m.IncludeSecrets {
		t.Errorf("manifest IncludeSecrets = false, want true")
	}
	_, files := readArchive(t, out)
	if !strings.Contains(string(files["profile_vault/secrets.json"]), "synthetic-or-val") {
		t.Errorf("secrets.json missing expected synthetic value")
	}
}

func TestExportRespectsLockContention(t *testing.T) {
	env, _, _ := buildFixtureEnv(t)
	lock, err := filelock.TryAcquire(filepath.Join(env.AppGroupDir, "bank.lock"))
	if err != nil {
		t.Fatalf("acquire bank.lock: %v", err)
	}
	defer lock.Release()
	_, err = Export(context.Background(), env, ExportOptions{OutPath: filepath.Join(t.TempDir(), "b.tar.gz"), LockTimeout: 80 * time.Millisecond})
	if !errors.Is(err, filelock.ErrWouldBlock) {
		t.Errorf("expected ErrWouldBlock, got %v", err)
	}
}

func TestExecCmdRunnerRejectsUnsupportedCommand(t *testing.T) {
	if _, err := (execCmdRunner{}).Run(context.Background(), "/bin/sh", "-c", "echo nope"); err == nil {
		t.Fatalf("expected unsupported command to be rejected")
	}
}

func TestExportRejectsAliasedSourcePath(t *testing.T) {
	env, _, _ := buildFixtureEnv(t)
	orig, _ := os.ReadFile(env.ConfigPath)
	if _, err := Export(context.Background(), env, ExportOptions{OutPath: env.ConfigPath}); err == nil {
		t.Fatalf("expected Export to reject --out aliasing config.json")
	}
	if after, _ := os.ReadFile(env.ConfigPath); string(after) != string(orig) {
		t.Fatalf("source config.json was modified on rejected aliased export")
	}
}

// A file over its limit used to be read whole (and an rkb entry silently cut
// at 64 MiB). Now the export fails and leaves nothing that looks complete.
func TestExportFailsOverSizeLimits(t *testing.T) {
	env, _, _ := buildFixtureEnv(t)
	writeFixture(t, filepath.Join(env.AppGroupDir, "bank.json"), strings.Repeat("x", 600))

	out := filepath.Join(t.TempDir(), "o.tar.gz")
	_, err := Export(context.Background(), env, ExportOptions{OutPath: out, MaxFileBytes: 500})
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("per-file cap: %v, want ErrTooLarge", err)
	}
	if pathExists(out) {
		t.Fatal("a failed export left an archive")
	}
	if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(out), ".vani-export-*")); len(leftovers) != 0 {
		t.Fatalf("temp archive left behind: %v", leftovers)
	}
	if _, err := Export(context.Background(), env, ExportOptions{OutPath: out, MaxTotalBytes: 700}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("total cap: %v, want ErrTooLarge", err)
	}
	if pathExists(out) {
		t.Fatal("a failed export left an archive")
	}

	// rkb's own entry over the cap fails too, instead of being cut short.
	env2, _, cr := buildFixtureEnv(t)
	cr.files["bank.json"] = bytes.Repeat([]byte("y"), 600)
	if _, err := Export(context.Background(), env2, ExportOptions{OutPath: out, MaxFileBytes: 500}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("rkb entry cap: %v, want ErrTooLarge", err)
	}
}

func TestExportRKBFailureIsAWarningNotSilence(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fakeCmdRunner)
		want  string
	}{
		{"fails", func(c *fakeCmdRunner) { c.err = errors.New("exit 1") }, "failed"},
		{"times out", func(c *fakeCmdRunner) { c.hang = true }, "timed out"},
		{"bad archive", func(c *fakeCmdRunner) { c.garbage = true }, "could not be read"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, _, cr := buildFixtureEnv(t)
			c.setup(cr)
			out := filepath.Join(t.TempDir(), "o.tar.gz")
			start := time.Now()
			m, err := Export(context.Background(), env, ExportOptions{OutPath: out, RKBTimeout: 60 * time.Millisecond})
			if err != nil {
				t.Fatalf("an rkb failure must not fail the rest of the export: %v", err)
			}
			if time.Since(start) > 5*time.Second {
				t.Fatal("the rkb subprocess was not bounded")
			}
			var rkb StoreManifest
			for _, s := range m.Stores {
				if s.Name == StoreRKB {
					rkb = s
				}
			}
			if rkb.Status != "unavailable" {
				t.Errorf("rkb store status = %q, want unavailable (not empty or included)", rkb.Status)
			}
			if len(m.Warnings) == 0 || !strings.Contains(strings.Join(m.Warnings, "|"), c.want) {
				t.Errorf("warnings = %v, want one mentioning %q", m.Warnings, c.want)
			}
		})
	}
}

func TestWipeDryRunAndScopedExecution(t *testing.T) {
	env, vr, _ := buildFixtureEnv(t)
	dry, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeAll, DryRun: true})
	if err != nil {
		t.Fatalf("Wipe dry-run failed: %v", err)
	}
	if len(dry.RemovedPaths) == 0 || dry.KeychainCount(KeychainPlanned) == 0 {
		t.Fatalf("expected non-empty dry-run preview: %+v", dry)
	}
	if !pathExists(filepath.Join(env.AppGroupDir, "bank.json")) || len(vr.deleted) != 0 {
		t.Fatalf("dry-run changed something")
	}

	rep, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeBank})
	if err != nil {
		t.Fatalf("Wipe bank failed: %v", err)
	}
	for _, n := range []string{"bank.json", "bank.sqlite", "bank.sqlite-wal", "bank.sqlite-shm"} {
		if pathExists(filepath.Join(env.AppGroupDir, n)) {
			t.Errorf("%s still exists after bank wipe", n)
		}
	}
	if !pathExists(filepath.Join(env.AppGroupDir, "activity.jsonl")) || len(rep.RemovedPaths) == 0 {
		t.Errorf("bank-only wipe removed activity.jsonl or nothing: %+v", rep)
	}
	if !pathExists(filepath.Join(env.AppGroupDir, "bank.lock")) {
		t.Errorf("the lock file held across the delete must survive it")
	}

	rep, err = Wipe(context.Background(), env, WipeOptions{Scope: ScopeKeychain})
	if err != nil {
		t.Fatalf("Wipe keychain failed: %v", err)
	}
	if len(vr.items) != 0 {
		t.Errorf("expected all keychain items deleted, remaining: %v", vr.items)
	}
	if rep.KeychainCount(KeychainRemoved) != 4 || rep.KeychainCount(KeychainAbsent) == 0 {
		t.Errorf("want 4 removed and the rest absent: %+v", rep.Keychain)
	}
}

func TestWipeJobsLettersResumesKeepLocksAndHomeData(t *testing.T) {
	env, _, _ := buildFixtureEnv(t)
	if _, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeAll}); err != nil {
		t.Fatalf("Wipe all: %v", err)
	}
	for _, gone := range []string{
		filepath.Join(env.StateDir, "marks"), filepath.Join(env.StateDir, "boards"), filepath.Join(env.StateDir, "covers"),
		filepath.Join(env.StateDir, "resumes"), filepath.Join(env.StateDir, "ledger", "events.jsonl"),
		filepath.Join(env.AppGroupDir, "letters", "index.json"), filepath.Join(env.AppGroupDir, "resumes", "index.json"),
		filepath.Join(env.AppGroupDir, "activity.jsonl"),
	} {
		if pathExists(gone) {
			t.Errorf("%s survived wipe --scope all", gone)
		}
	}
	// Settings are not a wipe scope.
	if !pathExists(filepath.Join(env.AppGroupDir, "draft-settings.json")) {
		t.Errorf("draft-settings.json was removed")
	}
	if !pathExists(filepath.Join(env.Home, "Documents", "keep.txt")) {
		t.Errorf("home data was removed")
	}
}

// Ownership guard (fix 1). Before it, StateDir=home would have RemoveAll'd
// the home directory's ledger, marks, runs, eval and export subdirectories,
// and a wipe pointed at any directory went ahead without proof it was Vani's.
func TestWipeRefusesDirectoriesNotShownToBeVanis(t *testing.T) {
	home := t.TempDir()
	writeFixture(t, filepath.Join(home, "marks", "mine.txt"), "user data that happens to be called marks")
	writeFixture(t, filepath.Join(home, "Documents", "keep.txt"), "keep")
	parent := filepath.Dir(home)

	unmarked := t.TempDir()
	writeFixture(t, filepath.Join(unmarked, "export", "thesis.txt"), "not Vani's export directory")

	link := filepath.Join(t.TempDir(), "state-link")
	if err := os.Symlink(home, link); err != nil {
		t.Skip("no symlinks:", err)
	}

	for name, dir := range map[string]string{
		"home":            home, // has a "marks" subdirectory, as a real state dir does
		"ancestor":        parent,
		"root":            "/",
		"relative":        "state",
		"dot":             ".",
		"unmarked":        unmarked,
		"symlink to home": link,
	} {
		t.Run(name, func(t *testing.T) {
			env := Env{Home: home, StateDir: dir, AppGroupDir: dir, NoKeychain: true}
			for _, scope := range []string{ScopeJobs, ScopeAll, ScopeLetters, ScopeBank} {
				rep, err := Wipe(context.Background(), env, WipeOptions{Scope: scope})
				if !errors.Is(err, ErrNotOwned) {
					t.Fatalf("scope %s on %q: err = %v, want ErrNotOwned", scope, dir, err)
				}
				if len(rep.RemovedPaths) != 0 {
					t.Fatalf("scope %s removed %v before refusing", scope, rep.RemovedPaths)
				}
			}
			if _, err := Export(context.Background(), env, ExportOptions{OutPath: filepath.Join(t.TempDir(), "o.tar.gz")}); !errors.Is(err, ErrNotOwned) {
				t.Fatalf("export of %q: %v, want ErrNotOwned", dir, err)
			}
			for _, p := range []string{filepath.Join(home, "marks", "mine.txt"), filepath.Join(home, "Documents", "keep.txt"), filepath.Join(unmarked, "export", "thesis.txt")} {
				if !pathExists(p) {
					t.Fatalf("%s was deleted", p)
				}
			}
		})
	}
}

func TestWipeRefusesWhenHomeIsUnknown(t *testing.T) {
	env, _, _ := buildFixtureEnv(t)
	env.Home = ""
	if _, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeJobs}); !errors.Is(err, ErrNotOwned) {
		t.Fatalf("Wipe with no home: %v, want ErrNotOwned", err)
	}
	if !pathExists(filepath.Join(env.StateDir, "marks", "m1.json")) {
		t.Fatal("state was deleted without a known home")
	}
	if _, err := DefaultEnv(func(string) string { return "" }, "", "", ""); err == nil {
		t.Fatal("DefaultEnv accepted an unknown home")
	}
}

func TestWipeIsAllOrNothingAcrossRoots(t *testing.T) {
	env, _, _ := buildFixtureEnv(t)
	env.AppGroupDir = env.Home // refused; the valid state dir must not be wiped first
	if _, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeAll}); !errors.Is(err, ErrNotOwned) {
		t.Fatalf("err = %v, want ErrNotOwned", err)
	}
	if !pathExists(filepath.Join(env.StateDir, "marks", "m1.json")) {
		t.Fatal("a refused wipe deleted the state directory")
	}
}

func TestWipeAllNeverTouchesRKB(t *testing.T) {
	env, _, cr := buildFixtureEnv(t)
	if ValidScope("rkb") {
		t.Fatal("rkb is a wipe scope")
	}
	if _, err := Wipe(context.Background(), env, WipeOptions{Scope: "rkb"}); err == nil {
		t.Fatal("Wipe accepted scope rkb")
	}
	if _, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeAll}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(env.RKBRoot, "bank.json"), filepath.Join(env.RKBRoot, "resumes", "swe.json")} {
		if !pathExists(p) {
			t.Errorf("wipe --scope all deleted career data %s", p)
		}
	}
	if len(cr.calls) != 0 {
		t.Errorf("wipe ran rkb: %v", cr.calls)
	}
}

func TestWipeKeychainReportsEachItem(t *testing.T) {
	t.Run("skipped when keychain is off", func(t *testing.T) {
		env, vr, _ := buildFixtureEnv(t)
		env.NoKeychain = true
		rep, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeKeychain})
		if err != nil {
			t.Fatal(err)
		}
		if rep.KeychainCount(KeychainSkipped) != len(rep.Keychain) || len(rep.Keychain) == 0 || len(vr.deleted) != 0 {
			t.Fatalf("items must be skipped, not removed, and security(1) not run: %+v deleted=%v", rep.Keychain, vr.deleted)
		}
		if rep.KeychainCount(KeychainRemoved) != 0 {
			t.Fatal("a skipped item was reported removed")
		}
		if len(vr.items) != 4 {
			t.Fatalf("items were removed although the Keychain was off: %v", vr.items)
		}
	})
	t.Run("failed items are reported and make the wipe fail", func(t *testing.T) {
		env, vr, _ := buildFixtureEnv(t)
		vr.denyAll = true
		rep, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeKeychain})
		if !errors.Is(err, ErrWipeIncomplete) {
			t.Fatalf("err = %v, want ErrWipeIncomplete", err)
		}
		if rep.KeychainCount(KeychainFailed) != len(rep.Keychain) || rep.KeychainCount(KeychainRemoved) != 0 {
			t.Fatalf("a failed item was reported removed: %+v", rep.Keychain)
		}
		for _, k := range rep.Keychain {
			if strings.Contains(k.Reason, "synthetic") || strings.Contains(k.Reason, "Jane") {
				t.Errorf("reason carries a value: %q", k.Reason)
			}
		}
	})
	t.Run("every call is bounded and one timeout stops the rest", func(t *testing.T) {
		env, vr, _ := buildFixtureEnv(t)
		vr.hang = true
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		rep, err := Wipe(ctx, env, WipeOptions{Scope: ScopeKeychain})
		if !errors.Is(err, ErrWipeIncomplete) {
			t.Fatalf("err = %v, want ErrWipeIncomplete", err)
		}
		if len(vr.deleted) != 1 {
			t.Fatalf("security(1) was called %d times after a timeout, want 1", len(vr.deleted))
		}
		if rep.KeychainCount(KeychainFailed) != len(rep.Keychain) {
			t.Fatalf("unattempted items must be failed, not removed: %+v", rep.Keychain)
		}
		// A context with no deadline of its own still gets vault.ModelKeyTimeout.
		env2, vr2, _ := buildFixtureEnv(t)
		if _, err := Wipe(context.Background(), env2, WipeOptions{Scope: ScopeKeychain}); err != nil {
			t.Fatal(err)
		}
		for _, d := range vr2.deadline {
			if d <= 0 || d > vault.ModelKeyTimeout {
				t.Fatalf("a Keychain call ran with %v left, want 0 < d <= %v", d, vault.ModelKeyTimeout)
			}
		}
		if len(vr2.deadline) != len(vr2.deleted) || len(vr2.deleted) == 0 {
			t.Fatalf("%d of %d Keychain calls had a deadline", len(vr2.deadline), len(vr2.deleted))
		}
	})
}

func TestWipeHoldsTheLockAndFailsWhenItIsHeld(t *testing.T) {
	env, _, _ := buildFixtureEnv(t)
	for _, c := range []struct{ scope, lock, survivor string }{
		{ScopeBank, filepath.Join(env.AppGroupDir, "bank.lock"), filepath.Join(env.AppGroupDir, "bank.json")},
		{ScopeActivity, filepath.Join(env.AppGroupDir, "bank.lock"), filepath.Join(env.AppGroupDir, "activity.jsonl")},
		{ScopeJobs, filepath.Join(env.StateDir, "ledger", "lock"), filepath.Join(env.StateDir, "marks", "m1.json")},
		{ScopeLetters, filepath.Join(env.AppGroupDir, "letters", "index.lock"), filepath.Join(env.AppGroupDir, "letters", "index.json")},
		{ScopeResumes, filepath.Join(env.AppGroupDir, "resumes", "index.lock"), filepath.Join(env.AppGroupDir, "resumes", "index.json")},
	} {
		held, err := filelock.TryAcquire(c.lock)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Wipe(context.Background(), env, WipeOptions{Scope: c.scope, LockTimeout: 60 * time.Millisecond})
		_ = held.Release()
		if !errors.Is(err, filelock.ErrWouldBlock) {
			t.Errorf("scope %s with %s held: err = %v, want ErrWouldBlock", c.scope, filepath.Base(c.lock), err)
		}
		if !pathExists(c.survivor) {
			t.Errorf("scope %s deleted %s while the lock was held elsewhere", c.scope, c.survivor)
		}
	}
}

func TestDefaultEnvUsesBuildAppGroupAndAnyNoKeychainValue(t *testing.T) {
	home := t.TempDir()
	for _, v := range []string{"1", "yes", "0"} {
		e, err := DefaultEnv(func(k string) string {
			if k == "VANI_NO_KEYCHAIN" {
				return v
			}
			return ""
		}, home, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if !e.NoKeychain {
			t.Errorf("VANI_NO_KEYCHAIN=%q must disable the Keychain, as cmd/vani/keychain.go reads it", v)
		}
		if want := filepath.Join(home, "Library", "Group Containers", config.AppGroup(), "apply"); e.AppGroupDir != want {
			t.Errorf("AppGroupDir = %s, want %s", e.AppGroupDir, want)
		}
	}
	e, _ := DefaultEnv(func(string) string { return "" }, home, "", "")
	if e.NoKeychain {
		t.Error("an unset VANI_NO_KEYCHAIN disabled the Keychain")
	}
	if !slices.Contains(AllScopes, ScopeKeychain) {
		t.Error("keychain scope missing")
	}
}
