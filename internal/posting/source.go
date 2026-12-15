package posting

import "strings"

// BoardID is the canonical, stable identifier of a multi-employer job board
// (both API job boards and browser-scraped aggregators). Pipeline stages use
// BoardID — never raw Key.ATS() prefixes or user-facing Source.Name display
// strings — to compare boards and configure per-board rules. It is empty for
// an employer's own board (an ATS, a careers page, or a feed).
type BoardID string

const (
	BoardHimalayas    BoardID = "himalayas"
	BoardRemoteOK     BoardID = "remoteok"
	BoardZipRecruiter BoardID = "ziprecruiter"
	BoardDice         BoardID = "dice"
	BoardAdzuna       BoardID = "adzuna"
	BoardLinkedIn     BoardID = "linkedin"
	BoardGlassdoor    BoardID = "glassdoor"
	BoardNaukri       BoardID = "naukri"
	BoardIndeed       BoardID = "indeed"
	BoardMonster      BoardID = "monster"
	BoardWellfound    BoardID = "wellfound"
	BoardSimplyHired  BoardID = "simplyhired"
)

// Source is where a job board that lists many employers got a posting: its
// canonical board identity for pipeline logic, plus its display name and the
// note its terms ask a client to show beside its listings. It is the zero
// Source for an employer's own board (an ATS, a careers page or a feed), which
// needs no attribution.
type Source struct {
	// ID is the canonical board identity used by pipeline stages (empty for an
	// employer's own board).
	ID BoardID
	// Name is the board's name as shown ("Dice"). Strictly for user-facing
	// attribution; pipeline logic must inspect ID via BoardIdentity instead.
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
	id     BoardID // canonical BoardID, e.g. BoardLinkedIn
	domain string  // lowercase registrable host, e.g. "linkedin.com"
	slug   string  // host with '.' replaced by '-', matching scrapeToken
	name   string  // display Source.Name, e.g. "LinkedIn"
}

// aggregatorHosts is the single registry of multi-employer job sites whose
// browser-scraped pages are attributed to the job board rather than an
// employer, and whose pages Vani does not fetch on a schedule. Subdomains of
// each domain match too. Held in lockstep with extension/src/jobsites.ts via
// extension/test/vectors/aggregator-hosts.json.
var aggregatorHosts = buildAggregatorHosts([]struct {
	id      BoardID
	name    string
	domains []string
}{
	{id: BoardLinkedIn, name: "LinkedIn", domains: []string{
		"linkedin.com", "linkedin.cn",
	}},
	{id: BoardGlassdoor, name: "Glassdoor", domains: []string{
		"glassdoor.com", "glassdoor.co.in", "glassdoor.co.uk", "glassdoor.ca",
		"glassdoor.com.au", "glassdoor.sg", "glassdoor.de", "glassdoor.fr",
		"glassdoor.ie", "glassdoor.nl", "glassdoor.ch", "glassdoor.at",
		"glassdoor.be", "glassdoor.es", "glassdoor.it", "glassdoor.com.br",
		"glassdoor.com.mx", "glassdoor.com.ar", "glassdoor.com.hk", "glassdoor.co.nz",
	}},
	{id: BoardNaukri, name: "Naukri", domains: []string{
		"naukri.com",
	}},
	{id: BoardIndeed, name: "Indeed", domains: []string{
		"indeed.com", "indeed.co.uk", "indeed.ca", "indeed.co.in",
		"indeed.com.au", "indeed.de", "indeed.fr", "indeed.nl",
		"indeed.es", "indeed.it", "indeed.ch", "indeed.at",
		"indeed.be", "indeed.ie", "indeed.co.jp", "indeed.com.sg",
		"indeed.com.br", "indeed.com.mx", "indeed.com.hk", "indeed.com.my",
		"indeed.com.ph", "indeed.com.pk", "indeed.co.za", "indeed.co.nz",
		"indeed.pl", "indeed.pt", "indeed.se", "indeed.dk",
		"indeed.no", "indeed.fi", "indeed.ae", "indeed.co.kr",
	}},
	{id: BoardMonster, name: "Monster", domains: []string{
		"monster.com", "monster.co.uk", "monster.ca", "monster.de",
		"monster.fr", "monster.nl", "monster.es", "monster.it",
		"monster.ch", "monster.at", "monster.be", "monster.ie",
		"monster.se", "monster.fi", "monster.lu", "monster.com.sg",
		"monster.com.my", "monster.com.hk", "monster.com.ph", "monster.co.in",
		"monster.com.au",
	}},
	{id: BoardZipRecruiter, name: "ZipRecruiter", domains: []string{
		"ziprecruiter.com", "ziprecruiter.co.uk", "ziprecruiter.ca",
		"ziprecruiter.com.au", "ziprecruiter.co.nz",
	}},
	{id: BoardWellfound, name: "Wellfound", domains: []string{
		"wellfound.com",
	}},
	{id: BoardDice, name: "Dice", domains: []string{
		"dice.com", "dice.co.uk",
	}},
	{id: BoardSimplyHired, name: "SimplyHired", domains: []string{
		"simplyhired.com", "simplyhired.co.uk", "simplyhired.ca", "simplyhired.co.in",
		"simplyhired.com.au", "simplyhired.de", "simplyhired.fr", "simplyhired.es",
		"simplyhired.it", "simplyhired.nl", "simplyhired.be", "simplyhired.ch",
		"simplyhired.at", "simplyhired.ie", "simplyhired.se", "simplyhired.pt",
		"simplyhired.com.br", "simplyhired.com.mx", "simplyhired.co.jp", "simplyhired.co.za",
	}},
})

