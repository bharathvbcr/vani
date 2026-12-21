package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/fieldtriage"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/inbox"
	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/avature"
	"github.com/bharathvbcr/Vani/internal/sources/oraclehcm"
	"github.com/bharathvbcr/Vani/internal/sources/page"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
	"github.com/bharathvbcr/Vani/internal/sources/workday"
)

// `vani jobs ingest` takes the jobs the extension scraped from a listing page
// (docs/EXTENSION_INGEST.md). It never writes the ledger while another process
// may own it: it validates, optionally saves the page as a watchlist board,
// spools the batch to <state dir>/inbox, and drains the spool itself only when
// the ledger lock is free. Otherwise the daemon's poll drains it.

// ingestInput is where `vani jobs ingest` reads its request. Tests replace it.
var ingestInput io.Reader = os.Stdin

// Test seams for deterministic concurrency verification in ingest.
var (
	ingestLoadOwnerIdentity = loadOwnerIdentity
	ingestBeforeInboxWrite  func()
)

// Values of the output's "search.status" and "analysis".
const (
	searchAdded        = "added"
	searchExists       = "exists"
	searchNotRequested = "not_requested"
	searchUnsupported  = "unsupported"
	searchInvalid      = "invalid"
	searchError        = "error" // the config could not be read or written; the jobs still queue

	analysisDaemon  = "daemon"
	analysisNextRun = "next_run"
)

type ingestSearchJSON struct {
	Status  string      `json:"status"`
	ATS     posting.ATS `json:"ats,omitempty"`
	Token   string      `json:"token,omitempty"`
	Company string      `json:"company,omitempty"`
	URL     string      `json:"url,omitempty"`
	Reason  string      `json:"reason,omitempty"`
}

type ingestJSON struct {
	Queued     int               `json:"queued"`
	Duplicates int               `json:"duplicates"`
	Rejected   []inbox.Rejection `json:"rejected"`
	Search     ingestSearchJSON  `json:"search"`
	Analysis   string            `json:"analysis"`
	// The failure is set on an exit-2 reply (the Swift host shows only "error"
	// on a non-zero exit); the other fields then say why.
	failure
}

// scrapeToken is the token of a batch that is not a saved pg board's own page.
// config.ValidBoard refuses its suffix, so no board's absence pass can reach
// those records.
func scrapeToken(host string) string {
	return hostSlugN(host, inbox.MaxTokenLen-len(config.ScrapeSuffix)) + config.ScrapeSuffix
}

func (e *env) jobsIngest(args []string) error {
	fs := e.newFlags("jobs ingest")
	asJSON := e.jsonFlag(fs, "request JSON on stdin, one JSON object on stdout")
	if err := parse(fs, args); err != nil {
		return err
	}
	out, err := e.ingest()
	if *asJSON {
		// Unlike reply, a refused batch writes its reply on a usage error too:
		// the caller needs every rejection.
		var v any = out
		switch {
		case out == nil:
			v = errorReply{err.Error(), envelopeCode(err)}
		case err != nil && out.Error == "":
			out.fail(err)
		}
		if werr := writeJSON(e.stdout, v); werr != nil {
			return werr
		}
		if err != nil && !errors.As(err, new(usageError)) {
			return errAlreadyReported
		}
		return err
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "queued %d, %d duplicate, %d rejected; search %s; analysis: %s\n",
		out.Queued, out.Duplicates, len(out.Rejected), out.Search.Status, out.Analysis)
	return nil
}

