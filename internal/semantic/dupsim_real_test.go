//go:build tessl && darwin && arm64

package semantic

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type realCalPosting struct {
	Company     string `json:"company"`
	Title       string `json:"title"`
	Location    string `json:"location"`
	Description string `json:"description"`
}

type realCalJobPair struct {
	ID       string         `json:"id"`
	Split    string         `json:"split"`
	Same     bool           `json:"same"`
	Category string         `json:"category"`
	Employer realCalPosting `json:"employer"`
	Board    realCalPosting `json:"board"`
}

// TestRealJobPairCalibration embeds the labelled job-posting calibration
// fixture with the real EmbeddingGemma 2 snapshot (modeled on
// TestRealLabelCalibration) and reports precision/recall over dev and holdout
// splits. It skips visibly without the snapshot and fails under
// VANI_EMBED_REQUIRE=1.
func TestRealJobPairCalibration(t *testing.T) {
	e := openCalibrationModel(t)
	raw, err := os.ReadFile(filepath.Join("..", "pipeline", "testdata", "job_pairs_calibration.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var pairs []realCalJobPair
	if err := json.Unmarshal(raw, &pairs); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	var texts []string
	at := map[string]int{}
	add := func(s string) {
		if _, ok := at[s]; !ok {
			at[s] = len(texts)
			texts = append(texts, s)
		}
	}
	for _, p := range pairs {
		add(DupText(p.Employer.Title, p.Employer.Description))
		add(DupText(p.Board.Title, p.Board.Description))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var rep Report
	rows, err := embedDistinct(ctx, e, nil, texts, KindSimilarity, &rep)
	if err != nil {
		t.Fatalf("embed: %v (%+v)", err, rep)
	}
	for _, p := range pairs {
		a := DupText(p.Employer.Title, p.Employer.Description)
		b := DupText(p.Board.Title, p.Board.Description)
		cos := dot(rows[at[a]], rows[at[b]])
		t.Logf("%-24s split=%-7s same=%-5v cos=%.4f (%s)", p.ID, p.Split, p.Same, cos, p.Category)
	}
}
