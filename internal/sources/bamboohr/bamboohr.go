// Package bamboohr lists postings from a BambooHR careers page. The list is
// GET https://{token}.bamboohr.com/careers/list and has no description, so
// each posting's body is read from GET https://{token}.bamboohr.com/careers/{id}/detail,
// one at a time, spaced paceEvery apart. A detail that cannot be read fails
// the board: a partial list would age the missing postings out. At most
// maxDetails postings are read, and a board listing more fails before any
// detail request.
//
// robots.txt of sortitt.bamboohr.com (GET 2026-10-27) disallows only
// /jobs/embed.php and /jobs/embed2.php and sets no Crawl-delay; /careers is
// allowed. A list request sent as "Vani/0.1 (+personal job-listing reader)"
// answered 200 JSON (the answer varies on User-Agent for a tenant that does
// not exist).
//
// BambooHR does not answer 404 for a board it does not serve: it redirects the
// list request away from /careers. A tenant that does not exist goes to
// https://www.bamboohr.com, and the redirect target of a tenant whose careers
// page is off, expired or suspended is a page on its own host (/login.php,
// /settings/account/...). Any answer that is not the careers page is
// ErrBoardNotFound, with where it went in the error, because the destinations
// mean different things to the owner ("temporarily_suspended" is a board to
// leave alone). A redirect off the board's host is never followed: the egress
// client refuses the hop unless that host is allowed, and even then the page it
// lands on is not a list.
package bamboohr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// ErrBoardNotFound is returned when BambooHR does not serve the board: no such
// tenant, or its careers page is turned off, expired or suspended.
var ErrBoardNotFound = srcutil.ErrBoardNotFound

const (
	// MaxDetails is the most detail requests one board spends in one run.
	MaxDetails = srcutil.MaxPacedRequests
	maxDetails = MaxDetails
	// paceEvery spaces a board's requests. The robots.txt sets no Crawl-delay;
	// this is on top of the egress client's own per-host interval.
	paceEvery = 500 * time.Millisecond
)

// errDetailGone is a job detail answering 404, 410, null jobOpening, or
// redirecting back to /careers or /careers/list under a list that answered:
// the job closed after it was listed.
var errDetailGone = errors.New("detail is gone")

func isGoneStatus(err error) bool {
	if errors.Is(err, srcutil.ErrBoardNotFound) {
		return true
	}
	var se *egress.StatusError
	return errors.As(err, &se) && se.Code == http.StatusGone
}

// maxListBody and maxDetailBody cap the list and one detail. The list holds
// no description (35 postings were 11 KB); a detail is one job's text.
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
	// DropListed reports whether the engine drops a posting from what a list
	// row says of it: its title, the board's company, and its department.
	// Location and remote are omitted because /careers/list omits country. A
	// new row it drops is neither fetched nor returned. Nil drops nothing.
	DropListed func(p posting.Posting) bool
	// DropListedRemoteKnown, when set, is called instead of DropListed with
	// the list row's city/state location and remote status plus
	// remoteKnown=true when the list row already carries a recognised
	// locationType ("0", "1" or "2") and false when remote status must wait
	// for the detail endpoint. Nil falls back to DropListed.
	DropListedRemoteKnown func(p posting.Posting, remoteKnown bool) bool
	// Report, when set, receives each listed board's detail counts.
	Report func(sources.Board, srcutil.DetailStats)
}

type source struct {
	d    egress.Doer
	now  func() time.Time
	wait func(ctx context.Context, d time.Duration) error
	opt  *Options
}

// New returns the BambooHR source, sending requests through d.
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

func (*source) ATS() posting.ATS { return posting.BambooHR }

type listResponse struct {
	Meta struct {
		TotalCount *int `json:"totalCount"`
	} `json:"meta"`
	Result []listJob `json:"result"`
}

type listJob struct {
	ID              string `json:"id"`
	Name            string `json:"jobOpeningName"`
	DepartmentLabel string `json:"departmentLabel"`
	StatusLabel     string `json:"employmentStatusLabel"`
	IsRemote        *bool  `json:"isRemote"`
	LocationType    text   `json:"locationType"`
	Location        struct {
		City  string `json:"city"`
		State string `json:"state"`
	} `json:"location"`
}

