package harness

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/samecompany"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestProductionParityBuilderPopulatesAllDigestOptions(t *testing.T) {
	suite := loadReviewSuite(t)
	g, err := buildGoldenCorpus(context.Background(), suite, stage2FixedNow)
	if err != nil {
		t.Fatalf("buildGoldenCorpus: %v", err)
	}
	w := jobinsight.DefaultWeights()
	opts := buildProductionDigestOptions(suite, g, stage2FixedNow, &w, parityFaults{})
	rc := buildProductionRankContext(suite, g, stage2FixedNow, &w, parityFaults{})

	if opts.RankContext == nil {
		t.Fatal("opts.RankContext is nil")
	}
	if opts.RankContext.Semantic == nil || rc.Semantic == nil {
		t.Error("Semantic callback is nil")
	}
	if len(opts.RankContext.DropRules) == 0 || len(rc.DropRules) == 0 {
		t.Error("DropRules not populated")
	}
	if opts.RankContext.TitleRank == nil || rc.TitleRank == nil {
		t.Error("TitleRank callback is nil")
	}
	if !opts.RankContext.Target || opts.RankContext.Hits == nil || !rc.Target || rc.Hits == nil {
		t.Error("Target/Hits not populated")
	}
	if opts.RankContext.KBMatch == nil || rc.KBMatch == nil {
		t.Error("KBMatch callback is nil")
	}
	if len(opts.RankContext.AgeNeutral) == 0 || len(rc.AgeNeutral) == 0 {
		t.Error("AgeNeutral set is empty")
	}
	if opts.RankContext.EscalateBelowP <= 0 || rc.EscalateBelowP <= 0 {
		t.Errorf("EscalateBelowP = %g / %g, want > 0", opts.RankContext.EscalateBelowP, rc.EscalateBelowP)
	}
	if opts.RankContext.Manual == nil || rc.Manual == nil {
		t.Error("Manual callback is nil")
	}
	if opts.RankContext.Weights == nil || rc.Weights == nil {
		t.Error("Weights is nil")
	}
	if opts.TopOpen <= 0 {
		t.Errorf("TopOpen = %d, want > 0", opts.TopOpen)
	}
	if opts.ExploreBelowFold <= 0 || opts.ExploreDropped <= 0 {
		t.Errorf("Explore = (%d, %d), want > 0", opts.ExploreBelowFold, opts.ExploreDropped)
	}
	if len(opts.StaleBoards) == 0 {
		t.Error("StaleBoards is empty")
	}
	if len(opts.WatchedBoards) == 0 {
		t.Error("WatchedBoards is empty")
	}
	if opts.TopOpenMaxAge != 30*24*time.Hour {
		t.Errorf("TopOpenMaxAge = %v, want 30d", opts.TopOpenMaxAge)
	}
	if opts.Companies == nil {
		t.Fatal("Companies is nil")
	}
	// Verify cross-board canonical company merging via watchlist domains.
	idA := opts.Companies.ID(posting.Key("gh:alder:dig01"), "Alder Cloud")
	idB := opts.Companies.ID(posting.Key("ab:alder-labs:dig04"), "Alder Research Labs")
	if idA == "" || idA != idB {
		t.Errorf("cross-board Alder IDs = (%q, %q), want identical non-empty canonical domain ID", idA, idB)
	}
	idC := opts.Companies.ID(posting.Key("gh:birch:exp01"), "Birch Compute")
	idD := opts.Companies.ID(posting.Key("lv:birch-ai:exp04"), "Birch AI Systems")
	if idC == "" || idC != idD {
		t.Errorf("cross-board Birch IDs = (%q, %q), want identical non-empty canonical domain ID", idC, idD)
	}
}

