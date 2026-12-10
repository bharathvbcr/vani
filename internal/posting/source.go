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

// scrapeSuffix ends the token of jobs ingested from a browser scrape or
// connector batch (config.ScrapeSuffix, e.g. cmd/vani scrapeToken of
// www.indeed.com or www.linkedin.com).
const scrapeSuffix = "-scrape"

type aggregator struct {
	domain string
	slug   string
	name   string
}

// aggregators are job sites that list many employers and need a signed-in
// browser or forbid automated reading (Naukri, and Glassdoor's country sites;
// extension/src/jobsites.ts). Their subdomains match too.
var aggregators = []aggregator{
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

// IsAggregatorHost reports whether host is a known job-aggregator domain or a
// subdomain of one.
func IsAggregatorHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return false
	}
	for _, a := range aggregators {
		if h == a.domain || (len(h) > len(a.domain)+1 && strings.HasSuffix(h, "."+a.domain)) {
			return true
		}
	}
	return false
}

// IsAggregatorSlug reports whether slug, a scrape token without its "-scrape"
// suffix, matches a known job-aggregator host or a subdomain of one.
func IsAggregatorSlug(slug string) bool {
	return aggregatorSourceBySlug(slug).Name != ""
}

func aggregatorSourceBySlug(slug string) Source {
	s := strings.ToLower(strings.TrimSpace(slug))
	if s == "" {
		return Source{}
	}
	for _, a := range aggregators {
		if s == a.slug || (len(s) > len(a.slug)+1 && strings.HasSuffix(s, "-"+a.slug)) {
			return Source{Name: a.name}
		}
	}
	return Source{}
}

// SourceOf is k's Source: the job board behind a job-board key (hm, ro, zr,
// dc, ad) or a scraped aggregator batch (pg:*-scrape:*), else the zero Source.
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
			if slug, ok := strings.CutSuffix(strings.ToLower(parts[1]), scrapeSuffix); ok {
				return aggregatorSourceBySlug(slug)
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
