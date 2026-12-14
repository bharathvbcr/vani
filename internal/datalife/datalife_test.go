package datalife

import (
	"archive/tar"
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

	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/vault"
)

type fakeExitErr int

func (e fakeExitErr) Error() string { return "exit error" }
func (e fakeExitErr) ExitCode() int { return int(e) }

type fakeVaultRunner struct {
	items   map[string]string // "service\x00account" -> val
	deleted []string
}

func (f *fakeVaultRunner) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	if len(args) < 5 {
		return nil, fakeExitErr(1)
	}
	op := args[0]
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
	switch op {
	case "find-generic-password":
		v, ok := f.items[key]
		if !ok {
			return nil, fakeExitErr(44)
		}
		return []byte(v + "\n"), nil
	case "delete-generic-password":
		f.deleted = append(f.deleted, svc+"/"+acct)
		if _, ok := f.items[key]; !ok {
			return nil, fakeExitErr(44)
		}
		delete(f.items, key)
		return nil, nil
	default:
		return nil, fakeExitErr(1)
	}
}

type fakeCmdRunner struct {
	calls [][]string
}

func (f *fakeCmdRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	return nil, nil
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
	cfgPath := filepath.Join(root, "config", "config.json")
	stateDir := filepath.Join(root, "state")
	appGroupRoot := filepath.Join(root, "group", AppGroupIdentifier)
	appGroupDir := filepath.Join(appGroupRoot, "apply")
	launchDir := filepath.Join(root, "LaunchAgents")
	chromeHosts := filepath.Join(root, "Chrome", "NativeMessagingHosts")
	chromiumHosts := filepath.Join(root, "Chromium", "NativeMessagingHosts")
	rkbCfg := filepath.Join(root, "rkb-config", "config.json")
	rkbRoot := filepath.Join(root, "rkb-root")
	extSnap := filepath.Join(root, "ext-snapshot.json")

	// 1. CLI config
	writeFixture(t, cfgPath, `{"version":1}`)
	// 2. CLI state
	writeFixture(t, filepath.Join(stateDir, "ledger", "events.jsonl"), `{"v":1}`+"\n")
	writeFixture(t, filepath.Join(stateDir, "marks", "m1.json"), `{"stage":"saved"}`)
	writeFixture(t, filepath.Join(stateDir, "tracks", "t1.json"), `{"name":"swe"}`)
	writeFixture(t, filepath.Join(stateDir, "identifying-words.txt"), "example-word\n")
	writeFixture(t, filepath.Join(stateDir, "resumes", "r1.json"), `{"v":1}`)
	writeFixture(t, filepath.Join(stateDir, "covers", "c1.txt"), "cover letter body")
	writeFixture(t, filepath.Join(stateDir, "boards", "health.json"), `{"ok":true}`)
	// 4. App Group bank
	writeFixture(t, filepath.Join(appGroupDir, "bank.json"), `{"rev":3,"bank":{"answers":{}}}`)
	// 5. App Group activity & settings
	writeFixture(t, filepath.Join(appGroupDir, "activity.jsonl"), `{"event":"fill"}`+"\n")
	writeFixture(t, filepath.Join(appGroupDir, "draft-settings.json"), `{"vaniConfig":""}`)
	writeFixture(t, filepath.Join(appGroupDir, "jarvis.json"), `{"binary":"/usr/local/bin/jarvis","root":"/tmp/jarvis"}`)
	// 6. App Group attachments
	writeFixture(t, filepath.Join(appGroupDir, "resumes", "index.json"), `{"version":1,"entries":{}}`)
	writeFixture(t, filepath.Join(appGroupDir, "letters", "index.json"), `{"version":1,"entries":{}}`)
	// 7. Extension storage snapshot
	writeFixture(t, extSnap, `{"vaniBank":{"answers":{}},"vaniBankHome":"mac-app"}`)
	// 8. rkb
	writeFixture(t, rkbCfg, `{"bank":"bank.json","resumes_dir":"resumes","verify_log":"Claims.verify.json"}`)
	writeFixture(t, filepath.Join(rkbRoot, "bank.json"), `{"bullets":{}}`)
	writeFixture(t, filepath.Join(rkbRoot, "resumes", "swe.json"), `{"meta":{"pages":1}}`)
	writeFixture(t, filepath.Join(rkbRoot, "Claims.verify.json"), `{}`)

	// LaunchAgents & NativeMessagingHosts (including an unrelated manifest that MUST survive)
	writeFixture(t, filepath.Join(launchDir, DaemonAgentPlist), `<plist/>`)
	writeFixture(t, filepath.Join(chromeHosts, NativeHostManifest), `{"name":"dev.vbcr.vani_apply"}`)
	writeFixture(t, filepath.Join(chromeHosts, "com.other.unrelated.json"), `{"name":"com.other.unrelated"}`)
	writeFixture(t, filepath.Join(chromiumHosts, NativeHostManifest), `{"name":"dev.vbcr.vani_apply"}`)

	vr := &fakeVaultRunner{
		items: map[string]string{
			"vani\x00name":                        "Ada Lovelace",
			"vani\x00email":                       "ada@example.com",
			vault.OpenRouterService + "\x00alice": "synthetic-or-val",
			vault.GeminiService + "\x00alice":     "synthetic-gem-val",
		},
	}
	cr := &fakeCmdRunner{}

	env := Env{
		GOOS:            "darwin",
		Home:            root,
		Account:         "alice",
		ConfigPath:      cfgPath,
		StateDir:        stateDir,
		AppGroupDir:     appGroupDir,
		AppGroupRoot:    appGroupRoot,
		LaunchAgentsDir: launchDir,
		NativeMessagingManifests: []string{
			filepath.Join(chromeHosts, NativeHostManifest),
			filepath.Join(chromiumHosts, NativeHostManifest),
		},
		UserDefaultsDomain:  UserDefaultsDomain,
		RKBConfigPath:       rkbCfg,
		RKBRoot:             rkbRoot,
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
	env, _, _ := buildFixtureEnv(t)
	out := filepath.Join(t.TempDir(), "nested", "vani-backup.tar.gz")

	m, err := Export(context.Background(), env, ExportOptions{OutPath: out})
	if err != nil {
		t.Fatalf("Export failed: %v", err)
	}

	// Verify 0600 file permissions on disk
	st, err := os.Stat(out)
	if err != nil {
		t.Fatalf("stat archive: %v", err)
	}
	if got := st.Mode().Perm(); got != 0o600 {
		t.Errorf("archive mode = %o, want 0600", got)
	}

	archivedManifest, files := readArchive(t, out)
	if len(archivedManifest.Stores) != len(AllStores) {
		t.Fatalf("manifest has %d stores, want %d", len(archivedManifest.Stores), len(AllStores))
	}
	for _, sm := range archivedManifest.Stores {
		if sm.Status != "included" || sm.FileCount == 0 {
			t.Errorf("store %s status=%s count=%d, want included with files", sm.Name, sm.Status, sm.FileCount)
		}
	}

	// Secrets must be excluded by default
	if _, hasSecrets := files["profile_vault/secrets.json"]; hasSecrets {
		t.Fatalf("secrets.json must not be included without IncludeSecrets")
	}
	if _, hasProfile := files["profile_vault/profile.json"]; !hasProfile {
		t.Fatalf("profile.json missing from archive")
	}

	// Verify every file's SHA-256 checksum matches manifest
	for _, fe := range m.Files {
		data, ok := files[fe.ArchivePath]
		if !ok {
			t.Errorf("manifest lists %s but archive is missing it", fe.ArchivePath)
			continue
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != fe.SHA256 {
			t.Errorf("sha256 mismatch for %s: got %s want %s", fe.ArchivePath, got, fe.SHA256)
		}
	}
}

func TestExportIncludeSecrets(t *testing.T) {
	env, _, _ := buildFixtureEnv(t)
	out := filepath.Join(t.TempDir(), "with-secrets.tar.gz")

	m, err := Export(context.Background(), env, ExportOptions{
		OutPath:        out,
		IncludeSecrets: true,
	})
	if err != nil {
		t.Fatalf("Export with secrets failed: %v", err)
	}
	if !m.IncludeSecrets {
		t.Errorf("manifest IncludeSecrets = false, want true")
	}
	_, files := readArchive(t, out)
	raw, ok := files["profile_vault/secrets.json"]
	if !ok {
		t.Fatalf("secrets.json missing when IncludeSecrets is true")
	}
	if !strings.Contains(string(raw), "synthetic-or-val") {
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

	out := filepath.Join(t.TempDir(), "blocked.tar.gz")
	_, err = Export(context.Background(), env, ExportOptions{
		OutPath:     out,
		LockTimeout: 80 * time.Millisecond,
	})
	if err == nil {
		t.Fatalf("expected lock contention error, got nil")
	}
	if !errors.Is(err, filelock.ErrWouldBlock) {
		t.Errorf("expected ErrWouldBlock, got %v", err)
	}
}

func TestWipeDryRunAndScopedExecution(t *testing.T) {
	env, vr, _ := buildFixtureEnv(t)

	// Dry-run must not delete anything
	dry, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeAll, DryRun: true})
	if err != nil {
		t.Fatalf("Wipe dry-run failed: %v", err)
	}
	if len(dry.RemovedPaths) == 0 || len(dry.RemovedKeychain) == 0 {
		t.Fatalf("expected non-empty dry-run preview: %+v", dry)
	}
	if !pathExists(filepath.Join(env.AppGroupDir, "bank.json")) {
		t.Fatalf("dry-run deleted bank.json")
	}

	// Scoped bank wipe removes bank.json but keeps activity.jsonl
	rep, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeBank})
	if err != nil {
		t.Fatalf("Wipe bank failed: %v", err)
	}
	if pathExists(filepath.Join(env.AppGroupDir, "bank.json")) {
		t.Errorf("bank.json still exists after bank wipe")
	}
	if !pathExists(filepath.Join(env.AppGroupDir, "activity.jsonl")) {
		t.Errorf("activity.jsonl was removed by bank-only wipe")
	}
	if len(rep.RemovedPaths) == 0 {
		t.Errorf("expected removed bank paths")
	}

	// Keychain wipe deletes profile + model keys
	if _, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeKeychain}); err != nil {
		t.Fatalf("Wipe keychain failed: %v", err)
	}
	if len(vr.items) != 0 {
		t.Errorf("expected all keychain items deleted, remaining: %v", vr.items)
	}
}

