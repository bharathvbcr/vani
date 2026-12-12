package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/inbox"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
	"github.com/bharathvbcr/Vani/internal/sources/himalayas"
)

// boardsFetchTimeout bounds one on-demand `vani boards fetch` invocation.
const boardsFetchTimeout = 10 * time.Minute

// boardsFetchDoer constructs the egress.Doer scoped to the on-demand board's
// fixed API host. Tests replace it so no test reaches the network.
var boardsFetchDoer = func(host string) (egress.Doer, error) {
	return egress.New(egress.Config{AllowedHosts: []string{host}})
}

// adzunaDryRunCheck summarizes Adzuna's live payload, paging, count exactness,
// and redirect_url stability during `vani boards fetch ad --dry-run`. It never
// includes credentials.
type adzunaDryRunCheck struct {
	Country             string `json:"country"`
	Matched             int    `json:"matched"`
	Listed              int    `json:"listed"`
	Requests            int    `json:"requests"`
	NoCompany           int    `json:"no_company,omitempty"`
	Windowed            bool   `json:"windowed,omitempty"`
	CountExact          bool   `json:"count_exact"`
	RedirectURLsChecked int    `json:"redirect_urls_checked"`
	RedirectURLsHTTPS   int    `json:"redirect_urls_https"`
	RedirectURLsStable  bool   `json:"redirect_urls_stable"`
	RedirectURLsWithV   int    `json:"redirect_urls_with_v,omitempty"`
	RedirectURLsWithUTM int    `json:"redirect_urls_with_utm,omitempty"`
}

// boardsFetchJSON is the JSON output of `vani boards fetch --json`.
type boardsFetchJSON struct {
	Board       posting.ATS        `json:"board"`
	Token       string             `json:"token"`
	DryRun      bool               `json:"dry_run,omitempty"`
	Fetched     int                `json:"fetched"`
	Queued      int                `json:"queued"`
	Duplicates  int                `json:"duplicates,omitempty"`
	Rejected    int                `json:"rejected,omitempty"`
	Batches     int                `json:"batches"`
	Analysis    string             `json:"analysis,omitempty"`
	SourceName  string             `json:"source_name,omitempty"`
	SourceNote  string             `json:"source_note,omitempty"`
	AdzunaCheck *adzunaDryRunCheck `json:"adzuna_check,omitempty"`
}

func (e *env) cmdBoards(args []string) error {
	if len(args) == 0 || args[0] != "fetch" {
		return usagef("boards: expected subcommand \"fetch\"")
	}
	return e.cmdBoardsFetch(args[1:])
}

func (e *env) cmdBoardsFetch(args []string) error {
	fs := e.newFlags("boards fetch")
	var searches []string
	fs.Func("search", "search term (repeatable; defaults to the board's saved searches in config if present)", func(s string) error {
		searches = append(searches, s)
		return nil
	})
	var filters map[string][]string
	fs.Func("filter", "board filter name=value (repeatable)", func(s string) error {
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
	country := fs.String("country", "", "Adzuna country code (e.g. us, gb; ad only)")
	maxPostings := fs.Int("max-postings", 0, "posting listing cap (0 means the adapter's default)")
	dryRun := fs.Bool("dry-run", false, "fetch and verify payload/paging without writing to the inbox or ledger")
	asJSON := e.jsonFlag(fs, "JSON fetch summary on stdout")

	// Allow `<board>` either before flags (`vani boards fetch dc --search ...`)
	// or after leading flags (`vani --json boards fetch dc --search ...`).
	var boardArg string
	parseArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		boardArg = args[0]
		parseArgs = args[1:]
	}
	if err := parse(fs, parseArgs); err != nil {
		return err
	}
	rest := fs.Args()
	if boardArg == "" && len(rest) > 0 {
		boardArg = rest[0]
		if len(rest) > 1 {
			if err := parse(fs, rest[1:]); err != nil {
				return err
			}
			rest = fs.Args()
		} else {
			rest = nil
		}
	}
	if len(rest) > 0 {
		return usagef("boards fetch: unexpected argument %q", rest[0])
	}
	if boardArg == "" {
		return usagef("boards fetch: expected board code: hm, dc, or ad")
	}

	ats, err := parseOnDemandBoard(boardArg)
	if err != nil {
		return err
	}

	board, host, pageURL, err := e.resolveFetchBoard(ats, searches, filters, *country, *maxPostings)
	if err != nil {
		return err
	}

	out, err := e.runBoardsFetch(board, host, pageURL, *dryRun)
	return e.reply(*asJSON, out, err, func() {
		if out.DryRun {
			fmt.Fprintf(e.stdout, "dry-run %s/%s: fetched %d posting(s) (nothing written to inbox)\n",
				out.Board, out.Token, out.Fetched)
			if c := out.AdzunaCheck; c != nil {
				fmt.Fprintf(e.stdout, "adzuna check (%s): matched %d, listed %d, no_company %d, requests %d, count_exact=%v, redirect_urls=%d/%d https (stable=%v, with_v=%d, with_utm=%d)\n",
					c.Country, c.Matched, c.Listed, c.NoCompany, c.Requests, c.CountExact,
					c.RedirectURLsHTTPS, c.RedirectURLsChecked, c.RedirectURLsStable, c.RedirectURLsWithV, c.RedirectURLsWithUTM)
			}
			return
		}
		fmt.Fprintf(e.stdout, "fetched %s/%s: %d posting(s) -> queued %d in %d batch(es) (%d duplicate, %d rejected); analysis: %s\n",
			out.Board, out.Token, out.Fetched, out.Queued, out.Batches, out.Duplicates, out.Rejected, out.Analysis)
		if out.SourceNote != "" {
			fmt.Fprintf(e.stdout, "note: %s\n", out.SourceNote)
		}
	})
}

func parseOnDemandBoard(raw string) (posting.ATS, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "hm", "himalayas":
		return posting.Himalayas, nil
	case "dc", "dice":
		return posting.Dice, nil
	case "ad", "adzuna":
		return posting.Adzuna, nil
	case "zr", "ziprecruiter":
		return "", usagef("boards fetch: ZipRecruiter's MCP client was removed because it blocks automated initialize calls and omits descriptions; use the browser extension with `vani jobs ingest` instead")
	default:
		return "", usagef("boards fetch: unknown board %q (expected hm, dc, or ad)", raw)
	}
}