// ingest does the work. A non-nil result is printed even beside an error, so a
// caller that was refused for having no valid job still sees every rejection.
func (e *env) ingest() (*ingestJSON, error) {
	data, err := io.ReadAll(io.LimitReader(ingestInput, inbox.MaxStdinBytes+1))
	if err != nil {
		return nil, fmt.Errorf("jobs ingest: read stdin: %w", err)
	}
	req, err := inbox.ParseRequest(data)
	if err != nil {
		return nil, usagef("jobs ingest: %v", err)
	}
	ctx, stop := signalContext()
	defer stop()
	cfg, _, cfgErr := readConfig(e.configPath)
	if cfgErr != nil && !errors.Is(cfgErr, os.ErrNotExist) {
		return nil, fmt.Errorf("jobs ingest: read config for owner identity: %w", cfgErr)
	}
	identCtx, identCancel, identStore := resolveOwnerIdentityStore(ctx)
	ident, err := ingestLoadOwnerIdentity(identCtx, cfg, e.stateDir, identStore)
	identCancel()
	if err != nil {
		return nil, fmt.Errorf("jobs ingest: load owner identity: %w", err)
	}
	if ident.Scrubber().Overflow() {
		return nil, fmt.Errorf("jobs ingest: %w", llmbackend.ErrScrubberOverflow)
	}
	// URLs are scrubbed on the request, before Validate, so a refused job keeps
	// its index in the request.
	rawPage := req.Page.URL // for the saved board lookup only; never spooled
	pageRefuse, searchCut, urlRefused := scrubIngestURLs(&req, ident)
	jobs, dups, rejected := req.Validate()
	for k := range rejected {
		if reason, ok := urlRefused[rejected[k].Index]; ok {
			rejected[k].Reason = reason
		}
	}
	out := &ingestJSON{Queued: len(jobs), Duplicates: dups, Rejected: rejected, Search: ingestSearchJSON{Status: searchNotRequested}, Analysis: analysisNextRun}
	if out.Rejected == nil {
		out.Rejected = []inbox.Rejection{}
	}
	if pageRefuse != "" {
		out.Queued = 0
		out.Error, out.Code = "page.url "+pageRefuse, codeUsage
		return out, usagef("jobs ingest: %s", out.Error)
	}
	req.Page, jobs = scrubIngestBatch(req.Page, jobs, ident)
	company := ingestCompany(req.Page, jobs)
	// A batch folds under a token no board can have, unless its own page is the
	// saved pg board: a board's full listing ages every record under its token
	// that it does not list, so other scrapes must never share it.
	host := pageOrJobHost(req.Page, jobs)
	token := scrapeToken(host)

	held, heldBy := sources.Board{}, 0
	var wl []sources.Board
	if req.SaveSearch {
		wl, err = ingestWatchlist(e.configPath)
		if err != nil {
			return nil, fmt.Errorf("jobs ingest: read config for watchlist: %w", err)
		}
		held, heldBy = heldPageBoard(wl, rawPage, req.Page.URL)
	}
	saveNonHeld := func(curWL []sources.Board) {
		if searchCut && searchCutChangesBoard(rawPage, req.Page.URL, jobs, company, curWL) {
			// The scrub dropped a page parameter the selected adapter would
			// keep, for its value (it named the owner or held a contact). The
			// search left is not the one the user chose to save, so it is not
			// scheduled; the jobs still queue. A tracker, credential, or
			// parameter the adapter ignores does not count.
			out.Search = ingestSearchJSON{Status: searchInvalid, Reason: "the page's search named the owner or held a contact, and was cut to keep it out of the config; the cut search is not the one chosen, so it is not saved"}
			return
		}
		res, board, err := e.saveSearch(req.Page, jobs, company)
		if err != nil {
			// The jobs were validated and queueing needs no config: only the
			// search failed, and the reply says so.
			fmt.Fprintf(e.stderr, "vani: search not saved: %v\n", err)
			res, board = ingestSearchJSON{Status: searchError, Reason: err.Error()}, sources.Board{}
		}
		out.Search = res
		if board.ATS == posting.Page && (res.Status == searchAdded || res.Status == searchExists) &&
			board.URL != "" && board.URL == scrubPageURL(req.Page.URL) {
			token = strings.ToLower(board.Token)
		}
	}
	switch {
	case heldBy > 1:
		// The page as sent is more than one saved board, and its scrub changed
		// it: no token is safely its own, and the scrape token would key the
		// jobs apart from their first sighting.
		out.Queued = 0
		out.Search = ingestSearchJSON{Status: searchInvalid, Reason: ingestPageAmbiguousReason}
		out.Error, out.Code = "page.url "+ingestPageAmbiguousReason, codeUsage
		return out, usagef("jobs ingest: %s", out.Error)
	case heldBy == 1:
		// The page as sent is a saved pg board, but its scrub changed it (a new
		// owner word in its search, a parameter newly read as a credential): the
		// jobs fold under that board's token, as their first sighting did, and
		// the scrubbed search is not saved beside it.
		token = strings.ToLower(held.Token)
		out.Search = ingestSearchJSON{Status: searchExists, ATS: held.ATS, Token: held.Token, Company: held.Company,
			Reason: "this page is already a saved search; the scrub changed its URL, so its jobs fold under that board and nothing new is saved"}
	case req.SaveSearch:
		saveNonHeld(wl)
	}
	if len(jobs) == 0 {
		if out.Search.Status != searchAdded {
			reason := "and no search was saved"
			if len(out.Rejected) > 0 {
				reason = fmt.Sprintf("job %d: %s", out.Rejected[0].Index, out.Rejected[0].Reason)
			}
			out.Error, out.Code = "no job in the batch was valid: "+reason, codeUsage
			return out, usagef("jobs ingest: %s", out.Error)
		}
		return out, nil
	}

	if ingestBeforeInboxWrite != nil {
		ingestBeforeInboxWrite()
	}
	if heldBy == 1 {
		freshWL, err := ingestWatchlist(e.configPath)
		if err != nil {
			return nil, fmt.Errorf("jobs ingest: re-verify watchlist: %w", err)
		}
		curHeld, curBy := heldPageBoard(freshWL, rawPage, req.Page.URL)
		switch {
		case curBy > 1:
			out.Queued = 0
			out.Search = ingestSearchJSON{Status: searchInvalid, Reason: ingestPageAmbiguousReason}
			out.Error, out.Code = "page.url "+ingestPageAmbiguousReason, codeUsage
			return out, usagef("jobs ingest: %s", out.Error)
		case curBy == 1:
			held = curHeld
			token = strings.ToLower(held.Token)
			out.Search = ingestSearchJSON{Status: searchExists, ATS: held.ATS, Token: held.Token, Company: held.Company,
				Reason: "this page is already a saved search; the scrub changed its URL, so its jobs fold under that board and nothing new is saved"}
		default:
			// The matched board was removed or changed concurrently: do not
			// bind jobs to a removed board.
			token = scrapeToken(host)
			saveNonHeld(freshWL)
		}
	}

	sourceHost := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	b := inbox.Batch{Token: token, SourceHost: sourceHost, Company: company, Page: req.Page, SaveSearch: req.SaveSearch, Jobs: jobs}
	if _, err := inbox.Write(filepath.Join(e.stateDir, inbox.Dir), b); err != nil {
		return nil, fmt.Errorf("jobs ingest: %w", err)
	}
	// Drain now only if no one else owns the ledger. A held lock means a daemon
	// (or a run) is up, and its inbox poll or next run folds the batch.
	led, err := ledger.Open(filepath.Join(e.stateDir, "ledger"))
	switch {
	case errors.Is(err, ledger.ErrLocked):
		out.Analysis = analysisDaemon
		return out, nil
	case err != nil:
		return nil, fmt.Errorf("jobs ingest: the jobs are queued in the inbox, but the ledger could not be opened to fold them: %w", err)
	}
	defer led.Close()
	labelDirs, err := ingestLabelDirs(e.configPath)
	if err != nil {
		return nil, fmt.Errorf("jobs ingest: the jobs are queued in the inbox, but the config could not be read to fold them: %w", err)
	}
	res, err := drainInbox(ctx, led, e.stateDir, labelDirs, protectMarked(e.stateDir, func(f string, a ...any) { fmt.Fprintf(e.stderr, "vani: "+f+"\n", a...) }))
	if res.WorkedOnNote != "" {
		fmt.Fprintf(e.stderr, "vani: inbox: %s\n", res.WorkedOnNote)
	}
	if res.Report.Bad != nil {
		fmt.Fprintf(e.stderr, "vani: %d unreadable inbox file(s) moved to %s\n", len(res.Report.Bad), filepath.Join(e.stateDir, inbox.Dir, inbox.BadDir))
	}
	if err != nil {
		return nil, fmt.Errorf("jobs ingest: the jobs are queued in the inbox, but folding them failed: %w", err)
	}
	return out, nil
}

func ingestTextLeaks(s string, ident *ownerIdentity, sc *llmbackend.Scrubber) bool {
	if s == "" {
		return false
	}
	return ident.HasIdentifying(s) || sc.Scrub(s) != s
}

// scrubIngestSnippet drops each line of snippet that names the owner. A snippet
// with no such line is returned byte for byte: it becomes the posting's
// description, and a re-ingest that only trimmed or re-joined it would read as
// a changed posting. Lines keep their own endings; a lone "\r" is not a line
// break here, so such a snippet is one line and is dropped whole if it leaks.
func scrubIngestSnippet(snippet string, ident *ownerIdentity, sc *llmbackend.Scrubber) string {
	if snippet == "" {
		return ""
	}
	lines := strings.SplitAfter(snippet, "\n")
	var b strings.Builder
	dropped := false
	for _, line := range lines {
		if ingestTextLeaks(strings.TrimRight(line, "\r\n"), ident, sc) {
			dropped = true
			continue
		}
		b.WriteString(line)
	}
	if !dropped {
		return snippet
	}
	return strings.TrimRight(b.String(), "\r\n")
}

// ingestPageAmbiguousReason refuses a Save Search batch whose page, as sent,
// is more than one saved pg board while its scrubbed URL is none of them.
const ingestPageAmbiguousReason = "is more than one saved search once its scrub is undone, so Vani cannot tell which board its jobs belong to; nothing was queued"

