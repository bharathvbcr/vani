// Package personio lists postings from a Personio career site through its
// public JSON listing (GET https://{host}/search.json) and fetches each
// uncached posting's full description and metadata from its canonical job page
// (GET https://{host}/job/{id}), where {host} is {token}.jobs.personio.com or
// {token}.jobs.personio.de (region "de").
//
// /search.json works for both XML-enabled and XML-disabled tenants and lists
// every open position without descriptions. Each uncached or refresh-due
// posting's canonical page /job/{id} carries its native-language description
// and metadata in a schema.org JobPosting JSON-LD block (with safe HTML section
// extraction as fallback). Detail requests are bounded to MaxDetails per board
// per run, paced with srcutil.Pacer, and coordinated through srcutil.DetailStep
// and srcutil.HostThrottle so steady-state runs reuse stored postings and HTTP
// 429 stops fan-out cleanly.
//
// robots.txt of deskbird.jobs.personio.com (GET 2026-10-27) is "User-agent: *"
// and "Allow: /".
package personio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// ErrBoardNotFound is returned when Personio answers HTTP 404 for /search.json.
var ErrBoardNotFound = srcutil.ErrBoardNotFound

const (
	// MaxDetails is the most detail requests one board spends in one run.
	MaxDetails = srcutil.MaxPacedRequests
	maxDetails = MaxDetails

	// paceEvery spaces a board's requests on top of the egress client's own
	// per-host interval.
	paceEvery = 500 * time.Millisecond

	htmlAccept = "text/html,application/xhtml+xml"
)

// errDetailGone is a job page answering HTTP 404, HTTP 410, or redirecting back
// to the board root after it was listed: the job closed since /search.json.
var errDetailGone = errors.New("detail is gone")

func isGoneStatus(err error) bool {
	if errors.Is(err, srcutil.ErrBoardNotFound) {
		return true
	}
	var se *egress.StatusError
	return errors.As(err, &se) && se.Code == http.StatusGone
}

// maxListBody and maxDetailBody cap /search.json and one /job/{id} HTML page.
var (
	maxListBody   int64 = 8 << 20
	maxDetailBody int64 = 2 << 20
)

// Options configures NewWith.
type Options struct {
	// Wait spaces a board's requests (srcutil.Pacer.Sleep); nil is
	// srcutil.Sleep. A field only so tests need not wait in real time.
	Wait func(ctx context.Context, d time.Duration) error
	// Stored returns the postings an earlier run stored for b (every record
	// under b.KeyPrefix()). With it, the bounded detail step reuses stored
	// postings, re-reads each on its turn, and defers new jobs past MaxDetails.
	// Nil fails boards needing more than MaxDetails detail requests.
	Stored func(b sources.Board) []posting.Posting
	// Unusable reports a stored posting whose text must not be reused (see
	// srcutil.DetailRow.Unusable). Nil marks none.
	Unusable func(k posting.Key) bool
	// DropListed reports whether the engine drops a posting from what a
	// /search.json row says of it (title, company, department, offices, and
	// office-derived remote status). A new row it drops is neither fetched nor
	// returned. Nil drops nothing.
	DropListed func(p posting.Posting) bool
	// Report, when set, receives each listed board's detail counts.
	Report func(sources.Board, srcutil.DetailStats)
}

type source struct {
	d    egress.Doer
	now  func() time.Time
	wait func(ctx context.Context, d time.Duration) error
	opt  *Options
}

// New returns the Personio source, sending requests through d.
func New(d egress.Doer) sources.Source {
	return &source{d: d, now: time.Now, wait: srcutil.Sleep}
}

// NewWith is New with the options of opt.
func NewWith(d egress.Doer, opt Options) sources.Source {
	wait := opt.Wait
	if wait == nil {
		wait = srcutil.Sleep
	}
	return &source{d: d, now: time.Now, wait: wait, opt: &opt}
}

func (*source) ATS() posting.ATS { return posting.Personio }

// jobID unmarshals a Personio job id from either a JSON unsigned integer
// (2759612) or a JSON string ("2759612"). Non-numeric values fail decoding so
// srcutil.DecodedSlice records a per-row error.
type jobID string