func (e *env) resolveFetchBoard(ats posting.ATS, searches []string, filters map[string][]string, country string, maxPostings int) (sources.Board, string, string, error) {
	var cfgBoard *sources.Board
	if cfg, err := e.loadConfig(); err == nil {
		for i := range cfg.Watchlist {
			b := cfg.Watchlist[i]
			if b.ATS != ats {
				continue
			}
			if ats == posting.Adzuna && country != "" && b.Token != strings.ToLower(strings.TrimSpace(country)) {
				continue
			}
			cp := b
			cfgBoard = &cp
			break
		}
	}

	var b sources.Board
	var host, pageURL string
	switch ats {
	case posting.Himalayas:
		if country != "" {
			return sources.Board{}, "", "", usagef("boards fetch hm: --country applies to ad only (use --filter country=US for hm)")
		}
		b = sources.Board{ATS: posting.Himalayas, Token: himalayas.Token, Company: "Himalayas"}
		host, pageURL = himalayas.Host, "https://himalayas.app/jobs"
	case posting.Dice:
		if country != "" {
			return sources.Board{}, "", "", usagef("boards fetch dc: --country applies to ad only")
		}
		b = sources.Board{ATS: posting.Dice, Token: dice.Token, Company: "Dice"}
		host, pageURL = "mcp.dice.com", "https://www.dice.com/jobs"
	case posting.Adzuna:
		tok := strings.ToLower(strings.TrimSpace(country))
		if tok == "" && cfgBoard != nil {
			tok = cfgBoard.Token
		}
		if tok == "" {
			tok = "us"
		}
		b = sources.Board{ATS: posting.Adzuna, Token: tok, Company: "Adzuna"}
		host, pageURL = adzuna.Host, "https://www.adzuna.com"
	}

	if cfgBoard != nil {
		b.Search = cfgBoard.Search
		b.Searches = append([]string(nil), cfgBoard.Searches...)
		if len(cfgBoard.Filters) > 0 {
			b.Filters = make(map[string][]string, len(cfgBoard.Filters))
			for k, vs := range cfgBoard.Filters {
				b.Filters[k] = append([]string(nil), vs...)
			}
		}
		b.MaxPostings = cfgBoard.MaxPostings
	}
	if len(searches) > 0 {
		b.Search = ""
		b.Searches = searches
	}
	if len(filters) > 0 {
		b.Filters = filters
	}
	if maxPostings != 0 {
		b.MaxPostings = maxPostings
	}
	if len(b.SearchTerms()) == 0 {
		return sources.Board{}, "", "", usagef("boards fetch %s: at least one --search term is required (or configure a %s board in %s)", ats, ats, e.configPath)
	}
	if err := config.ValidBoard(b); err != nil {
		return sources.Board{}, "", "", usagef("boards fetch %s: %v", ats, err)
	}
	return b, host, pageURL, nil
}

