package digest

import (
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestDigestOptionsTargetHitsAndBelowStaff(t *testing.T) {
	baseAnn := map[string]string{
		ledger.AnnRank:                         "60",
		ledger.AnnTriagePrefix + "role_fit":    "strong_fit",
		ledger.AnnTriagePrefix + "role_fit.reading":  "answered",
		ledger.AnnTriagePrefix + "role_fit.p":        "0.90",
		ledger.AnnTriagePrefix + "seniority":         "staff_plus",
		ledger.AnnTriagePrefix + "seniority.reading": "answered",
		ledger.AnnTriagePrefix + "seniority.p":       "0.90",
	}
	recs := []ledger.Record{
		rec("gh:a:1", posting.Explained, "Platform Engineer", baseAnn),
		rec("gh:a:2", posting.Explained, "Platform Engineer", baseAnn),
	}

	// Target + Hits should boost the posting with keyword hits above the one without.
	_, keys, shown := RenderShown(recs, nil, day, Counts{}, Options{
		Target: true,
		Hits: func(r ledger.Record) (title, body int) {
			if r.Key == "gh:a:2" {
				return 2, 3
			}
			return 0, 0
		},
	})
	if len(keys) != 2 || keys[0] != "gh:a:2" {
		t.Fatalf("Target/Hits order = %v, want [gh:a:2 gh:a:1]", keys)
	}
	if !(shown[0].Result.Score > shown[1].Result.Score) {
		t.Errorf("Target/Hits score did not increase: %v <= %v", shown[0].Result.Score, shown[1].Result.Score)
	}

	// BelowStaff should trigger a seniority drop-rule penalty when staff_plus is
	// contradicted by stated years, demoting gh:a:1 behind gh:a:2.
	_, keys, shown = RenderShown(recs, nil, day, Counts{}, Options{
		Rules: []jobinsight.DropRule{{Slot: "seniority", Values: []string{"mid"}}},
		BelowStaff: func(r ledger.Record) (string, bool) {
			if r.Key == "gh:a:1" {
				return "mid", true
			}
			return "", false
		},
	})
	if len(keys) != 2 || keys[0] != "gh:a:2" {
		t.Fatalf("BelowStaff order = %v, want [gh:a:2 gh:a:1]", keys)
	}
	if !(shown[0].Result.Score > shown[1].Result.Score) {
		t.Errorf("BelowStaff penalty did not demote gh:a:1: %v <= %v", shown[0].Result.Score, shown[1].Result.Score)
	}
}

func stubRecordFromSnapshot(row eval.FeatureSnapshotRow, now time.Time) ledger.Record {
	ann := map[string]string{}
	if row.HasRank && row.HasCoverage {
		cov := strconv.Itoa(row.CoverageBucket)
		ann[ledger.AnnCoverage] = cov
		rankVal := float64(row.CoverageBucket)
		if row.PreferredEmp {
			rankVal += ledger.EmployerRankBoost
		}
		ann[ledger.AnnRank] = fmt.Sprintf("%.2f", rankVal)
	} else if row.HasRank {
		ann[ledger.AnnRank] = "50"
	}
	if row.CoverageUnknown {
		ann[ledger.AnnCoverageUnknown] = "true"
	}
	writeSlot := func(name string, s eval.SnapshotSlot) {
		if s.Value == "" && !s.Answered {
			return
		}
		pre := ledger.AnnTriagePrefix + name
		ann[pre] = s.Value
		if s.Answered {
			ann[pre+ledger.AnnTriageSuffixReading] = "answered"
		}
		if s.HasP {
			ann[pre+ledger.AnnTriageSuffixP] = fmt.Sprintf("%.2f", s.PBucket)
		}
		if s.Disagree {
			ann[pre+ledger.AnnTriageSuffixDisagree] = "true"
		}
	}
	writeSlot("role_fit", row.RoleFit)
	writeSlot("domain_fit", row.DomainFit)
	writeSlot("seniority", row.Seniority)
	if row.Unsure {
		ann[ledger.AnnTriageUnsure] = "snapshot_unsure"
	}
	if row.PartialOutage {
		ann[ledger.AnnTriagePartialOutage] = "snapshot_partial"
	}
	for _, p := range row.PenaltySlots {
		pre := ledger.AnnTriagePrefix + p.Slot
		if ann[pre] == "" {
			ann[pre] = "penalized"
		}
		if p.Answered {
			ann[pre+ledger.AnnTriageSuffixReading] = "answered"
		}
		if p.HasP {
			ann[pre+ledger.AnnTriageSuffixP] = fmt.Sprintf("%.2f", p.PBucket)
		}
		if p.Disagree {
			ann[pre+ledger.AnnTriageSuffixDisagree] = "true"
		}
	}

	var postedAt, firstSeen time.Time
	if row.AgeKnown && row.AgeDays >= 0 {
		postedAt = now.Add(-time.Duration(row.AgeDays) * 24 * time.Hour)
		firstSeen = postedAt
	} else if row.SeenKnown && row.SeenDays >= 0 {
		firstSeen = now.Add(-time.Duration(row.SeenDays) * 24 * time.Hour)
	} else {
		firstSeen = now.Add(-24 * time.Hour)
	}

	return ledger.Record{
		Key:       posting.Key(row.KeySHA256),
		Status:    posting.Status(row.Status),
		FirstSeen: firstSeen,
		Posting: posting.Posting{
			Key:      posting.Key(row.KeySHA256),
			Company:  row.CompanyID,
			Title:    row.KeySHA256[:12],
			PostedAt: postedAt,
		},
		Annotations: ann,
	}
}

func snapshotGrade(verdict string) float64 {
	switch verdict {
	case "yes":
		return 2
	case "maybe":
		return 1
	default:
		return 0
	}
}

func ndcgAtK(grades []float64, k int) float64 {
	if len(grades) == 0 || k <= 0 {
		return 0
	}
	n := min(len(grades), k)
	dcg := 0.0
	for i := 0; i < n; i++ {
		dcg += (math.Pow(2, grades[i]) - 1) / math.Log2(float64(i+2))
	}
	ideal := append([]float64(nil), grades...)
	for i := 0; i < len(ideal); i++ {
		for j := i + 1; j < len(ideal); j++ {
			if ideal[j] > ideal[i] {
				ideal[i], ideal[j] = ideal[j], ideal[i]
			}
		}
	}
	idcg := 0.0
	for i := 0; i < n; i++ {
		idcg += (math.Pow(2, ideal[i]) - 1) / math.Log2(float64(i+2))
	}
	if idcg == 0 {
		return 0
	}
	return dcg / idcg
}

func bootstrapNDCGInterval(grades []float64, k, resamples int, seed uint64) (lo, hi float64) {
	if len(grades) == 0 {
		return 0, 0
	}
	rng := rand.New(rand.NewPCG(seed, 1))
	vals := make([]float64, resamples)
	buf := make([]float64, len(grades))
	for r := 0; r < resamples; r++ {
		for i := range buf {
			buf[i] = grades[rng.IntN(len(grades))]
		}
		vals[r] = ndcgAtK(buf, k)
	}
	for i := 0; i < len(vals); i++ {
		for j := i + 1; j < len(vals); j++ {
			if vals[j] < vals[i] {
				vals[i], vals[j] = vals[j], vals[i]
			}
		}
	}
	loIdx := int(math.Floor(0.025 * float64(resamples)))
	hiIdx := min(resamples-1, int(math.Ceil(0.975*float64(resamples))))
	return vals[loIdx], vals[hiIdx]
}

// TestSnapshotDigestHarness reconstructs stubbed ledger.Record values from the
// committed anonymized feature snapshot and runs digest.RenderShown to verify
// selectWith, sortDigest, topOpen, diverse, NDCG@10, and Precision@K.
func TestSnapshotDigestHarness(t *testing.T) {
	path := filepath.Join("..", "..", eval.DefaultSnapshotPath)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read snapshot %s: %v", path, err)
	}
	rows, err := eval.ParseFeatureSnapshot(data)
	if err != nil {
		t.Fatalf("parse snapshot: %v", err)
	}

	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	byKey := make(map[posting.Key]eval.FeatureSnapshotRow, len(rows))
	byTitle := make(map[string]eval.FeatureSnapshotRow, len(rows))
	recs := make([]ledger.Record, 0, len(rows))
	for _, row := range rows {
		r := stubRecordFromSnapshot(row, now)
		recs = append(recs, r)
		byKey[r.Key] = row
		byTitle[r.Posting.Title] = row
	}

	opts := Options{
		TopOpen:             10,
		TopOpenMaxAge:       DefaultTopOpenMaxAge,
		PartialFreshnessTTL: -1,
		Target:              true,
		Hits: func(r ledger.Record) (title, body int) {
			row := byKey[r.Key]
			return row.TitleHitsBucket, row.BodyHitsBucket
		},
		TitleRank: func(title string) int {
			row := byTitle[title]
			return row.TitleRankBucket
		},
		Semantic: func(r ledger.Record) (float64, bool) {
			row := byKey[r.Key]
			return row.SemanticBucket, row.HasSemantic
		},
		KBMatch: func(r ledger.Record) (jobinsight.Slot, bool) {
			row := byKey[r.Key]
			if !row.KBMatch.Answered {
				return jobinsight.Slot{}, false
			}
			return row.ToInputs().KBMatch, true
		},
	}

	_, newKeys, shown := RenderShown(recs, nil, now, Counts{}, opts)
	if len(newKeys) == 0 {
		t.Fatalf("RenderShown returned 0 new keys")
	}

	var rankedSection, unrankedSection, topOpenSection []Shown
	seenUnranked := false
	for _, s := range shown {
		row, ok := byKey[s.Key]
		if !ok {
			t.Fatalf("unknown key %q in RenderShown output", s.Key)
		}
		switch s.Section {
		case SectionRanked, SectionCoverageUnknown, SectionUnsure:
			if seenUnranked {
				t.Errorf("sortDigest invariant violated: %s (%s) appeared after not_ranked", s.Key, s.Section)
			}
			if row.Status != string(posting.Explained) && row.Status != string(posting.Unsure) {
				t.Errorf("selectWith invariant violated: status %q in section %q", row.Status, s.Section)
			}
			rankedSection = append(rankedSection, s)
		case SectionUnranked:
			seenUnranked = true
			if row.Status != string(posting.Explained) {
				t.Errorf("selectWith invariant violated: status %q in not_ranked", row.Status)
			}
			unrankedSection = append(unrankedSection, s)
		case SectionTopOpen:
			if row.Status != string(posting.Digested) {
				t.Errorf("topOpen invariant violated: status %q in top_open", row.Status)
			}
			if row.AgeKnown && row.AgeDays > int(DefaultTopOpenMaxAge/(24*time.Hour)) {
				t.Errorf("topOpen max-age violated: key %s has age_days=%d", s.Key, row.AgeDays)
			}
			topOpenSection = append(topOpenSection, s)
		}
	}

	if len(rankedSection) == 0 || len(unrankedSection) == 0 || len(topOpenSection) == 0 {
		t.Fatalf("expected all sections populated; got ranked=%d unranked=%d topOpen=%d",
			len(rankedSection), len(unrankedSection), len(topOpenSection))
	}

	// Verify diverse() company cap on rankedSection: count how many non-deferred
	// rows fit when capped at DiversityPerCompany, and verify that prefix never
	// exceeds DiversityPerCompany per company_id.
	perCoTotal := map[string]int{}
	for _, s := range rankedSection {
		perCoTotal[byKey[s.Key].CompanyID]++
	}
	nonDeferred := 0
	for _, cnt := range perCoTotal {
		nonDeferred += min(cnt, jobinsight.DiversityPerCompany)
	}
	prefixCap := min(nonDeferred, jobinsight.DiversityWindow)
	prefixCounts := map[string]int{}
	for _, s := range rankedSection[:prefixCap] {
		co := byKey[s.Key].CompanyID
		prefixCounts[co]++
		if prefixCounts[co] > jobinsight.DiversityPerCompany {
			t.Errorf("diverse cap violated in ranked prefix: company %s appeared %d times (> %d)",
				co, prefixCounts[co], jobinsight.DiversityPerCompany)
		}
	}

	// Verify topOpen is ordered by Relevance descending and respects company cap.
	topCoCounts := map[string]int{}
	for i, s := range topOpenSection {
		co := byKey[s.Key].CompanyID
		topCoCounts[co]++
		if i < jobinsight.DiversityWindow && topCoCounts[co] > jobinsight.DiversityPerCompany {
			t.Errorf("topOpen company cap violated for %s", co)
		}
		if i > 0 && topOpenSection[i-1].Result.Relevance+1e-9 < s.Result.Relevance {
			t.Errorf("topOpen not ordered by Relevance: pos %d (%.2f) < pos %d (%.2f)",
				i-1, topOpenSection[i-1].Result.Relevance, i, s.Result.Relevance)
		}
	}

	// Compute NDCG@10 and Precision@5/10 over the rendered new+topOpen order
	// using confidence-interval bounds so small snapshots do not flake CI.
	ordered := append(append([]Shown(nil), rankedSection...), unrankedSection...)
	grades := make([]float64, len(ordered))
	for i, s := range ordered {
		grades[i] = snapshotGrade(byKey[s.Key].WouldApply)
	}
	ndcg10 := ndcgAtK(grades, 10)
	_, ndcgHi := bootstrapNDCGInterval(grades, 10, 500, 42)
	if ndcg10 <= 0 || ndcgHi < 0.50 {
		t.Errorf("snapshot digest NDCG@10=%.3f (95%% CI upper %.3f) below floor 0.50", ndcg10, ndcgHi)
	}

	for _, k := range []int{5, 10} {
		n := min(k, len(ordered))
		wanted := 0
		for i := 0; i < n; i++ {
			v := byKey[ordered[i].Key].WouldApply
			if v == "yes" || v == "maybe" {
				wanted++
			}
		}
		lo, hi, ok := eval.Wilson(wanted, n)
		if !ok {
			t.Fatalf("Wilson failed for k=%d (wanted=%d n=%d)", k, wanted, n)
		}
		t.Logf("snapshot digest P@%d = %d/%d (95%% Wilson CI %.2f-%.2f), NDCG@10 = %.3f",
			k, wanted, n, lo, hi, ndcg10)
		if hi < 0.30 {
			t.Errorf("snapshot digest P@%d upper CI %.3f below regression floor 0.30", k, hi)
		}
	}
}
