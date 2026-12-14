// Package personio lists postings from a Personio career site using an
// XML-first hybrid strategy:
//
//  1. GET https://{host}/xml?language=en is the primary listing request.
//     All-English XML-enabled boards complete in this single request.
//  2. If any XML position has empty <jobDescriptions>, one extra
//     GET https://{host}/xml request fetches the site's default-locale feed and
//     merges non-empty <jobDescriptions> by position ID.
//  3. Any XML position still lacking a description after the default-locale
//     merge is scheduled for bounded detail fetching from
//     https://{host}/job/{id} via srcutil.DetailStep.
//  4. If GET https://{host}/xml?language=en answers HTTP 404 (a tenant with its
//     XML feed switched off, or a deleted board), the adapter falls back to
//     GET https://{host}/search.json on the same tenant host and fetches
//     missing bodies from https://{host}/job/{id} via srcutil.DetailStep. Only
//     HTTP 404 on both listing endpoints maps to ErrBoardNotFound.
//
// robots.txt of deskbird.jobs.personio.com (GET 2026-10-27) is "User-agent: *"
// and "Allow: /". XML documents are read with encoding/xml, which loads no
// external entity or DTD.
package personio

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// ErrBoardNotFound is returned when Personio answers HTTP 404 on both the XML
// feed and /search.json.
var ErrBoardNotFound = srcutil.ErrBoardNotFound

const (
	feedAccept = "application/xml, text/xml"

	// MaxDetails is the most detail requests one board spends in one run.
	MaxDetails = srcutil.MaxPacedRequests
	// paceEvery spaces detail requests on top of egress's per-host interval.
	paceEvery = 500 * time.Millisecond
)

// maxFeedBody, maxSearchBody, and maxDetailBody cap each response type.
var (
	maxFeedBody   int64 = 16 << 20
	maxSearchBody int64 = 8 << 20
	maxDetailBody int64 = srcutil.MaxDetailBody
)

// Options configures NewWith.
type Options struct {
	// Wait spaces detail requests (srcutil.Pacer.Sleep); nil is srcutil.Sleep.
	// A field only so tests need not wait in real time.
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
	// row says of it before fetching its detail. Nil drops nothing.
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

type feedDoc struct {
	XMLName   xml.Name   `xml:"workzag-jobs"`
	Positions []position `xml:"position"`
}

type position struct {
	ID                string        `xml:"id"`
	Subcompany        string        `xml:"subcompany"`
	Office            string        `xml:"office"`
	AdditionalOffices []string      `xml:"additionalOffices>office"`
	Department        string        `xml:"department"`
	Name              string        `xml:"name"`
	Descriptions      []description `xml:"jobDescriptions>jobDescription"`
	EmploymentType    string        `xml:"employmentType"`
	Seniority         string        `xml:"seniority"`
	Schedule          string        `xml:"schedule"`
	CreatedAt         string        `xml:"createdAt"`
}

type description struct {
	Name  string `xml:"name"`
	Value string `xml:"value"`
}

// flexID decodes a JSON number or string ID from /search.json.
type flexID string

func (f *flexID) UnmarshalJSON(raw []byte) error {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		*f = flexID(s)
		return nil
	}
	var n json.Number
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if dec.Decode(&n) == nil {
		*f = flexID(n.String())
		return nil
	}
	return nil
}

type searchJob struct {
	ID                flexID   `json:"id"`
	Name              string   `json:"name"`
	Subcompany        string   `json:"subcompany"`
	Office            string   `json:"office"`
	AdditionalOffices []string `json:"additional_offices"`
	AdditionalCamel   []string `json:"additionalOffices"`
	Department        string   `json:"department"`
	EmploymentType    string   `json:"employment_type"`
	EmploymentCamel   string   `json:"employmentType"`
	Schedule          string   `json:"schedule"`
	Seniority         string   `json:"seniority"`
	CreatedAt         string   `json:"created_at"`
	CreatedAtCamel    string   `json:"createdAt"`
}

func boardHost(token, region string) (string, error) {
	suffix, ok := sources.TenantHostSuffixFor(posting.Personio, region)
	if !ok {
		return "", fmt.Errorf("region %q is not supported for personio", region)
	}
	return token + suffix, nil
}

func feedURL(h string) string { return "https://" + h + "/xml?language=en" }

// defaultFeedURL is the feed in the site's default language.
func defaultFeedURL(h string) string { return "https://" + h + "/xml" }
func searchURL(h string) string      { return "https://" + h + "/search.json" }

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
	raw, err := srcutil.GetBodyLimit(ctx, s.d, feedURL(h), feedAccept, maxFeedBody)
	if err != nil {
		if errors.Is(err, ErrBoardNotFound) {
			return s.listSearchJSON(ctx, b, h)
		}
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	return s.listXML(ctx, b, h, raw)
}

