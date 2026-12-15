//go:build !(tessl && darwin && arm64)

package eval

import (
	"context"
	"fmt"
	"os"
)

// LiveSimilarServer is a loopback HTTP server exposing real Tessl embeddings to eval-runner.ts.
type LiveSimilarServer struct {
	URL string
}

// Close shuts down the loopback server.
func (s *LiveSimilarServer) Close() error { return nil }

// StartLiveSimilarServer is only available on darwin/arm64 builds compiled with -tags tessl.
func StartLiveSimilarServer(_ context.Context) (*LiveSimilarServer, error) {
	if os.Getenv("VANI_EMBED_REQUIRE") == "1" {
		return nil, fmt.Errorf("eval: VANI_EMBED_REQUIRE=1 requires a darwin/arm64 build with -tags tessl")
	}
	return nil, fmt.Errorf("eval: live Tessl embeddings are unavailable on this platform (requires darwin/arm64 with -tags tessl)")
}