func TestUninstallDryRunAndExecutionPreservesUnrelatedManifests(t *testing.T) {
	env, vr, cr := buildFixtureEnv(t)
	unrelated := filepath.Join(filepath.Dir(env.NativeMessagingManifests[0]), "com.other.unrelated.json")

	// Dry-run lists all artifacts without touching disk
	dry, err := Uninstall(context.Background(), env, UninstallOptions{DryRun: true})
	if err != nil {
		t.Fatalf("Uninstall dry-run failed: %v", err)
	}
	if len(dry.LaunchAgents) == 0 || len(dry.NativeMessagingManifests) != 2 || len(dry.KeychainItems) == 0 ||
		len(dry.AppGroupPaths) == 0 || len(dry.CLIPaths) == 0 || len(dry.RKBPaths) == 0 {
		t.Fatalf("dry-run missing expected sections: %+v", dry)
	}
	if !pathExists(env.ConfigPath) || !pathExists(env.NativeMessagingManifests[0]) {
		t.Fatalf("dry-run modified disk state")
	}

	// Real uninstall with IncludeRKB
	rep, err := Uninstall(context.Background(), env, UninstallOptions{IncludeRKB: true})
	if err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if len(rep.ManualSteps) == 0 {
		t.Errorf("expected manual browser extension removal steps")
	}
	if pathExists(env.ConfigPath) || pathExists(env.StateDir) || pathExists(env.AppGroupDir) {
		t.Errorf("expected CLI config, state, and App Group to be deleted")
	}
	for _, m := range env.NativeMessagingManifests {
		if pathExists(m) {
			t.Errorf("expected Vani manifest %s to be deleted", m)
		}
	}
	if !pathExists(unrelated) {
		t.Errorf("unrelated NativeMessagingHosts manifest was deleted!")
	}
	if len(vr.items) != 0 {
		t.Errorf("expected Keychain items deleted, remaining: %v", vr.items)
	}
	if pathExists(env.RKBConfigPath) {
		t.Errorf("expected rkb config to be deleted with IncludeRKB")
	}
	// Verify launchctl bootout and defaults delete were invoked
	var sawLaunchctl, sawDefaults bool
	for _, c := range cr.calls {
		if len(c) > 0 && c[0] == "/bin/launchctl" {
			sawLaunchctl = true
		}
		if len(c) > 0 && c[0] == "/usr/bin/defaults" && slices.Contains(c, UserDefaultsDomain) {
			sawDefaults = true
		}
	}
	if !sawLaunchctl || !sawDefaults {
		t.Errorf("expected launchctl and defaults calls, got: %v", cr.calls)
	}
}