func TestValidateRejectsInvalidStage4AndSignalFields(t *testing.T) {
	badP := 1.25
	cases := map[string]func(*Suite){
		"escalate_below_p > 1": func(s *Suite) { s.EscalateBelowP = 1.5 },
		"escalate_below_p < 0": func(s *Suite) { s.EscalateBelowP = -0.1 },
		"invalid watchlist": func(s *Suite) {
			s.Watchlist = append(slices.Clone(s.Watchlist), sources.Board{Company: "No ATS"})
		},
		"stale board missing colon": func(s *Suite) {
			s.StaleBoards = []string{"gh:staleboard"}
		},
		"invalid kb_match": func(s *Suite) {
			s.GoldenPostings = slices.Clone(s.GoldenPostings)
			s.GoldenPostings[0].KBMatch = "bogus_match"
		},
		"invalid kb_match_p": func(s *Suite) {
			s.GoldenPostings = slices.Clone(s.GoldenPostings)
			s.GoldenPostings[0].KBMatch = "core"
			s.GoldenPostings[0].KBMatchP = &badP
		},
		"escalate invalid reading": func(s *Suite) {
			s.GoldenPostings = slices.Clone(s.GoldenPostings)
			s.GoldenPostings[0].Escalate = map[string]EscalateSlotSpec{
				"role_fit": {Reading: "failed"},
			}
		},
		"top_open_max_age_days overflows": func(s *Suite) { s.DigestAssembly.TopOpenMaxAgeDays = 106752 },
		"top_open_max_age_days over max":  func(s *Suite) { s.DigestAssembly.TopOpenMaxAgeDays = 366 },
		"partial ttl overflows":           func(s *Suite) { s.DigestAssembly.PartialFreshnessTTLDays = 106752 },
		"escalate answered without value": func(s *Suite) {
			s.GoldenPostings = slices.Clone(s.GoldenPostings)
			s.GoldenPostings[0].Escalate = map[string]EscalateSlotSpec{
				"role_fit": {Reading: "answered"},
			}
		},
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			s := cloneSuite(loadReviewSuite(t))
			mut(&s)
			if err := s.Validate(); err == nil {
				t.Fatalf("Validate accepted invalid fixture (%s)", name)
			}
		})
	}
}

func TestStage4ExercisesStaleBoardsExpiredAndExplorePools(t *testing.T) {
	suite := loadReviewSuite(t)
	g, err := buildGoldenCorpus(context.Background(), suite, stage2FixedNow)
	if err != nil {
		t.Fatalf("buildGoldenCorpus: %v", err)
	}
	w := jobinsight.DefaultWeights()
	opts := buildProductionDigestOptions(suite, g, stage2FixedNow, &w, parityFaults{})

	// Confirm the fixture actually contains stale-board, expired digested, and
	// dropped records so Stage 4 gates cannot pass vacuously.
	staleCount, expiredDigested, droppedCount := 0, 0, 0
	for _, r := range g.recs {
		if p := pipeline.BoardPrefix(r.Key); p != "" && opts.StaleBoards[p] {
			staleCount++
		}
		if r.Status == posting.Digested && exceedsMaxAge(r, stage2FixedNow, opts.TopOpenMaxAge, opts.RankContext.AgeNeutral) {
			expiredDigested++
		}
		if r.Status == posting.Dropped {
			droppedCount++
		}
	}
	if staleCount == 0 {
		t.Fatal("fixture has 0 stale-board postings")
	}
	if expiredDigested == 0 {
		t.Fatal("fixture has 0 expired digested postings")
	}
	if droppedCount == 0 {
		t.Fatal("fixture has 0 dropped postings")
	}

	_, _, shown := digest.RenderShown(g.recs, g.marksMap, stage2FixedNow, digest.Counts{}, opts)
	topOpenKeys := map[posting.Key]bool{}
	exploreSources := map[string]int{}
	for _, s := range shown {
		if p := pipeline.BoardPrefix(s.Key); p != "" && opts.StaleBoards[p] {
			t.Errorf("stale-board posting %s leaked into section %s", s.Key, s.Section)
		}
		if s.Section == digest.SectionTopOpen {
			topOpenKeys[s.Key] = true
		}
		if s.Section == digest.SectionExplore {
			exploreSources[s.Source]++
			// The golden ledger evicts a dropped record's body (ledger.All), as
			// production's does; production hydrates the draw (Options.Hydrate),
			// so a draw left unscored would skip the parity check.
			if s.NotScored {
				t.Errorf("Explore draw %s (%s) was not scored: its body was not hydrated", s.Key, s.Source)
			}
			if topOpenKeys[s.Key] {
				t.Errorf("Explore posting %s overlaps with SectionTopOpen", s.Key)
			}
		}
	}
	if exploreSources[digest.ExploreSourceBelowFold] < 2 {
		t.Errorf("explore:below_fold count = %d, want >= 2", exploreSources[digest.ExploreSourceBelowFold])
	}
	if exploreSources[digest.ExploreSourceDropped] < 1 {
		t.Errorf("explore:dropped count = %d, want >= 1", exploreSources[digest.ExploreSourceDropped])
	}
}

