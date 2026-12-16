package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/discover"
	"github.com/bharathvbcr/Vani/internal/discover/freehire"
	dhimalayas "github.com/bharathvbcr/Vani/internal/discover/himalayas"
	dremoteok "github.com/bharathvbcr/Vani/internal/discover/remoteok"
	"github.com/bharathvbcr/Vani/internal/discover/searchplan"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/resolve"
	"github.com/bharathvbcr/Vani/internal/sources/site"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// discoverTimeout bounds one `watchlist discover`: at most freehire.MaxPages
// requests, spaced freehire.PageGap apart, each bounded by the client's own
// timeout and the search's retry budget.
const discoverTimeout = 3 * time.Minute

// newDiscoverDoer is the egress client `watchlist discover` asks freehire.me
// through: it may reach that host and no other, whatever allowed_hosts holds,
// so a redirect off it is refused. Tests replace it so none reaches the network.
var newDiscoverDoer = func() (egress.Doer, error) {
	return egress.New(egress.Config{AllowedHosts: []string{freehire.Host}, MaxBodyBytes: freehire.MaxBody + 1})
}

// newProviderDoer returns an egress client restricted to a single discovery
// provider host. For freehire.Host it delegates to newDiscoverDoer so existing
// test hooks keep working. Tests may replace it to stub additional providers.
var newProviderDoer = func(host string, maxBody int64) (egress.Doer, error) {
	if host == freehire.Host {
		return newDiscoverDoer()
	}
	return egress.New(egress.Config{AllowedHosts: []string{host}, MaxBodyBytes: maxBody + 1})
}

// newSiteDiscoverDoer is the egress client `watchlist discover --site` asks
// domain through: it may reach that host and no other, whatever allowed_hosts
// holds, so a redirect off it is refused. Tests replace it so none reaches the
// network.
var newSiteDiscoverDoer = func(domain string) (egress.Doer, error) {
	return egress.New(siteDiscoverEgressConfig(domain))
}

// siteDiscoverEgressConfig is the egress.Config of newSiteDiscoverDoer. It
// follows no redirect itself: site.Discover follows each hop by hand, so it
// checks the hop's host and robots.txt before requesting it.
func siteDiscoverEgressConfig(domain string) egress.Config {
	return egress.Config{
		AllowedHosts: []string{domain},
		MaxBodyBytes: site.MaxSitemapBytes + 1,
		NoRedirects:  true,
	}
}

// resolveEgressConfig returns the egress.Config for `watchlist discover --url --resolve`.
// MaxBodyBytes allows site.Discover to read sitemaps up to site.MaxSitemapBytes
// while resolve.fetchURL still enforces resolve.MaxBodyBytes via srcutil.readBody.
func resolveEgressConfig(allowed []string) egress.Config {
	return egress.Config{
		AllowedHosts: allowed,
		MaxBodyBytes: site.MaxSitemapBytes + 1,
		NoRedirects:  true,
	}
}

// newResolveDoer is the egress client `watchlist discover --url --resolve` uses.
// It is restricted to the owner's explicit allowed_hosts. Tests replace it so
// none reaches the network.
var newResolveDoer = func(allowed []string) (egress.Doer, error) {
	return egress.New(resolveEgressConfig(allowed))
}

// discoverSleep waits between pages; nil is the real wait. Tests replace it.
var discoverSleep func(ctx context.Context, d time.Duration) error

// discoverJSON is `watchlist discover --json`.
type discoverJSON struct {
	Search     discoverSearchJSON      `json:"search"`
	Meta       discoverMetaJSON        `json:"meta"`
	Providers  []discover.ProviderMeta `json:"providers,omitempty"`
	Boards     []discoverBoardJSON     `json:"boards"`
	Unreadable []unreadableJSON        `json:"unreadable"`
}

type discoverSearchJSON struct {
	Search    string `json:"search"`
	Country   string `json:"country,omitempty"`
	WorkMode  string `json:"work_mode,omitempty"`
	Seniority string `json:"seniority,omitempty"`
	Pages     int    `json:"pages"`
}

// discoverMetaJSON carries both numbers a capped sample needs: Total is what
// the discovery providers hold for the search, Fetched what was read of it.
type discoverMetaJSON struct {
	Total    int `json:"total"`
	Fetched  int `json:"fetched"`
	Pages    int `json:"pages"`
	Skipped  int `json:"skipped"`
	Repeated int `json:"repeated"`
	// Capped is true when Fetched is below Total.
	Capped bool `json:"capped"`
	// Stopped is why a page after the first was not read, when one was not.
	Stopped string `json:"stopped,omitempty"`
}

type discoverBoardJSON struct {
	ATS       string   `json:"ats"`
	Token     string   `json:"token"`
	Company   string   `json:"company"`
	Host      string   `json:"host,omitempty"`
	BoardName string   `json:"board_name,omitempty"`
	Region    string   `json:"region,omitempty"`
	Search    string   `json:"search,omitempty"`
	Postings  int      `json:"postings"`
	Providers []string `json:"providers,omitempty"`
	Watched   bool     `json:"watched"`
	// AddCommand is the `vani watchlist add` that would add the board; empty
	// for one already on the watchlist.
	AddCommand string `json:"add_command,omitempty"`
}

type unreadableJSON struct {
	Provider string `json:"provider,omitempty"`
	Source   string `json:"source"`
	Reason   string `json:"reason"`
	Count    int    `json:"count"`
}