func (s *source) listXML(ctx context.Context, b sources.Board, h string, raw []byte) ([]posting.Posting, error) {
	var doc feedDoc
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	if err := srcutil.CheckCount(len(doc.Positions)); err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	seen := s.now()
	type parsedRow struct {
		pos  position
		post posting.Posting
		cand candidate
	}
	parsed := make([]parsedRow, 0, len(doc.Positions))
	keys := make(map[posting.Key]int, len(doc.Positions))
	rows := srcutil.NewRows(ctx, b, len(doc.Positions))
	missingAny := false
	for i, pos := range doc.Positions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p, cand, err := pos.toPosting(b, h, seen)
		if err != nil {
			if ferr := rows.Bad(err); ferr != nil {
				return nil, fmt.Errorf("personio %q: position %d: %w", b.Token, i, ferr)
			}
			continue
		}
		if j, dup := keys[p.Key]; dup {
			return nil, fmt.Errorf("personio %q: positions %d and %d share key %s", b.Token, j, i, p.Key)
		}
		keys[p.Key] = i
		if !pos.hasBody() {
			missingAny = true
		}
		parsed = append(parsed, parsedRow{pos: pos, post: p, cand: cand})
	}
	if err := rows.Done(); err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}

	if !missingAny {
		if s.opt != nil && s.opt.Report != nil {
			s.opt.Report(b, srcutil.DetailStats{Listed: len(parsed)})
		}
		out := make([]posting.Posting, len(parsed))
		for i, r := range parsed {
			out[i] = r.post
		}
		return out, nil
	}

	// Merge default-locale XML bodies for any positions missing English bodies.
	if defRaw, err := srcutil.GetBodyLimit(ctx, s.d, defaultFeedURL(h), feedAccept, maxFeedBody); err == nil {
		var defDoc feedDoc
		if xml.Unmarshal(defRaw, &defDoc) == nil && srcutil.CheckCount(len(defDoc.Positions)) == nil {
			byID := make(map[string][]description, len(defDoc.Positions))
			for _, dp := range defDoc.Positions {
				id := strings.TrimSpace(dp.ID)
				if _, taken := byID[id]; taken || id == "" || !dp.hasBody() {
					continue
				}
				byID[id] = dp.Descriptions
			}
			for i := range parsed {
				if !parsed[i].pos.hasBody() {
					if descs, ok := byID[parsed[i].cand.id]; ok {
						parsed[i].pos.Descriptions = descs
						parsed[i].post.Description = parsed[i].pos.description(parsed[i].cand.remote, parsed[i].cand.hybrid)
					}
				}
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("personio %q: %w", b.Token, err)
		}
	} else if ctx.Err() != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, ctx.Err())
	}

	var needIdx []int
	var needCands []candidate
	for i := range parsed {
		if !parsed[i].pos.hasBody() {
			needIdx = append(needIdx, i)
			needCands = append(needCands, parsed[i].cand)
		}
	}

	if len(needIdx) == 0 {
		if s.opt != nil && s.opt.Report != nil {
			s.opt.Report(b, srcutil.DetailStats{Listed: len(parsed)})
		}
		out := make([]posting.Posting, len(parsed))
		for i, r := range parsed {
			out[i] = r.post
		}
		return out, nil
	}

	slots, err := s.runDetailStep(ctx, b, h, needCands, len(parsed), seen)
	if err != nil {
		return nil, err
	}
	resolved := make(map[int]*posting.Posting, len(needIdx))
	for k, origIdx := range needIdx {
		resolved[origIdx] = slots[k]
	}
	out := make([]posting.Posting, 0, len(parsed))
	for i, r := range parsed {
		if p, needed := resolved[i]; needed {
			if p != nil {
				out = append(out, *p)
			}
			continue
		}
		out = append(out, r.post)
	}
	return out, nil
}

