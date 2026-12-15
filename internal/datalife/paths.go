// Package datalife implements Vani's personal-data lifecycle: one portable
// export across the personal stores, and a scoped wipe of the stores Vani owns.
// The wipe refuses any directory it cannot show to be Vani's own, and never
// touches the rkb knowledge base (rkb data wipe owns that).
package datalife

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/vault"
)

// Store identifiers included in every export manifest.
const (
	StoreCLIConfig                = "cli_config"
	StoreCLIState                 = "cli_state"
	StoreProfileVault             = "profile_vault"
	StoreAppGroupBank             = "app_group_bank"
	StoreAppGroupActivitySettings = "app_group_activity_settings"
	StoreAppGroupAttachments      = "app_group_attachments"
	StoreExtensionStorage         = "extension_storage"
	StoreRKB                      = "rkb"
)

// AllStores lists all eight personal-data stores in canonical manifest order.
var AllStores = []string{
	StoreCLIConfig,
	StoreCLIState,
	StoreProfileVault,
	StoreAppGroupBank,
	StoreAppGroupActivitySettings,
	StoreAppGroupAttachments,
	StoreExtensionStorage,
	StoreRKB,
}

// Wipe scopes supported by `vani data wipe --scope`. There is no rkb scope:
// the career repository's data is wiped only by `rkb data wipe`.
const (
	ScopeAll      = "all"
	ScopeBank     = "bank"
	ScopeActivity = "activity"
	ScopeJobs     = "jobs"
	ScopeLetters  = "letters"
	ScopeResumes  = "resumes"
	ScopeKeychain = "keychain"
)

// AllScopes lists every valid --scope value.
var AllScopes = []string{
	ScopeAll,
	ScopeBank,
	ScopeActivity,
	ScopeJobs,
	ScopeLetters,
	ScopeResumes,
	ScopeKeychain,
}

// ValidScope reports whether scope is one of AllScopes.
func ValidScope(scope string) bool {
	return slices.Contains(AllScopes, scope)
}

const (
	// DefaultLockTimeout bounds how long a lock may be waited for.
	DefaultLockTimeout = 5 * time.Second
	// DefaultRKBTimeout bounds the rkb data export subprocess.
	DefaultRKBTimeout = 2 * time.Minute
	// DefaultMaxFileBytes and DefaultMaxTotalBytes bound one export: a file or
	// total over the limit fails the export instead of shortening it.
	DefaultMaxFileBytes  int64 = 256 << 20
	DefaultMaxTotalBytes int64 = 1 << 30
)

// stateMarkers are subdirectories only a Vani state directory has; one of
// them must exist before the state directory is exported or wiped.
var stateMarkers = []string{"ledger", "marks", "runs", "boards", "eval"}

// appGroupMarkers are names only the Mac app's apply store has.
var appGroupMarkers = []string{"bank.lock", "bank.json", "bank.sqlite", "activity.jsonl", "draft-settings.json", "letters", "resumes"}

// ErrNotOwned means a directory was refused because it is not shown to be
// Vani's own: relative, the filesystem root, the home directory or one of its
// ancestors, or without a Vani marker.
var ErrNotOwned = errors.New("datalife: refusing a directory that is not shown to be Vani's own")

// CmdRunner executes external commands (rkb). Tests fake it.
type CmdRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type execCmdRunner struct{}

