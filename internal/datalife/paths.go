// Package datalife implements Vani's unified personal-data lifecycle engine:
// portable export across all eight stores, scoped wipe, and clean uninstall.
package datalife

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"time"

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

// Wipe scopes supported by `vani data wipe --scope`.
const (
	ScopeAll      = "all"
	ScopeBank     = "bank"
	ScopeActivity = "activity"
	ScopeJobs     = "jobs"
	ScopeLetters  = "letters"
	ScopeResumes  = "resumes"
	ScopeKeychain = "keychain"
	ScopeRKB      = "rkb"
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
	ScopeRKB,
}

// ValidScope reports whether scope is one of AllScopes.
func ValidScope(scope string) bool {
	return slices.Contains(AllScopes, scope)
}

// Constants matching the macOS app and LaunchAgent definitions.
const (
	AppGroupIdentifier = "HAUHVD8M37.dev.vbcr.vani"
	NativeHostManifest = "dev.vbcr.vani_apply.json"
	UserDefaultsDomain = "dev.vbcr.vani.apply"

	ApplyAgentPlist    = "dev.vbcr.vani.apply.agent.plist"
	ScheduleAgentPlist = "dev.vbcr.vani.schedule.agent.plist"
	DaemonAgentPlist   = "dev.vani.daemon.plist"

	DefaultLockTimeout = 5 * time.Second
)

// CmdRunner executes external commands (launchctl, defaults, rkb). Tests fake it.
type CmdRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type execCmdRunner struct{}

func (execCmdRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	switch name {
	case "/bin/launchctl":
		return exec.CommandContext(ctx, "/bin/launchctl", args...).Output()
	case "/usr/bin/defaults":
		return exec.CommandContext(ctx, "/usr/bin/defaults", args...).Output()
	case "rkb":
		return exec.CommandContext(ctx, "rkb", args...).Output()
	default:
		return nil, fmt.Errorf("datalife: unsupported command %q", name)
	}
}

// Env holds resolved paths and injectable dependencies for lifecycle operations.
type Env struct {
	GOOS                     string
	Home                     string
	Account                  string
	ConfigPath               string
	StateDir                 string
	AppGroupDir              string
	AppGroupRoot             string
	LaunchAgentsDir          string
	NativeMessagingManifests []string
	UserDefaultsDomain       string
	RKBConfigPath            string
	RKBRoot                  string
	RKBBinary                string
	ExtensionExportPath      string
	NoKeychain               bool
	Vault                    *vault.Vault
	Cmd                      CmdRunner
	Now                      func() time.Time
}

// DefaultEnv constructs an Env from the current environment and resolved CLI paths.
func DefaultEnv(getenv func(string) string, home, configPath, stateDir string) Env {
	appGroupRoot := filepath.Join(home, "Library", "Group Containers", AppGroupIdentifier)
	appGroupDir := filepath.Join(appGroupRoot, "apply")
	if v := getenv("VANI_APPLY_STORE_DIR"); v != "" {
		appGroupDir = v
	}

	appSupport := filepath.Join(home, "Library", "Application Support")
	manifests := []string{
		filepath.Join(appSupport, "Google", "Chrome", "NativeMessagingHosts", NativeHostManifest),
		filepath.Join(appSupport, "Chromium", "NativeMessagingHosts", NativeHostManifest),
	}

	account := getenv("USER")
	if account == "" {
		if u, err := user.Current(); err == nil {
			account = u.Username
		}
	}

	var rkbBin string
	if _, err := exec.LookPath("rkb"); err == nil {
		rkbBin = "rkb"
	}

	return Env{
		GOOS:                     runtime.GOOS,
		Home:                     home,
		Account:                  account,
		ConfigPath:               configPath,
		StateDir:                 stateDir,
		AppGroupDir:              appGroupDir,
		AppGroupRoot:             appGroupRoot,
		LaunchAgentsDir:          filepath.Join(home, "Library", "LaunchAgents"),
		NativeMessagingManifests: manifests,
		UserDefaultsDomain:       UserDefaultsDomain,
		RKBConfigPath:            filepath.Join(home, ".config", "rkb", "config.json"),
		RKBRoot:                  getenv("RKB_CODE_ROOT"),
		RKBBinary:                rkbBin,
		NoKeychain:               getenv("VANI_NO_KEYCHAIN") == "1",
		Vault:                    vault.New(),
		Cmd:                      execCmdRunner{},
		Now:                      time.Now,
	}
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

func (e Env) goos() string {
	if e.GOOS != "" {
		return e.GOOS
	}
	return runtime.GOOS
}

// LaunchAgentLabels returns the launchd labels for Vani's agents.
func LaunchAgentLabels() []string {
	return []string{
		"dev.vbcr.vani.apply.agent",
		"dev.vbcr.vani.schedule.agent",
		"dev.vani.daemon",
	}
}

// LaunchAgentPlistPaths returns the user LaunchAgent plist paths to check/remove.
func (e Env) LaunchAgentPlistPaths() []string {
	if e.LaunchAgentsDir == "" {
		return nil
	}
	return []string{
		filepath.Join(e.LaunchAgentsDir, ApplyAgentPlist),
		filepath.Join(e.LaunchAgentsDir, ScheduleAgentPlist),
		filepath.Join(e.LaunchAgentsDir, DaemonAgentPlist),
	}
}

func pathExists(p string) bool {
	if p == "" {
		return false
	}
	_, err := os.Lstat(p)
	return err == nil
}
