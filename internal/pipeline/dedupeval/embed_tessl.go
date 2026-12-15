//go:build tessl && darwin && arm64

package dedupeval

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/bharathvbcr/Vani/internal/semantic"
)

func openLiveEmbedder(ctx context.Context) (semantic.Embedder, io.Closer, error) {
	snap := os.Getenv("VANI_TESSL_SNAPSHOT")
	if snap == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, nil, fmt.Errorf("dedupeval: resolve home for tessl snapshot: %w; set VANI_TESSL_SNAPSHOT", err)
		}
		dir := filepath.Join(home, ".cache", "huggingface", "hub", "models--google--embeddinggemma-2", "snapshots")
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) == 0 {
			return nil, nil, fmt.Errorf("dedupeval: no embeddinggemma-2 snapshot under %s; set VANI_TESSL_SNAPSHOT", dir)
		}
		snap = filepath.Join(dir, entries[0].Name())
	}
	openCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	eng, err := semantic.OpenTessl(openCtx, semantic.TesslConfig{Snapshot: snap})
	if err != nil {
		return nil, nil, fmt.Errorf("dedupeval: open tessl: %w", err)
	}
	return eng, eng, nil
}
