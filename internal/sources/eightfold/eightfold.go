// Package eightfold lists postings from an Eightfold careers site, the
// system behind apply.careers.microsoft.com, careers.qualcomm.com and
// explore.jobs.netflix.net. A site answers one of two APIs and refuses the
// other with 403: Microsoft and Qualcomm answer v2 with "Not authorized for
// PCSX", Netflix answers pcsx with "PCSX is not enabled for this user."
// (verified 2026-10-22).
//
// PCSX (Microsoft, Qualcomm), tried first:
//
//	GET https://{host}/api/pcsx/search?domain={domain}&query={term}&start={n}&num=10
//	GET https://{host}/api/pcsx/position_details?position_id={id}&domain={domain}&hl=en
//
// v2 (Netflix, Millennium), used when the first pcsx search of a board answers
// 403, or when the host's robots.txt disallows pcsx:
//
//	GET https://{host}/api/apply/v2/jobs?domain={domain}&query={term}&start={n}&num=10
//	GET https://{host}/api/apply/v2/jobs/{id}?domain={domain}
//
// The board token is the company's domain and Host its careers site. The
// robots.txt of Microsoft, Qualcomm, Netflix and Millennium Allow both APIs
// (read 2026-10-28), but the host's own robots.txt is read first anyway, once
// per board and before any API request, and a request is sent only to an API
// whose paths it permits: /api/pcsx/search and /api/pcsx/position_details for
// pcsx, /api/apply/v2/jobs and /api/apply/v2/jobs/ for v2. A host that
// disallows pcsx is read through v2 without a pcsx request; one that disallows
// both, or whose robots.txt cannot be read, fails the board with nothing
// requested. Search results carry no description (v2 rows have an empty
// job_description), so each posting costs a details request; a term over the
// board cap fails the board rather than being truncated.
//
// A board is read through one API end to end: ids of the two are never mixed,
// and a 403 after the first pcsx search answered is an outage, not a reason to
// switch. A v2 attempt that also fails reports both errors.
package eightfold

import (
	"context"
	"encoding/json"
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
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	// MaxPostings bounds the positions one board's searches may list in a run:
	// a search page is 10 of them, so it is also the bound on the search pages
	// (maxPages). The search is paged by start offset to its count, and a
	// listing that cannot reach the count fails the board (search). It was 200
	// when each position cost a detail request every run; stored positions are
	// reused now, and the detail requests are bounded by MaxDetails instead.
	MaxPostings = 500
	// MaxDetails bounds the detail requests of one board in a run: new
	// positions first, then stored ones whose re-read is due. New positions
	// past it are deferred to a later run (Stats.Deferred); they are not
	// stored, so their absence ages nothing. Deferral needs the stored
	// postings (Options.Stored): without them a board of more than MaxDetails
	// positions fails, as it cannot tell a deferred position from a stored one.
	MaxDetails = 100
	// pageSize is what the search returns at most per request (asking for
	// 100 still returned 10 on 2026-10-19; v2 on 2026-10-22).
	pageSize = 10
	maxPages = MaxPostings/pageSize + 2

	// A v2 search page is 22 KB and a detail 8 KB for Netflix, most of the page
	// branding this source ignores: a few MiB bounds either far more tightly
	// than srcutil's 64 MiB default.
	v2SearchMaxBody = 4 << 20
	v2DetailMaxBody = 2 << 20

	// pcsxRoot and v2Root are the robots.txt prefixes each API's requests fall
	// under; v2Path is the v2 search path.
	pcsxRoot = "/api/pcsx/"
	v2Root   = "/api/apply/v2/"
	v2Path   = v2Root + "jobs"

	// paceEvery spaces a board's requests. Neither Microsoft's nor
	// Qualcomm's robots.txt sets a Crawl-delay (2026-10-20); Qualcomm's
	// search answered 429 with no Retry-After after a burst of about ten
	// unspaced requests, while its details and every Microsoft request
	// answered. The rate it tolerates was not measured: 2 s is a guess that
	// keeps a full board (maxPages search pages and MaxDetails details, 152
	// requests) to 5 min of waiting. It sits above egress's one-second per-host floor, so
	// the two never add: a paced wait already spans that interval.
	paceEvery = 2 * time.Second
	// paceBudget bounds a board's waiting, as page.BoardTimeout bounds a
	// careers page: 450 requests at paceEvery, twice a full board.
	paceBudget = 15 * time.Minute
)

