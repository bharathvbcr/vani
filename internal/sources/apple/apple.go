// Package apple lists postings from jobs.apple.com.
//
// The search page (en-us) is server-rendered: its result count and each
// row's details link are in the raw HTML, and every posting page embeds the
// full posting as JSON in window.__staticRouterHydrationData. So the source
// is plain GETs through egress: the search pages for each term, then one
// details page per posting. jobs.apple.com has no robots.txt (2026-10-19).
//
// A term whose result count exceeds the board cap fails the board rather
// than being truncated. Apple's unquoted search is loose ("GPU kernel" and
// "AI agent" match 600+ roles, checked 2026-10-27), so a multi-word term is
// quoted once before it is sent. The location filter narrows further.
package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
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

const (
	siteHost  = "jobs.apple.com"
	site      = "https://" + siteHost
	searchURL = site + "/en-us/search"
	// MaxPostings bounds one board that has no stored postings to reuse
	// (Options.Stored nil): each posting costs a details request every run.
	MaxPostings = 200
	// MaxListed bounds one board's positions when Options.Stored is set: the
	// search is paged to its exact count (a count shown as "600+" is refused),
	// stored positions are reused, and the details requests are bounded by
	// MaxDetails.
	MaxListed = 500
	// MaxDetails bounds the details requests of one board in a run: new
	// positions first, then stored ones whose re-read is due. New positions
	// past it are deferred to a later run (Stats.Deferred); they are not
	// returned or stored, so their absence ages nothing.
	MaxDetails = 100
	// pageSize is the rows per search page (observed 2026-10-19). It only
	// bounds the page loop; the count decides when a listing is complete.
	pageSize = 20
)

var (
	// ErrShape is a page whose layout is not the one this source knows.
	ErrShape = errors.New("apple: unexpected page layout")
)

var (
	countRE = regexp.MustCompile(`id="search-result-count"[^>]*>\s*([0-9][0-9,]*)(\+?)\s*Result`)
	// A row's link is /en-us/details/{positionId}-{suffix}/{slug}. Apple also
	// emits the same role with the team suffix omitted,
	// /en-us/details/{positionId}/{slug} (checked on "MLX", 2026-10-28). The
	// job number is positionId-suffix when the suffix is present. The position
	// id is the role.
	rowRE        = regexp.MustCompile(`href="/en-us/details/([0-9]{1,15})(?:-([0-9]{1,8}))?/([a-z0-9-]{1,300})`)
	detailPathRE = regexp.MustCompile(`(?i)^/en-us/details/([0-9]{1,15})(?:-[0-9]{1,8})?(?:/([a-z0-9._~%-]{1,300}))?/?$`)
	hydrationTag = []byte("window.__staticRouterHydrationData = JSON.parse(")
)

// errDetailGone is a posting page answering 404 or redirecting to search/home
// under a search that answered: the posting closed after it was listed.
var errDetailGone = errors.New("detail is gone (HTTP 404, or redirected to search/home)")

// Stats counts what one List did. Every listed position is counted once, in
// Reused, Fetched, Refreshed, Deferred, Gone or Unanswered (Options.Stored set;
// without it every position is fetched).
type Stats struct {
	Listed int `json:"listed"`
	// Short is the jobs the searches counted but did not list: cross-page
	// repeats whose shifted tail rows were not present on the next page.
	Short int `json:"short,omitempty"`
	// Gone positions' details page answered 404: closed since listing.
	Gone int `json:"gone,omitempty"`
	// Reused positions were returned as stored, with no details request.
	Reused int `json:"reused,omitempty"`
	// Fetched positions were new and got a details request; Refreshed ones
	// were stored and re-read on their turn (srcutil.RefreshTurn).
	Fetched   int `json:"fetched,omitempty"`
	Refreshed int `json:"refreshed,omitempty"`
	// Deferred positions were new and past MaxDetails: not returned, not
	// stored, and fetched on a later run.
	Deferred int `json:"deferred,omitempty"`
	// Unanswered positions' details request failed transiently
	// (srcutil.DetailMisses): a stored one was returned as stored, a new one
	// was left for a later run like a deferred one.
	Unanswered int `json:"unanswered,omitempty"`
	// Bad positions returned a malformed detail row and were skipped via
	// Rows.Bad when a BadRowSink was installed.
	Bad int `json:"bad,omitempty"`
}

