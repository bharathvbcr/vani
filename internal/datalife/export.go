package datalife

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/vault"
)

// ManifestVersion is the schema version of manifest.json inside export archives.
const ManifestVersion = 1

// ExportOptions configures a unified personal-data export.
type ExportOptions struct {
	OutPath             string
	IncludeSecrets      bool
	ExtensionExportPath string
	RKBRoot             string
	RKBBinary           string
	LockTimeout         time.Duration
}

// Manifest describes every store and file recorded in a Vani data export archive.
type Manifest struct {
	Version        int             `json:"version"`
	CreatedAt      string          `json:"created_at"`
	IncludeSecrets bool            `json:"include_secrets"`
	Stores         []StoreManifest `json:"stores"`
	Files          []FileEntry     `json:"files"`
	Warnings       []string        `json:"warnings,omitempty"`
}

// StoreManifest summarizes one of the eight personal-data stores in an export.
type StoreManifest struct {
	Name       string `json:"name"`
	Status     string `json:"status"` // "included", "empty", "unavailable"
	FileCount  int    `json:"file_count"`
	TotalBytes int64  `json:"total_bytes"`
	Note       string `json:"note,omitempty"`
}

// FileEntry records one archived file and its SHA-256 digest.
type FileEntry struct {
	Store       string `json:"store"`
	ArchivePath string `json:"archive_path"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
}

// Export writes a versioned .tar.gz archive covering all eight personal stores
// with owner-only file permissions (0600 for files, 0700 for directories).
func Export(ctx context.Context, env Env, opts ExportOptions) (Manifest, error) {
	if strings.TrimSpace(opts.OutPath) == "" {
		return Manifest{}, errors.New("datalife: export requires --out path")
	}
	outAbs, err := filepath.Abs(opts.OutPath)
	if err != nil {
		return Manifest{}, fmt.Errorf("datalife: resolve output path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(outAbs), 0o700); err != nil {
		return Manifest{}, fmt.Errorf("datalife: create output directory: %w", err)
	}

	timeout := opts.LockTimeout
	if timeout <= 0 {
		timeout = DefaultLockTimeout
	}

	tmp, err := os.CreateTemp(filepath.Dir(outAbs), ".vani-export-*.tar.gz.tmp")
	if err != nil {
		return Manifest{}, fmt.Errorf("datalife: create temp archive: %w", err)
	}
	tmpPath := tmp.Name()
	success := false
	defer func() {
		if !success {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return Manifest{}, fmt.Errorf("datalife: chmod temp archive: %w", err)
	}

	gz := gzip.NewWriter(tmp)
	tw := tar.NewWriter(gz)

	now := env.now()
	manifest := Manifest{
		Version:        ManifestVersion,
		CreatedAt:      now.Format(time.RFC3339),
		IncludeSecrets: opts.IncludeSecrets,
		Stores:         make([]StoreManifest, 0, len(AllStores)),
		Files:          []FileEntry{},
	}

	w := &archiveWriter{
		tw:       tw,
		now:      now,
		outAbs:   outAbs,
		tmpAbs:   tmpPath,
		manifest: &manifest,
	}

	// 1. CLI config
	if err := exportCLIConfig(w, env); err != nil {
		return Manifest{}, err
	}
	// 2. CLI state directory (under ledger lock when ledger exists)
	if err := exportCLIState(ctx, w, env, timeout); err != nil {
		return Manifest{}, err
	}
	// 3. Profile vault (Keychain) — API keys excluded unless IncludeSecrets
	if err := exportProfileVault(ctx, w, env, opts.IncludeSecrets); err != nil {
		return Manifest{}, err
	}
	// 4. App Group answer bank (under bank.lock)
	if err := exportAppGroupBank(ctx, w, env, timeout); err != nil {
		return Manifest{}, err
	}
	// 5. App Group activity log and settings
	if err := exportAppGroupActivitySettings(ctx, w, env, timeout); err != nil {
		return Manifest{}, err
	}
	// 6. App Group attached resumes and cover letters
	if err := exportAppGroupAttachments(ctx, w, env, timeout); err != nil {
		return Manifest{}, err
	}
	// 7. Browser extension storage snapshot
	extPath := opts.ExtensionExportPath
	if extPath == "" {
		extPath = env.ExtensionExportPath
	}
	if err := exportExtensionStorage(w, env, extPath); err != nil {
		return Manifest{}, err
	}
	// 8. Resume knowledge base (rkb)
	rkbRoot := opts.RKBRoot
	if rkbRoot == "" {
		rkbRoot = env.RKBRoot
	}
	rkbBin := opts.RKBBinary
	if rkbBin == "" {
		rkbBin = env.RKBBinary
	}
	if err := exportRKB(ctx, w, env, rkbRoot, rkbBin, timeout); err != nil {
		return Manifest{}, err
	}

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return Manifest{}, fmt.Errorf("datalife: marshal manifest: %w", err)
	}
	manifestBytes = append(manifestBytes, '\n')
	if err := w.writeRaw("manifest.json", manifestBytes); err != nil {
		return Manifest{}, fmt.Errorf("datalife: write manifest.json: %w", err)
	}

	if err := tw.Close(); err != nil {
		return Manifest{}, fmt.Errorf("datalife: close tar: %w", err)
	}
	if err := gz.Close(); err != nil {
		return Manifest{}, fmt.Errorf("datalife: close gzip: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return Manifest{}, fmt.Errorf("datalife: sync archive: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Manifest{}, fmt.Errorf("datalife: close archive: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return Manifest{}, fmt.Errorf("datalife: chmod archive: %w", err)
	}
	if err := os.Rename(tmpPath, outAbs); err != nil {
		return Manifest{}, fmt.Errorf("datalife: rename archive: %w", err)
	}
	success = true
	return manifest, nil
}

type archiveWriter struct {
	tw       *tar.Writer
	now      time.Time
	outAbs   string
	tmpAbs   string
	manifest *Manifest
}

func (a *archiveWriter) writeRaw(archivePath string, data []byte) error {
	hdr := &tar.Header{
		Name:    filepath.ToSlash(archivePath),
		Mode:    0o600,
		Size:    int64(len(data)),
		ModTime: a.now,
	}
	if err := a.tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := a.tw.Write(data)
	return err
}

func (a *archiveWriter) addBytes(store, archivePath string, data []byte, sm *StoreManifest) error {
	if err := a.writeRaw(archivePath, data); err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	a.manifest.Files = append(a.manifest.Files, FileEntry{
		Store:       store,
		ArchivePath: filepath.ToSlash(archivePath),
		Size:        int64(len(data)),
		SHA256:      hex.EncodeToString(sum[:]),
	})
	sm.FileCount++
	sm.TotalBytes += int64(len(data))
	sm.Status = "included"
	return nil
}

func (a *archiveWriter) addFile(store, archivePath, diskPath string, sm *StoreManifest) error {
	abs, err := filepath.Abs(diskPath)
	if err == nil {
		if abs == a.tmpAbs {
			return nil
		}
		if abs == a.outAbs {
			return fmt.Errorf("datalife: export output path %s aliases source file %s", a.outAbs, diskPath)
		}
	}
	if outInfo, oerr := os.Stat(a.outAbs); oerr == nil {
		if srcInfo, serr := os.Stat(diskPath); serr == nil && os.SameFile(outInfo, srcInfo) {
			return fmt.Errorf("datalife: export output path %s aliases source file %s", a.outAbs, diskPath)
		}
	}
	data, err := os.ReadFile(diskPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("datalife: read %s: %w", diskPath, err)
	}
	return a.addBytes(store, archivePath, data, sm)
}

func (a *archiveWriter) addDir(store, archivePrefix, dirPath string, skip func(rel string) bool, sm *StoreManifest) error {
	info, err := os.Stat(dirPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("datalife: stat %s: %w", dirPath, err)
	}
	if !info.IsDir() {
		return nil
	}
	var rels []string
	err = filepath.WalkDir(dirPath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(dirPath, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if isLockFile(rel) || (skip != nil && skip(rel)) {
			return nil
		}
		rels = append(rels, rel)
		return nil
	})
	if err != nil {
		return fmt.Errorf("datalife: walk %s: %w", dirPath, err)
	}
	slices.Sort(rels)
	for _, rel := range rels {
		diskPath := filepath.Join(dirPath, filepath.FromSlash(rel))
		archPath := filepath.ToSlash(filepath.Join(archivePrefix, rel))
		if err := a.addFile(store, archPath, diskPath, sm); err != nil {
			return err
		}
	}
	return nil
}

func isLockFile(rel string) bool {
	base := filepath.Base(rel)
	return base == "lock" || strings.HasSuffix(base, ".lock")
}

func acquireIfDirExists(ctx context.Context, dir, lockFile string, timeout time.Duration) (*filelock.Lock, error) {
	if !pathExists(dir) {
		return nil, nil
	}
	lctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	lock, err := filelock.Acquire(lctx, filepath.Join(dir, lockFile))
	if err != nil {
		return nil, fmt.Errorf("datalife: lock %s: %w", filepath.Join(dir, lockFile), err)
	}
	return lock, nil
}

func exportCLIConfig(w *archiveWriter, env Env) error {
	sm := StoreManifest{Name: StoreCLIConfig, Status: "empty"}
	if env.ConfigPath != "" && pathExists(env.ConfigPath) {
		if err := w.addFile(StoreCLIConfig, "cli_config/config.json", env.ConfigPath, &sm); err != nil {
			return err
		}
	}
	w.manifest.Stores = append(w.manifest.Stores, sm)
	return nil
}

func exportCLIState(ctx context.Context, w *archiveWriter, env Env, timeout time.Duration) error {
	sm := StoreManifest{Name: StoreCLIState, Status: "empty"}
	if env.StateDir != "" && pathExists(env.StateDir) {
		ledgerDir := filepath.Join(env.StateDir, "ledger")
		lock, err := acquireIfDirExists(ctx, ledgerDir, "lock", timeout)
		if err != nil {
			return err
		}
		if lock != nil {
			defer lock.Release()
		}
		if err := w.addDir(StoreCLIState, "cli_state", env.StateDir, nil, &sm); err != nil {
			return err
		}
	}
	w.manifest.Stores = append(w.manifest.Stores, sm)
	return nil
}

func exportProfileVault(ctx context.Context, w *archiveWriter, env Env, includeSecrets bool) error {
	sm := StoreManifest{Name: StoreProfileVault, Status: "empty"}
	if env.NoKeychain || env.Vault == nil {
		sm.Status = "unavailable"
		sm.Note = "keychain access disabled or unavailable"
		w.manifest.Stores = append(w.manifest.Stores, sm)
		return nil
	}

	profile := map[string]string{}
	for _, key := range vault.Allowed() {
		val, err := env.Vault.Get(ctx, key)
		switch {
		case err == nil:
			profile[key] = val
		case errors.Is(err, vault.ErrNotFound):
			continue
		case errors.Is(err, vault.ErrNoKeychain):
			sm.Status = "unavailable"
			sm.Note = "macOS Keychain unavailable on this platform"
			w.manifest.Stores = append(w.manifest.Stores, sm)
			return nil
		default:
			w.manifest.Warnings = append(w.manifest.Warnings, fmt.Sprintf("profile_vault: could not read %s", key))
		}
	}
	if len(profile) > 0 {
		b, err := json.MarshalIndent(profile, "", "  ")
		if err != nil {
			return err
		}
		b = append(b, '\n')
		if err := w.addBytes(StoreProfileVault, "profile_vault/profile.json", b, &sm); err != nil {
			return err
		}
	}

	if includeSecrets && env.Account != "" {
		secrets := map[string]string{}
		for _, svc := range vault.ModelServices() {
			val, err := env.Vault.ModelKey(ctx, svc, env.Account)
			switch {
			case err == nil:
				secrets[svc] = val
			case errors.Is(err, vault.ErrNotFound):
				continue
			default:
				w.manifest.Warnings = append(w.manifest.Warnings, fmt.Sprintf("profile_vault: could not read %s", svc))
			}
		}
		if len(secrets) > 0 {
			b, err := json.MarshalIndent(secrets, "", "  ")
			if err != nil {
				return err
			}
			b = append(b, '\n')
			if err := w.addBytes(StoreProfileVault, "profile_vault/secrets.json", b, &sm); err != nil {
				return err
			}
		}
	} else if !includeSecrets {
		sm.Note = "API keys excluded (pass --include-secrets to include)"
	}

	w.manifest.Stores = append(w.manifest.Stores, sm)
	return nil
}

func exportAppGroupBank(ctx context.Context, w *archiveWriter, env Env, timeout time.Duration) error {
	sm := StoreManifest{Name: StoreAppGroupBank, Status: "empty"}
	if env.AppGroupDir != "" && pathExists(env.AppGroupDir) {
		lock, err := acquireIfDirExists(ctx, env.AppGroupDir, "bank.lock", timeout)
		if err != nil {
			return err
		}
		if lock != nil {
			defer lock.Release()
		}
		for _, name := range []string{"bank.json", "bank.pre-import.json", "bank.sqlite"} {
			p := filepath.Join(env.AppGroupDir, name)
			if pathExists(p) {
				if err := w.addFile(StoreAppGroupBank, "app_group_bank/"+name, p, &sm); err != nil {
					return err
				}
			}
		}
	}
	w.manifest.Stores = append(w.manifest.Stores, sm)
	return nil
}

func exportAppGroupActivitySettings(ctx context.Context, w *archiveWriter, env Env, timeout time.Duration) error {
	sm := StoreManifest{Name: StoreAppGroupActivitySettings, Status: "empty"}
	if env.AppGroupDir != "" && pathExists(env.AppGroupDir) {
		lock, err := acquireIfDirExists(ctx, env.AppGroupDir, "bank.lock", timeout)
		if err != nil {
			return err
		}
		if lock != nil {
			defer lock.Release()
		}
		for _, name := range []string{"activity.jsonl", "activity.1.jsonl", "draft-settings.json", "jarvis.json", "contacts-copied"} {
			p := filepath.Join(env.AppGroupDir, name)
			if pathExists(p) {
				if err := w.addFile(StoreAppGroupActivitySettings, "app_group_activity_settings/"+name, p, &sm); err != nil {
					return err
				}
			}
		}
	}
	w.manifest.Stores = append(w.manifest.Stores, sm)
	return nil
}

func exportAppGroupAttachments(ctx context.Context, w *archiveWriter, env Env, timeout time.Duration) error {
	sm := StoreManifest{Name: StoreAppGroupAttachments, Status: "empty"}
	if env.AppGroupDir != "" && pathExists(env.AppGroupDir) {
		for _, sub := range []string{"resumes", "letters"} {
			subDir := filepath.Join(env.AppGroupDir, sub)
			if !pathExists(subDir) {
				continue
			}
			lock, err := acquireIfDirExists(ctx, subDir, "index.lock", timeout)
			if err != nil {
				return err
			}
			if lock != nil {
				func() {
					defer lock.Release()
					err = w.addDir(StoreAppGroupAttachments, "app_group_attachments/"+sub, subDir, nil, &sm)
				}()
				if err != nil {
					return err
				}
			}
		}
	}
	w.manifest.Stores = append(w.manifest.Stores, sm)
	return nil
}

func exportExtensionStorage(w *archiveWriter, env Env, extPath string) error {
	sm := StoreManifest{Name: StoreExtensionStorage, Status: "empty"}
	if extPath == "" && env.AppGroupDir != "" {
		candidate := filepath.Join(env.AppGroupDir, "extension-storage.json")
		if pathExists(candidate) {
			extPath = candidate
		}
	}
	if extPath != "" {
		if !pathExists(extPath) {
			return fmt.Errorf("datalife: extension export file not found: %s", extPath)
		}
		if err := w.addFile(StoreExtensionStorage, "extension_storage/snapshot.json", extPath, &sm); err != nil {
			return err
		}
	} else {
		sm.Note = "no local extension snapshot provided (pass --extension-export <file> or export from the browser popup)"
	}
	w.manifest.Stores = append(w.manifest.Stores, sm)
	return nil
}

func exportRKB(ctx context.Context, w *archiveWriter, env Env, rkbRoot, rkbBin string, timeout time.Duration) error {
	sm := StoreManifest{Name: StoreRKB, Status: "empty"}

	// Try delegating to `rkb data export` when an rkb binary and root are available.
	if rkbBin != "" && rkbRoot != "" {
		tmpFile, err := os.CreateTemp("", "vani-rkb-export-*.tar.gz")
		if err == nil {
			tmpPath := tmpFile.Name()
			_ = tmpFile.Close()
			defer os.Remove(tmpPath)

			args := []string{"data", "export", "--out", tmpPath, "--code-root", rkbRoot}
			if _, runErr := env.cmd().Run(ctx, rkbBin, args...); runErr == nil {
				if err := importTarGzIntoStore(w, StoreRKB, "rkb", tmpPath, &sm); err == nil {
					w.manifest.Stores = append(w.manifest.Stores, sm)
					return nil
				}
			}
		}
	}

	// Fallback: directly collect rkb config and files under lock.
	if env.RKBConfigPath != "" && pathExists(env.RKBConfigPath) {
		if err := w.addFile(StoreRKB, "rkb/config.json", env.RKBConfigPath, &sm); err != nil {
			return err
		}
	}
	if rkbRoot != "" && pathExists(rkbRoot) {
		bankPath, resumesDir, verifyPath := resolveRKBPaths(rkbRoot, env.RKBConfigPath)
		if pathExists(bankPath) {
			lock, err := acquireIfDirExists(ctx, filepath.Dir(bankPath), filepath.Base(bankPath)+".lock", timeout)
			if err != nil {
				return err
			}
			if lock != nil {
				err = w.addFile(StoreRKB, "rkb/bank.json", bankPath, &sm)
				lock.Release()
				if err != nil {
					return err
				}
			}
		}
		if pathExists(verifyPath) {
			lock, err := acquireIfDirExists(ctx, filepath.Dir(verifyPath), filepath.Base(verifyPath)+".lock", timeout)
			if err != nil {
				return err
			}
			if lock != nil {
				err = w.addFile(StoreRKB, "rkb/Claims.verify.json", verifyPath, &sm)
				lock.Release()
				if err != nil {
					return err
				}
			}
		}
		if pathExists(resumesDir) {
			if err := w.addDir(StoreRKB, "rkb/resumes", resumesDir, func(rel string) bool {
				return !strings.HasSuffix(rel, ".json")
			}, &sm); err != nil {
				return err
			}
		}
	}

	w.manifest.Stores = append(w.manifest.Stores, sm)
	return nil
}

func resolveRKBPaths(rkbRoot, rkbConfigPath string) (bankPath, resumesDir, verifyPath string) {
	bankRel := "bank.json"
	resumesRel := "resumes"
	verifyRel := "Claims.verify.json"

	if rkbConfigPath != "" {
		if data, err := os.ReadFile(rkbConfigPath); err == nil {
			var partial struct {
				Bank       string `json:"bank"`
				ResumesDir string `json:"resumes_dir"`
				VerifyLog  string `json:"verify_log"`
			}
			if json.Unmarshal(data, &partial) == nil {
				if partial.Bank != "" {
					bankRel = partial.Bank
				}
				if partial.ResumesDir != "" {
					resumesRel = partial.ResumesDir
				}
				if partial.VerifyLog != "" {
					verifyRel = partial.VerifyLog
				}
			}
		}
	}
	join := func(rel string) string {
		if filepath.IsAbs(rel) {
			return rel
		}
		return filepath.Join(rkbRoot, rel)
	}
	return join(bankRel), join(resumesRel), join(verifyRel)
}

func importTarGzIntoStore(w *archiveWriter, store, prefix, tarGzPath string, sm *StoreManifest) error {
	f, err := os.Open(tarGzPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(hdr.Name))
		if strings.HasPrefix(clean, "..") || strings.HasPrefix(clean, "/") || clean == "manifest.json" {
			continue
		}
		var buf bytes.Buffer
		if _, err := io.Copy(&buf, io.LimitReader(tr, 64<<20)); err != nil {
			return err
		}
		if err := w.addBytes(store, prefix+"/"+clean, buf.Bytes(), sm); err != nil {
			return err
		}
	}
	return nil
}
