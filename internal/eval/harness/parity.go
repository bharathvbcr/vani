package harness

import (
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/samecompany"
)

// parityFaults carries optional fault-injection flags used only by negative
// sensitivity checks to verify that Stage 4 and ranking gates breach when
// production wiring regresses.
type parityFaults struct {
	DisableCompanies         bool
	DisableProductionSignals bool
}

// buildProductionRankContext constructs a jobinsight.RankContext with the same
// ranking fields wired by production newRankContext (cmd/vani/rankcontext.go)
// and digestOptions (cmd/vani/semanticwire.go:L1076-L1097).
func buildProductionRankContext(suite Suite, g *goldenCorpus, now time.Time, weights *jobinsight.Weights, faults parityFaults) jobinsight.RankContext {
	rc := jobinsight.NewRankContext(g.recs, g.marksMap, now)
	rc.Semantic = g.semFn
	rc.DropRules = suite.JobInsightDropRules()
	rc.TitleRank = suite.TitleSignals.Rank
	rc.Target = g.matcher.HasTarget()
	rc.Hits = g.matcher.Hits
	// Production (cmd/vani/rankcontext.go newRankContext) always sets an explicit half-life,
	// DefaultScoreHalfLifeDays when none is configured; left at 0 the scorer would fall back
	// to the weights' own half-life, which production never reads.
	rc.HalfLifeDays = suite.DigestAssembly.HalfLifeDays
	if !(rc.HalfLifeDays > 0) {
		rc.HalfLifeDays = jobinsight.DefaultScoreHalfLifeDays
	}
	rc.Weights = weights

	if !faults.DisableProductionSignals {
		rc.KBMatch = g.kbMatchFn
		rc.AgeNeutral = jobinsight.AgeNeutralSet(suite.AgeNeutralCompanies)
		rc.EscalateBelowP = suite.EscalateBelowP
		rc.Manual = g.manualFn
	}
	return rc
}

// buildProductionDigestOptions constructs digest.Options from the shared
// production-parity RankContext and suite assembly configuration, matching the
// field set wired by digestOptions in cmd/vani/semanticwire.go:L1076-L1097.
func buildProductionDigestOptions(suite Suite, g *goldenCorpus, now time.Time, weights *jobinsight.Weights, faults parityFaults) digest.Options {
	rc := buildProductionRankContext(suite, g, now, weights, faults)
	cfg := suite.DigestAssembly

	topOpen := cfg.TopOpen
	if topOpen == 0 {
		topOpen = config.DefaultDigestTopOpen
	}
	exploreBelowFold := cfg.ExploreBelowFold
	if exploreBelowFold == 0 {
		exploreBelowFold = config.DefaultDigestExploreBelowFold
	}
	exploreDropped := cfg.ExploreDropped
	if exploreDropped == 0 {
		exploreDropped = config.DefaultDigestExploreDropped
	}
	var topOpenMaxAge time.Duration
	if cfg.TopOpenMaxAgeDays > 0 {
		topOpenMaxAge = time.Duration(cfg.TopOpenMaxAgeDays) * 24 * time.Hour
	} else if cfg.TopOpenMaxAgeDays < 0 {
		topOpenMaxAge = -1
	} else {
		topOpenMaxAge = digest.DefaultTopOpenMaxAge
	}
	var partialTTL time.Duration
	if cfg.PartialFreshnessTTLDays > 0 {
		partialTTL = time.Duration(cfg.PartialFreshnessTTLDays) * 24 * time.Hour
	} else if cfg.PartialFreshnessTTLDays < 0 {
		partialTTL = -1
	}

	var companies *samecompany.Companies
	if !faults.DisableCompanies && len(suite.Watchlist) > 0 {
		companies = samecompany.NewCompanies(suite.Watchlist)
	}

	return digest.Options{
		Semantic:            rc.Semantic,
		Rules:               rc.DropRules,
		TitleRank:           rc.TitleRank,
		Target:              rc.Target,
		Hits:                rc.Hits,
		KBMatch:             rc.KBMatch,
		AgeNeutral:          rc.AgeNeutral,
		HalfLifeDays:        rc.HalfLifeDays,
		Weights:             rc.Weights,
		EscalateBelowP:      rc.EscalateBelowP,
		Manual:              rc.Manual,
		TopOpen:             topOpen,
		ExploreBelowFold:    exploreBelowFold,
		ExploreDropped:      exploreDropped,
		StaleBoards:         staleBoardSet(suite.StaleBoards),
		WatchedBoards:       pipeline.WatchedPrefixSet(suite.Watchlist),
		PartialFreshnessTTL: partialTTL,
		TopOpenMaxAge:       topOpenMaxAge,
		Companies:           companies,
		Hydrate:             g.hydrate,
	}
}

func staleBoardSet(prefixes []string) map[string]bool {
	if len(prefixes) == 0 {
		return nil
	}
	out := make(map[string]bool, len(prefixes))
	for _, p := range prefixes {
		if norm := strings.ToLower(strings.TrimSpace(p)); norm != "" {
			out[norm] = true
		}
	}
	return out
}