// heldPageBoard looks up, read-only, the saved pg board a Save Search page as
// sent (raw) is, when its scrubbed URL (scrubbed) would no longer find it. A
// board is the raw page when it has the page's scheme, host and escaped path,
// the page holds every query key of the board's URL with equal ordered values,
// and the page's other keys are ones a saved board URL drops (trackingParam):
// the board was saved from this page, under the drop rules of its day. n is how
// many distinct boards match; n is 0 when none does, or when the single match
// is already the scrubbed URL (the save path finds it as before).
func heldPageBoard(wl []sources.Board, raw, scrubbed string) (b sources.Board, n int) {
	ru, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || ru.Hostname() == "" {
		return sources.Board{}, 0
	}
	rq, err := url.ParseQuery(ru.RawQuery)
	if err != nil {
		return sources.Board{}, 0
	}
	sc := scrubPageURL(scrubbed)
	var found []sources.Board
	for _, x := range wl {
		if x.ATS != posting.Page || x.URL == "" || !pageIsBoard(ru, rq, x.URL) {
			continue
		}
		if !slices.ContainsFunc(found, func(f sources.Board) bool { return sameBoard(f, x) }) {
			found = append(found, x)
		}
	}
	if len(found) > 1 {
		return sources.Board{}, len(found)
	}
	if len(found) == 1 && found[0].URL != sc {
		return found[0], 1
	}
	return sources.Board{}, 0
}

// pageIsBoard reports a page (u, its query q) that a saved board URL was
// scrubbed from (see heldPageBoard).
func pageIsBoard(u *url.URL, q url.Values, boardURL string) bool {
	bu, err := url.Parse(boardURL)
	if err != nil || !strings.EqualFold(bu.Scheme, u.Scheme) || !strings.EqualFold(bu.Host, u.Host) || bu.EscapedPath() != u.EscapedPath() {
		return false
	}
	bq, err := url.ParseQuery(bu.RawQuery)
	if err != nil {
		return false
	}
	for k, vals := range bq {
		if !slices.Equal(q[k], vals) {
			return false
		}
	}
	for k := range q {
		if _, ok := bq[k]; !ok && !trackingParam(k) {
			return false
		}
	}
	return true
}

// searchCutChangesBoard reports whether scrubbing rawPage to cleanPage changed
// the board that deriveBoard selects for this Save Search request. rawPage is
// never returned, logged, or saved.
func searchCutChangesBoard(rawPage, cleanPage string, jobs []inbox.Job, company string, wl []sources.Board) bool {
	rawURL := scrubPageURL(rawPage)
	if rawURL == "" {
		return true
	}
	rawBoard, rawRes := deriveBoard(rawURL, jobs, company, wl)
	cleanBoard, cleanRes := deriveBoard(cleanPage, jobs, company, wl)
	if rawRes.Status != "" || cleanRes.Status != "" {
		return rawRes.Status != cleanRes.Status
	}
	return !sameDerivedBoard(rawBoard, cleanBoard)
}

func sameDerivedBoard(a, b sources.Board) bool {
	if a.ATS != b.ATS || a.Token != b.Token || a.BoardName != b.BoardName ||
		a.Company != b.Company || a.Region != b.Region || a.Domain != b.Domain ||
		a.Icon != b.Icon || a.Host != b.Host || a.Search != b.Search ||
		a.MaxPostings != b.MaxPostings || a.URL != b.URL ||
		a.LinkPattern != b.LinkPattern || a.NextPattern != b.NextPattern ||
		a.ScrollSteps != b.ScrollSteps || a.WaitSelector != b.WaitSelector {
		return false
	}
	if !slices.Equal(a.Searches, b.Searches) || !maps.EqualFunc(a.Filters, b.Filters, slices.Equal[[]string]) {
		return false
	}
	if (a.Extract == nil) != (b.Extract == nil) {
		return false
	}
	return a.Extract == nil || *a.Extract == *b.Extract
}

// ingestURLLeakReason is the rejection of a URL whose host or path names the
// owner or holds an email address, or a job URL with a query parameter whose
// value does and that its posting key reads.
const ingestURLLeakReason = "url names the owner or holds a contact"

// ingestURLUncheckedReason refuses a URL the scrub cannot inspect: it has no
// host name, does not parse, or (a page URL) has a query url.ParseQuery
// refuses. Such a page URL would otherwise be spooled as sent, owner data and
// all.
const ingestURLUncheckedReason = "url has no host, does not parse, or has a query that does not parse, so it cannot be checked for owner data"

// ingestURLKeyReason refuses a job link with a credential parameter that its
// posting key reads. A job is keyed by its link as sent; dropping the
// parameter would key it apart from every other sighting of the same link, so
// the link is refused instead of rewritten.
const ingestURLKeyReason = "url carries a credential parameter (a token, session, password or user id) that its posting key would read; send the link without it"

// ingestURLScrub is what scrubIngestURL made of one URL.
type ingestURLScrub struct {
	clean  string // the URL to keep ("" when refused)
	refuse string // the reason the URL cannot be kept, or ""
	// byValue reports a query parameter that went for its value (it named the
	// owner or held a contact), not for its name.
	byValue bool
	// searchCut reports a dropped query parameter that a saved board URL keeps
	// (not a trackingParam): the search left is not the one on the page.
	searchCut bool
}

// scrubIngestURLs scrubs the page URL and every job URL of req in place (see
// scrubIngestURL). pageRefuse is the reason a nonempty page URL cannot be kept;
// searchCut reports a page parameter dropped that the saved search would have
// kept. A job URL that cannot be kept is emptied, so Validate refuses it at its
// own index, and its index is in refused with its reason.
//
// A job URL is never rewritten in a way its posting key sees: a job whose
// scrub would change its canonical URL (posting.CanonicalURL, which PageKey
// hashes) is refused. What the scrub may still remove from a queued job URL
// is only what the canonical URL drops anyway (userinfo, fragment, utm_*), so
// the key is the one the link as sent makes. A job URL over inbox.MaxURL is
// refused before the scrub can shorten it.
func scrubIngestURLs(req *inbox.Request, ident *ownerIdentity) (pageRefuse string, searchCut bool, refused map[int]string) {
	if strings.TrimSpace(req.Page.URL) != "" {
		s := scrubIngestURL(req.Page.URL, ident, true)
		if s.refuse != "" {
			return s.refuse, false, nil
		}
		if len(s.clean) > inbox.MaxPageURL {
			// The kept pairs are as sent, but url.URL may re-escape a path it
			// holds unescaped; such a page is refused here, with its reason,
			// rather than by the spool.
			return fmt.Sprintf("url exceeds %d bytes once scrubbed", inbox.MaxPageURL), false, nil
		}
		req.Page.URL, searchCut = s.clean, s.searchCut
	}
	for i := range req.Jobs {
		raw := req.Jobs[i].URL
		var s ingestURLScrub
		if len(strings.TrimSpace(raw)) > inbox.MaxURL {
			s.refuse = fmt.Sprintf("url exceeds %d bytes", inbox.MaxURL)
		} else {
			s = scrubIngestURL(raw, ident, false)
		}
		if s.refuse == "" && s.clean != raw && rekeys(raw, s.clean) {
			s.refuse = ingestURLKeyReason
			if s.byValue {
				s.refuse = ingestURLLeakReason
			}
		}
		if s.refuse != "" {
			if refused == nil {
				refused = map[int]string{}
			}
			refused[i] = s.refuse
			req.Jobs[i].URL = ""
			continue
		}
		req.Jobs[i].URL = s.clean
	}
	return "", searchCut, refused
}

// rekeys reports a scrubbed job URL whose canonical URL differs from the one
// the link as sent makes. A link with no canonical URL is left to Validate.
func rekeys(raw, clean string) bool {
	was, err := posting.CanonicalURL(raw)
	if err != nil {
		return false
	}
	now, err := posting.CanonicalURL(clean)
	return err != nil || now != was
}