func (id *jobID) UnmarshalJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return errors.New("missing id")
	}
	var s string
	if trimmed[0] == '"' {
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return fmt.Errorf("invalid id: %w", err)
		}
		s = strings.TrimSpace(s)
	} else {
		s = string(trimmed)
	}
	if !isDigits(s) {
		return fmt.Errorf("id %q is not a number", s)
	}
	if _, err := strconv.ParseUint(s, 10, 64); err != nil {
		return fmt.Errorf("id %q is not a number", s)
	}
	*id = jobID(s)
	return nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

type searchJob struct {
	ID                jobID    `json:"id"`
	Subcompany        string   `json:"subcompany"`
	Office            string   `json:"office"`
	AdditionalOffices []string `json:"additional_offices"`
	Department        string   `json:"department"`
	Name              string   `json:"name"`
	EmploymentType    string   `json:"employment_type"`
	Seniority         string   `json:"seniority"`
	Schedule          string   `json:"schedule"`
	CreatedAt         string   `json:"created_at"`
}

type listedRow struct {
	id         string
	key        posting.Key
	company    string
	title      string
	offices    []string
	location   string
	remote     bool
	hybrid     bool
	department string
	schedule   string
	empType    string
	seniority  string
	createdAt  time.Time
}

func boardHost(token, region string) (string, error) {
	suffix, ok := sources.TenantHostSuffixFor(posting.Personio, region)
	if !ok {
		return "", fmt.Errorf("region %q is not supported for personio", region)
	}
	return token + suffix, nil
}

func listURL(h string) string { return "https://" + h + "/search.json" }

func detailURL(h, id string) string { return "https://" + h + "/job/" + url.PathEscape(id) }

func (s *source) List(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := srcutil.CheckTenant(b, posting.Personio); err != nil {
		return nil, err
	}
	h, err := boardHost(b.Token, b.Region)
	if err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	pace := &srcutil.Pacer{Every: paceEvery, Budget: maxDetails * paceEvery, Sleep: s.wait}
	if err := pace.Wait(ctx); err != nil {
		return nil, err
	}
	var raw srcutil.DecodedSlice[searchJob]
	if err := srcutil.GetJSONLimit(ctx, s.d, listURL(h), maxListBody, &raw); err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	if raw == nil {
		return nil, fmt.Errorf("personio %q: payload is null", b.Token)
	}
	if err := srcutil.CheckCount(len(raw)); err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}

	valid := make([]listedRow, 0, len(raw))
	keys := make(map[posting.Key]int, len(raw))
	rows := srcutil.NewRows(ctx, b, len(raw))
	for i, elem := range raw {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if elem.Err != nil {
			if ferr := rows.Bad(elem.Err); ferr != nil {
				return nil, fmt.Errorf("personio %q: position %d: %w", b.Token, i, ferr)
			}
			continue
		}
		lr, err := validateListedRow(b, elem.Value)
		if err != nil {
			if ferr := rows.Bad(err); ferr != nil {
				return nil, fmt.Errorf("personio %q: position %d: %w", b.Token, i, ferr)
			}
			continue
		}
		if j, dup := keys[lr.key]; dup {
			return nil, fmt.Errorf("personio %q: positions %d and %d share key %s", b.Token, j, i, lr.key)
		}
		keys[lr.key] = i
		valid = append(valid, lr)
	}

	seen := s.now()
	hasStored := s.opt != nil && s.opt.Stored != nil
	stored := map[posting.Key]posting.Posting{}
	if hasStored {
		for _, p := range s.opt.Stored(b) {
			stored[p.Key] = p
		}
	}
	plan := make([]srcutil.DetailRow, len(valid))
	for i, lr := range valid {
		_, ok := stored[lr.key]
		plan[i] = srcutil.DetailRow{
			ID:       lr.id,
			Stored:   ok,
			Unusable: ok && s.opt != nil && srcutil.Marked(s.opt.Unusable, lr.key),
		}
		if !ok && s.opt != nil && s.opt.DropListed != nil {
			plan[i].Drop = s.opt.DropListed(lr.listedPosting())
		}
	}
	pl := srcutil.PlanDetails(plan, srcutil.Day(seen), MaxDetails)
	if !hasStored && pl.Deferred > 0 {
		return nil, fmt.Errorf("personio %q: %w: %d postings need a detail request each, over %d",
			b.Token, srcutil.ErrTooManyPostings, pl.New+pl.Deferred, MaxDetails)
	}
	st := srcutil.DetailStats{Listed: len(valid), Deferred: pl.Deferred, Prefiltered: pl.Prefiltered}
	if s.opt != nil && s.opt.Report != nil {
		defer func() { s.opt.Report(b, st) }()
	}
	res, err := srcutil.DetailStep{
		Board: b, Rows: len(valid), Plan: pl, CanDefer: hasStored, Host: h,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			if err := pace.Wait(ctx); err != nil {
				return nil, err
			}
			lr := valid[i]
			tr := srcutil.NewTracker(s.d)
			body, err := srcutil.GetBodyLimit(ctx, tr, detailURL(h, lr.id), htmlAccept, maxDetailBody)
			if err != nil {
				if isGoneStatus(err) {
					return nil, errDetailGone
				}
				return nil, err
			}
			if sentBackToRoot(tr.Final(), h) {
				return nil, errDetailGone
			}
			p := buildPosting(b, h, lr, string(body), seen)
			return &p, nil
		},
		Reuse: func(i int) posting.Posting {
			p := stored[valid[i].key]
			p.SeenAt = seen
			return p
		},
		Gone: errDetailGone,
		GoneErr: func(gone, fetch int) error {
			return fmt.Errorf("personio %q: %d of %d job details are gone; the detail endpoint is not answering", b.Token, gone, fetch)
		},
		FetchErr: func(i int, err error) error {
			return fmt.Errorf("personio %q: job %s: %w", b.Token, valid[i].id, err)
		},
		DoneErr: func(err error) error { return fmt.Errorf("personio %q: %w", b.Token, err) },
	}.Run(ctx)
	st = res.Stats(len(valid), pl.Deferred, pl.Prefiltered)
	if err != nil {
		return nil, err
	}
	if err := rows.Done(); err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	return srcutil.Postings(res.Slots), nil
}

