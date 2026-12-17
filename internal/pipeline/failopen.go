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
	// CauseScreenTier1AUnavailable: Stage 1 Tier 1A lexical screening could not
	// evaluate the posting (unreadable text, unconfigured or degenerate profile),
	// so the posting failed open to triage.
	CauseScreenTier1AUnavailable = "screen_tier1a_unavailable"
	// CauseScreenTier1BUnavailable: Stage 1 Tier 1B dense semantic screening
	// could not evaluate the posting (non-Tessl build, cache miss, or thin
	// embedding match).
	CauseScreenTier1BUnavailable = "screen_tier1b_unavailable"
)

// FailOpenCounts is a run's fail-open tally, one counter per cause. It is
// comparable so it can sit inside a report struct.
type FailOpenCounts struct {
	EmptyDescription        int `json:"empty_description,omitempty"`
	TitleUnread             int `json:"title_unread,omitempty"`
	LocationUnreadable      int `json:"location_unreadable,omitempty"`
	PrescoreFailed          int `json:"prescore_failed,omitempty"`
	CoverageUnknown         int `json:"coverage_unknown,omitempty"`
	ScreenTier1AUnavailable int `json:"screen_tier1a_unavailable,omitempty"`
	ScreenTier1BUnavailable int `json:"screen_tier1b_unavailable,omitempty"`
	// Other counts a cause this build has no counter for, so an unknown
	// cause is never dropped silently.
	Other int `json:"other,omitempty"`
}

// Total is every kept-unchecked posting.
func (c FailOpenCounts) Total() int {
	return c.EmptyDescription + c.TitleUnread + c.LocationUnreadable + c.PrescoreFailed +
		c.CoverageUnknown + c.ScreenTier1AUnavailable + c.ScreenTier1BUnavailable + c.Other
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
	case CauseScreenTier1AUnavailable:
		f.c.ScreenTier1AUnavailable++
	case CauseScreenTier1BUnavailable:
		f.c.ScreenTier1BUnavailable++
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
