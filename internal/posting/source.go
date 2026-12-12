package posting

import "strings"

// Source is where a job board that lists many employers got a posting, for
// display: its name, and the note its terms ask a client to show beside its
// listings. It is the zero Source for an employer's own board (an ATS, a
// careers page or a feed), which needs no attribution.
type Source struct {
	// Name is the board's name as shown ("Dice").
	Name string
	// Note is the board's terms in one line, shown once wherever its rows
	// are; "" when it asks for no more than its name and a link back.
	Note string
}

// The notes the boards' terms ask for (docs/LEGAL.md).
const (
	// diceNote is Dice's AI disclosure: its MCP server's search tool asks a
	// client presenting its results to say they were retrieved with AI.
	diceNote = "Dice listings were retrieved through Dice's AI job-search server; check every detail with the employer before you apply."
	// adzunaNote is Adzuna's attribution for personal use of its API.
	adzunaNote = "Jobs by Adzuna (the Adzuna API, adzuna.com)."
)

// ScrapeSuffix ends the board token of jobs ingested from browser scrapes
// (cmd/vani scrapeToken) or through skills/indeed-to-vani.
const ScrapeSuffix = "-scrape"

// AggregatorScrapePrefix marks newly ingested browser-scrape tokens whose
// exact parsed host matched IsAggregatorHost. EmployerScrapePrefix marks
// non-aggregator hosts whose slug would otherwise collide with a legacy
// aggregator subdomain pattern (such as "www-dice.com").
const (
	AggregatorScrapePrefix = "agg-"
	EmployerScrapePrefix   = "emp-"
)

type aggregatorHost struct {
	domain string // lowercase registrable host, e.g. "linkedin.com"
	slug   string // host with '.' replaced by '-', matching scrapeToken
	name   string // display Source.Name, e.g. "LinkedIn"
}

// aggregatorHosts is the single registry of multi-employer job sites whose
// browser-scraped pages are attributed to the job board rather than an
// employer, and whose pages Vani does not fetch on a schedule. Subdomains of
// each domain match too (extension/src/jobsites.ts names the same sites).
var aggregatorHosts = []aggregatorHost{
	{domain: "linkedin.com", slug: "linkedin-com", name: "LinkedIn"},
	{domain: "indeed.com", slug: "indeed-com", name: "Indeed"},
	{domain: "glassdoor.com", slug: "glassdoor-com", name: "Glassdoor"},
	{domain: "ziprecruiter.com", slug: "ziprecruiter-com", name: "ZipRecruiter"},
	{domain: "wellfound.com", slug: "wellfound-com", name: "Wellfound"},
	{domain: "dice.com", slug: "dice-com", name: "Dice"},
	{domain: "monster.com", slug: "monster-com", name: "Monster"},
	{domain: "simplyhired.com", slug: "simplyhired-com", name: "SimplyHired"},
	{domain: "naukri.com", slug: "naukri-com", name: "Naukri"},
	{domain: "glassdoor.co.in", slug: "glassdoor-co-in", name: "Glassdoor"},
	{domain: "glassdoor.co.uk", slug: "glassdoor-co-uk", name: "Glassdoor"},
	{domain: "glassdoor.ca", slug: "glassdoor-ca", name: "Glassdoor"},
	{domain: "glassdoor.com.au", slug: "glassdoor-com-au", name: "Glassdoor"},
	{domain: "glassdoor.sg", slug: "glassdoor-sg", name: "Glassdoor"},
	{domain: "glassdoor.de", slug: "glassdoor-de", name: "Glassdoor"},
	{domain: "glassdoor.fr", slug: "glassdoor-fr", name: "Glassdoor"},
	{domain: "glassdoor.ie", slug: "glassdoor-ie", name: "Glassdoor"},
}

// legacyAggregatorSubdomains are the known subdomain prefixes recognized on
// legacy pg:*-scrape:* keys already stored on disk without AggregatorScrapePrefix.
// Restricting legacy suffix matching to known aggregator subdomains prevents
// employer domains like acme-dice.com or acme-monster.com from being
// misclassified as job boards.
var legacyAggregatorSubdomains = map[string]bool{
	"www": true, "jobs": true, "m": true, "mobile": true, "app": true, "apply": true, "careers": true,
	"in": true, "uk": true, "ca": true, "de": true, "fr": true, "au": true, "sg": true, "ie": true,
	"us": true, "eu": true, "jp": true, "nl": true, "br": true, "es": true, "it": true, "se": true,
	"ch": true, "pl": true, "mx": true, "za": true, "nz": true, "hk": true, "tw": true, "kr": true,
	"cn": true, "ar": true, "cl": true, "co": true, "pe": true, "at": true, "be": true, "dk": true,
	"fi": true, "pt": true, "cz": true, "hu": true, "ro": true, "gr": true, "tr": true, "il": true,
	"ae": true, "sa": true, "ph": true, "id": true, "th": true, "vn": true, "pk": true, "ng": true,
	"eg": true, "ke": true,
}