type detailResponse struct {
	Result *struct {
		JobOpening *jobOpening `json:"jobOpening"`
	} `json:"result"`
}

type jobOpening struct {
	ShareURL        string `json:"jobOpeningShareUrl"`
	Name            string `json:"jobOpeningName"`
	Status          string `json:"jobOpeningStatus"`
	DepartmentLabel string `json:"departmentLabel"`
	StatusLabel     string `json:"employmentStatusLabel"`
	Description     string `json:"description"`
	DatePosted      string `json:"datePosted"`
	Compensation    text   `json:"compensation"`
	LocationType    text   `json:"locationType"`
	Location        struct {
		City    string `json:"city"`
		State   string `json:"state"`
		Country string `json:"addressCountry"`
	} `json:"location"`
}

// text is a field BambooHR sends as a string or a number (locationType is the
// string "1" on the list) and as null or something else when unset: the
// string or the number's digits, and "" for anything else, so a field that is
// not what it was seen to be costs the posting that field, not the board.
type text string

func (t *text) UnmarshalJSON(raw []byte) error {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		*t = text(s)
		return nil
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		*t = text(n.String())
	}
	return nil
}

func host(token string) string { return token + ".bamboohr.com" }

func listURL(token string) string { return "https://" + host(token) + "/careers/list" }

func detailURL(token, id string) string {
	return "https://" + host(token) + "/careers/" + url.PathEscape(id) + "/detail"
}

// checkDetailRedirect checks where a followed detail request landed. Returning
// to /careers or /careers/list means the job closed (errDetailGone); landing on
// another job's detail path on this board is a bad row; leaving the board host
// or hitting a non-careers path fails the board with a standard error (never
// ErrBoardNotFound).
func checkDetailRedirect(final *url.URL, token, id string) error {
	if final == nil {
		return nil
	}
	if final.Scheme != "https" || final.Port() != "" || !strings.EqualFold(final.Hostname(), host(token)) {
		return fmt.Errorf("detail for job %s redirected to %s%s", id, final.Hostname(), final.EscapedPath())
	}
	p := strings.TrimRight(final.EscapedPath(), "/")
	if p == "/careers" || p == "/careers/list" {
		return errDetailGone
	}
	if rest, ok := strings.CutPrefix(p, "/careers/"); ok {
		if seg, isDetail := strings.CutSuffix(rest, "/detail"); isDetail && seg != "" && !strings.Contains(seg, "/") {
			if gotID, err := url.PathUnescape(seg); err == nil && gotID == id {
				return nil
			}
			return srcutil.MarkBadRow(fmt.Errorf("detail for job %s redirected to %s%s", id, final.Hostname(), final.EscapedPath()))
		}
	}
	return fmt.Errorf("detail for job %s redirected to %s%s", id, final.Hostname(), final.EscapedPath())
}

// checkShareURL verifies that jobOpeningShareUrl belongs to this board and job:
// https://{token}.bamboohr.com/careers/{id} (with no port and optional trailing slash).
func checkShareURL(token, id, raw string) error {
	if err := srcutil.CheckURL("jobOpeningShareUrl", raw); err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("jobOpeningShareUrl %q: %w", raw, err)
	}
	if u.Scheme != "https" || u.Port() != "" || !strings.EqualFold(u.Hostname(), host(token)) {
		return fmt.Errorf("jobOpeningShareUrl %q is not a %s careers page for job %s", raw, host(token), id)
	}
	p := strings.TrimRight(u.EscapedPath(), "/")
	seg, ok := strings.CutPrefix(p, "/careers/")
	if !ok || seg == "" || strings.Contains(seg, "/") {
		return fmt.Errorf("jobOpeningShareUrl %q is not a %s careers page for job %s", raw, host(token), id)
	}
	gotID, err := url.PathUnescape(seg)
	if err != nil || gotID != id {
		return fmt.Errorf("jobOpeningShareUrl %q is not a %s careers page for job %s", raw, host(token), id)
	}
	return nil
}

