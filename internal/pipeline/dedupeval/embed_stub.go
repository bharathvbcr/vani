//go:build !(tessl && darwin && arm64)

package dedupeval

import (
	"context"
	"fmt"
	"io"

	"github.com/bharathvbcr/Vani/internal/semantic"
)

func openLiveEmbedder(_ context.Context) (semantic.Embedder, io.Closer, error) {
	return nil, nil, fmt.Errorf("dedupeval: --mode live requires a darwin/arm64 build with -tags tessl")
}
