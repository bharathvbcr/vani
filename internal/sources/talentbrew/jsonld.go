package talentbrew

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/jsonld"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// The page scan, the schema.org shapes and the date and pay readers are
// package jsonld's, shared with the Meta source. These names keep this
// package's own spelling of them.
type (
	stringList = jsonld.StringList
	ldPlace    = jsonld.Place
)

const (
	maxLDBlocks = jsonld.MaxBlocks
	maxTagLen   = jsonld.MaxTagLen
)

func ldBlocks(doc string) []string          { return jsonld.Blocks(doc) }
func controlToSpace(s string) string        { return jsonld.ControlToSpace(s) }
func isJobPosting(t stringList) bool        { return jsonld.IsJobPosting(t) }
func parseDate(s string) (time.Time, error) { return jsonld.ParseDate(s) }
func payLine(raw json.RawMessage) string    { return jsonld.PayLine(raw) }

// findJobPosting returns the first JobPosting node of the page that is for
// job id of the tenant's company on host: its url is https on host and ends
// /{company}/{id}. A block that is not valid JSON, is not a JobPosting, or is
// for another job (the url a hostile page text could copy is still checked
// here) is passed over; ok is false when none is left.
func findJobPosting(page, host, company, id string) (jsonld.JobPosting, bool) {
	for _, j := range jsonld.Extract(page) {
		for _, u := range j.URL {
			if sameJob(u, host, company, id) {
				return j, true
			}
		}
	}
	return jsonld.JobPosting{}, false
}

// sameJob reports whether raw is the address of job id of company on host.
func sameJob(raw, host, company, id string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), host) || u.Port() != "" || u.User != nil {
		return false
	}
	m := jobPath.FindStringSubmatch(u.EscapedPath())
	return m != nil && m[3] == company && m[4] == id
}

// toPosting builds the job's posting from its page. The URL is the sitemap's
// (the page's own url names the same job: sameJob).
func toPosting(j jsonld.JobPosting, b sources.Board, r row, key posting.Key, seen time.Time) (posting.Posting, error) {
	if !strings.HasPrefix(string(key), b.KeyPrefix()) {
		return posting.Posting{}, fmt.Errorf("key %q is outside %q", key, b.KeyPrefix())
	}
	title := line(j.Title)
	if title == "" {
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: empty title", ErrShape))
	}
	posted, err := parseDate(strings.TrimSpace(j.DatePosted))
	if err != nil {
		return posting.Posting{}, srcutil.MarkBadRow(fmt.Errorf("%w: %v", ErrShape, err))
	}
	loc, remote := places(j.Locations)
	remote = remote || j.IsRemote()
	flags := make([]string, 0, len(j.EmploymentType)+1)
	for _, e := range j.EmploymentType {
		flags = append(flags, srcutil.EmploymentType(e))
	}
	if remote {
		flags = append(flags, "remote")
	}
	lead, room := srcutil.Lead(payLine(j.BaseSalary), srcutil.RoleLine(flags...))
	return posting.Posting{
		Key:         key,
		ATS:         posting.TalentBrew,
		Company:     boardCompany(b, j.HiringOrganization),
		Title:       title,
		Location:    loc,
		Remote:      remote,
		URL:         r.loc,
		PostedAt:    posted,
		Description: lead + htmltext.Text(j.Description, room),
		SeenAt:      seen,
	}, nil
}

// places is the job's locations as one line, each "locality, region, country"
// without its empty parts, joined by "; ", at most maxPlaces. A place whose
// only part is the country "Remote" (TalentBrew's own marker, with no locality
// and no region) is no place: it sets remote instead. Intuit writes region and
// country in full ("California", "United States") and Citi as codes ("MH",
// "IN"); both are kept as written, except a region that is only digits (region).
func places(in []ldPlace) (loc string, remote bool) {
	var out []string
	seen := map[string]bool{}
	for _, p := range in {
		a := p.Address
		if line(a.Locality) == "" && line(a.Region) == "" && strings.EqualFold(line(a.Country), "remote") {
			remote = true
			continue
		}
		if len(out) >= maxPlaces {
			continue
		}
		p.Address.Region = region(a.Region)
		formatted := jsonld.FormatPlace(p)
		if formatted == "" {
			continue
		}
		key := strings.ToLower(formatted)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, formatted)
	}
	return strings.Join(out, "; "), remote
}

// region returns s unchanged unless its cleaned text is a bare number, in
// which case it returns "": Citi's outside the US and India are subdivision
// codes ("85" for Olsztyn, "11" for Seoul, "09" for Mexico City), which read
// as nothing in a location.
func region(s string) string {
	r := line(s)
	if r != "" && strings.Trim(r, "0123456789") == "" {
		return ""
	}
	return s
}