// Options configures NewWith.
type Options struct {
	// Report, when set, receives each listed board's counts.
	Report func(sources.Board, Stats)
	// Stored returns the postings an earlier run stored for b (every record
	// under b.KeyPrefix()). With it, the bounded detail step
	// (srcutil.PlanDetails) reuses a listed position's stored posting rather
	// than asking for its page again, re-reading each on its turn once every
	// srcutil.RefreshDays days, defers new positions past MaxDetails, and the
	// board may list up to MaxListed positions. A position's key is built from
	// its search row (the details page must name the same position). Nil asks
	// for every details page, within MaxPostings.
	Stored func(b sources.Board) []posting.Posting
	// Unusable reports a stored posting whose text must not be reused (see
	// srcutil.DetailRow.Unusable). It is an explicit mark, never read from the
	// text. Nil marks none.
	Unusable func(k posting.Key) bool
}

// limit is the most positions a board's searches may list: MaxListed when the
// stored postings are known, else MaxPostings.
func (s *source) limit() int {
	if s.opt != nil && s.opt.Stored != nil {
		return MaxListed
	}
	return MaxPostings
}

type source struct {
	d   egress.Doer
	now func() time.Time
	opt *Options
}

// New returns the Apple jobs source, sending requests through d.
func New(d egress.Doer) sources.Source { return &source{d: d, now: time.Now} }

// NewWith is New with the board report of opt.
func NewWith(d egress.Doer, opt Options) sources.Source {
	return &source{d: d, now: time.Now, opt: &opt}
}

func (*source) ATS() posting.ATS { return posting.Apple }

// row is one search result.
type row struct {
	position, jobNumber, slug string
}

func (s *source) List(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
	if err := srcutil.CheckBoard(b, posting.Apple); err != nil {
		return nil, err
	}
	terms := b.SearchTerms()
	if len(terms) == 0 {
		return nil, fmt.Errorf("apple %q: the board needs at least one search", b.Token)
	}
	if err := sources.CheckFilters(posting.Apple, b.Filters); err != nil {
		return nil, fmt.Errorf("apple %q: %w", b.Token, err)
	}
	limit := s.limit()
	var rows []row
	positions := map[string]bool{}
	short := 0
	for _, term := range terms {
		got, gap, err := s.search(ctx, term, b.Filters, limit)
		if err != nil {
			return nil, fmt.Errorf("apple %q: search %q: %w", b.Token, term, err)
		}
		short += gap
		for _, r := range got {
			if !positions[r.position] {
				positions[r.position] = true
				rows = append(rows, r)
			}
		}
		if len(rows) > limit {
			return nil, fmt.Errorf("apple %q: %w: the board's searches together list more than %d postings; narrow them",
				b.Token, srcutil.ErrTooManyPostings, limit)
		}
	}
	seen := s.now()
	pl, keys, stored, err := s.planDetails(b, rows, seen)
	if err != nil {
		return nil, err
	}
	st := Stats{Listed: len(rows), Short: short, Deferred: pl.Deferred}
	if s.opt != nil && s.opt.Report != nil {
		defer func() { s.opt.Report(b, st) }()
	}
	res, err := srcutil.DetailStep{
		Board: b, Rows: len(rows), Plan: pl, CanDefer: s.opt != nil && s.opt.Stored != nil, Concurrency: 4,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			p, err := s.detail(ctx, b, rows[i], seen)
			return &p, err
		},
		Reuse: func(i int) posting.Posting {
			p := stored[keys[i]]
			p.SeenAt = seen
			return p
		},
		// The error is deliberately not ErrBoardNotFound: the search answered.
		Gone: errDetailGone,
		GoneErr: func(gone, fetch int) error {
			return fmt.Errorf("apple %q: %d of %d posting details are gone (HTTP 404, or redirected to search/home); the details endpoint is not answering", b.Token, gone, fetch)
		},
		FetchErr: func(i int, err error) error {
			return fmt.Errorf("apple %q: posting %s: %w", b.Token, rows[i].jobNumber, err)
		},
		DoneErr: func(err error) error { return fmt.Errorf("apple %q: %w", b.Token, err) },
	}.Run(ctx)
	st.Gone, st.Reused, st.Fetched, st.Refreshed, st.Unanswered, st.Bad = res.Gone, res.Reused, res.Fetched, res.Refreshed, res.Unanswered, res.Bad
	if err != nil {
		return nil, err
	}
	return srcutil.Postings(res.Slots), nil
}

