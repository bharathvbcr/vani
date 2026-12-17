package digest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestMergedDigestOrdersHighCoverageUnknownAndUnsureAboveMismatch(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	lowMismatch := rec("gh:a:1", posting.Explained, "Account Executive", map[string]string{
		ledger.AnnRank:            "40",
		ledger.AnnCoverage:        "40",
		"triage.role_fit":         "mismatch_domain",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.95",
	})
	lowMismatch.Posting.Company = "Alpha"
	lowMismatch.Posting.PostedAt = now.Add(-30 * 24 * time.Hour)

	highCovUnknown := rec("gh:b:2", posting.Explained, "Systems Engineer", map[string]string{
		ledger.AnnCoverageUnknown: ledger.CoverageNoMustHaves,
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.95",
	})
	highCovUnknown.Posting.Company = "Beta"
	highCovUnknown.Posting.PostedAt = now.Add(-2 * time.Hour)

	highUnsure := rec("gh:c:3", posting.Unsure, "Distributed Systems Engineer", map[string]string{
		ledger.AnnRank:               "90",
		ledger.AnnCoverage:           "90",
		"triage.role_fit":            "strong_fit",
		"triage.role_fit.reading":    "answered",
		"triage.role_fit.p":          "0.95",
		"triage.sponsorship.reading": "abstained",
	})
	highUnsure.Posting.Company = "Gamma"
	highUnsure.Posting.PostedAt = now.Add(-2 * time.Hour)

	unscored := rec("gh:d:4", posting.Explained, "Skipped DevPrism Role", map[string]string{
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.95",
	})
	unscored.Posting.Company = "Delta"
	unscored.Posting.PostedAt = now.Add(-1 * time.Hour)

	md, keys, shown := RenderShown([]ledger.Record{lowMismatch, highCovUnknown, highUnsure, unscored}, nil, now, Counts{}, Options{})

	if strings.Contains(md, "## Coverage unknown") || strings.Contains(md, "## Unsure") {
		t.Fatalf("unexpected separate heading in merged digest:\n%s", md)
	}
	if !strings.Contains(md, "## Ranked roles (3)") || !strings.Contains(md, "## Not ranked (1)") {
		t.Fatalf("expected Ranked roles (3) and Not ranked (1):\n%s", md)
	}
	idxCov := strings.Index(md, "### Systems Engineer at Beta")
	idxUns := strings.Index(md, "### Distributed Systems Engineer at Gamma")
	idxMis := strings.Index(md, "### Account Executive at Alpha")
	idxUnr := strings.Index(md, "### Skipped DevPrism Role at Delta")
	if idxCov < 0 || idxUns < 0 || idxMis < 0 || idxUnr < 0 {
		t.Fatalf("missing role in digest:\n%s", md)
	}
	if idxCov > idxMis || idxUns > idxMis {
		t.Errorf("high coverage_unknown (%d) and unsure (%d) should precede low mismatch_domain (%d):\n%s", idxCov, idxUns, idxMis, md)
	}
	if idxMis > idxUnr {
		t.Errorf("Not ranked role (%d) must come after Ranked roles (%d)", idxUnr, idxMis)
	}

	// Granular Shown.Section values preserved in merged reading order.
	if len(keys) != 4 || len(shown) != 4 {
		t.Fatalf("keys=%d shown=%d, want 4", len(keys), len(shown))
	}
	gotSec := map[posting.Key]string{}
	for _, s := range shown {
		gotSec[s.Key] = s.Section
	}
	if gotSec["gh:b:2"] != SectionCoverageUnknown || gotSec["gh:c:3"] != SectionUnsure ||
		gotSec["gh:a:1"] != SectionRanked || gotSec["gh:d:4"] != SectionUnranked {
		t.Errorf("Shown.Section mismatch: %+v", gotSec)
	}
	if shown[3].Key != "gh:d:4" || shown[3].Section != SectionUnranked {
		t.Errorf("last shown should be Not ranked gh:d:4, got %+v", shown[3])
	}
}

