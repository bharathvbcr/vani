// Package workday lists postings from a Workday candidate-experience site
// through the public JSON endpoints behind it:
//
//	POST https://{host}/wday/cxs/{tenant}/{site}/jobs        (paged listing)
//	GET  https://{host}/wday/cxs/{tenant}/{site}{externalPath} (one posting)
//
// Workday refuses a page larger than 20 rows and serves at most 2000 rows of
// one query (crawl.go), so a larger board is listed by splitting it on its
// own facets. The listing carries no description, so a posting costs one
// detail request; a source built with NewWith reuses the postings an earlier
// run stored and spends at most MaxDetails detail requests per board per run.
package workday

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// ErrBoardNotFound is returned when Workday has no such tenant/site.
var ErrBoardNotFound = srcutil.ErrBoardNotFound

// errDetailGone is a posting detail answering 404 or 403 under a listing that
// answered: the posting closed or was restricted to internal candidates while
// still in the search index (snapchat/snap /job/RTL-Design-Engineer_R0046961,
// 2026-10-26: HTTP 403 {"errorCode":"S22","message":"permission denied"}).
var errDetailGone = errors.New("detail is gone (HTTP 404/403)")

const (
	// MaxPostings is the most postings one board may list (the union of its
	// search terms) unless the board sets max_postings, which may go up to
	// sources.MaxPostingsCeiling. It fits the largest board seen (NVIDIA,
	// about 2,750) with room to grow. Listing costs a request per 20 rows;
	// detail requests are bounded separately by MaxDetails.
	MaxPostings = 5000
	// MaxDetails is the most detail requests one board spends in one run.
	// A source from New fails a board that would need more; one from NewWith
	// reuses stored postings and defers new ones past it to the next run.
	MaxDetails = 300
	// pageSize is Workday's largest page: a larger limit returns zero rows.
	pageSize = 20
)

// capFor is the board's listing limit: its max_postings, or MaxPostings.
func capFor(b sources.Board) (int, error) {
	switch {
	case b.MaxPostings == 0:
		return MaxPostings, nil
	case b.MaxPostings < 1 || b.MaxPostings > sources.MaxPostingsCeiling:
		return 0, fmt.Errorf("max_postings %d outside 1..%d", b.MaxPostings, sources.MaxPostingsCeiling)
	}
	return b.MaxPostings, nil
}

type source struct {
	d   egress.Doer
	now func() time.Time
	opt *Options
}

// New returns the Workday source, sending requests through d. Every listed
// posting costs a detail request, and a board needing more than MaxDetails
// fails.
func New(d egress.Doer) sources.Source { return &source{d: d, now: time.Now} }

// Options turn on the bounded detail step (NewWith).
type Options struct {
	// Stored returns the postings an earlier run stored for b: every record
	// under b.KeyPrefix(), whatever its status. A listed row whose stored
	// posting has the row's path (read from its URL) is returned as stored,
	// with no detail request. Required.
	Stored func(b sources.Board) []posting.Posting
	// Unusable reports a stored posting whose text must not be reused (see
	// srcutil.DetailRow.Unusable). It is an explicit mark, never read from the
	// text. Nil marks none.
	Unusable func(k posting.Key) bool
	// DropListed reports whether the engine drops a posting before triage
	// from what a listed row says: its title, the board's company and the
	// row's location text (no description, no remote flag). A listed row with
	// no stored posting that DropListed drops is neither fetched nor returned
	// (it would be dropped before triage anyway). Nil drops nothing.
	DropListed func(p posting.Posting) bool
	// ClassifyListed, when set, classifies a new listed row into ListedKeep,
	// ListedDeferForDescription (Verify tier), or ListedDrop. Takes precedence
	// over DropListed when set.
	ClassifyListed func(p posting.Posting) srcutil.ListedVerdict
	// DropFetched, when set, is evaluated on each fetched Verify row (that is
	// not already stored) before emitting it; true drops the posting and counts
	// it in Stats.Prefiltered.
	DropFetched func(p posting.Posting) bool
	// Report, when set, receives each listed board's counts, once, whether the
	// board then succeeded or failed on a detail.
	Report func(sources.Board, Stats)
}

