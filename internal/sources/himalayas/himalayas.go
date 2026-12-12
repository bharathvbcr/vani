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
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	// Token is the one board token: the API is one site.
	Token = "himalayas"
	// Host is the API's one host; the optional API key is sent nowhere else.
	Host          = "himalayas.app"
	site          = "https://" + Host
	apiPathPrefix = "/jobs/api/"
	searchURL     = site + "/jobs/api/search"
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
	// maxAPIKey bounds an optional bearer API key in bytes.
	maxAPIKey = 128
	redacted  = "REDACTED"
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

// approxShortfall is how many rows of an approximate totalCount may be missing
// when a trailing page (page > 1) ends empty: Himalayas documents totalCount as
// approximate, so up to 20% or one page (pageSize) is accepted while severe
// truncation still fails with ErrShape.
func approxShortfall(count int) int { return max(pageSize, count/5) }

var (
	// ErrShape is a response whose layout is not the one this source knows.
	ErrShape = errors.New("himalayas: unexpected search response")
	// ErrBadAPIKey is an API key containing whitespace, control characters,
	// invalid UTF-8, or exceeding maxAPIKey bytes. The value is never echoed.
	ErrBadAPIKey = errors.New("himalayas: the API key is malformed")
)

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

// Stats counts what one List of a board did.
type Stats struct {
	Listed int `json:"listed"`
	// Short is the rows the board's searches counted and did not list, within
	// the allowance that keeps a search (approxShortfall), summed over its searches.
	Short int `json:"short,omitempty"`
}

// Options configure the Himalayas source (NewWith).
type Options struct {
	// APIKey, when set, returns the optional Himalayas bearer token
	// (Authorization: Bearer <key>). Nil or returning "" sends keyless requests.
	APIKey func(ctx context.Context) (string, error)
	// Wait spaces requests (paceEvery); nil is srcutil.Sleep.
	Wait func(ctx context.Context, d time.Duration) error
	// Report, when set, receives a listed board's counts; a board that fails
	// is not reported.
	Report func(sources.Board, Stats)
}

type source struct {
	d    egress.Doer
	opt  Options
	now  func() time.Time
	wait func(ctx context.Context, d time.Duration) error
}

// New returns the keyless Himalayas source, sending requests through d.
func New(d egress.Doer) sources.Source { return NewWith(d, Options{}) }

// NewWith returns the Himalayas source configured with o, sending requests through d.
func NewWith(d egress.Doer, o Options) sources.Source {
	wait := o.Wait
	if wait == nil {
		wait = srcutil.Sleep
	}
	return &source{d: d, opt: o, now: time.Now, wait: wait}
}

func validateAPIKey(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	switch {
	case len(v) > maxAPIKey:
		return "", fmt.Errorf("%w: over %d bytes", ErrBadAPIKey, maxAPIKey)
	case !utf8.ValidString(v):
		return "", fmt.Errorf("%w: not valid UTF-8", ErrBadAPIKey)
	case strings.IndexFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return "", fmt.Errorf("%w: holds whitespace or a control character", ErrBadAPIKey)
	}
	return v, nil
}

type keyDoer struct {
	inner egress.Doer
	key   string
}

func (k *keyDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil || req.URL.Scheme != "https" || req.URL.Host != Host || !strings.HasPrefix(req.URL.Path, apiPathPrefix) {
		return nil, errors.New("himalayas: refusing to send API key to unexpected endpoint")
	}
	clone := req.Clone(ctx)
	clone.Header.Set("Authorization", "Bearer "+k.key)
	resp, err := k.inner.Do(ctx, clone)
	if err != nil {
		return nil, k.scrub(err)
	}
	if resp != nil && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Header.Del("Location")
	}
	return resp, nil
}

func (k *keyDoer) scrub(err error) error {
	if err == nil || k == nil || k.key == "" {
		return err
	}
	msg := k.scrubString(err.Error())
	if msg == err.Error() {
		return err
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return &url.Error{Op: ue.Op, URL: k.scrubString(ue.URL), Err: k.scrub(ue.Err)}
	}
	return errors.New(msg)
}

func (k *keyDoer) scrubString(s string) string {
	for _, needle := range []string{k.key, url.QueryEscape(k.key), url.PathEscape(k.key)} {
		if needle != "" {
			s = strings.ReplaceAll(s, needle, redacted)
		}
	}
	return s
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
	doer := s.d
	var kd *keyDoer
	if s.opt.APIKey != nil {
		raw, err := s.opt.APIKey(ctx)
		if err != nil {
			return nil, fmt.Errorf("himalayas %q: reading API key: %w", b.Token, err)
		}
		key, err := validateAPIKey(raw)
		if err != nil {
			return nil, fmt.Errorf("himalayas %q: %w", b.Token, err)
		}
		if key != "" {
			kd = &keyDoer{inner: s.d, key: key}
			doer = kd
		}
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
			return nil, kd.scrub(fmt.Errorf("himalayas %q: search %q: %w", b.Token, term, err))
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
				if ferr := rows.Bad(err); ferr != nil {
					return nil, fmt.Errorf("himalayas %q: search %q: job %q: %w", b.Token, term, j.GUID, ferr)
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
		s.opt.Report(b, Stats{Listed: len(out), Short: short})
	}
	return out, nil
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

// search pages one term to its approximate total. A total over limit fails
// before any further page; terms that overlap are judged on their union by
// List. Page 1's totalCount is a floor on the walk (target = max(want, total)),
// so a later page with a lower totalCount cannot truncate the listing while a
// higher totalCount still extends it. Because Himalayas documents totalCount as
// approximate, an empty trailing page (page > 1, len(jobs) == 0) within
// approxShortfall of target ends the walk cleanly and reports the missed count;
// a non-empty repeating page or a severely truncated listing still fails with
// ErrShape.
func (s *source) search(ctx context.Context, d egress.Doer, pace *srcutil.Pacer, term string, filters map[string][]string, limit int) ([]srcutil.DecodedRow[job], int, error) {
	var out []srcutil.DecodedRow[job]
	ids := map[string]bool{}
	want := 0 // what page 1 promised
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
		if page == 1 {
			want = total
		}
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
		if page == 1 {
			// A page cannot list more jobs than the search matches.
			if err := srcutil.TotalCoversRows(total, len(out)); err != nil {
				return nil, 0, fmt.Errorf("%w: %w", ErrShape, err)
			}
		}
		target := max(want, total)
		if len(out) >= target {
			return out, 0, nil
		}
		if page > 1 && len(resp.Jobs) == 0 && target-len(out) <= approxShortfall(target) {
			return out, target - len(out), nil
		}
		if added == 0 {
			return nil, 0, fmt.Errorf("%w: page %d added nothing with %d of %d read", ErrShape, page, len(out), target)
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