func (e *env) runBoardsFetch(b sources.Board, host, pageURL string, dryRun bool) (boardsFetchJSON, error) {
	srcInfo := posting.SourceOf(posting.Key(string(b.ATS) + ":" + b.Token + ":x"))
	out := boardsFetchJSON{
		Board:      b.ATS,
		Token:      b.Token,
		DryRun:     dryRun,
		SourceName: srcInfo.Name,
		SourceNote: srcInfo.Note,
	}

	doer, err := boardsFetchDoer(host)
	if err != nil {
		return out, fmt.Errorf("boards fetch %s: egress: %w", b.ATS, err)
	}
	ctx, stop := signalContext()
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, boardsFetchTimeout)
	defer cancel()

	var src sources.Source
	var adzStats *adzuna.Stats
	switch b.ATS {
	case posting.Himalayas:
		src, err = himalayas.NewWith(doer, himalayas.Options{
			APIKey: func(ctx context.Context) (string, error) {
				return himalayasAPIKey(ctx, e.stderr)
			},
		})
	case posting.Dice:
		src, err = dice.NewWith(doer, dice.Options{
			Stored: e.storedBoardPostings,
		})
	case posting.Adzuna:
		w := &wired{warn: e.stderr}
		src, err = adzuna.NewWith(doer, adzuna.Options{
			Credentials: w.adzunaCredentials,
			Report: func(_ sources.Board, st adzuna.Stats) {
				cp := st
				adzStats = &cp
			},
		})
	}
	if err != nil {
		return out, fmt.Errorf("boards fetch %s: %w", b.ATS, err)
	}

	listed, err := src.List(ctx, b)
	if err != nil {
		return out, fmt.Errorf("boards fetch %s/%s: %w", b.ATS, b.Token, err)
	}
	out.Fetched = len(listed)

	if dryRun {
		if b.ATS == posting.Adzuna {
			out.AdzunaCheck = buildAdzunaDryRunCheck(b.Token, adzStats, listed)
		}
		return out, nil
	}

	jobs, dups, rejected := postingsToInboxJobs(listed)
	out.Queued = len(jobs)
	out.Duplicates = dups
	out.Rejected = rejected
	if len(jobs) == 0 {
		out.Analysis = analysisNextRun
		return out, nil
	}

	received := now().UTC()
	inboxDir := filepath.Join(e.stateDir, inbox.Dir)
	for start := 0; start < len(jobs); start += inbox.MaxJobs {
		end := min(start+inbox.MaxJobs, len(jobs))
		batch := inbox.Batch{
			V:          inbox.Version,
			ReceivedAt: received,
			ATS:        b.ATS,
			Token:      b.Token,
			Company:    b.Company,
			Page:       inbox.Page{URL: pageURL, Title: b.Company},
			Jobs:       jobs[start:end],
		}
		if _, err := inbox.Write(inboxDir, batch); err != nil {
			return out, fmt.Errorf("boards fetch %s/%s: %w", b.ATS, b.Token, err)
		}
		out.Batches++
	}

	out.Analysis = analysisNextRun
	led, err := ledger.Open(filepath.Join(e.stateDir, "ledger"))
	switch {
	case errors.Is(err, ledger.ErrLocked):
		out.Analysis = analysisDaemon
		return out, nil
	case err != nil:
		return out, fmt.Errorf("boards fetch %s/%s: queued in inbox, but ledger could not be opened: %w", b.ATS, b.Token, err)
	}
	defer led.Close()
	res, err := drainInbox(ctx, led, e.stateDir, protectMarked(e.stateDir, func(f string, a ...any) { fmt.Fprintf(e.stderr, "vani: "+f+"\n", a...) }))
	if res.Report.Bad != nil {
		fmt.Fprintf(e.stderr, "vani: %d unreadable inbox file(s) moved to %s\n", len(res.Report.Bad), filepath.Join(e.stateDir, inbox.Dir, inbox.BadDir))
	}
	if err != nil {
		return out, fmt.Errorf("boards fetch %s/%s: queued in inbox, but folding failed: %w", b.ATS, b.Token, err)
	}
	return out, nil
}

