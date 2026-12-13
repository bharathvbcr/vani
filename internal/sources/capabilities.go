package sources

// BoardCapabilities describes optional reporting traits of an ATS adapter.
// Adapters that have non-default behavior implement CapabilityProvider so
// callers do not hardcode per-ATS maps.
type BoardCapabilities struct {
	// UnknownReadsEmpty is true when the ATS API answers an unknown board token
	// identically to a valid board with zero open postings.
	UnknownReadsEmpty bool
	// Windowed is true when the adapter's listings are unconditionally windowed
	// by design (e.g. recency-limited or capped search pages such as Remote OK
	// and ZipRecruiter). Adapters that are only windowed when a per-board
	// recency filter is set (such as Dice and Adzuna) leave this false and
	// report per-board Stats.Windowed instead.
	Windowed bool
}

// CapabilityProvider is optionally implemented by a Source to declare its
// BoardCapabilities directly.
type CapabilityProvider interface {
	Capabilities() BoardCapabilities
}

// CapabilitiesOf returns the declared capabilities of s, or the zero value
// when s is nil or does not implement CapabilityProvider.
func CapabilitiesOf(s Source) BoardCapabilities {
	if p, ok := s.(CapabilityProvider); ok {
		return p.Capabilities()
	}
	return BoardCapabilities{}
}
