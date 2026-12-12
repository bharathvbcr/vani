package posting

import (
	"net/url"
	"strings"
)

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

// AggregatorSourceForHost returns the board Source for an exact hostname (or
// subdomain of a registered aggregator in aggregatorHosts), or the zero Source
// for non-aggregator hosts (including employer domains ending in "-dice.com"
// or "-monster.com").
func AggregatorSourceForHost(host string) Source {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return Source{}
	}
	for _, a := range aggregatorHosts {
		if host == a.domain || strings.HasSuffix(host, "."+a.domain) {
			return Source{Name: a.name}
		}
	}
	return Source{}
}

// IsAggregatorHost reports whether host is one of the known multi-employer job
// sites or a subdomain of one.
func IsAggregatorHost(host string) bool {
	return AggregatorSourceForHost(host).Name != ""
}

// aggregatorScrapeSource returns the board Source for slug (a scrape token with
// ScrapeSuffix removed), or the zero Source when slug does not match any
// registered aggregator domain or subdomain.
func aggregatorScrapeSource(slug string) Source {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if slug == "" {
		return Source{}
	}
	for _, a := range aggregatorHosts {
		if slug == a.slug || strings.HasSuffix(slug, "-"+a.slug) {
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

// SourceOfPosting is p's Source, preferring explicit exact-host attribution
// (p.SourceHost via AggregatorSourceForHost) over lossy hyphenated key slugs.
// For historical scrape records written before SourceHost existed, it checks
// p.URL's exact host so known employer domains (such as "acme-dice.com" or
// "red-monster.com") are never misclassified as aggregators, while falling
// back safely to SourceOf(p.Key) for legacy aggregator keys.
func SourceOfPosting(p Posting) Source {
	if p.Key.ATS() != Page || !IsScrapeKey(p.Key) {
		return SourceOf(p.Key)
	}
	if host := strings.TrimSpace(p.SourceHost); host != "" {
		return AggregatorSourceForHost(host)
	}
	if u, err := url.Parse(strings.TrimSpace(p.URL)); err == nil && u.Hostname() != "" {
		host := strings.ToLower(u.Hostname())
		if src := AggregatorSourceForHost(host); src.Name != "" {
			return src
		}
		if parts := strings.SplitN(string(p.Key), ":", 3); len(parts) == 3 {
			slug := strings.TrimSuffix(strings.ToLower(parts[1]), ScrapeSuffix)
			if slug != "" && slugifyHost(host) == slug {
				return Source{}
			}
		}
	}
	return SourceOf(p.Key)
}

// OriginOf returns the OriginTier for key k: OriginJobBoard when CapabilitiesOf
// declares DefaultOriginTier == OriginJobBoard or SourceOf(k) names a job
// board, otherwise OriginEmployer.
func OriginOf(k Key) OriginTier {
	if CapabilitiesOf(k.ATS()).DefaultOriginTier == OriginJobBoard || SourceOf(k).Name != "" {
		return OriginJobBoard
	}
	return OriginEmployer
}

// OriginOfPosting returns the OriginTier for posting p, using exact-host
// attribution when available (SourceOfPosting).
func OriginOfPosting(p Posting) OriginTier {
	if CapabilitiesOf(p.Key.ATS()).DefaultOriginTier == OriginJobBoard || SourceOfPosting(p).Name != "" {
		return OriginJobBoard
	}
	return OriginEmployer
}

func slugifyHost(host string) string {
	var sb strings.Builder
	dash := true
	for _, r := range strings.ToLower(host) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
			dash = false
		} else if !dash {
			sb.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(sb.String(), "-")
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
