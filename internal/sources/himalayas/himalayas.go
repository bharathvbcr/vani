// Package himalayas lists postings from Himalayas' public remote-jobs search
// API, GET https://himalayas.app/jobs/api/search (documented at
// https://himalayas.app/docs/remote-jobs-api, read 2026-11-17). Himalayas is a
// job board, not an employer's ATS: one search lists many employers, so each
// posting's company is its row's own, and a row that names none is a bad row
// rather than one filed under the board's name.
//
// Terms, from the same page: the API is free to use without a key; a client
// shows Himalayas as the source and links back to himalayas.app; apply
// actions go to the row's applicationLink; the jobs are not passed on to other
// job boards, aggregators, Google Jobs or LinkedIn Jobs. Vani keeps the job's
// himalayas.app page as the posting URL and applicationLink as the apply URL,
// and republishes nothing. robots.txt (2026-11-17) disallows only /apply and
// paged HTML listings, not /jobs/api. The data refreshes once a day, so a
// daily run reads it as often as it changes.
//
// Search serves 20 rows a page, pages numbered from 1, with a totalCount; it
// has no cursor. Every row carries the full description, so there is no
// detail request. A board needs at least one search term (the unsearched feed
// is the whole remote market), and a board whose terms together match more
// than MaxPostings fails rather than being truncated: a truncated listing
// would let the reconciler age out the postings it did not reach. The
// country, seniority and employment_type filters narrow a term.
package himalayas

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	// Token is the one board token: the API is one site.
	Token = "himalayas"
	// Host is Himalayas' API host.
	Host      = "himalayas.app"
	site      = "https://" + Host
	apiPrefix = "/jobs/api/"
	searchURL = site + "/jobs/api/search"
	// MaxPostings is the default board limit when Board.MaxPostings is zero,
	// the union of its terms. At 20 rows a page it is 50 requests a term; a
	// board may raise or lower it up to sources.MaxPostingsCeiling.
	MaxPostings = 1000
	// pageSize is the rows search serves a page; the API does not take a
	// limit on search (its own note, 2026-11-17).
	pageSize = 20
	// worldwide is the location of a row with no location restrictions,
	// which the docs define as open worldwide.
	worldwide = "Worldwide"
	// paceEvery spaces Himalayas search requests below its ~35 req/min burst
	// limit observed live (2026-11-24: 38 calls at 1/s hit HTTP 429 Retry-After 36s).
	paceEvery  = 2 * time.Second
	paceBudget = 45 * time.Minute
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

var (
	// ErrShape is a response whose layout is not the one this source knows.
	ErrShape = errors.New("himalayas: unexpected search response")
	// ErrBadCredentials is a malformed Himalayas API key (whitespace, control
	// characters, invalid UTF-8, or over 128 bytes). The value is never echoed.
	ErrBadCredentials = errors.New("himalayas: the API key is malformed")
	// ErrAuth is Himalayas refusing the configured bearer token (HTTP 401/403).
	ErrAuth = errors.New("himalayas: API key rejected")
)

// Stats counts what one Himalayas List did, for Options.Report.
type Stats struct {
	Listed int `json:"listed"`
	// Short is the rows the board's searches counted and did not list, within
	// the allowance that keeps a search (ApproxShortfall), summed over its
	// searches.
	Short         int  `json:"short,omitempty"`
	Authenticated bool `json:"authenticated,omitempty"`
}

// Options configure the Himalayas source (NewWith).
type Options struct {
	// Credentials optionally returns the owner's Himalayas API bearer token.
	// Returning ("", nil) runs keyless (shared quota).
	Credentials func(ctx context.Context) (apiKey string, err error)
	// Report, when set, receives a listed board's counts; a board that fails
	// is not reported.
	Report func(sources.Board, Stats)
	// Wait overrides srcutil.Sleep for tests.
	Wait func(ctx context.Context, d time.Duration) error
}

// slug is one path segment of a job page: lower-case letters and digits,
// with '-' and '_' inside (never first or last), at most 300 characters. A
// guid on 2026-11-17 held only '-'; a 2026-12-06 read held a job slug with '_'
// ("...-scientist_remote-work"), which this rule refused until then. '.', '/',
// '%', ':' and upper case stay out: no path traversal, no encoded separator,
// and ':' is what separates a key's parts. posting.build lower-cases and
// keeps '_' as is, so a '_' slug and its '-' twin are two keys and every slug
// the old rule accepted keeps its key.
const slug = `[a-z0-9](?:[a-z0-9_-]{0,298}[a-z0-9])?`

// guidRE is a job's page, the guid every row carries.
var guidRE = regexp.MustCompile(`^https://himalayas\.app/companies/(` + slug + `)/jobs/(` + slug + `)$`)

