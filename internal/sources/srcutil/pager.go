package srcutil

import (
	"errors"
	"fmt"
)

// ErrTotalBelowRows is a listing whose reported total is below the rows its
// own first page served. A page cannot list more jobs than the search counts,
// so the total cannot be believed, and a walk that stopped at it would end
// early and leave every stored posting not yet listed to age as absent. The
// board fails instead. Adapters wrap it with their own shape error.
var ErrTotalBelowRows = errors.New("the listing's total is below the rows it served")

// TotalCoversRows is the one rule every paged adapter applies to the total a
// first page reports: it must be a count (not negative) and at least the
// distinct rows that page served. A failure is ErrTotalBelowRows. A total
// above the rows served is not judged here: it is the walk's to reach, ending
// on a short or empty page, or failing at the page cap.
func TotalCoversRows(total, served int) error {
	if total < 0 || total < served {
		return fmt.Errorf("%w: it counts %d postings and its first page lists %d", ErrTotalBelowRows, total, served)
	}
	return nil
}

// ShortfallFunc returns the maximum tolerated missing-row gap for a listing
// whose monotonic target count is target.
type ShortfallFunc func(target int) int

// ExactShortfall is the shortfall policy for exact-count APIs: 1% of target,
// at least 1. It absorbs a few postings closing mid-walk without masking real
// truncation.
func ExactShortfall(target int) int { return max(1, target/100) }

// approxShortfallCap bounds ApproxShortfall so very large boards still fail
// closed on major truncation.
const approxShortfallCap = 50

// ApproxShortfall is the bounded shortfall policy for APIs whose reported
// total is approximate (such as Himalayas): 5% of target, at least 1, capped
// at 50 rows when a clean empty tail page arrives.
func ApproxShortfall(target int) int { return min(approxShortfallCap, max(1, target/20)) }

// PagerConfig configures a monotonic pagination tracker.
type PagerConfig struct {
	// Limit bounds both the reported total and the distinct valid rows
	// collected. When > 0, exceeding it returns ErrTooManyPostings.
	Limit int
	// MaxPages bounds the number of pages a walk may read before Finish fails
	// closed. When <= 0, no page cap is enforced.
	MaxPages int
	// ErrShape is the adapter's shape error wrapped around pagination
	// invariant failures (TotalCoversRows, stall pages, truncation, page cap).
	ErrShape error
	// Shortfall returns the maximum tolerated gap when a clean empty tail page
	// arrives below the monotonic target. Defaults to ExactShortfall.
	Shortfall ShortfallFunc
	// LimitHint is an optional suffix appended to ErrTooManyPostings messages.
	LimitHint string
}

// Pager tracks a paginated listing with a monotonic count floor, separate raw
// cursor advancement and distinct valid row counting, cap enforcement, and
// fail-closed shortfall checking.
//
// Callers drive it in a loop:
//
//	p := srcutil.NewPager(cfg)
//	for p.More() {
//	    // fetch page at offset p.Cursor() or 1-based page p.Pages()+1
//	    if err := p.CheckTotal(total); err != nil { ... }
//	    // decode & deduplicate valid rows, counting newly added distinct rows
//	    if err := p.RecordPage(len(rawRows), addedDistinct); err != nil { ... }
//	}
//	if err := p.Finish(); err != nil { ... }
//	// p.Short() is max(0, p.Target()-p.Distinct())
type Pager struct {
	cfg      PagerConfig
	pages    int
	target   int
	cursor   int
	distinct int
	done     bool
	short    int
}

// NewPager returns a new Pager configured with cfg.
func NewPager(cfg PagerConfig) *Pager {
	if cfg.Shortfall == nil {
		cfg.Shortfall = ExactShortfall
	}
	return &Pager{cfg: cfg}
}

// More reports whether another page may be fetched.
func (p *Pager) More() bool {
	if p.done {
		return false
	}
	return p.cfg.MaxPages <= 0 || p.pages < p.cfg.MaxPages
}

