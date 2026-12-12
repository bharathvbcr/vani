package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/daemon"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func (e *env) cmdWatchlist(args []string) error {
	if len(args) == 0 {
		return usagef("watchlist: expected list, add, remove, domain, icon or discover")
	}
	switch args[0] {
	case "list":
		return e.watchlistList(args[1:])
	case "add":
		return e.watchlistAdd(args[1:])
	case "remove":
		return e.watchlistRemove(args[1:])
	case "domain":
		return e.watchlistDomain(args[1:])
	case "icon":
		return e.watchlistIcon(args[1:])
	case "discover":
		return e.watchlistDiscover(args[1:])
	}
	return usagef("watchlist: unknown subcommand %q", args[0])
}

func (e *env) watchlistList(args []string) error {
	fs := e.newFlags("watchlist list")
	asJSON := e.jsonFlag(fs, "a JSON array of the boards on stdout (the Mac app's Saved searches)")
	if err := parse(fs, args); err != nil {
		return err
	}
	cfg, err := e.loadConfig()
	if err != nil {
		return err
	}
	if *asJSON {
		out := make([]watchlistJSON, 0, len(cfg.Watchlist))
		for _, b := range cfg.Watchlist {
			out = append(out, boardJSON(b))
		}
		return writeJSON(e.stdout, out)
	}
	for _, b := range cfg.Watchlist {
		region := b.Region
		if region == "" {
			region = "-"
		}
		fmt.Fprintf(e.stdout, "%s\t%s\t%s\t%s\n", b.ATS, b.Token, region, b.Company)
	}
	return nil
}