// An unset half-life follows production: cmd/vani's newRankContext sets
// DefaultScoreHalfLifeDays, so fitted weights carrying their own half-life
// must not change the freshness decay the harness scores with.
func TestProductionParityHalfLifeDefaultsLikeProduction(t *testing.T) {
	suite := loadReviewSuite(t)
	suite.DigestAssembly.HalfLifeDays = 0
	g, err := buildGoldenCorpus(context.Background(), suite, stage2FixedNow)
	if err != nil {
		t.Fatalf("buildGoldenCorpus: %v", err)
	}
	w := jobinsight.DefaultWeights()
	w.HalfLifeDays = 3
	rc := buildProductionRankContext(suite, g, stage2FixedNow, &w, parityFaults{})
	opts := buildProductionDigestOptions(suite, g, stage2FixedNow, &w, parityFaults{})
	if rc.HalfLifeDays != jobinsight.DefaultScoreHalfLifeDays || opts.RankContext == nil || opts.RankContext.HalfLifeDays != jobinsight.DefaultScoreHalfLifeDays {
		t.Fatalf("HalfLifeDays = %g / %+v, want production default %g", rc.HalfLifeDays, opts.RankContext, jobinsight.DefaultScoreHalfLifeDays)
	}
	suite.DigestAssembly.HalfLifeDays = 21
	if rc := buildProductionRankContext(suite, g, stage2FixedNow, &w, parityFaults{}); rc.HalfLifeDays != 21 {
		t.Fatalf("configured HalfLifeDays = %g, want 21", rc.HalfLifeDays)
	}
}

