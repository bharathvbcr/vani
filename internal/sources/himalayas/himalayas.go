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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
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
	Host      = "himalayas.app"
	site      = "https://" + Host
	apiPath   = "/jobs/api/"
	searchURL = site + apiPath + "search"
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
	// maxCredential bounds an API key in bytes.
	maxCredential = 128
	// redacted replaces the API key in error text.
	redacted = "REDACTED"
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

// shortfall is how many rows of a counted query may be missing when the API's
// last page ends empty (jobs closed mid-walk): a hundredth, at least one.
func shortfall(count int) int { return max(1, count/100) }

var (
	// ErrShape is a response whose layout is not the one this source knows.
	ErrShape = errors.New("himalayas: unexpected search response")
	// ErrBadCredentials is an API key that cannot be one: whitespace or a
	// control character inside, invalid UTF-8, or over 128 bytes. The value is
	// never echoed.
	ErrBadCredentials = errors.New("himalayas: the api key is malformed")
	// ErrRedirected is an answer from an address other than the API path asked:
	// a redirect the transport followed. The key went to no other host.
	ErrRedirected = errors.New("himalayas: the API answered from another address (a redirect was followed); the answer is refused")
)

// Stats is one board listing's counts, for Options.Report.
type Stats struct {
	// Listed is the distinct postings the listing produced.
	Listed int `json:"listed"`
	// Requests is the HTTP search requests sent.
	Requests int `json:"requests"`
	// Matched is the sum of each search's totalCount on its first page.
	Matched int `json:"matched"`
	// Short is the rows short of a search's approximate totalCount that were
	// accepted when paging reached the end, summed over its searches.
	Short int `json:"short,omitempty"`
	// Windowed is always true for Himalayas: search counts are approximate and
	// search results shift between runs, so absent postings are held under the
	// window rule.
	Windowed bool `json:"windowed,omitempty"`
}

