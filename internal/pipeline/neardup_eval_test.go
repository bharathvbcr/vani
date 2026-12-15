package pipeline_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/bharathvbcr/Vani/internal/pipeline/dedupeval"
)

// TestNearDupFixtureEval delegates to the shared internal/pipeline/dedupeval
// package in deterministic replay mode so `go test ./internal/pipeline` catches
// deduplication regressions locally across every stratum.
func TestNearDupFixtureEval(t *testing.T) {
	corpusDir := filepath.Join("testdata", "dedup-eval")
	sc, err := dedupeval.Evaluate(context.Background(), dedupeval.Options{
		CorpusDir:    corpusDir,
		Mode:         dedupeval.ModeReplay,
		BaselineFile: filepath.Join(corpusDir, "baseline.json"),
		Gate:         dedupeval.DefaultGateConfig(),
	})
	if err != nil {
		t.Fatalf("dedupeval replay failed: %v", err)
	}
	raw, err := json.Marshal(sc.Overall)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DEDUP_EVAL_METRICS %s", raw)
	t.Logf("\n%s", dedupeval.RenderMarkdown(sc))
	if !sc.Gate.Passed {
		t.Fatalf("dedup-eval gate failed: %v", sc.Gate.Failures)
	}
}
