package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
)

const (
	jarvisConfigFile     = "jarvis.json"
	contactsCopiedMarker = "contacts-copied"
	maxJarvisConfigBytes = 8192
)

type jarvisConfigFileData struct {
	Binary string `json:"binary"`
	Root   string `json:"root"`
	Bank   string `json:"bank,omitempty"`
}

// jarvisLegacyDir returns the macOS App Group apply directory to migrate legacy
// jarvis.json and contacts-copied from when stateDir belongs to the user's live
// Vani installation. Tests replace it to exercise migration deterministically.
var jarvisLegacyDir = defaultJarvisLegacyDir

func defaultJarvisLegacyDir(stateDir string) string {
	if runtime.GOOS != "darwin" || stateDir == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	if !config.AppStateDirMatches(home, stateDir) {
		return ""
	}
	return config.AppGroupApplyDir(home)
}

// migrateJarvisFiles performs a one-time copy of jarvis.json and
// contacts-copied from the legacy macOS App Group directory into stateDir with
// strict permissions (0700 directory, 0600 files). Existing files in stateDir
// are never overwritten. Never logs contact values or sensitive paths.
func migrateJarvisFiles(stateDir string) {
	if stateDir == "" {
		return
	}
	legacyDir := jarvisLegacyDir(stateDir)
	if legacyDir == "" || filepath.Clean(legacyDir) == filepath.Clean(stateDir) {
		return
	}
	for _, name := range []string{jarvisConfigFile, contactsCopiedMarker} {
		dst := filepath.Join(stateDir, name)
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		src := filepath.Join(legacyDir, name)
		info, err := os.Stat(src)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		f, err := os.Open(src)
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, maxJarvisConfigBytes+1))
		_ = f.Close()
		if err != nil {
			continue
		}
		// Copy even if oversized so the loader fails closed rather than silently
		// treating a corrupt legacy file as absent; atomicfile.Write enforces
		// 0700 on stateDir and 0600 on the written file.
		_ = atomicfile.Write(dst, data)
	}
}

// writeContactsCopiedMarker records the contacts-copied marker in stateDir with
// mode 0600 (and 0700 on stateDir) when absent.
func writeContactsCopiedMarker(stateDir string) {
	if stateDir == "" {
		return
	}
	dst := filepath.Join(stateDir, contactsCopiedMarker)
	if _, err := os.Lstat(dst); err == nil {
		return
	}
	_ = atomicfile.Write(dst, nil)
}

