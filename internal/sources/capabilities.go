package sources

// UnknownBoardBehavior describes how an ATS API responds to an unknown or
// removed board token.
type UnknownBoardBehavior string

const (
	// UnknownBoard404 means the ATS returns HTTP 404 (srcutil.ErrBoardNotFound)
	// for an unknown board token.
	UnknownBoard404 UnknownBoardBehavior = "404"
	// UnknownBoardEmpty200 means the ATS returns HTTP 200 with an empty listing
	// for an unknown board token (for example, SmartRecruiters).
	UnknownBoardEmpty200 UnknownBoardBehavior = "empty_200"
	// UnknownBoardTenantFallback means an unknown site/board token falls back
	// to listing the whole tenant (for example, Oracle HCM ignoring siteNumber).
	UnknownBoardTenantFallback UnknownBoardBehavior = "tenant_fallback"
)

// Capabilities declares an ATS adapter's board-liveness and windowing semantics
// so callers and diagnostics do not rely on ad-hoc adapter constants.
type Capabilities struct {
	// UnknownBoard states how the ATS answers an unknown or removed board token.
	UnknownBoard UnknownBoardBehavior
	// Windowed is true when the adapter can emit windowed listings (by design
	// or when restricted by recency) via its Report stats hook.
	Windowed bool
}

// Capable is implemented by Source adapters that expose their Capabilities.
type Capable interface {
	Capabilities() Capabilities
}

// CapabilitiesOf returns s's declared Capabilities and whether s implements
// Capable.
func CapabilitiesOf(s Source) (Capabilities, bool) {
	c, ok := s.(Capable)
	if !ok {
		return Capabilities{}, false
	}
	return c.Capabilities(), true
}