// planDetails is the bounded detail step for the listed rows: which get a
// details request, which are reused from the postings an earlier run stored
// (looked up by the key the row's position builds; the details page is checked
// to name that position), and which new ones are past MaxDetails and wait for a
// later run (deferred: not returned, not stored, so their absence ages
// nothing). Without Options.Stored every row is fetched, and the board is
// bounded by MaxPostings instead.
func (s *source) planDetails(b sources.Board, rows []row, seen time.Time) (srcutil.DetailPlan, []posting.Key, map[posting.Key]posting.Posting, error) {
	stored := map[posting.Key]posting.Posting{}
	if s.opt != nil && s.opt.Stored != nil {
		for _, p := range s.opt.Stored(b) {
			stored[p.Key] = p
		}
	}
	keys := make([]posting.Key, len(rows))
	dr := make([]srcutil.DetailRow, len(rows))
	for i, r := range rows {
		key, err := posting.AppleKey(b.Token, r.position)
		if err != nil {
			return srcutil.DetailPlan{}, nil, nil, fmt.Errorf("apple %q: position %s: %w", b.Token, r.position, err)
		}
		keys[i] = key
		_, ok := stored[key]
		dr[i] = srcutil.DetailRow{ID: r.position, Stored: ok, Unusable: ok && s.opt != nil && srcutil.Marked(s.opt.Unusable, key)}
	}
	limit := MaxPostings
	if s.opt != nil && s.opt.Stored != nil {
		limit = MaxDetails
	}
	pl := srcutil.PlanDetails(dr, srcutil.Day(seen), limit)
	if pl.Deferred > 0 && (s.opt == nil || s.opt.Stored == nil) {
		// Unreachable while the limit is MaxPostings; without the stored
		// postings a deferred position could not be told from a stored one.
		return srcutil.DetailPlan{}, nil, nil, fmt.Errorf("apple %q: %w: %d positions deferred", b.Token, srcutil.ErrTooManyPostings, pl.Deferred)
	}
	return pl, keys, stored, nil
}

// quotePhrase wraps a multi-word term in one pair of double quotes. A term
// the caller already quoted is returned unchanged, so the quotes are not
// doubled. A single word is left alone: quoting it does not narrow Apple's
// search (checked for "CUDA" on 2026-10-27).
func quotePhrase(term string) string {
	term = strings.TrimSpace(term)
	if len(term) >= 2 && term[0] == '"' && term[len(term)-1] == '"' {
		return term
	}
	if strings.Contains(term, " ") {
		return `"` + term + `"`
	}
	return term
}

func pageURL(term string, filters map[string][]string, page int) string {
	q := url.Values{}
	q.Set("search", quotePhrase(term))
	q.Set("sort", "relevance")
	for k, vs := range filters {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	if page > 1 {
		q.Set("page", strconv.Itoa(page))
	}
	return searchURL + "?" + q.Encode()
}

// search reads every page of one term. The first page's count must be exact
// (not "600+") and within the cap. The listing is complete when the distinct
// job numbers reach that count. Apple also repeats a job on the next page and
// counts the repeat (checked on "human factors", 2026-10-28): the per-page
// row slots then cover the count while the distinct job numbers stay short by
// those repeats. When the page is full (pageSize rows), search probes page+1
// to recover shifted tail rows; a short page, empty probe page, or probe page
// with no new rows ends the term and returns the remaining shortfall (at most
// one duplicate per page read). A page that adds nothing before slots cover
// the count, or a shortfall larger than the duplicate allowance, is still a
// layout change.
func (s *source) search(ctx context.Context, term string, filters map[string][]string, limit int) ([]row, int, error) {
	var rows []row
	jobNumbers := map[string]bool{}
	count := -1
	slots := 0
	for page := 1; ; page++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		body, final, err := srcutil.GetBodyTracked(ctx, s.d, pageURL(term, filters, page))
		if err := srcutil.CheckListingRedirect(final, err, siteHost, isSearchPath, ErrShape); err != nil {
			return nil, 0, err
		}
		if count < 0 {
			if count, err = resultCount(body, limit); err != nil {
				return nil, 0, err
			}
		}
		before := len(jobNumbers)
		onPage := map[string]bool{}
		for _, r := range parseRows(body) {
			if onPage[r.jobNumber] {
				continue
			}
			onPage[r.jobNumber] = true
			if jobNumbers[r.jobNumber] {
				continue
			}
			jobNumbers[r.jobNumber] = true
			rows = append(rows, r)
		}
		added := len(jobNumbers) - before
		if page == 1 {
			// A page cannot list more jobs than the search counts.
			if err := srcutil.TotalCoversRows(count, len(jobNumbers)); err != nil {
				return nil, 0, fmt.Errorf("%w: %w", ErrShape, err)
			}
		}
		slots += len(onPage)
		if len(jobNumbers) >= count {
			return rows, 0, nil
		}
		if slots >= count && (len(onPage) < pageSize || added == 0) {
			short := max(0, count-len(jobNumbers))
			if short <= page {
				return rows, short, nil
			}
			return nil, 0, fmt.Errorf("%w: listed %d of %d jobs across %d pages; shortfall exceeds duplicate allowance",
				ErrShape, len(jobNumbers), count, page)
		}
		if len(onPage) == 0 || added == 0 {
			return nil, 0, fmt.Errorf("%w: page %d added no rows with %d of %d read; the listing shifted or changed layout",
				ErrShape, page, len(jobNumbers), count)
		}
		if page > count/pageSize+2 {
			return nil, 0, fmt.Errorf("%w: listing did not end within %d pages", ErrShape, page)
		}
	}
}