// scrubIngestURL drops the userinfo, the fragment, every query parameter named
// for a credential (credentialParam), every parameter whose value names the
// owner or holds an email address, and a parameter named for a personal detail
// (personalParam) whose value holds a contact of any kind. It refuses the URL
// when the host or a path segment names the owner or holds an email address,
// and when a parameter the posting identity reads (postingIDParam: gh_jid and
// friends, a Greenhouse embed's single numeric token) holds one.
//
// A URL that has a host but no host name ("https://:443/x") is refused. A page
// URL (page) that has no host, does not parse, or has a query that does not
// parse is refused too: it is spooled as sent, so it must be inspected whole.
// A job URL like that is returned unchanged: Validate refuses a job URL with
// no host or that does not parse, and its canonical form (posting.CanonicalURL)
// keeps only the query pairs that parse, which are the ones checked here.
//
// Digit runs outside a personal parameter are not read as phone numbers: job
// ids are 10-digit runs on LinkedIn and Greenhouse. Ad and click trackers stay
// unless their value names the owner. A URL with nothing to drop is returned
// byte for byte.
func scrubIngestURL(raw string, ident *ownerIdentity, page bool) ingestURLScrub {
	keep := ingestURLScrub{clean: raw}
	unchecked := ingestURLScrub{refuse: ingestURLUncheckedReason}
	leak := ingestURLScrub{refuse: ingestURLLeakReason}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		if page {
			return unchecked
		}
		return keep
	}
	if u.Hostname() == "" {
		return unchecked
	}
	q, qerr := url.ParseQuery(u.RawQuery)
	if qerr != nil && page {
		return unchecked
	}
	if ingestURLPartLeaks(u.Hostname(), ident) {
		return leak
	}
	if ingestURLPathLeaks(u, ident) {
		return leak
	}
	changed := u.User != nil || u.Fragment != "" || u.RawFragment != ""
	u.Fragment, u.RawFragment, u.User = "", "", nil
	// Each pair is checked as sent as well as decoded: a '+' is a separator
	// the owner matcher joins across, but decodes to a space it does not.
	var pairs []string
	if u.RawQuery != "" {
		pairs = strings.Split(u.RawQuery, "&")
	}
	rawLeak := map[string]bool{}
	for _, p := range pairs {
		if _, err := url.ParseQuery(p); err != nil {
			continue
		}
		rk, rv, _ := strings.Cut(p, "=")
		if k, err := url.QueryUnescape(rk); err == nil && (ingestURLPartLeaks(rk, ident) || ingestURLPartLeaks(rv, ident)) {
			rawLeak[k] = true
		}
	}
	drop := map[string]bool{}
	for k, vals := range q {
		byValue := rawLeak[k] || ingestURLPartLeaks(k, ident)
		personal := personalParam(k)
		for _, v := range vals {
			byValue = byValue || ingestURLPartLeaks(v, ident) ||
				(personal && fieldtriage.ScrubContacts(v, llmbackend.RedactedMask) != v)
		}
		if postingIDParam(u, k, vals) {
			if byValue {
				return leak
			}
			continue
		}
		if byValue || credentialParam(k) {
			drop[k] = true
			keep.byValue = keep.byValue || byValue
			keep.searchCut = keep.searchCut || !trackingParam(k)
		}
	}
	if len(drop) > 0 {
		// The dropped pairs go from the query as sent; every kept pair stays
		// byte for byte and in order, so the query never grows. A pair whose
		// name does not decode is kept: a page with one was refused above, and
		// a job's canonical URL drops it.
		kept := make([]string, 0, len(pairs))
		for _, p := range pairs {
			rk, _, _ := strings.Cut(p, "=")
			if k, err := url.QueryUnescape(rk); err == nil && drop[k] {
				continue
			}
			kept = append(kept, p)
		}
		u.RawQuery = strings.Join(kept, "&")
		changed = true
	}
	if !changed {
		return keep
	}
	keep.clean = u.String()
	return keep
}

// ingestURLPathLeaks reports a path of u that names the owner or holds an
// email address. The decoded path is checked whole, and each segment of the
// path as sent is checked raw and decoded on its own: an escaped "/" ("%2F")
// splits an owner word across the decoded path's segments, but not across the
// segments as sent.
func ingestURLPathLeaks(u *url.URL, ident *ownerIdentity) bool {
	if ingestURLPartLeaks(u.Path, ident) {
		return true
	}
	for _, seg := range strings.Split(u.EscapedPath(), "/") {
		if ingestURLPartLeaks(seg, ident) {
			return true
		}
		if dec, err := url.PathUnescape(seg); err == nil && dec != seg && ingestURLPartLeaks(dec, ident) {
			return true
		}
	}
	return false
}

// postingIDParam reports a query parameter of u that the posting identity
// reads (joburl.IdentityParam), which the scrub must not drop by name. One
// named for a credential (a Greenhouse embed's token) counts only when it is
// held once and joburl.Normalize reads it: a second token value, or a token
// that is not a posting id, is an opaque credential, and the job is refused
// rather than stored with it.
func postingIDParam(u *url.URL, k string, vals []string) bool {
	if !joburl.IdentityParam(u, k) {
		return false
	}
	if !credentialParam(k) {
		return true
	}
	if len(vals) != 1 {
		return false
	}
	without := *u
	q := u.Query()
	q.Del(k)
	without.RawQuery = q.Encode()
	with, werr := joburl.Normalize(u.String())
	cut, cerr := joburl.Normalize(without.String())
	return werr == nil && cerr == nil && with != cut
}

// ingestURLPartLeaks reports a URL part (unescaped) that names the owner or
// holds an email address.
func ingestURLPartLeaks(s string, ident *ownerIdentity) bool {
	if s == "" {
		return false
	}
	if ident.HasIdentifying(s) {
		return true
	}
	return strings.Contains(s, "@") && fieldtriage.ScrubContacts(s, llmbackend.RedactedMask) != s
}

func scrubIngestBatch(p inbox.Page, jobs []inbox.Job, ident *ownerIdentity) (inbox.Page, []inbox.Job) {
	sc := ident.Scrubber()
	if ingestTextLeaks(p.Title, ident, sc) {
		p.Title = ""
	}
	out := make([]inbox.Job, len(jobs))
	for i, j := range jobs {
		if ingestTextLeaks(j.Title, ident, sc) {
			j.Title = llmbackend.RedactedMask
		}
		if ingestTextLeaks(j.Company, ident, sc) {
			j.Company = ""
		}
		if ingestTextLeaks(j.Location, ident, sc) {
			j.Location = ""
		}
		j.Snippet = scrubIngestSnippet(j.Snippet, ident, sc)
		if ingestTextLeaks(j.Posted, ident, sc) {
			j.Posted = ""
		}
		out[i] = j
	}
	return p, out
}