type source struct {
	d    egress.Doer
	opt  Options
	now  func() time.Time
	wait func(ctx context.Context, d time.Duration) error
}

// New returns the Himalayas source, sending keyless requests through d.
func New(d egress.Doer) sources.Source { return NewWith(d, Options{}) }

// NewWith returns the Himalayas source configured with o, sending requests through d.
func NewWith(d egress.Doer, o Options) sources.Source {
	wait := o.Wait
	if wait == nil {
		wait = srcutil.Sleep
	}
	return &source{d: d, opt: o, now: time.Now, wait: wait}
}

func (*source) ATS() posting.ATS { return posting.Himalayas }

type response struct {
	TotalCount *int                      `json:"totalCount"`
	Jobs       srcutil.DecodedSlice[job] `json:"jobs"`
}

type job struct {
	Title                string   `json:"title"`
	CompanyName          string   `json:"companyName"`
	CompanySlug          string   `json:"companySlug"`
	EmploymentType       string   `json:"employmentType"`
	MinSalary            *float64 `json:"minSalary"`
	MaxSalary            *float64 `json:"maxSalary"`
	SalaryPeriod         string   `json:"salaryPeriod"`
	Currency             string   `json:"currency"`
	Seniority            []string `json:"seniority"`
	LocationRestrictions []string `json:"locationRestrictions"`
	ParentCategories     []string `json:"parentCategories"`
	PubDate              *int64   `json:"pubDate"`
	ExpiryDate           *int64   `json:"expiryDate"`
	Description          string   `json:"description"`
	ApplicationLink      string   `json:"applicationLink"`
	GUID                 string   `json:"guid"`
}

func (s *source) List(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := srcutil.CheckBoard(b, posting.Himalayas); err != nil {
		return nil, err
	}
	if b.Token != Token {
		return nil, fmt.Errorf("himalayas: board token %q is not %q", b.Token, Token)
	}
	terms := b.SearchTerms()
	if len(terms) == 0 {
		return nil, fmt.Errorf("himalayas %q: the board needs at least one search", b.Token)
	}
	if err := checkFilters(b.Filters); err != nil {
		return nil, fmt.Errorf("himalayas %q: %w", b.Token, err)
	}
	limit, err := capFor(b)
	if err != nil {
		return nil, fmt.Errorf("himalayas %q: %w", b.Token, err)
	}
	doer, sec, authed, err := s.requestDoer(ctx)
	if err != nil {
		return nil, fmt.Errorf("himalayas %q: %w", b.Token, err)
	}
	seen := s.now()
	pace := &srcutil.Pacer{Every: paceEvery, Budget: paceBudget, Sleep: s.wait}
	var out []posting.Posting
	keys := map[posting.Key]bool{}
	short := 0
	rows := srcutil.NewRows(ctx, b, 0)
	for _, term := range terms {
		jobs, missed, err := s.search(ctx, doer, pace, term, b.Filters, limit)
		if err != nil {
			return nil, sec.Scrub(fmt.Errorf("himalayas %q: search %q: %w", b.Token, term, explainErr(err, authed)))
		}
		short += missed
		rows.Add(len(jobs))
		for _, r := range jobs {
			if r.Err != nil {
				if ferr := rows.Bad(r.Err); ferr != nil {
					return nil, fmt.Errorf("himalayas %q: search %q: %w", b.Token, term, ferr)
				}
				continue
			}
			j := r.Value
			p, keep, err := j.posting(b, seen)
			if err != nil {
				if ferr := rows.Bad(sec.Scrub(err)); ferr != nil {
					return nil, sec.Scrub(fmt.Errorf("himalayas %q: search %q: job %q: %w", b.Token, term, j.GUID, ferr))
				}
				continue
			}
			if keep && !keys[p.Key] {
				keys[p.Key] = true
				out = append(out, p)
			}
		}
		if len(out) > limit {
			return nil, fmt.Errorf("himalayas %q: %w: the board's searches together list more than %d postings; narrow them",
				b.Token, srcutil.ErrTooManyPostings, limit)
		}
	}
	if err := rows.Done(); err != nil {
		return nil, fmt.Errorf("himalayas %q: %w", b.Token, err)
	}
	if s.opt.Report != nil {
		s.opt.Report(b, Stats{Listed: len(out), Short: short, Authenticated: authed})
	}
	return out, nil
}

