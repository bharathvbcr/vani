package srcutil

import (
	"errors"
	"fmt"
	"strings"
)

// ErrDuplicateRow is returned by PageTracker.Page when StrictWithinTerm is
// enabled and a valid row's ID repeats within the same search term.
var ErrDuplicateRow = errors.New("duplicate row within term")

// DuplicateRowError reports a duplicate valid row encountered within the same
// term when PageTracker.StrictWithinTerm is enabled.
type DuplicateRowError struct {
	Index int
	Key   string
}

func (e *DuplicateRowError) Error() string {
	return fmt.Sprintf("%s: row %d has repeated id %q", ErrDuplicateRow, e.Index, e.Key)
}

func (e *DuplicateRowError) Unwrap() error { return ErrDuplicateRow }

// RowError wraps a bad-row error returned by PageTracker.Page along with the
// row's 0-based index on the page, allowing callers to include page/offset
// position context without altering the error string recorded in BadRowSink.
type RowError struct {
	Index int
	Err   error
}

func (e *RowError) Error() string { return e.Err.Error() }
func (e *RowError) Unwrap() error { return e.Err }

// PageRow is a decoded (Err == nil), board-unique row returned by
// PageTracker.Page, paired with its 0-based index in the input page.
type PageRow[T any] struct {
	Index int
	Value T
}

// PageResult summarizes one page processed by PageTracker.Page.
type PageResult[T any] struct {
	// Rows holds the decoded (Err == nil) rows from this page that have not
	// been seen earlier in this listing (neither on earlier pages nor earlier
	// terms).
	Rows []PageRow[T]
	// Added is the number of distinct rows new to the current term (including
	// rows already seen in an earlier term and unique malformed rows new to
	// this term). Pagination progress uses Added.
	Added int
	// Repeated is the number of rows on this page already seen earlier in the
	// current term.
	Repeated int
	// BoardNew is the number of distinct rows on this page new to the entire
	// listing. When PageTracker.Rows is non-nil, BoardNew is added to Rows in
	// batch before any decode error on the page is passed to Rows.Bad.
	BoardNew int
	// DecodeBad is the number of board-new malformed rows on this page.
	DecodeBad int
}

// PageTracker deduplicates paginated DecodedRow[T] entries across pages within
// a term and across terms of a listing, and accounts page totals and decode
// errors against Rows in batch order (Rows.Add before Rows.Bad).
type PageTracker[T any] struct {
	// Key extracts a normalized, valid row identity from v, or returns "" when
	// the row has no usable ID. Key is called on both decoded rows and failed
	// rows (whose Value may still hold a partially-decoded ID). When Key
	// returns "" for a failed row, PageTracker falls back to DecodedRow.Fingerprint.
	Key func(T) string

	// Rows, when non-nil, receives the page's BoardNew count via Rows.Add
	// before any decode errors on that page are reported to Rows.Bad.
	Rows *Rows

	// WrapDecodeErr, when non-nil, transforms a DecodedRow.Err before it is
	// passed to Rows.Bad (for example adding row index or wrapping with an
	// adapter's shape error).
	WrapDecodeErr func(pageIndex int, err error) error

	// StrictWithinTerm, when true, causes Page to return a *DuplicateRowError
	// if a valid (Err == nil) row's Key repeats within the same term.
	// Malformed rows are still deduplicated rather than failing immediately.
	StrictWithinTerm bool

	boardSeen  map[string]bool
	termSeen   map[string]bool
	boardTotal int
}

// NewTerm starts a fresh search term or query within the same listing.
// Within-term deduplication is reset while cross-term board deduplication is
// preserved.
func (pt *PageTracker[T]) NewTerm() {
	pt.termSeen = make(map[string]bool)
}

// BoardTotal returns the cumulative number of distinct board-new rows observed
// across all pages and terms so far.
func (pt *PageTracker[T]) BoardTotal() int {
	return pt.boardTotal
}

type pageBadRow struct {
	index int
	err   error
}

// Page deduplicates one page of DecodedRow[T] entries against the current term
// and the listing as a whole, adds BoardNew to pt.Rows in batch, and reports
// board-new decode errors to pt.Rows.Bad.
func (pt *PageTracker[T]) Page(rows []DecodedRow[T]) (PageResult[T], error) {
	if pt.boardSeen == nil {
		pt.boardSeen = make(map[string]bool)
	}
	if pt.termSeen == nil {
		pt.termSeen = make(map[string]bool)
	}

	var (
		res     PageResult[T]
		badRows []pageBadRow
	)
	for i, dr := range rows {
		id := pt.identity(dr)
		if id != "" && pt.termSeen[id] {
			if dr.Err == nil && pt.StrictWithinTerm {
				return res, &DuplicateRowError{Index: i, Key: strings.TrimPrefix(id, "id:")}
			}
			res.Repeated++
			continue
		}
		if id != "" {
			pt.termSeen[id] = true
		}
		res.Added++
		if id != "" && pt.boardSeen[id] {
			continue
		}
		if id != "" {
			pt.boardSeen[id] = true
		}
		res.BoardNew++
		if dr.Err != nil {
			res.DecodeBad++
			badRows = append(badRows, pageBadRow{index: i, err: dr.Err})
			continue
		}
		res.Rows = append(res.Rows, PageRow[T]{Index: i, Value: dr.Value})
	}

	pt.boardTotal += res.BoardNew
	if pt.Rows != nil && res.BoardNew > 0 {
		pt.Rows.Add(res.BoardNew)
	}
	for _, b := range badRows {
		err := b.err
		if pt.WrapDecodeErr != nil {
			err = pt.WrapDecodeErr(b.index, err)
		}
		if pt.Rows != nil {
			if ferr := pt.Rows.Bad(err); ferr != nil {
				return res, &RowError{Index: b.index, Err: ferr}
			}
		}
	}
	return res, nil
}

func (pt *PageTracker[T]) identity(dr DecodedRow[T]) string {
	if pt.Key != nil {
		if k := pt.Key(dr.Value); k != "" {
			return "id:" + k
		}
	}
	if dr.Err != nil && dr.Fingerprint != "" {
		return "fp:" + dr.Fingerprint
	}
	return ""
}
