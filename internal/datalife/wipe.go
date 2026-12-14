package datalife

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/vault"
)

// WipeOptions configures a scoped data wipe.
type WipeOptions struct {
	Scope       string
	DryRun      bool
	RKBRoot     string
	LockTimeout time.Duration
}

// WipeReport summarizes what a wipe removed (or would remove in DryRun mode).
type WipeReport struct {
	Scope           string   `json:"scope"`
	DryRun          bool     `json:"dry_run"`
	RemovedPaths    []string `json:"removed_paths"`
	RemovedKeychain []string `json:"removed_keychain"`
	Warnings        []string `json:"warnings,omitempty"`
}

// Wipe deletes selected personal-data stores safely, acquiring locks before
// modifying active files. When DryRun is true, nothing on disk or in Keychain
// is modified.
func Wipe(ctx context.Context, env Env, opts WipeOptions) (WipeReport, error) {
	if !ValidScope(opts.Scope) {
		return WipeReport{}, fmt.Errorf("datalife: unknown wipe scope %q (want one of: %s)", opts.Scope, strings.Join(AllScopes, ", "))
	}
	timeout := opts.LockTimeout
	if timeout <= 0 {
		timeout = DefaultLockTimeout
	}
	rkbRoot := opts.RKBRoot
	if rkbRoot == "" {
		rkbRoot = env.RKBRoot
	}

	report := WipeReport{
		Scope:           opts.Scope,
		DryRun:          opts.DryRun,
		RemovedPaths:    []string{},
		RemovedKeychain: []string{},
	}

	scopes := []string{opts.Scope}
	if opts.Scope == ScopeAll {
		scopes = []string{ScopeBank, ScopeActivity, ScopeJobs, ScopeLetters, ScopeResumes, ScopeKeychain, ScopeRKB}
	}

	for _, sc := range scopes {
		switch sc {
		case ScopeBank:
			if err := wipeBank(ctx, env, opts.DryRun, timeout, &report); err != nil {
				return report, err
			}
		case ScopeActivity:
			if err := wipeActivity(ctx, env, opts.DryRun, timeout, &report); err != nil {
				return report, err
			}
		case ScopeJobs:
			if err := wipeJobs(ctx, env, opts.DryRun, timeout, &report); err != nil {
				return report, err
			}
		case ScopeLetters:
			if err := wipeLetters(ctx, env, opts.DryRun, timeout, &report); err != nil {
				return report, err
			}
		case ScopeResumes:
			if err := wipeResumes(ctx, env, opts.DryRun, timeout, &report); err != nil {
				return report, err
			}
		case ScopeKeychain:
			if err := wipeKeychain(ctx, env, opts.DryRun, &report); err != nil {
				return report, err
			}
		case ScopeRKB:
			if err := wipeRKB(ctx, env, rkbRoot, opts.DryRun, timeout, &report); err != nil {
				return report, err
			}
		}
	}

	slices.Sort(report.RemovedPaths)
	slices.Sort(report.RemovedKeychain)
	return report, nil
}

func removeTarget(path string, dryRun bool, report *WipeReport) error {
	if !pathExists(path) {
		return nil
	}
	report.RemovedPaths = append(report.RemovedPaths, path)
	if dryRun {
		return nil
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("datalife: remove %s: %w", path, err)
	}
	return nil
}

func wipeBank(ctx context.Context, env Env, dryRun bool, timeout time.Duration, report *WipeReport) error {
	if env.AppGroupDir == "" || !pathExists(env.AppGroupDir) {
		return nil
	}
	if !dryRun {
		lock, err := acquireIfDirExists(ctx, env.AppGroupDir, "bank.lock", timeout)
		if err != nil {
			return err
		}
		if lock != nil {
			defer lock.Release()
		}
	}
	for _, name := range []string{"bank.json", "bank.pre-import.json", "bank.sqlite", "bank.sqlite-wal", "bank.sqlite-shm", "contacts-copied"} {
		if err := removeTarget(filepath.Join(env.AppGroupDir, name), dryRun, report); err != nil {
			return err
		}
	}
	return nil
}

func wipeActivity(ctx context.Context, env Env, dryRun bool, timeout time.Duration, report *WipeReport) error {
	if env.AppGroupDir == "" || !pathExists(env.AppGroupDir) {
		return nil
	}
	if !dryRun {
		lock, err := acquireIfDirExists(ctx, env.AppGroupDir, "bank.lock", timeout)
		if err != nil {
			return err
		}
		if lock != nil {
			defer lock.Release()
		}
	}
	for _, name := range []string{"activity.jsonl", "activity.1.jsonl"} {
		if err := removeTarget(filepath.Join(env.AppGroupDir, name), dryRun, report); err != nil {
			return err
		}
	}
	return nil
}

