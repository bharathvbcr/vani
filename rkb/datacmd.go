package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type rkbDataManifest struct {
	Version   int              `json:"version"`
	CreatedAt string           `json:"created_at"`
	Files     []rkbDataFileRec `json:"files"`
}

type rkbDataFileRec struct {
	ArchivePath string `json:"archive_path"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
}

func cmdData(sub string, a *args) {
	switch sub {
	case "export":
		cmdDataExport(a)
	case "wipe":
		cmdDataWipe(a)
	default:
		die("data subcommands: export | wipe (got %q)", sub)
	}
}

func rkbUserConfigFile() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return filepath.Join(h, ".config", "rkb", "config.json")
	}
	return ""
}

func rkbDataRoot() string {
	root := codeRootFlag
	if root == "" {
		root = os.Getenv("RKB_CODE_ROOT")
	}
	if root == "" {
		root = codeRoot()
	}
	return root
}

func isWithinRKBRoot(root, target string) bool {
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

// Caps on what one export reads. A file over the cap fails the export loudly:
// a silently shortened bank recorded as complete is worse than no backup.
var (
	rkbMaxFileBytes  int64 = 64 << 20
	rkbMaxTotalBytes int64 = 256 << 20
)

// rkbDataFile is one file rkb data export covers and rkb data wipe may delete.
// Both commands build their lists from rkbDataFiles, so the wipe can never
// reach a path the export would not have archived.
type rkbDataFile struct {
	archive string // name inside the export archive
	disk    string
	lock    string // advisory lock to hold while reading or deleting, "" for none
}

// rkbDataFiles lists the regular files under the rkb code root that hold rkb
// data: the bank, the verify log and the resumes/*.json records (not the
// resumes directory itself, which may hold renders and sources), plus the
// one user config file in use (userConfigPath), never another config that
// merely exists. Every path must sit inside the code root; an absolute path
// in the config pointing elsewhere is refused. Symlinks are never followed
// or listed.
func rkbDataFiles() ([]rkbDataFile, error) {
	root := rkbDataRoot()
	if root == "" {
		return nil, errors.New("rkb data: no code root (pass --code-root or set RKB_CODE_ROOT)")
	}
	if !filepath.IsAbs(root) {
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, err
		}
		root = abs
	}
	if root == string(filepath.Separator) {
		return nil, errors.New("rkb data: refusing the filesystem root as the rkb code root")
	}
	join := func(p string) string {
		if p == "" {
			return ""
		}
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(root, p)
	}
	var files []rkbDataFile
	for _, c := range []struct{ archive, disk string }{
		{"bank.json", join(cfg.Bank)},
		{"Claims.verify.json", join(cfg.VerifyLog)},
	} {
		if c.disk == "" {
			continue
		}
		if !isWithinRKBRoot(root, c.disk) {
			return nil, fmt.Errorf("refusing rkb path %s outside rkb root %s", c.disk, root)
		}
		if regularFile(c.disk) {
			files = append(files, rkbDataFile{archive: c.archive, disk: c.disk, lock: c.disk + ".lock"})
		}
	}
	if resumes := join(cfg.ResumesDir); resumes != "" {
		if !isWithinRKBRoot(root, resumes) {
			return nil, fmt.Errorf("refusing rkb path %s outside rkb root %s", resumes, root)
		}
		entries, err := os.ReadDir(resumes)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("read %s: %w", resumes, err)
		}
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".json") || !e.Type().IsRegular() {
				continue
			}
			files = append(files, rkbDataFile{archive: "resumes/" + e.Name(), disk: filepath.Join(resumes, e.Name())})
		}
	}
	if userCfg := userConfigPath(); userCfg != "" && regularFile(userCfg) {
		files = append(files, rkbDataFile{archive: "config.json", disk: userCfg})
	}
	return files, nil
}

// regularFile reports whether p is a regular file, not a symlink or directory.
func regularFile(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode().IsRegular()
}

// readCapped reads a regular file of at most max bytes, or fails.
func readCapped(p string, max int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is larger than the %d-byte export limit", p, max)
	}
	return b, nil
}

// lockAll takes every distinct lock the files name and returns one release.
func lockAll(files []rkbDataFile) (func(), error) {
	var unlocks []func()
	release := func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}
	for _, f := range files {
		if f.lock == "" {
			continue
		}
		u, err := lockFile(f.lock, 5*time.Second)
		if err != nil {
			release()
			return nil, err
		}
		unlocks = append(unlocks, u)
	}
	return release, nil
}

func cmdDataExport(a *args) {
	outPath := strings.TrimSpace(a.get("out", ""))
	if outPath == "" {
		die("rkb data export requires --out <path>")
	}
	if err := exportRKBArchive(outPath); err != nil {
		die("%v", err)
	}
	fmt.Printf("Exported rkb data to %s\n", outPath)
}

func exportRKBArchive(outPath string) error {
	outAbs, err := filepath.Abs(outPath)
	if err != nil {
		return fmt.Errorf("resolve output path: %w", err)
	}
	files, err := rkbDataFiles()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(outAbs), 0o700); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	release, err := lockAll(files)
	if err != nil {
		return err
	}
	defer release()

	tmp, err := os.CreateTemp(filepath.Dir(outAbs), ".rkb-export-*.tar.gz.tmp")
	if err != nil {
		return fmt.Errorf("create temp archive: %w", err)
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}

	gz := gzip.NewWriter(tmp)
	tw := tar.NewWriter(gz)
	now := time.Now().UTC()
	manifest := rkbDataManifest{
		Version:   1,
		CreatedAt: now.Format(time.RFC3339),
		Files:     []rkbDataFileRec{},
	}

	var total int64
	for _, f := range files {
		if outInfo, oerr := os.Stat(outAbs); oerr == nil {
			if srcInfo, serr := os.Stat(f.disk); serr == nil && os.SameFile(outInfo, srcInfo) {
				return fmt.Errorf("export output path %s aliases source file %s", outAbs, f.disk)
			}
		}
		data, err := readCapped(f.disk, rkbMaxFileBytes)
		if err != nil {
			return err
		}
		total += int64(len(data))
		if total > rkbMaxTotalBytes {
			return fmt.Errorf("export is larger than the %d-byte total limit", rkbMaxTotalBytes)
		}
		if err := tw.WriteHeader(&tar.Header{Name: f.archive, Mode: 0o600, Size: int64(len(data)), ModTime: now}); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		manifest.Files = append(manifest.Files, rkbDataFileRec{
			ArchivePath: f.archive,
			Size:        int64(len(data)),
			SHA256:      hex.EncodeToString(sum[:]),
		})
	}

	mb, err := encodeJSON(manifest)
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o600, Size: int64(len(mb)), ModTime: now}); err != nil {
		return err
	}
	if _, err := tw.Write(mb); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, outAbs); err != nil {
		return err
	}
	ok = true
	return nil
}

func cmdDataWipe(a *args) {
	dryRun := a.bools["dry-run"]
	yes := a.bools["yes"]
	if !dryRun && !yes {
		die("rkb data wipe is destructive; pass --dry-run to preview or --yes to confirm")
	}
	targets, err := wipeRKBData(dryRun)
	verb := "Removed"
	if dryRun {
		verb = "Would remove"
	}
	fmt.Printf("%s %d rkb file(s)\n", verb, len(targets))
	for _, p := range targets {
		fmt.Printf("  %s\n", p)
	}
	if err != nil {
		die("%v", err)
	}
}

// wipeRKBData deletes exactly the files rkb data export covers, holding the
// bank and verify-log locks across the deletes. It returns the files removed
// (or that would be); on a failure that list is what was removed before it.
func wipeRKBData(dryRun bool) ([]string, error) {
	files, err := rkbDataFiles()
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(files))
	if dryRun {
		for _, f := range files {
			targets = append(targets, f.disk)
		}
		return targets, nil
	}
	release, err := lockAll(files)
	if err != nil {
		return nil, err
	}
	defer release()
	for _, f := range files {
		if err := os.Remove(f.disk); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return targets, fmt.Errorf("remove %s: %w", f.disk, err)
		}
		targets = append(targets, f.disk)
	}
	return targets, nil
}