// resolveJarvis is the single authoritative Jarvis configuration loader for all
// Go CLI commands. Precedence order:
//  1. Explicit VANI_JARVIS_BINARY / VANI_JARVIS_ROOT / VANI_JARVIS_BANK overrides.
//  2. Canonical <stateDir>/jarvis.json (after one-time migration from macOS App Group).
//  3. Absent (returns configured=false, err=nil) only when neither env vars,
//     jarvis.json, nor contacts-copied exist.
//
// Fails closed whenever Jarvis is configured or contacts-copied is present and
// the JSON is invalid, paths are non-absolute, the executable is missing, the
// root directory is missing, or the bank executable is missing. Error messages
// never include contact values or sensitive paths.
func resolveJarvis(stateDir string) (jarvisio.Client, bool, error) {
	bin := os.Getenv("VANI_JARVIS_BINARY")
	root := os.Getenv("VANI_JARVIS_ROOT")
	bank := os.Getenv("VANI_JARVIS_BANK")
	if bin != "" || root != "" || bank != "" {
		c := jarvisio.Client{
			Binary:  bin,
			Root:    root,
			Bank:    bank,
			Timeout: 8 * time.Second,
		}
		if err := validateJarvisClient(c); err != nil {
			return jarvisio.Client{}, true, err
		}
		return c, true, nil
	}

	if stateDir == "" {
		return jarvisio.Client{}, false, nil
	}

	migrateJarvisFiles(stateDir)

	cfgPath := filepath.Join(stateDir, jarvisConfigFile)
	_, cfgErr := os.Stat(cfgPath)
	switch {
	case cfgErr == nil:
		f, err := os.Open(cfgPath)
		if err != nil {
			return jarvisio.Client{}, true, &jarvisio.Error{
				Code:    jarvisio.CodeUnavailable,
				Message: "jarvis configuration is unreadable; check permissions on jarvis.json in Vani's state directory",
			}
		}
		data, err := io.ReadAll(io.LimitReader(f, maxJarvisConfigBytes+1))
		_ = f.Close()
		if err != nil || len(data) > maxJarvisConfigBytes {
			return jarvisio.Client{}, true, &jarvisio.Error{
				Code:    jarvisio.CodeUnavailable,
				Message: "jarvis configuration is invalid; fix or remove jarvis.json in Vani's state directory",
			}
		}
		var cfg jarvisConfigFileData
		if err := json.Unmarshal(data, &cfg); err != nil {
			return jarvisio.Client{}, true, &jarvisio.Error{
				Code:    jarvisio.CodeUnavailable,
				Message: "jarvis configuration is invalid JSON; fix or remove jarvis.json in Vani's state directory",
			}
		}
		c := jarvisio.Client{
			Binary:  cfg.Binary,
			Root:    cfg.Root,
			Bank:    cfg.Bank,
			Timeout: 8 * time.Second,
		}
		if err := validateJarvisClient(c); err != nil {
			return jarvisio.Client{}, true, err
		}
		return c, true, nil

	case !errors.Is(cfgErr, os.ErrNotExist):
		return jarvisio.Client{}, true, &jarvisio.Error{
			Code:    jarvisio.CodeUnavailable,
			Message: "jarvis configuration is unreadable; check permissions on Vani's state directory",
		}
	}

	markerPath := filepath.Join(stateDir, contactsCopiedMarker)
	_, markerErr := os.Stat(markerPath)
	switch {
	case markerErr == nil:
		return jarvisio.Client{}, true, &jarvisio.Error{
			Code:    jarvisio.CodeUnavailable,
			Message: "jarvis contacts marker is present but jarvis.json is missing; restore jarvis.json in Vani's state directory",
		}
	case !errors.Is(markerErr, os.ErrNotExist):
		return jarvisio.Client{}, true, &jarvisio.Error{
			Code:    jarvisio.CodeUnavailable,
			Message: "jarvis contacts marker is unreadable; check permissions on Vani's state directory",
		}
	}

	return jarvisio.Client{}, false, nil
}

func validateJarvisClient(c jarvisio.Client) error {
	if c.Binary == "" || c.Root == "" {
		return &jarvisio.Error{
			Code:    jarvisio.CodeUnavailable,
			Message: "jarvis configuration is incomplete: binary and root are required",
		}
	}
	if !filepath.IsAbs(c.Binary) || !filepath.IsAbs(c.Root) || (c.Bank != "" && !filepath.IsAbs(c.Bank)) {
		return &jarvisio.Error{
			Code:    jarvisio.CodeUnavailable,
			Message: "jarvis binary, root, and bank must be absolute paths",
		}
	}
	binfo, err := os.Lstat(c.Binary)
	if err != nil || !binfo.Mode().IsRegular() || (runtime.GOOS != "windows" && binfo.Mode()&0o111 == 0) {
		return &jarvisio.Error{
			Code:    jarvisio.CodeUnavailable,
			Message: "jarvis executable is missing; update jarvis.json or VANI_JARVIS_BINARY",
		}
	}
	rinfo, err := os.Stat(c.Root)
	if err != nil || !rinfo.IsDir() {
		return &jarvisio.Error{
			Code:    jarvisio.CodeUnavailable,
			Message: "jarvis root directory is missing; update jarvis.json or VANI_JARVIS_ROOT",
		}
	}
	bankPath := c.BankPath()
	bankInfo, err := os.Stat(bankPath)
	if err != nil || !bankInfo.Mode().IsRegular() || (runtime.GOOS != "windows" && bankInfo.Mode()&0o111 == 0) {
		return &jarvisio.Error{
			Code:    jarvisio.CodeUnavailable,
			Message: "jarvis bank executable is missing; update jarvis.json or VANI_JARVIS_BANK",
		}
	}
	return nil
}
