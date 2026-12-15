package eval_test

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const rankingSnapshotFixturePath = "testdata/ranking_snapshot.json"

// Relevance floors enforced by TestSnapshotRelevanceGate on the committed
// anonymized feature snapshot under jobinsight.DefaultWeights().
const (
	snapshotMinPrecision10 = 0.80
	snapshotMinPrecision20 = 0.70
	snapshotMinNDCG10      = 0.75
	snapshotMinNDCG20      = 0.70
)

// TestSnapshotRelevanceGate scores the committed anonymized feature snapshot
// with jobinsight.ScoreWith and jobinsight.DefaultWeights(), evaluates
// precision@10 and precision@20 via eval.BuildRelevance, and enforces explicit
// precision@10, precision@20, NDCG@10, and NDCG@20 floors in PR CI.
func TestSnapshotRelevanceGate(t *testing.T) {
	raw, err := os.ReadFile(rankingSnapshotFixturePath)
	if err != nil {
		t.Fatalf("read committed snapshot %s: %v", rankingSnapshotFixturePath, err)
	}
	snap, err := eval.ValidateRankingSnapshot(raw)
	if err != nil {
		t.Fatalf("committed snapshot failed allowlist validation: %v", err)
	}
	if len(snap.Entries) < 20 {
		t.Fatalf("committed snapshot has %d entries, want at least 20 for @10/@20 gates", len(snap.Entries))
	}

	res := eval.EvaluateRankingSnapshot(snap, jobinsight.DefaultWeights())
	t.Logf("snapshot (%s, n=%d): precision@10=%.3f precision@20=%.3f ndcg@10=%.4f ndcg@20=%.4f",
		snap.QuantizedDate, res.Entries, res.Precision10, res.Precision20, res.NDCG10, res.NDCG20)

	if len(res.Relevance.Precision) != 2 {
		t.Fatalf("BuildRelevance returned %d precision rows, want 2 (@10 and @20)", len(res.Relevance.Precision))
	}
	if res.Precision10 < snapshotMinPrecision10 {
		t.Errorf("precision@10 = %.3f, want >= %.3f", res.Precision10, snapshotMinPrecision10)
	}
	if res.Precision20 < snapshotMinPrecision20 {
		t.Errorf("precision@20 = %.3f, want >= %.3f", res.Precision20, snapshotMinPrecision20)
	}
	if res.NDCG10 < snapshotMinNDCG10 {
		t.Errorf("NDCG@10 = %.4f, want >= %.4f", res.NDCG10, snapshotMinNDCG10)
	}
	if res.NDCG20 < snapshotMinNDCG20 {
		t.Errorf("NDCG@20 = %.4f, want >= %.4f", res.NDCG20, snapshotMinNDCG20)
	}
}