// Stats counts what one List did. Every listed row is counted once, in
// Reused, Fetched, Refreshed, Prefiltered, Deferred, Gone or Unanswered.
type Stats struct {
	Listed   int `json:"listed"`
	Queries  int `json:"queries"`  // listing queries; a split board has one per bucket
	Requests int `json:"requests"` // listing requests
	// Reused rows were returned as stored, with no request.
	Reused int `json:"reused"`
	// Fetched rows were new and got a detail request; Refreshed rows were
	// stored and were re-read in their turn.
	Fetched   int `json:"fetched"`
	Refreshed int `json:"refreshed,omitempty"`
	// Prefiltered rows were new and dropped by DropListed without a request.
	Prefiltered int `json:"prefiltered,omitempty"`
	// Deferred rows were new but past MaxDetails: they are fetched on a later
	// run. Not being stored, their absence ages nothing.
	Deferred int `json:"deferred,omitempty"`
	// Gone rows answered their detail with 404 or 403: closed or restricted since listing.
	Gone int `json:"gone,omitempty"`
	// Unanswered rows' detail request failed transiently (srcutil.DetailMisses): a
	// stored one was returned as stored, a new one was left for a later run
	// like a deferred one, under the same guards as a deferred one.
	Unanswered int `json:"unanswered,omitempty"`
	// Stubs are listing rows with no path and no title, not counted in
	// Listed (see isStub).
	Stubs int `json:"stubs,omitempty"`
	// Short is how many rows the board counted but never listed: for each
	// query under the window whose listing ended before the first page's total
	// (walk keeps such a listing rather than failing the board), that total less
	// the jobs the query listed, summed over search terms and split buckets;
	// and for a split query, the jobs its count names that its buckets' union
	// lacks within the split's allowance, less what the buckets counted. It
	// counts rows, not distinct postings, and includes the query's stubs. A
	// query whose total cannot be believed (pagedTotal) adds nothing, as it
	// gives no count to fall short of. The postings behind these rows go unseen
	// this run, so the caller reconciles a board with Short > 0 as a partial
	// listing: stored postings it did not list are not absent, and age nothing.
	Short int `json:"short,omitempty"`
	// Relocated reused rows were listed with a place other than the stored
	// posting's, and were returned with the listed one (see listedPlace).
	Relocated int `json:"relocated,omitempty"`
}

// NewWith returns the Workday source with the bounded detail step: stored
// postings are reused (a share of them re-read each run), new ones are
// title-prefiltered, and at most MaxDetails detail requests go out per board
// per run.
func NewWith(d egress.Doer, o Options) (sources.Source, error) {
	if o.Stored == nil {
		return nil, errors.New("workday: the bounded detail step needs the stored postings (Options.Stored)")
	}
	return &source{d: d, now: time.Now, opt: &o}, nil
}

func (s *source) ATS() posting.ATS { return posting.Workday }

type listRequest struct {
	AppliedFacets map[string][]string `json:"appliedFacets"`
	Limit         int                 `json:"limit"`
	Offset        int                 `json:"offset"`
	SearchText    string              `json:"searchText"`
}

type listedJob struct {
	Title         string `json:"title"`
	ExternalPath  string `json:"externalPath"`
	LocationsText string `json:"locationsText"`
	PostedOn      string `json:"postedOn"`
	// BulletFields hold the requisition id first on every board seen
	// (["REF088499W"], Visa 2026-10-28); read only by reqID's fallback.
	BulletFields []string `json:"bulletFields"`
}

type detailResponse struct {
	JobPostingInfo struct {
		JobReqID string `json:"jobReqId"`
		// JobPostingID is the last path segment, "{Title}_{reqId}" with an
		// optional "-{n}" repost suffix; read only by reqID's fallback.
		JobPostingID   string `json:"jobPostingId"`
		Title          string `json:"title"`
		Location       string `json:"location"`
		JobDescription string `json:"jobDescription"`
		StartDate      string `json:"startDate"`
		PostedOn       string `json:"postedOn"`
		ExternalURL    string `json:"externalUrl"`
		RemoteType     string `json:"remoteType"`
		// AdditionalLocations are the posting's other places, after
		// Location ("US, CA, Remote"); see detailLocation.
		AdditionalLocations []string `json:"additionalLocations"`
		// TimeType is "Full time" or "Part time" (NVIDIA and Intel,
		// 2026-10-20: 2 of 568 and 12 of 139 part time).
		TimeType string `json:"timeType"`
	} `json:"jobPostingInfo"`
}