// ErrShape is a response whose layout is not the one this source knows.
var ErrShape = errors.New("eightfold: unexpected response")

var (
	hostRE   = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	idRE     = regexp.MustCompile(`^[0-9]{1,20}$`)
	domainRE = hostRE
)

// errDetailGone is a position detail answering 404 under a search that
// answered: the position closed after it was listed.
var errDetailGone = errors.New("detail is gone (HTTP 404)")

// shortfall is how many rows of a counted search may be missing before the
// listing is refused: a hundredth, at least one. A position closing mid-walk
// shifts later rows up a page, so one is skipped; more is the listing failing.
func shortfall(count int) int { return max(1, count/100) }

// Stats counts what one List did. Every listed position is counted once, in
// Reused, Fetched, Refreshed, Prefiltered, Deferred, Gone or Unanswered.
type Stats struct {
	Listed int `json:"listed"`
	// Reused positions were returned as stored, with no detail request.
	Reused int `json:"reused,omitempty"`
	// Fetched positions were new and got a detail request; Refreshed ones were
	// stored and re-read on their turn (srcutil.RefreshTurn).
	Fetched   int `json:"fetched,omitempty"`
	Refreshed int `json:"refreshed,omitempty"`
	// Prefiltered positions were new and dropped by DropListed from their
	// search row's title, with no request.
	Prefiltered int `json:"prefiltered,omitempty"`
	// Gone positions' details answered 404: closed since the search.
	Gone int `json:"gone,omitempty"`
	// Deferred positions were new and past MaxDetails: not returned, not
	// stored, and fetched on a later run.
	Deferred int `json:"deferred,omitempty"`
	// Unanswered positions' detail request failed transiently
	// (srcutil.DetailMisses): a stored one was returned as stored, a new one
	// was left for a later run like a deferred one.
	Unanswered int `json:"unanswered,omitempty"`
	// Bad positions returned a malformed detail row and were skipped via
	// Rows.Bad when a BadRowSink was installed.
	Bad int `json:"bad,omitempty"`
	// Short is the positions the board's searches counted and did not list,
	// within the allowance that keeps a search (shortfall), summed over its
	// search terms and never below zero per term. Set only when List succeeds.
	// Not in Listed: stored postings among them are protected from aging.
	Short int `json:"short,omitempty"`
	// V2 is set when the board was read through /api/apply/v2: its pcsx search
	// answered 403, or its host's robots.txt disallows pcsx.
	V2 bool `json:"v2,omitempty"`
}

// Options configures NewWith.
type Options struct {
	// Report, when set, receives each listed board's counts.
	Report func(sources.Board, Stats)
	// Stored returns the postings an earlier run stored for b (every record
	// under b.KeyPrefix()). With it, the bounded detail step
	// (srcutil.PlanDetails) reuses a listed position's stored posting rather
	// than asking for its detail again, re-reading each on its turn, once
	// every srcutil.RefreshDays days. The search row has no updated stamp, so
	// an edited description is seen on that turn. Nil asks for every detail.
	//
	// Microsoft's host answered 429 in 9 of 12 runs from 2026-11-09 to
	// 2026-11-11, each run asking for all of its ~137 details again: reuse
	// cuts a run to its search pages and the new positions' details.
	Stored func(b sources.Board) []posting.Posting
	// Unusable reports a stored posting whose text must not be reused (see
	// srcutil.DetailRow.Unusable). It is an explicit mark, never read from the
	// text. Nil marks none.
	Unusable func(k posting.Key) bool
	// DropListed reports whether the engine drops a posting from what a
	// search row says of it: its title and the board's company. A new position
	// it drops is neither fetched nor returned. Nil drops nothing.
	DropListed func(p posting.Posting) bool
	// Wait spaces a board's requests (srcutil.Pacer.Sleep); nil is
	// srcutil.Sleep. A field only so tests need not wait in real time.
	Wait func(ctx context.Context, d time.Duration) error
}