// TestRankingSnapshotPIIHygiene verifies that:
//  1. The committed snapshot passes strict allowlist validation with zero
//     disallowed strings or PII.
//  2. BuildRankingSnapshot strips all free-text fields (titles, companies,
//     URLs, descriptions, locations, notes, raw timestamps, raw keys, and
//     custom backend names) and produces deterministic output on the same UTC day.
//  3. ValidateRankingSnapshot rejects any injected free text, unknown fields,
//     unhashed keys, raw timestamps, or invalid enums.
func TestRankingSnapshotPIIHygiene(t *testing.T) {
	t.Run("committed_fixture_strict_allowlist", func(t *testing.T) {
		raw, err := os.ReadFile(rankingSnapshotFixturePath)
		if err != nil {
			t.Fatalf("read committed snapshot: %v", err)
		}
		if _, err := eval.ValidateRankingSnapshot(raw); err != nil {
			t.Fatalf("committed snapshot failed allowlist validation: %v", err)
		}
		lower := strings.ToLower(string(raw))
		for _, forbidden := range []string{"http://", "https://", "@", "title", "company", "description", "location", "notes"} {
			// Note: "title_signals", "title_rank", "title_hits", and "company"
			// are allowlisted schema field names; check for URLs and emails here,
			// while ValidateRankingSnapshot enforces the complete key/string AST allowlist.
			if forbidden == "http://" || forbidden == "https://" || forbidden == "@" {
				if strings.Contains(lower, forbidden) {
					t.Errorf("committed snapshot contains forbidden substring %q", forbidden)
				}
			}
		}
	})

	t.Run("exporter_strips_canary_pii_and_is_deterministic", func(t *testing.T) {
		canaries := []string{
			"SECRET_TITLE_CANARY",
			"SecretCorpLLC",
			"https://secret.example.invalid/jobs/99999",
			"San Francisco, CA (Secret HQ)",
			"Confidential JD body with john.doe@example.com and SSN 123-45-6789",
			"gh:secretcorp:99999",
			"openrouter/secret-internal-endpoint.corp",
			"lappi-private-shadow-host",
			"14:23:11",
		}
		postedAt := time.Date(2026, 11, 2, 14, 23, 11, 0, time.UTC)
		firstSeen := time.Date(2026, 11, 3, 9, 17, 44, 0, time.UTC)
		rec := ledger.Record{
			Key:       posting.Key("gh:secretcorp:99999"),
			Status:    posting.Scored,
			FirstSeen: firstSeen,
			Posting: posting.Posting{
				Key:         posting.Key("gh:secretcorp:99999"),
				ATS:         posting.Greenhouse,
				Company:     "SecretCorpLLC",
				Title:       "SECRET_TITLE_CANARY",
				Location:    "San Francisco, CA (Secret HQ)",
				URL:         "https://secret.example.invalid/jobs/99999",
				Description: "Confidential JD body with john.doe@example.com and SSN 123-45-6789",
				PostedAt:    postedAt,
			},
			Annotations: map[string]string{
				ledger.AnnTriagePrefix + "role_fit":                                       "strong_fit",
				ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixReading:       "answered",
				ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixP:             "0.91",
				ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixBackend:       "openrouter/secret-internal-endpoint.corp",
				ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixShadowBackend: "lappi-private-shadow-host",
				ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixDisagree:      "true",
				ledger.AnnTriagePrefix + "seniority":                                      "mid",
				ledger.AnnTriagePrefix + "seniority" + ledger.AnnTriageSuffixReading:      "answered",
				ledger.AnnCoverage: "84",
			},
		}
		labels := map[posting.Key]eval.Entry{
			rec.Key: {
				Key:       rec.Key,
				Labels:    map[string]string{eval.WouldApply: "yes"},
				LabeledAt: time.Date(2026, 11, 4, 18, 45, 59, 0, time.UTC),
				Source:    "decile:10",
			},
		}

		// Two different times on the same UTC day must produce byte-identical output.
		t1 := time.Date(2026, 11, 5, 3, 12, 0, 0, time.UTC)
		t2 := time.Date(2026, 11, 5, 22, 59, 59, 0, time.UTC)
		rc1 := jobinsight.NewRankContext([]ledger.Record{rec}, nil, t1)
		rc2 := jobinsight.NewRankContext([]ledger.Record{rec}, nil, t2)

		snap1, stats1, err := eval.BuildRankingSnapshot([]ledger.Record{rec}, labels, rc1, t1)
		if err != nil {
			t.Fatalf("BuildRankingSnapshot(t1): %v", err)
		}
		if stats1.Exported != 1 {
			t.Fatalf("exported = %d, want 1", stats1.Exported)
		}
		raw1, err := eval.MarshalRankingSnapshot(snap1)
		if err != nil {
			t.Fatalf("MarshalRankingSnapshot(t1): %v", err)
		}

		snap2, _, err := eval.BuildRankingSnapshot([]ledger.Record{rec}, labels, rc2, t2)
		if err != nil {
			t.Fatalf("BuildRankingSnapshot(t2): %v", err)
		}
		raw2, err := eval.MarshalRankingSnapshot(snap2)
		if err != nil {
			t.Fatalf("MarshalRankingSnapshot(t2): %v", err)
		}
		if !bytes.Equal(raw1, raw2) {
			t.Fatalf("exports on same UTC day differed:\n%s\nvs\n%s", raw1, raw2)
		}

		outStr := string(raw1)
		for _, c := range canaries {
			if strings.Contains(outStr, c) {
				t.Errorf("exported snapshot leaked canary %q:\n%s", c, outStr)
			}
		}
		if snap1.QuantizedDate != "2026-11-05" {
			t.Errorf("quantized_date = %q, want 2026-11-05", snap1.QuantizedDate)
		}
		if snap1.Entries[0].Inputs.RoleFit.Backend != "primary" {
			t.Errorf("role_fit.backend = %q, want primary", snap1.Entries[0].Inputs.RoleFit.Backend)
		}
		if snap1.Entries[0].Inputs.RoleFit.ShadowBackend != "shadow" {
			t.Errorf("role_fit.shadow_backend = %q, want shadow", snap1.Entries[0].Inputs.RoleFit.ShadowBackend)
		}
	})

	t.Run("validator_rejects_disallowed_strings_and_fields", func(t *testing.T) {
		base := eval.RankingSnapshot{
			SchemaVersion: eval.RankingSnapshotVersion,
			QuantizedDate: "2026-11-05",
			Entries: []eval.RankingSnapshotRow{
				{
					KeyHash:    eval.HashPostingKey("gh:acme:1"),
					WouldApply: "yes",
					Source:     "decile:10",
					Inputs: eval.SnapshotInputs{
						RoleFit: eval.SnapshotSlot{Value: "strong_fit", Answered: true, P: 0.9, HasP: true, Backend: "primary"},
					},
				},
			},
		}
		validRaw, err := eval.MarshalRankingSnapshot(base)
		if err != nil {
			t.Fatalf("marshal valid base: %v", err)
		}

		cases := []struct {
			name   string
			mutate func(map[string]any)
		}{
			{
				name:   "unknown_root_field",
				mutate: func(m map[string]any) { m["notes"] = "owner note" },
			},
			{
				name:   "raw_rfc3339_timestamp",
				mutate: func(m map[string]any) { m["quantized_date"] = "2026-11-05T14:23:11Z" },
			},
			{
				name: "free_text_title_field_on_row",
				mutate: func(m map[string]any) {
					row := m["entries"].([]any)[0].(map[string]any)
					row["title"] = "Senior Software Engineer"
				},
			},
			{
				name: "unhashed_key",
				mutate: func(m map[string]any) {
					row := m["entries"].([]any)[0].(map[string]any)
					row["key_hash"] = "gh:acme:1"
				},
			},
			{
				name: "invalid_would_apply",
				mutate: func(m map[string]any) {
					row := m["entries"].([]any)[0].(map[string]any)
					row["would_apply"] = "skip"
				},
			},
			{
				name: "free_text_source",
				mutate: func(m map[string]any) {
					row := m["entries"].([]any)[0].(map[string]any)
					row["source"] = "dropped:sponsorship:no_visa_for_owner"
				},
			},
			{
				name: "free_text_role_fit_value",
				mutate: func(m map[string]any) {
					in := m["entries"].([]any)[0].(map[string]any)["inputs"].(map[string]any)
					in["role_fit"].(map[string]any)["value"] = "great match at Acme"
				},
			},
			{
				name: "custom_backend_name",
				mutate: func(m map[string]any) {
					in := m["entries"].([]any)[0].(map[string]any)["inputs"].(map[string]any)
					in["role_fit"].(map[string]any)["backend"] = "openrouter/liquid-d1.3"
				},
			},
			{
				name: "out_of_range_p",
				mutate: func(m map[string]any) {
					in := m["entries"].([]any)[0].(map[string]any)["inputs"].(map[string]any)
					in["role_fit"].(map[string]any)["p"] = 1.5
				},
			},
			{
				name: "disallowed_penalty_slot_name",
				mutate: func(m map[string]any) {
					in := m["entries"].([]any)[0].(map[string]any)["inputs"].(map[string]any)
					in["penalties"] = []any{
						map[string]any{
							"name": "company_secret",
							"slot": map[string]any{"value": "strong_fit", "answered": true},
						},
					}
				},
			},
			{
				name: "duplicate_key_hash",
				mutate: func(m map[string]any) {
					entries := m["entries"].([]any)
					m["entries"] = append(entries, entries[0])
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var obj map[string]any
				if err := json.Unmarshal(validRaw, &obj); err != nil {
					t.Fatalf("unmarshal base: %v", err)
				}
				tc.mutate(obj)
				mutated, err := json.Marshal(obj)
				if err != nil {
					t.Fatalf("marshal mutated: %v", err)
				}
				if _, err := eval.ValidateRankingSnapshot(mutated); err == nil {
					t.Errorf("ValidateRankingSnapshot accepted %s: %s", tc.name, mutated)
				}
			})
		}

		// Trailing JSON must also be rejected.
		if _, err := eval.ValidateRankingSnapshot(append(bytes.Clone(validRaw), []byte("{}")...)); err == nil {
			t.Errorf("ValidateRankingSnapshot accepted trailing JSON")
		}
	})
}