func (s *source) List(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
	if err := srcutil.CheckBoard(b, posting.Workday); err != nil {
		return nil, err
	}
	tenant, site, err := parseToken(b.Token)
	if err != nil {
		return nil, fmt.Errorf("workday %q: %w", b.Token, err)
	}
	host, err := checkHost(b.Host, tenant)
	if err != nil {
		return nil, fmt.Errorf("workday %q: %w", b.Token, err)
	}
	if len(b.Filters) > 0 {
		return nil, fmt.Errorf("workday %q: filters are not supported (Workday facets are tenant-specific ids)", b.Token)
	}
	base := "https://" + host + "/wday/cxs/" + url.PathEscape(tenant) + "/" + url.PathEscape(site)

	// Each search term is listed in full; the board is their union, each
	// posting once. A listing that cannot account for every job it counts
	// fails the board: a partial one would age healthy postings as absent.
	terms := b.SearchTerms()
	if len(terms) == 0 {
		terms = []string{""}
	}
	limit, err := capFor(b)
	if err != nil {
		return nil, fmt.Errorf("workday %q: %w", b.Token, err)
	}
	w := newWalker(s, base+"/jobs", limit)
	for _, term := range terms {
		w.term = term
		if _, err := w.walk(ctx, map[string][]string{}, 0); err != nil {
			return nil, fmt.Errorf("workday %q: search %q: %w", b.Token, term, err)
		}
	}
	st := Stats{Listed: len(w.rows), Queries: w.queries, Requests: w.requests, Stubs: w.stubs, Short: w.short}
	if s.opt != nil && s.opt.Report != nil {
		// Once, whether the board then succeeds or fails on a detail, as the other
		// bounded-detail adapters report: the counts of a failed board say what ran.
		defer func() { s.opt.Report(b, st) }()
	}
	out, err := s.details(ctx, b, base, host, tenant, site, w.rows, &st)
	if err != nil {
		return nil, fmt.Errorf("workday %q: %w", b.Token, err)
	}
	return out, nil
}

// boardCompany is the company a board's postings carry: the board's, else
// the tenant.
func boardCompany(b sources.Board, tenant string) string {
	if c := strings.TrimSpace(b.Company); c != "" {
		return c
	}
	return tenant
}

// locationCount is a row's location text when it only counts the posting's
// places ("3 Locations"): no place to judge until the details are read.
var locationCount = regexp.MustCompile(`(?i)^[0-9]+\s+locations?$`)

// listedPlace is the place a listed row names for a posting stored with
// location stored, or "" when the row names none that can be compared: a count
// ("3 Locations"), no text, or the primary place of the several the stored
// posting joins (a row for a multi-location posting shows one of them).
func listedPlace(stored string, row listedJob) string {
	loc := srcutil.RowPlace(row.LocationsText)
	if locationCount.MatchString(loc) {
		return ""
	}
	if first, _, _ := strings.Cut(stored, ";"); srcutil.SamePlace(first, loc) {
		return ""
	}
	return loc
}

// listedPosting is what a listed row says of its posting before its details
// are read: the fields DropListed may judge.
func listedPosting(b sources.Board, tenant string, row listedJob) posting.Posting {
	loc := strings.TrimSpace(row.LocationsText)
	if locationCount.MatchString(loc) {
		loc = ""
	}
	return posting.Posting{ATS: posting.Workday, Company: boardCompany(b, tenant), Title: strings.TrimSpace(row.Title), Location: loc}
}