func TestExecCmdRunnerRejectsUnsupportedCommand(t *testing.T) {
	if _, err := (execCmdRunner{}).Run(context.Background(), "/bin/sh", "-c", "echo nope"); err == nil {
		t.Fatalf("expected unsupported command to be rejected")
	}
}

func TestExportRejectsAliasedSourcePath(t *testing.T) {
	env, _, _ := buildFixtureEnv(t)
	orig, err := os.ReadFile(env.ConfigPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if _, err := Export(context.Background(), env, ExportOptions{OutPath: env.ConfigPath}); err == nil {
		t.Fatalf("expected Export to reject --out aliasing config.json")
	}
	after, err := os.ReadFile(env.ConfigPath)
	if err != nil {
		t.Fatalf("read config after failed export: %v", err)
	}
	if string(after) != string(orig) {
		t.Fatalf("source config.json was modified on rejected aliased export")
	}
}

func TestWipeRKBResolvesCustomConfigAndRejectsOutsideRoot(t *testing.T) {
	env, _, _ := buildFixtureEnv(t)
	customBank := filepath.Join(env.RKBRoot, "sub", "custom-bank.json")
	if err := os.MkdirAll(filepath.Dir(customBank), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(customBank, []byte(`{"custom":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.RKBConfigPath, []byte(`{"bank":"sub/custom-bank.json"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeRKB}); err != nil {
		t.Fatalf("Wipe rkb failed: %v", err)
	}
	if pathExists(customBank) {
		t.Errorf("expected custom configured rkb bank %s to be deleted before config removal", customBank)
	}
	if pathExists(env.RKBConfigPath) {
		t.Errorf("expected rkb config %s to be deleted", env.RKBConfigPath)
	}

	// Now verify a config pointing outside RKBRoot is rejected without deleting outside files.
	outside := filepath.Join(t.TempDir(), "keep.txt")
	if err := os.WriteFile(outside, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.RKBConfigPath, []byte(`{"bank":"`+filepath.ToSlash(outside)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Wipe(context.Background(), env, WipeOptions{Scope: ScopeRKB}); err == nil {
		t.Fatalf("expected Wipe rkb to refuse deleting path outside rkb root")
	}
	if !pathExists(outside) {
		t.Errorf("outside file %s was deleted!", outside)
	}
}

