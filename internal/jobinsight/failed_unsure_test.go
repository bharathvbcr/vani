package jobinsight

import (
	"math"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestIsUnsureDetectsLegacyFailedAndRefusedPrimarySlots(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	for _, rd := range []string{"failed", "refused"} {
		t.Run(rd, func(t *testing.T) {
			legacy := ledger.Record{
				Key:       posting.Key("gh:acme:legacy-" + rd),
				Status:    posting.Explained,
				FirstSeen: now.Add(-24 * time.Hour),
				Posting: posting.Posting{
					Key:      posting.Key("gh:acme:legacy-" + rd),
					Company:  "Acme",
					Title:    "Systems Engineer",
					PostedAt: now.Add(-24 * time.Hour),
				},
				Annotations: map[string]string{
					ledger.AnnRank:               "70",
					ledger.AnnCoverage:           "70",
					"triage.role_fit.reading":    rd,
					"triage.work_mode":           "remote",
					"triage.work_mode.reading":   "answered",
					"triage.work_mode.p":         "0.95",
					"triage.seniority":           "mid",
					"triage.seniority.reading":   "answered",
					"triage.seniority.p":         "0.95",
					"triage.sponsorship":         "sponsors_visa",
					"triage.sponsorship.reading": "answered",
					"triage.sponsorship.p":       "0.95",
				},
			}

			if !IsUnsure(legacy) {
				t.Fatalf("IsUnsure = false for legacy Explained record with %s role_fit, want true", rd)
			}

			cPlain := NewRankContext([]ledger.Record{legacy}, nil, now)
			if !cPlain.IsUnsure(legacy) {
				t.Fatalf("RankContext.IsUnsure = false for legacy %s record, want true", rd)
			}
			resPlain := cPlain.ScoreOf(legacy)
			if math.Abs(resPlain.Gate-DefaultWeights().UnsureGate) > 1e-9 {
				t.Fatalf("Gate = %v, want UnsureGate %v", resPlain.Gate, DefaultWeights().UnsureGate)
			}

			// Manual override resolving role_fit clears RankContext.IsUnsure and lifts UnsureGate.
			cManual := NewRankContext([]ledger.Record{legacy}, nil, now)
			cManual.Manual = func(_ ledger.Record, slot string) (string, bool) {
				if slot == "role_fit" {
					return "strong_fit", true
				}
				return "", false
			}
			if cManual.IsUnsure(legacy) {
				t.Fatalf("manual override of %s role_fit did not clear RankContext.IsUnsure", rd)
			}
			if !IsUnsure(legacy) {
				t.Fatal("raw package-level IsUnsure must remain true")
			}
			resManual := cManual.ScoreOf(legacy)
			if resManual.Gate <= resPlain.Gate {
				t.Errorf("manual resolved gate %v should exceed unsure gate %v", resManual.Gate, resPlain.Gate)
			}

			// Valid escalation shadow resolving role_fit clears RankContext.IsUnsure and lifts UnsureGate.
			escalated := legacy
			escalated.Annotations = make(map[string]string, len(legacy.Annotations)+3)
			for k, v := range legacy.Annotations {
				escalated.Annotations[k] = v
			}
			pre := ledger.AnnTriagePrefix + "role_fit"
			escalated.Annotations[pre+ledger.AnnTriageSuffixShadow] = "strong_fit"
			escalated.Annotations[pre+ledger.AnnTriageSuffixShadowBackend] = ShadowEscalate
			escalated.Annotations[pre+ledger.AnnTriageSuffixShadowReading] = "answered"

			cEsc := NewRankContext([]ledger.Record{escalated}, nil, now)
			cEsc.EscalateBelowP = 0.60
			if cEsc.IsUnsure(escalated) {
				t.Fatalf("valid escalation shadow resolving %s role_fit did not clear RankContext.IsUnsure", rd)
			}
			resEsc := cEsc.ScoreOf(escalated)
			if resEsc.Gate <= resPlain.Gate {
				t.Errorf("escalation resolved gate %v should exceed unsure gate %v", resEsc.Gate, resPlain.Gate)
			}

			// Escalation disabled (EscalateBelowP == 0) keeps it unsure.
			cEscOff := NewRankContext([]ledger.Record{escalated}, nil, now)
			if !cEscOff.IsUnsure(escalated) {
				t.Fatalf("with EscalateBelowP=0, %s record must remain unsure", rd)
			}
		})
	}
}

func TestIsUnsureGuardrailsForEmptyDescriptionAndShadowReadings(t *testing.T) {
	emptyDesc := ledger.Record{
		Key:    "gh:acme:empty-desc",
		Status: posting.Unsure,
		Annotations: map[string]string{
			ledger.AnnTriagePrefix + "skipped": "empty_description",
			"triage.role_fit.reading":          "failed",
		},
	}
	if IsUnsure(emptyDesc) {
		t.Fatal("IsUnsure = true for empty_description record, want false")
	}

	shadowFailed := ledger.Record{
		Key:    "gh:acme:shadow-failed",
		Status: posting.Explained,
		Annotations: map[string]string{
			"triage.role_fit":                 "strong_fit",
			"triage.role_fit.reading":         "answered",
			"triage.role_fit.shadow_reading":  "failed",
			"triage.work_mode.shadow_reading": "refused",
		},
	}
	if IsUnsure(shadowFailed) {
		t.Fatal("IsUnsure = true when only shadow readings failed/refused, want false")
	}
}
