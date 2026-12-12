package config

import (
	"math"
	"strings"
	"time"
)

// Defaults for Liveness, the mass-absence rule of internal/pipeline
// (liveness.go, which holds the reasoning and the measurement behind them).
// They are the owner's settings and mirror the pipeline's own defaults;
// cmd/vani's TestLivenessDefaultsAgree pins the two sets equal, since this
// package cannot import pipeline.
const (
	DefaultMassShare     = 0.25
	DefaultMassMinOpen   = 10
	DefaultMassHoldHours = 14 * 24
	// MinMassHoldHours is the ordinary absence hold (pipeline.OrdinaryHold): a
	// mass hold shorter than it would let a mass mark shorten a posting's life.
	MinMassHoldHours = 20
	// MaxMassHoldHours bounds the setting at a year (pipeline.MaxMassHold).
	MaxMassHoldHours = 365 * 24
	// MaxMassMinOpen bounds the floor: past it no real board is ever mass.
	MaxMassMinOpen = 100_000
	// DefaultScrapeExpiryDays is how many days an unrefreshed browser-scraped
	// posting (pg:*-scrape:*) stays open before automatic staleness expiry
	// (pipeline.DefaultScrapeExpiry).
	DefaultScrapeExpiryDays = 30
	// MinScrapeExpiryDays bounds scrape_expiry_days at 1 day
	// (pipeline.MinScrapeExpiry).
	MinScrapeExpiryDays = 1
	// MaxScrapeExpiryDays bounds scrape_expiry_days at a year
	// (pipeline.MaxScrapeExpiry).
	MaxScrapeExpiryDays = 365
	// DefaultGone404Days is the default sustained 404 span before a board
	// transitions to gone_404 (pipeline.DefaultGone404Span).
	DefaultGone404Days = 7
	// MinGone404Days bounds gone_404_days from below (pipeline.MinGone404Span).
	MinGone404Days = 1
	// MaxGone404Days bounds gone_404_days from above (pipeline.MaxGone404Span).
	MaxGone404Days = 365
	// DefaultGone404MinRuns is the default consecutive 404 runs before gone_404
	// (pipeline.DefaultGone404MinRuns).
	DefaultGone404MinRuns = 3
	// MaxGone404MinRuns bounds gone_404_min_runs from above.
	MaxGone404MinRuns = 1000
)

// BoardLivenessPolicy tunes liveness rules for a specific board key prefix
// (e.g. "dc:go:") or ATS code (e.g. "dc") without editing engine internals.
type BoardLivenessPolicy struct {
	Windowed          bool `json:"windowed,omitempty"`
	OrdinaryHoldHours int  `json:"ordinary_hold_hours,omitempty"`
	MassHoldHours     int  `json:"mass_hold_hours,omitempty"`
}

// Liveness tunes when a posting a board stops listing is declared dead. Every
// field is optional; unset means the documented default. A setting outside its
// range fails `vani config check` and the run, it is never silently replaced.
type Liveness struct {
	// MassShare is the fraction of a board's open postings (0 to 1, above 0)
	// that one full listing may leave absent before the absence counts as a
	// mass absence (an outage, a moved board, a renumbering) rather than roles
	// closing. nil means DefaultMassShare.
	MassShare *float64 `json:"mass_share,omitempty"`
	// MassMinOpen is how many open postings a board needs before the share
	// applies; a smaller board leans on the ordinary rule. 0 means
	// DefaultMassMinOpen.
	MassMinOpen int `json:"mass_min_open,omitempty"`
	// MassHoldHours is how long a posting a mass absence left absent is kept,
	// from its own first miss, before it can die. 0 means DefaultMassHoldHours;
	// at least MinMassHoldHours, at most MaxMassHoldHours.
	MassHoldHours int `json:"mass_hold_hours,omitempty"`
	// ScrapeExpiryDays is how many days an open, unmarked, unrefreshed
	// browser-scraped posting (pg:*-scrape:*) stays open before being marked
	// Dead. 0 means DefaultScrapeExpiryDays; at least MinScrapeExpiryDays, at
	// most MaxScrapeExpiryDays.
	ScrapeExpiryDays int `json:"scrape_expiry_days,omitempty"`
	// Gone404Days is how many days a board must return consecutive 404s before
	// entering gone_404. 0 means DefaultGone404Days.
	Gone404Days int `json:"gone_404_days,omitempty"`
	// Gone404MinRuns is the minimum consecutive 404 runs before entering
	// gone_404. 0 means DefaultGone404MinRuns.
	Gone404MinRuns int `json:"gone_404_min_runs,omitempty"`
	// Gone404AutoClose enables closing open, unmarked, unworked-on postings on
	// boards in gone_404. Disabled by default (opt-in).
	Gone404AutoClose bool `json:"gone_404_auto_close,omitempty"`
	// BoardPolicies maps a board key prefix (e.g. "dc:go:") or ATS code
	// (e.g. "dc") to per-board windowed or hold overrides.
	BoardPolicies map[string]BoardLivenessPolicy `json:"board_policies,omitempty"`
}