// details turns listed rows into postings. Without Options every row is
// fetched, and a board needing more than MaxDetails fails. With Options, the
// rows are planned by srcutil.PlanDetails: a row whose posting is stored is
// reused, except on its turn to be re-read (stored rows are matched by path);
// new rows dropped by title are skipped; new rows are fetched first, then the
// re-reads, up to MaxDetails, and the new rows past it are deferred. Results
// keep listing order.
func (s *source) details(ctx context.Context, b sources.Board, base, host, tenant, site string, rows []listedJob, st *Stats) ([]posting.Posting, error) {
	seen := s.now()
	stored := map[string]posting.Posting{}
	storedKeys := map[posting.Key]bool{}
	storedByKey := map[posting.Key]posting.Posting{}
	unmatched := 0 // stored postings whose URL names no path on this site
	if s.opt != nil {
		prefix := b.KeyPrefix()
		for _, p := range s.opt.Stored(b) {
			if !strings.HasPrefix(string(p.Key), prefix) {
				continue // another board's posting is never this board's row
			}
			storedKeys[p.Key] = true
			storedByKey[p.Key] = p
			if path, ok := storedRowPath(p.URL, host, tenant, site); ok {
				stored[path] = p
			} else {
				unmatched++
			}
		}
	}
	plan := make([]srcutil.DetailRow, len(rows))
	for i, row := range rows {
		sp, ok := stored[row.ExternalPath]
		plan[i] = srcutil.DetailRow{ID: row.ExternalPath, Stored: ok, Unusable: ok && s.opt != nil && srcutil.Marked(s.opt.Unusable, sp.Key)}
		if !ok && s.opt != nil {
			if s.opt.ClassifyListed != nil {
				plan[i].ApplyListed(s.opt.ClassifyListed(listedPosting(b, tenant, row)))
			} else if s.opt.DropListed != nil {
				plan[i].Drop = s.opt.DropListed(listedPosting(b, tenant, row))
			}
		}
	}
	pl := srcutil.PlanDetails(plan, srcutil.Day(seen), MaxDetails)
	if s.opt == nil && pl.Deferred > 0 {
		// Without stored postings a deferred row cannot be told from a stored
		// one, and leaving out a stored one would age it as absent.
		return nil, fmt.Errorf("%w: the board lists %d postings and each costs a detail request, over the %d limit; set the board's search to narrow it",
			srcutil.ErrTooManyPostings, pl.New+pl.Deferred, MaxDetails)
	}
	if pl.Deferred > 0 && unmatched > 0 {
		// Deferring is safe only for rows the ledger does not hold. A stored
		// posting whose URL could not be matched to a path may be one of the
		// rows about to be deferred, and leaving it out would age it.
		return nil, fmt.Errorf("%d stored postings have a URL that names no path on site %q, so the %d new rows past the %d-request cap cannot be deferred safely",
			unmatched, site, pl.Deferred, MaxDetails)
	}
	st.Deferred, st.Prefiltered = pl.Deferred, pl.Prefiltered
	// A reposted or moved posting is listed under another path (Workday's "-N"
	// repost suffix, or a new location segment), so it matches no stored path
	// and is planned as a new row; its key is known only from its detail. A
	// row deferred past the cap whose path id names a stored posting is
	// refused: leaving it out would age that posting as absent. A row whose
	// detail missed (a timeout, a 429) lists the stored posting it names
	// instead (keptStored), as a stored row's missed re-read does: the listing
	// shows the posting is open, and the next run requests the row again.
	// (PANW, 2026-12-04: one 429 on such a row failed a board of 880 rows.)
	repostOf := func(i int) (posting.Key, bool) {
		key, ok := pathKey(tenant, site, rows[i].ExternalPath)
		return key, ok && storedKeys[key]
	}
	if pl.Deferred > 0 {
		inPlan := make([]bool, len(rows))
		for _, i := range pl.Fetch {
			inPlan[i] = true
		}
		for i := range rows {
			if key, ok := repostOf(i); ok && !inPlan[i] && !plan[i].Stored && !plan[i].Drop {
				return nil, fmt.Errorf("posting %q is deferred past the %d-request cap, but its path names stored posting %s (a repost), so leaving it out would age that posting",
					rows[i].ExternalPath, MaxDetails, key)
			}
		}
	}
	keptStored := map[int]posting.Key{} // missed rows listed as the stored posting their path names
	storedNew := ""                     // a "new" row whose posting turned out stored under a path that does not name it
	verifiedDrops := 0
	res, err := srcutil.DetailStep{
		Board: b, Rows: len(rows), Plan: pl,
		// A missed new row is left out the way a deferred one is, so it needs the
		// deferred row's guard: every stored posting matched to a path, so a row
		// with no stored path holds no stored posting.
		CanDefer: s.opt != nil && unmatched == 0,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			p, err := s.detail(ctx, base, host, tenant, site, rows[i], b, seen)
			if err != nil {
				return nil, err
			}
			if plan[i].Verify && !storedKeys[p.Key] && s.opt != nil && s.opt.DropFetched != nil && s.opt.DropFetched(p) {
				verifiedDrops++
				return nil, nil
			}
			return &p, nil
		},
		Reuse: func(i int) posting.Posting {
			p := stored[rows[i].ExternalPath]
			p.SeenAt = seen
			if loc, moved := srcutil.Relocate(p.Location, listedPlace(p.Location, rows[i])); moved {
				p.Location = loc
				st.Relocated++
			}
			return p
		},
		Gone: errDetailGone,
		GoneErr: func(gone, fetch int) error {
			return fmt.Errorf("%d of %d posting details are gone (HTTP 404/403); the detail endpoint is not answering", gone, fetch)
		},
		FetchErr: func(i int, err error) error { return fmt.Errorf("posting %q: %w", rows[i].ExternalPath, err) },
		LeftOut: func(i int, err error) error {
			key, ok := repostOf(i)
			if !ok {
				return nil
			}
			if s.opt != nil && srcutil.Marked(s.opt.Unusable, key) {
				// Its stored text did not read back (an empty Description):
				// listing the stored copy would list an empty body, which
				// reconcile takes for changed text, and leaving the row out
				// would age the posting. Only its detail can list it.
				return fmt.Errorf("posting %q missed (%w), and its path names stored posting %s whose text cannot be read back, so it can be neither kept nor left out",
					rows[i].ExternalPath, err, key)
			}
			keptStored[i] = key
			return nil
		},
		Accepted: func(n, i int, p posting.Posting) error {
			if n >= pl.New {
				return nil
			}
			// A "new" row that turns out to be stored means its URL and the
			// listing's path disagree. When the path's id names the posting
			// (a repost or a move), every row left out is already checked by
			// its path id (repostOf), so the listing is still trusted (HPE,
			// 2026-12-04). When it does not, a stored posting can hide under
			// a path that names something else: other stored rows may be among
			// the deferred or missed ones, so a listing leaving any out cannot
			// be trusted.
			if !storedKeys[p.Key] {
				return nil
			}
			if key, ok := pathKey(tenant, site, rows[i].ExternalPath); ok && key == p.Key {
				return nil
			}
			if st.Deferred > 0 {
				return fmt.Errorf("posting %s is stored under a URL that does not match its listed path %q, so the %d deferred rows may hold stored postings",
					p.Key, rows[i].ExternalPath, st.Deferred)
			}
			if storedNew == "" {
				storedNew = fmt.Sprintf("%s (listed at %q)", p.Key, rows[i].ExternalPath)
			}
			return nil
		},
	}.Run(ctx)
	st.Gone, st.Reused, st.Fetched, st.Refreshed, st.Unanswered = res.Gone, res.Reused, res.Fetched, res.Refreshed, res.Unanswered
	st.Prefiltered += verifiedDrops
	if err != nil {
		return nil, err
	}
	if left := res.LeftOut - len(keptStored); left > 0 && storedNew != "" {
		// The same distrust for the missed new rows, which may be read before
		// or after the row that showed it.
		return nil, fmt.Errorf("posting %s is stored under a URL that does not match its listed path, so the %d missed new rows may hold stored postings",
			storedNew, left)
	}
	for i, key := range keptStored {
		p := storedByKey[key]
		p.SeenAt = seen
		res.Slots[i] = &p
	}
	return srcutil.UniquePostings(res.Slots), nil
}