type source struct {
	d   egress.Doer
	now func() time.Time
	// wait spaces requests (srcutil.Pacer.Sleep); a field only so tests need
	// not wait in real time.
	wait func(ctx context.Context, d time.Duration) error
	opt  *Options
}

// New returns the Eightfold source, sending requests through d.
func New(d egress.Doer) sources.Source { return &source{d: d, now: time.Now, wait: srcutil.Sleep} }

// NewWith is New with the board report of opt.
func NewWith(d egress.Doer, opt Options) sources.Source {
	wait := opt.Wait
	if wait == nil {
		wait = srcutil.Sleep
	}
	return &source{d: d, now: time.Now, wait: wait, opt: &opt}
}

func (*source) ATS() posting.ATS { return posting.Eightfold }

type envelope struct {
	Status *int            `json:"status"`
	Error  json.RawMessage `json:"error"`
	Data   json.RawMessage `json:"data"`
}

type searchData struct {
	Count     *int                         `json:"count"`
	Positions srcutil.DecodedSlice[position] `json:"positions"`
}

// position is one search row. WorkLocationOption is v2's: its detail
// answers null for the field the search row carries.
type position struct {
	ID                 json.Number `json:"id"`
	Name               string      `json:"name"`
	WorkLocationOption string      `json:"work_location_option"`
}

// listing is one position a search found: its id, the title its row shows,
// and the work location option of its v2 row ("" for pcsx, whose detail has
// it).
type listing struct{ id, name, work string }

// api is the Eightfold API a board is read through: its URL prefix and which
// of the two it is.
type api struct {
	base string
	v2   bool
	// pace spaces every request of the board, whichever API it is read
	// through: one pacer per List call, shared by a pcsx board that falls back
	// to v2.
	pace *srcutil.Pacer
}

func pcsxAPI(host string, pace *srcutil.Pacer) api {
	return api{base: "https://" + host + "/api/pcsx/", pace: pace}
}
func v2API(host string, pace *srcutil.Pacer) api {
	return api{base: "https://" + host + "/api/apply/v2/", v2: true, pace: pace}
}

// v2Details is a v2 position detail: no envelope, snake_case fields.
type v2Details struct {
	ID                 json.Number `json:"id"`
	Name               string      `json:"name"`
	Locations          []string    `json:"locations"`
	CreatedTs          *int64      `json:"t_create"`
	Department         string      `json:"department"`
	JobDescription     string      `json:"job_description"`
	CanonicalURL       string      `json:"canonicalPositionUrl"`
	WorkLocationOption string      `json:"work_location_option"`
}

// details is v as the pcsx shape. Netflix's detail names its page with a
// "?microsite=netflix.com" query its search row lacks (seen 2026-10-22); the
// query is dropped so both are checked against the same page URL. The stored
// URL is built from the host and id, never taken from the response.
func (v v2Details) details() details {
	canonical := v.CanonicalURL
	if u, err := url.Parse(canonical); err == nil && u.RawQuery != "" {
		u.RawQuery = ""
		canonical = u.String()
	}
	return details{
		ID: v.ID, Name: v.Name, Locations: v.Locations, PostedTs: v.CreatedTs, Department: v.Department,
		JobDescription: v.JobDescription, PublicURL: canonical, WorkLocationOption: v.WorkLocationOption,
	}
}

// pcsxForbidden is the first pcsx search of a board answering HTTP 403: the
// site does not serve pcsx, and the one signal that tries v2.
type pcsxForbidden struct{ err error }

func (e *pcsxForbidden) Error() string { return e.err.Error() }
func (e *pcsxForbidden) Unwrap() error { return e.err }