// resultCount reads "N Result(s)". "600+" and anything over the cap fail:
// the board cannot list them all.
func resultCount(body []byte, limit int) (int, error) {
	m := countRE.FindSubmatch(body)
	if m == nil {
		return 0, fmt.Errorf("%w: no result count on the search page", ErrShape)
	}
	n, err := strconv.Atoi(strings.ReplaceAll(string(m[1]), ",", ""))
	if err != nil {
		return 0, fmt.Errorf("%w: result count %q", ErrShape, m[1])
	}
	if len(m[2]) > 0 || n > limit {
		return 0, fmt.Errorf("%w: search matches %s%s postings, over the %d limit; quote a phrase or add the location filter",
			srcutil.ErrTooManyPostings, m[1], m[2], limit)
	}
	return n, nil
}

func parseRows(body []byte) []row {
	var out []row
	for _, m := range rowRE.FindAllSubmatch(body, -1) {
		position := string(m[1])
		jobNumber := position
		if len(m[2]) > 0 {
			jobNumber = position + "-" + string(m[2])
		}
		out = append(out, row{position: position, jobNumber: jobNumber, slug: string(m[3])})
	}
	return out
}

// jobsData is the part of a details page's hydration data this source reads.
type jobsData struct {
	PositionID              string   `json:"positionId"`
	JobNumber               string   `json:"jobNumber"`
	PostingTitle            string   `json:"postingTitle"`
	JobSummary              string   `json:"jobSummary"`
	Description             string   `json:"description"`
	Responsibilities        string   `json:"responsibilities"`
	MinimumQualifications   string   `json:"minimumQualifications"`
	PreferredQualifications string   `json:"preferredQualifications"`
	HighJobTitle            string   `json:"highJobTitle"`
	LowJobTitle             string   `json:"lowJobTitle"`
	TeamNames               []string `json:"teamNames"`
	PostDateInGMT           string   `json:"postDateInGMT"`
	HomeOffice              bool     `json:"homeOffice"`
	EmploymentType          string   `json:"employmentType"`
	Locations               []struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		City          string `json:"city"`
		StateProvince string `json:"stateProvince"`
		CountryName   string `json:"countryName"`
		CountryID     string `json:"countryID"`
	} `json:"locations"`
	// PostingFooters has one footer per location, each with that location's
	// pay (2026-10-20: 200688031 lists San Diego and Seattle at $175,000 to
	// $308,500 and Cupertino at $184,700 to $324,800).
	PostingFooters []struct {
		PostLocationID string `json:"postLocationId"`
		Localizations  map[string][]struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		} `json:"localizations"`
	} `json:"postingFooters"`
}

func isSearchPath(u *url.URL) bool {
	return strings.EqualFold(strings.TrimRight(u.EscapedPath(), "/"), "/en-us/search")
}

func detailPathPosition(u *url.URL) (string, bool) {
	m := detailPathRE.FindStringSubmatch(u.EscapedPath())
	if m == nil {
		return "", false
	}
	if m[2] != "" && strings.Trim(m[2], ".") == "" {
		return "", false
	}
	return m[1], true
}

func isGonePath(u *url.URL) bool {
	p := strings.TrimRight(u.EscapedPath(), "/")
	return p == "" ||
		strings.EqualFold(p, "/en-us") ||
		strings.EqualFold(p, "/en-us/search")
}