// pathKey is the key a listed externalPath names: its last segment's trailing
// requisition id ("..._REF087764W-1" is REF087764W). False when the segment
// carries none, or the key cannot be built.
func pathKey(tenant, site, path string) (posting.Key, bool) {
	id := trailingID(path[strings.LastIndex(path, "/")+1:])
	if id == "" {
		return "", false
	}
	key, err := posting.WorkdayKey(tenant, site, id)
	return key, err == nil
}

// repostSuffix is the "-{n}" Workday appends to a reposted posting's path
// ("Cybersecurity-Engineer_REF087764W-1", whose jobReqId is "REF087764W").
var repostSuffix = regexp.MustCompile(`-[0-9]{1,3}$`)

// reqID is a posting's requisition id: the detail's jobReqId. Visa left it
// empty on one posting of 860 (2026-10-28, "..._REF081808W"), and that
// posting's listing row had no bulletFields either. Its id is then the
// trailing "_{id}" of the detail's jobPostingId, with Workday's repost suffix
// dropped, accepted only when the listing's externalPath ends in the same id
// and the row's bulletFields, when it has any, carry it too. The listing and
// the detail are separate answers that agree on it, and on every other Visa
// posting jobReqId equals that id, so a later jobReqId keeps the key.
// Otherwise it is "", which WorkdayKey refuses.
func reqID(jobReqID, jobPostingID, externalPath string, bullets []string) string {
	if id := strings.TrimSpace(jobReqID); id != "" {
		return id
	}
	id := trailingID(jobPostingID)
	if id == "" || trailingID(externalPath[strings.LastIndex(externalPath, "/")+1:]) != id {
		return ""
	}
	if len(bullets) > 0 && !slices.Contains(bullets, id) {
		return ""
	}
	return id
}