func validateListedRow(b sources.Board, pos searchJob) (listedRow, error) {
	id := string(pos.ID)
	if !isDigits(id) {
		return listedRow{}, fmt.Errorf("id %q is not a number", id)
	}
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return listedRow{}, fmt.Errorf("id %q is not a number", id)
	}
	key, err := posting.PersonioKey(b.Token, id)
	if err != nil {
		return listedRow{}, err
	}
	if !strings.HasPrefix(string(key), b.KeyPrefix()) {
		return listedRow{}, fmt.Errorf("key %q is outside %q", key, b.KeyPrefix())
	}
	title := srcutil.Title(pos.Name)
	if title == "" {
		return listedRow{}, errors.New("empty name")
	}
	createdAt, err := srcutil.ParseTime("created_at", strings.TrimSpace(pos.CreatedAt))
	if err != nil {
		return listedRow{}, err
	}
	company := strings.TrimSpace(b.Company)
	if company == "" {
		company = srcutil.Title(pos.Subcompany)
	}
	offices := make([]string, 0, 1+len(pos.AdditionalOffices))
	offices = append(offices, pos.Office)
	offices = append(offices, pos.AdditionalOffices...)
	remote, hybrid := officeSite(offices)
	return listedRow{
		id:         id,
		key:        key,
		company:    company,
		title:      title,
		offices:    offices,
		location:   srcutil.JoinDistinct("; ", offices...),
		remote:     remote,
		hybrid:     hybrid,
		department: srcutil.Title(pos.Department),
		schedule:   pos.Schedule,
		empType:    pos.EmploymentType,
		seniority:  pos.Seniority,
		createdAt:  createdAt.UTC(),
	}, nil
}

func (lr listedRow) listedPosting() posting.Posting {
	return posting.Posting{
		ATS:        posting.Personio,
		Company:    lr.company,
		Title:      lr.title,
		Location:   lr.location,
		Remote:     lr.remote,
		Department: lr.department,
	}
}

func sentBackToRoot(final *url.URL, host string) bool {
	if final == nil || !strings.EqualFold(final.Hostname(), host) {
		return false
	}
	p := strings.TrimRight(final.EscapedPath(), "/")
	return p == "" || p == "/search.json"
}

// officeSite reads where the work is done from the offices' names: a word
// "remote" or "hybrid" in any of them. Remote wins over hybrid, as a position
// that names a remote office can be worked from anywhere that office covers.
func officeSite(offices []string) (remote, hybrid bool) {
	for _, o := range offices {
		for _, w := range strings.FieldsFunc(o, func(r rune) bool { return !unicode.IsLetter(r) }) {
			switch {
			case strings.EqualFold(w, "remote"):
				remote = true
			case strings.EqualFold(w, "hybrid"):
				hybrid = true
			}
		}
	}
	return remote, hybrid && !remote
}