type details struct {
	ID                 json.Number `json:"id"`
	Name               string      `json:"name"`
	Locations          []string    `json:"locations"`
	PostedTs           *int64      `json:"postedTs"`
	Department         string      `json:"department"`
	JobDescription     string      `json:"jobDescription"`
	PublicURL          string      `json:"publicUrl"`
	WorkLocationOption string      `json:"workLocationOption"`
	RoleType           []string    `json:"efcustomTextRoletype"`
	EmploymentType     []string    `json:"efcustomTextEmploymentType"`
	WorkSite           []string    `json:"efcustomTextWorkSite"`
}

func (s *source) List(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
	if err := srcutil.CheckBoard(b, posting.Eightfold); err != nil {
		return nil, err
	}
	domain := strings.ToLower(strings.TrimSpace(b.Token))
	host := strings.ToLower(strings.TrimSpace(b.Host))
	if !domainRE.MatchString(domain) {
		return nil, fmt.Errorf("eightfold %q: token must be the company domain", b.Token)
	}
	if !hostRE.MatchString(host) {
		return nil, fmt.Errorf("eightfold %q: host %q is not a hostname", b.Token, b.Host)
	}
	terms := b.SearchTerms()
	if len(terms) == 0 {
		return nil, fmt.Errorf("eightfold %q: the board needs at least one search", b.Token)
	}
	if err := sources.CheckFilters(posting.Eightfold, b.Filters); err != nil {
		return nil, fmt.Errorf("eightfold %q: %w", b.Token, err)
	}
	pace := &srcutil.Pacer{Every: paceEvery, Budget: paceBudget, Sleep: s.wait}
	// The host's robots.txt comes first, before a request to either API.
	acc, err := s.robots(ctx, pace, host)
	if err != nil {
		return nil, fmt.Errorf("eightfold %q: nothing was requested, robots.txt of %s could not be read: %w", b.Token, host, err)
	}
	a := pcsxAPI(host, pace)
	switch {
	case !acc.pcsx && !acc.v2:
		return nil, fmt.Errorf("eightfold %q: robots.txt of %s disallows both %s and %s; nothing was requested", b.Token, host, pcsxRoot, v2Root)
	case !acc.pcsx:
		a = v2API(host, pace) // no pcsx request: it is not permitted
	}
	var st Stats
	reportReady := false
	if s.opt != nil && s.opt.Report != nil {
		defer func() {
			if reportReady {
				s.opt.Report(b, st)
			}
		}()
	}
	listedShort := 0
	res, err := srcutil.RunTwoStage(ctx, srcutil.TwoStage{
		Board: b,
		List: func(ctx context.Context, bad *srcutil.Rows) (srcutil.DetailStep, error) {
			var ids []listing
			have := map[string]bool{}
			for i, term := range terms {
				got, short, err := s.search(ctx, a, domain, term, b.Filters, i == 0 && !a.v2, bad)
				var denied *pcsxForbidden
				if errors.As(err, &denied) {
					// The site does not serve pcsx. Read the whole board through v2 from
					// this term on; a v2 that fails too reports both.
					a = v2API(host, pace)
					got, short, err = s.searchV2(ctx, a, host, domain, term, b.Filters, denied, acc.v2, bad)
				}
				if err != nil {
					return srcutil.DetailStep{}, fmt.Errorf("eightfold %q: search %q: %w", b.Token, term, err)
				}
				listedShort += short
				for _, l := range got {
					if !have[l.id] {
						have[l.id] = true
						ids = append(ids, l)
					}
				}
				if len(ids) > MaxPostings {
					return srcutil.DetailStep{}, fmt.Errorf("eightfold %q: %w: the board's searches together list more than %d postings; narrow them",
						b.Token, srcutil.ErrTooManyPostings, MaxPostings)
				}
			}
			seen := s.now()
			pl, keys, stored, err := s.planDetails(b, domain, ids, seen)
			if err != nil {
				return srcutil.DetailStep{}, err
			}
			st = Stats{Listed: len(ids), V2: a.v2, Prefiltered: pl.Prefiltered, Deferred: pl.Deferred}
			reportReady = true
			return srcutil.DetailStep{
				Board: b, Rows: len(ids), Plan: pl, CanDefer: s.opt != nil && s.opt.Stored != nil,
				Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
					p, err := s.detail(ctx, a, host, domain, ids[i], b, seen)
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
					return fmt.Errorf("eightfold %q: %d of %d position details are gone (HTTP 404); the detail endpoint is not answering", b.Token, gone, fetch)
				},
				FetchErr: func(i int, err error) error {
					return fmt.Errorf("eightfold %q: position %s: %w", b.Token, ids[i].id, err)
				},
				DoneErr: func(err error) error { return fmt.Errorf("eightfold %q: %w", b.Token, err) },
			}, nil
		},
		DoneErr: func(err error) error { return fmt.Errorf("eightfold %q: %w", b.Token, err) },
	})
	if reportReady {
		st.Gone, st.Reused, st.Fetched, st.Refreshed, st.Unanswered, st.Bad = res.Gone, res.Reused, res.Fetched, res.Refreshed, res.Unanswered, res.Bad
	}
	if err != nil {
		return nil, err
	}
	// Set only for a board that lists: a failed one is not reconciled, so
	// its unlisted rows age nothing.
	st.Short = listedShort
	return srcutil.Postings(res.Slots), nil
}

