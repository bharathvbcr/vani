package digest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestDigestResolvedUnsurePromotionAndEffectiveSlots(t *testing.T) {
	date := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

	mkUnsure := func(key, company, title string, extra map[string]string) ledger.Record {
		ann := map[string]string{
			ledger.AnnTriagePrefix + "unsure": "role_fit abstained",
			"triage.role_fit":                 "adjacent",
			"triage.role_fit.reading":         "abstained",
			"triage.sponsorship":              "not_stated",
			"triage.sponsorship.reading":      "answered",
			"triage.work_mode":                "onsite",
			"triage.work_mode.reading":        "answered",
			"triage.seniority":                "mid",
			"triage.seniority.reading":        "answered",
		}
		for k, v := range extra {
			ann[k] = v
		}
		return ledger.Record{
			Key:       posting.Key(key),
			Status:    posting.Unsure,
			FirstSeen: date.Add(-24 * time.Hour),
			Posting: posting.Posting{
				Key:      posting.Key(key),
				Company:  company,
				Title:    title,
				URL:      "https://example.com/" + key,
				PostedAt: date.Add(-24 * time.Hour),
			},
			Annotations: ann,
		}
	}

	rankedResolved := mkUnsure("gh:a:1", "Alpha", "Systems Engineer", map[string]string{
		ledger.AnnRank:     "82",
		ledger.AnnCoverage: "82",
	})
	covUnknownResolved := mkUnsure("gh:b:1", "Beta", "Backend Engineer", map[string]string{
		ledger.AnnCoverageUnknown: "true",
	})
	unrankedResolved := mkUnsure("gh:c:1", "Gamma", "Infra Engineer", nil)
	stillUnsure := mkUnsure("gh:d:1", "Delta", "ML Engineer", map[string]string{
		ledger.AnnRank:     "75",
		ledger.AnnCoverage: "75",
	})

	manual := map[posting.Key]map[string]string{
		rankedResolved.Key: {
			"role_fit":    "strong_fit",
			"sponsorship": "sponsors_visa",
			"work_mode":   "remote",
			"seniority":   "senior",
		},
		covUnknownResolved.Key: {
			"role_fit":    "partial_fit",
			"sponsorship": "not_stated",
			"work_mode":   "hybrid",
			"seniority":   "mid",
		},
		unrankedResolved.Key: {
			"role_fit":    "strong_fit",
			"sponsorship": "sponsors_visa",
			"work_mode":   "remote",
			"seniority":   "senior",
		},
		// stillUnsure has a stale manual reading (Manual returns false).
	}

	opts := Options{
		Manual: func(r ledger.Record, slot string) (string, bool) {
			if m, ok := manual[r.Key]; ok {
				v, ok := m[slot]
				return v, ok
			}
			return "", false
		},
	}

	recs := []ledger.Record{rankedResolved, covUnknownResolved, unrankedResolved, stillUnsure}
	md, keys, shown := RenderShown(recs, nil, date, Counts{}, opts)

	if len(keys) != 4 {
		t.Fatalf("keys = %v, want 4 keys", keys)
	}
	sectionByKey := map[posting.Key]string{}
	for _, s := range shown {
		sectionByKey[s.Key] = s.Section
	}
	if sectionByKey[rankedResolved.Key] != SectionRanked {
		t.Errorf("rankedResolved section = %q, want %q", sectionByKey[rankedResolved.Key], SectionRanked)
	}
	if sectionByKey[covUnknownResolved.Key] != SectionCoverageUnknown {
		t.Errorf("covUnknownResolved section = %q, want %q", sectionByKey[covUnknownResolved.Key], SectionCoverageUnknown)
	}
	if sectionByKey[unrankedResolved.Key] != SectionUnranked {
		t.Errorf("unrankedResolved section = %q, want %q", sectionByKey[unrankedResolved.Key], SectionUnranked)
	}
	if sectionByKey[stillUnsure.Key] != SectionUnsure {
		t.Errorf("stillUnsure section = %q, want %q", sectionByKey[stillUnsure.Key], SectionUnsure)
	}

	// Verify all four headings remain intact.
	for _, heading := range []string{"## Ranked roles (1)", "## Not ranked (1)", "## Coverage unknown (1)", "## Unsure (1)"} {
		if !strings.Contains(md, heading) {
			t.Errorf("missing heading %q in digest:\n%s", heading, md)
		}
	}

	// Verify resolved role displays manual slot values and omits Why unsure.
	rankedSection := md[strings.Index(md, "## Ranked roles (1)"):strings.Index(md, "## Not ranked (1)")]
	for _, want := range []string{"- role_fit: strong\\_fit", "- sponsorship: sponsors\\_visa", "- work_mode: remote", "- seniority: senior"} {
		if !strings.Contains(rankedSection, want) {
			t.Errorf("ranked section missing %q:\n%s", want, rankedSection)
		}
	}
	if strings.Contains(rankedSection, "- Why unsure:") {
		t.Errorf("resolved posting must omit Why unsure:\n%s", rankedSection)
	}

	// Verify unresolved posting stays in Unsure with primary slot values and Why unsure.
	unsureSection := md[strings.Index(md, "## Unsure (1)"):]
	if !strings.Contains(unsureSection, "- role_fit: adjacent") || !strings.Contains(unsureSection, "- Why unsure:") {
		t.Errorf("unresolved posting should show primary slot and Why unsure:\n%s", unsureSection)
	}
}