// trailingID is the "{id}" of "{title}_{id}" or "{title}_{id}-{n}", or "".
func trailingID(seg string) string {
	i := strings.LastIndex(seg, "_")
	if i < 0 {
		return ""
	}
	return repostSuffix.ReplaceAllString(seg[i+1:], "")
}

// pagePrefix is the leading path of a posting's public page on host: "{site}"
// on a tenant host "{tenant}.wd{N}.myworkdayjobs.com", and
// "recruiting/{tenant}/{site}" on the shared host "wd{N}.myworkdaysite.com",
// which has no tenant label to say whose site it is. Its segments are
// unescaped; parseToken has limited them to letters, digits, '-' and '_'.
func pagePrefix(host, tenant, site string) string {
	if sources.WorkdaySiteHost(host) {
		return "recruiting/" + tenant + "/" + site
	}
	return site
}

// storedPath is the listing externalPath a stored posting's URL carries: the
// path after the page prefix (pagePrefix; a bare site name works too) and an
// optional locale before it, on host. ok is false for a URL of another host or
// site, which is then never reused.
func storedPath(raw, host, prefix string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Hostname(), host) {
		return "", false
	}
	want := strings.Split(prefix, "/")
	segs := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(segs) > 1 && !strings.EqualFold(segs[0], want[0]) && locale.MatchString(segs[0]) {
		segs = segs[1:]
	}
	if len(segs) < len(want)+1 {
		return "", false
	}
	for i, w := range want {
		if !strings.EqualFold(segs[i], w) {
			return "", false
		}
	}
	return "/" + strings.Join(segs[len(want):], "/"), true
}

var locale = regexp.MustCompile(`^[a-z]{2}(-[A-Za-z]{2,4})?$`)

// storedRowPath is storedPath for a board on host, on either of Workday's two
// host forms for the board's tenant: a posting stored while the board read
// "wd1.myworkdaysite.com" (pages under /recruiting/{tenant}/{site}/) is the
// same posting under the same externalPath once the board reads
// "{tenant}.wd1.myworkdayjobs.com" (pages under /{site}/), and the reverse.
// A detail's externalUrl may name the other form: PayPal's board reads
// "paypal.wd1.myworkdayjobs.com", but its details give externalUrl on
// "wd1.myworkdaysite.com/recruiting/paypal/jobs/...", and that is the URL
// stored. So no stored PayPal posting ever matched (Reused 0 in every run
// logged from 2026-11-26 to 2026-12-03), each run fetched 73 to 82 details
// again, and the board could never defer a row. Once Workday began answering
// 429 (2026-12-02), any one of those refetches failed the board.
func storedRowPath(raw, host, tenant, site string) (string, bool) {
	if p, ok := storedPath(raw, host, pagePrefix(host, tenant, site)); ok {
		return p, true
	}
	if alt := otherHostForm(host, tenant); alt != "" {
		return storedPath(raw, alt, pagePrefix(alt, tenant, site))
	}
	return "", false
}