func matchAggregatorHost(host string) (aggregatorHost, bool) {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return aggregatorHost{}, false
	}
	for _, a := range aggregatorHosts {
		if host == a.domain || strings.HasSuffix(host, "."+a.domain) {
			return a, true
		}
	}
	return aggregatorHost{}, false
}

// AggregatorHostSource returns the board Source for an exact host or subdomain
// in aggregatorHosts, or the zero Source otherwise.
func AggregatorHostSource(host string) Source {
	if a, ok := matchAggregatorHost(host); ok {
		return Source{Name: a.name}
	}
	return Source{}
}

// AggregatorCanonicalSlug returns the canonical domain slug (e.g. "dice-com")
// for host when IsAggregatorHost(host) is true.
func AggregatorCanonicalSlug(host string) (string, bool) {
	if a, ok := matchAggregatorHost(host); ok {
		return a.slug, true
	}
	return "", false
}

// IsAggregatorHost reports whether host is one of the known multi-employer job
// sites or a subdomain of one.
func IsAggregatorHost(host string) bool {
	_, ok := matchAggregatorHost(host)
	return ok
}

// aggregatorScrapeSource returns the board Source for slug (a scrape token with
// ScrapeSuffix removed), or the zero Source when slug does not match any
// registered aggregator domain or subdomain.
//
// Newly ingested aggregator scrapes carry AggregatorScrapePrefix (set only
// after exact IsAggregatorHost verification) and non-aggregator collisions
// carry EmployerScrapePrefix. Legacy unprefixed keys already on disk match only
// an exact apex domain slug or a known aggregator subdomain prefix, so employer
// domains ending in hyphenated aggregator names (e.g. acme-dice.com) stay in
// employer tier.
func aggregatorScrapeSource(slug string) Source {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if slug == "" || strings.HasPrefix(slug, EmployerScrapePrefix) {
		return Source{}
	}
	if rest, prefixed := strings.CutPrefix(slug, AggregatorScrapePrefix); prefixed {
		if rest == "" {
			return Source{}
		}
		for _, a := range aggregatorHosts {
			if rest == a.slug || strings.HasSuffix(rest, "-"+a.slug) {
				return Source{Name: a.name}
			}
		}
		return Source{}
	}
	for _, a := range aggregatorHosts {
		if slug == a.slug {
			return Source{Name: a.name}
		}
		if prefix, ok := strings.CutSuffix(slug, "-"+a.slug); ok && legacyAggregatorSubdomains[prefix] {
			return Source{Name: a.name}
		}
	}
	return Source{}
}

// IsAggregatorScrapeSlug reports whether slug (a scrape token without
// ScrapeSuffix) matches a known aggregator host or subdomain.
func IsAggregatorScrapeSlug(slug string) bool {
	return aggregatorScrapeSource(slug).Name != ""
}

// IsScrapeKey reports whether k is a browser-scraped posting key
// (pg:*-scrape:*).
func IsScrapeKey(k Key) bool {
	if k.ATS() != Page {
		return false
	}
	parts := strings.SplitN(string(k), ":", 3)
	return len(parts) == 3 && strings.HasSuffix(strings.ToLower(parts[1]), ScrapeSuffix)
}

// SourceOf is k's Source: the job board behind a job-board key (hm, ro, zr,
// dc, ad) or a scraped aggregator key (pg:*-scrape:* matching aggregatorHosts),
// else the zero Source.
func SourceOf(k Key) Source {
	switch k.ATS() {
	case Himalayas:
		return Source{Name: "Himalayas"}
	case RemoteOK:
		return Source{Name: "Remote OK"}
	case ZipRecruiter:
		return Source{Name: "ZipRecruiter"}
	case Dice:
		return Source{Name: "Dice", Note: diceNote}
	case Adzuna:
		return Source{Name: "Adzuna", Note: adzunaNote}
	case Page:
		if parts := strings.SplitN(string(k), ":", 3); len(parts) == 3 {
			tok := strings.ToLower(parts[1])
			if strings.HasSuffix(tok, ScrapeSuffix) {
				return aggregatorScrapeSource(strings.TrimSuffix(tok, ScrapeSuffix))
			}
		}
	}
	return Source{}
}

// SourceNotes is the distinct notes of keys' sources, in a fixed order (the
// order the boards are listed in SourceOf), so a page that shows rows from a
// board that asks for a note shows it once.
func SourceNotes(keys []Key) []string {
	have := map[string]bool{}
	for _, k := range keys {
		if n := SourceOf(k).Note; n != "" {
			have[n] = true
		}
	}
	var out []string
	for _, n := range []string{diceNote, adzunaNote} {
		if have[n] {
			out = append(out, n)
		}
	}
	return out
}