// Options configure the Himalayas source (NewWith).
type Options struct {
	// Credentials returns the optional Himalayas API key, called once per List
	// before any request. Nil, or an empty key with nil error, sends keyless
	// requests.
	Credentials func(ctx context.Context) (string, error)
	// Report, when set, receives a listed board's counts; a board that fails
	// is not reported.
	Report func(sources.Board, Stats)
	// Wait spaces requests; nil is srcutil.Sleep. For tests.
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

// NewWith returns the Himalayas source configured by o, sending requests through d.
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
	if s.d == nil {
		return nil, errors.New("himalayas: no http doer configured")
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
	key, err := s.credentials(ctx)
	if err != nil {
		return nil, fmt.Errorf("himalayas %q: %w", b.Token, err)
	}
	sec := newSecrets(key)
	doer := s.d
	if key != "" {
		doer = &keyDoer{inner: s.d, key: key, sec: sec}
	}
	st := Stats{Windowed: true}
	seen := s.now()
	pace := &srcutil.Pacer{Every: paceEvery, Budget: paceBudget, Sleep: s.wait}
	var out []posting.Posting
	keys := map[posting.Key]bool{}
	rows := srcutil.NewRows(ctx, b, 0)
	for _, term := range terms {
		jobs, missed, err := s.search(ctx, doer, pace, term, b.Filters, limit, &st)
		if err != nil {
			return nil, sec.scrub(fmt.Errorf("himalayas %q: search %q: %w", b.Token, term, err))
		}
		st.Short += missed
		rows.Add(len(jobs))
		for _, r := range jobs {
			if r.Err != nil {
				if ferr := rows.Bad(sec.scrub(r.Err)); ferr != nil {
					return nil, sec.scrub(fmt.Errorf("himalayas %q: search %q: %w", b.Token, term, ferr))
				}
				continue
			}
			j := r.Value
			p, keep, err := j.posting(b, seen)
			if err != nil {
				if ferr := rows.Bad(sec.scrub(err)); ferr != nil {
					return nil, sec.scrub(fmt.Errorf("himalayas %q: search %q: job %q: %w", b.Token, term, j.GUID, ferr))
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
		return nil, sec.scrub(fmt.Errorf("himalayas %q: %w", b.Token, err))
	}
	st.Listed = len(out)
	if s.opt.Report != nil {
		s.opt.Report(b, st)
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

// search pages one term to its approximate totalCount. A total over limit fails
// before any further page; terms that overlap are judged on their union by List.
// Page 1's totalCount is a floor on the walk (target = max(want, total)), so a
// later page with a lower totalCount cannot truncate the listing while a higher
// totalCount still extends it: rows shifted onto a page already read are
// dropped as repeats once their GUID validates. Because totalCount is
// approximate, a trailing page that returns zero rows or adds zero new postings
// within shortfall(target) ends the walk cleanly and returns the tolerated
// shortfall; adding nothing further from target is ErrShape.
func (s *source) search(ctx context.Context, d egress.Doer, pace *srcutil.Pacer, term string, filters map[string][]string, limit int, st *Stats) ([]srcutil.DecodedRow[job], int, error) {
	var out []srcutil.DecodedRow[job]
	ids := map[string]bool{}
	want := 0 // what page 1 promised
	maxPages := limit/pageSize + 2
	for page := 1; page <= maxPages; page++ {
		if err := pace.Wait(ctx); err != nil {
			return nil, 0, err
		}
		st.Requests++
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
			st.Matched += total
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
		if (len(resp.Jobs) == 0 || added == 0) && target-len(out) <= shortfall(target) {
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

// credentials reads and validates the optional Himalayas API key.
// An unset callback or empty string means keyless access ("", nil).
func (s *source) credentials(ctx context.Context) (string, error) {
	if s.opt.Credentials == nil {
		return "", nil
	}
	raw, err := s.opt.Credentials(ctx)
	if err != nil {
		return "", fmt.Errorf("reading the api key: %w", err)
	}
	return credential(raw)
}

func credential(v string) (string, error) {
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return "", nil
	case len(v) > maxCredential:
		return "", fmt.Errorf("%w: the api key is over %d bytes", ErrBadCredentials, maxCredential)
	case !utf8.ValidString(v):
		return "", fmt.Errorf("%w: the api key is not valid UTF-8", ErrBadCredentials)
	case strings.IndexFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return "", fmt.Errorf("%w: the api key holds whitespace or a control character", ErrBadCredentials)
	}
	return v, nil
}

// keyDoer adds Authorization: Bearer to requests targeting
// https://himalayas.app/jobs/api/ and scrubs the key from all errors.
type keyDoer struct {
	inner egress.Doer
	key   string
	sec   secrets
}

func (k *keyDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("himalayas: nil request")
	}
	u := req.URL
	if u.Scheme != "https" || u.Host != Host || u.User != nil || !strings.HasPrefix(u.Path, apiPath) {
		return nil, fmt.Errorf("himalayas: refusing to send the api key to %s", u.Redacted())
	}
	r := req.Clone(ctx)
	r.Header.Set("Authorization", "Bearer "+k.key)
	r.Header.Set("Referer", site+"/")
	resp, err := k.inner.Do(ctx, r)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		return nil, k.sec.scrub(err)
	}
	if resp == nil {
		return nil, nil
	}
	if fin := resp.Request; fin != nil && fin.URL != nil && (fin.URL.Scheme != "https" || fin.URL.Host != Host || !strings.HasPrefix(fin.URL.Path, apiPath)) {
		if resp.Body != nil {
			_, _ = io.CopyN(io.Discard, resp.Body, 64<<10)
			resp.Body.Close()
		}
		return nil, ErrRedirected
	}
	resp.Request = req
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if resp.Body != nil {
			resp.Body = &scrubBody{rc: resp.Body, sec: k.sec}
		}
		return resp, nil
	}
	resp.Header.Del("Location")
	resp.Header.Del("Content-Location")
	return resp, nil
}

type scrubBody struct {
	rc  io.ReadCloser
	sec secrets
}

func (b *scrubBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if err != nil && err != io.EOF {
		err = b.sec.scrub(err)
	}
	return n, err
}

func (b *scrubBody) Close() error { return b.sec.scrub(b.rc.Close()) }

type secrets struct {
	forms []string
}

var pctRE = regexp.MustCompile(`%[0-9A-F]{2}`)

func newSecrets(vals ...string) secrets {
	set := map[string]bool{}
	var s secrets
	for _, v := range vals {
		if v == "" {
			continue
		}
		q := strconv.Quote(v)
		js, _ := json.Marshal(v)
		for _, f := range []string{
			v,
			url.QueryEscape(v), url.PathEscape(v),
			pctRE.ReplaceAllStringFunc(url.QueryEscape(v), strings.ToLower),
			pctRE.ReplaceAllStringFunc(url.PathEscape(v), strings.ToLower),
			q[1 : len(q)-1], string(js[1 : len(js)-1]),
		} {
			if f != "" && !set[f] {
				set[f] = true
				s.forms = append(s.forms, f)
			}
		}
	}
	slices.SortFunc(s.forms, func(a, b string) int { return len(b) - len(a) })
	return s
}

func (s secrets) in(str string) bool {
	for _, f := range s.forms {
		if strings.Contains(str, f) {
			return true
		}
	}
	return false
}

func (s secrets) clean(str string) string {
	for _, f := range s.forms {
		str = strings.ReplaceAll(str, f, redacted)
	}
	return str
}

func (s secrets) scrub(err error) error {
	if err == nil || len(s.forms) == 0 || !s.in(err.Error()) {
		return err
	}
	if ue, ok := err.(*url.Error); ok {
		out := &url.Error{Op: s.clean(ue.Op), URL: s.clean(ue.URL), Err: s.scrub(ue.Err)}
		if !s.in(out.Error()) {
			return out
		}
	}
	return &scrubbedError{msg: s.clean(err.Error()), orig: err, sec: s}
}

type scrubbedError struct {
	msg  string
	orig error
	sec  secrets
}

func (e *scrubbedError) Error() string { return e.msg }

func (e *scrubbedError) Unwrap() []error {
	var inner []error
	switch u := e.orig.(type) {
	case interface{ Unwrap() error }:
		if w := u.Unwrap(); w != nil {
			inner = []error{w}
		}
	case interface{ Unwrap() []error }:
		inner = u.Unwrap()
	}
	out := make([]error, 0, len(inner))
	for _, w := range inner {
		if w != nil {
			out = append(out, e.sec.scrub(w))
		}
	}
	return out
}

func (e *scrubbedError) Is(target error) bool { return errors.Is(e.orig, target) }

func (e *scrubbedError) Timeout() bool { return timedOut(e.orig, 0) }

func timedOut(err error, depth int) bool {
	if err == nil || depth > 32 {
		return false
	}
	if t, ok := err.(interface{ Timeout() bool }); ok && t.Timeout() {
		return true
	}
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		return timedOut(u.Unwrap(), depth+1)
	case interface{ Unwrap() []error }:
		for _, c := range u.Unwrap() {
			if timedOut(c, depth+1) {
				return true
			}
		}
	}
	return false
}