// planDetails is the bounded detail step for the listed positions: which get a
// detail request, which are reused from the postings an earlier run stored
// (looked up by the key a row builds, so another board's posting never
// matches), which new ones DropListed drops from their row, and which new ones
// are past MaxDetails and wait for a later run (deferred: not returned, and
// not stored, so their absence ages nothing). Deferral needs the stored
// postings; without them the board fails.
func (s *source) planDetails(b sources.Board, domain string, ids []listing, seen time.Time) (srcutil.DetailPlan, []posting.Key, map[posting.Key]posting.Posting, error) {
	stored := map[posting.Key]posting.Posting{}
	var drop func(posting.Posting) bool
	if s.opt != nil {
		if s.opt.Stored != nil {
			for _, p := range s.opt.Stored(b) {
				stored[p.Key] = p
			}
		}
		drop = s.opt.DropListed
	}
	company := b.Company
	if company == "" {
		company = domain
	}
	keys := make([]posting.Key, len(ids))
	rows := make([]srcutil.DetailRow, len(ids))
	for i, l := range ids {
		key, err := posting.EightfoldKey(domain, l.id)
		if err != nil {
			return srcutil.DetailPlan{}, nil, nil, fmt.Errorf("eightfold %q: position %s: %w", b.Token, l.id, err)
		}
		keys[i] = key
		_, ok := stored[key]
		rows[i] = srcutil.DetailRow{ID: l.id, Stored: ok, Unusable: ok && s.opt != nil && srcutil.Marked(s.opt.Unusable, key)}
		if !ok && drop != nil {
			rows[i].Drop = drop(posting.Posting{ATS: posting.Eightfold, Company: company, Title: srcutil.Title(l.name)})
		}
	}
	pl := srcutil.PlanDetails(rows, srcutil.Day(seen), MaxDetails)
	if pl.Deferred > 0 && (s.opt == nil || s.opt.Stored == nil) {
		// Without the stored postings a deferred position could not be told
		// from a stored one left out, which would age it as absent.
		return srcutil.DetailPlan{}, nil, nil, fmt.Errorf("eightfold %q: %w: %d positions deferred", b.Token, srcutil.ErrTooManyPostings, pl.Deferred)
	}
	return pl, keys, stored, nil
}

// get fetches one PCSX endpoint and returns its data, checking the envelope.
func (s *source) get(ctx context.Context, pace *srcutil.Pacer, u string, v any) error {
	if err := pace.Wait(ctx); err != nil {
		return err
	}
	var env envelope
	if err := srcutil.GetJSON(ctx, s.d, u, &env); err != nil {
		return err
	}
	if env.Status == nil {
		return fmt.Errorf("%w: envelope has no status, error %s", ErrShape, env.Error)
	}
	if *env.Status != 200 {
		return fmt.Errorf("%w: envelope status %d, error %s", ErrShape, *env.Status, env.Error)
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return fmt.Errorf("%w: no data", ErrShape)
	}
	if err := json.Unmarshal(env.Data, v); err != nil {
		return fmt.Errorf("%w: data: %v", ErrShape, err)
	}
	return nil
}