func (e *env) watchlistAdd(args []string) error {
	fs := e.newFlags("watchlist add")
	ats := fs.String("ats", "", "ATS: gh, lv, ab, wd, az (Amazon), gg (Google), ap (Apple), ef (Eightfold), jb (Jibe), gm (Gem), sr (SmartRecruiters), ib (IBM; tokens ibm and confluent), av (Avature), ds (D. E. Shaw), at (Atlassian), mt (Meta), jv (Jobvite), oc (Oracle HCM), rp (Rippling), wk (Workable), rc (Recruitee), pp (Pinpoint), bh (BambooHR), ps (Personio), tt (TikTok), tb (Radancy TalentBrew), hm (Himalayas job board), ro (Remote OK job board), zr (ZipRecruiter job board), dc (Dice job board), ad (Adzuna job search; needs your Adzuna app id and key), fd (XML feed), bz (Breezy HR), tm (Teamtailor), hv (HireHive), hb (HiBob), mn (Manatal) or pg (careers page)")
	token := fs.String("token", "", "board token (workday and oc: tenant/site, e.g. jpmc/CX_1001; ef: the company domain; jb: the client code, e.g. amd; sr: the company identifier, e.g. servicenow; av: a lower-case slug, e.g. twosigma; rp: the board slug; wk: the account slug; rc, pp, bh, ps, bz, tm, hv and hb: the board's subdomain, e.g. acme for acme.recruitee.com; tb: a lower-case slug, e.g. intuit; gm: the Gem vanity path; mn: the Manatal career-page slug; tt: tiktok; hm: himalayas; ro: remoteok; zr: ziprecruiter; dc: dice; ad: the country code Adzuna searches, e.g. us or gb; pg and fd: a short slug)")
	company := fs.String("company", "", "company display name")
	boardName := fs.String("board-name", "", "the board's literal name on the ATS when it is not --token (ab only): --token hippocratic-ai --board-name \"Hippocratic AI\"")
	region := fs.String("region", "", "regional host (eu, lever only)")
	host := fs.String("host", "", "workday host (acme.wd5.myworkdayjobs.com, or wd1.myworkdaysite.com whose tenant is the token's), oc host (jpmc.fa.oraclecloud.com, or eeho.fa.us2.oraclecloud.com), or eightfold, jibe, avature or tb (TalentBrew) careers host (careers.amd.com, jobs.intuit.com)")
	var searches []string
	fs.Func("search", "search term (repeatable; wd, oc, az, gg, ap, ef, jb, ib, tt, hm, zr, dc, ad); the board lists their union", func(s string) error {
		searches = append(searches, s)
		return nil
	})
	var filters map[string][]string
	fs.Func("filter", "site filter name=value (repeatable; gg, az, ap, ef, jb, sr: country=us; tt: country=Germany; hm: country=US; zr: location=\"Austin, TX\", country=US, posted_within_days=3, location_type=remote; dc: location=\"Austin, TX\", posted_within_days=3, workplace_type=remote, sponsorship=true; ad: where=Austin, max_days_old=7, full_time=true; docs/SETUP.md lists every key)", func(s string) error {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return fmt.Errorf("filter %q is not name=value", s)
		}
		if filters == nil {
			filters = map[string][]string{}
		}
		filters[k] = append(filters[k], v)
		return nil
	})
	pageURL := fs.String("url", "", "https URL (without --ats: derive board fields from a career/posting URL; with --ats pg: careers listing page; av: portal listing page, e.g. https://careers.twosigma.com/careers/OpenRoles; fd: XML job feed)")
	linkPattern := fs.String("link-pattern", "", "regexp a posting link must match (pg only)")
	nextPattern := fs.String("next-pattern", "", "regexp a next-page link must match to walk multiple listing pages (pg only)")
	scrollSteps := fs.Int("scroll-steps", 0, fmt.Sprintf("scroll steps on the listing page to surface dynamic links, 0..%d (pg only)", sources.MaxPageScrollSteps))
	waitSelector := fs.String("wait-selector", "", "CSS selector to wait for before reading listing and posting pages (pg only)")
	extractTitle := fs.String("extract-title", "", "CSS selector for job title when structured data is absent (pg only)")
	extractDesc := fs.String("extract-description", "", "CSS selector for job description when structured data is absent (pg only)")
	extractLoc := fs.String("extract-location", "", "CSS selector for job location when structured data is absent (pg only)")
	extractCompany := fs.String("extract-company", "", "CSS selector for company name when structured data is absent (pg only)")
	maxPostings := fs.Int("max-postings", 0, fmt.Sprintf("posting listing cap, 1..%d (0 means the adapter's default; wd, oc, ad, dc, hm)", sources.MaxPostingsCeiling))
	domain := fs.String("domain", "", "the company's website host, for its icon (www.example.com)")
	icon := fs.String("icon", "", "https URL of the company's icon, when --domain serves none at the usual paths")
	allow := fs.Bool("allow-host", false, "also add the board's API host, --domain and the --icon host to allowed_hosts")
	asJSON := e.jsonFlag(fs, `{"board"} on stdout: the board as watchlist list --json shows it`)
	if err := parse(fs, args); err != nil {
		return err
	}
	var b sources.Board
	if *ats == "" && *pageURL != "" {
		derived, err := boardFromCLIURL(*pageURL)
		if err != nil {
			return usagef("watchlist add: %v", err)
		}
		b = derived
		if *token != "" {
			b.Token = *token
		}
		if *company != "" {
			b.Company = *company
		} else {
			b.Company = defaultBoardCompany(b)
		}
		if *region != "" {
			b.Region = *region
		}
		if *boardName != "" {
			b.BoardName = *boardName
		}
		if *host != "" {
			b.Host = *host
		}
		b.LinkPattern = *linkPattern
		b.NextPattern = *nextPattern
		b.ScrollSteps = *scrollSteps
		b.WaitSelector = *waitSelector
		b.Filters = filters
		b.MaxPostings = *maxPostings
		b.Domain = *domain
		b.Icon = *icon
	} else {
		if *ats == "" || *token == "" || *company == "" {
			return usagef("watchlist add: --ats, --token and --company (or --url) are required")
		}
		b = sources.Board{
			ATS:          posting.ATS(*ats),
			Token:        *token,
			Company:      *company,
			Region:       *region,
			BoardName:    *boardName,
			Host:         *host,
			URL:          *pageURL,
			LinkPattern:  *linkPattern,
			NextPattern:  *nextPattern,
			ScrollSteps:  *scrollSteps,
			WaitSelector: *waitSelector,
			Filters:      filters,
			MaxPostings:  *maxPostings,
			Domain:       *domain,
			Icon:         *icon,
		}
	}
	if *extractTitle != "" || *extractDesc != "" || *extractLoc != "" || *extractCompany != "" {
		b.Extract = &sources.PageExtract{
			Title:       *extractTitle,
			Description: *extractDesc,
			Location:    *extractLoc,
			Company:     *extractCompany,
		}
	}
	switch len(searches) {
	case 0:
	case 1:
		b.Search = searches[0]
		b.Searches = nil
	default:
		b.Search = ""
		b.Searches = searches
	}
	if err := config.ValidBoard(b); err != nil { // before the config is read: a bad flag is a usage error
		return usagef("watchlist add: %v", err)
	}
	var addErr error
	if err := e.updateConfig(func(c *config.Config) error {
		addErr = addBoard(c, b, *allow)
		return addErr
	}); err != nil {
		if addErr != nil || errors.Is(err, config.ErrBusy) {
			return err
		}
		return fmt.Errorf("%w\n(use --allow-host to add the board's API host to allowed_hosts)", err)
	}
	return e.reply(*asJSON, boardReply{boardJSON(b)}, nil, func() { fmt.Fprintf(e.stdout, "added %s/%s (%s)\n", b.ATS, b.Token, b.Company) })
}

