package sources

// UnknownBoardBehavior declares how an ATS adapter responds when asked for a
// board token that does not exist (or was removed/migrated).
type UnknownBoardBehavior string

const (
	// UnknownUnverified is the zero value before an adapter has been audited.
	// Contract tests fail if any registered adapter remains UnknownUnverified.
	UnknownUnverified UnknownBoardBehavior = ""
	// UnknownReturns404 means the adapter distinguishes an unknown board token
	// (returning srcutil.ErrBoardNotFound / HTTP 404 or equivalent) from a valid
	// board with zero open postings.
	UnknownReturns404 UnknownBoardBehavior = "returns_404"
	// UnknownReadsEmpty means the ATS API answers an unknown board token
	// identically to a valid board with zero open postings (e.g. HTTP 200 with
	// an empty list).
	UnknownReadsEmpty UnknownBoardBehavior = "reads_empty"
)

// ListingMode declares how an adapter's listing relates to the full set of open
// postings on the board, driving reconciliation without hardcoded ATS switches.
type ListingMode string

const (
	// ListingUnset is the zero value when an adapter has not declared its mode.
	// Contract tests fail if any registered adapter leaves ListingMode unset.
	ListingUnset ListingMode = ""
	// ListingFull means the adapter lists all open postings on the board.
	ListingFull ListingMode = "full"
	// ListingSearchBoard means the adapter is a non-windowed multi-employer
	// search board whose results drift across runs (reconciles with
	// ReconcileSearchBoard).
	ListingSearchBoard ListingMode = "search_board"
	// ListingAlwaysWindowed means the adapter's listings are always a recency-
	// or cap-limited window by design (reconciles with ReconcileWindow).
	ListingAlwaysWindowed ListingMode = "always_windowed"
	// ListingConditionalWindowed means the adapter is a multi-employer search
	// board that reconciles with ReconcileWindow when a recency filter is active
	// (boardFetch.Windowed == true) and with ReconcileSearchBoard otherwise.
	ListingConditionalWindowed ListingMode = "conditional_windowed"
)

// BoardCapabilities describes the unknown-board and listing-mode contract of an
// ATS adapter. Every registered adapter implements CapabilityProvider so
// callers do not hardcode per-ATS switches.
type BoardCapabilities struct {
	UnknownBoard UnknownBoardBehavior
	ListingMode  ListingMode
}

// CapabilityProvider is implemented by every Source to declare its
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
