package harness

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/samecompany"
)

func shownRows(section string, keys []posting.Key, rel ...float64) []digest.Shown {
	out := make([]digest.Shown, len(keys))
	for i, k := range keys {
		out[i] = digest.Shown{Key: k, Section: section, Position: i + 1}
		if i < len(rel) {
			out[i].Result = jobinsight.Result{Relevance: rel[i]}
		}
	}
	return out
}

// Production Top open is the fit order diversified (A1 A2 A3 B A4 for fit
// order A1 A2 A3 A4 B and a cap of 3): the deferred A4 sits after the less
// relevant B. That correct list must pass the fit-order check, and a list that
// is not the diversified fit order must not.
func TestTopOpenFitOrderAcceptsDiversifiedFitOrder(t *testing.T) {
	keys, _ := capRecs("A", "A", "A", "B", "A")
	// keys[3] is B (relevance 0.5), keys[4] is the fourth A (relevance 0.6).
	shown := shownRows(digest.SectionTopOpen, keys, 0.9, 0.8, 0.7, 0.5, 0.6)
	ok, total := topOpenFitOrder(shown, keys)
	if ok != total || total == 0 {
		t.Fatalf("diversified fit order: %d/%d, want all", ok, total)
	}
	swapped := []posting.Key{keys[1], keys[0], keys[2], keys[3], keys[4]}
	if ok, total := topOpenFitOrder(shownRows(digest.SectionTopOpen, swapped, 0.8, 0.9, 0.7, 0.5, 0.6), keys); ok == total {
		t.Fatalf("reordered list passed: %d/%d", ok, total)
	}
	// A list shorter or longer than the expected prefix is not compliant.
	if ok, total := topOpenFitOrder(shown[:4], keys); ok == total {
		t.Fatalf("short list passed: %d/%d", ok, total)
	}
}

// The digest diversifies Ranked and Not ranked separately: four A roles in
// Ranked and one B in Not ranked leave the fourth A unavoidable in Ranked.
func TestNewRolesCompanyCountIsPerRenderedBucket(t *testing.T) {
	keys, recs := capRecs("A", "A", "A", "A", "B")
	shown := append(shownRows(digest.SectionRanked, keys[:2]), shownRows(digest.SectionUnsure, keys[2:4])...)
	shown = append(shown, shownRows(digest.SectionUnranked, keys[4:])...)
	co := samecompany.NewCompanies(nil)
	maxCount, unavoidable := 0, 0
	for _, b := range newRolesBuckets(shown, keys) {
		c, _, u := maxCanonicalCompanyCount(b, nil, recs, co, jobinsight.DiversityWindow, 3)
		maxCount, unavoidable = max(maxCount, c), unavoidable+u
	}
	if maxCount != 3 || unavoidable != 1 {
		t.Fatalf("max=%d unavoidable=%d, want 3 and 1", maxCount, unavoidable)
	}
	// One bucket with the B after the fourth A is still a capping failure.
	all := shownRows(digest.SectionRanked, keys)
	single := 0
	for _, b := range newRolesBuckets(all, keys) {
		c, _, _ := maxCanonicalCompanyCount(b, nil, recs, co, jobinsight.DiversityWindow, 3)
		single = max(single, c)
	}
	if single != 4 {
		t.Fatalf("single bucket max=%d, want 4", single)
	}
}

// Top open shows a prefix of the eligible pool: a fourth A shown while an
// eligible B was cut is avoidable surplus, even though no under-cap row
// follows it in the displayed rows. A pool of A roles only keeps the exemption.
func TestMaxCanonicalCompanyCountChecksEligiblePool(t *testing.T) {
	pool, recs := capRecs("A", "A", "A", "A", "B")
	co := samecompany.NewCompanies(nil)
	if got, _, u := maxCanonicalCompanyCount(pool[:4], pool, recs, co, jobinsight.DiversityWindow, 3); got != 4 || u != 0 {
		t.Fatalf("displayed A A A A with B eligible: max=%d unavoidable=%d, want 4 and 0", got, u)
	}
	onlyA := pool[:4]
	if got, _, u := maxCanonicalCompanyCount(onlyA, onlyA, recs, co, jobinsight.DiversityWindow, 3); got != 3 || u != 1 {
		t.Fatalf("A-only pool: max=%d unavoidable=%d, want 3 and 1", got, u)
	}
	// Correct diversified output (A A A B A) is still fine against the pool.
	div := []posting.Key{pool[0], pool[1], pool[2], pool[4], pool[3]}
	if got, _, u := maxCanonicalCompanyCount(div, pool, recs, co, jobinsight.DiversityWindow, 3); got != 3 || u != 1 {
		t.Fatalf("diversified: max=%d unavoidable=%d, want 3 and 1", got, u)
	}
}