// maxCLIURLLen bounds the --url input accepted by `watchlist add`.
const maxCLIURLLen = 2048

// boardFromCLIURL validates an untrusted career or posting URL from `--url`
// and derives a board via sources.BoardFromURL with no network calls.
func boardFromCLIURL(raw string) (sources.Board, error) {
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return sources.Board{}, errors.New("--url must not contain control characters")
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return sources.Board{}, errors.New("--url must be a non-empty https URL")
	}
	if len(s) > maxCLIURLLen {
		return sources.Board{}, fmt.Errorf("--url exceeds %d bytes", maxCLIURLLen)
	}
	u, err := url.Parse(s)
	if err != nil {
		return sources.Board{}, fmt.Errorf("invalid --url: %v", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return sources.Board{}, fmt.Errorf("--url must use https, got %q", u.Scheme)
	}
	if u.Opaque != "" || u.Hostname() == "" {
		return sources.Board{}, errors.New("--url must include a host")
	}
	if u.User != nil {
		return sources.Board{}, errors.New("--url must not contain userinfo")
	}
	if u.Port() != "" {
		return sources.Board{}, errors.New("--url must not contain a port")
	}
	b, known, err := sources.BoardFromURL(u)
	if !known {
		return sources.Board{}, fmt.Errorf("unsupported career URL %q: could not recognize a supported ATS (use --ats, --token and --company, or --ats pg for a generic careers page)", s)
	}
	if err != nil {
		return sources.Board{}, err
	}
	for _, field := range []string{b.Token, b.BoardName, b.Host, b.Search} {
		if strings.ContainsFunc(field, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return sources.Board{}, errors.New("--url contains non-printable characters in derived board fields")
		}
	}
	return b, nil
}

// defaultBoardCompany returns a sensible display name when `watchlist add --url`
// is invoked without --company.
func defaultBoardCompany(b sources.Board) string {
	switch b.ATS {
	case posting.Amazon:
		return "Amazon"
	case posting.Google:
		return "Google"
	case posting.Apple:
		return "Apple"
	case posting.IBM:
		return "IBM"
	case posting.Meta:
		return "Meta"
	case posting.Atlassian:
		return "Atlassian"
	case posting.DEShaw:
		return "D. E. Shaw"
	case posting.TikTok:
		return "TikTok"
	case posting.Himalayas:
		return "Himalayas"
	case posting.RemoteOK:
		return "Remote OK"
	}
	if b.BoardName != "" {
		return b.BoardName
	}
	return b.Token
}

// allowHost adds host to allowed unless it is empty or already there.
func allowHost(allowed []string, host string) []string {
	if host == "" || slices.Contains(allowed, host) {
		return allowed
	}
	return append(allowed, host)
}

// iconHost is the host of a board's icon URL, or "" when it has none.
func iconHost(b sources.Board) string {
	h, _ := config.IconHost(b.Icon)
	return h
}

// watchlistDomain sets (or, with an empty --domain, clears) the website host a
// board's company icon is fetched from (internal/logo).
func (e *env) watchlistDomain(args []string) error {
	return e.setBoardField(args, "domain", "domain", "the company's website host (www.example.com); empty clears it",
		func(b *sources.Board, v string) { b.Domain = v }, func(b sources.Board) string { return b.Domain })
}

// watchlistIcon sets (or, with an empty --url, clears) the owner-set URL of a
// board's company icon, for a site that serves none at internal/logo's fixed
// paths. The board needs a domain, under which the icon is cached.
func (e *env) watchlistIcon(args []string) error {
	return e.setBoardField(args, "icon", "url", "https URL of the company's icon (PNG, ICO or JPEG); empty clears it",
		func(b *sources.Board, v string) { b.Icon = v }, iconHost)
}