func TestDigestManualResolutionRendersEffectiveSlotsAndDropsWhyUnsure(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	r := rec("gh:a:1", posting.Unsure, "Platform Engineer", map[string]string{
		ledger.AnnRank:               "75",
		ledger.AnnCoverage:           "75",
		"triage.role_fit":            "adjacent",
		"triage.role_fit.reading":    "answered",
		"triage.work_mode":           "onsite",
		"triage.work_mode.reading":   "answered",
		"triage.seniority":           "staff_plus",
		"triage.seniority.reading":   "answered",
		"triage.sponsorship.reading": "abstained",
	})
	man := map[string]string{
		"role_fit":    "strong_fit",
		"work_mode":   "remote",
		"sponsorship": "sponsors_visa",
		"seniority":   "senior",
	}
	opts := Options{
		RankContext: &jobinsight.RankContext{
			Manual: func(rec ledger.Record, slot string) (string, bool) {
				if rec.Key != r.Key {
					return "", false
				}
				v, ok := man[slot]
				return v, ok
			},
		},
	}
	md, _, shown := RenderShown([]ledger.Record{r}, nil, now, Counts{}, opts)
	if strings.Contains(md, "- Why unsure:") {
		t.Errorf("resolved posting must omit Why unsure:\n%s", md)
	}
	for _, want := range []string{
		"- role_fit: strong\\_fit",
		"- sponsorship: sponsors\\_visa",
		"- work_mode: remote",
		"- seniority: senior",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("missing resolved slot %q in:\n%s", want, md)
		}
	}
	if len(shown) != 1 || shown[0].Section != SectionRanked {
		t.Errorf("resolved ranked posting should have SectionRanked, got %+v", shown)
	}

	// Verify stale manual reading keeps Why unsure and falls back to primary slots.
	mdStale, _, shownStale := RenderShown([]ledger.Record{r}, nil, now, Counts{}, Options{
		RankContext: &jobinsight.RankContext{
			Manual: func(ledger.Record, string) (string, bool) { return "", false },
		},
	})
	if !strings.Contains(mdStale, "- Why unsure:") || !strings.Contains(mdStale, "- work_mode: onsite") {
		t.Errorf("stale manual must keep Why unsure and primary slots:\n%s", mdStale)
	}
	if len(shownStale) != 1 || shownStale[0].Section != SectionUnsure {
		t.Errorf("stale manual should keep SectionUnsure, got %+v", shownStale)
	}
}

func TestDigestDiversifiesMergedAndNotRankedBuckets(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var recs []ledger.Record

	// 4 merged roles at BigCo (2 with duplicate title, plus coverage_unknown and unsure) + 1 at OtherCo.
	recs = append(recs,
		rec("gh:big:1", posting.Explained, "Backend Engineer", map[string]string{ledger.AnnRank: "90"}),
		rec("gh:big:2", posting.Explained, "Backend Engineer", map[string]string{ledger.AnnCoverageUnknown: ledger.CoverageNoMustHaves}),
		rec("gh:big:3", posting.Explained, "Frontend Engineer", map[string]string{ledger.AnnRank: "85"}),
		rec("gh:big:4", posting.Unsure, "Infra Engineer", map[string]string{ledger.AnnRank: "84"}),
		rec("gh:big:5", posting.Explained, "ML Engineer", map[string]string{ledger.AnnRank: "83"}),
		rec("gh:oth:1", posting.Explained, "Staff Engineer", map[string]string{ledger.AnnRank: "80"}),
	)
	for i := 0; i < 5; i++ {
		recs[i].Posting.Company = "BigCo"
	}
	recs[5].Posting.Company = "OtherCo"

	// Duplicate titles inside Not ranked.
	u1 := rec("gh:unr:1", posting.Explained, "Unscored Dup", nil)
	u2 := rec("gh:unr:2", posting.Explained, "Unscored Dup", nil)
	u1.Posting.Company, u2.Posting.Company = "UnrCo", "UnrCo"
	recs = append(recs, u1, u2)

	md, keys, shown := RenderShown(recs, nil, now, Counts{}, Options{})
	// All 8 keys must still be returned so folded duplicates are marked Digested.
	if len(keys) != len(recs) {
		t.Fatalf("keys=%d, want %d (%v)", len(keys), len(recs), keys)
	}
	// No title folding (#131): every returned key is rendered and shown once,
	// so nothing is marked Digested unseen.
	if len(shown) != len(recs) {
		t.Fatalf("shown=%d, want %d (every role rendered)", len(shown), len(recs))
	}
	seen := map[posting.Key]int{}
	for _, s := range shown {
		seen[s.Key]++
	}
	for _, k := range keys {
		if seen[k] != 1 {
			t.Errorf("key %s shown %d times, want 1", k, seen[k])
		}
	}
	if strings.Contains(md, "- Similar:") {
		t.Errorf("no row may stand for unrendered roles:\n%s", md)
	}
	// Company capping: OtherCo appears before BigCo's 4th role.
	idxOther := strings.Index(md, "### Staff Engineer at OtherCo")
	var big []int
	for i := 0; ; {
		j := strings.Index(md[i:], " at BigCo\n")
		if j < 0 {
			break
		}
		big = append(big, i+j)
		i += j + 1
	}
	if idxOther < 0 || len(big) < 4 || idxOther > big[3] {
		t.Errorf("company capping did not promote OtherCo (%d) ahead of BigCo's 4th role (%v):\n%s", idxOther, big, md)
	}
	_ = fmt.Sprint(jdtriage.Slots, jobinsight.DiversityPerCompany)
}
