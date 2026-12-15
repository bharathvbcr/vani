package jobinsight

import (
	"math"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestTriageSkipAvoidsUnsureGate(t *testing.T) {
	w := DefaultWeights()
	c := RankContext{Now: inT0}

	// New empty_description skip (no triage.unsure, status Explained or Unsure).
	for _, st := range []posting.Status{posting.Unsure, posting.Explained} {
		skipped := rec("gh:a:skip-"+string(st), "Acme", time.Hour, map[string]string{
			ledger.AnnTriagePrefix + "skipped": "empty_description",
		})
		skipped.Status = st
		if IsUnsure(skipped) {
			t.Fatalf("IsUnsure(%s) = true, want false for empty_description skip", st)
		}
		if c.IsUnsure(skipped) {
			t.Fatalf("RankContext.IsUnsure(%s) = true, want false for empty_description skip", st)
		}
		res := ScoreWith(InputsFor(skipped, c), w)
		if math.Abs(res.Gate-1.0) > 1e-9 {
			t.Fatalf("skipped(%s) Gate = %v, want 1.0 (no UnsureGate penalty)", st, res.Gate)
		}
	}

	// Historical ledger record carrying both triage.skipped == empty_description
	// and legacy triage.unsure must be treated as skipped, not semantically unsure.
	legacy := rec("gh:a:legacy", "Acme", time.Hour, map[string]string{
		ledger.AnnTriagePrefix + "skipped": "empty_description",
		ledger.AnnTriageUnsure:             "description empty or too short to read; triage skipped, kept unread",
	})
	legacy.Status = posting.Explained
	if IsUnsure(legacy) {
		t.Fatal("IsUnsure = true for historical empty_description record with legacy triage.unsure, want false")
	}
	if c.IsUnsure(legacy) {
		t.Fatal("RankContext.IsUnsure = true for historical empty_description record, want false")
	}
	legacyRes := ScoreWith(InputsFor(legacy, c), w)
	if math.Abs(legacyRes.Gate-1.0) > 1e-9 {
		t.Fatalf("historical skipped Gate = %v, want 1.0", legacyRes.Gate)
	}

	// Real semantic uncertainty (abstained or failed slot) still takes UnsureGate.
	for _, reading := range []string{"abstained", "failed"} {
		unsure := rec("gh:a:"+reading, "Acme", time.Hour, map[string]string{
			ledger.AnnTriageUnsure:    `slot "remote" ` + reading,
			"triage.remote.reading":   reading,
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.95",
			ledger.AnnCoverage:        "80",
			ledger.AnnRank:            "80",
		})
		unsure.Status = posting.Explained
		if !IsUnsure(unsure) || !c.IsUnsure(unsure) {
			t.Fatalf("semantic unsure (%s): IsUnsure=%v RankContext.IsUnsure=%v, want both true", reading, IsUnsure(unsure), c.IsUnsure(unsure))
		}
		res := ScoreWith(InputsFor(unsure, c), w)
		if math.Abs(res.Gate-w.UnsureGate) > 1e-9 {
			t.Fatalf("semantic unsure (%s) Gate = %v, want %v", reading, res.Gate, w.UnsureGate)
		}
	}
}