// AuthDoer returns the egress.Doer for a Himalayas API call: wrapped in
// srcutil.KeyDoer with Authorization: Bearer <key> scoped to Host and
// /jobs/api/ when credentials returns a non-empty token, else inner directly.
// Returned secrets should be used to scrub errors with sec.Scrub.
func AuthDoer(ctx context.Context, inner egress.Doer, credentials func(context.Context) (string, error)) (egress.Doer, srcutil.Secrets, bool, error) {
	if credentials == nil {
		return inner, srcutil.Secrets{}, false, nil
	}
	raw, err := credentials(ctx)
	if err != nil {
		return nil, srcutil.Secrets{}, false, fmt.Errorf("reading the API key: %w", err)
	}
	key, err := srcutil.CheckCredential("API key", raw)
	if err != nil {
		return nil, srcutil.Secrets{}, false, fmt.Errorf("%w: %v", ErrBadCredentials, err)
	}
	if key == "" {
		return inner, srcutil.Secrets{}, false, nil
	}
	sec := srcutil.NewSecrets(key)
	kd := srcutil.NewKeyDoer(srcutil.KeyDoerConfig{
		Inner:      inner,
		Name:       "himalayas",
		Host:       Host,
		PathPrefix: apiPrefix,
		Secrets:    sec,
		Apply: func(r *http.Request) error {
			if r.Header.Get("Authorization") != "" {
				return errors.New("himalayas: request already carries an Authorization header")
			}
			r.Header.Set("Authorization", "Bearer "+key)
			return nil
		},
	})
	return kd, sec, true, nil
}

// ExplainErr enriches auth failures (HTTP 401/403) and keyless HTTP 429s with
// actionable guidance while preserving error chains (including
// *srcutil.RateLimitedError and ErrAuth).
func ExplainErr(err error, authed bool) error {
	if err == nil {
		return nil
	}
	var se *egress.StatusError
	if authed && errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden) {
		return fmt.Errorf("%w (HTTP %d): check VANI_HIMALAYAS_API_KEY or login Keychain item \"himalayas-api-key\"", ErrAuth, se.Code)
	}
	if !authed && errors.Is(err, srcutil.ErrRateLimited) {
		return fmt.Errorf("keyless quota exhausted (HTTP 429); configure VANI_HIMALAYAS_API_KEY or login Keychain item \"himalayas-api-key\" for 60 req/min (10,000/day): %w", err)
	}
	return err
}

// requestDoer returns the egress.Doer for this List: wrapped in srcutil.KeyDoer
// with Authorization: Bearer <key> when a key is configured, else s.d directly.
func (s *source) requestDoer(ctx context.Context) (egress.Doer, srcutil.Secrets, bool, error) {
	return AuthDoer(ctx, s.d, s.opt.Credentials)
}

// explainErr enriches auth failures and keyless HTTP 429s with actionable
// guidance while preserving error chains (including *srcutil.RateLimitedError).
func explainErr(err error, authed bool) error {
	return ExplainErr(err, authed)
}

// checkFilters is sources.CheckFilters plus the one-value rule: the API reads
// one value of each filter, so a second would be dropped, not added.
func checkFilters(f map[string][]string) error {
	if err := sources.CheckFilters(posting.Himalayas, f); err != nil {
		return err
	}
	for k, vs := range f {
		if len(vs) != 1 || strings.TrimSpace(vs[0]) == "" {
			return fmt.Errorf("filter %q takes exactly one value; the API does not combine values", k)
		}
	}
	return nil
}

func pageURL(term string, filters map[string][]string, page int) string {
	q := url.Values{}
	q.Set("q", term)
	q.Set("page", strconv.Itoa(page))
	for k, vs := range filters {
		q.Set(k, strings.TrimSpace(vs[0]))
	}
	return searchURL + "?" + q.Encode()
}