// movedAway reports whether the list request, read through t, was sent away
// from the careers page, and the host and path it went to ("" when only the
// fact is known). It is the redirect itself that says so, whichever way the
// client met it: it followed it (the answer came from another URL), it
// refused the hop to a host that is not allowed (a *url.Error wrapping
// egress.ErrNotAllowed; the request's own host being refused is a bare error
// and not this), or it returned the 3xx unfollowed.
func movedAway(t *srcutil.Tracker, token string, err error) (dest string, moved bool) {
	if final := t.Final(); final != nil && !(strings.EqualFold(final.Hostname(), host(token)) && (final.Path == "/careers" || strings.HasPrefix(final.Path, "/careers/"))) {
		return final.Hostname() + final.Path, true
	}
	var se *egress.StatusError
	if errors.As(err, &se) && se.Code >= 300 && se.Code < 400 {
		location := t.Location()
		if u, perr := url.Parse(location); perr == nil && u.Hostname() != "" {
			return u.Hostname() + u.Path, true
		}
		return location, true
	}
	var ue *url.Error
	if errors.As(err, &ue) && errors.Is(err, egress.ErrNotAllowed) {
		return "a host that is not allowed", true
	}
	return "", false
}

func (s *source) List(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := srcutil.CheckTenant(b, posting.BambooHR); err != nil {
		return nil, err
	}
	pace := &srcutil.Pacer{Every: paceEvery, Budget: maxDetails * paceEvery, Sleep: s.wait}
	if err := pace.Wait(ctx); err != nil {
		return nil, err
	}
	var resp listResponse
	tr := srcutil.NewTracker(s.d)
	err := srcutil.GetJSONLimit(ctx, tr, listURL(b.Token), maxListBody, &resp)
	// The redirect is read before the error, and even when there is none: a
	// followed one usually lands on an HTML page, so the failure is a decode
	// error that says nothing of it, and a page that does decode is another
	// board's, not this one's.
	if dest, moved := movedAway(tr, b.Token, err); moved {
		return nil, fmt.Errorf("bamboohr %q: %w: the careers list went to %q (no such board, or its careers page is off, expired or suspended)", b.Token, ErrBoardNotFound, dest)
	}
	if err != nil {
		return nil, fmt.Errorf("bamboohr %q: %w", b.Token, err)
	}
	if resp.Result == nil {
		return nil, fmt.Errorf("bamboohr %q: payload has no result array", b.Token)
	}
	// The count BambooHR gives is the proof that the list is the whole board.
	if resp.Meta.TotalCount == nil {
		return nil, fmt.Errorf("bamboohr %q: payload has no meta.totalCount, so the list cannot be shown whole", b.Token)
	}
	if n := *resp.Meta.TotalCount; n != len(resp.Result) {
		return nil, fmt.Errorf("bamboohr %q: list holds %d postings but meta.totalCount is %d", b.Token, len(resp.Result), n)
	}
	if err := srcutil.CheckCount(len(resp.Result)); err != nil {
		return nil, fmt.Errorf("bamboohr %q: %w", b.Token, err)
	}
	keys := make(map[posting.Key]int, len(resp.Result))
	rowKeys := make([]posting.Key, len(resp.Result))
	for i, j := range resp.Result {
		key, err := posting.BambooHRKey(b.Token, j.ID)
		if err != nil {
			return nil, fmt.Errorf("bamboohr %q: job %d: %w", b.Token, i, err)
		}
		if k, dup := keys[key]; dup {
			return nil, fmt.Errorf("bamboohr %q: jobs %d and %d share key %s", b.Token, k, i, key)
		}
		keys[key] = i
		rowKeys[i] = key
	}
	seen := s.now()
	hasStored := s.opt != nil && s.opt.Stored != nil
	stored := map[posting.Key]posting.Posting{}
	if hasStored {
		for _, p := range s.opt.Stored(b) {
			stored[p.Key] = p
		}
	}
	plan := make([]srcutil.DetailRow, len(resp.Result))
	for i, j := range resp.Result {
		key := rowKeys[i]
		_, ok := stored[key]
		plan[i] = srcutil.DetailRow{
			ID:       strings.TrimSpace(j.ID),
			Stored:   ok,
			Unusable: ok && s.opt != nil && srcutil.Marked(s.opt.Unusable, key),
		}
		if !ok && s.opt != nil {
			if s.opt.DropListedRemoteKnown != nil {
				plan[i].Drop = s.opt.DropListedRemoteKnown(listedPostingWithLocation(b, j), workSite(string(j.LocationType)) != "")
			} else if s.opt.DropListed != nil {
				plan[i].Drop = s.opt.DropListed(listedPosting(b, j))
			}
		}
	}
	pl := srcutil.PlanDetails(plan, srcutil.Day(seen), MaxDetails)
	if !hasStored && pl.Deferred > 0 {
		return nil, fmt.Errorf("bamboohr %q: %w: %d postings need a detail request each, over %d",
			b.Token, srcutil.ErrTooManyPostings, pl.New+pl.Deferred, MaxDetails)
	}
	st := srcutil.DetailStats{Listed: len(resp.Result), Deferred: pl.Deferred, Prefiltered: pl.Prefiltered}
	if s.opt != nil && s.opt.Report != nil {
		defer func() { s.opt.Report(b, st) }()
	}
	res, err := srcutil.DetailStep{
		Board: b, Rows: len(resp.Result), Plan: pl, CanDefer: hasStored,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			if err := pace.Wait(ctx); err != nil {
				return nil, err
			}
			j := resp.Result[i]
			id := strings.TrimSpace(j.ID)
			var d detailResponse
			tr := srcutil.NewTracker(s.d)
			x, err := srcutil.GetExchange(ctx, tr, detailURL(b.Token, id), nil, "application/json", maxDetailBody, nil)
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, srcutil.ErrRateLimited) {
					return nil, err
				}
				// A failed exchange stays a failure: only an answered request
				// can show the job closed (/careers) or a bad row (another
				// job). Leaving the board host still fails the board.
				if rerr := checkDetailRedirect(tr.Final(), b.Token, id); rerr != nil && !errors.Is(rerr, errDetailGone) && !srcutil.IsBadRow(rerr) {
					return nil, rerr
				}
				if isGoneStatus(err) {
					return nil, errDetailGone
				}
				return nil, err
			}
			// Check followed redirects before decoding: a redirect to
			// /careers usually serves HTML, and a redirect to another job or
			// host may serve valid JSON for the wrong posting.
			if rerr := checkDetailRedirect(tr.Final(), b.Token, id); rerr != nil {
				return nil, rerr
			}
			if err := json.Unmarshal(x.Body, &d); err != nil {
				return nil, fmt.Errorf("sources: decode job %s detail: %w", id, err)
			}
			if d.Result == nil {
				return nil, errors.New("detail payload has no result object")
			}
			if d.Result.JobOpening == nil {
				return nil, errDetailGone
			}
			p, keep, err := d.Result.JobOpening.posting(b, j, seen)
			if err != nil || !keep {
				return nil, err
			}
			return &p, nil
		},
		Reuse: func(i int) posting.Posting {
			p := stored[rowKeys[i]]
			p.SeenAt = seen
			return p
		},
		Gone: errDetailGone,
		GoneErr: func(gone, fetch int) error {
			return fmt.Errorf("bamboohr %q: %d of %d job details are gone; the detail endpoint is not answering", b.Token, gone, fetch)
		},
		FetchErr: func(i int, err error) error {
			return fmt.Errorf("bamboohr %q: job %d: %w", b.Token, i, err)
		},
		DoneErr: func(err error) error { return fmt.Errorf("bamboohr %q: %w", b.Token, err) },
	}.Run(ctx)
	st = res.Stats(len(resp.Result), pl.Deferred, pl.Prefiltered)
	if err != nil {
		return nil, err
	}
	return srcutil.Postings(res.Slots), nil
}