// urlDiscoverJSON is `watchlist discover --url URL [--resolve] --json`.
type urlDiscoverJSON struct {
	InputURL      string                 `json:"input_url"`
	FinalURL      string                 `json:"final_url,omitempty"`
	Method        string                 `json:"method"`
	Active        bool                   `json:"active"`
	RobotsBlocked bool                   `json:"robots_blocked,omitempty"`
	Boards        []urlDiscoverBoardJSON `json:"boards"`
	Notes         []string               `json:"notes"`
}

type urlDiscoverBoardJSON struct {
	ATS        string `json:"ats"`
	Token      string `json:"token"`
	Company    string `json:"company"`
	Host       string `json:"host,omitempty"`
	BoardName  string `json:"board_name,omitempty"`
	Region     string `json:"region,omitempty"`
	Search     string `json:"search,omitempty"`
	URL        string `json:"url,omitempty"`
	Domain     string `json:"domain,omitempty"`
	Watched    bool   `json:"watched"`
	AddCommand string `json:"add_command,omitempty"`
}

// siteDiscoverJSON is `watchlist discover --site DOMAIN --json`.
type siteDiscoverJSON struct {
	Domain           string              `json:"domain"`
	Company          string              `json:"company,omitempty"`
	IconURL          string              `json:"icon_url,omitempty"`
	RobotsFetched    bool                `json:"robots_fetched"`
	RobotsDisallowed []string            `json:"robots_disallowed"`
	SitemapsRead     int                 `json:"sitemaps_read"`
	PagesRead        int                 `json:"pages_read"`
	URLsExamined     int                 `json:"urls_examined"`
	Capped           bool                `json:"capped"`
	Candidates       []siteCandidateJSON `json:"candidates"`
	Notes            []string            `json:"notes"`
}

type siteCandidateJSON struct {
	ATS           string   `json:"ats"`
	Token         string   `json:"token"`
	Company       string   `json:"company"`
	BoardName     string   `json:"board_name,omitempty"`
	Region        string   `json:"region,omitempty"`
	Host          string   `json:"host,omitempty"`
	Search        string   `json:"search,omitempty"`
	URL           string   `json:"url,omitempty"`
	LinkPattern   string   `json:"link_pattern,omitempty"`
	Domain        string   `json:"domain,omitempty"`
	Icon          string   `json:"icon,omitempty"`
	Source        string   `json:"source"`
	SampleURLs    []string `json:"sample_urls"`
	EvidenceCount int      `json:"evidence_count"`
	RobotsBlocked bool     `json:"robots_blocked"`
	Watched       bool     `json:"watched"`
	AddCommand    string   `json:"add_command,omitempty"`
}

var siteHostRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