// getV2 fetches one v2 endpoint, which answers its data at the top level with
// no envelope, and decodes it into v. A body that is not the JSON this source
// reads is ErrShape; a 404 is srcutil.ErrBoardNotFound, a body over limit
// srcutil.ErrBodyTooLarge, as for pcsx.
func (s *source) getV2(ctx context.Context, pace *srcutil.Pacer, u string, limit int64, v any) error {
	if err := pace.Wait(ctx); err != nil {
		return err
	}
	var raw json.RawMessage
	if err := srcutil.GetJSONLimit(ctx, s.d, u, limit, &raw); err != nil {
		var syn *json.SyntaxError
		if errors.As(err, &syn) {
			return fmt.Errorf("%w: %v", ErrShape, err)
		}
		return err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return fmt.Errorf("%w: no data", ErrShape)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%w: data: %v", ErrShape, err)
	}
	return nil
}

func searchURL(a api, domain, term string, filters map[string][]string, start int) string {
	q := url.Values{}
	q.Set("domain", domain)
	q.Set("query", term)
	q.Set("start", strconv.Itoa(start))
	q.Set("num", strconv.Itoa(pageSize))
	for k, vs := range filters {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	if a.v2 {
		return a.base + "jobs?" + q.Encode()
	}
	return a.base + "search?" + q.Encode()
}

// searchPage fetches one page of a search through a.
func (s *source) searchPage(ctx context.Context, a api, u string, sd *searchData) error {
	if a.v2 {
		return s.getV2(ctx, a.pace, u, v2SearchMaxBody, sd)
	}
	return s.get(ctx, a.pace, u, sd)
}

// access is what a host's robots.txt permits Vani to request: every path of
// each API a board needs.
type access struct{ pcsx, v2 bool }

// robots reads host's robots.txt once, paced as a request of the board,
// enforces its Crawl-delay on pace, and answers for both APIs from that one
// read. An unreadable robots.txt or Crawl-delay above page.MaxInterval is an
// error (page.ReadRobotsPolicy), not permission.
func (s *source) robots(ctx context.Context, pace *srcutil.Pacer, host string) (access, error) {
	if err := pace.Wait(ctx); err != nil {
		return access{}, err
	}
	policy, err := page.ReadRobotsPolicy(ctx, s.d, host)
	if err != nil {
		return access{}, err
	}
	pace.Every = policy.PaceInterval(paceEvery)
	return access{
		pcsx: policy.Allows(pcsxRoot+"search") && policy.Allows(pcsxRoot+"position_details"),
		v2:   policy.Allows(v2Path) && policy.Allows(v2Path+"/"),
	}, nil
}

// searchV2 is the search of a board whose pcsx search answered 403 (denied):
// the term read through v2, provided the host's robots.txt permitted it
// (v2Allowed, from the board's one read). Every way it can fail reports denied
// as well, and ErrBoardNotFound, ErrTooManyPostings and the like stay reachable
// through errors.Is.
func (s *source) searchV2(ctx context.Context, a api, host, domain, term string, filters map[string][]string, denied *pcsxForbidden, v2Allowed bool, bad *srcutil.Rows) ([]listing, int, error) {
	both := func(err error) ([]listing, int, error) {
		return nil, 0, fmt.Errorf("pcsx search: %w; v2 fallback: %w", denied.err, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if !v2Allowed {
		return both(fmt.Errorf("not tried, robots.txt of %s disallows %s", host, v2Root))
	}
	got, short, err := s.search(ctx, a, domain, term, filters, false, bad)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, 0, cerr
		}
		return both(err)
	}
	return got, short, nil
}

// search pages one term to its count using a raw cursor offset; a count or
// distinct listing over the cap fails first. The highest count reported so far
// is a monotonic floor on the walk: later pages can raise it (mid-walk
// additions) but never lower it, so a later page answering a smaller or zero
// count cannot truncate the listing. Duplicate rows still advance the raw read
// offset so paging moves past shifted rows, but the loop stops only when
// distinct len(ids) reaches floor, an empty page arrives, or a page adds no new
// id with the rows still missing within shortfall(floor). probe marks the
// first search of a board over pcsx: its first page answering 403 is a
// *pcsxForbidden rather than a plain error. Returns the distinct listings and
// any tolerated shortfall (floor - len(ids), never below zero).
func (s *source) search(ctx context.Context, a api, domain, term string, filters map[string][]string, probe bool, bad *srcutil.Rows) ([]listing, int, error) {
	var ids []listing
	have := map[string]bool{}
	startTotal := bad.Total()
	floor, read, skipped := 0, 0, 0
	ended := false
	for pg := 0; pg < maxPages && !ended; pg++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		var sd searchData
		if err := s.searchPage(ctx, a, searchURL(a, domain, term, filters, read), &sd); err != nil {
			var se *egress.StatusError
			if probe && pg == 0 && errors.As(err, &se) && se.Code == http.StatusForbidden {
				return nil, 0, &pcsxForbidden{err: err}
			}
			return nil, 0, err
		}
		if sd.Count == nil || *sd.Count < 0 {
			return nil, 0, fmt.Errorf("%w: no result count", ErrShape)
		}
		floor = max(floor, *sd.Count)
		if floor > MaxPostings {
			return nil, 0, fmt.Errorf("%w: search matches %d postings, over the %d limit; use a narrower term or the location filter",
				srcutil.ErrTooManyPostings, floor, MaxPostings)
		}
		bad.Expect(startTotal + floor)
		if len(sd.Positions) == 0 {
			if pg == 0 && floor > 0 {
				return nil, 0, fmt.Errorf("%w: first page is empty though search counts %d postings", ErrShape, floor)
			}
			ended = true
			break
		}
		added := 0
		badOnPage, err := srcutil.EachDecoded(sd.Positions, bad, func(_ int, p position) error {
			id := p.ID.String()
			if !idRE.MatchString(id) {
				return srcutil.MarkBadRow(fmt.Errorf("%w: position id %q", ErrShape, id))
			}
			if !have[id] {
				have[id] = true
				ids = append(ids, listing{id: id, name: p.Name, work: strings.TrimSpace(p.WorkLocationOption)})
				added++
			}
			return nil
		})
		if err != nil {
			if !errors.Is(err, ErrShape) && !errors.Is(err, srcutil.ErrTooManyPostings) {
				err = fmt.Errorf("%w: %w", ErrShape, err)
			}
			return nil, 0, err
		}
		skipped += badOnPage
		accounted := len(ids) + skipped
		if pg == 0 {
			// A page cannot list more positions than the search counts.
			if err := srcutil.TotalCoversRows(floor, accounted); err != nil {
				return nil, 0, fmt.Errorf("%w: %w", ErrShape, err)
			}
		}
		if added+badOnPage == 0 {
			// A page that only repeats rows already read: the listing stopped
			// growing. Within the shortfall allowance that ends the walk (the
			// missing rows are reported as Short); past it the walk fails.
			if accounted >= floor-shortfall(floor) {
				ended = true
				break
			}
			return nil, 0, fmt.Errorf("%w: page at %d added nothing with %d of %d read", ErrShape, read, len(ids), floor)
		}
		if len(ids) > MaxPostings {
			return nil, 0, fmt.Errorf("%w: search listed more than %d postings; use a narrower term or the location filter",
				srcutil.ErrTooManyPostings, MaxPostings)
		}
		read += len(sd.Positions)
		ended = accounted >= floor
	}
	if !ended {
		return nil, 0, fmt.Errorf("%w: listing did not end within %d pages", ErrShape, maxPages)
	}
	accounted := len(ids) + skipped
	if accounted < floor-shortfall(floor) {
		return nil, 0, fmt.Errorf("%w: search counts %d postings and listed %d", ErrShape, floor, len(ids))
	}
	return ids, max(0, floor-accounted), nil
}

