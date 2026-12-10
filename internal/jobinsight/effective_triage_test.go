package jobinsight

import (
	"math"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func fullManual(slots map[string]string) func(ledger.Record, string) (string, bool) {
	return func(_ ledger.Record, slot string) (string, bool) {
		v, ok := slots[slot]
		return v, ok
	}
}

func TestRankContextIsUnsureAndUnsureGate(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	basePosting := posting.Posting{
		Key:      "gh:acme:1",
		Company:  "Acme",
		Title:    "Platform Engineer",
		PostedAt: now.Add(-24 * time.Hour),
	}

	unsureRec := ledger.Record{
		Key:       basePosting.Key,
		Status:    posting.Unsure,
		Posting:   basePosting,
		FirstSeen: now.Add(-24 * time.Hour),
		Annotations: map[string]string{
			ledger.AnnRank:                       "80",
			ledger.AnnCoverage:                   "80",
			ledger.AnnTriagePrefix + "unsure":    "role_fit abstained",
			"triage.role_fit":                    "",
			"triage.role_fit.reading":            "abstained",
			"triage.sponsorship":                 "sponsors_visa",
			"triage.sponsorship.reading":         "answered",
			"triage.work_mode":                   "remote",
			"triage.work_mode.reading":           "answered",
			"triage.seniority":                   "senior",
			"triage.seniority.reading":           "answered",
		},
	}

	resolvedManual := map[string]string{
		"role_fit":    "strong_fit",
		"sponsorship": "sponsors_visa",
		"work_mode":   "remote",
		"seniority":   "senior",
	}

	t.Run("raw unsure keeps UnsureGate", func(t *testing.T) {
		c := NewRankContext([]ledger.Record{unsureRec}, nil, now)
		if !IsUnsure(unsureRec) {
			t.Fatal("package IsUnsure should be true")
		}
		if !c.IsUnsure(unsureRec) {
			t.Fatal("RankContext.IsUnsure should be true without manual/escalation resolution")
		}
		in := InputsFor(unsureRec, c)
		if !in.Unsure {
			t.Fatal("Inputs.Unsure should be true")
		}
		res := c.ScoreOf(unsureRec)
		if math.Abs(res.Gate-DefaultWeights().UnsureGate) > 1e-6 {
			t.Fatalf("Gate = %v, want UnsureGate %v", res.Gate, DefaultWeights().UnsureGate)
		}
	})

	t.Run("full current manual reading clears IsUnsure and UnsureGate", func(t *testing.T) {
		c := NewRankContext([]ledger.Record{unsureRec}, nil, now)
		c.Manual = fullManual(resolvedManual)
		if !IsUnsure(unsureRec) {
			t.Fatal("raw package IsUnsure must remain true")
		}
		if c.IsUnsure(unsureRec) {
			t.Fatal("RankContext.IsUnsure should be false when all 4 slots are answered by Manual")
		}
		in := InputsFor(unsureRec, c)
		if in.Unsure {
			t.Fatal("Inputs.Unsure should be false for resolved posting")
		}
		res := c.ScoreOf(unsureRec)
		if math.Abs(res.Gate-1.0) > 1e-6 {
			t.Fatalf("Gate = %v, want 1.0 without UnsureGate", res.Gate)
		}
	})

	t.Run("stale manual reading falls back and keeps IsUnsure", func(t *testing.T) {
		c := NewRankContext([]ledger.Record{unsureRec}, nil, now)
		// Stale manual readings return ("", false) from Manual.
		c.Manual = func(ledger.Record, string) (string, bool) { return "", false }
		if !c.IsUnsure(unsureRec) {
			t.Fatal("stale manual reading must not clear RankContext.IsUnsure")
		}
		res := c.ScoreOf(unsureRec)
		if math.Abs(res.Gate-DefaultWeights().UnsureGate) > 1e-6 {
			t.Fatalf("Gate = %v, want UnsureGate %v", res.Gate, DefaultWeights().UnsureGate)
		}
	})

	t.Run("partial manual reading leaves IsUnsure true", func(t *testing.T) {
		c := NewRankContext([]ledger.Record{unsureRec}, nil, now)
		c.Manual = fullManual(map[string]string{
			"sponsorship": "sponsors_visa",
			"work_mode":   "remote",
			"seniority":   "senior",
		})
		if !c.IsUnsure(unsureRec) {
			t.Fatal("partial manual reading missing role_fit must keep RankContext.IsUnsure true")
		}
	})

	t.Run("unlisted manual value does not clear IsUnsure", func(t *testing.T) {
		c := NewRankContext([]ledger.Record{unsureRec}, nil, now)
		c.Manual = fullManual(map[string]string{
			"role_fit":    "super_great_unlisted",
			"sponsorship": "sponsors_visa",
			"work_mode":   "remote",
			"seniority":   "senior",
		})
		if !c.IsUnsure(unsureRec) {
			t.Fatal("unlisted manual value must not clear RankContext.IsUnsure")
		}
	})

	t.Run("empty annotations on unsure record stays unsure", func(t *testing.T) {
		empty := ledger.Record{Key: "gh:acme:empty", Status: posting.Unsure, Posting: basePosting}
		c := NewRankContext([]ledger.Record{empty}, nil, now)
		if !c.IsUnsure(empty) {
			t.Fatal("unsure record with nil annotations must stay unsure")
		}
	})

	t.Run("non-unsure record with empty annotations stays not unsure", func(t *testing.T) {
		plain := ledger.Record{Key: "gh:acme:plain", Status: posting.Explained, Posting: basePosting}
		c := NewRankContext([]ledger.Record{plain}, nil, now)
		if c.IsUnsure(plain) {
			t.Fatal("non-unsure record must return false from RankContext.IsUnsure")
		}
	})

	t.Run("valid escalation resolves low-p unsure record while unlisted escalation does not", func(t *testing.T) {
		escRec := ledger.Record{
			Key:       "gh:acme:esc",
			Status:    posting.Explained,
			Posting:   basePosting,
			FirstSeen: now.Add(-24 * time.Hour),
			Annotations: map[string]string{
				ledger.AnnRank:                       "80",
				ledger.AnnCoverage:                   "80",
				ledger.AnnTriagePrefix + "unsure":    "out-of-option primary",
				"triage.role_fit":                    "bogus_primary",
				"triage.role_fit.reading":            "answered",
				"triage.role_fit.p":                  "0.30",
				"triage.role_fit.shadow":             "strong_fit",
				"triage.role_fit.shadow_backend":     ShadowEscalate,
				"triage.role_fit.shadow_reading":     "answered",
				"triage.sponsorship":                 "sponsors_visa",
				"triage.sponsorship.reading":         "answered",
				"triage.work_mode":                   "remote",
				"triage.work_mode.reading":           "answered",
				"triage.seniority":                   "senior",
				"triage.seniority.reading":           "answered",
			},
		}

		cOff := NewRankContext([]ledger.Record{escRec}, nil, now)
		if !cOff.IsUnsure(escRec) {
			t.Fatal("with EscalateBelowP=0, unlisted primary must remain unsure")
		}

		cOn := NewRankContext([]ledger.Record{escRec}, nil, now)
		cOn.EscalateBelowP = 0.75
		if cOn.IsUnsure(escRec) {
			t.Fatal("valid escalation replacing unlisted primary should clear IsUnsure")
		}
		if res := cOn.ScoreOf(escRec); math.Abs(res.Gate-1.0) > 1e-6 {
			t.Fatalf("Gate = %v, want 1.0", res.Gate)
		}

		// Unlisted escalation value must not clear IsUnsure and must fall back to primary.
		badEsc := escRec
		badAnn := map[string]string{}
		for k, v := range escRec.Annotations {
			badAnn[k] = v
		}
		badAnn["triage.role_fit.shadow"] = "unlisted_value"
		badEsc.Annotations = badAnn
		if !cOn.IsUnsure(badEsc) {
			t.Fatal("unlisted escalation value must not clear IsUnsure")
		}
		if got := cOn.SlotFor(badEsc, "role_fit").Value; got != "bogus_primary" {
			t.Fatalf("SlotFor with unlisted escalation = %q, want primary fallback %q", got, "bogus_primary")
		}
	})
}
