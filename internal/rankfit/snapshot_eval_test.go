package rankfit

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
)

func gradeFromVerdict(verdict string) int {
	switch verdict {
	case "yes":
		return GradeYes
	case "maybe":
		return GradeMaybe
	default:
		return GradeNo
	}
}

// TestSnapshotRankfitEval runs rankfit.BuildPartAUC over the committed
// anonymized feature snapshot using confidence-interval bounds so small
// snapshots catch ranking inversions without flaking on sampling noise.
func TestSnapshotRankfitEval(t *testing.T) {
	path := filepath.Join("..", "..", eval.DefaultSnapshotPath)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read snapshot %s: %v", path, err)
	}
	rows, err := eval.ParseFeatureSnapshot(data)
	if err != nil {
		t.Fatalf("parse snapshot: %v", err)
	}

	w := jobinsight.DefaultWeights()
	items := make([]Item, 0, len(rows))
	for _, row := range rows {
		res := jobinsight.ScoreWith(row.ToInputs(), w)
		it, err := ItemFrom(row.KeySHA256, res, Target{
			Grade:   gradeFromVerdict(row.WouldApply),
			Judged:  true,
			Signal:  SignalJudged,
			Source:  row.Source,
			PSelect: row.PSelect,
		})
		if err != nil {
			t.Fatalf("ItemFrom %s: %v", row.KeySHA256, err)
		}
		items = append(items, it)
	}

	rep := BuildPartAUC(items, w, "snapshot", nil, DefaultPartAUCResamples, 42)
	if rep.Status != PartAUCOK {
		t.Fatalf("BuildPartAUC status = %q (pos=%d neg=%d), want %q", rep.Status, rep.Pos, rep.Neg, PartAUCOK)
	}

	foundMatchGate := false
	for _, row := range rep.Rows {
		if row.Part == PartMatchGate {
			foundMatchGate = true
			t.Logf("snapshot %s AUC=%.3f (95%% CI %.3f-%.3f)", row.Part, row.AUC, row.Lo, row.Hi)
			if !row.OK {
				t.Errorf("%s row not OK", row.Part)
			}
			// Confidence-interval bound: fail if even the upper CI sits below 0.50 (inverted ranker).
			if row.Hi < 0.50 {
				t.Errorf("%s AUC upper CI %.3f < 0.50 (ranker inverted on snapshot)", row.Part, row.Hi)
			}
		}
	}
	if !foundMatchGate {
		t.Fatalf("BuildPartAUC missing %q row", PartMatchGate)
	}

	// Verify fail-closed insufficient status below MinPartAUCClass.
	small := BuildPartAUC(items[:2], w, "tiny", nil, DefaultPartAUCResamples, 42)
	if small.Status != PartAUCInsufficient {
		t.Fatalf("tiny BuildPartAUC status = %q, want %q", small.Status, PartAUCInsufficient)
	}
}