// listedPosting is what a careers/list row reliably says of its job before any
// detail: the fields DropListed may judge (title, company, and department).
// Location and Remote are omitted because /careers/list omits country, so
// location and remote exclusions wait for /careers/{id}/detail.
func listedPosting(b sources.Board, j listJob) posting.Posting {
	return posting.Posting{
		ATS:        posting.BambooHR,
		Company:    b.Company,
		Title:      srcutil.Title(j.Name),
		Department: srcutil.Title(j.DepartmentLabel),
	}
}

// listedPostingWithLocation is what a careers/list row says of its job before
// any detail, including its city/state location (without country) and remote
// status for completeness-aware DropListedRemoteKnown callers.
func listedPostingWithLocation(b sources.Board, j listJob) posting.Posting {
	site := workSite(string(j.LocationType))
	remote := site == "remote" || (site == "" && j.IsRemote != nil && *j.IsRemote)
	p := listedPosting(b, j)
	p.Location = srcutil.JoinDistinct(", ", j.Location.City, j.Location.State)
	p.Remote = remote
	return p
}

// posting maps one detail. Malformed detail fields (empty or invalid
// jobOpeningShareUrl, empty title, invalid datePosted) are classified as bad
// rows so DetailStep can skip them within MaxGone when a BadRowSink is set.
func (jo *jobOpening) posting(b sources.Board, l listJob, seen time.Time) (posting.Posting, bool, error) {
	if jo == nil || strings.TrimSpace(jo.ShareURL) == "" {
		return posting.Posting{}, false, srcutil.MarkBadRow(errors.New("detail has no jobOpening with a jobOpeningShareUrl"))
	}
	if st := strings.TrimSpace(jo.Status); st != "" && !strings.EqualFold(st, "open") {
		return posting.Posting{}, false, nil
	}
	key, err := posting.BambooHRKey(b.Token, l.ID)
	if err != nil {
		return posting.Posting{}, false, srcutil.MarkBadRow(err)
	}
	if !strings.HasPrefix(string(key), b.KeyPrefix()) {
		return posting.Posting{}, false, fmt.Errorf("key %q is outside %q", key, b.KeyPrefix())
	}
	title := srcutil.Title(l.Name)
	if title == "" {
		title = srcutil.Title(jo.Name)
	}
	if title == "" {
		return posting.Posting{}, false, srcutil.MarkBadRow(errors.New("empty title"))
	}
	rawURL := strings.TrimSpace(jo.ShareURL)
	if err := checkShareURL(b.Token, strings.TrimSpace(l.ID), rawURL); err != nil {
		return posting.Posting{}, false, srcutil.MarkBadRow(err)
	}
	posted, err := parseDate("datePosted", jo.DatePosted)
	if err != nil {
		return posting.Posting{}, false, srcutil.MarkBadRow(err)
	}
	dept := srcutil.Title(jo.DepartmentLabel)
	if dept == "" {
		dept = srcutil.Title(l.DepartmentLabel)
	}
	site := workSite(string(l.LocationType))
	if site == "" {
		site = workSite(string(jo.LocationType))
	}
	if site == "" && l.IsRemote != nil && *l.IsRemote {
		site = "remote"
	}
	status := jo.StatusLabel
	if strings.TrimSpace(status) == "" {
		status = l.StatusLabel
	}
	where := srcutil.JoinDistinct(", ", jo.Location.City, jo.Location.State, jo.Location.Country)
	if where == "" {
		where = srcutil.JoinDistinct(", ", l.Location.City, l.Location.State)
	}
	lead, room := srcutil.Lead(srcutil.CompensationLine(string(jo.Compensation)), srcutil.RoleLine(srcutil.EmploymentType(status), site))
	return posting.Posting{
		Key:         key,
		ATS:         posting.BambooHR,
		Company:     b.Company,
		Title:       title,
		Location:    where,
		Remote:      site == "remote",
		Department:  dept,
		URL:         rawURL,
		PostedAt:    posted,
		Description: lead + srcutil.Sections(room, srcutil.Section{HTML: jo.Description}),
		SeenAt:      seen,
	}, true, nil
}

// workSite is the role-line word for locationType, BambooHR's "0" (on site),
// "1" (remote) and "2" (hybrid); another value says nothing.
func workSite(locationType string) string {
	switch strings.TrimSpace(locationType) {
	case "0":
		return "on-site"
	case "1":
		return "remote"
	case "2":
		return "hybrid"
	}
	return ""
}

// parseDate reads datePosted, a calendar date ("2024-01-16"); empty is the zero time.
func parseDate(field, s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s %q is not a YYYY-MM-DD date", field, s)
	}
	return t, nil
}