// setBoardField is `watchlist <label>`: it sets one field of a board already
// on the watchlist through set, from the --<field> flag, checks the board
// (config.ValidBoard), and with --allow-host adds host(board) to
// allowed_hosts. config.Save then checks every needed host is allowed.
func (e *env) setBoardField(args []string, label, field, help string, set func(*sources.Board, string), host func(sources.Board) string) error {
	name := "watchlist " + label
	fs := e.newFlags(name)
	ats := fs.String("ats", "", "ATS of the board")
	token := fs.String("token", "", "board token")
	value := fs.String(field, "", help)
	allow := fs.Bool("allow-host", false, "also add the --"+field+" host to allowed_hosts")
	asJSON := e.jsonFlag(fs, `{"board"} on stdout: the board as it now is`)
	if err := parse(fs, args); err != nil {
		return err
	}
	if *ats == "" || *token == "" {
		return usagef("%s: --ats and --token are required", name)
	}
	target := sources.Board{ATS: posting.ATS(*ats), Token: *token}
	var b sources.Board
	var editErr error
	if err := e.updateConfig(func(c *config.Config) error {
		i := slices.IndexFunc(c.Watchlist, func(x sources.Board) bool { return sameBoard(x, target) })
		if i < 0 {
			editErr = fmt.Errorf("board %s/%s is not on the watchlist", *ats, *token)
			return editErr
		}
		b = c.Watchlist[i]
		set(&b, *value)
		if err := config.ValidBoard(b); err != nil {
			editErr = usagef("%s: %v", name, err)
			return editErr
		}
		c.Watchlist[i] = b
		if *allow {
			c.AllowedHosts = allowHost(c.AllowedHosts, host(b))
		}
		return nil
	}); err != nil {
		if editErr != nil || errors.Is(err, config.ErrBusy) {
			return err
		}
		return fmt.Errorf("%w\n(use --allow-host to add the %s host to allowed_hosts)", err, field)
	}
	return e.reply(*asJSON, boardReply{boardJSON(b)}, nil, func() {
		if *value == "" {
			fmt.Fprintf(e.stdout, "cleared the %s of %s/%s\n", label, b.ATS, b.Token)
		} else {
			fmt.Fprintf(e.stdout, "%s/%s %s %s\n", b.ATS, b.Token, label, *value)
		}
	})
}

