//go:build tessl && darwin && arm64

package skillpick

import (
	"context"
	"encoding/json/v2"
	"os"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/fielddecide"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// recallVariants are the prompt pairs compared: the retrieval prompts (query
// for the label or requirement, document for the wording) and the symmetric
// similarity prompt the label-matching code already uses.
var recallVariants = map[string][2]semantic.Kind{
	"query_document": {semantic.KindQuery, semantic.KindDocument},
	"sts_sts":        {semantic.KindSimilarity, semantic.KindSimilarity},
}

// TestRealRecallSkillPick runs the comparison with EmbeddingGemma 2 on the
// synthetic career.skill_pick rows. Set VANI_TESSL_SNAPSHOT, VANI_RECALL_ROWS and
// optionally VANI_RECALL_OUT
// (a file for the counts as JSON, keyed "skills_<variant>"). Counts only.
func TestRealRecallSkillPick(t *testing.T) {
	snap, rowsPath := os.Getenv("VANI_TESSL_SNAPSHOT"), os.Getenv("VANI_RECALL_ROWS")
	if snap == "" || rowsPath == "" {
		t.Skip("set VANI_TESSL_SNAPSHOT and VANI_RECALL_ROWS")
	}
	data, err := os.ReadFile(rowsPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, catalog, noul, skipped, err := readSkillRows(data)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]skillRecall{}
	for name, k := range recallVariants {
		r := semantic.NewTesslRanker(semantic.TesslConfig{Snapshot: snap}, t.TempDir(), k[0], k[1])
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		// Load the model once under the long deadline: the re-rank's own bound
		// (20 s) is for serving, not for a cold load.
		if _, err := r.Rank(ctx, "warm up", []string{"warm up"}); err != nil {
			t.Fatalf("%s: the embedder did not open: %v", name, err)
		}
		res := compareSkills(ctx, fielddecide.NewRerank(true, r), rows, catalog, noul, skipped)
		cancel()
		_ = r.Close()
		out[name] = res
		t.Logf("%s: rows=%d noul=%d catalog=%d distinct_requirements=%d fallbacks=%d", name, res.Rows, res.NoulRows, res.CatalogSize, res.DistinctRequests, res.EmbedFallbacks)
		t.Logf("%s lexical:   %s", name, res.Lexical)
		t.Logf("%s embedding: %s", name, res.Embedding)
		t.Logf("%s gold rows with zero word overlap: %d; with some overlap, lexical: %s; embedding: %s", name, res.GoldZeroOverlap, res.LexicalOnOverlap, res.EmbeddingOnOverlap)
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