// otherHostForm is host's other Workday form for tenant in the same data
// center: "wdN.myworkdaysite.com" for "{tenant}.wdN.myworkdayjobs.com" and the
// reverse, or "" for a host with no such form (a vanity host, another tenant's
// label). The data center must match: a tenant lives in one.
func otherHostForm(host, tenant string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	t := strings.ToLower(strings.TrimSpace(tenant))
	if t == "" {
		return ""
	}
	if sources.WorkdaySiteHost(h) {
		dc, _, _ := strings.Cut(h, ".")
		return t + "." + dc + ".myworkdayjobs.com"
	}
	rest, ok := strings.CutPrefix(h, t+".")
	if !ok {
		return ""
	}
	dc, domain, _ := strings.Cut(rest, ".")
	if domain != "myworkdayjobs.com" {
		return ""
	}
	if alt := dc + ".myworkdaysite.com"; sources.WorkdaySiteHost(alt) {
		return alt
	}
	return ""
}

func (s *source) detail(ctx context.Context, base, host, tenant, site string, row listedJob, b sources.Board, seen time.Time) (posting.Posting, error) {
	path, err := escapePath(row.ExternalPath)
	if err != nil {
		return posting.Posting{}, err
	}
	var d detailResponse
	if err := srcutil.GetJSONLimit(ctx, s.d, base+path, srcutil.MaxDetailBody, &d); err != nil {
		var se *egress.StatusError
		if errors.Is(err, srcutil.ErrBoardNotFound) || (errors.As(err, &se) && se.Code == http.StatusForbidden) {
			// The board exists (its listing answered); only this posting is
			// gone (404) or unposted/internal-only (403 S22 permission denied).
			return posting.Posting{}, errDetailGone
		}
		return posting.Posting{}, err
	}
	info := d.JobPostingInfo
	key, err := posting.WorkdayKey(tenant, site, reqID(info.JobReqID, info.JobPostingID, row.ExternalPath, row.BulletFields))
	if err != nil {
		return posting.Posting{}, err
	}
	title := srcutil.Title(info.Title)
	if title == "" {
		title = srcutil.Title(row.Title)
	}
	if title == "" {
		return posting.Posting{}, errors.New("empty title")
	}
	pubURL := info.ExternalURL
	if pubURL == "" {
		pubURL = "https://" + host + "/" + pagePrefix(host, url.PathEscape(tenant), url.PathEscape(site)) + path
	}
	if err := srcutil.CheckURL("externalUrl", pubURL); err != nil {
		return posting.Posting{}, err
	}
	location := detailLocation(info.Location, info.AdditionalLocations)
	if location == "" {
		location = strings.TrimSpace(row.LocationsText)
	}
	company := boardCompany(b, tenant)
	phrase := row.PostedOn
	if phrase == "" {
		phrase = info.PostedOn
	}
	return posting.Posting{
		Key:         key,
		ATS:         posting.Workday,
		Company:     company,
		Title:       title,
		Location:    location,
		Remote:      strings.EqualFold(strings.TrimSpace(info.RemoteType), "remote"),
		URL:         pubURL,
		PostedAt:    postedAt(info.StartDate, phrase, seen),
		Description: description(info.JobDescription, info.TimeType),
		SeenAt:      seen,
	}, nil
}

// description is the job description as text, led by a srcutil.RoleLine of
// the detail's time type.
func description(jobDescription, timeType string) string {
	lead, room := srcutil.Lead(srcutil.RoleLine(srcutil.EmploymentType(timeType)))
	return lead + htmltext.Text(jobDescription, room)
}

// maxLocations bounds the places detailLocation joins.
const maxLocations = 20

