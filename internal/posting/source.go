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
	domain   string // lowercase registrable host, e.g. "linkedin.com"
	slug     string // host with '.' replaced by '-', matching scrapeToken
	name     string // display Source.Name, e.g. "LinkedIn"
	country  string // optional country code for region-scoped boards (e.g. Adzuna "mx")
	guidance string // optional saved-search guidance template using {host} and {country}
}

func lookupAggregatorHost(host string) (aggregatorHost, bool) {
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

// AggregatorSourceOfHost returns the board Source for host if it is one of the
// known multi-employer job sites or a subdomain of one, else the zero Source.
func AggregatorSourceOfHost(host string) Source {
	if a, ok := lookupAggregatorHost(host); ok {
		return Source{Name: a.name}
	}
	return Source{}
}

// AggregatorGuidanceOfHost returns the saved-search guidance message for host
// if it is a known multi-employer job site with custom guidance, or "" if it
// has no custom guidance or is not a known aggregator.
func AggregatorGuidanceOfHost(host string) string {
	a, ok := lookupAggregatorHost(host)
	if !ok || a.guidance == "" {
		return ""
	}
	msg := strings.ReplaceAll(a.guidance, "{host}", host)
	if a.country != "" {
		msg = strings.ReplaceAll(msg, "{country}", a.country)
	}
	return msg
}

// IsAggregatorHost reports whether host is one of the known multi-employer job
// sites or a subdomain of one.
func IsAggregatorHost(host string) bool {
	return AggregatorSourceOfHost(host).Name != ""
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

// SourceOfPosting is the Source of a posting with key k and optional
// sourceHost (Posting.SourceHost). For browser-scraped Page postings that
// carry SourceHost, classification uses the real hostname via
// AggregatorSourceOfHost rather than the flattened scrape slug (preventing
// hosts like "my-dice.com" from being misclassified as Dice). Legacy records
// without SourceHost fall back to SourceOf(k).
func SourceOfPosting(k Key, sourceHost string) Source {
	if k.ATS() == Page && strings.TrimSpace(sourceHost) != "" {
		return AggregatorSourceOfHost(sourceHost)
	}
	return SourceOf(k)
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
