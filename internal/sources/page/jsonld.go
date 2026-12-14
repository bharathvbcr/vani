package page

import (
	"net/url"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/jsonld"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// jobPosting is the subset of a schema.org JobPosting Vani reads. Every field
// is optional: sites omit them freely and write null for what they lack.
type jobPosting struct {
	title        string
	description  string
	company      string
	location     string
	remote       bool
	postedAt     time.Time
	validThrough time.Time // first instant it is no longer valid; zero when absent or unparseable
}

const (
	maxJSONLDDepth      = jsonld.MaxDepth
	maxJSONLDParseDepth = jsonld.MaxParseDepth
)

// findJobPosting chooses the JobPosting for pageURL, which is already in
// posting.CanonicalURL form (empty matches nothing). A block that is not valid
// JSON is skipped: the page still loaded, so the caller falls back to the page
// title rather than failing the board.
//
// Among nodes whose url or sameAs is this page, the first unexpired one in
// document order is used. When every such node is expired, that expired
// posting is returned so the caller can omit the page. When none name this
// page, a single JobPosting that has neither url nor sameAs is used, and
// anything else is left unread so a sibling's title or expiry cannot apply.
func findJobPosting(pageURL string, blocks []string, now time.Time) (jobPosting, bool) {
	return selectJobPosting(pageURL, jsonld.ExtractBlocks(blocks), now)
}

func selectJobPosting(pageURL string, nodes []jsonld.JobPosting, now time.Time) (jobPosting, bool) {
	var matched, bare []jsonld.JobPosting
	others := 0
	for _, n := range nodes {
		refs := n.Refs()
		if len(refs) == 0 {
			bare = append(bare, n)
			continue
		}
		if refsMatch(pageURL, refs) {
			matched = append(matched, n)
			continue
		}
		others++
	}
	if len(matched) > 0 {
		first := readJobPosting(matched[0])
		for _, n := range matched {
			jp := readJobPosting(n)
			if !jp.expired(now) {
				return jp, true
			}
		}
		return first, true
	}
	if others == 0 && len(bare) == 1 {
		return readJobPosting(bare[0]), true
	}
	return jobPosting{}, false
}

func refsMatch(pageURL string, refs []string) bool {
	for _, ref := range refs {
		if samePage(pageURL, ref) {
			return true
		}
	}
	return false
}

// samePage reports whether raw names pageCanon. pageCanon is the canonical
// page URL. raw is compared through upgradeHTTP and posting.CanonicalURL, so
// the differences that package already folds (http on the default port, a
// trailing slash, a fragment, utm query keys, host case) match. A path prefix
// does not: the canonical strings must be equal.
func samePage(pageCanon, raw string) bool {
	if pageCanon == "" {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	upgradeHTTP(u)
	canon, err := posting.CanonicalURL(u.String())
	if err != nil {
		return false
	}
	return canon == pageCanon
}

func readJobPosting(n jsonld.JobPosting) jobPosting {
	var jp jobPosting
	jp.title = htmltext.Text(n.Title, 300)
	jp.description = description(strings.TrimSpace(n.Description))
	jp.company = htmltext.Text(n.HiringOrganization, 200)
	jp.location = locations(n.Locations)
	jp.remote = n.IsRemote()
	jp.postedAt, _ = parseDate(n.DatePosted)
	vt, dateOnly := parseDate(n.ValidThrough)
	if dateOnly {
		vt = vt.AddDate(0, 0, 1) // a bare date is valid through the end of that day
	}
	jp.validThrough = vt
	return jp
}

// description reduces the posting's HTML to text. Some sites escape the markup
// a second time ("&lt;p&gt;"), which would otherwise surface as literal tags.
func description(s string) string {
	if !strings.Contains(s, "<") && strings.Contains(s, "&lt;") {
		s = unescapeOnce(s)
	}
	return htmltext.Text(s, srcutil.MaxDescription)
}

func unescapeOnce(s string) string {
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&", "&quot;", `"`, "&#39;", "'").Replace(s)
}

const maxPlaces = 10

// locations renders jobLocation places as "Locality, Region, Country" per
// place, joined with "; ".
func locations(places []jsonld.Place) string {
	var out []string
	seen := map[string]bool{}
	for i, p := range places {
		if i >= maxPlaces {
			break
		}
		s := place(p)
		if s == "" || seen[strings.ToLower(s)] {
			continue
		}
		seen[strings.ToLower(s)] = true
		out = append(out, s)
	}
	return htmltext.Plain(strings.Join(out, "; "), 400)
}

func place(pl jsonld.Place) string {
	if s := address(pl); s != "" {
		return s
	}
	if pl.AddressText != "" {
		return pl.AddressText
	}
	return pl.Name
}

// address renders a PostalAddress as "Locality, Region, Country".
func address(pl jsonld.Place) string {
	var parts []string
	have := map[string]bool{}
	for _, part := range []string{pl.Address.Locality, pl.Address.Region, pl.Address.Country} {
		// Many sites already put the country inside the locality ("London,
		// United Kingdom"); do not repeat a whole comma-separated segment.
		if part == "" || have[strings.ToLower(part)] {
			continue
		}
		parts = append(parts, part)
		for _, seg := range strings.Split(part, ",") {
			have[strings.ToLower(strings.TrimSpace(seg))] = true
		}
		have[strings.ToLower(part)] = true
	}
	return strings.Join(parts, ", ")
}

// parseDate delegates to jsonld.ParseDateKind, returning the zero time when
// absent or unparseable.
func parseDate(s string) (t time.Time, dateOnly bool) {
	t, dateOnly, _ = jsonld.ParseDateKind(s)
	return t, dateOnly
}

// expired reports whether validThrough is known and past at now. An absent or
// unparseable value keeps the posting.
func (jp jobPosting) expired(now time.Time) bool {
	return !jp.validThrough.IsZero() && jp.validThrough.Before(now)
}