func (s *source) listSearchJSON(ctx context.Context, b sources.Board, h string) ([]posting.Posting, error) {
	var rawJobs []searchJob
	if err := srcutil.GetJSONLimit(ctx, s.d, searchURL(h), maxSearchBody, &rawJobs); err != nil {
		if errors.Is(err, ErrBoardNotFound) {
			return nil, fmt.Errorf("personio %q: %w (neither XML feed nor search.json found)", b.Token, ErrBoardNotFound)
		}
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	if rawJobs == nil {
		return nil, fmt.Errorf("personio %q: search.json payload is not a JSON array", b.Token)
	}
	if err := srcutil.CheckCount(len(rawJobs)); err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	seen := s.now()
	cands := make([]candidate, 0, len(rawJobs))
	keys := make(map[posting.Key]int, len(rawJobs))
	rows := srcutil.NewRows(ctx, b, len(rawJobs))
	for i, j := range rawJobs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c, err := j.toCandidate(b, h)
		if err != nil {
			if ferr := rows.Bad(err); ferr != nil {
				return nil, fmt.Errorf("personio %q: job %d: %w", b.Token, i, ferr)
			}
			continue
		}
		if prev, dup := keys[c.key]; dup {
			return nil, fmt.Errorf("personio %q: jobs %d and %d share key %s", b.Token, prev, i, c.key)
		}
		keys[c.key] = i
		cands = append(cands, c)
	}
	if err := rows.Done(); err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	if len(cands) == 0 {
		if s.opt != nil && s.opt.Report != nil {
			s.opt.Report(b, srcutil.DetailStats{Listed: 0})
		}
		return []posting.Posting{}, nil
	}
	slots, err := s.runDetailStep(ctx, b, h, cands, len(cands), seen)
	if err != nil {
		return nil, err
	}
	return srcutil.Postings(slots), nil
}

func (s *source) runDetailStep(ctx context.Context, b sources.Board, h string, cands []candidate, totalListed int, seen time.Time) ([]*posting.Posting, error) {
	hasStored := s.opt != nil && s.opt.Stored != nil
	stored := map[posting.Key]posting.Posting{}
	if hasStored {
		for _, p := range s.opt.Stored(b) {
			stored[p.Key] = p
		}
	}
	plan := make([]srcutil.DetailRow, len(cands))
	for i, c := range cands {
		_, ok := stored[c.key]
		plan[i] = srcutil.DetailRow{
			ID:       c.id,
			Stored:   ok,
			Unusable: ok && s.opt != nil && srcutil.Marked(s.opt.Unusable, c.key),
		}
		if !ok && s.opt != nil && s.opt.DropListed != nil {
			plan[i].Drop = s.opt.DropListed(c.listedPosting())
		}
	}
	pl := srcutil.PlanDetails(plan, srcutil.Day(seen), MaxDetails)
	if !hasStored && pl.Deferred > 0 {
		return nil, fmt.Errorf("personio %q: %w: %d postings need a detail request each, over %d",
			b.Token, srcutil.ErrTooManyPostings, pl.New+pl.Deferred, MaxDetails)
	}
	st := srcutil.DetailStats{Listed: totalListed, Deferred: pl.Deferred, Prefiltered: pl.Prefiltered}
	if s.opt != nil && s.opt.Report != nil {
		defer func() { s.opt.Report(b, st) }()
	}
	pace := &srcutil.Pacer{Every: paceEvery, Budget: MaxDetails * paceEvery, Sleep: s.wait}
	res, err := srcutil.DetailStep{
		Board:    b,
		Rows:     len(cands),
		Plan:     pl,
		CanDefer: hasStored,
		Host:     h,
		Fetch: func(ctx context.Context, i int) (*posting.Posting, error) {
			return s.fetchDetail(ctx, pace, b, h, cands[i], seen)
		},
		Reuse: func(i int) posting.Posting {
			p := stored[cands[i].key]
			p.SeenAt = seen
			return p
		},
		Gone: errDetailGone,
		GoneErr: func(gone, fetch int) error {
			return fmt.Errorf("personio %q: %d of %d job details are gone; the detail endpoint is not answering", b.Token, gone, fetch)
		},
		FetchErr: func(i int, err error) error {
			return fmt.Errorf("personio %q: job %s: %w", b.Token, cands[i].id, err)
		},
		DoneErr: func(err error) error { return fmt.Errorf("personio %q: %w", b.Token, err) },
	}.Run(ctx)
	st = res.Stats(totalListed, pl.Deferred, pl.Prefiltered)
	if err != nil {
		return nil, err
	}
	return res.Slots, nil
}

// hasBody reports whether any of the position's parts has text once its
// markup is dropped.
func (pos position) hasBody() bool {
	for _, d := range pos.Descriptions {
		if strings.TrimSpace(htmltext.Text(d.Value, 256)) != "" {
			return true
		}
	}
	return false
}