// watchlistDiscover is `watchlist discover`: it asks discovery providers which
// boards have roles matching a search (or, with --site, inspects a company
// domain directly; or, with --url, resolves a career or posting URL to a board)
// and prints them with the `watchlist add` that adds each. It never edits the
// watchlist unless --profile --add is passed.
func (e *env) watchlistDiscover(args []string) error {
	fs := e.newFlags("watchlist discover")
	search := fs.String("search", "", "the role to look for, e.g. \"ml engineer\" (required)")
	country := fs.String("country", "", "two-letter country code(s), e.g. US or US,CA")
	workMode := fs.String("work-mode", "", "remote, hybrid or onsite")
	seniority := fs.String("seniority", "", "intern, junior, middle, senior, lead, staff, principal or c_level")
	pages := fs.Int("pages", freehire.DefaultPages, fmt.Sprintf("pages of %d results to read, 1..%d", freehire.PageSize, freehire.MaxPages))
	providersFlag := fs.String("providers", "", "comma-separated discovery providers: freehire, himalayas, remoteok, or all")
	siteDomain := fs.String("site", "", "company domain to inspect directly (robots.txt, sitemaps and career pages), e.g. acme.com")
	rawURL := fs.String("url", "", "career page or job posting URL to resolve to a board")
	activeResolve := fs.Bool("resolve", false, "--url: enable bounded active HTTP resolution (honors robots.txt and allowed_hosts)")
	asJSON := e.jsonFlag(fs, "a JSON document on stdout")
	allow := fs.Bool("allow-host", false, "add discovery provider host(s) (or --site DOMAIN / --url host) to allowed_hosts first, when not there")
	profile := fs.Bool("profile", false, "search for the role words in title_signals.include and the skills the knowledge base lists most, in place of --search")
	maxSearches := fs.Int("max-searches", searchplan.DefaultSearches, fmt.Sprintf("--profile: the most searches, 1..%d", searchplan.MaxSearches))
	maxSkills := fs.Int("max-skills", searchplan.DefaultSkills, "--profile: the most knowledge-base skill searches, 0 for none")
	noKB := fs.Bool("no-kb", false, "--profile: search the role words only, without reading the knowledge base")
	dryRun := fs.Bool("dry-run", false, "--profile: print the searches and ask nothing")
	addTop := fs.Int("add", 0, fmt.Sprintf("--profile: add the top N new boards to the watchlist, 1..%d", maxDiscoverAdd))
	allowBoards := fs.Bool("allow-board-hosts", false, "--profile --add: also add a board's own host to allowed_hosts (per-tenant ATSs); without it such a board is not added")
	if err := parse(fs, args); err != nil {
		return err
	}
	profileOnly := []string{"max-searches", "max-skills", "no-kb", "dry-run", "add", "allow-board-hosts"}
	searchOnly := []string{"country", "work-mode", "seniority", "pages", "providers"}
	var setFlags []string
	fs.Visit(func(f *flag.Flag) { setFlags = append(setFlags, f.Name) })
	if slices.Contains(setFlags, "url") {
		if *profile {
			return usagef("watchlist discover: --url and --profile cannot be used together")
		}
		if slices.Contains(setFlags, "site") {
			return usagef("watchlist discover: --url and --site cannot be used together")
		}
		if slices.Contains(setFlags, "search") {
			return usagef("watchlist discover: --url and --search cannot be used together")
		}
		for _, f := range profileOnly {
			if slices.Contains(setFlags, f) {
				return usagef("watchlist discover: --%s cannot be used with --url", f)
			}
		}
		for _, f := range searchOnly {
			if slices.Contains(setFlags, f) {
				return usagef("watchlist discover: --%s cannot be used with --url", f)
			}
		}
		return e.discoverURL(*rawURL, *activeResolve, *allow, *asJSON)
	}
	if slices.Contains(setFlags, "resolve") {
		return usagef("watchlist discover: --resolve needs --url")
	}
	if slices.Contains(setFlags, "site") {
		if *profile {
			return usagef("watchlist discover: --site and --profile cannot be used together")
		}
		if slices.Contains(setFlags, "search") {
			return usagef("watchlist discover: --site and --search cannot be used together")
		}
		for _, f := range profileOnly {
			if slices.Contains(setFlags, f) {
				return usagef("watchlist discover: --%s cannot be used with --site", f)
			}
		}
		for _, f := range searchOnly {
			if slices.Contains(setFlags, f) {
				return usagef("watchlist discover: --%s cannot be used with --site", f)
			}
		}
		return e.discoverSite(*siteDomain, *allow, *asJSON)
	}
	if *profile {
		if slices.Contains(setFlags, "search") {
			return usagef("watchlist discover: --profile makes its own searches; leave out --search")
		}
		return e.discoverProfile(profileDiscoverOptions{
			filters:      freehire.Query{Country: *country, WorkMode: *workMode, Seniority: *seniority},
			pages:        *pages,
			providers:    *providersFlag,
			asJSON:       *asJSON,
			allowHost:    *allow,
			maxSearches:  *maxSearches,
			maxSkills:    *maxSkills,
			maxSkillsSet: slices.Contains(setFlags, "max-skills"),
			noKB:         *noKB,
			dryRun:       *dryRun,
			add:          *addTop,
			allowBoards:  *allowBoards,
		})
	}
	for _, f := range profileOnly {
		if slices.Contains(setFlags, f) {
			return usagef("watchlist discover: --%s needs --profile", f)
		}
	}
	q := freehire.Query{Search: *search, Country: *country, WorkMode: *workMode, Seniority: *seniority}
	if err := q.Check(); err != nil {
		return usagef("watchlist discover: %v", err)
	}
	if *pages < 1 || *pages > freehire.MaxPages {
		return usagef("watchlist discover: --pages %d must be within 1..%d", *pages, freehire.MaxPages)
	}
	selectedNames, err := parseProviderNames(*providersFlag)
	if err != nil {
		return usagef("watchlist discover: %v", err)
	}
	cfg, err := e.loadConfig()
	if err != nil {
		return err
	}
	if len(selectedNames) == 0 {
		selectedNames = defaultProviderNames(cfg.AllowedHosts)
	}
	if err := e.ensureProviderHosts(&cfg, selectedNames, *allow); err != nil {
		return err
	}
	warnUnsupportedFilters(e.stderr, selectedNames, q.Country, q.WorkMode, q.Seniority)
	providers, err := e.buildDiscoverProviders(selectedNames, *pages)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), discoverTimeout)
	defer cancel()
	ctx, saveThrottle := e.withHostThrottle(ctx)
	defer saveThrottle()
	agg, err := discover.Run(ctx, providers, discover.Query{
		Search:    q.Search,
		Country:   q.Country,
		WorkMode:  q.WorkMode,
		Seniority: q.Seniority,
		Pages:     *pages,
	}, discover.Options{})
	switch {
	case errors.Is(err, srcutil.ErrRateLimited):
		host := freehire.Host
		if len(agg.Providers) == 1 && agg.Providers[0].Host != "" {
			host = agg.Providers[0].Host
		}
		return fmt.Errorf("%s rate limited the search (HTTP 429); nothing was read, try again later: %w", host, err)
	case err != nil:
		return err
	}

	boards := make([]discoverBoardJSON, 0, len(agg.Boards))
	for _, c := range agg.Boards {
		b := c.Board
		out := discoverBoardJSON{
			ATS:       string(b.ATS),
			Token:     b.Token,
			Company:   b.Company,
			Host:      b.Host,
			BoardName: b.BoardName,
			Region:    b.Region,
			Search:    b.Search,
			Postings:  c.Postings,
			Providers: c.Providers,
		}
		if out.Watched = slices.ContainsFunc(cfg.Watchlist, func(x sources.Board) bool { return sameBoard(x, b) }); !out.Watched {
			out.AddCommand = addCommand(b, cfg.AllowedHosts)
		}
		boards = append(boards, out)
	}
	multiProvider := len(agg.Providers) > 1
	unreadable := make([]unreadableJSON, 0, len(agg.Unreadable))
	for _, u := range agg.Unreadable {
		item := unreadableJSON{Source: u.Source, Reason: u.Reason, Count: u.Count}
		if multiProvider {
			item.Provider = u.Provider
		}
		unreadable = append(unreadable, item)
	}
	doc := discoverJSON{
		Search: discoverSearchJSON{Search: strings.TrimSpace(q.Search), Country: q.Country, WorkMode: q.WorkMode, Seniority: q.Seniority, Pages: *pages},
		Meta: discoverMetaJSON{
			Total:    agg.Total,
			Fetched:  agg.Fetched,
			Pages:    agg.Pages,
			Skipped:  agg.Skipped,
			Repeated: agg.Repeated,
			Capped:   agg.Capped,
			Stopped:  agg.Stopped,
		},
		Providers:  agg.Providers,
		Boards:     boards,
		Unreadable: unreadable,
	}
	if *asJSON {
		return writeJSON(e.stdout, doc)
	}
	e.printDiscover(doc)
	return nil
}

