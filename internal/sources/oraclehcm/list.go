package oraclehcm

import (
	"context"
	"errors"
	"fmt"

	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// listPage is one listing answer as read: the search's own count of its jobs
// and this page's rows.
type listPage struct {
	total int
	rows  []row
}

// walker lists a board's rows into rows, in listing order, each requisition
// once across every search term.
type walker struct {
	s    *source
	t    target
	seen map[string]bool
	rows []row
	// deleted counts the deleted-requisition markers listed (tombstoneRE).
	deleted int
	// short is the rows the terms counted and did not list, within the
	// allowance, every term's (Stats.Short).
	short int
	// requests counts the listing requests of every term; maxRequests bounds
	// them: every term's pages up to the board's limit, plus the first page.
	requests    int
	maxRequests int
}

func newWalker(s *source, t target) *walker {
	return &walker{s: s, t: t, seen: map[string]bool{}, maxRequests: len(t.terms) * (t.limit/pageSize + 3)}
}

// page reads one listing page of term at offset and checks its shape: one
// search item, a count, the rows array (a search with no match answers an
// empty one; a reply without it is an error page or a new shape, never an
// empty board), at most pageSize rows, each with a requisition number.
func (w *walker) page(ctx context.Context, term string, offset int) (listPage, error) {
	if err := ctx.Err(); err != nil {
		return listPage{}, err
	}
	if w.requests >= w.maxRequests {
		return listPage{}, fmt.Errorf("%w: the listing needs more than %d requests; set the board's search to narrow it",
			srcutil.ErrTooManyPostings, w.maxRequests)
	}
	w.requests++
	var resp listResponse
	if err := srcutil.GetJSONLimit(ctx, w.s.d, listURL(w.t, term, offset), maxListBody, &resp); err != nil {
		return listPage{}, err
	}
	if len(resp.Items) != 1 {
		return listPage{}, fmt.Errorf("%w: listing at offset %d has %d search items, want 1", errShape, offset, len(resp.Items))
	}
	it := resp.Items[0]
	switch {
	case it.TotalJobsCount == nil || *it.TotalJobsCount < 0:
		return listPage{}, fmt.Errorf("%w: listing at offset %d has no usable TotalJobsCount", errShape, offset)
	case it.RequisitionList == nil:
		return listPage{}, fmt.Errorf("%w: listing at offset %d has no requisitionList array", errShape, offset)
	case len(it.RequisitionList) > pageSize:
		return listPage{}, fmt.Errorf("%w: listing at offset %d has %d rows, over the page size %d", errShape, offset, len(it.RequisitionList), pageSize)
	}
	for _, r := range it.RequisitionList {
		// A row that cannot be fetched or keyed cannot be accounted for, and
		// leaving it out would age its posting as absent. The id also reaches
		// the detail finder, so only digits pass.
		if id := r.ID.String(); !idRE.MatchString(id) && !tombstoneRE.MatchString(id) {
			return listPage{}, fmt.Errorf("%w: listing at offset %d has a requisition id %q that is neither a number nor a deleted marker", errShape, offset, id)
		}
	}
	return listPage{total: *it.TotalJobsCount, rows: it.RequisitionList}, nil
}

// distinctNew returns rows whose requisition id is not yet in here, updating
// here. Tombstone markers are included because TotalJobsCount counts them.
func distinctNew(rows []row, here map[string]bool) []row {
	var fresh []row
	for _, r := range rows {
		id := r.ID.String()
		if here[id] {
			continue
		}
		here[id] = true
		fresh = append(fresh, r)
	}
	return fresh
}

// record adds already-deduped term rows to the board's w.rows / w.seen /
// w.deleted accounting, enforcing the board-wide w.t.limit across terms.
func (w *walker) record(rows []row) error {
	for _, r := range rows {
		id := r.ID.String()
		if tombstoneRE.MatchString(id) {
			if !w.seen[id] {
				w.seen[id] = true
				w.deleted++
			}
			continue
		}
		if w.seen[id] {
			continue
		}
		if len(w.rows) >= w.t.limit {
			return fmt.Errorf("%w: board lists more than %d postings; set the board's search to narrow it or raise max_postings",
				srcutil.ErrTooManyPostings, w.t.limit)
		}
		w.seen[id] = true
		w.rows = append(w.rows, r)
	}
	return nil
}

// firstPage reads the first page of term and holds its total to its rows: a
// page cannot list more jobs than the search counts (workday's pagedTotal
// rule), so a count under the rows cannot be believed. Used by CheckSize.
func (w *walker) firstPage(ctx context.Context, term string) (listPage, error) {
	first, err := w.page(ctx, term, 0)
	if err != nil {
		return listPage{}, err
	}
	distinct := map[string]bool{}
	for _, r := range first.rows {
		distinct[r.ID.String()] = true
	}
	if err := srcutil.TotalCoversRows(first.total, len(distinct)); err != nil {
		return listPage{}, fmt.Errorf("%w: %w", errShape, err)
	}
	return first, nil
}

// walk lists every row of term's search ("" is the whole board) using
// srcutil.ApproxPager. The highest TotalJobsCount observed is kept as a
// monotonic floor so mid-walk growth extends the walk and lower later totals
// cannot truncate it. Paging advances by pageSize until ApproxPager returns
// PageDone (bounded by w.maxRequests in page). Shortfall within ApproxShortfall
// is accumulated into w.short (Stats.Short); larger gaps fail with
// errIncomplete.
func (w *walker) walk(ctx context.Context, term string) error {
	here := map[string]bool{}
	pager := srcutil.ApproxPager{Limit: w.t.limit}
	for page, offset := 1, 0; ; page, offset = page+1, offset+pageSize {
		p, err := w.page(ctx, term, offset)
		if err != nil {
			return err
		}
		fresh := distinctNew(p.rows, here)
		dec, err := pager.Step(srcutil.PageStep{
			Page:       page,
			Total:      p.total,
			RawRows:    len(p.rows),
			Added:      len(fresh),
			NextOffset: offset + pageSize,
		})
		if err != nil {
			switch {
			case errors.Is(err, srcutil.ErrTooManyPostings):
				return fmt.Errorf("%w; set the board's search to narrow it or raise max_postings", err)
			case errors.Is(err, srcutil.ErrTotalBelowRows):
				return fmt.Errorf("%w: %w", errShape, err)
			case errors.Is(err, srcutil.ErrPageStalled):
				return fmt.Errorf("%w: the board repeated a page at offset %d: %w", errIncomplete, offset, err)
			default:
				return fmt.Errorf("%w: %w", errIncomplete, err)
			}
		}
		if err := w.record(fresh); err != nil {
			return err
		}
		if dec == srcutil.PageDone {
			w.short += pager.Tolerated()
			return nil
		}
	}
}