// Share is MassShare with unset read as the default.
func (l Liveness) Share() float64 {
	if l.MassShare == nil {
		return DefaultMassShare
	}
	return *l.MassShare
}

// MinOpen is MassMinOpen with zero read as the default.
func (l Liveness) MinOpen() int {
	if l.MassMinOpen == 0 {
		return DefaultMassMinOpen
	}
	return l.MassMinOpen
}

// Hold is MassHoldHours with zero read as the default.
func (l Liveness) Hold() time.Duration {
	if l.MassHoldHours == 0 {
		return DefaultMassHoldHours * time.Hour
	}
	return time.Duration(l.MassHoldHours) * time.Hour
}

// ScrapeExpiry is ScrapeExpiryDays with zero read as the default.
func (l Liveness) ScrapeExpiry() time.Duration {
	if l.ScrapeExpiryDays == 0 {
		return DefaultScrapeExpiryDays * 24 * time.Hour
	}
	return time.Duration(l.ScrapeExpiryDays) * 24 * time.Hour
}

// Gone404Span is Gone404Days with zero read as the default.
func (l Liveness) Gone404Span() time.Duration {
	if l.Gone404Days == 0 {
		return DefaultGone404Days * 24 * time.Hour
	}
	return time.Duration(l.Gone404Days) * 24 * time.Hour
}

// Gone404Runs is Gone404MinRuns with zero read as the default.
func (l Liveness) Gone404Runs() int {
	if l.Gone404MinRuns == 0 {
		return DefaultGone404MinRuns
	}
	return l.Gone404MinRuns
}

func (l Liveness) validate(add func(string, ...any)) {
	if l.MassShare != nil {
		if s := *l.MassShare; math.IsNaN(s) || s <= 0 || s > 1 {
			add("liveness.mass_share %v must be above 0 and at most 1", s)
		}
	}
	if l.MassMinOpen < 0 || l.MassMinOpen > MaxMassMinOpen {
		add("liveness.mass_min_open %d must be within 1..%d (0 is the default)", l.MassMinOpen, MaxMassMinOpen)
	}
	if l.MassHoldHours != 0 && (l.MassHoldHours < MinMassHoldHours || l.MassHoldHours > MaxMassHoldHours) {
		add("liveness.mass_hold_hours %d must be within %d..%d (0 is the default %d)",
			l.MassHoldHours, MinMassHoldHours, MaxMassHoldHours, DefaultMassHoldHours)
	}
	if l.ScrapeExpiryDays != 0 && (l.ScrapeExpiryDays < MinScrapeExpiryDays || l.ScrapeExpiryDays > MaxScrapeExpiryDays) {
		add("liveness.scrape_expiry_days %d must be within %d..%d (0 is the default %d)",
			l.ScrapeExpiryDays, MinScrapeExpiryDays, MaxScrapeExpiryDays, DefaultScrapeExpiryDays)
	}
	if l.Gone404Days != 0 && (l.Gone404Days < MinGone404Days || l.Gone404Days > MaxGone404Days) {
		add("liveness.gone_404_days %d must be within %d..%d (0 is the default %d)",
			l.Gone404Days, MinGone404Days, MaxGone404Days, DefaultGone404Days)
	}
	if l.Gone404MinRuns != 0 && (l.Gone404MinRuns < 1 || l.Gone404MinRuns > MaxGone404MinRuns) {
		add("liveness.gone_404_min_runs %d must be within 1..%d (0 is the default %d)",
			l.Gone404MinRuns, MaxGone404MinRuns, DefaultGone404MinRuns)
	}
	for k, bp := range l.BoardPolicies {
		if strings.TrimSpace(k) == "" {
			add("liveness.board_policies key must not be empty")
		}
		if bp.OrdinaryHoldHours != 0 && (bp.OrdinaryHoldHours < MinMassHoldHours || bp.OrdinaryHoldHours > MaxMassHoldHours) {
			add("liveness.board_policies[%q].ordinary_hold_hours %d must be within %d..%d",
				k, bp.OrdinaryHoldHours, MinMassHoldHours, MaxMassHoldHours)
		}
		if bp.MassHoldHours != 0 && (bp.MassHoldHours < MinMassHoldHours || bp.MassHoldHours > MaxMassHoldHours) {
			add("liveness.board_policies[%q].mass_hold_hours %d must be within %d..%d",
				k, bp.MassHoldHours, MinMassHoldHours, MaxMassHoldHours)
		}
	}
}
