package datalife

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/bharathvbcr/Vani/internal/vault"
)

// UninstallOptions configures a clean uninstall.
type UninstallOptions struct {
	DryRun      bool
	IncludeRKB  bool
	RKBRoot     string
	LockTimeout time.Duration
}

// UninstallReport details every system artifact removed (or planned for removal
// under DryRun) and the final manual browser extension removal steps.
type UninstallReport struct {
	DryRun                   bool     `json:"dry_run"`
	LaunchAgents             []string `json:"launch_agents"`
	NativeMessagingManifests []string `json:"native_messaging_manifests"`
	KeychainItems            []string `json:"keychain_items"`
	AppGroupPaths            []string `json:"app_group_paths"`
	CLIPaths                 []string `json:"cli_paths"`
	UserDefaultsDomain       string   `json:"user_defaults_domain"`
	RKBPaths                 []string `json:"rkb_paths"`
	Warnings                 []string `json:"warnings,omitempty"`
	ManualSteps              []string `json:"manual_steps"`
}

// Uninstall removes LaunchAgents, Vani-owned NativeMessagingHosts manifests,
// Vani Keychain items, App Group files, CLI config and state, UserDefaults, and
// optional rkb data. When DryRun is true, every planned target is listed without
// modifying disk state, launchd, or Keychain.
func Uninstall(ctx context.Context, env Env, opts UninstallOptions) (UninstallReport, error) {
	timeout := opts.LockTimeout
	if timeout <= 0 {
		timeout = DefaultLockTimeout
	}
	rkbRoot := opts.RKBRoot
	if rkbRoot == "" {
		rkbRoot = env.RKBRoot
	}

	report := UninstallReport{
		DryRun:                   opts.DryRun,
		LaunchAgents:             []string{},
		NativeMessagingManifests: []string{},
		KeychainItems:            []string{},
		AppGroupPaths:            []string{},
		CLIPaths:                 []string{},
		UserDefaultsDomain:       env.UserDefaultsDomain,
		RKBPaths:                 []string{},
		ManualSteps: []string{
			"Chrome / Chromium: open chrome://extensions, locate Vani Apply, and click Remove.",
			"Safari: open Safari > Settings > Extensions, disable Vani Apply, then move /Applications/Vani Apply.app to Trash.",
		},
	}

	// 1. LaunchAgents: dev.vbcr.vani.apply.agent.plist, dev.vbcr.vani.schedule.agent.plist, dev.vani.daemon.plist
	for _, label := range LaunchAgentLabels() {
		report.LaunchAgents = append(report.LaunchAgents, label)
		if !opts.DryRun && env.goos() == "darwin" {
			target := fmt.Sprintf("gui/%s/%s", strconv.Itoa(os.Getuid()), label)
			_, _ = env.cmd().Run(ctx, "/bin/launchctl", "bootout", target)
		}
	}
	for _, plist := range env.LaunchAgentPlistPaths() {
		report.LaunchAgents = append(report.LaunchAgents, plist)
		if !opts.DryRun && pathExists(plist) {
			if err := os.Remove(plist); err != nil && !errors.Is(err, os.ErrNotExist) {
				report.Warnings = append(report.Warnings, fmt.Sprintf("launchagent %s: %v", plist, err))
			}
		}
	}

	// 2. NativeMessagingHosts: ONLY delete Vani-owned dev.vbcr.vani_apply.json manifests.
	for _, manifest := range env.NativeMessagingManifests {
		if filepath.Base(manifest) != NativeHostManifest {
			continue
		}
		report.NativeMessagingManifests = append(report.NativeMessagingManifests, manifest)
		if !opts.DryRun && pathExists(manifest) {
			if err := os.Remove(manifest); err != nil && !errors.Is(err, os.ErrNotExist) {
				report.Warnings = append(report.Warnings, fmt.Sprintf("manifest %s: %v", manifest, err))
			}
		}
	}

	// 3. Keychain items: vani profile keys + model/board API keys.
	for _, key := range vault.Allowed() {
		item := "vani/" + key
		report.KeychainItems = append(report.KeychainItems, item)
		if !opts.DryRun && !env.NoKeychain && env.Vault != nil {
			if err := env.Vault.Delete(ctx, key); err != nil && !errors.Is(err, vault.ErrNoKeychain) {
				report.Warnings = append(report.Warnings, fmt.Sprintf("keychain %s: %v", item, err))
			}
		}
	}
	for _, svc := range vault.ModelServices() {
		report.KeychainItems = append(report.KeychainItems, svc)
		if !opts.DryRun && !env.NoKeychain && env.Vault != nil && env.Account != "" {
			if err := env.Vault.DeleteModelKey(ctx, svc, env.Account); err != nil && !errors.Is(err, vault.ErrNoKeychain) {
				report.Warnings = append(report.Warnings, fmt.Sprintf("keychain %s: %v", svc, err))
			}
		}
	}

	// 4. App Group files (acquire bank.lock before removal when present).
	if env.AppGroupDir != "" {
		report.AppGroupPaths = append(report.AppGroupPaths, env.AppGroupDir)
		if !opts.DryRun && pathExists(env.AppGroupDir) {
			lock, err := acquireIfDirExists(ctx, env.AppGroupDir, "bank.lock", timeout)
			if err != nil {
				return report, err
			}
			if lock != nil {
				lock.Release()
			}
			if err := os.RemoveAll(env.AppGroupDir); err != nil {
				return report, fmt.Errorf("datalife: remove app group %s: %w", env.AppGroupDir, err)
			}
		}
	}
	if env.AppGroupRoot != "" && env.AppGroupRoot != env.AppGroupDir {
		report.AppGroupPaths = append(report.AppGroupPaths, env.AppGroupRoot)
		if !opts.DryRun && pathExists(env.AppGroupRoot) {
			if err := os.RemoveAll(env.AppGroupRoot); err != nil {
				return report, fmt.Errorf("datalife: remove app group root %s: %w", env.AppGroupRoot, err)
			}
		}
	}

	// 5. CLI config and state directory (acquire ledger lock before removal when present).
	if env.ConfigPath != "" {
		report.CLIPaths = append(report.CLIPaths, env.ConfigPath)
		if !opts.DryRun && pathExists(env.ConfigPath) {
			if err := os.Remove(env.ConfigPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return report, fmt.Errorf("datalife: remove config %s: %w", env.ConfigPath, err)
			}
		}
	}
	if env.StateDir != "" {
		report.CLIPaths = append(report.CLIPaths, env.StateDir)
		if !opts.DryRun && pathExists(env.StateDir) {
			ledgerDir := filepath.Join(env.StateDir, "ledger")
			lock, err := acquireIfDirExists(ctx, ledgerDir, "lock", timeout)
			if err != nil {
				return report, err
			}
			if lock != nil {
				lock.Release()
			}
			if err := os.RemoveAll(env.StateDir); err != nil {
				return report, fmt.Errorf("datalife: remove state dir %s: %w", env.StateDir, err)
			}
		}
	}

	// 6. UserDefaults domain (dev.vbcr.vani.apply)
	if !opts.DryRun && env.goos() == "darwin" && env.UserDefaultsDomain != "" {
		_, _ = env.cmd().Run(ctx, "/usr/bin/defaults", "delete", env.UserDefaultsDomain)
	}

	// 7. Optional rkb data (always listed in dry-run if present or requested; deleted when IncludeRKB is true)
	rkbTargets := collectRKBTargets(env, rkbRoot)
	if opts.IncludeRKB || opts.DryRun {
		report.RKBPaths = append(report.RKBPaths, rkbTargets...)
	}
	if opts.IncludeRKB && !opts.DryRun {
		var wr WipeReport
		if err := wipeRKB(ctx, env, rkbRoot, false, timeout, &wr); err != nil {
			return report, err
		}
	}

	return report, nil
}

func collectRKBTargets(env Env, rkbRoot string) []string {
	var out []string
	if env.RKBConfigPath != "" {
		out = append(out, env.RKBConfigPath)
	}
	if rkbRoot != "" {
		bankPath, resumesDir, verifyPath := resolveRKBPaths(rkbRoot, env.RKBConfigPath)
		out = append(out, bankPath, resumesDir, verifyPath)
	}
	return out
}
