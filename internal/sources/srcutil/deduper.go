package srcutil

import (
	"errors"
	"fmt"
)

// ErrDuplicateRow is returned by PageDeduper.See when DuplicatePolicy is
// DupFail and a row (by valid ID or raw payload fingerprint) appears more than
// once within the same search term.
var ErrDuplicateRow = errors.New("row read twice in the same search")

// DuplicatePolicy controls how PageDeduper handles a row that appears more than
// once within the same search term (e.g. a shifted page or wrapping offset).
type DuplicatePolicy int

const (
	// DupSkip skips intra-term repeats (the default for shifting live feeds).
	DupSkip DuplicatePolicy = iota
	// DupFail returns an error wrapping ErrDuplicateRow on intra-term repeats.
	DupFail
)

// DedupOutcome is what PageDeduper.See reports for one row.
type DedupOutcome int

const (
	// DedupNew means the row has not been seen in this term or any earlier term.
	// The caller should count it toward paging progress and process it.
	DedupNew DedupOutcome = iota
	// DedupRepeatInTerm means the row was already seen in the current term
	// (only returned under DupSkip). The caller should skip it without
	// advancing paging progress or charging Rows.Bad.
	DedupRepeatInTerm
	// DedupSeenOtherTerm means the row is new to the current term (so the
	// caller should count it toward this term's paging progress), but was
	// already seen in an earlier term (so the caller should not emit it again
	// or charge Rows.Bad a second time).
	DedupSeenOtherTerm
)

type dedupKey struct {
	id   string
	hash [32]byte
	isID bool
}

// PageDeduper deduplicates paginated search rows both within a single search
// term and across multiple overlapping search terms in one List call.
//
// Rows with a valid non-empty ID are keyed by ID; malformed rows (decode errors
// or invalid/empty IDs) are keyed by their SHA-256 raw-byte fingerprint
// (DecodedRow.Fingerprint / RowFingerprint).
type PageDeduper struct {
	policy DuplicatePolicy
	board  map[dedupKey]struct{} // seen across all terms of this List call
	term   map[dedupKey]struct{} // seen within the current term
}

// NewPageDeduper returns a PageDeduper with the given intra-term duplicate
// policy.
func NewPageDeduper(policy DuplicatePolicy) *PageDeduper {
	return &PageDeduper{
		policy: policy,
		board:  make(map[dedupKey]struct{}),
		term:   make(map[dedupKey]struct{}),
	}
}

// NextTerm resets intra-term tracking for a new search term while preserving
// cross-term tracking across the board.
func (d *PageDeduper) NextTerm() {
	clear(d.term)
}

// See records one row and returns whether it is new, an intra-term repeat, or
// already seen in an earlier term. When id is non-empty, deduplication keys on
// id; otherwise it keys on fingerprint. If both id is empty and fingerprint is
// the zero value, See treats the row as un-fingerprinted and returns DedupNew.
//
// Under DupFail, an intra-term repeat returns an error wrapping ErrDuplicateRow.
func (d *PageDeduper) See(id string, fingerprint [32]byte) (DedupOutcome, error) {
	if id == "" && fingerprint == ([32]byte{}) {
		return DedupNew, nil
	}
	var k dedupKey
	if id != "" {
		k = dedupKey{id: id, isID: true}
	} else {
		k = dedupKey{hash: fingerprint, isID: false}
	}
	if _, ok := d.term[k]; ok {
		if d.policy == DupFail {
			if k.isID {
				return DedupRepeatInTerm, fmt.Errorf("%w: id %s", ErrDuplicateRow, k.id)
			}
			return DedupRepeatInTerm, fmt.Errorf("%w: malformed row repeated", ErrDuplicateRow)
		}
		return DedupRepeatInTerm, nil
	}
	d.term[k] = struct{}{}
	if _, ok := d.board[k]; ok {
		return DedupSeenOtherTerm, nil
	}
	d.board[k] = struct{}{}
	return DedupNew, nil
}