func (pos position) toPosting(b sources.Board, h string, seen time.Time) (posting.Posting, candidate, error) {
	id := strings.TrimSpace(pos.ID)
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return posting.Posting{}, candidate{}, fmt.Errorf("id %q is not a number", id)
	}
	key, err := posting.PersonioKey(b.Token, id)
	if err != nil {
		return posting.Posting{}, candidate{}, err
	}
	if !strings.HasPrefix(string(key), b.KeyPrefix()) {
		return posting.Posting{}, candidate{}, fmt.Errorf("key %q is outside %q", key, b.KeyPrefix())
	}
	title := srcutil.Title(pos.Name)
	if title == "" {
		return posting.Posting{}, candidate{}, errors.New("empty name")
	}
	posted, err := srcutil.ParseTime("createdAt", strings.TrimSpace(pos.CreatedAt))
	if err != nil {
		return posting.Posting{}, candidate{}, err
	}
	company := strings.TrimSpace(b.Company)
	if company == "" {
		company = srcutil.Title(pos.Subcompany)
	}
	offices := append([]string{pos.Office}, pos.AdditionalOffices...)
	remote, hybrid := officeSite(offices)
	location := srcutil.JoinDistinct("; ", offices...)
	dept := srcutil.Title(pos.Department)
	jobURL := "https://" + h + "/job/" + id
	desc := pos.description(remote, hybrid)
	p := posting.Posting{
		Key:         key,
		ATS:         posting.Personio,
		Company:     company,
		Title:       title,
		Location:    location,
		Remote:      remote,
		Department:  dept,
		URL:         jobURL,
		PostedAt:    posted.UTC(),
		Description: desc,
		SeenAt:      seen,
	}
	cand := candidate{
		id:             id,
		key:            key,
		company:        company,
		title:          title,
		location:       location,
		remote:         remote,
		hybrid:         hybrid,
		department:     dept,
		schedule:       pos.Schedule,
		employmentType: pos.EmploymentType,
		seniority:      pos.Seniority,
		postedAt:       posted.UTC(),
		url:            jobURL,
		fallbackDesc:   desc,
	}
	return p, cand, nil
}

func (j searchJob) toCandidate(b sources.Board, h string) (candidate, error) {
	id := strings.TrimSpace(string(j.ID))
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return candidate{}, fmt.Errorf("id %q is not a number", id)
	}
	key, err := posting.PersonioKey(b.Token, id)
	if err != nil {
		return candidate{}, err
	}
	if !strings.HasPrefix(string(key), b.KeyPrefix()) {
		return candidate{}, fmt.Errorf("key %q is outside %q", key, b.KeyPrefix())
	}
	title := srcutil.Title(j.Name)
	if title == "" {
		return candidate{}, errors.New("empty name")
	}
	createdRaw := strings.TrimSpace(j.CreatedAt)
	if createdRaw == "" {
		createdRaw = strings.TrimSpace(j.CreatedAtCamel)
	}
	posted, err := parseSearchTime("created_at", createdRaw)
	if err != nil {
		return candidate{}, err
	}
	company := strings.TrimSpace(b.Company)
	if company == "" {
		company = srcutil.Title(j.Subcompany)
	}
	offices := []string{j.Office}
	offices = append(offices, j.AdditionalOffices...)
	offices = append(offices, j.AdditionalCamel...)
	remote, hybrid := officeSite(offices)
	empType := j.EmploymentType
	if strings.TrimSpace(empType) == "" {
		empType = j.EmploymentCamel
	}
	return candidate{
		id:             id,
		key:            key,
		company:        company,
		title:          title,
		location:       srcutil.JoinDistinct("; ", offices...),
		remote:         remote,
		hybrid:         hybrid,
		department:     srcutil.Title(j.Department),
		schedule:       j.Schedule,
		employmentType: empType,
		seniority:      j.Seniority,
		postedAt:       posted,
		url:            "https://" + h + "/job/" + id,
	}, nil
}

func parseSearchTime(field, s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("sources: %s: unsupported timestamp %q", field, s)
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

// description is the position's parts as text, each under the name the feed
// gives it, led by a srcutil.RoleLine of its schedule, employment type,
// seniority and work site (srcutil.Lead, so the description cap never cuts it).
func (pos position) description(remote, hybrid bool) string {
	site := ""
	switch {
	case remote:
		site = "remote"
	case hybrid:
		site = "hybrid"
	}
	lead, room := srcutil.Lead(srcutil.RoleLine(srcutil.EmploymentType(pos.Schedule), srcutil.EmploymentType(pos.EmploymentType), pos.Seniority, site))
	parts := make([]srcutil.Section, len(pos.Descriptions))
	for i, d := range pos.Descriptions {
		parts[i] = srcutil.Section{Heading: d.Name, HTML: d.Value}
	}
	return lead + srcutil.Sections(room, parts...)
}