func wipeJobs(ctx context.Context, env Env, dryRun bool, timeout time.Duration, report *WipeReport) error {
	if env.StateDir == "" || !pathExists(env.StateDir) {
		return nil
	}
	ledgerDir := filepath.Join(env.StateDir, "ledger")
	if !dryRun {
		lock, err := acquireIfDirExists(ctx, ledgerDir, "lock", timeout)
		if err != nil {
			return err
		}
		if lock != nil {
			defer lock.Release()
		}
	}
	for _, name := range []string{"ledger", "marks", "tracks", "runs", "eval", "export", "boards", "identifying-words.txt"} {
		if err := removeTarget(filepath.Join(env.StateDir, name), dryRun, report); err != nil {
			return err
		}
	}
	return nil
}

func wipeLetters(ctx context.Context, env Env, dryRun bool, timeout time.Duration, report *WipeReport) error {
	if env.AppGroupDir != "" {
		dir := filepath.Join(env.AppGroupDir, "letters")
		if pathExists(dir) {
			if !dryRun {
				lock, err := acquireIfDirExists(ctx, dir, "index.lock", timeout)
				if err != nil {
					return err
				}
				if lock != nil {
					defer lock.Release()
				}
			}
			if err := removeTarget(dir, dryRun, report); err != nil {
				return err
			}
		}
	}
	if env.StateDir != "" {
		if err := removeTarget(filepath.Join(env.StateDir, "covers"), dryRun, report); err != nil {
			return err
		}
	}
	return nil
}

func wipeResumes(ctx context.Context, env Env, dryRun bool, timeout time.Duration, report *WipeReport) error {
	if env.AppGroupDir != "" {
		dir := filepath.Join(env.AppGroupDir, "resumes")
		if pathExists(dir) {
			if !dryRun {
				lock, err := acquireIfDirExists(ctx, dir, "index.lock", timeout)
				if err != nil {
					return err
				}
				if lock != nil {
					defer lock.Release()
				}
			}
			if err := removeTarget(dir, dryRun, report); err != nil {
				return err
			}
		}
	}
	if env.StateDir != "" {
		if err := removeTarget(filepath.Join(env.StateDir, "resumes"), dryRun, report); err != nil {
			return err
		}
	}
	return nil
}

func wipeKeychain(ctx context.Context, env Env, dryRun bool, report *WipeReport) error {
	for _, key := range vault.Allowed() {
		item := "vani/" + key
		report.RemovedKeychain = append(report.RemovedKeychain, item)
		if dryRun || env.NoKeychain || env.Vault == nil {
			continue
		}
		if err := env.Vault.Delete(ctx, key); err != nil && !errors.Is(err, vault.ErrNoKeychain) {
			report.Warnings = append(report.Warnings, fmt.Sprintf("keychain %s: %v", item, err))
		}
	}
	for _, svc := range vault.ModelServices() {
		report.RemovedKeychain = append(report.RemovedKeychain, svc)
		if dryRun || env.NoKeychain || env.Vault == nil || env.Account == "" {
			continue
		}
		if err := env.Vault.DeleteModelKey(ctx, svc, env.Account); err != nil && !errors.Is(err, vault.ErrNoKeychain) {
			report.Warnings = append(report.Warnings, fmt.Sprintf("keychain %s: %v", svc, err))
		}
	}
	return nil
}

func isWithinRoot(root, target string) bool {
	if root == "" || target == "" {
		return false
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	if r, err := filepath.EvalSymlinks(rootAbs); err == nil {
		rootAbs = r
	}
	if t, err := filepath.EvalSymlinks(targetAbs); err == nil {
		targetAbs = t
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func wipeRKB(ctx context.Context, env Env, rkbRoot string, dryRun bool, timeout time.Duration, report *WipeReport) error {
	var bankPath, resumesDir, verifyPath string
	hasRoot := rkbRoot != "" && pathExists(rkbRoot)
	if hasRoot {
		bankPath, resumesDir, verifyPath = resolveRKBPaths(rkbRoot, env.RKBConfigPath)
		for _, p := range []string{bankPath, resumesDir, verifyPath} {
			if p != "" && !isWithinRoot(rkbRoot, p) {
				return fmt.Errorf("datalife: refusing to wipe rkb path %s outside rkb root %s", p, rkbRoot)
			}
		}
	}
	if hasRoot {
		for _, p := range []string{bankPath, verifyPath} {
			if !pathExists(p) {
				continue
			}
			if !dryRun {
				lock, err := acquireIfDirExists(ctx, filepath.Dir(p), filepath.Base(p)+".lock", timeout)
				if err != nil {
					return err
				}
				if lock != nil {
					err = removeTarget(p, dryRun, report)
					lock.Release()
					if err != nil {
						return err
					}
					continue
				}
			}
			if err := removeTarget(p, dryRun, report); err != nil {
				return err
			}
		}
		if err := removeTarget(resumesDir, dryRun, report); err != nil {
			return err
		}
	}
	if env.RKBConfigPath != "" {
		if err := removeTarget(env.RKBConfigPath, dryRun, report); err != nil {
			return err
		}
	}
	return nil
}
