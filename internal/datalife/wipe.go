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

	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/vault"
)

// WipeOptions configures a scoped data wipe.
type WipeOptions struct {
	Scope       string
	DryRun      bool
	LockTimeout time.Duration
}

// Keychain item outcomes. A planned item is a dry run's; absent means the
// item was not there; skipped and failed items were NOT removed.
const (
	KeychainRemoved = "removed"
	KeychainAbsent  = "absent"
	KeychainSkipped = "skipped"
	KeychainFailed  = "failed"
	KeychainPlanned = "planned"
)

// KeychainResult is the outcome for one Keychain item. Reason never carries a value.
type KeychainResult struct {
	Item   string `json:"item"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// WipeReport summarizes what a wipe removed (or would remove in DryRun mode).
type WipeReport struct {
	Scope        string           `json:"scope"`
	DryRun       bool             `json:"dry_run"`
	RemovedPaths []string         `json:"removed_paths"`
	Keychain     []KeychainResult `json:"keychain"`
	Warnings     []string         `json:"warnings,omitempty"`
}

// KeychainCount returns how many Keychain items have status.
func (r WipeReport) KeychainCount(status string) int {
	n := 0
	for _, k := range r.Keychain {
		if k.Status == status {
			n++
		}
	}
	return n
}

// ErrWipeIncomplete means a wipe left something it was asked to remove.
var ErrWipeIncomplete = errors.New("datalife: the wipe did not remove everything it was asked to")

// Wipe deletes selected personal-data stores. Before any deletion it requires
// each directory it will touch to be shown Vani's own (ownedDir); a refusal
// removes nothing. Each store's lock is held across its deletes. rkb data is
// not a scope. When DryRun is true nothing on disk or in the Keychain changes.
// A Keychain item that fails is reported and makes the returned error wrap
// ErrWipeIncomplete; the report is still returned.
func Wipe(ctx context.Context, env Env, opts WipeOptions) (WipeReport, error) {
	if !ValidScope(opts.Scope) {
		return WipeReport{}, fmt.Errorf("datalife: unknown wipe scope %q (want one of: %s)", opts.Scope, strings.Join(AllScopes, ", "))
	}
	timeout := opts.LockTimeout
	if timeout <= 0 {
		timeout = DefaultLockTimeout
	}
	report := WipeReport{Scope: opts.Scope, DryRun: opts.DryRun, RemovedPaths: []string{}, Keychain: []KeychainResult{}}

	scopes := []string{opts.Scope}
	if opts.Scope == ScopeAll {
		scopes = []string{ScopeBank, ScopeActivity, ScopeJobs, ScopeLetters, ScopeResumes, ScopeKeychain}
	}
	needState, needGroup := false, false
	for _, sc := range scopes {
		switch sc {
		case ScopeJobs:
			needState = true
		case ScopeBank, ScopeActivity:
			needGroup = true
		case ScopeLetters, ScopeResumes:
			needState, needGroup = true, true
		}
	}
	// Check every root before the first delete, so a refusal is all-or-nothing.
	var stateOK, groupOK bool
	var err error
	if needState {
		if stateOK, err = env.ownedState(); err != nil {
			return report, err
		}
	}
	if needGroup {
		if groupOK, err = env.ownedAppGroup(); err != nil {
			return report, err
		}
	}

	var keychainErr error
	for _, sc := range scopes {
		switch sc {
		case ScopeBank:
			err = wipeNamed(ctx, env.AppGroupDir, groupOK, "bank.lock", opts.DryRun, timeout, &report,
				"bank.json", "bank.pre-import.json", "bank-identifying-words.json", "bank.sqlite", "bank.sqlite-wal", "bank.sqlite-shm", "contacts-copied")
		case ScopeActivity:
			err = wipeNamed(ctx, env.AppGroupDir, groupOK, "bank.lock", opts.DryRun, timeout, &report,
				"activity.jsonl", "activity.1.jsonl")
		case ScopeJobs:
			err = wipeJobs(ctx, env, stateOK, opts.DryRun, timeout, &report)
		case ScopeLetters:
			err = wipeAttachments(ctx, env, stateOK, groupOK, "letters", "covers", opts.DryRun, timeout, &report)
		case ScopeResumes:
			err = wipeAttachments(ctx, env, stateOK, groupOK, "resumes", "resumes", opts.DryRun, timeout, &report)
		case ScopeKeychain:
			keychainErr = wipeKeychain(ctx, env, opts.DryRun, &report)
		}
		if err != nil {
			return finishWipe(report), err
		}
	}
	return finishWipe(report), keychainErr
}

func finishWipe(r WipeReport) WipeReport {
	slices.Sort(r.RemovedPaths)
	return r
}

// lockedDo takes dir/lockName (when dir exists and this is not a dry run),
// runs do while it is held, and releases it.
func lockedDo(ctx context.Context, dir, lockName string, dryRun bool, timeout time.Duration, do func() error) error {
	if dryRun || !pathExists(dir) {
		return do()
	}
	lctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	lock, err := filelock.Acquire(lctx, filepath.Join(dir, lockName))
	if err != nil {
		return fmt.Errorf("datalife: lock %s: %w", filepath.Join(dir, lockName), err)
	}
	defer func() { _ = lock.Release() }()
	return do()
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

// removeContents removes every entry of dir except keep (a lock file that is
// held while this runs, so it must survive), and not dir itself.
func removeContents(dir, keep string, dryRun bool, report *WipeReport) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("datalife: read %s: %w", dir, err)
	}
	for _, e := range entries {
		if e.Name() == keep {
			continue
		}
		if err := removeTarget(filepath.Join(dir, e.Name()), dryRun, report); err != nil {
			return err
		}
	}
	return nil
}

// wipeNamed removes fixed file names under the owned App Group directory,
// holding lockName across the deletes.
func wipeNamed(ctx context.Context, dir string, owned bool, lockName string, dryRun bool, timeout time.Duration, report *WipeReport, names ...string) error {
	if !owned {
		return nil
	}
	return lockedDo(ctx, dir, lockName, dryRun, timeout, func() error {
		for _, name := range names {
			if err := removeTarget(filepath.Join(dir, name), dryRun, report); err != nil {
				return err
			}
		}
		return nil
	})
}

func wipeJobs(ctx context.Context, env Env, owned, dryRun bool, timeout time.Duration, report *WipeReport) error {
	if !owned {
		return nil
	}
	ledgerDir := filepath.Join(env.StateDir, "ledger")
	return lockedDo(ctx, ledgerDir, "lock", dryRun, timeout, func() error {
		// The ledger's own lock is held, so it stays; its other files go.
		if err := removeContents(ledgerDir, "lock", dryRun, report); err != nil {
			return err
		}
		for _, name := range []string{"marks", "tracks", "runs", "eval", "export", "boards", "identifying-words.txt"} {
			if err := removeTarget(filepath.Join(env.StateDir, name), dryRun, report); err != nil {
				return err
			}
		}
		return nil
	})
}

// wipeAttachments empties <group>/<groupSub> under its index.lock, and removes
// <state>/<stateSub>. The directory keeps its lock file while it is held.
func wipeAttachments(ctx context.Context, env Env, stateOK, groupOK bool, groupSub, stateSub string, dryRun bool, timeout time.Duration, report *WipeReport) error {
	if groupOK {
		dir := filepath.Join(env.AppGroupDir, groupSub)
		err := lockedDo(ctx, dir, "index.lock", dryRun, timeout, func() error {
			return removeContents(dir, "index.lock", dryRun, report)
		})
		if err != nil {
			return err
		}
	}
	if stateOK {
		if err := removeTarget(filepath.Join(env.StateDir, stateSub), dryRun, report); err != nil {
			return err
		}
	}
	return nil
}

// wipeKeychain deletes the profile and model-key items, each call bounded by
// vault.ModelKeyTimeout. After one timeout the rest are not attempted, so a
// prompt nobody answers costs one bound, not one per item.
func wipeKeychain(ctx context.Context, env Env, dryRun bool, report *WipeReport) error {
	type item struct {
		name string
		del  func(context.Context) error
	}
	var items []item
	for _, key := range vault.Allowed() {
		key := key
		items = append(items, item{"vani/" + key, func(c context.Context) error { return env.Vault.Delete(c, key) }})
	}
	for _, svc := range vault.ModelServices() {
		svc := svc
		items = append(items, item{svc, func(c context.Context) error { return env.Vault.DeleteModelKey(c, svc, env.Account) }})
	}

	timedOut := false
	failed := 0
	for _, it := range items {
		res := KeychainResult{Item: it.name}
		switch {
		case env.NoKeychain:
			res.Status, res.Reason = KeychainSkipped, "VANI_NO_KEYCHAIN is set"
		case env.Vault == nil:
			res.Status, res.Reason = KeychainSkipped, "no Keychain access in this build"
		case env.Account == "" && !strings.HasPrefix(it.name, "vani/"):
			res.Status, res.Reason = KeychainSkipped, "the login name is unknown"
		case dryRun:
			res.Status = KeychainPlanned
		case timedOut:
			res.Status, res.Reason = KeychainFailed, "not attempted: an earlier Keychain call timed out"
		default:
			cctx, cancel := context.WithTimeout(ctx, vault.ModelKeyTimeout)
			err := it.del(cctx)
			cancel()
			switch {
			case err == nil:
				res.Status = KeychainRemoved
			case errors.Is(err, vault.ErrNotFound):
				res.Status = KeychainAbsent
			case errors.Is(err, vault.ErrNoKeychain):
				res.Status, res.Reason = KeychainSkipped, "no macOS Keychain on this platform"
			default:
				res.Status, res.Reason = KeychainFailed, err.Error()
				if errors.Is(err, vault.ErrKeychainTimeout) {
					timedOut = true
				}
			}
		}
		if res.Status == KeychainFailed {
			failed++
		}
		report.Keychain = append(report.Keychain, res)
	}
	if failed > 0 {
		return fmt.Errorf("%w: %d Keychain item(s) failed", ErrWipeIncomplete, failed)
	}
	return nil
}