func (s *source) detail(ctx context.Context, b sources.Board, r row, seen time.Time) (posting.Posting, error) {
	u := site + "/en-us/details/" + r.jobNumber + "/" + r.slug
	body, final, err := srcutil.GetBodyTracked(ctx, s.d, u)
	if err := srcutil.ClassifyDetailRedirect(final, err, srcutil.DetailRedirect{
		Host: siteHost,
		IsExpectedJob: func(dest *url.URL) bool {
			pos, ok := detailPathPosition(dest)
			return ok && pos == r.position
		},
		IsAnyJob: func(dest *url.URL) bool {
			_, ok := detailPathPosition(dest)
			return ok
		},
		IsGone:   isGonePath,
		GoneErr:  errDetailGone,
		ShapeErr: ErrShape,
	}); err != nil {
		return posting.Posting{}, err
	}
	jd, err := decodeJobsData(body)
	if err != nil {
		return posting.Posting{}, err
	}
	if jd.PositionID != r.position {
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: details page is position %q, the search row named %q", ErrShape, jd.PositionID, r.position))
	}
	return jd.posting(b, u, seen)
}

// decodeJobsData reads the JSON string literal passed to JSON.parse, then the
// object it holds. Nothing after the literal is guessed at.
func decodeJobsData(body []byte) (jobsData, error) {
	at := bytes.Index(body, hydrationTag)
	if at < 0 {
		return jobsData{}, fmt.Errorf("%w: no hydration data on the details page", ErrShape)
	}
	dec := json.NewDecoder(bytes.NewReader(body[at+len(hydrationTag):]))
	var lit string
	if err := dec.Decode(&lit); err != nil {
		return jobsData{}, fmt.Errorf("%w: hydration data is not a JSON string: %v", ErrShape, err)
	}
	var doc struct {
		LoaderData struct {
			JobDetails *struct {
				JobsData *jobsData `json:"jobsData"`
			} `json:"jobDetails"`
		} `json:"loaderData"`
	}
	if err := json.Unmarshal([]byte(lit), &doc); err != nil {
		return jobsData{}, fmt.Errorf("%w: hydration data: %v", ErrShape, err)
	}
	if doc.LoaderData.JobDetails == nil || doc.LoaderData.JobDetails.JobsData == nil {
		return jobsData{}, fmt.Errorf("%w: hydration data has no jobDetails.jobsData", ErrShape)
	}
	return *doc.LoaderData.JobDetails.JobsData, nil
}

var positionID = regexp.MustCompile(`^[0-9]{1,15}$`)

func (jd jobsData) posting(b sources.Board, u string, seen time.Time) (posting.Posting, error) {
	if !positionID.MatchString(jd.PositionID) {
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: position id %q", ErrShape, jd.PositionID))
	}
	key, err := posting.AppleKey(b.Token, jd.PositionID)
	if err != nil {
		return posting.Posting{}, srcutil.MarkBadRow(err)
	}
	title := srcutil.Title(jd.PostingTitle)
	if title == "" {
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: empty postingTitle", ErrShape))
	}
	posted, err := srcutil.ParseTime("postDateInGMT", jd.PostDateInGMT)
	if err != nil {
		return posting.Posting{}, srcutil.MarkBadRow(err)
	}
	var locs []string
	for _, l := range jd.Locations {
		parts := []string{}
		// A metro location has a name and no city ("San Francisco Bay Area",
		// California); the name stands in for the city.
		area := firstNonEmpty(strings.TrimSpace(l.City), strings.TrimSpace(l.Name))
		for _, x := range []string{area, l.StateProvince, l.CountryName} {
			if x = strings.TrimSpace(x); x != "" && !slices.Contains(parts, x) {
				parts = append(parts, x)
			}
		}
		if s := strings.Join(parts, ", "); s != "" && !slices.Contains(locs, s) {
			locs = append(locs, s)
		}
	}
	company := b.Company
	if company == "" {
		company = "Apple"
	}
	p := posting.Posting{
		Key:         key,
		ATS:         posting.Apple,
		Company:     company,
		Title:       title,
		Location:    strings.Join(locs, "; "),
		Remote:      jd.HomeOffice,
		URL:         u,
		PostedAt:    posted,
		Description: description(jd),
		SeenAt:      seen,
	}
	if len(jd.TeamNames) > 0 {
		p.Department = strings.TrimSpace(jd.TeamNames[0])
	}
	return p, nil
}