func TestStage4AgeNeutralExemptionConsistentWithDigest(t *testing.T) {
	now := stage2FixedNow
	old := now.Add(-90 * 24 * time.Hour)
	recent := now.Add(-2 * 24 * time.Hour)
	maxAge := 30 * 24 * time.Hour
	ageNeutral := jobinsight.AgeNeutralSet([]string{"Google"})

	mk := func(k posting.Key, st posting.Status, company, rank string, posted, seen time.Time) ledger.Record {
		ann := map[string]string{
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.9",
		}
		if rank != "" {
			ann[ledger.AnnRank] = rank
			ann[ledger.AnnCoverage] = rank
		}
		return ledger.Record{
			Key: k, Status: st, FirstSeen: seen, LastEvent: seen,
			Annotations: ann,
			Posting: posting.Posting{
				Key: k, Company: company, Title: "Engineer " + string(k),
				URL: "https://example.com/" + string(k), PostedAt: posted,
			},
		}
	}

	recs := []ledger.Record{
		mk("gh:g:top-undated", posting.Digested, "  Google  ", "95", time.Time{}, old),
		mk("gh:g:fold-undated", posting.Digested, "Google", "70", time.Time{}, old),
		mk("gh:g:dated", posting.Digested, "Google", "99", old, recent),
		mk("gh:a:undated", posting.Digested, "Acme", "99", time.Time{}, old),
		mk("gh:g:drop-undated", posting.Dropped, "Google", "", time.Time{}, old),
		mk("gh:g:drop-dated", posting.Dropped, "Google", "", old, recent),
	}
	recByKey := make(map[posting.Key]ledger.Record, len(recs))
	for _, r := range recs {
		recByKey[r.Key] = r
	}
	m := map[posting.Key]marks.Mark{}
	vis := pipeline.VisibilityOptions{Now: now}
	co := samecompany.NewCompanies(nil)
	rc := jobinsight.NewRankContext(recs, m, now)
	rc.AgeNeutral = ageNeutral

	_, _, shown := digest.RenderShown(recs, m, now, digest.Counts{}, digest.Options{
		TopOpen:          1,
		ExploreBelowFold: 1,
		ExploreDropped:   1,
		TopOpenMaxAge:    maxAge,
		RankContext:      &jobinsight.RankContext{AgeNeutral: ageNeutral},
		Companies:        co,
	})

	var topOpenShown, exploreShown []digest.Shown
	topOpenSet := map[posting.Key]bool{}
	for _, s := range shown {
		switch s.Section {
		case digest.SectionTopOpen:
			topOpenShown = append(topOpenShown, s)
			topOpenSet[s.Key] = true
		case digest.SectionExplore:
			exploreShown = append(exploreShown, s)
		}
	}
	if len(topOpenShown) != 1 || topOpenShown[0].Key != "gh:g:top-undated" {
		t.Fatalf("topOpenShown = %+v, want [gh:g:top-undated]", topOpenShown)
	}

	// Stage 4 top_open_expired_count must be 0 for the undated AgeNeutral role.
	expiredCount := 0
	for _, s := range topOpenShown {
		if r, ok := recByKey[s.Key]; ok && exceedsMaxAge(r, now, maxAge, ageNeutral) {
			expiredCount++
		}
	}
	if expiredCount != 0 {
		t.Fatalf("top_open_expired_count = %d, want 0", expiredCount)
	}

	// Stage 4 topOpenPoolOrder must include both undated AgeNeutral digested roles
	// and exclude dated AgeNeutral and non-neutral undated roles.
	fitPool, _ := topOpenPoolOrder(recs, m, rc, co, vis, maxAge, ageNeutral, jobinsight.CompareRelevance)
	fitKeys := make([]posting.Key, len(fitPool))
	for i, r := range fitPool {
		fitKeys[i] = r.Key
	}
	if !slices.Equal(fitKeys, []posting.Key{"gh:g:top-undated", "gh:g:fold-undated"}) {
		t.Fatalf("topOpenPoolOrder keys = %v, want [gh:g:top-undated gh:g:fold-undated]", fitKeys)
	}
	if ok, total := topOpenFitOrder(topOpenShown, fitKeys[:1]); ok != total || total != 1 {
		t.Fatalf("topOpenFitOrder = %d/%d, want 1/1", ok, total)
	}

	// Stage 4 buildAgeDecayedTopOpen must respect the same AgeNeutral exemption.
	decayed := buildAgeDecayedTopOpen(recs, m, rc, co, 10, vis, maxAge, ageNeutral)
	if len(decayed) != 2 {
		t.Fatalf("buildAgeDecayedTopOpen len = %d, want 2", len(decayed))
	}

	// Stage 4 exploreRowValid must accept both undated AgeNeutral Explore rows.
	if len(exploreShown) != 2 {
		t.Fatalf("exploreShown len = %d, want 2 (%+v)", len(exploreShown), exploreShown)
	}
	for _, s := range exploreShown {
		rec, ok := recByKey[s.Key]
		stratum, valid := exploreRowValid(s, rec, ok, topOpenSet, m, vis, maxAge, ageNeutral)
		if !valid || stratum == "" {
			t.Errorf("exploreRowValid(%s, %s) = (%q, %v), want valid", s.Key, s.Source, stratum, valid)
		}
	}
}