// fetchDetail reads one position's detail through a. A 404 is errDetailGone.
func (s *source) fetchDetail(ctx context.Context, a api, domain, id string) (details, error) {
	var d details
	var err error
	if a.v2 {
		var v v2Details
		err = s.getV2(ctx, a.pace, a.base+"jobs/"+id+"?"+url.Values{"domain": {domain}}.Encode(), v2DetailMaxBody, &v)
		d = v.details()
	} else {
		q := url.Values{}
		q.Set("position_id", id)
		q.Set("domain", domain)
		q.Set("hl", "en")
		err = s.get(ctx, a.pace, a.base+"position_details?"+q.Encode(), &d)
	}
	if errors.Is(err, srcutil.ErrBoardNotFound) {
		return details{}, errDetailGone
	}
	return d, err
}

func (s *source) detail(ctx context.Context, a api, host, domain string, l listing, b sources.Board, seen time.Time) (posting.Posting, error) {
	id := l.id
	d, err := s.fetchDetail(ctx, a, domain, id)
	if err != nil {
		return posting.Posting{}, err
	}
	if strings.TrimSpace(d.WorkLocationOption) == "" {
		d.WorkLocationOption = l.work // v2 answers it on the search row, null on the detail
	}
	if d.ID.String() != id {
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: details are for position %q", ErrShape, d.ID.String()))
	}
	key, err := posting.EightfoldKey(domain, id)
	if err != nil {
		return posting.Posting{}, srcutil.MarkBadRow(err)
	}
	title := srcutil.Title(d.Name)
	if title == "" {
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: empty name", ErrShape))
	}
	// The posting URL must be the careers site's own page for this position.
	u := "https://" + host + "/careers/job/" + id
	if d.PublicURL != "" && d.PublicURL != u {
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: publicUrl %q is not %s", ErrShape, d.PublicURL, u))
	}
	company := b.Company
	if company == "" {
		company = domain
	}
	p := posting.Posting{
		Key:         key,
		ATS:         posting.Eightfold,
		Company:     company,
		Title:       title,
		Location:    joinUnique(d.Locations),
		Department:  strings.TrimSpace(d.Department),
		Remote:      remote(d),
		URL:         u,
		Description: description(d),
		SeenAt:      seen,
	}
	if d.PostedTs != nil && *d.PostedTs > 0 {
		p.PostedAt = time.Unix(*d.PostedTs, 0).UTC()
	}
	return p, nil
}

