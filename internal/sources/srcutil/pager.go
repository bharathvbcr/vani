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

var (
	// ErrPageIncomplete means pagination ended with more rows missing than the
	// approximate-count shortfall allows.
	ErrPageIncomplete = errors.New("the listing ended short of its reported total")
	// ErrPageStalled means a non-final page added no distinct rows while the
	// reported total was still unmet beyond the shortfall.
	ErrPageStalled = errors.New("page added nothing while the listing total is unmet")
)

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

// ApproxShortfall is how many rows of an approximate counted search may be
// missing when pagination ends (rows closed or shifted mid-walk): 1%, at least 1.
func ApproxShortfall(count int) int { return max(1, count/100) }

// PageDecision is what ApproxPager.Step tells the caller after processing a page.
type PageDecision int

const (
	PageContinue PageDecision = iota
	PageDone
)

// PageStep describes one fetched page for ApproxPager.
type PageStep struct {
	Page       int  // 1-based page number
	Total      int  // total reported by this page
	TotalPages int  // 1-based total pages reported by this page (used when HasTotalPages)
	RawRows    int  // rows returned on this page before dedupe
	Added      int  // distinct new rows added from this page
	FinalPage  bool // true when the API signals no next page (used when HasFinalPage)
}

// ApproxPager tracks approximate-count pagination across search-backed job
// boards (Himalayas, Dice, Adzuna, TikTok, Manatal, HireHive, Amazon, Jibe,
// IBM). The highest total reported so far (page 1's at first) is a floor so a
// drifting lower total on a later page cannot truncate the walk, while a higher
// total extends it and stays. Zero-growth or empty final pages within
// ApproxShortfall finish cleanly without triggering a shape error.
type ApproxPager struct {
	// Limit is the maximum total postings allowed before ErrTooManyPostings.
	// Zero disables the limit check.
	Limit int
	// HasTotalPages indicates the API reports a 1-based TotalPages count.
	HasTotalPages bool
	// HasFinalPage indicates the API explicitly signals the final page via
	// PageStep.FinalPage (e.g. has_next_page == false or next == null).
	HasFinalPage bool
	// AllowMidWalkRepeatPages allows a non-empty page of repeats only to
	// continue (up to the caller's maxPages) when still outside shortfall.
	AllowMidWalkRepeatPages bool
	// Shortfall overrides ApproxShortfall when non-nil.
	Shortfall func(target int) int

	want      int
	wantPages int
	read      int
	target    int
	lastPage  int
	tolerated int
}

// Target is the highest total observed so far (never below page 1's total).
func (p *ApproxPager) Target() int { return p.target }

// Read is the cumulative distinct rows added across all stepped pages.
func (p *ApproxPager) Read() int { return p.read }

// Tolerated is the shortfall accepted when pagination ended within ApproxShortfall.
func (p *ApproxPager) Tolerated() int { return p.tolerated }

// LastPage is the highest TotalPages observed so far (when HasTotalPages).
func (p *ApproxPager) LastPage() int { return p.lastPage }

// Want is page 1's reported total.
func (p *ApproxPager) Want() int { return p.want }

// Step advances the pager by one page and decides whether to continue, stop,
// or fail. Errors wrap ErrTooManyPostings, ErrTotalBelowRows, ErrPageIncomplete,
// or ErrPageStalled.
func (p *ApproxPager) Step(st PageStep) (PageDecision, error) {
	if st.Page == 1 {
		p.want = st.Total
		p.wantPages = st.TotalPages
	}
	if p.Limit > 0 && st.Total > p.Limit {
		return PageContinue, fmt.Errorf("%w: search matches %d postings, over the %d limit", ErrTooManyPostings, st.Total, p.Limit)
	}
	p.read += st.Added
	if st.Page == 1 {
		if err := TotalCoversRows(st.Total, p.read); err != nil {
			return PageContinue, err
		}
	}
	p.target = max(p.target, p.want, st.Total)
	if p.HasTotalPages {
		p.lastPage = max(p.lastPage, p.wantPages, st.TotalPages)
	}
	sf := ApproxShortfall
	if p.Shortfall != nil {
		sf = p.Shortfall
	}
	if p.HasFinalPage {
		if st.FinalPage {
			if p.read >= p.target {
				return PageDone, nil
			}
			short := p.target - p.read
			if st.Page == 1 || short > sf(p.target) {
				return PageContinue, fmt.Errorf("%w: the listing counts %d postings and ended on page %d with %d read",
					ErrPageIncomplete, p.target, st.Page, p.read)
			}
			p.tolerated = short
			return PageDone, nil
		}
		if p.read >= p.target {
			return PageContinue, fmt.Errorf("%w: page %d has %d of %d read while reporting more pages",
				ErrPageIncomplete, st.Page, p.read, p.target)
		}
		if st.RawRows == 0 || st.Added == 0 {
			return PageContinue, fmt.Errorf("%w: page %d added nothing with %d of %d read",
				ErrPageStalled, st.Page, p.read, p.target)
		}
		return PageContinue, nil
	}
	if p.read >= p.target {
		return PageDone, nil
	}
	short := p.target - p.read
	if p.HasTotalPages {
		if st.Page >= p.lastPage {
			if short > sf(p.target) {
				return PageContinue, fmt.Errorf("%w: the search counts %d postings and its %d pages listed %d",
					ErrPageIncomplete, p.target, p.lastPage, p.read)
			}
			p.tolerated = short
			return PageDone, nil
		}
		if st.Added == 0 {
			return PageContinue, fmt.Errorf("%w: page %d added nothing with %d of %d read",
				ErrPageStalled, st.Page, p.read, p.target)
		}
		return PageContinue, nil
	}
	if st.RawRows == 0 {
		if short <= sf(p.target) {
			p.tolerated = short
			return PageDone, nil
		}
		return PageContinue, fmt.Errorf("%w: the search counts %d postings and its pages ended with %d of %d read",
			ErrPageIncomplete, p.target, p.read, p.target)
	}
	if st.Added == 0 {
		if short <= sf(p.target) {
			p.tolerated = short
			return PageDone, nil
		}
		if p.AllowMidWalkRepeatPages {
			return PageContinue, nil
		}
		return PageContinue, fmt.Errorf("%w: page %d added nothing with %d of %d read",
			ErrPageStalled, st.Page, p.read, p.target)
	}
	return PageContinue, nil
}
