package digest

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Two undated postings, equal in every annotation, both from the first crawl of
// their boards and first seen 40 days ago. Without a policy both are aged by
// that sighting and tie; an employer that closes by application cap is held at
// a flat freshness and so leads. The keys are chosen so a tie lists Acme first.
func TestDigestHoldsAgeNeutralEmployersFlat(t *testing.T) {
	ann := func() map[string]string {
		return map[string]string{
			ledger.AnnRank: "70", ledger.AnnCoverage: "70",
			"triage.role_fit": "partial_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.9",
		}
	}
	seen := day.Add(-40 * 24 * time.Hour)
	mk := func(key, company string) ledger.Record {
		r := rec(key, posting.Explained, "Software Engineer", ann())
		r.Posting.Company, r.FirstSeen = company, seen
		return r
	}
	acme, google := mk("aa:acme:1", "Acme"), mk("zz:google:1", "Google")
	recs := []ledger.Record{acme, google}

	_, tie := RenderWith(recs, nil, day, Counts{}, Options{NewRolesMaxAge: -time.Second})
	if len(tie) != 2 || tie[0] != "aa:acme:1" {
		t.Fatalf("with no policy the two tie, in key order: got %v", tie)
	}
	o := Options{RankContext: &jobinsight.RankContext{AgeNeutral: jobinsight.AgeNeutralSet([]string{"Google"})}, NewRolesMaxAge: -time.Second}
	_, got := RenderWith(recs, nil, day, Counts{}, o)
	if len(got) != 2 || got[0] != "zz:google:1" {
		t.Fatalf("the age-neutral employer should lead: got %v", got)
	}

	// Under the default 30-day new-roles cap, the 40-day undated AgeNeutral
	// posting stays eligible while the non-neutral posting is withheld.
	_, capped := RenderWith(recs, nil, day, Counts{}, Options{RankContext: &jobinsight.RankContext{AgeNeutral: jobinsight.AgeNeutralSet([]string{"Google"})}})
	if len(capped) != 1 || capped[0] != "zz:google:1" {
		t.Fatalf("under default 30d cap, undated AgeNeutral should remain eligible and non-neutral withheld: got %v", capped)
	}

	// Once digested, the 40-day undated AgeNeutral posting stays eligible in
	// Top open and explore:below_fold under the default 30-day cap, while the
	// non-neutral posting expires.
	digested := []ledger.Record{acme, google}
	digested[0].Status, digested[1].Status = posting.Digested, posting.Digested
	ageNeutral := jobinsight.AgeNeutralSet([]string{"Google"})
	_, _, shownTop := RenderShown(digested, nil, day, Counts{}, Options{TopOpen: 5, RankContext: &jobinsight.RankContext{AgeNeutral: ageNeutral}})
	if len(shownTop) != 1 || shownTop[0].Section != SectionTopOpen || shownTop[0].Key != "zz:google:1" {
		t.Fatalf("Top open with 30d cap: got %+v, want only zz:google:1", shownTop)
	}
	_, _, shownFold := RenderShown(digested, nil, day, Counts{}, Options{ExploreBelowFold: 5, RankContext: &jobinsight.RankContext{AgeNeutral: ageNeutral}})
	if len(shownFold) != 1 || shownFold[0].Section != SectionExplore || shownFold[0].Source != ExploreSourceBelowFold || shownFold[0].Key != "zz:google:1" || shownFold[0].PSelect != 1 {
		t.Fatalf("explore:below_fold with 30d cap: got %+v, want only zz:google:1 (p_select=1)", shownFold)
	}

	// Dropped undated AgeNeutral postings likewise remain eligible in explore:dropped.
	dropped := []ledger.Record{acme, google}
	dropped[0].Status, dropped[1].Status = posting.Dropped, posting.Dropped
	_, _, shownDrop := RenderShown(dropped, nil, day, Counts{}, Options{ExploreDropped: 5, RankContext: &jobinsight.RankContext{AgeNeutral: ageNeutral}})
	if len(shownDrop) != 1 || shownDrop[0].Section != SectionExplore || shownDrop[0].Source != ExploreSourceDropped || shownDrop[0].Key != "zz:google:1" || shownDrop[0].PSelect != 1 {
		t.Fatalf("explore:dropped with 30d cap: got %+v, want only zz:google:1 (p_select=1)", shownDrop)
	}
}