// detailLocation is the primary location then the additional ones, trimmed,
// without repeats, joined by "; ". A multi-location posting's places are only
// in the detail: live on 2026-10-20, 9 of 20 NVIDIA and 7 of 20 Intel rows
// listed "N Locations", and NVIDIA JR2021784's only remote place was an
// additional one ("US, CA, Remote"), which location.Parse reads as remote.
// Neither tenant sent remoteType.
func detailLocation(primary string, more []string) string {
	var out []string
	for _, l := range append([]string{primary}, more...) {
		if len(out) == maxLocations {
			break
		}
		if l = strings.TrimSpace(l); l != "" && !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, l) }) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "; ")
}

// postedAt prefers the detail's startDate (an exact day). Otherwise it reads
// Workday's relative phrase against now. A phrase that is not an exact day
// count ("Posted 30+ Days Ago" is only a lower bound) yields the zero time:
// a guessed date would be worse than none.
func postedAt(startDate, phrase string, now time.Time) time.Time {
	if t, err := time.Parse(time.DateOnly, strings.TrimSpace(startDate)); err == nil {
		return t
	}
	day := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	f := strings.Fields(strings.ToLower(phrase))
	switch {
	case len(f) == 2 && f[0] == "posted" && f[1] == "today":
		return day
	case len(f) == 2 && f[0] == "posted" && f[1] == "yesterday":
		return day.AddDate(0, 0, -1)
	case len(f) == 4 && f[0] == "posted" && (f[2] == "days" || f[2] == "day") && f[3] == "ago":
		n, err := strconv.Atoi(f[1])
		if err != nil || n < 1 || n > 365 {
			return time.Time{}
		}
		return day.AddDate(0, 0, -n)
	}
	return time.Time{}
}

// postJSON POSTs the listing search. Workday wants Accept-Language; status,
// body-cap and retry rules are srcutil's, shared with every adapter's GET.
func (s *source) postJSON(ctx context.Context, endpoint string, body, v any) error {
	return srcutil.PostJSON(ctx, s.d, endpoint, body, http.Header{"Accept-Language": {"en-US"}}, v)
}

// parseToken splits "tenant/site" and refuses anything that could change the
// request path.
func parseToken(token string) (tenant, site string, err error) {
	tenant, site, ok := strings.Cut(strings.TrimSpace(token), "/")
	if !ok || !validName(tenant) || !validName(site) {
		return "", "", errors.New(`token must be "tenant/site"`)
	}
	return tenant, site, nil
}

func validName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// checkHost requires a bare hostname that is either Workday's shared host
// "wd{N}.myworkdaysite.com" (no tenant label; the token's tenant, already
// checked by parseToken, picks the site) or one whose first label is the
// tenant, so a board cannot send its requests to a host its token does not
// name.
func checkHost(host, tenant string) (string, error) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return "", errors.New("board host is empty")
	}
	for _, r := range host {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.') {
			return "", fmt.Errorf("board host %q is not a bare hostname", host)
		}
	}
	if sources.WorkdaySiteHost(host) {
		return host, nil
	}
	first, _, _ := strings.Cut(host, ".")
	if first != strings.ToLower(tenant) {
		return "", fmt.Errorf("board host %q does not start with tenant %q", host, tenant)
	}
	return host, nil
}

// escapePath validates an externalPath from the (untrusted) listing and
// escapes each segment, so it can only extend the site path: under /job/,
// with no dot segment, empty segment, backslash or encoded separator or dot
// (a server that decodes "%2e%2e" or "%2f" before routing would climb out).
func escapePath(p string) (string, error) {
	if !strings.HasPrefix(p, "/job/") || len(p) > maxPathLen {
		return "", fmt.Errorf("externalPath %q is not a job path", p)
	}
	if strings.ContainsRune(p, '\\') || encodedDotOrSlash.MatchString(p) {
		return "", fmt.Errorf("externalPath %q has an encoded separator", p)
	}
	segs := strings.Split(p[1:], "/")
	for i, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("externalPath %q has an invalid segment", p)
		}
		segs[i] = url.PathEscape(seg)
	}
	return "/" + strings.Join(segs, "/"), nil
}

// maxPathLen bounds one externalPath.
const maxPathLen = 1000

var encodedDotOrSlash = regexp.MustCompile(`(?i)%(2e|2f|5c)`)
