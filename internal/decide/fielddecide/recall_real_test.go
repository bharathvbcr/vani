//go:build tessl && darwin && arm64

package fielddecide

import (
	"context"
	"encoding/json/v2"
	"os"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/semantic"
)

// recallVariants are the prompt pairs compared: the retrieval prompts (query
// for the label or requirement, document for the wording) and the symmetric
// similarity prompt the label-matching code already uses.
var recallVariants = map[string][2]semantic.Kind{
	"query_document": {semantic.KindQuery, semantic.KindDocument},
	"sts_sts":        {semantic.KindSimilarity, semantic.KindSimilarity},
}

// TestRealRecallFieldInput runs the comparison with EmbeddingGemma 2 on the
// synthetic form.field_input rows. Set VANI_TESSL_SNAPSHOT, VANI_RECALL_ROWS (the
// pool's examples.jsonl) and optionally VANI_RECALL_OUT (a file for the counts as JSON). It
// logs and writes counts only, and uses a temporary vector cache.
func TestRealRecallFieldInput(t *testing.T) {
	snap, rowsPath := os.Getenv("VANI_TESSL_SNAPSHOT"), os.Getenv("VANI_RECALL_ROWS")
	if snap == "" || rowsPath == "" {
		t.Skip("set VANI_TESSL_SNAPSHOT and VANI_RECALL_ROWS")
	}
	data, err := os.ReadFile(rowsPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, noul, skipped, err := readFieldRows(data)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]fieldRecall{}
	for name, k := range recallVariants {
		r := semantic.NewTesslRanker(semantic.TesslConfig{Snapshot: snap}, t.TempDir(), k[0], k[1])
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		// Load the model once under the long deadline: the re-rank's own bound
		// (20 s) is for serving, not for a cold load.
		if _, err := r.Rank(ctx, "warm up", []string{"warm up"}); err != nil {
			t.Fatalf("%s: the embedder did not open: %v", name, err)
		}
		res := compareFields(ctx, NewRerank(true, r), rows, noul, skipped)
		cancel()
		_ = r.Close()
		out[name] = res
		t.Logf("%s: rows=%d noul=%d guarded=%d distinct_labels=%d distinct_pairs=%d fallbacks=%d not_ranked=%d", name, res.Rows, res.NoulRows, res.GuardedRows, res.DistinctLabels, res.DistinctPairs, res.EmbedFallbacks, res.EmbedUnranked)
		t.Logf("%s lexical(retrieve):   %s", name, res.Lexical)
		t.Logf("%s lexical(no floor):   %s", name, res.LexicalNoFloor)
		t.Logf("%s embedding(rerank):   %s", name, res.Embedding)
		t.Logf("%s   gold ranked by cosine: %s", name, res.EmbeddingCosine)
		t.Logf("%s   gold barred from the embedder: %s", name, res.EmbeddingBarred)
		if err := res.measured(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if t.Failed() {
		return // a run that is not a measurement writes no counts
	}
	if p := os.Getenv("VANI_RECALL_OUT"); p != "" {
		b, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