// saveSearch turns the listing page into a watchlist board and saves it. A
// page that cannot be a board is reported in the result and is not an error;
// only a config that cannot be read or written is.
func (e *env) saveSearch(page inbox.Page, jobs []inbox.Job, company string) (ingestSearchJSON, sources.Board, error) {
	cfg, err := e.loadConfig()
	if err != nil {
		return ingestSearchJSON{}, sources.Board{}, fmt.Errorf("jobs ingest: save search: %w", err)
	}
	board, res := deriveBoard(page.URL, jobs, company, cfg.Watchlist)
	if res.Status != "" {
		return res, sources.Board{}, nil
	}
	res = ingestSearchJSON{ATS: board.ATS, Token: board.Token, Company: board.Company, URL: scrubPageURL(page.URL)}
	// The user clicked "Save search", so the board's host joins allowed_hosts
	// (watchlist add --allow-host): without it config.Save refuses the board.
	switch err := addBoard(&cfg, board, true); {
	case errors.As(err, new(boardExistsError)):
		res.Status = searchExists
		return res, board, nil
	case errors.As(err, new(invalidBoardError)):
		return ingestSearchJSON{Status: searchInvalid, URL: res.URL, Reason: errors.Unwrap(err).Error()}, sources.Board{}, nil
	case err != nil:
		return ingestSearchJSON{}, sources.Board{}, err
	}
	switch board.ATS {
	case posting.Workday:
		// A board the adapter cannot list fails every daily run, so it is not saved.
		// The jobs are still queued: only the search is refused.
		if reason := workdayRefusal(board); reason != "" {
			return ingestSearchJSON{Status: searchInvalid, URL: res.URL, Reason: reason}, sources.Board{}, nil
		}
	case posting.OracleHCM:
		if reason := oracleHCMRefusal(board); reason != "" {
			return ingestSearchJSON{Status: searchInvalid, URL: res.URL, Reason: reason}, sources.Board{}, nil
		}
	case posting.Page:
		if reason := pageRefusal(board); reason != "" {
			return ingestSearchJSON{Status: searchInvalid, URL: res.URL, Reason: reason}, sources.Board{}, nil
		}
	}
	// Everything slow is done: the lock is held only for the re-read and the
	// save, and the board is applied to the config as it is now, so an edit made
	// while the size check ran (config exclude --set, another add) is kept.
	var addErr error
	err = e.updateConfig(func(c *config.Config) error {
		addErr = addBoard(c, board, true)
		return addErr
	})
	switch {
	case errors.As(addErr, new(boardExistsError)):
		res.Status = searchExists // added by someone else meanwhile
		return res, board, nil
	case errors.As(addErr, new(invalidBoardError)):
		return ingestSearchJSON{Status: searchInvalid, URL: res.URL, Reason: errors.Unwrap(addErr).Error()}, sources.Board{}, nil
	case err != nil:
		return ingestSearchJSON{}, sources.Board{}, fmt.Errorf("jobs ingest: save search: %w", err)
	}
	res.Status = searchAdded
	return res, board, nil
}

// workdayCheckTimeout bounds the one size check a Workday save makes. The Swift
// host kills `vani jobs ingest` at 30 s (JobIngest.swift, ingestTimeout), so the
// check must end well before that for the CLI to still reply with its reason.
const workdayCheckTimeout = 10 * time.Second

// checkWorkdaySize asks the board's Workday host how big the search is. Tests
// replace it so no test reaches the network.
var checkWorkdaySize = func(ctx context.Context, b sources.Board) error {
	// The user clicked "Save search", so the board's host may be asked, the same
	// host addBoard puts in allowed_hosts.
	c, err := egress.New(egress.Config{AllowedHosts: []string{b.Host}})
	if err != nil {
		return err
	}
	return workday.CheckSize(ctx, c, b)
}

// checkOracleHCMSize asks the board's Oracle HCM host how big the search is,
// as checkWorkdaySize does for Workday. Tests replace it too.
var checkOracleHCMSize = func(ctx context.Context, b sources.Board) error {
	c, err := egress.New(egress.Config{AllowedHosts: []string{b.Host}})
	if err != nil {
		return err
	}
	return oraclehcm.CheckSize(ctx, c, b)
}

// workdayRefusal is why a Workday search cannot be saved, or "" when it can.
func workdayRefusal(b sources.Board) string { return sizeRefusal("Workday", checkWorkdaySize, b) }

// oracleHCMRefusal is why an Oracle HCM search cannot be saved, or "" when it
// can: JPMorgan's unfiltered board counts 7,317 postings.
func oracleHCMRefusal(b sources.Board) string {
	return sizeRefusal("Oracle HCM", checkOracleHCMSize, b)
}

// sizeRefusal is why a name board search cannot be saved, or "" when it can. A
// search over the adapter's posting cap is refused with the way out; a check
// that could not run is refused too, as unchecked, never as fine.
func sizeRefusal(name string, check func(context.Context, sources.Board) error, b sources.Board) string {
	ctx, cancel := context.WithTimeout(context.Background(), workdayCheckTimeout)
	defer cancel()
	err := check(ctx, b)
	switch {
	case err == nil:
		return ""
	case errors.Is(err, srcutil.ErrTooManyPostings):
		return fmt.Sprintf("this %s search lists more postings than Vani can follow (%v); narrow it with search terms and save it again", name, err)
	}
	return fmt.Sprintf("could not check how many postings this %s search lists, so it was not saved; try again: %v", name, err)
}

// checkPageRobots asks the board's host whether its robots.txt allows Vani to
// fetch path. Tests replace it so no test reaches the network.
var checkPageRobots = func(ctx context.Context, host, path string) (bool, error) {
	c, err := egress.New(egress.Config{AllowedHosts: []string{host}})
	if err != nil {
		return false, err
	}
	return page.RobotsAllows(ctx, c, host, path)
}

// pageRefusal is why a careers-page (pg) search cannot be saved, or "" when it
// can. Lightpanda runs with --obey-robots, so a path the host's robots.txt
// disallows fails every daily run with RobotsBlocked (revolutpeople.com
// /biorce/public/careers, 2026-10-26). A check that could not run is refused
// too, as unchecked, never as fine.
func pageRefusal(b sources.Board) string {
	u, err := url.Parse(b.URL)
	if err != nil || u.Hostname() == "" {
		return "the page URL is not a valid https URL"
	}
	host := strings.ToLower(u.Hostname())
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	ctx, cancel := context.WithTimeout(context.Background(), workdayCheckTimeout)
	defer cancel()
	allowed, err := checkPageRobots(ctx, host, path)
	switch {
	case errors.Is(err, page.ErrCrawlDelayTooLong):
		return fmt.Sprintf("%s's robots.txt asks for a Crawl-delay above Vani's %s cap, so Vani cannot fetch this page on a schedule", host, page.MaxInterval)
	case err != nil:
		return fmt.Sprintf("could not check %s's robots.txt, so this search was not saved; try again: %v", host, err)
	case !allowed:
		return fmt.Sprintf("%s's robots.txt disallows %s, so Vani cannot fetch this page on a schedule", host, path)
	}
	return ""
}

// aggregatorReason is why a job site's page cannot be a saved search, and
// what to use instead where Vani has a way: a native board for the job boards
// it reads through their own APIs or search servers (Himalayas, Remote OK,
// Adzuna, Dice, ZipRecruiter), or the Indeed skill for Indeed.
func aggregatorReason(host string) string {
	if msg := posting.AggregatorGuidanceOfHost(host); msg != "" {
		return msg
	}
	return host + " needs a signed-in browser; Vani cannot search it on its own"
}