func (e *env) watchlistRemove(args []string) error {
	fs := e.newFlags("watchlist remove")
	ats := fs.String("ats", "", "ATS: gh, lv, ab, wd, az, gg, ap, ef, jb, gm, sr, ib, av, ds, at, oc, rp, wk, rc, pp, bh, ps, tt, tb, hm, ro, zr, dc, ad, fd, bz, tm, hv, hb or pg")
	token := fs.String("token", "", "board token")
	keep := fs.Bool("keep-postings", false, "leave the board's open postings open (by default the next run closes them, and adding the board back reopens them)")
	closeAbsent := fs.Bool("close-postings", false, "close the board's open postings at the next run even when it is no longer on the watchlist (a board removed before removal closed them)")
	asJSON := e.jsonFlag(fs, `{"removed":{"ats","token"},"postings":"close"|"keep"} on stdout ("removed" is absent when --close-postings found the board already off the watchlist)`)
	if err := parse(fs, args); err != nil {
		return err
	}
	if *ats == "" || *token == "" {
		return usagef("watchlist remove: --ats and --token are required")
	}
	if *keep && *closeAbsent {
		return usagef("watchlist remove: --keep-postings and --close-postings contradict each other")
	}
	target := sources.Board{ATS: posting.ATS(*ats), Token: *token}
	var rb pipeline.RemovedBoard
	if !*keep {
		var err error
		if rb, err = pipeline.RemovedBoardFor(target, time.Now()); err != nil {
			return usagef("watchlist remove: %v (--keep-postings removes it without closing its postings)", err)
		}
	}
	// The tombstone is written under the config lock, before the config is
	// saved: a crash between the two leaves a tombstone of a board still
	// watched, which no run acts on, never a removal no run hears of. A save
	// that fails puts back what was there: no tombstone, or the earlier one.
	// --keep-postings deletes an earlier removal's tombstone the runs have not
	// acted on yet, so its postings stay open as it says.
	tombPath := pipeline.RemovedBoardPath(e.stateDir, target.KeyPrefix())
	prior, priorErr := readStateFile(tombPath, maxTombstoneReadBytes)
	if priorErr != nil && !errors.Is(priorErr, os.ErrNotExist) {
		return fmt.Errorf("watchlist remove: the earlier removal record cannot be read, so nothing was changed: %w", priorErr)
	}
	hadTomb := priorErr == nil
	wrote := false
	removed := false
	err := e.updateConfig(func(c *config.Config) error {
		n := len(c.Watchlist)
		c.Watchlist = slices.DeleteFunc(c.Watchlist, func(x sources.Board) bool { return sameBoard(x, target) })
		removed = len(c.Watchlist) < n
		if !removed && !*closeAbsent && !(*keep && hadTomb) {
			return fmt.Errorf("board %s/%s is not on the watchlist (--close-postings closes the open postings of a board already removed)", *ats, *token)
		}
		if !*keep {
			if _, err := pipeline.WriteRemovedBoard(e.stateDir, rb); err != nil {
				return fmt.Errorf("%w (--keep-postings removes it without closing its postings)", err)
			}
			wrote = true
		}
		if !removed {
			return errWatchlistUnchanged
		}
		return nil
	})
	if errors.Is(err, errWatchlistUnchanged) {
		err = nil
	}
	if err != nil {
		if wrote {
			var back error
			if hadTomb {
				back = atomicfile.Write(tombPath, prior)
			} else if rmErr := os.Remove(tombPath); !errors.Is(rmErr, os.ErrNotExist) {
				back = rmErr
			}
			if back != nil {
				fmt.Fprintf(e.stderr, "vani: watchlist remove: the config was not saved and the removal record %s could not be put back: %v\n", tombPath, back)
			}
		}
		return err
	}
	if *keep && hadTomb {
		if rmErr := os.Remove(tombPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return fmt.Errorf("removed %s/%s, but an earlier removal's record %s could not be deleted, so the next run would still close its postings: %w", *ats, *token, tombPath, rmErr)
		}
	}
	postings := "close"
	if *keep {
		postings = "keep"
	}
	reply := struct {
		Removed  *watchlistJSON `json:"removed,omitempty"`
		Postings string         `json:"postings"`
	}{Postings: postings}
	if removed {
		reply.Removed = &watchlistJSON{ATS: target.ATS, Token: target.Token}
	}
	return e.reply(*asJSON, reply, nil, func() {
		switch {
		case !removed && *keep:
			fmt.Fprintf(e.stdout, "%s/%s is not on the watchlist; its open postings stay open\n", *ats, *token)
		case !removed:
			fmt.Fprintf(e.stdout, "%s/%s is not on the watchlist; the next run closes its open postings\n", *ats, *token)
		case *keep:
			fmt.Fprintf(e.stdout, "removed %s/%s; its open postings stay open\n", *ats, *token)
		default:
			fmt.Fprintf(e.stdout, "removed %s/%s; the next run closes its open postings (adding it back reopens them)\n", *ats, *token)
		}
	})
}

// errWatchlistUnchanged ends a config update that changed nothing, so the
// file is not rewritten.
// maxTombstoneReadBytes bounds the read of an earlier removal's record before
// a new removal replaces it: the record is written under pipeline's own 4 KiB
// cap, so a larger file is not Vani's.
const maxTombstoneReadBytes = 64 << 10

var errWatchlistUnchanged = errors.New("watchlist unchanged")

// boardReply is what `watchlist add|domain|icon --json` say: the board as saved.
type boardReply struct {
	Board watchlistJSON `json:"board"`
}

func boardJSON(b sources.Board) watchlistJSON {
	var ext *sources.PageExtract
	if b.Extract != nil {
		cp := *b.Extract
		ext = &cp
	}
	return watchlistJSON{
		ATS:          b.ATS,
		Token:        b.Token,
		Company:      b.Company,
		Region:       b.Region,
		Host:         b.Host,
		Search:       b.Search,
		Searches:     b.Searches,
		URL:          b.URL,
		LinkPattern:  b.LinkPattern,
		NextPattern:  b.NextPattern,
		ScrollSteps:  b.ScrollSteps,
		WaitSelector: b.WaitSelector,
		Extract:      ext,
		MaxPostings:  b.MaxPostings,
		Domain:       b.Domain,
		Icon:         b.Icon,
	}
}

