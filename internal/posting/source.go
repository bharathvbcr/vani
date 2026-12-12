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

type aggregatorHost struct {
	domain  string // lowercase registrable host, e.g. "linkedin.com"
	slug    string // legacy host with '.' replaced by '-'
	dotSlug string // dot-boundary host with '.' replaced by '--', matching scrapeToken
	name    string // display Source.Name, e.g. "LinkedIn"
}

func aggHost(domain, name string) aggregatorHost {
	return aggregatorHost{
		domain:  domain,
		slug:    strings.ReplaceAll(domain, ".", "-"),
		dotSlug: strings.ReplaceAll(domain, ".", "--"),
		name:    name,
	}
}

// aggregatorHosts is the single registry of multi-employer job sites whose
// browser-scraped pages are attributed to the job board rather than an
// employer, and whose pages Vani does not fetch on a schedule. Subdomains of
// each domain match too (extension/src/jobsites.ts names the same sites).
var aggregatorHosts = []aggregatorHost{
	aggHost("linkedin.com", "LinkedIn"),
	aggHost("wellfound.com", "Wellfound"),
	aggHost("dice.com", "Dice"),
	aggHost("naukri.com", "Naukri"),
	aggHost("naukrigulf.com", "Naukri"),
	// Indeed (.com + regional ccTLDs)
	aggHost("indeed.com", "Indeed"),
	aggHost("indeed.co.uk", "Indeed"),
	aggHost("indeed.ca", "Indeed"),
	aggHost("indeed.co.in", "Indeed"),
	aggHost("indeed.com.au", "Indeed"),
	aggHost("indeed.de", "Indeed"),
	aggHost("indeed.fr", "Indeed"),
	aggHost("indeed.ie", "Indeed"),
	aggHost("indeed.nl", "Indeed"),
	aggHost("indeed.es", "Indeed"),
	aggHost("indeed.it", "Indeed"),
	aggHost("indeed.co.jp", "Indeed"),
	aggHost("indeed.com.sg", "Indeed"),
	aggHost("indeed.com.br", "Indeed"),
	aggHost("indeed.com.mx", "Indeed"),
	aggHost("indeed.ch", "Indeed"),
	aggHost("indeed.be", "Indeed"),
	aggHost("indeed.at", "Indeed"),
	aggHost("indeed.pl", "Indeed"),
	aggHost("indeed.se", "Indeed"),
	// Glassdoor (.com + regional ccTLDs)
	aggHost("glassdoor.com", "Glassdoor"),
	aggHost("glassdoor.co.in", "Glassdoor"),
	aggHost("glassdoor.co.uk", "Glassdoor"),
	aggHost("glassdoor.ca", "Glassdoor"),
	aggHost("glassdoor.com.au", "Glassdoor"),
	aggHost("glassdoor.sg", "Glassdoor"),
	aggHost("glassdoor.de", "Glassdoor"),
	aggHost("glassdoor.fr", "Glassdoor"),
	aggHost("glassdoor.ie", "Glassdoor"),
	// ZipRecruiter (.com + regional ccTLDs)
	aggHost("ziprecruiter.com", "ZipRecruiter"),
	aggHost("ziprecruiter.co.uk", "ZipRecruiter"),
	aggHost("ziprecruiter.ca", "ZipRecruiter"),
	aggHost("ziprecruiter.com.au", "ZipRecruiter"),
	aggHost("ziprecruiter.co.nz", "ZipRecruiter"),
	// Monster (.com + regional ccTLDs)
	aggHost("monster.com", "Monster"),
	aggHost("monster.co.uk", "Monster"),
	aggHost("monster.ca", "Monster"),
	aggHost("monster.co.in", "Monster"),
	aggHost("monster.de", "Monster"),
	aggHost("monster.fr", "Monster"),
	aggHost("monster.nl", "Monster"),
	aggHost("monster.ie", "Monster"),
	aggHost("monster.es", "Monster"),
	aggHost("monster.it", "Monster"),
	aggHost("monster.be", "Monster"),
	aggHost("monster.ch", "Monster"),
	aggHost("monster.at", "Monster"),
	aggHost("monster.se", "Monster"),
	aggHost("monster.com.sg", "Monster"),
	aggHost("monster.com.hk", "Monster"),
	aggHost("monster.com.my", "Monster"),
	aggHost("monster.com.ph", "Monster"),
	// SimplyHired (.com + regional ccTLDs)
	aggHost("simplyhired.com", "SimplyHired"),
	aggHost("simplyhired.co.uk", "SimplyHired"),
	aggHost("simplyhired.ca", "SimplyHired"),
	aggHost("simplyhired.co.in", "SimplyHired"),
	aggHost("simplyhired.com.au", "SimplyHired"),
	aggHost("simplyhired.de", "SimplyHired"),
	aggHost("simplyhired.fr", "SimplyHired"),
	aggHost("simplyhired.ie", "SimplyHired"),
	aggHost("simplyhired.nl", "SimplyHired"),
	aggHost("simplyhired.es", "SimplyHired"),
	aggHost("simplyhired.it", "SimplyHired"),
	aggHost("simplyhired.co.jp", "SimplyHired"),
	aggHost("simplyhired.com.br", "SimplyHired"),
	aggHost("simplyhired.com.mx", "SimplyHired"),
	aggHost("simplyhired.se", "SimplyHired"),
	aggHost("simplyhired.ch", "SimplyHired"),
	aggHost("simplyhired.be", "SimplyHired"),
	aggHost("simplyhired.at", "SimplyHired"),
	aggHost("simplyhired.pl", "SimplyHired"),
}

// legacySafeSubdomainPrefixes are subdomain labels recognized on legacy
// single-hyphen scrape keys (before scrapeToken encoded DNS dots as "--").
// Ambiguous words like "my" (e.g. my-dice.com) are intentionally excluded.
var legacySafeSubdomainPrefixes = map[string]bool{
	"www": true, "jobs": true, "m": true, "mobile": true,
	"uk": true, "in": true, "ca": true, "au": true,
	"de": true, "fr": true, "es": true, "it": true,
	"nl": true, "sg": true, "ie": true, "jp": true,
	"br": true, "mx": true, "ch": true, "be": true,
	"at": true, "pl": true, "se": true, "nz": true,
	"us": true, "hk": true, "ph": true, "za": true,
	"kr": true, "ae": true,
}

// IsAggregatorHost reports whether host is one of the known multi-employer job
// sites or a subdomain of one.
func IsAggregatorHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return false
	}
	for _, a := range aggregatorHosts {
		if host == a.domain || strings.HasSuffix(host, "."+a.domain) {
			return true
		}
	}
	return false
}

// aggregatorScrapeSource returns the board Source for slug (a scrape token with
// ScrapeSuffix removed), or the zero Source when slug does not match any
// registered aggregator domain or subdomain.
func aggregatorScrapeSource(slug string) Source {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if slug == "" {
		return Source{}
	}
	if strings.Contains(slug, "--") {
		for _, a := range aggregatorHosts {
			if slug == a.dotSlug || strings.HasSuffix(slug, "--"+a.dotSlug) {
				return Source{Name: a.name}
			}
		}
		return Source{}
	}
	for _, a := range aggregatorHosts {
		if slug == a.slug {
			return Source{Name: a.name}
		}
		if prefix, ok := strings.CutSuffix(slug, "-"+a.slug); ok && legacySafeSubdomainPrefixes[prefix] {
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