func isAggregator(host string) bool {
	return posting.IsAggregatorHost(host)
}

// deriveBoard maps a listing page to the board that searches it. When the page
// cannot be a board it returns a result whose Status is set (unsupported or
// invalid); otherwise Status is "" and the caller adds the board. wl is the
// current watchlist, for a page board's unique token.
func deriveBoard(pageURL string, jobs []inbox.Job, company string, wl []sources.Board) (sources.Board, ingestSearchJSON) {
	scrubbed := scrubPageURL(pageURL)
	fail := func(status, format string, a ...any) (sources.Board, ingestSearchJSON) {
		return sources.Board{}, ingestSearchJSON{Status: status, URL: scrubbed, Reason: fmt.Sprintf(format, a...)}
	}
	u, err := url.Parse(strings.TrimSpace(pageURL))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return fail(searchInvalid, "the page URL is not an https URL")
	}
	host := strings.ToLower(u.Hostname())
	segs := pathSegments(u.Path)
	first := ""
	if len(segs) > 0 {
		first = segs[0]
	}
	if isAggregator(host) {
		return fail(searchUnsupported, "%s", aggregatorReason(host))
	}
	b, known, err := sources.BoardFromURL(u)
	if err != nil {
		return fail(searchInvalid, "%v", err)
	}
	if known {
		if sources.SupportsSavedSearch(b.ATS) {
			b.Company = company
			// Every search of one Jibe client shares the token (jb/<client>), so a
			// second search with other keywords or filters would match the saved
			// board and be reported as already saved while daily runs keep the
			// first search. Such a search keeps the careers-page route it had
			// before Jibe URLs were matched natively; the same search is the
			// saved board.
			if b.ATS != posting.Jibe || !conflictsWithSavedSearch(wl, b) {
				return b, ingestSearchJSON{}
			}
		}
	}

	// A page of an Avature portal already on the watchlist is that board. An
	// Avature portal has no host of its own to recognise, so a host the owner
	// has not added is a careers page like any other.
	for _, x := range wl {
		if x.ATS != posting.Avature || !strings.EqualFold(strings.TrimSpace(x.Host), host) {
			continue
		}
		if lp, err := avature.ParseListURL(x.URL, x.Host); err == nil && lp.Portal == first {
			return x, ingestSearchJSON{}
		}
	}

	// Any other https page is a careers page, read by the pg adapter.
	for _, x := range wl {
		if x.ATS == posting.Page && x.URL == scrubbed {
			return x, ingestSearchJSON{}
		}
	}
	if len(jobs) > page.MaxLinks {
		return fail(searchInvalid, "this page lists %d jobs, over the %d limit for a saved careers page; narrow the search on the page and save it again", len(jobs), page.MaxLinks)
	}
	pattern, reason := linkPattern(pageURL, jobs)
	if reason != "" {
		return fail(searchInvalid, "%s", reason)
	}
	token := hostSlug(host)
	if slicesContainsBoard(wl, posting.Page, token) {
		sum := sha256.Sum256([]byte(u.EscapedPath() + "?" + sortedQuery(scrubbed)))
		token = hostSlugN(host, inbox.MaxTokenLen-9) + "-" + hex.EncodeToString(sum[:4])
		if slicesContainsBoard(wl, posting.Page, token) {
			return fail(searchInvalid, "a different saved search already uses this page's name")
		}
	}
	return sources.Board{ATS: posting.Page, Token: token, Company: company, URL: scrubbed, LinkPattern: pattern}, ingestSearchJSON{}
}

// conflictsWithSavedSearch reports whether wl holds b's board (sameBoard) with
// a different search or filters.
func conflictsWithSavedSearch(wl []sources.Board, b sources.Board) bool {
	for _, x := range wl {
		if !sameBoard(x, b) {
			continue
		}
		if strings.TrimSpace(x.Search) != strings.TrimSpace(b.Search) ||
			!maps.EqualFunc(x.Filters, b.Filters, slices.Equal[[]string]) {
			return true
		}
	}
	return false
}

func slicesContainsBoard(wl []sources.Board, ats posting.ATS, token string) bool {
	for _, x := range wl {
		if sameBoard(x, sources.Board{ATS: ats, Token: token}) {
			return true
		}
	}
	return false
}

func sortedQuery(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil {
		return u.Query().Encode()
	}
	return ""
}