func buildAggregatorHosts(groups []struct {
	id      BoardID
	name    string
	domains []string
}) []aggregatorHost {
	var out []aggregatorHost
	for _, g := range groups {
		for _, d := range g.domains {
			out = append(out, aggregatorHost{
				id:     g.id,
				domain: d,
				slug:   strings.ReplaceAll(d, ".", "-"),
				name:   g.name,
			})
		}
	}
	return out
}

// AggregatorSourceOfHost returns the board Source for host if it is one of the
// known multi-employer job sites or a subdomain of one, else the zero Source.
func AggregatorSourceOfHost(host string) Source {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return Source{}
	}
	for _, a := range aggregatorHosts {
		if host == a.domain || strings.HasSuffix(host, "."+a.domain) {
			return Source{ID: a.id, Name: a.name}
		}
	}
	return Source{}
}

// IsAggregatorHost reports whether host is one of the known multi-employer job
// sites or a subdomain of one.
func IsAggregatorHost(host string) bool {
	return AggregatorSourceOfHost(host).ID != ""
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
			return Source{ID: a.id, Name: a.name}
		}
	}
	return Source{}
}

// IsAggregatorScrapeSlug reports whether slug (a scrape token without
// ScrapeSuffix) matches a known aggregator host or subdomain.
func IsAggregatorScrapeSlug(slug string) bool {
	return aggregatorScrapeSource(slug).ID != ""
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
		return Source{ID: BoardHimalayas, Name: "Himalayas"}
	case RemoteOK:
		return Source{ID: BoardRemoteOK, Name: "Remote OK"}
	case ZipRecruiter:
		return Source{ID: BoardZipRecruiter, Name: "ZipRecruiter"}
	case Dice:
		return Source{ID: BoardDice, Name: "Dice", Note: diceNote}
	case Adzuna:
		return Source{ID: BoardAdzuna, Name: "Adzuna", Note: adzunaNote}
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

// BoardIdentity returns the canonical BoardID of a posting with key k and
// optional sourceHost (Posting.SourceHost). It honors sourceHost first for
// Page postings and falls back to key parsing for legacy records and API job
// boards. Returns "" for employer ATS boards, feeds, and non-aggregator pages.
func BoardIdentity(k Key, sourceHost string) BoardID {
	return SourceOfPosting(k, sourceHost).ID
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