// watchlistJSON is one board in `watchlist list --json`.
type watchlistJSON struct {
	ATS          posting.ATS          `json:"ats"`
	Token        string               `json:"token"`
	Company      string               `json:"company"`
	Region       string               `json:"region,omitempty"`
	Host         string               `json:"host,omitempty"`
	Search       string               `json:"search,omitempty"`
	Searches     []string             `json:"searches,omitempty"`
	URL          string               `json:"url,omitempty"`
	LinkPattern  string               `json:"link_pattern,omitempty"`
	NextPattern  string               `json:"next_pattern,omitempty"`
	ScrollSteps  int                  `json:"scroll_steps,omitempty"`
	WaitSelector string               `json:"wait_selector,omitempty"`
	Extract      *sources.PageExtract `json:"extract,omitempty"`
	MaxPostings  int                  `json:"max_postings,omitempty"`
	Domain       string               `json:"domain,omitempty"`
	Icon         string               `json:"icon,omitempty"`
}

// invalidBoardError wraps the reason config.ValidBoard refused a board.
type invalidBoardError struct{ error }

func (e invalidBoardError) Unwrap() error { return e.error }

// boardExistsError says the watchlist already holds the board (sameBoard).
type boardExistsError struct{ b sources.Board }

func (e boardExistsError) Error() string {
	return fmt.Sprintf("board %s/%s is already on the watchlist", e.b.ATS, e.b.Token)
}

// addBoard is the one way a board joins a config, for `watchlist add` and
// `jobs ingest`: it checks the board (config.ValidBoard), refuses one the
// watchlist already has (sameBoard) and, with allow, adds the board's host and
// its logo Domain and Icon host (when set) to allowed_hosts. The caller saves
// the config (config.Save validates it again, including that every board host
// is allowed). On error cfg is unchanged.
func addBoard(cfg *config.Config, b sources.Board, allow bool) error {
	if err := config.ValidBoard(b); err != nil {
		return invalidBoardError{err}
	}
	if slices.ContainsFunc(cfg.Watchlist, func(x sources.Board) bool { return sameBoard(x, b) }) {
		return boardExistsError{b}
	}
	cfg.Watchlist = append(cfg.Watchlist, b)
	if !allow {
		return nil
	}
	for _, host := range config.BoardHosts(b) {
		cfg.AllowedHosts = allowHost(cfg.AllowedHosts, host)
	}
	// The company icon is fetched from the board's own domain, and from its
	// owner-set icon URL (internal/logo).
	cfg.AllowedHosts = allowHost(cfg.AllowedHosts, b.Domain)
	cfg.AllowedHosts = allowHost(cfg.AllowedHosts, iconHost(b))
	return nil
}

func sameBoard(a, b sources.Board) bool {
	return a.ATS == b.ATS && strings.EqualFold(a.Token, b.Token)
}

func (e *env) cmdLaunchd(args []string) error {
	if len(args) == 0 || args[0] != "plist" {
		return usagef("launchd: expected subcommand \"plist\"")
	}
	fs := e.newFlags("launchd plist")
	binary := fs.String("binary", "", "path to the vani binary (default: this executable)")
	label := fs.String("label", "dev.vani.daemon", "launchd label")
	if err := parse(fs, args[1:]); err != nil {
		return err
	}
	bin := *binary
	if bin == "" {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("locate executable: %w", err)
		}
		bin = exe
	}
	if !filepath.IsAbs(bin) {
		return usagef("--binary must be an absolute path, got %q", bin)
	}
	// The agent runs against the config and state this process resolved
	// (VANI_CONFIG / VANI_STATE_DIR, else the defaults). launchd starts it
	// from / with no shell environment, so a relative path would point
	// somewhere else.
	for _, p := range []struct{ name, path string }{
		{"config path (VANI_CONFIG)", e.configPath},
		{"state dir (VANI_STATE_DIR)", e.stateDir},
	} {
		if !filepath.IsAbs(p.path) {
			return usagef("%s must be an absolute path for a launchd agent, got %q", p.name, p.path)
		}
	}
	_, err := e.stdout.Write(daemon.PlistXML(*label, bin, []string{"daemon"}, e.configPath, e.stateDir))
	return err
}
