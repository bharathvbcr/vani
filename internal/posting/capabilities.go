package posting

// OriginTier classifies whether a posting originates from an employer's own
// board (an ATS, careers page, or feed) or from a multi-employer job board /
// aggregator.
type OriginTier int8

const (
	// OriginEmployer is an employer's own board (ATS, careers page, or feed).
	OriginEmployer OriginTier = 0
	// OriginJobBoard is a multi-employer job board or aggregator.
	OriginJobBoard OriginTier = 1
)

// Capabilities declares source-level normalization, list-row completeness, and
// origin traits for a posting.ATS so core pipeline stages consume one shared
// contract instead of hardcoding ATS-specific quirks.
type Capabilities struct {
	// TitleCutRunes is the rune length at which the source truncates served
	// titles (0 when the source does not truncate titles below the adapter cap).
	TitleCutRunes int
	// ListProvidesCountry reports whether the source's listing rows carry
	// reliable country information for country-dependent location prefiltering
	// before detail hydration.
	ListProvidesCountry bool
	// DefaultOriginTier is the default origin tier for postings from this ATS.
	// Page (pg) defaults to OriginEmployer; scraped aggregator pages override
	// to OriginJobBoard via explicit host/source attribution.
	DefaultOriginTier OriginTier
}

var atsCapabilities = map[ATS]Capabilities{
	Himalayas: {
		TitleCutRunes:       80,
		ListProvidesCountry: true,
		DefaultOriginTier:   OriginJobBoard,
	},
	RemoteOK: {
		ListProvidesCountry: true,
		DefaultOriginTier:   OriginJobBoard,
	},
	ZipRecruiter: {
		ListProvidesCountry: true,
		DefaultOriginTier:   OriginJobBoard,
	},
	Dice: {
		ListProvidesCountry: true,
		DefaultOriginTier:   OriginJobBoard,
	},
	Adzuna: {
		ListProvidesCountry: true,
		DefaultOriginTier:   OriginJobBoard,
	},
	BambooHR: {
		ListProvidesCountry: false,
		DefaultOriginTier:   OriginEmployer,
	},
}

// CapabilitiesOf returns the declared Capabilities for ats. Any ATS without an
// explicit override defaults to no title truncation, country-complete list
// rows, and OriginEmployer tier.
func CapabilitiesOf(ats ATS) Capabilities {
	if c, ok := atsCapabilities[ats]; ok {
		return c
	}
	return Capabilities{
		ListProvidesCountry: true,
		DefaultOriginTier:   OriginEmployer,
	}
}
