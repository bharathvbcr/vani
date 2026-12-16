package datalife

import (
	"archive/tar"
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

// ErrTooLarge means a file or the whole export passed its byte limit. The
// export fails: an archive cut short must never be recorded as complete.
var ErrTooLarge = errors.New("datalife: export size limit exceeded")

// ExportOptions configures a unified personal-data export.
type ExportOptions struct {
	OutPath             string
	IncludeSecrets      bool
	ExtensionExportPath string
	RKBRoot             string
	RKBBinary           string
	LockTimeout         time.Duration
	// RKBTimeout bounds the rkb subprocess (default DefaultRKBTimeout).
	RKBTimeout time.Duration
	// MaxFileBytes and MaxTotalBytes bound one file and the archive's payload
	// (defaults DefaultMaxFileBytes and DefaultMaxTotalBytes).
	MaxFileBytes  int64
	MaxTotalBytes int64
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

// Export writes a versioned .tar.gz archive covering the eight personal stores
// with owner-only file permissions (0600 for files). A file over MaxFileBytes
// or a payload over MaxTotalBytes fails the export (ErrTooLarge); nothing is
// left at the output path. Directories are exported only when ownedDir shows
// them to be Vani's own.
func Export(ctx context.Context, env Env, opts ExportOptions) (Manifest, error) {
	if strings.TrimSpace(opts.OutPath) == "" {
		return Manifest{}, errors.New("datalife: export requires --out path")
	}
	outAbs, err := filepath.Abs(opts.OutPath)
	if err != nil {
		return Manifest{}, fmt.Errorf("datalife: resolve output path: %w", err)
	}
	stateOK, err := env.ownedState()
	if err != nil {
		return Manifest{}, err
	}
	groupOK, err := env.ownedAppGroup()
	if err != nil {
		return Manifest{}, err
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
	maxFile, maxTotal := opts.MaxFileBytes, opts.MaxTotalBytes
	if maxFile <= 0 {
		maxFile = DefaultMaxFileBytes
	}
	if maxTotal <= 0 {
		maxTotal = DefaultMaxTotalBytes
	}
	w := &archiveWriter{
		tw:       tw,
		now:      now,
		outAbs:   outAbs,
		tmpAbs:   tmpPath,
		manifest: &manifest,
		maxFile:  maxFile,
		maxTotal: maxTotal,
	}

	if err := exportCLIConfig(w, env); err != nil {
		return Manifest{}, err
	}
	if err := exportCLIState(ctx, w, env, stateOK, timeout); err != nil {
		return Manifest{}, err
	}
	if err := exportProfileVault(ctx, w, env, opts.IncludeSecrets); err != nil {
		return Manifest{}, err
	}
	if err := exportAppGroupBank(ctx, w, env, groupOK, timeout); err != nil {
		return Manifest{}, err
	}
	if err := exportAppGroupActivitySettings(ctx, w, env, groupOK, timeout); err != nil {
		return Manifest{}, err
	}
	if err := exportAppGroupAttachments(ctx, w, env, groupOK, timeout); err != nil {
		return Manifest{}, err
	}
	extPath := opts.ExtensionExportPath
	if extPath == "" {
		extPath = env.ExtensionExportPath
	}
	if err := exportExtensionStorage(w, env, groupOK, extPath); err != nil {
		return Manifest{}, err
	}
	rkbRoot, rkbBin, rkbTimeout := opts.RKBRoot, opts.RKBBinary, opts.RKBTimeout
	if rkbRoot == "" {
		rkbRoot = env.RKBRoot
	}
	if rkbBin == "" {
		rkbBin = env.RKBBinary
	}
	if rkbTimeout <= 0 {
		rkbTimeout = DefaultRKBTimeout
	}
	if err := exportRKB(ctx, w, env, rkbRoot, rkbBin, rkbTimeout); err != nil {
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
	maxFile  int64
	maxTotal int64
	total    int64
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

// check refuses a payload of size bytes that would pass either limit.
func (a *archiveWriter) check(name string, size int64) error {
	if size > a.maxFile {
		return fmt.Errorf("%w: %s is %d bytes, over the %d-byte file limit", ErrTooLarge, name, size, a.maxFile)
	}
	if a.total+size > a.maxTotal {
		return fmt.Errorf("%w: adding %s would pass the %d-byte total limit", ErrTooLarge, name, a.maxTotal)
	}
	return nil
}

func (a *archiveWriter) addBytes(store, archivePath string, data []byte, sm *StoreManifest) error {
	if err := a.check(archivePath, int64(len(data))); err != nil {
		return err
	}
	if err := a.writeRaw(archivePath, data); err != nil {
		return err
	}
	a.total += int64(len(data))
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

// addFile archives one regular file. A missing file is skipped; a file that
// is not regular (a directory, a FIFO) or is over the limit is an error. The
// size is checked before the read and the read itself is bounded, so a file
// that grows meanwhile cannot slip past.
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
	srcInfo, err := os.Stat(diskPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("datalife: stat %s: %w", diskPath, err)
	}
	if outInfo, oerr := os.Stat(a.outAbs); oerr == nil && os.SameFile(outInfo, srcInfo) {
		return fmt.Errorf("datalife: export output path %s aliases source file %s", a.outAbs, diskPath)
	}
	if !srcInfo.Mode().IsRegular() {
		return fmt.Errorf("datalife: %s is not a regular file", diskPath)
	}
	if err := a.check(archivePath, srcInfo.Size()); err != nil {
		return err
	}
	f, err := os.Open(diskPath)
	if err != nil {
		return fmt.Errorf("datalife: read %s: %w", diskPath, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, a.maxFile+1))
	if err != nil {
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
		rel, err := filepath.Rel(dirPath, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			a.manifest.Warnings = append(a.manifest.Warnings, fmt.Sprintf("%s: skipped symlink %s", store, rel))
			return nil
		}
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

// acquireIfDirExists takes dir/lockFile within timeout, or returns nil when
// dir does not exist.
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

func exportCLIState(ctx context.Context, w *archiveWriter, env Env, owned bool, timeout time.Duration) error {
	sm := StoreManifest{Name: StoreCLIState, Status: "empty"}
	if owned {
		lock, err := acquireIfDirExists(ctx, filepath.Join(env.StateDir, "ledger"), "lock", timeout)
		if err != nil {
			return err
		}
		if lock != nil {
			defer func() { _ = lock.Release() }()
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
	// Each Keychain call is bounded: an access prompt nobody answers must not hang the export.
	read := func(f func(context.Context) (string, error)) (string, error) {
		cctx, cancel := context.WithTimeout(ctx, vault.ModelKeyTimeout)
		defer cancel()
		return f(cctx)
	}

	profile := map[string]string{}
	for _, key := range vault.Allowed() {
		val, err := read(func(c context.Context) (string, error) { return env.Vault.Get(c, key) })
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
			val, err := read(func(c context.Context) (string, error) { return env.Vault.ModelKey(c, svc, env.Account) })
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

// addGroupFiles archives the named files of the owned App Group directory
// under bank.lock.
func addGroupFiles(ctx context.Context, w *archiveWriter, env Env, owned bool, timeout time.Duration, store string, names []string) error {
	sm := StoreManifest{Name: store, Status: "empty"}
	if owned {
		lock, err := acquireIfDirExists(ctx, env.AppGroupDir, "bank.lock", timeout)
		if err != nil {
			return err
		}
		if lock != nil {
			defer func() { _ = lock.Release() }()
		}
		for _, name := range names {
			if err := w.addFile(store, store+"/"+name, filepath.Join(env.AppGroupDir, name), &sm); err != nil {
				return err
			}
		}
	}
	w.manifest.Stores = append(w.manifest.Stores, sm)
	return nil
}

func exportAppGroupBank(ctx context.Context, w *archiveWriter, env Env, owned bool, timeout time.Duration) error {
	return addGroupFiles(ctx, w, env, owned, timeout, StoreAppGroupBank,
		[]string{"bank.json", "bank.pre-import.json", "bank.sqlite", "bank.sqlite-wal", "bank.sqlite-shm"})
}

func exportAppGroupActivitySettings(ctx context.Context, w *archiveWriter, env Env, owned bool, timeout time.Duration) error {
	return addGroupFiles(ctx, w, env, owned, timeout, StoreAppGroupActivitySettings,
		[]string{"activity.jsonl", "activity.1.jsonl", "draft-settings.json", "jarvis.json", "contacts-copied"})
}

func exportAppGroupAttachments(ctx context.Context, w *archiveWriter, env Env, owned bool, timeout time.Duration) error {
	sm := StoreManifest{Name: StoreAppGroupAttachments, Status: "empty"}
	if owned {
		for _, sub := range []string{"resumes", "letters"} {
			subDir := filepath.Join(env.AppGroupDir, sub)
			lock, err := acquireIfDirExists(ctx, subDir, "index.lock", timeout)
			if err != nil {
				return err
			}
			if lock == nil {
				continue
			}
			err = w.addDir(StoreAppGroupAttachments, "app_group_attachments/"+sub, subDir, nil, &sm)
			_ = lock.Release()
			if err != nil {
				return err
			}
		}
	}
	w.manifest.Stores = append(w.manifest.Stores, sm)
	return nil
}

func exportExtensionStorage(w *archiveWriter, env Env, groupOK bool, extPath string) error {
	sm := StoreManifest{Name: StoreExtensionStorage, Status: "empty"}
	if extPath == "" && groupOK {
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

// exportRKB delegates to `rkb data export`, the single owner of which rkb
// files are personal data, under a deadline. A failure (rkb missing, failing,
// timing out, or writing an unreadable archive) is a warning and an
// "unavailable" store, never a silent "empty"; a size-limit breach is an error.
func exportRKB(ctx context.Context, w *archiveWriter, env Env, rkbRoot, rkbBin string, timeout time.Duration) error {
	sm := StoreManifest{Name: StoreRKB, Status: "empty"}
	finish := func() error {
		w.manifest.Stores = append(w.manifest.Stores, sm)
		return nil
	}
	if rkbRoot == "" || rkbBin == "" {
		sm.Status = "unavailable"
		sm.Note = "no rkb binary or code root (set RKB_CODE_ROOT or pass --rkb-root); rkb data is exported by rkb data export"
		return finish()
	}
	tmpDir, err := os.MkdirTemp("", "vani-rkb-export-*")
	if err != nil {
		sm.Status = "unavailable"
		w.manifest.Warnings = append(w.manifest.Warnings, "rkb: could not create a temporary directory for rkb data export")
		return finish()
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	tmpPath := filepath.Join(tmpDir, "rkb.tar.gz")

	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if _, runErr := env.cmd().Run(rctx, rkbBin, "data", "export", "--out", tmpPath, "--code-root", rkbRoot); runErr != nil {
		why := "failed"
		if errors.Is(rctx.Err(), context.DeadlineExceeded) {
			why = fmt.Sprintf("timed out after %s", timeout)
		}
		sm.Status = "unavailable"
		w.manifest.Warnings = append(w.manifest.Warnings, "rkb: rkb data export "+why+"; the rkb store is not in this export")
		return finish()
	}
	files, err := readTarGz(tmpPath, w.maxFile, w.maxTotal-w.total)
	if errors.Is(err, ErrTooLarge) {
		return err
	}
	if err != nil {
		sm.Status = "unavailable"
		w.manifest.Warnings = append(w.manifest.Warnings, "rkb: the rkb data export archive could not be read; the rkb store is not in this export")
		return finish()
	}
	for _, f := range files {
		if err := w.addBytes(StoreRKB, "rkb/"+f.name, f.data, &sm); err != nil {
			return err
		}
	}
	return finish()
}

type tarFile struct {
	name string
	data []byte
}

// readTarGz reads the regular files of an archive into memory, failing with
// ErrTooLarge when a file passes maxFile or all pass maxTotal. It never
// truncates: a LimitReader that stops early would record a shortened file.
func readTarGz(path string, maxFile, maxTotal int64) ([]tarFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer func() { _ = gr.Close() }()
	tr := tar.NewReader(gr)
	var out []tarFile
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(hdr.Name))
		if clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") || clean == "manifest.json" {
			continue
		}
		if hdr.Size > maxFile {
			return nil, fmt.Errorf("%w: rkb/%s is %d bytes, over the %d-byte file limit", ErrTooLarge, clean, hdr.Size, maxFile)
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxFile+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > maxFile {
			return nil, fmt.Errorf("%w: rkb/%s is over the %d-byte file limit", ErrTooLarge, clean, maxFile)
		}
		total += int64(len(data))
		if total > maxTotal {
			return nil, fmt.Errorf("%w: the rkb files pass the %d-byte total limit", ErrTooLarge, maxTotal)
		}
		out = append(out, tarFile{name: clean, data: data})
	}
}
