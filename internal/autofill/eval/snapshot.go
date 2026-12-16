package eval

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// hubModelDir is embeddinggemma-2's folder in the Hugging Face hub cache under home.
func hubModelDir(home string) string { //nolint:unused // used under -tags tessl
	return filepath.Join(home, ".cache", "huggingface", "hub", "models--google--embeddinggemma-2")
}

// findSnapshot picks the embeddinggemma-2 snapshot under modelDir (a hub cache model folder) the same way
// every run: the revision refs/main pins when that snapshot is present, else the most recently modified
// snapshot directory (ties broken by name). Several snapshots are normal after a model update; only an
// empty or missing snapshots folder is an error.
func findSnapshot(modelDir string) (string, error) {
	snapDir := filepath.Join(modelDir, "snapshots")
	if ref, err := os.ReadFile(filepath.Join(modelDir, "refs", "main")); err == nil {
		rev := strings.TrimSpace(string(ref))
		// A revision is one path element (a commit hash); anything else is not trusted as a path.
		if rev != "" && rev == filepath.Base(rev) && rev != "." && rev != ".." {
			p := filepath.Join(snapDir, rev)
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				return p, nil
			}
		}
	}
	entries, err := os.ReadDir(snapDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("no embeddinggemma-2 snapshot found under %s; set VANI_TESSL_SNAPSHOT", modelDir)
		}
		return "", fmt.Errorf("read embeddinggemma-2 snapshots: %w", err)
	}
	best, bestName := int64(0), ""
	for _, e := range entries {
		p := filepath.Join(snapDir, e.Name())
		fi, err := os.Stat(p) // follows a symlinked snapshot
		if err != nil || !fi.IsDir() {
			continue
		}
		m := fi.ModTime().UnixNano()
		if bestName == "" || m > best || (m == best && e.Name() > bestName) {
			best, bestName = m, e.Name()
		}
	}
	if bestName == "" {
		return "", fmt.Errorf("no embeddinggemma-2 snapshot found under %s; set VANI_TESSL_SNAPSHOT", modelDir)
	}
	return filepath.Join(snapDir, bestName), nil
}