// description is the posting's sections as text. The pay line across every
// location leads (srcutil.SourceText removes it), then Apple's level range
// ("Machine Learning ICT4" to "ICT5"), because seniority decides fit; the
// first location's pay footer, where present, closes it.
func description(jd jobsData) string {
	var parts []string
	if line := jd.payLine(); line != "" {
		parts = append(parts, line)
	}
	if lv := levelLine(jd.LowJobTitle, jd.HighJobTitle); lv != "" {
		parts = append(parts, lv)
	}
	for _, sec := range []struct{ head, body string }{
		{"Summary", jd.JobSummary},
		{"Description", jd.Description},
		{"Responsibilities", jd.Responsibilities},
		{"Minimum Qualifications", jd.MinimumQualifications},
		{"Preferred Qualifications", jd.PreferredQualifications},
	} {
		if t := strings.TrimSpace(sec.body); t != "" {
			parts = append(parts, sec.head+"\n"+t)
		}
	}
	for _, f := range jd.PostingFooters {
		for _, x := range f.Localizations["en_US"] {
			if strings.Contains(x.Name, "Pay") && strings.TrimSpace(x.Content) != "" {
				parts = append(parts, x.Name+"\n"+htmltext.Text(x.Content, srcutil.MaxDescription))
			}
		}
		// Only the first footer's text: the others differ only in the pay,
		// which payLine carries, and adding them would change every stored
		// multi-location posting's board text and so re-triage it.
		break //nolint:staticcheck // SA4004: intentionally take only the first footer's text
	}
	text := html.UnescapeString(strings.Join(parts, "\n\n"))
	if len(text) > srcutil.MaxDescription {
		text = strings.ToValidUTF8(text[:srcutil.MaxDescription], "")
	}
	return text
}

// maxFooters bounds the footers payLine reads; a posting lists a handful of
// locations (at most three in the sample of 2026-10-20).
const maxFooters = 50

// basePayRE is the range sentence in a US Pay & Benefits footer ("The base
// pay range for this role is between $175,000 and $308,500, and ...").
var basePayRE = regexp.MustCompile(`(?i)base pay range for this role is between \$([0-9]{1,3}(?:,[0-9]{3})*(?:\.[0-9]{1,2})?) and \$([0-9]{1,3}(?:,[0-9]{3})*(?:\.[0-9]{1,2})?)( per hour| an hour)?`)

// payLine is the envelope of the base pay ranges in the footers of US
// locations, as one srcutil.PayLine, or "" when none reads. A footer counts
// only when its postLocationId names one of the posting's US locations, since
// "$" alone does not say whose dollars. The sentence states no period unless
// it is hourly, and the line then states none either. Hourly and unstated
// ranges are not merged: such a posting gets no line, and its first footer's
// text still carries the pay.
func (jd jobsData) payLine() string {
	us := map[string]bool{}
	for _, l := range jd.Locations {
		if id := strings.TrimSpace(l.ID); id != "" && l.CountryID == "iso-country-USA" {
			us[id] = true
		}
	}
	var lo, hi *float64
	period := ""
	for i, f := range jd.PostingFooters {
		if i == maxFooters {
			break
		}
		if !us[f.PostLocationID] {
			continue
		}
		for _, x := range f.Localizations["en_US"] {
			if !strings.Contains(x.Name, "Pay") {
				continue
			}
			m := basePayRE.FindStringSubmatch(htmltext.Text(x.Content, srcutil.MaxDescription))
			if m == nil {
				continue
			}
			a, errA := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64)
			b, errB := strconv.ParseFloat(strings.ReplaceAll(m[2], ",", ""), 64)
			if errA != nil || errB != nil || a > b {
				continue
			}
			p := ""
			if m[3] != "" {
				p = "hour"
			}
			switch {
			case lo == nil:
				lo, hi, period = &a, &b, p
			case p != period:
				return ""
			default:
				*lo, *hi = min(*lo, a), max(*hi, b)
			}
		}
	}
	if lo == nil {
		return ""
	}
	return srcutil.PayLine("USD", lo, hi, period)
}

func levelLine(low, high string) string {
	low, high = strings.TrimSpace(low), strings.TrimSpace(high)
	switch {
	case low == "" && high == "":
		return ""
	case low == "" || low == high:
		return "Level: " + firstNonEmpty(high, low)
	case high == "":
		return "Level: " + low
	}
	return "Level: " + low + " to " + high
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