// remote reports whether the position is remote: its work location option says
// so (isRemote), or a work-site value ends in a "remote" part. Microsoft marks
// remote roles only in the latter: live on 2026-10-20 position 1970393557019355
// had workLocationOption "onsite" and work site "0 days / week in-office –
// remote", one of the six work-site values its search offers.
func remote(d details) bool {
	if isRemote(d.WorkLocationOption) {
		return true
	}
	for _, v := range d.WorkSite {
		parts := strings.FieldsFunc(v, func(r rune) bool { return r == '–' || r == '—' || r == '-' })
		if len(parts) > 0 && strings.EqualFold(strings.TrimSpace(parts[len(parts)-1]), "remote") {
			return true
		}
	}
	return false
}

// isRemote reads a work location option: pcsx says "remote", v2 also
// "remote_local" (Netflix's remote-within-a-location roles, seen 2026-10-22).
// Other values ("onsite", "hybrid") are not remote.
func isRemote(opt string) bool {
	opt = strings.ToLower(strings.TrimSpace(opt))
	return opt == "remote" || strings.HasPrefix(opt, "remote_")
}

func joinUnique(ss []string) string {
	var out []string
	for _, s := range ss {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return strings.Join(out, "; ")
}

// description is the job description as text, led by a srcutil.RoleLine of
// the tenant's role fields where it has them (Microsoft: role type,
// employment type, work site).
func description(d details) string {
	var flags []string
	flags = append(flags, d.RoleType...)
	for _, v := range d.EmploymentType {
		flags = append(flags, srcutil.EmploymentType(v))
	}
	flags = append(flags, d.WorkSite...)
	lead, room := srcutil.Lead(srcutil.RoleLine(flags...))
	return lead + htmltext.Text(d.JobDescription, room)
}
