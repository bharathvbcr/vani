package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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

func resolveRKBDataPaths() (bankPath, resumesDir, verifyPath, userCfg string) {
	root := rkbDataRoot()
	join := func(p string) string {
		if p == "" {
			return ""
		}
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(root, p)
	}
	bankPath = join(cfg.Bank)
	resumesDir = join(cfg.ResumesDir)
	verifyPath = join(cfg.VerifyLog)
	userCfg = rkbUserConfigFile()
	return bankPath, resumesDir, verifyPath, userCfg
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
	if err := os.MkdirAll(filepath.Dir(outAbs), 0o700); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	bankPath, resumesDir, verifyPath, userCfg := resolveRKBDataPaths()

	var unlocks []func()
	defer func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}()
	for _, p := range []string{bankPath, verifyPath} {
		if p != "" && fileExists(p) {
			u, err := lockFile(p+".lock", 5*time.Second)
			if err != nil {
				return err
			}
			unlocks = append(unlocks, u)
		}
	}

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

	addFile := func(archPath, diskPath string) error {
		if diskPath == "" || !fileExists(diskPath) {
			return nil
		}
		if abs, err := filepath.Abs(diskPath); err == nil && abs == outAbs {
			return fmt.Errorf("export output path %s aliases source file %s", outAbs, diskPath)
		}
		if outInfo, oerr := os.Stat(outAbs); oerr == nil {
			if srcInfo, serr := os.Stat(diskPath); serr == nil && os.SameFile(outInfo, srcInfo) {
				return fmt.Errorf("export output path %s aliases source file %s", outAbs, diskPath)
			}
		}
		data, err := os.ReadFile(diskPath)
		if err != nil {
			return err
		}
		hdr := &tar.Header{
			Name:    filepath.ToSlash(archPath),
			Mode:    0o600,
			Size:    int64(len(data)),
			ModTime: now,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		manifest.Files = append(manifest.Files, rkbDataFileRec{
			ArchivePath: filepath.ToSlash(archPath),
			Size:        int64(len(data)),
			SHA256:      hex.EncodeToString(sum[:]),
		})
		return nil
	}

	if err := addFile("bank.json", bankPath); err != nil {
		return err
	}
	if err := addFile("Claims.verify.json", verifyPath); err != nil {
		return err
	}
	if err := addFile("config.json", userCfg); err != nil {
		return err
	}
	if resumesDir != "" && pathExists(resumesDir) {
		var rels []string
		err := filepath.WalkDir(resumesDir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".json") {
				return nil
			}
			rel, err := filepath.Rel(resumesDir, p)
			if err != nil {
				return err
			}
			rels = append(rels, filepath.ToSlash(rel))
			return nil
		})
		if err != nil {
			return err
		}
		slices.Sort(rels)
		for _, rel := range rels {
			if err := addFile("resumes/"+rel, filepath.Join(resumesDir, filepath.FromSlash(rel))); err != nil {
				return err
			}
		}
	}

	mb, err := encodeJSON(manifest)
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{
		Name:    "manifest.json",
		Mode:    0o600,
		Size:    int64(len(mb)),
		ModTime: now,
	}); err != nil {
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
	if err != nil {
		die("%v", err)
	}
	verb := "Removed"
	if dryRun {
		verb = "Would remove"
	}
	fmt.Printf("%s %d rkb path(s)\n", verb, len(targets))
	for _, p := range targets {
		fmt.Printf("  %s\n", p)
	}
}

func wipeRKBData(dryRun bool) ([]string, error) {
	root := rkbDataRoot()
	bankPath, resumesDir, verifyPath, userCfg := resolveRKBDataPaths()
	for _, p := range []string{bankPath, resumesDir, verifyPath} {
		if p != "" && !isWithinRKBRoot(root, p) {
			return nil, fmt.Errorf("refusing to wipe rkb path %s outside rkb root %s", p, root)
		}
	}
	var targets []string
	var unlocks []func()
	defer func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}()

	for _, p := range []string{bankPath, verifyPath} {
		if p == "" || !pathExists(p) {
			continue
		}
		if !dryRun {
			u, err := lockFile(p+".lock", 5*time.Second)
			if err != nil {
				return nil, err
			}
			unlocks = append(unlocks, u)
		}
		targets = append(targets, p)
	}
	if resumesDir != "" && pathExists(resumesDir) {
		targets = append(targets, resumesDir)
	}
	if userCfg != "" && pathExists(userCfg) {
		targets = append(targets, userCfg)
	}
	if dryRun {
		return targets, nil
	}
	for _, p := range targets {
		if err := os.RemoveAll(p); err != nil {
			return targets, fmt.Errorf("remove %s: %w", p, err)
		}
	}
	return targets, nil
}
