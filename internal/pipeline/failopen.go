package pipeline

import "sync"

// Causes a check could not run and the posting was kept anyway (failed open).
// A kept posting whose check never ran is not a posting that passed it, so
// each cause is counted and surfaced in the run report.
const (
	// CauseEmptyDescription: the description was blank or shorter than the
	// triage minimum, so the paid triage call was skipped.
	CauseEmptyDescription = "empty_description"
	// CauseTitleUnread: title readings are configured but the title was blank,
	// so no title rule could read it.
	CauseTitleUnread = "title_unread"
	// CauseLocationUnreadable: an exclusion rule could not read the posting's
	// location, so the posting was kept. Counted by the exclusion stage.
	CauseLocationUnreadable = "location_unreadable"
	// CausePrescoreFailed: DevPrism failed before triage, so coverage is
	// unknown; triage went ahead (coverage is never a gate).
	CausePrescoreFailed = "prescore_failed"
	// CauseCoverageUnknown: DevPrism extracted no must-have from the JD, so its
	// 0% coverage is 0 of 0 and is recorded as unknown, not as zero.
	CauseCoverageUnknown = "coverage_unknown"
	// CauseSemanticUnavailable: Stage 1 semantic screening is enabled, but
	// local embeddings are unavailable (e.g. TesslBuilt == false or semantic
	// matching is not configured), so the gate failed open to normal triage.
	CauseSemanticUnavailable = "semantic_unavailable"
	// CauseSemanticCacheUnreadable: Stage 1 semantic screening could not read
	// the local score cache, so the gate failed open to normal triage.
	CauseSemanticCacheUnreadable = "semantic_cache_unreadable"
	// CauseSemanticGenericTarget: the semantic profile used the generic default
	// target (Profile.GenericTarget == true), so the gate failed open.
	CauseSemanticGenericTarget = "semantic_generic_target"
	// CauseSemanticThin: the posting's cached semantic match had too few
	// distinct chunks (Match.Thin == true), so the gate failed open.
	CauseSemanticThin = "semantic_thin"
	// CauseSemanticUncached: the posting had no cached semantic score yet, so
	// the gate failed open to normal triage.
	CauseSemanticUncached = "semantic_uncached"
)

// FailOpenCounts is a run's fail-open tally, one counter per cause. It is
// comparable so it can sit inside a report struct.
type FailOpenCounts struct {
	EmptyDescription        int `json:"empty_description,omitempty"`
	TitleUnread             int `json:"title_unread,omitempty"`
	LocationUnreadable      int `json:"location_unreadable,omitempty"`
	PrescoreFailed          int `json:"prescore_failed,omitempty"`
	CoverageUnknown         int `json:"coverage_unknown,omitempty"`
	SemanticUnavailable     int `json:"semantic_unavailable,omitempty"`
	SemanticCacheUnreadable int `json:"semantic_cache_unreadable,omitempty"`
	SemanticGenericTarget   int `json:"semantic_generic_target,omitempty"`
	SemanticThin            int `json:"semantic_thin,omitempty"`
	SemanticUncached        int `json:"semantic_uncached,omitempty"`
	// Other counts a cause this build has no counter for, so an unknown
	// cause is never dropped silently.
	Other int `json:"other,omitempty"`
}

// Total is every kept-unchecked posting.
func (c FailOpenCounts) Total() int {
	return c.EmptyDescription + c.TitleUnread + c.LocationUnreadable + c.PrescoreFailed + c.CoverageUnknown +
		c.SemanticUnavailable + c.SemanticCacheUnreadable + c.SemanticGenericTarget + c.SemanticThin + c.SemanticUncached +
		c.Other
}

// FailOpen counts fail-open keeps by cause. Safe for concurrent use; a nil
// *FailOpen counts nothing.
type FailOpen struct {
	mu sync.Mutex
	c  FailOpenCounts
}

// Note counts one posting kept because the check named by cause could not run.
func (f *FailOpen) Note(cause string) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch cause {
	case CauseEmptyDescription:
		f.c.EmptyDescription++
	case CauseTitleUnread:
		f.c.TitleUnread++
	case CauseLocationUnreadable:
		f.c.LocationUnreadable++
	case CausePrescoreFailed:
		f.c.PrescoreFailed++
	case CauseCoverageUnknown:
		f.c.CoverageUnknown++
	case CauseSemanticUnavailable:
		f.c.SemanticUnavailable++
	case CauseSemanticCacheUnreadable:
		f.c.SemanticCacheUnreadable++
	case CauseSemanticGenericTarget:
		f.c.SemanticGenericTarget++
	case CauseSemanticThin:
		f.c.SemanticThin++
	case CauseSemanticUncached:
		f.c.SemanticUncached++
	default:
		f.c.Other++
	}
}

// Counts is the tally so far.
func (f *FailOpen) Counts() FailOpenCounts {
	if f == nil {
		return FailOpenCounts{}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.c
}