type providerSpec struct {
	name    string
	host    string
	maxBody int64
}

var knownDiscoverProviders = []providerSpec{
	{name: freehire.ProviderName, host: freehire.Host, maxBody: freehire.MaxBody},
	{name: dhimalayas.ProviderName, host: dhimalayas.Host, maxBody: dhimalayas.MaxBody},
	{name: dremoteok.ProviderName, host: dremoteok.Host, maxBody: dremoteok.MaxBody},
}

func providerSpecByName(name string) (providerSpec, bool) {
	for _, s := range knownDiscoverProviders {
		if s.name == name {
			return s, true
		}
	}
	return providerSpec{}, false
}

func parseProviderNames(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if strings.EqualFold(raw, "all") {
		names := make([]string, 0, len(knownDiscoverProviders))
		for _, s := range knownDiscoverProviders {
			names = append(names, s.name)
		}
		return names, nil
	}
	parts := strings.Split(raw, ",")
	var out []string
	for _, p := range parts {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		if _, ok := providerSpecByName(p); !ok {
			return nil, fmt.Errorf("unknown --providers value %q (expected freehire, himalayas, remoteok, or all)", p)
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("--providers list is empty")
	}
	return out, nil
}

// defaultProviderNames chooses the providers whose host is already in
// allowed_hosts, in knownDiscoverProviders order. With none approved it is
// freehire alone, whose host check then asks to be allowed (--allow-host), as
// before other providers existed. An explicit --providers list skips this and
// keeps ensureProviderHosts' check for every host it names.
func defaultProviderNames(allowed []string) []string {
	var names []string
	for _, s := range knownDiscoverProviders {
		if egress.AllowsHost(allowed, s.host) {
			names = append(names, s.name)
		}
	}
	if len(names) == 0 {
		return []string{freehire.ProviderName}
	}
	return names
}

func (e *env) ensureProviderHosts(cfg *config.Config, names []string, allow bool) error {
	if len(names) == 1 && names[0] == freehire.ProviderName {
		return e.ensureFreehireHost(cfg, allow)
	}
	var missing []string
	for _, name := range names {
		spec, _ := providerSpecByName(name)
		if !egress.AllowsHost(cfg.AllowedHosts, spec.host) {
			missing = append(missing, spec.host)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if !allow {
		return fmt.Errorf("%s is not in allowed_hosts, so watchlist discover cannot ask it; re-run with --allow-host to add it",
			strings.Join(missing, ", "))
	}
	if err := e.updateConfig(func(c *config.Config) error {
		for _, h := range missing {
			c.AllowedHosts = allowHost(c.AllowedHosts, h)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, h := range missing {
		cfg.AllowedHosts = allowHost(cfg.AllowedHosts, h)
		fmt.Fprintf(e.stderr, "added %s to allowed_hosts\n", h)
	}
	return nil
}

func warnUnsupportedFilters(w io.Writer, names []string, country, workMode, seniority string) {
	var filters []string
	if strings.TrimSpace(country) != "" {
		filters = append(filters, "--country")
	}
	if strings.TrimSpace(workMode) != "" {
		filters = append(filters, "--work-mode")
	}
	if strings.TrimSpace(seniority) != "" {
		filters = append(filters, "--seniority")
	}
	if len(filters) == 0 {
		return
	}
	var unsupported []string
	for _, n := range names {
		if n != freehire.ProviderName {
			unsupported = append(unsupported, n)
		}
	}
	if len(unsupported) == 0 {
		return
	}
	verb := "apply"
	ignoreVerb := "are"
	if len(filters) == 1 {
		verb = "applies"
		ignoreVerb = "is"
	}
	fmt.Fprintf(w, "warning: %s %s to %s only and %s ignored by %s\n",
		strings.Join(filters, ", "), verb, freehire.ProviderName, ignoreVerb, strings.Join(unsupported, ", "))
}

func (e *env) buildDiscoverProviders(names []string, pages int) ([]discover.Provider, error) {
	var w *wired
	out := make([]discover.Provider, 0, len(names))
	for _, name := range names {
		spec, ok := providerSpecByName(name)
		if !ok {
			return nil, fmt.Errorf("unknown provider %q", name)
		}
		doer, err := newProviderDoer(spec.host, spec.maxBody)
		if err != nil {
			return nil, err
		}
		switch name {
		case freehire.ProviderName:
			out = append(out, freehire.NewProvider(freehire.Client{
				Doer:  doer,
				Pages: pages,
				Gap:   freehire.PageGap,
				Sleep: discoverSleep,
			}))
		case dhimalayas.ProviderName:
			if w == nil {
				w = &wired{stateDir: e.stateDir, warn: e.stderr}
			}
			out = append(out, dhimalayas.Provider{
				Doer:        doer,
				Credentials: w.himalayasCredentials,
				Pages:       pages,
				Gap:         dhimalayas.PageGap,
				Sleep:       discoverSleep,
			})
		case dremoteok.ProviderName:
			out = append(out, dremoteok.NewProvider(doer))
		}
	}
	return out, nil
}

// printDiscover is the text form of a discover result: what was read, per-provider
// summaries when multiple providers ran, the deduplicated boards, and every
// result that is not a board.
func (e *env) printDiscover(doc discoverJSON) {
	m := doc.Meta
	if len(doc.Providers) <= 1 && (len(doc.Providers) == 0 || doc.Providers[0].Name == freehire.ProviderName) {
		fmt.Fprintf(e.stdout, "%s: read %d of %d matches for %q (%d page", freehire.Host, m.Fetched, m.Total, doc.Search.Search, m.Pages)
		if m.Pages != 1 {
			_, _ = fmt.Fprint(e.stdout, "s")
		}
		fmt.Fprintln(e.stdout, ")")
		if m.Capped {
			fmt.Fprintf(e.stdout, "  not every match was read: --pages N reads more, at most %d\n", freehire.MaxPages)
		}
		if m.Stopped != "" {
			fmt.Fprintf(e.stdout, "  stopped early: %s\n", m.Stopped)
		}
		if m.Skipped > 0 || m.Repeated > 0 {
			fmt.Fprintf(e.stdout, "  %d malformed and %d repeated results were left out\n", m.Skipped, m.Repeated)
		}
	} else {
		fmt.Fprintf(e.stdout, "discovery for %q across %d provider(s):\n", doc.Search.Search, len(doc.Providers))
		for _, p := range doc.Providers {
			if p.Error != "" {
				fmt.Fprintf(e.stdout, "  %s (%s): failed: %s\n", p.Name, p.Host, oneLine(p.Error, 200))
				continue
			}
			line := fmt.Sprintf("  %s (%s): read %d of %d matches (%d page(s), %d board(s), %d unreadable)",
				p.Name, p.Host, p.Fetched, p.Total, p.Pages, p.Boards, p.Unreadable)
			if p.Capped {
				line += " [capped]"
			}
			fmt.Fprintln(e.stdout, line)
			if p.Attribution != "" {
				fmt.Fprintf(e.stdout, "    source: %s\n", p.Attribution)
			}
			if p.Stopped != "" {
				fmt.Fprintf(e.stdout, "    stopped early: %s\n", p.Stopped)
			}
		}
	}
	fmt.Fprintf(e.stdout, "\nboards with matching postings (%d), most first; discovery only, Vani reads postings from the boards themselves:\n", len(doc.Boards))
	for _, b := range doc.Boards {
		state := "new"
		if b.Watched {
			state = "watched"
		}
		provSuffix := ""
		if len(doc.Providers) > 1 && len(b.Providers) > 0 {
			provSuffix = "  (via " + strings.Join(b.Providers, ", ") + ")"
		}
		fmt.Fprintf(e.stdout, "%4d  %s  %s  %s%s  [%s]\n", b.Postings, b.ATS, b.Token, b.Company, provSuffix, state)
		if b.AddCommand != "" {
			fmt.Fprintf(e.stdout, "      %s\n", b.AddCommand)
		}
	}
	if len(doc.Unreadable) == 0 {
		return
	}
	total := 0
	for _, u := range doc.Unreadable {
		total += u.Count
	}
	fmt.Fprintf(e.stdout, "\nresults Vani cannot add a board for (%d), by source:\n", total)
	tw := tabwriter.NewWriter(e.stdout, 0, 4, 2, ' ', 0)
	for _, u := range doc.Unreadable {
		fmt.Fprintf(tw, "%4d\t%s\t%s\n", u.Count, u.Source, u.Reason)
	}
	_ = tw.Flush()
}

// discoverURL is `watchlist discover --url URL [--resolve]`: it resolves a
// career page or posting URL to one or more Vani boards, deterministically by
// default or with bounded active HTTP resolution when --resolve is passed.
func (e *env) discoverURL(rawURL string, active, allow, asJSON bool) error {
	rawURL = strings.TrimSpace(rawURL)
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || srcutil.CheckURL("--url", rawURL) != nil {
		return usagef("watchlist discover: --url %q must be a valid https URL", rawURL)
	}
	cfg, err := e.loadConfig()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), discoverTimeout)
	defer cancel()

	// Always try deterministic resolution first; no network is needed if it succeeds.
	res, err := resolve.Resolve(ctx, nil, rawURL, resolve.Options{Active: false})
	if err != nil {
		return err
	}
	robotsBlocked := false
	if len(res.Boards) == 0 && active {
		host := strings.ToLower(u.Hostname())
		if err := e.ensureResolveHost(&cfg, host, allow); err != nil {
			return err
		}
		doer, err := newResolveDoer(cfg.AllowedHosts)
		if err != nil {
			return err
		}
		resolveCtx, saveThrottle := e.withHostThrottle(ctx)
		defer saveThrottle()
		runResolve := func(d egress.Doer, targetURL string) (resolve.Result, error) {
			rctx := page.WithRobotsCache(resolveCtx, page.NewRobotsCache(page.DefaultMaxRobotsCacheHosts, page.DefaultMaxRobotsCacheBytes))
			return resolve.Resolve(rctx, d, targetURL, resolve.Options{
				Active:         true,
				RequestTimeout: resolve.RequestTimeout,
			})
		}
		res, err = runResolve(doer, rawURL)
		var offHost *site.OffHostRedirectError
		if err != nil && errors.As(err, &offHost) && offHost.Target != nil {
			targetHost := strings.ToLower(offHost.Target.Hostname())
			if isCanonicalWWWSibling(host, targetHost) {
				if !allow && !egress.AllowsHost(cfg.AllowedHosts, targetHost) {
					return fmt.Errorf("%s redirected to %s, which is not in allowed_hosts; re-run with --allow-host to allow it", host, targetHost)
				}
				if err := e.ensureResolveHost(&cfg, targetHost, allow); err != nil {
					return err
				}
				doer, err = newResolveDoer(cfg.AllowedHosts)
				if err != nil {
					return err
				}
				retryURL := canonicalRetryURL(u, offHost, targetHost)
				res, err = runResolve(doer, retryURL)
				if err == nil {
					res.URL = rawURL
				}
			}
		}
		if errors.Is(err, resolve.ErrRobotsDisallowed) {
			robotsBlocked = true
			res.URL = rawURL
			res.Method = "active"
			res.Notes = append(res.Notes, err.Error())
		} else if err != nil {
			return err
		}
	} else if len(res.Boards) == 0 && !active {
		res.Notes = append(res.Notes, "deterministic URL parsing found no board; re-run with --resolve for bounded active HTTP resolution")
	}

	boards := make([]urlDiscoverBoardJSON, 0, len(res.Boards))
	for _, c := range res.Boards {
		b := c.Board
		if b.Company == "" {
			b.Company = res.Company
		}
		if b.Company == "" {
			b.Company = b.Token
		}
		watched := slices.ContainsFunc(cfg.Watchlist, func(x sources.Board) bool { return sameBoard(x, b) })
		item := urlDiscoverBoardJSON{
			ATS:       string(b.ATS),
			Token:     b.Token,
			Company:   b.Company,
			Host:      b.Host,
			BoardName: b.BoardName,
			Region:    b.Region,
			Search:    b.Search,
			URL:       b.URL,
			Domain:    b.Domain,
			Watched:   watched,
		}
		if !watched {
			item.AddCommand = addCommand(b, cfg.AllowedHosts)
		}
		boards = append(boards, item)
	}
	doc := urlDiscoverJSON{
		InputURL:      res.URL,
		FinalURL:      res.FinalURL,
		Method:        res.Method,
		Active:        active,
		RobotsBlocked: robotsBlocked,
		Boards:        boards,
		Notes:         nonNilStrings(res.Notes),
	}
	if asJSON {
		return writeJSON(e.stdout, doc)
	}
	e.printURLDiscover(doc)
	return nil
}

func (e *env) ensureResolveHost(cfg *config.Config, host string, allow bool) error {
	if egress.AllowsHost(cfg.AllowedHosts, host) {
		return nil
	}
	if !allow {
		return fmt.Errorf("%s is not in allowed_hosts, so watchlist discover --url --resolve cannot fetch it; re-run with --allow-host to add it", host)
	}
	if err := e.updateConfig(func(c *config.Config) error {
		c.AllowedHosts = allowHost(c.AllowedHosts, host)
		return nil
	}); err != nil {
		return err
	}
	cfg.AllowedHosts = allowHost(cfg.AllowedHosts, host)
	fmt.Fprintf(e.stderr, "added %s to allowed_hosts\n", host)
	return nil
}

func (e *env) printURLDiscover(doc urlDiscoverJSON) {
	fmt.Fprintf(e.stdout, "url: %s (method: %s)\n", oneLine(doc.InputURL, 300), doc.Method)
	if doc.FinalURL != "" && doc.FinalURL != doc.InputURL {
		fmt.Fprintf(e.stdout, "  final url: %s\n", oneLine(doc.FinalURL, 300))
	}
	if doc.RobotsBlocked {
		fmt.Fprintln(e.stdout, "  robots.txt disallowed active fetch")
	}
	if len(doc.Boards) == 0 {
		fmt.Fprintln(e.stdout, "\nno board resolved")
	} else {
		fmt.Fprintf(e.stdout, "\nresolved board(s) (%d):\n", len(doc.Boards))
		for _, b := range doc.Boards {
			state := "new"
			if b.Watched {
				state = "watched"
			}
			fmt.Fprintf(e.stdout, "  %s  %s  %s  [%s]\n", b.ATS, b.Token, oneLine(b.Company, 160), state)
			if b.AddCommand != "" {
				fmt.Fprintf(e.stdout, "      %s\n", b.AddCommand)
			}
		}
	}
	if len(doc.Notes) > 0 {
		fmt.Fprintln(e.stdout, "\nnotes:")
		for _, n := range doc.Notes {
			fmt.Fprintf(e.stdout, "  - %s\n", oneLine(n, 300))
		}
	}
}

// discoverSite is `watchlist discover --site DOMAIN`: it inspects a company
// domain directly via site.Discover without contacting external hosts and
// reports validated board candidates without modifying the watchlist.
func (e *env) discoverSite(domain string, allow, asJSON bool) error {
	if err := validSiteDomain(domain); err != nil {
		return usagef("watchlist discover: %v", err)
	}
	cfg, err := e.loadConfig()
	if err != nil {
		return err
	}
	if err := e.ensureSiteHost(&cfg, domain, allow); err != nil {
		return err
	}
	doer, err := newSiteDiscoverDoer(domain)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), discoverTimeout)
	defer cancel()
	ctx, saveThrottle := e.withHostThrottle(ctx)
	defer saveThrottle()
	res, err := site.Discover(ctx, doer, domain, site.Options{})
	var redirectTarget *url.URL
	if err != nil {
		var offHost *site.OffHostRedirectError
		if errors.As(err, &offHost) && offHost.Target != nil {
			redirectTarget = offHost.Target
		}
	} else if res.RedirectTarget != nil {
		redirectTarget = res.RedirectTarget
	}
	if redirectTarget != nil {
		targetHost := strings.ToLower(redirectTarget.Hostname())
		if isCanonicalWWWSibling(domain, targetHost) {
			if !allow && !egress.AllowsHost(cfg.AllowedHosts, targetHost) {
				return fmt.Errorf("%s redirected to %s, which is not in allowed_hosts; re-run with --allow-host to inspect it", domain, targetHost)
			}
			if err := e.ensureSiteHost(&cfg, targetHost, allow); err != nil {
				return err
			}
			doer, err = newSiteDiscoverDoer(targetHost)
			if err != nil {
				return err
			}
			res, err = site.Discover(ctx, doer, targetHost, site.Options{})
		}
	}
	if err != nil {
		return err
	}
	cands := make([]siteCandidateJSON, 0, len(res.Candidates))
	for _, c := range res.Candidates {
		b := c.Board
		watched := slices.ContainsFunc(cfg.Watchlist, func(x sources.Board) bool { return sameBoard(x, b) })
		item := siteCandidateJSON{
			ATS:           string(b.ATS),
			Token:         b.Token,
			Company:       b.Company,
			BoardName:     b.BoardName,
			Region:        b.Region,
			Host:          b.Host,
			Search:        b.Search,
			URL:           b.URL,
			LinkPattern:   b.LinkPattern,
			Domain:        b.Domain,
			Icon:          b.Icon,
			Source:        c.Source,
			SampleURLs:    nonNilStrings(c.SampleURLs),
			EvidenceCount: c.EvidenceCount,
			RobotsBlocked: c.RobotsBlocked,
			Watched:       watched,
		}
		if !watched {
			item.AddCommand = addCommand(b, cfg.AllowedHosts)
		}
		cands = append(cands, item)
	}
	doc := siteDiscoverJSON{
		Domain:           res.Domain,
		Company:          res.Company,
		IconURL:          res.IconURL,
		RobotsFetched:    res.RobotsFetched,
		RobotsDisallowed: nonNilStrings(res.RobotsDisallowed),
		SitemapsRead:     res.SitemapsRead,
		PagesRead:        res.PagesRead,
		URLsExamined:     res.URLsExamined,
		Capped:           res.Capped,
		Candidates:       cands,
		Notes:            nonNilStrings(res.Notes),
	}
	if asJSON {
		return writeJSON(e.stdout, doc)
	}
	e.printSiteDiscover(doc)
	return nil
}

func validSiteDomain(domain string) error {
	if domain == "" {
		return errors.New("--site domain is empty")
	}
	if len(domain) > 253 {
		return fmt.Errorf("--site domain %q exceeds 253 bytes", domain)
	}
	if strings.ContainsFunc(domain, unicode.IsControl) {
		return errors.New("--site domain contains control characters")
	}
	if _, err := netip.ParseAddr(domain); err == nil {
		return fmt.Errorf("--site domain %q must be a hostname, not an IP address", domain)
	}
	if !siteHostRE.MatchString(domain) {
		return fmt.Errorf("--site domain %q must be a lower-case bare hostname with at least two labels, e.g. acme.com", domain)
	}
	if err := egress.ValidAllowedHost(domain); err != nil {
		return fmt.Errorf("--site: %w", err)
	}
	return nil
}

// isCanonicalWWWSibling reports whether from and to are an exact apex <-> www
// sibling pair (e.g. "acme.com" <-> "www.acme.com"). Both must be valid
// multi-label hostnames, and stacked "www.www." prefixes are rejected.
func isCanonicalWWWSibling(from, to string) bool {
	from = strings.ToLower(strings.TrimSpace(from))
	to = strings.ToLower(strings.TrimSpace(to))
	if from == "" || to == "" || from == to {
		return false
	}
	if validSiteDomain(from) != nil || validSiteDomain(to) != nil {
		return false
	}
	if strings.HasPrefix(from, "www.") {
		apex := strings.TrimPrefix(from, "www.")
		return !strings.HasPrefix(apex, "www.") && apex == to
	}
	if strings.HasPrefix(to, "www.") {
		apex := strings.TrimPrefix(to, "www.")
		return !strings.HasPrefix(apex, "www.") && apex == from
	}
	return false
}

// canonicalRetryURL builds the URL to retry active resolution on targetHost:
// when the redirect came from the robots.txt read (whatever path the policy
// moved to), it preserves the original URL's path and query on targetHost;
// a page redirect retries its own target.
func canonicalRetryURL(orig *url.URL, offHost *site.OffHostRedirectError, targetHost string) string {
	if offHost != nil && !offHost.Robots && offHost.Target != nil {
		return offHost.Target.String()
	}
	cloned := *orig
	cloned.Scheme = "https"
	cloned.Host = targetHost
	return cloned.String()
}

// ensureSiteHost makes sure domain is in allowed_hosts, adding it only with
// allow; cfg is updated to match what was saved (same pattern as ensureFreehireHost).
func (e *env) ensureSiteHost(cfg *config.Config, domain string, allow bool) error {
	if egress.AllowsHost(cfg.AllowedHosts, domain) {
		return nil
	}
	if !allow {
		return fmt.Errorf("%s is not in allowed_hosts, so watchlist discover cannot inspect it "+
			"(robots.txt, sitemaps and career pages, at most %d sitemaps and %d career pages); "+
			"re-run with --allow-host to add it", domain, site.MaxSitemaps, site.MaxCareerPages)
	}
	if err := e.updateConfig(func(c *config.Config) error {
		c.AllowedHosts = allowHost(c.AllowedHosts, domain)
		return nil
	}); err != nil {
		return err
	}
	cfg.AllowedHosts = allowHost(cfg.AllowedHosts, domain)
	fmt.Fprintf(e.stderr, "added %s to allowed_hosts\n", domain)
	return nil
}

func nonNilStrings(ss []string) []string {
	if len(ss) == 0 {
		return []string{}
	}
	return slices.Clone(ss)
}

func (e *env) printSiteDiscover(doc siteDiscoverJSON) {
	robotsState := "robots.txt absent"
	if doc.RobotsFetched {
		robotsState = "robots.txt fetched"
	}
	fmt.Fprintf(e.stdout, "%s: read %d sitemap(s), %d page(s), examined %d URL(s) (%s)\n",
		doc.Domain, doc.SitemapsRead, doc.PagesRead, doc.URLsExamined, robotsState)
	if doc.Company != "" {
		fmt.Fprintf(e.stdout, "  company: %s\n", oneLine(doc.Company, 160))
	}
	if doc.IconURL != "" {
		fmt.Fprintf(e.stdout, "  icon: %s\n", oneLine(doc.IconURL, 300))
	}
	if doc.Capped {
		fmt.Fprintln(e.stdout, "  results were capped at bounded limits")
	}
	if len(doc.RobotsDisallowed) > 0 {
		fmt.Fprintf(e.stdout, "  robots.txt disallowed (%d): %s\n",
			len(doc.RobotsDisallowed), oneLine(strings.Join(doc.RobotsDisallowed, ", "), 300))
	}
	if len(doc.Candidates) == 0 {
		fmt.Fprintln(e.stdout, "\nno candidate boards found")
	} else {
		fmt.Fprintf(e.stdout, "\ncandidate boards (%d); discovery only, Vani reads postings from the boards themselves:\n", len(doc.Candidates))
		for _, c := range doc.Candidates {
			state := "new"
			if c.Watched {
				state = "watched"
			}
			if c.RobotsBlocked {
				state += ", robots-blocked"
			}
			fmt.Fprintf(e.stdout, "%4d  %s  %s  %s  (via %s)  [%s]\n",
				c.EvidenceCount, c.ATS, c.Token, oneLine(c.Company, 160), c.Source, state)
			for _, s := range c.SampleURLs {
				fmt.Fprintf(e.stdout, "      sample: %s\n", oneLine(s, 300))
			}
			if c.AddCommand != "" {
				fmt.Fprintf(e.stdout, "      %s\n", c.AddCommand)
			}
		}
	}
	if len(doc.Notes) > 0 {
		fmt.Fprintln(e.stdout, "\nnotes:")
		for _, n := range doc.Notes {
			fmt.Fprintf(e.stdout, "  - %s\n", oneLine(n, 300))
		}
	}
}

// addCommand is the `vani watchlist add` that adds b, for the owner to read
// and run. The company name is text from a third-party site, so every value is
// shell-quoted. --allow-host is there only when a host the board needs is not
// in allowed already, so the command widens egress by what the board needs and
// no more.
func addCommand(b sources.Board, allowed []string) string {
	parts := []string{"vani watchlist add --ats", string(b.ATS), "--token", shellQuote(b.Token), "--company", shellQuote(b.Company)}
	for _, f := range []struct{ flag, v string }{
		{"--board-name", b.BoardName},
		{"--region", b.Region},
		{"--host", b.Host},
		{"--search", b.Search},
	} {
		if f.v != "" {
			parts = append(parts, f.flag, shellQuote(f.v))
		}
	}
	for _, s := range b.Searches {
		parts = append(parts, "--search", shellQuote(s))
	}
	for _, f := range []struct{ flag, v string }{
		{"--url", b.URL},
		{"--link-pattern", b.LinkPattern},
		{"--next-pattern", b.NextPattern},
	} {
		if f.v != "" {
			parts = append(parts, f.flag, shellQuote(f.v))
		}
	}
	if b.ScrollSteps != 0 {
		parts = append(parts, "--scroll-steps", strconv.Itoa(b.ScrollSteps))
	}
	if b.WaitSelector != "" {
		parts = append(parts, "--wait-selector", shellQuote(b.WaitSelector))
	}
	if b.Extract != nil {
		for _, f := range []struct{ flag, v string }{
			{"--extract-title", b.Extract.Title},
			{"--extract-description", b.Extract.Description},
			{"--extract-location", b.Extract.Location},
			{"--extract-company", b.Extract.Company},
		} {
			if f.v != "" {
				parts = append(parts, f.flag, shellQuote(f.v))
			}
		}
	}
	for _, f := range []struct{ flag, v string }{
		{"--domain", b.Domain},
		{"--icon", b.Icon},
	} {
		if f.v != "" {
			parts = append(parts, f.flag, shellQuote(f.v))
		}
	}
	if boardNeedsAllowHost(b, allowed) {
		parts = append(parts, "--allow-host")
	}
	return strings.Join(parts, " ")
}

func boardNeedsAllowHost(b sources.Board, allowed []string) bool {
	if slices.ContainsFunc(config.BoardHosts(b), func(h string) bool { return !egress.AllowsHost(allowed, h) }) {
		return true
	}
	if b.Domain != "" && !egress.AllowsHost(allowed, b.Domain) {
		return true
	}
	if ih, ok := config.IconHost(b.Icon); ok && !egress.AllowsHost(allowed, ih) {
		return true
	}
	return false
}

// shellQuote is s as one POSIX shell word: bare when it is plain, otherwise in
// single quotes with each embedded ' written '\”. Nothing inside single quotes
// is interpreted, so a name holding $(...), backticks or quotes stays text. The
// text is already one printable line (freehire.CleanName, board tokens).
func shellQuote(s string) string {
	plain := s != ""
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-/:@%+=", r)) {
			plain = false
			break
		}
	}
	if plain {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