// Run runs only the rkb binary. Stderr is dropped: it could echo personal text.
func (execCmdRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if filepath.Base(name) != "rkb" {
		return nil, fmt.Errorf("datalife: unsupported command %q", name)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 5 * time.Second
	return cmd.Output()
}

// Env holds resolved paths and injectable dependencies for lifecycle operations.
type Env struct {
	Home                string
	Account             string
	ConfigPath          string
	StateDir            string
	AppGroupDir         string
	RKBRoot             string
	RKBBinary           string
	ExtensionExportPath string
	NoKeychain          bool
	Vault               *vault.Vault
	Cmd                 CmdRunner
	Now                 func() time.Time
}

// DefaultEnv constructs an Env from the current environment and resolved CLI
// paths. The App Group is the build's (config.AppGroup), never a literal.
// It fails when the home directory is unknown: every destructive path check
// is relative to it.
func DefaultEnv(getenv func(string) string, home, configPath, stateDir string) (Env, error) {
	if home == "" || !filepath.IsAbs(home) {
		return Env{}, errors.New("datalife: the home directory is unknown, so no path can be shown safe to remove")
	}
	appGroupDir := filepath.Join(home, "Library", "Group Containers", config.AppGroup(), "apply")
	if v := getenv("VANI_APPLY_STORE_DIR"); v != "" {
		appGroupDir = v
	}
	account := getenv("USER")
	if account == "" {
		if u, err := user.Current(); err == nil {
			account = u.Username
		}
	}
	var rkbBin string
	if p, err := exec.LookPath("rkb"); err == nil {
		rkbBin = p
	}
	return Env{
		Home:        home,
		Account:     account,
		ConfigPath:  configPath,
		StateDir:    stateDir,
		AppGroupDir: appGroupDir,
		RKBRoot:     getenv("RKB_CODE_ROOT"),
		RKBBinary:   rkbBin,
		// Any non-empty value, as cmd/vani/keychain.go reads it.
		NoKeychain: getenv("VANI_NO_KEYCHAIN") != "",
		Vault:      vault.New(),
		Cmd:        execCmdRunner{},
		Now:        time.Now,
	}, nil
}

func (e Env) cmd() CmdRunner {
	if e.Cmd != nil {
		return e.Cmd
	}
	return execCmdRunner{}
}

func (e Env) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func pathExists(p string) bool {
	if p == "" {
		return false
	}
	_, err := os.Lstat(p)
	return err == nil
}

// ownedDir decides whether dir may be exported or wiped. It returns
// (false, nil) when dir does not exist (nothing to do) and ErrNotOwned when it
// exists but is not shown to be Vani's: empty or relative, "/", the home
// directory or any ancestor of it (also after symlinks are resolved), not a
// directory, or carrying none of markers. An unknown home refuses everything.
func (e Env) ownedDir(dir string, markers []string) (bool, error) {
	if dir == "" {
		return false, nil
	}
	if !filepath.IsAbs(dir) {
		return false, fmt.Errorf("%w: %q is not an absolute path", ErrNotOwned, dir)
	}
	if e.Home == "" || !filepath.IsAbs(e.Home) {
		return false, fmt.Errorf("%w: the home directory is unknown", ErrNotOwned)
	}
	dir = filepath.Clean(dir)
	if dir == string(filepath.Separator) || dir == filepath.VolumeName(dir)+string(filepath.Separator) {
		return false, fmt.Errorf("%w: the filesystem root", ErrNotOwned)
	}
	home := filepath.Clean(e.Home)
	if isSameOrAncestor(dir, home) {
		return false, fmt.Errorf("%w: %s is the home directory or contains it", ErrNotOwned, dir)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("datalife: stat %s: %w", dir, err)
	}
	if resolved, rerr := filepath.EvalSymlinks(dir); rerr == nil {
		if rh, herr := filepath.EvalSymlinks(home); herr == nil && isSameOrAncestor(resolved, rh) {
			return false, fmt.Errorf("%w: %s resolves to the home directory or an ancestor of it", ErrNotOwned, dir)
		}
		if info, err = os.Stat(resolved); err != nil {
			return false, fmt.Errorf("datalife: stat %s: %w", dir, err)
		}
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%w: %s is not a directory", ErrNotOwned, dir)
	}
	for _, m := range markers {
		if pathExists(filepath.Join(dir, m)) {
			return true, nil
		}
	}
	if entries, rerr := os.ReadDir(dir); rerr == nil && len(entries) == 0 {
		return false, nil // empty: nothing in it to export or remove
	}
	return false, fmt.Errorf("%w: %s carries none of %s", ErrNotOwned, dir, strings.Join(markers, ", "))
}

// isSameOrAncestor reports whether dir equals target or contains it.
func isSameOrAncestor(dir, target string) bool {
	if dir == target {
		return true
	}
	return strings.HasPrefix(target, dir+string(filepath.Separator))
}

// ownedState and ownedAppGroup apply ownedDir with each store's markers.
func (e Env) ownedState() (bool, error)    { return e.ownedDir(e.StateDir, stateMarkers) }
func (e Env) ownedAppGroup() (bool, error) { return e.ownedDir(e.AppGroupDir, appGroupMarkers) }
