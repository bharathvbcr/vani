package main

import (
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/jobcategory"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// dropPolicy is the configured drop rules, the exclusions, and the title
// reader that applies the rules before any backend is asked. The run and `vani prefilter` share it.
func dropPolicy(cfg config.Config, openRouter string) pipeline.DropPolicy {
	rules := make([]pipeline.DropRule, 0, len(cfg.DropRules))
	for _, r := range cfg.DropRules {
		rules = append(rules, pipeline.DropRule{Slot: r.Slot, Values: r.Values, MinOpenRouterProb: r.MinOpenRouterProb, MinLappiScore: r.MinLappiScore})
	}
	required := []string{"role_fit", jobcategory.Slot}
	if cfg.Decide.DomainFit {
		required = append(required, jdtriage.SlotDomainFit)
	}
	p := pipeline.DropPolicy{Rules: rules, RequiredSlots: required, OpenRouter: openRouter}
	if w, _, _ := rankWeights(cfg); w != nil {
		p.Calibration = w.Calibration
		p.SlotCalibration = w.SlotCalibration
	}
	if x := cfg.Exclude.Clone(); !x.Empty() {
		p.Exclude, p.ExcludeUnreadable, p.ExcludeReadsDescriptions = x.Match, x.LocationUnreadable, x.ReadsDescriptions
		p.ExcludeListed = func(post posting.Posting, caps pipeline.ListedLocationCaps) (string, bool) {
			return x.MatchListed(post, config.ListedLocationCaps{
				MissingCountry:        caps.MissingCountry,
				MayHaveExtraLocations: caps.MayHaveExtraLocations,
				MayBeRemote:           caps.MayBeRemote,
			})
		}
	}
	if s := cfg.TitleSignals; len(s.Read) > 0 {
		p.ReadTitle = func(title string) []pipeline.TitleReading {
			reads := s.Reads(title)
			out := make([]pipeline.TitleReading, len(reads))
			for i, r := range reads {
				out[i] = pipeline.TitleReading{Slot: r.Slot, Value: r.Value, Matched: r.Matched}
			}
			return out
		}
	}
	return p
}