func pathSegments(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// linkPattern derives a page board's link_pattern from the scraped job URLs:
// ^https://{host}/{longest common leading directory path}. Every job URL must
// match it and there must be at least two, on one host that is either same-site
// with pageURL or a recognized ATS host. The prefix ends at a whole path
// segment, so /jobs/123 and /jobs/124 give /jobs/, never /jobs/12.
func linkPattern(pageURL string, jobs []inbox.Job) (pattern, reason string) {
	if len(jobs) < 2 {
		return "", "need at least two different job links to derive a link pattern"
	}
	pu, err := url.Parse(strings.TrimSpace(pageURL))
	if err != nil || pu.Scheme != "https" || pu.Hostname() == "" {
		return "", "the page URL is not a valid https URL"
	}
	pageHost := pu.Hostname()
	var host string
	var hostName string
	var common []string
	for i, j := range jobs {
		u, err := url.Parse(j.URL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" {
			return "", "job links are not all https"
		}
		h := strings.ToLower(u.Host)
		hn := strings.ToLower(u.Hostname())
		dirs := pathSegments(u.Path)
		if len(dirs) > 0 {
			dirs = dirs[:len(dirs)-1] // the last segment is the job itself
		}
		if i == 0 {
			host, hostName, common = h, hn, dirs
			continue
		}
		if h != host {
			return "", "job links span more than one host"
		}
		n := 0
		for n < len(common) && n < len(dirs) && common[n] == dirs[n] {
			n++
		}
		common = common[:n]
	}
	if !inbox.AllowedJobHost(hostName, pageHost) {
		return "", "job links point to a host outside this listing site and recognized ATS domains"
	}
	if len(common) == 0 {
		return "", fmt.Sprintf("the job links share no path on %s; add the board with `vani watchlist add --ats pg` and a link pattern", host)
	}
	var sb strings.Builder
	sb.WriteString("^https://" + regexp.QuoteMeta(host) + "/")
	for _, s := range common {
		sb.WriteString(regexp.QuoteMeta(s) + "/")
	}
	pattern = sb.String()
	if len(pattern) > 256 {
		return "", "the job links' common path is too long for a link pattern"
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", "the job links' common path is not a valid link pattern"
	}
	for _, j := range jobs {
		if !re.MatchString(j.URL) {
			return "", "a job link does not match the derived link pattern"
		}
	}
	return pattern, ""
}

// trackingParam reports whether a query parameter is dropped from a saved
// listing URL: a click tracker, or anything that can carry a credential. The
// board URL is saved 0600 and fetched daily, so a signed-in page's access_token
// must not ride along. Search parameters (q, location, department, keywords)
// are the search and stay; an allowlist was rejected because they vary per ATS.
// A parameter named for a personal detail (personalParam) is a filter here: it
// goes only when its value names the owner or holds a contact, which the
// ingest scrub decides before the page reaches the saved board.
func trackingParam(k string) bool {
	switch lk := strings.ToLower(k); lk {
	case "gclid", "fbclid", "msclkid", "ref", "refid", "trk", "trackingid":
		return true
	default:
		if strings.HasPrefix(lk, "utm_") {
			return true
		}
	}
	return credentialParam(k)
}

// credentialParam reports a query parameter named for a credential or an
// account: whatever its value, it is dropped from a saved URL and keeps a job
// link from being queued (scrubIngestURL).
//
// The name is split into words at anything that is not a letter or digit and
// at camelCase humps ("accessToken" = access, token). A word in credentialWords
// drops the parameter, whole or as two adjacent words joined (user_id, userId
// and userid; e_mail; pass_word), as does a word that starts with session,
// email, password or credential, contains "sessid" (PHPSESSID), or ends in
// token, secret or jwt ("idtoken"). "key" drops it only as the word on its own
// or after api, access, secret or private ("api_key", "apiKey", "apikey"):
// jobKey, sortKey and "monkey" are not credentials and stay, as do "keywords",
// "author", "state" (a US state) and "code" (a job code).
func credentialParam(k string) bool {
	words := paramWords(k)
	for i, w := range words {
		if credentialWords[w] || (i > 0 && credentialWords[words[i-1]+w]) {
			return true
		}
		if w == "key" {
			if i == 0 && len(words) == 1 {
				return true
			}
			if i > 0 {
				switch words[i-1] {
				case "api", "access", "secret", "private":
					return true
				}
			}
		}
		if strings.HasPrefix(w, "session") || strings.HasPrefix(w, "email") ||
			strings.HasPrefix(w, "password") || strings.HasPrefix(w, "credential") ||
			strings.Contains(w, "sessid") ||
			strings.HasSuffix(w, "token") || strings.HasSuffix(w, "secret") || strings.HasSuffix(w, "jwt") {
			return true
		}
	}
	return false
}

// personalParam reports a query parameter named for a personal detail that is
// not a credential: a phone, a first, last or full name, an applicant or a
// candidate. Such a name is also an ordinary filter on some careers pages
// (candidate_type=experienced), so the scrub drops it only when its value
// names the owner or holds a contact, a phone number included.
func personalParam(k string) bool {
	if credentialParam(k) {
		return false
	}
	words := paramWords(k)
	for i, w := range words {
		if personalWords[w] || (i > 0 && personalWords[words[i-1]+w]) {
			return true
		}
		if i == 0 {
			continue
		}
		switch w {
		case "name":
			switch words[i-1] {
			case "first", "last", "full", "given", "family", "middle", "legal", "preferred",
				"user", "applicant", "candidate":
				return true
			}
		case "number":
			switch words[i-1] {
			case "mobile", "cell", "contact":
				return true
			}
		}
	}
	return false
}

// credentialWords make a parameter a credential on their own, whole or as two
// adjacent words joined (credentialParam). A user name or id names an account.
var credentialWords = map[string]bool{
	"token": true, "auth": true, "authorization": true, "secret": true, "email": true, "session": true, "sid": true, "jsessionid": true,
	"password": true, "passwd": true, "pwd": true, "jwt": true, "bearer": true, "signature": true, "sig": true, "csrf": true, "xsrf": true, "otp": true,
	"apikey": true, "accesskey": true, "secretkey": true, "privatekey": true,
	"username": true, "userid": true,
}

// personalWords make a parameter personal on their own, whole or as two
// adjacent words joined (personalParam).
var personalWords = map[string]bool{
	"phone": true, "telephone": true, "tel": true, "cellphone": true,
	"fname": true, "lname": true, "firstname": true, "lastname": true, "fullname": true,
	"givenname": true, "familyname": true, "surname": true, "applicant": true, "candidate": true,
}

// paramWords lower-cases k's words (see trackingParam).
func paramWords(k string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	var prev rune
	for _, r := range k {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && unicode.IsLower(prev):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
		prev = r
	}
	flush()
	return words
}

// scrubPageURL is the page URL without tracking parameters, fragment or
// userinfo, or "" when it does not parse.
func scrubPageURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	u.Fragment, u.RawFragment, u.User = "", "", nil
	q := u.Query()
	for k := range q {
		if trackingParam(k) {
			q.Del(k)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func pageOrJobHost(page inbox.Page, jobs []inbox.Job) string {
	if u, err := url.Parse(strings.TrimSpace(page.URL)); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	for _, j := range jobs {
		if u, err := url.Parse(j.URL); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	return ""
}

// hostSlug is a host as a board token: lower-case letters and digits, runs of
// anything else one "-".
func hostSlug(host string) string { return hostSlugN(host, inbox.MaxTokenLen) }

func hostSlugN(host string, limit int) string {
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
	s := strings.Trim(sb.String(), "-")
	if len(s) > limit {
		s = strings.Trim(s[:limit], "-")
	}
	if s == "" {
		return "page"
	}
	return s
}

var (
	genericTitleRE = regexp.MustCompile(`(?i)^(?:open\s+(?:roles|positions)|current\s+(?:job\s+)?openings|job\s+openings|openings|jobs|job\s+board|careers(?:\s+home|\s+page)?|back\s+to\s+(?:careers|jobs)|career\s+opportunities|job\s+opportunities|available\s+(?:positions|roles)|all\s+(?:jobs|positions|roles)|search\s+(?:for\s+)?(?:jobs|careers|positions|roles)|explore\s+(?:jobs|careers|opportunities|roles)|find\s+a\s+job|work\s+with\s+us|(?:come\s+)?join\s+(?:our\s+team|us)|we(?:'re|\s+are)\s+hiring)(?:\s*\(\d+\))?$`)
	genericCountRE = regexp.MustCompile(`(?i)^(?:(?:we\s+have|there\s+are|showing|found|view(?:\s+all)?|browse(?:\s+all)?)\s+)?\d+\+?\s+(?:open\s+|available\s+|current\s+)?(?:positions?|roles?|jobs?|openings?)$`)
)

func isGenericCompanyLabel(s string) bool {
	t := strings.TrimSpace(s)
	return t == "" || genericTitleRE.MatchString(t) || genericCountRE.MatchString(t)
}

// ingestCompany is the batch's fallback company: the majority company of the
// scraped jobs (the first to reach the top count wins a tie), else the page
// title (unless it is generic career-page boilerplate), else the host.
func ingestCompany(page inbox.Page, jobs []inbox.Job) string {
	count := map[string]int{}
	var order []string
	for _, j := range jobs {
		if isGenericCompanyLabel(j.Company) {
			continue
		}
		k := strings.ToLower(j.Company)
		if count[k] == 0 {
			order = append(order, j.Company)
		}
		count[k]++
	}
	best, n := "", 0
	for _, c := range order {
		if count[strings.ToLower(c)] > n {
			best, n = c, count[strings.ToLower(c)]
		}
	}
	if best == "" {
		if t := strings.TrimSpace(page.Title); !isGenericCompanyLabel(t) {
			best = t
		}
	}
	if best == "" {
		best = pageOrJobHost(page, jobs)
	}
	if len(best) > inbox.MaxCompany {
		best = best[:inbox.MaxCompany]
		for !utf8.ValidString(best) {
			best = best[:len(best)-1]
		}
	}
	return best
}

// drainResult is what one drainInbox did.
type drainResult struct {
	Report inbox.DrainReport
	// New, ListedDuplicate, Known, Invalid and Repeated count the folded
	// batches' jobs (Report.Jobs), each job in one of them at most: New is
	// stored new and Live, ListedDuplicate is stored new as a duplicate of
	// another record (pipeline.Summary.ListedDuplicate), Known is a record the
	// ledger already held (knownOf), Invalid had no usable key (no page key,
	// or pipeline.Summary.Invalid), Repeated repeats a key earlier in its
	// batch (the fold skips it uncounted). What they leave is unaccounted().
	New, ListedDuplicate, Known, Invalid, Repeated int
	// Duplicate sums the batches' pipeline.Summary.Duplicate: the jobs in
	// ListedDuplicate and the other records the folds marked as their twins.
	// Its part past ListedDuplicate is not a job of Report.Jobs.
	Duplicate int
	// WorkedOnNote names the owner's-work stores the drain could not read
	// (protectReconciler); empty when every check ran.
	WorkedOnNote string
	// Live lists the postings the folded batches name that are Live now, in
	// fold order: the ones that still wait for triage.
	Live []posting.Key
}

// knownOf is the listed postings a fold found already stored, whatever it did
// to them: every listed outcome of pipeline.Summary but New, ListedDuplicate
// and Invalid (Duplicate also counts marked records, not listed ones). An outcome
// Summary gains later and this does not name shows up as unaccounted, never in
// another bucket.
func knownOf(s pipeline.Summary) int {
	return s.Changed + s.Kept + s.Rerendered + s.Redated + s.Refreshed + s.Unchanged + s.Revived + s.Reappeared
}

// repeatedKeys is how many of ps repeat a key earlier in ps, the ones a fold
// skips without counting. A posting with no key is the fold's Invalid, not a
// repeat. A batch's URLs are unique and canonical (inbox.Batch.Validate), so
// this is zero unless two of them share a page key.
func repeatedKeys(ps []posting.Posting) int {
	seen := make(map[posting.Key]bool, len(ps))
	n := 0
	for _, p := range ps {
		if p.Key == "" || p.Key.ATS() == "" {
			continue
		}
		if seen[p.Key] {
			n++
		}
		seen[p.Key] = true
	}
	return n
}

// unaccounted is the folded jobs no count names: Report.Jobs less New,
// ListedDuplicate, Known, Invalid and Repeated. It is negative when the counts
// overrun the jobs, and is reported as it is, never folded into another bucket.
func (r drainResult) unaccounted() int {
	return r.Report.Jobs - r.New - r.ListedDuplicate - r.Known - r.Invalid - r.Repeated
}

// inboxFoldLine is the drain's log line. Its job buckets add up to the job
// count, any remainder printed as unaccounted; the other records the folds
// marked as duplicates are not jobs of the batches and are said apart.
func inboxFoldLine(r drainResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "inbox: folded %d batch(es), %d job(s): %d new, %d already known", r.Report.Folded, r.Report.Jobs, r.New, r.Known)
	for _, p := range []countPart{
		{r.ListedDuplicate, "duplicate of a stored job"},
		{r.Invalid, "invalid"},
		{r.Repeated, "repeated in a batch"},
	} {
		if p.n > 0 {
			fmt.Fprintf(&b, ", %d %s", p.n, p.label)
		}
	}
	if u := r.unaccounted(); u != 0 {
		fmt.Fprintf(&b, ", %d unaccounted", u)
	}
	if m := r.Duplicate - r.ListedDuplicate; m != 0 {
		fmt.Fprintf(&b, "; %d other record(s) marked as duplicates", m)
	}
	return b.String()
}

// inboxDrainLimit is how many spooled files one drain takes.
const inboxDrainLimit = inbox.MaxDrainFiles

// ingestWatchlist reads the current watchlist from configPath. A missing config
// file (os.ErrNotExist) means an empty watchlist on first run; any other read
// error is returned so callers fail closed.
func ingestWatchlist(configPath string) ([]sources.Board, error) {
	cfg, _, err := readConfig(configPath)
	switch {
	case err == nil:
		return cfg.Watchlist, nil
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	default:
		return nil, err
	}
}

// ingestLabelDirs is the extra eval label directories a drain outside the
// daemon reads the owner's work from. No config file is the default config,
// which names none; a config that exists but does not read is an error, so a
// worked-on posting labelled in a configured directory is never folded
// unprotected.
func ingestLabelDirs(configPath string) ([]string, error) {
	cfg, _, err := readConfig(configPath)
	switch {
	case err == nil:
		return cfg.EvalLabelsDirs, nil
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	default:
		return nil, err
	}
}

// drainInbox folds the spooled batches into led with ReconcilePartial (no
// absence pass), with the owner's protections (protectReconciler): the marks
// protect reads and the owner's work in stateDir and labelDirs. The caller
// owns led and must be its only writer meanwhile.
func drainInbox(ctx context.Context, led ledger.Ledger, stateDir string, labelDirs []string, protect func(posting.Key) bool) (drainResult, error) {
	var res drainResult
	rec := pipeline.NewReconciler(led)
	workedNote := protectReconciler(rec, led, stateDir, labelDirs, protect)
	seen := map[posting.Key]bool{}
	var keys []posting.Key
	rep, err := inbox.Drain(ctx, filepath.Join(stateDir, inbox.Dir), inboxDrainLimit, func(b inbox.Batch) error {
		ps := b.Postings()
		board := sources.Board{ATS: posting.Page, Token: b.Token, Company: b.Company}
		sum, err := rec.ReconcilePartial(ctx, board, ps, now())
		if err != nil {
			return fmt.Errorf("fold batch: %w", err)
		}
		// Counted only once the batch folded, as Drain counts its jobs.
		res.New += sum.New
		res.ListedDuplicate += sum.ListedDuplicate
		res.Known += knownOf(sum)
		res.Invalid += sum.Invalid + len(b.Jobs) - len(ps)
		res.Repeated += repeatedKeys(ps)
		res.Duplicate += sum.Duplicate
		for _, p := range ps {
			if !seen[p.Key] {
				seen[p.Key] = true
				keys = append(keys, p.Key)
			}
		}
		return nil
	})
	res.Report = rep
	res.WorkedOnNote = workedNote()
	for _, k := range keys {
		if r, ok := led.Get(k); ok && r.Status == posting.Live {
			res.Live = append(res.Live, k)
		}
	}
	return res, err
}

// protectMarked says which postings the user marked, which dedupe must never
// demote to Duplicate. Only the marks are read, never the notes. If the marks
// cannot be read every posting counts as marked: a check that could not run
// must not let a mark be demoted.
func protectMarked(stateDir string, warnf func(string, ...any)) func(posting.Key) bool {
	m, err := marks.ReadMarks(marks.Dir(stateDir))
	if err != nil {
		warnf("marks unreadable; dedupe will not demote, and exclusions will not drop, any existing posting: %v", err)
		return func(posting.Key) bool { return true }
	}
	return func(k posting.Key) bool { _, ok := m[k]; return ok }
}
