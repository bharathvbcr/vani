package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/datalife"
)

func TestDataExportWipeUninstallCLI(t *testing.T) {
	x := newIsoEnv(t)
	outPath := filepath.Join(t.TempDir(), "vani-export.tar.gz")

	// Export with --json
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
	st, err := os.Stat(outPath)
	if err != nil {
		t.Fatalf("stat archive: %v", err)
	}
	if got := st.Mode().Perm(); got != 0o600 {
		t.Errorf("archive permissions = %o, want 0600", got)
	}

	// Wipe without --dry-run or --yes must exit usage (2)
	x.mustCode(t, exitUsage, "data", "wipe", "--scope", "bank")

	// Wipe with --dry-run succeeds
	wipeOut, _ := x.mustCode(t, exitOK, "data", "wipe", "--scope", "all", "--dry-run", "--json")
	var wipeRep datalife.WipeReport
	if err := json.Unmarshal([]byte(wipeOut), &wipeRep); err != nil {
		t.Fatalf("unmarshal wipe dry-run: %v", err)
	}
	if !wipeRep.DryRun || wipeRep.Scope != "all" {
		t.Errorf("unexpected wipe dry-run report: %+v", wipeRep)
	}

	// Uninstall without --dry-run or --yes must exit usage (2)
	x.mustCode(t, exitUsage, "data", "uninstall")

	// Uninstall with --dry-run lists all sections without modifying disk
	unOut, _ := x.mustCode(t, exitOK, "data", "uninstall", "--dry-run", "--json")
	var unRep datalife.UninstallReport
	if err := json.Unmarshal([]byte(unOut), &unRep); err != nil {
		t.Fatalf("unmarshal uninstall dry-run: %v", err)
	}
	if !unRep.DryRun || len(unRep.LaunchAgents) == 0 || len(unRep.NativeMessagingManifests) == 0 ||
		len(unRep.KeychainItems) == 0 || len(unRep.ManualSteps) == 0 {
		t.Errorf("uninstall dry-run missing expected sections: %+v", unRep)
	}
	if !strings.Contains(strings.Join(unRep.LaunchAgents, ","), "dev.vbcr.vani.apply.agent") {
		t.Errorf("uninstall dry-run missing apply agent: %v", unRep.LaunchAgents)
	}
}