// storedBoardPostings returns previously stored postings for b from a
// read-only ledger snapshot, so on-demand Dice fetches reuse stored
// descriptions without requiring the ledger write lock.
func (e *env) storedBoardPostings(b sources.Board) []posting.Posting {
	led, err := ledger.OpenReader(filepath.Join(e.stateDir, "ledger"), ledger.ReaderOptions{})
	if err != nil {
		return nil
	}
	defer led.Close()
	prefix := b.KeyPrefix()
	all := led.Snapshot().Records
	var matched []ledger.Record
	for _, r := range all {
		if strings.HasPrefix(string(r.Key), prefix) && r.Posting.Key != "" {
			matched = append(matched, r)
		}
	}
	if len(matched) == 0 {
		return nil
	}
	_ = led.Hydrate(matched, func(ledger.Record) bool { return true })
	out := make([]posting.Posting, 0, len(matched))
	for _, r := range matched {
		if r.Posting.Description != "" {
			out = append(out, r.Posting)
		}
	}
	return out
}

func buildAdzunaDryRunCheck(country string, st *adzuna.Stats, listed []posting.Posting) *adzunaDryRunCheck {
	c := &adzunaDryRunCheck{
		Country:            country,
		Listed:             len(listed),
		RedirectURLsStable: true,
	}
	if st != nil {
		c.Matched = st.Matched
		c.Listed = st.Listed
		c.Requests = st.Requests
		c.NoCompany = st.NoCompany
		c.Windowed = st.Windowed
		c.CountExact = st.Listed+st.NoCompany == st.Matched
	}
	for _, p := range listed {
		c.RedirectURLsChecked++
		u, err := url.Parse(p.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			c.RedirectURLsStable = false
			continue
		}
		c.RedirectURLsHTTPS++
		if p.ApplyURL != p.URL {
			c.RedirectURLsStable = false
		}
		q := u.Query()
		if q.Get("v") != "" {
			c.RedirectURLsWithV++
		}
		for k := range q {
			if strings.HasPrefix(strings.ToLower(k), "utm_") {
				c.RedirectURLsWithUTM++
				c.RedirectURLsStable = false
				break
			}
		}
	}
	return c
}

// postingsToInboxJobs converts normalized adapter postings into bounded
// inbox.Job records suitable for spooling in inbox.Batch.
func postingsToInboxJobs(ps []posting.Posting) (jobs []inbox.Job, duplicates int, rejected int) {
	seenURL := map[string]bool{}
	seenKey := map[posting.Key]bool{}
	for _, p := range ps {
		canon, err := posting.CanonicalURL(p.URL)
		if err != nil || len(canon) > inbox.MaxURL {
			rejected++
			continue
		}
		if seenURL[canon] || (p.Key != "" && seenKey[p.Key]) {
			duplicates++
			continue
		}
		title := truncateUTF8(strings.TrimSpace(p.Title), inbox.MaxTitle)
		if title == "" {
			rejected++
			continue
		}
		applyURL := strings.TrimSpace(p.ApplyURL)
		if applyURL != "" {
			u, err := url.Parse(applyURL)
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || len(applyURL) > inbox.MaxURL {
				applyURL = ""
			}
		}
		posted := ""
		if !p.PostedAt.IsZero() {
			posted = p.PostedAt.UTC().Format(time.RFC3339)
		}
		seenURL[canon] = true
		if p.Key != "" {
			seenKey[p.Key] = true
		}
		jobs = append(jobs, inbox.Job{
			Key:        p.Key,
			Title:      title,
			Company:    truncateUTF8(strings.TrimSpace(p.Company), inbox.MaxCompany),
			Location:   truncateUTF8(strings.TrimSpace(p.Location), inbox.MaxLocation),
			URL:        canon,
			ApplyURL:   applyURL,
			Remote:     p.Remote,
			Department: truncateUTF8(strings.TrimSpace(p.Department), inbox.MaxLocation),
			Snippet:    truncateUTF8(p.Description, inbox.MaxSnippet),
			Posted:     posted,
		})
	}
	return jobs, duplicates, rejected
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	s = s[:maxBytes]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// scheduledJobBoardWarnings returns warnings for any on-demand or retired job
// boards (hm, dc, ad, zr) still present in the scheduled watchlist, for
// `vani config check`.
func scheduledJobBoardWarnings(wl []sources.Board) []string {
	var warns []string
	for _, b := range wl {
		switch b.ATS {
		case posting.Himalayas, posting.Dice, posting.Adzuna:
			warns = append(warns, fmt.Sprintf("board %s/%s is no longer polled on a schedule; remove it from the watchlist and run `vani boards fetch %s` on demand instead",
				b.ATS, b.Token, b.ATS))
		case posting.ZipRecruiter:
			warns = append(warns, fmt.Sprintf("board %s/%s is no longer polled (ZipRecruiter's MCP client was removed); remove it from the watchlist and use the browser extension with `vani jobs ingest` instead",
				b.ATS, b.Token))
		}
	}
	return warns
}