// Pages is the number of pages recorded so far (0 before page 1).
func (p *Pager) Pages() int { return p.pages }

// Cursor is the raw row offset accumulated across recorded pages.
func (p *Pager) Cursor() int { return p.cursor }

// Target is the monotonic count floor (highest reported total seen so far).
func (p *Pager) Target() int { return p.target }

// Distinct is the count of distinct valid rows recorded so far.
func (p *Pager) Distinct() int { return p.distinct }

// Short is the accepted shortfall (max(0, target-distinct)) once the walk ends.
func (p *Pager) Short() int { return p.short }

func (p *Pager) shapeErr(format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if p.cfg.ErrShape != nil {
		return fmt.Errorf("%w: %s", p.cfg.ErrShape, msg)
	}
	return errors.New(msg)
}

func (p *Pager) wrapShape(err error) error {
	if p.cfg.ErrShape != nil {
		return fmt.Errorf("%w: %w", p.cfg.ErrShape, err)
	}
	return err
}

func (p *Pager) tooManyErr(format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if p.cfg.LimitHint != "" {
		return fmt.Errorf("%w: %s; %s", ErrTooManyPostings, msg, p.cfg.LimitHint)
	}
	return fmt.Errorf("%w: %s", ErrTooManyPostings, msg)
}

// CheckTotal validates a page's reported total, raises the monotonic count
// floor (never lowering it), and enforces Limit before rows are processed.
func (p *Pager) CheckTotal(total int) error {
	if total < 0 {
		return p.wrapShape(TotalCoversRows(total, 0))
	}
	p.target = max(p.target, total)
	if p.cfg.Limit > 0 && p.target > p.cfg.Limit {
		return p.tooManyErr("search matches %d postings, over the %d limit", p.target, p.cfg.Limit)
	}
	return nil
}

// RecordPage records one fetched page's raw row count and newly added distinct
// valid row count. It enforces TotalCoversRows on page 1, Limit on distinct
// rows, monotonic target completion, fail-closed stall detection, and the
// configured shortfall policy on an empty tail page.
func (p *Pager) RecordPage(rawRows, addedDistinct int) error {
	if rawRows < 0 || addedDistinct < 0 || addedDistinct > rawRows {
		return p.shapeErr("invalid page counts (raw=%d, added=%d)", rawRows, addedDistinct)
	}
	p.pages++
	if rawRows == 0 {
		if p.pages == 1 && p.target > 0 {
			return p.shapeErr("first page is empty though search counts %d postings", p.target)
		}
		if p.distinct >= p.target {
			p.done = true
			p.short = 0
			return nil
		}
		gap := p.target - p.distinct
		if gap <= p.cfg.Shortfall(p.target) {
			p.done = true
			p.short = gap
			return nil
		}
		return p.shapeErr("search counts %d postings and listed %d (%d of %d read)", p.target, p.distinct, p.distinct, p.target)
	}

	p.distinct += addedDistinct
	p.cursor += rawRows
	if p.pages == 1 {
		if err := TotalCoversRows(p.target, p.distinct); err != nil {
			return p.wrapShape(err)
		}
	}
	if p.cfg.Limit > 0 && p.distinct > p.cfg.Limit {
		return p.tooManyErr("search listed more than %d postings", p.cfg.Limit)
	}
	if p.distinct >= p.target {
		p.done = true
		p.short = 0
		return nil
	}
	if addedDistinct == 0 {
		return p.shapeErr("page %d added nothing with %d of %d read", p.pages, p.distinct, p.target)
	}
	return nil
}

// Finish verifies that the pagination loop terminated cleanly rather than
// exhausting MaxPages.
func (p *Pager) Finish() error {
	if !p.done {
		return p.shapeErr("listing did not end within %d pages", p.cfg.MaxPages)
	}
	return nil
}