// search pages one term to its approximate total using srcutil.ApproxPager.
// A total over limit fails before any further page; terms that overlap are
// judged on their union by List. Page 1's totalCount is a floor on the walk,
// and zero-growth or empty final pages within ApproxShortfall finish cleanly
// without triggering ErrShape, returning the tolerated shortfall count.
func (s *source) search(ctx context.Context, d egress.Doer, pace *srcutil.Pacer, term string, filters map[string][]string, limit int) ([]srcutil.DecodedRow[job], int, error) {
	var out []srcutil.DecodedRow[job]
	ids := map[string]bool{}
	pager := srcutil.ApproxPager{Limit: limit}
	maxPages := limit/pageSize + 2
	for page := 1; page <= maxPages; page++ {
		if err := pace.Wait(ctx); err != nil {
			return nil, 0, err
		}
		var resp response
		if err := srcutil.GetJSON(ctx, d, pageURL(term, filters, page), &resp); err != nil {
			return nil, 0, err
		}
		if resp.TotalCount == nil || *resp.TotalCount < 0 || resp.Jobs == nil {
			return nil, 0, fmt.Errorf("%w: page %d has no totalCount or jobs list", ErrShape, page)
		}
		total := *resp.TotalCount
		if total > limit {
			return nil, 0, fmt.Errorf("%w: search matches %d postings, over the %d limit; use a narrower term or the country, seniority and employment_type filters",
				srcutil.ErrTooManyPostings, total, limit)
		}
		added := 0
		for _, j := range resp.Jobs {
			if j.Err == nil {
				guid := strings.TrimSpace(j.Value.GUID)
				if guidRE.MatchString(guid) {
					if ids[guid] {
						continue // paging shifted under a changing listing
					}
					ids[guid] = true
				}
			}
			out = append(out, j)
			added++
		}
		dec, err := pager.Step(srcutil.PageStep{
			Page:    page,
			Total:   total,
			RawRows: len(resp.Jobs),
			Added:   added,
		})
		if err != nil {
			if errors.Is(err, srcutil.ErrTooManyPostings) {
				return nil, 0, fmt.Errorf("%w; use a narrower term or the country, seniority and employment_type filters", err)
			}
			return nil, 0, fmt.Errorf("%w: %w", ErrShape, err)
		}
		if dec == srcutil.PageDone {
			return out, pager.Tolerated(), nil
		}
	}
	return nil, 0, fmt.Errorf("%w: listing did not end within %d pages", ErrShape, maxPages)
}

// posting is the row as a posting. keep is false for a row whose expiryDate
// has passed: Himalayas has closed it, so it is absent like any closed job.
func (j job) posting(b sources.Board, seen time.Time) (posting.Posting, bool, error) {
	guid := strings.TrimSpace(j.GUID)
	m := guidRE.FindStringSubmatch(guid)
	if m == nil {
		return posting.Posting{}, false, fmt.Errorf("%w: guid %q is not a himalayas.app job page", ErrShape, guid)
	}
	if cs := strings.TrimSpace(j.CompanySlug); cs != "" && cs != m[1] {
		return posting.Posting{}, false, fmt.Errorf("%w: companySlug %q is not the guid's %q", ErrShape, cs, m[1])
	}
	key, err := posting.HimalayasKey(b.Token, m[1], m[2])
	if err != nil {
		return posting.Posting{}, false, err
	}
	if !strings.HasPrefix(string(key), b.KeyPrefix()) {
		return posting.Posting{}, false, fmt.Errorf("key %q is outside %q", key, b.KeyPrefix())
	}
	title := srcutil.Title(j.Title)
	if title == "" {
		return posting.Posting{}, false, fmt.Errorf("%w: empty title", ErrShape)
	}
	company := strings.Join(strings.Fields(j.CompanyName), " ")
	if company == "" {
		return posting.Posting{}, false, fmt.Errorf("%w: empty companyName", ErrShape)
	}
	if j.ExpiryDate != nil && *j.ExpiryDate > 0 && time.Unix(*j.ExpiryDate, 0).Before(seen) {
		return posting.Posting{}, false, nil
	}
	apply := strings.TrimSpace(j.ApplicationLink)
	if err := srcutil.CheckURL("applicationLink", apply); err != nil {
		return posting.Posting{}, false, err
	}
	if apply == "" {
		// The terms send applicants through Himalayas; its job page does.
		apply = guid
	}
	var posted time.Time
	if j.PubDate != nil && *j.PubDate > 0 {
		posted = time.Unix(*j.PubDate, 0).UTC()
	}
	return posting.Posting{
		Key:         key,
		ATS:         posting.Himalayas,
		Company:     company,
		Title:       title,
		Location:    j.where(),
		Remote:      true,
		Department:  srcutil.JoinDistinct(", ", j.ParentCategories...),
		URL:         guid,
		ApplyURL:    apply,
		PostedAt:    posted,
		Description: j.description(),
		SeenAt:      seen,
	}, true, nil
}

// where is the countries a remote hire may live in, or worldwide for a row
// that restricts none.
func (j job) where() string {
	if loc := srcutil.JoinDistinct("; ", j.LocationRestrictions...); loc != "" {
		return loc
	}
	return worldwide
}

// description is the row's text, led by a pay line when it names a usable
// range and a role line of its employment type and seniority. Every Himalayas
// job is remote, which the role line says too.
func (j job) description() string {
	flags := append([]string{srcutil.EmploymentType(j.EmploymentType)}, j.Seniority...)
	flags = append(flags, "remote")
	lead, room := srcutil.Lead(srcutil.PayLine(j.Currency, j.MinSalary, j.MaxSalary, j.SalaryPeriod), srcutil.RoleLine(flags...))
	return lead + srcutil.Sections(room, srcutil.Section{HTML: j.Description})
}