func TestDigestDiversifiesUnrankedCoverageUnknownAndUnsure(t *testing.T) {
	date := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

	mkRec := func(key, company, title string, status posting.Status, ann map[string]string) ledger.Record {
		return ledger.Record{
			Key:       posting.Key(key),
			Status:    status,
			FirstSeen: date.Add(-12 * time.Hour),
			Posting: posting.Posting{
				Key:      posting.Key(key),
				Company:  company,
				Title:    title,
				URL:      "https://example.com/" + key,
				PostedAt: date.Add(-12 * time.Hour),
			},
			Annotations: ann,
		}
	}

	var recs []ledger.Record
	// 1) Not ranked: 3 duplicate titles at Acme + 2 more Acme roles + 1 Beta role.
	for i := range 3 {
		recs = append(recs, mkRec(fmt.Sprintf("gh:nr:dup%d", i), "Acme", "Platform Engineer", posting.Explained, map[string]string{
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered",
		}))
	}
	for i := range 3 {
		recs = append(recs, mkRec(fmt.Sprintf("gh:nr:acme%d", i), "Acme", fmt.Sprintf("Backend Engineer %d", i), posting.Explained, map[string]string{
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered",
		}))
	}
	recs = append(recs, mkRec("gh:nr:beta0", "Beta", "Go Engineer", posting.Explained, map[string]string{
		"triage.role_fit": "partial_fit", "triage.role_fit.reading": "answered",
	}))

	// 2) Coverage unknown: 2 duplicate titles at Gamma + 1 Delta role.
	recs = append(recs,
		mkRec("gh:cu:dup0", "Gamma", "Systems Engineer", posting.Explained, map[string]string{ledger.AnnCoverageUnknown: "true"}),
		mkRec("gh:cu:dup1", "Gamma", "Systems Engineer", posting.Explained, map[string]string{ledger.AnnCoverageUnknown: "true"}),
		mkRec("gh:cu:delta0", "Delta", "Infra Engineer", posting.Explained, map[string]string{ledger.AnnCoverageUnknown: "true"}),
	)

	// 3) Unsure: 2 duplicate titles at Epsilon + 1 Zeta role.
	recs = append(recs,
		mkRec("gh:un:dup0", "Epsilon", "ML Engineer", posting.Unsure, map[string]string{"triage.role_fit.reading": "abstained"}),
		mkRec("gh:un:dup1", "Epsilon", "ML Engineer", posting.Unsure, map[string]string{"triage.role_fit.reading": "abstained"}),
		mkRec("gh:un:zeta0", "Zeta", "Data Engineer", posting.Unsure, map[string]string{"triage.role_fit.reading": "abstained"}),
	)

	md, keys, shown := RenderShown(recs, nil, date, Counts{}, Options{})

	// Every single record (including folded duplicates) must be returned in keys so all are marked Digested.
	if len(keys) != len(recs) {
		t.Fatalf("returned %d keys, want %d (all including folded duplicates)", len(keys), len(recs))
	}
	for _, r := range recs {
		if !slices.Contains(keys, r.Key) {
			t.Errorf("missing key %s from returned digest keys", r.Key)
		}
	}

	// Folded duplicates should appear as "- Similar:" and not as separate Shown entries.
	if got := strings.Count(md, "- Similar: 2 more listing(s) of this title at this company"); got != 1 {
		t.Errorf("expected 1 folded duplicate group of 2 in Not ranked, got %d:\n%s", got, md)
	}
	if got := strings.Count(md, "- Similar: 1 more listing(s) of this title at this company"); got != 2 {
		t.Errorf("expected 2 folded duplicate groups of 1 (Coverage unknown & Unsure), got %d:\n%s", got, md)
	}

	// Check that Beta appears before the 4th distinct Acme role in Not ranked (company cap = DiversityPerCompany = 3).
	nrStart := strings.Index(md, "## Not ranked (7)")
	cuStart := strings.Index(md, "## Coverage unknown (3)")
	unStart := strings.Index(md, "## Unsure (3)")
	if nrStart < 0 || cuStart < 0 || unStart < 0 {
		t.Fatalf("missing expected section headings in:\n%s", md)
	}
	nrSection := md[nrStart:cuStart]
	if strings.Index(nrSection, "### Go Engineer at Beta") > strings.Index(nrSection, "### Platform Engineer at Acme") {
		t.Errorf("expected company diversity to place Beta ahead of 4th Acme role in Not ranked:\n%s", nrSection)
	}

	// Shown counts should reflect folded rows (5 in Not ranked, 2 in Coverage unknown, 2 in Unsure).
	secCounts := map[string]int{}
	for _, s := range shown {
		secCounts[s.Section]++
	}
	if secCounts[SectionUnranked] != 5 || secCounts[SectionCoverageUnknown] != 2 || secCounts[SectionUnsure] != 2 {
		t.Errorf("shown section counts = %+v, want not_ranked=5 coverage_unknown=2 unsure=2", secCounts)
	}
}
