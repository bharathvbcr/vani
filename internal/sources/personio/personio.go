// Package personio lists postings from a Personio career site through its XML
// feed (GET https://{token}.jobs.personio.com/xml?language=en).
//
// One request lists the whole board with each position's body, as a
// <workzag-jobs> document of <position> elements, so there is no detail
// request. The bare feed is locale-gated and leaves the body of a position
// that is not published in the site's default language empty; language=en asks
// for the English text. When a listed position has no English body, one more
// request reads the bare feed (GET https://{token}.jobs.personio.com/xml) and
// lends each such position its default-locale body, matched by id; the
// listing itself (ids, titles, offices) stays the English feed's. That request
// only adds text: when it fails or lacks the position, the position is listed
// with its role line only, as before. The feed carries no URL, so the posting URL is the position's
// own page, https://{token}.jobs.personio.com/job/{id}. A tenant can switch
// its XML feed off, and it then answers 404 like a board that does not exist.
// The feed has no remote flag: the offices' names ("Remote - Germany",
// "Hybrid - London") are what says where the work is done.
//
// language=en changes the bodies, not the listing: on deskbird (3 positions)
// and epa (1), /xml and /xml?language=en listed the same ids, and deskbird's
// bare feed carried 2.4 KB against 20.8 KB with English bodies (GET 2026-10-27).
// A site with positions in no English version was not checked.
//
// robots.txt of deskbird.jobs.personio.com (GET 2026-10-27) is "User-agent: *"
// and "Allow: /". The document is read with encoding/xml, which loads no
// external entity or DTD.
package personio

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// ErrBoardNotFound is returned when Personio has no such site, or the site has
// its XML feed switched off.
var ErrBoardNotFound = srcutil.ErrBoardNotFound

const feedAccept = "application/xml, text/xml"

// maxFeedBody caps one feed. A feed of a few hundred positions with full
// bodies is a few megabytes; 16 MiB still refuses a document that would take
// the whole-board cap.
var maxFeedBody int64 = 16 << 20

type source struct {
	d   egress.Doer
	now func() time.Time
}

// New returns the Personio source, sending requests through d.
func New(d egress.Doer) sources.Source { return &source{d: d, now: time.Now} }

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
			err = fmt.Errorf("%w (no such site, or its XML feed is switched off)", err)
		}
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	var doc feedDoc
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	if err := srcutil.CheckCount(len(doc.Positions)); err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	seen := s.now()
	out := make([]posting.Posting, 0, len(doc.Positions))
	keys := make(map[posting.Key]int, len(doc.Positions))
	from := make([]int, 0, len(doc.Positions)) // from[j]: the position out[j] was read from
	rows := srcutil.NewRows(ctx, b, len(doc.Positions))
	for i, pos := range doc.Positions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p, err := pos.posting(b, h, seen)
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
		out = append(out, p)
		from = append(from, i)
	}
	lent, err := s.lendDefaultLocaleBodies(ctx, h, doc.Positions, from)
	if err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	for _, j := range lent {
		pos := doc.Positions[from[j]]
		out[j].Description = pos.description(officeSite(append([]string{pos.Office}, pos.AdditionalOffices...)))
	}
	if err := rows.Done(); err != nil {
		return nil, fmt.Errorf("personio %q: %w", b.Token, err)
	}
	return out, nil
}

func (pos position) posting(b sources.Board, h string, seen time.Time) (posting.Posting, error) {
	id := strings.TrimSpace(pos.ID)
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return posting.Posting{}, fmt.Errorf("id %q is not a number", id)
	}
	key, err := posting.PersonioKey(b.Token, id)
	if err != nil {
		return posting.Posting{}, err
	}
	if !strings.HasPrefix(string(key), b.KeyPrefix()) {
		return posting.Posting{}, fmt.Errorf("key %q is outside %q", key, b.KeyPrefix())
	}
	title := srcutil.Title(pos.Name)
	if title == "" {
		return posting.Posting{}, errors.New("empty name")
	}
	posted, err := srcutil.ParseTime("createdAt", strings.TrimSpace(pos.CreatedAt))
	if err != nil {
		return posting.Posting{}, err
	}
	company := strings.TrimSpace(b.Company)
	if company == "" {
		company = srcutil.Title(pos.Subcompany)
	}
	offices := append([]string{pos.Office}, pos.AdditionalOffices...)
	remote, hybrid := officeSite(offices)
	return posting.Posting{
		Key:         key,
		ATS:         posting.Personio,
		Company:     company,
		Title:       title,
		Location:    srcutil.JoinDistinct("; ", offices...),
		Remote:      remote,
		Department:  srcutil.Title(pos.Department),
		URL:         "https://" + h + "/job/" + id,
		PostedAt:    posted.UTC(),
		Description: pos.description(remote, hybrid),
		SeenAt:      seen,
	}, nil
}

// lendDefaultLocaleBodies gives each listed position (positions[listed[j]])
// with no body the body its id has in the site's default-locale feed, and
// returns the j it lent one to. It asks for that feed only when some listed
// position needs it, and only once. The request adds text and nothing else, so
// any failure of it but the run's own cancellation leaves the positions as
// they were; the only error it returns is ctx's.
func (s *source) lendDefaultLocaleBodies(ctx context.Context, h string, positions []position, listed []int) ([]int, error) {
	var need []int
	for j, i := range listed {
		if !positions[i].hasBody() {
			need = append(need, j)
		}
	}
	if len(need) == 0 {
		return nil, nil
	}
	raw, err := srcutil.GetBodyLimit(ctx, s.d, defaultFeedURL(h), feedAccept, maxFeedBody)
	if err != nil {
		return nil, ctx.Err()
	}
	var doc feedDoc
	if xml.Unmarshal(raw, &doc) != nil || srcutil.CheckCount(len(doc.Positions)) != nil {
		return nil, ctx.Err()
	}
	bodies := make(map[string][]description, len(doc.Positions))
	for _, pos := range doc.Positions {
		id := strings.TrimSpace(pos.ID)
		if _, taken := bodies[id]; taken || id == "" || !pos.hasBody() {
			continue
		}
		bodies[id] = pos.Descriptions
	}
	var lent []int
	for _, j := range need {
		pos := &positions[listed[j]]
		if d, ok := bodies[strings.TrimSpace(pos.ID)]; ok {
			pos.Descriptions = d
			lent = append(lent, j)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return lent, nil
}

// hasBody reports whether any of the position's parts has text once its
// markup is dropped.
func (pos position) hasBody() bool {
	for _, d := range pos.Descriptions {
		if strings.TrimSpace(htmltext.Text(d.Value, utf8.UTFMax)) != "" {
			return true
		}
	}
	return false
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
