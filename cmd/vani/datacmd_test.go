package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/datalife"
	"github.com/bharathvbcr/Vani/internal/vault"
)

// denyKeychain is a security(1) that refuses every delete, so the CLI's exit
// status for a failed Keychain item can be tested without the real Keychain.
type denyKeychain struct{}

type exit51 struct{}

func (exit51) Error() string { return "exit" }
func (exit51) ExitCode() int { return 51 }

func (denyKeychain) Run(context.Context, string, ...string) ([]byte, error) { return nil, exit51{} }

// dataIso is an isoEnv whose `vani data` sees only temp directories, a
// disabled Keychain and no rkb: no real security(1), App Group or rkb.
func dataIso(t *testing.T, noKeychain bool, v *vault.Vault) (*isoEnv, datalife.Env) {
	t.Helper()
	x := newIsoEnv(t)
	root := t.TempDir()
	d := datalife.Env{
		Home:        filepath.Join(root, "home"),
		Account:     "alice",
		ConfigPath:  x.ev.configPath,
		StateDir:    x.stateDir,
		AppGroupDir: filepath.Join(root, "group", config.AppGroup(), "apply"),
		NoKeychain:  noKeychain,
		Vault:       v,
	}
	for p, c := range map[string]string{
		x.ev.configPath: `{}`,
		filepath.Join(x.stateDir, "marks", "m.json"): `{}`,
		filepath.Join(d.AppGroupDir, "bank.json"):    `{"rev":1}`,
		filepath.Join(d.Home, "keep.txt"):            "home",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	x.ev.dataEnv = func() (datalife.Env, error) { return d, nil }
	return x, d
}

func TestDataExportAndWipeCLI(t *testing.T) {
	x, d := dataIso(t, true, nil)
	outPath := filepath.Join(t.TempDir(), "vani-export.tar.gz")

	stdout, _ := x.mustCode(t, exitOK, "data", "export", "--out", outPath, "--json")
	var expResp struct {
		Out      string            `json:"out"`
		Manifest datalife.Manifest `json:"manifest"`
	}
	if err := json.Unmarshal([]byte(stdout), &expResp); err != nil {
		t.Fatalf("unmarshal data export json: %v\nstdout: %s", err, stdout)
	}
	if len(expResp.Manifest.Stores) != len(datalife.AllStores) {
		t.Fatalf("manifest has %d stores, want %d", len(expResp.Manifest.Stores), len(datalife.AllStores))
	}
	if st, err := os.Stat(outPath); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("archive stat %v err %v, want 0600", st, err)
	}

	x.mustCode(t, exitUsage, "data", "wipe", "--scope", "bank")
	x.mustCode(t, exitUsage, "data", "wipe", "--scope", "rkb", "--yes")
	x.mustCode(t, exitUsage, "data", "uninstall", "--yes")

	wipeOut, _ := x.mustCode(t, exitOK, "data", "wipe", "--scope", "all", "--dry-run", "--json")
	var rep datalife.WipeReport
	if err := json.Unmarshal([]byte(wipeOut), &rep); err != nil {
		t.Fatalf("unmarshal wipe dry-run: %v", err)
	}
	if !rep.DryRun || rep.Scope != "all" || rep.KeychainCount(datalife.KeychainSkipped) == 0 {
		t.Errorf("unexpected wipe dry-run report: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(d.AppGroupDir, "bank.json")); err != nil {
		t.Fatalf("dry-run removed the bank: %v", err)
	}

	x.mustCode(t, exitOK, "data", "wipe", "--scope", "bank", "--yes")
	if _, err := os.Stat(filepath.Join(d.AppGroupDir, "bank.json")); err == nil {
		t.Fatal("wipe --scope bank left the bank")
	}
	if _, err := os.Stat(filepath.Join(d.Home, "keep.txt")); err != nil {
		t.Fatal("home data was removed")
	}
}

// A Keychain item that could not be removed must not exit 0.
func TestDataWipeKeychainFailureExitsNonZero(t *testing.T) {
	x, _ := dataIso(t, false, vault.NewWithRunner(denyKeychain{}))
	code, stdout, stderr := x.do("data", "wipe", "--scope", "keychain", "--yes", "--json")
	if code == exitOK {
		t.Fatalf("exit 0 although every Keychain delete failed\nstdout: %s\nstderr: %s", stdout, stderr)
	}
	var rep datalife.WipeReport
	if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
		t.Fatalf("the report must still be written: %v\n%s", err, stdout)
	}
	if rep.KeychainCount(datalife.KeychainFailed) == 0 || rep.KeychainCount(datalife.KeychainRemoved) != 0 {
		t.Errorf("failed items reported as removed: %+v", rep.Keychain)
	}
}

func TestDataWipeRefusesHomeAsStateDir(t *testing.T) {
	x, d := dataIso(t, true, nil)
	d.StateDir = d.Home
	x.ev.dataEnv = func() (datalife.Env, error) { return d, nil }
	code, _, stderr := x.do("data", "wipe", "--scope", "jobs", "--yes")
	if code == exitOK || !strings.Contains(stderr, "not shown to be Vani's own") {
		t.Fatalf("exit %d, stderr %q; want a refusal", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(d.Home, "keep.txt")); err != nil {
		t.Fatal("home data was removed")
	}
}

func TestDataFailsWhenHomeIsUnknown(t *testing.T) {
	x := newIsoEnv(t)
	x.ev.dataEnv = func() (datalife.Env, error) {
		return datalife.DefaultEnv(func(string) string { return "" }, "", "", "")
	}
	if code, _, _ := x.do("data", "wipe", "--scope", "jobs", "--yes"); code == exitOK {
		t.Fatal("wipe ran with no home directory")
	}
	if code, _, _ := x.do("data", "export", "--out", filepath.Join(t.TempDir(), "o.tar.gz")); code == exitOK {
		t.Fatal("export ran with no home directory")
	}
}