// An Explore row must be one production could draw: active for surfacing and
// in the stratum its source record's status names.
func TestExploreRowValidRequiresAnActiveRecordInItsStratum(t *testing.T) {
	now := stage2FixedNow
	vis := pipeline.VisibilityOptions{Now: now}
	rec := func(k string, st posting.Status, missed int) ledger.Record {
		return ledger.Record{Key: posting.Key(k), Status: st, MissedRuns: missed, FirstSeen: now.Add(-24 * time.Hour),
			Posting: posting.Posting{Key: posting.Key(k), PostedAt: now.Add(-24 * time.Hour)}}
	}
	row := func(k, src string, st posting.Status) digest.Shown {
		return digest.Shown{Key: posting.Key(k), Section: digest.SectionExplore, Source: src, Status: st, PSelect: 0.5}
	}
	m := map[posting.Key]marks.Mark{}
	if st, ok := exploreRowValid(row("gh:x:1", digest.ExploreSourceDropped, posting.Dropped), rec("gh:x:1", posting.Dropped, 0), true, nil, m, vis, 30*24*time.Hour, nil); !ok || st != digest.ExploreSourceDropped {
		t.Fatalf("active dropped draw: %q %v, want dropped and valid", st, ok)
	}
	if _, ok := exploreRowValid(row("gh:x:2", digest.ExploreSourceDropped, posting.Dropped), rec("gh:x:2", posting.Dropped, 1), true, nil, m, vis, 30*24*time.Hour, nil); ok {
		t.Fatal("absent (MissedRuns=1) dropped draw counted valid")
	}
	if _, ok := exploreRowValid(row("gh:x:3", digest.ExploreSourceDropped, posting.Dropped), rec("gh:x:3", posting.Digested, 0), true, nil, m, vis, 30*24*time.Hour, nil); ok {
		t.Fatal("dropped stratum over a digested record counted valid")
	}
	// Hard-excluded dropped record must not count valid in explore:dropped.
	exclRec := rec("gh:x:4", posting.Dropped, 0)
	exclRec.Annotations = map[string]string{pipeline.AnnExcluded: `excluded: title matches "Intern"`}
	if _, ok := exploreRowValid(row("gh:x:4", digest.ExploreSourceDropped, posting.Dropped), exclRec, true, nil, m, vis, 30*24*time.Hour, nil); ok {
		t.Fatal("excluded dropped draw counted valid")
	}
	// Absent-dropped sidecar record must not count valid in explore:dropped.
	visAbsent := pipeline.VisibilityOptions{Now: now, AbsentDropped: map[posting.Key]bool{"gh:x:1": true}}
	if _, ok := exploreRowValid(row("gh:x:1", digest.ExploreSourceDropped, posting.Dropped), rec("gh:x:1", posting.Dropped, 0), true, nil, m, visAbsent, 30*24*time.Hour, nil); ok {
		t.Fatal("sidecar absent dropped draw counted valid")
	}
	// Undated AgeNeutral record past 30 days counts valid, while dated AgeNeutral record does not.
	old := now.Add(-45 * 24 * time.Hour)
	ageNeutral := jobinsight.AgeNeutralSet([]string{"Google"})
	undatedNeutral := ledger.Record{
		Key: "gh:google:1", Status: posting.Dropped, FirstSeen: old,
		Posting: posting.Posting{Key: "gh:google:1", Company: "Google"},
	}
	if st, ok := exploreRowValid(row("gh:google:1", digest.ExploreSourceDropped, posting.Dropped), undatedNeutral, true, nil, m, vis, 30*24*time.Hour, ageNeutral); !ok || st != digest.ExploreSourceDropped {
		t.Fatalf("undated AgeNeutral dropped draw >30d: %q %v, want valid", st, ok)
	}
	datedNeutral := undatedNeutral
	datedNeutral.Posting.PostedAt = old
	if _, ok := exploreRowValid(row("gh:google:1", digest.ExploreSourceDropped, posting.Dropped), datedNeutral, true, nil, m, vis, 30*24*time.Hour, ageNeutral); ok {
		t.Fatal("dated AgeNeutral dropped draw >30d counted valid")
	}
}
