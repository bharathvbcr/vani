// Package himalayas implements a board-discovery provider backed by Himalayas'
// approved public search API (GET https://himalayas.app/jobs/api/search,
// docs/LEGAL.md). It extracts employer ATS boards from each job's
// applicationLink via sources.BoardFromURL so the owner can add those boards
// to their watchlist; it never creates postings directly.
package himalayas

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/discover"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

const (
	// ProviderName is the discover.Provider identifier for Himalayas.
	ProviderName = "himalayas"
	// Host is the single egress host this provider contacts.
	Host = "himalayas.app"
	// Attribution is the source credit required by Himalayas' API terms.
	Attribution = "Himalayas (https://himalayas.app)"
	// SearchURL is the documented public search endpoint.
	SearchURL = "https://" + Host + "/jobs/api/search"

	// Bounds. All are ceilings.
	PageSize     = 20
	DefaultPages = 1
	MaxPages     = 3
	PageGap      = 2 * time.Second
	MaxBody      = 4 << 20
	MaxSearch    = 200
	maxName      = 120
	maxURL       = 2048
	retryBudget  = 15 * time.Second
)

const (
	reasonBadURL   = "the application link is not a usable https URL"
	reasonNoBoard  = "the application link names no supported ATS board"
	reasonRefused  = "board refused: "
	reasonBadToken = "the board token holds non-printable characters"
)

// Provider queries Himalayas' public search API through Doer.
type Provider struct {
	Doer  egress.Doer
	Pages int
	Gap   time.Duration
	Sleep func(ctx context.Context, d time.Duration) error
}

func (Provider) Name() string        { return ProviderName }
func (Provider) Host() string        { return Host }
func (Provider) Attribution() string { return Attribution }

type searchResponse struct {
	TotalCount *int              `json:"totalCount"`
	Jobs       []json.RawMessage `json:"jobs"`
}

type wireJob struct {
	CompanyName     string `json:"companyName"`
	CompanySlug     string `json:"companySlug"`
	ApplicationLink string `json:"applicationLink"`
	GUID            string `json:"guid"`
}

// Search reads up to MaxPages pages from Himalayas' search API and extracts
// employer ATS candidate boards from applicationLink.
func (p Provider) Search(ctx context.Context, q discover.Query) (discover.ProviderResult, error) {
	if p.Doer == nil {
		return discover.ProviderResult{}, errors.New("himalayas discover: no http doer configured")
	}
	search := strings.TrimSpace(q.Search)
	switch {
	case search == "":
		return discover.ProviderResult{}, errors.New("himalayas discover: a search is required")
	case len(search) > MaxSearch:
		return discover.ProviderResult{}, fmt.Errorf("himalayas discover: the search is over %d bytes", MaxSearch)
	case !utf8.ValidString(search) || strings.ContainsFunc(search, unicode.IsControl):
		return discover.ProviderResult{}, errors.New("himalayas discover: the search holds control characters or invalid UTF-8")
	}
	pages := p.Pages
	if q.Pages > 0 {
		pages = q.Pages
	}
	if pages == 0 {
		pages = DefaultPages
	}
	if pages < 1 || pages > MaxPages {
		return discover.ProviderResult{}, fmt.Errorf("himalayas discover: pages %d must be within 1..%d", pages, MaxPages)
	}
	gap := p.Gap
	if gap <= 0 {
		gap = PageGap
	}
	pacer := srcutil.Pacer{Every: gap, Budget: gap * MaxPages, Sleep: p.Sleep}
	ctx = srcutil.WithRetryBudget(ctx, retryBudget)

	type agg struct {
		board    sources.Board
		postings int
		names    map[string]int
		order    []string
	}
	boards := map[string]*agg{}
	var boardKeys []string
	unreadable := map[string]int{}
	seen := map[string]bool{}

	meta := discover.ProviderMeta{
		Name:        ProviderName,
		Host:        Host,
		Attribution: Attribution,
	}

	for page := 1; page <= pages; page++ {
		if err := pacer.Wait(ctx); err != nil {
			if page == 1 || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return discover.ProviderResult{}, err
			}
			meta.Stopped = fmt.Sprintf("page %d was not read: %v", page, err)
			break
		}
		raw, total, err := p.fetchPage(ctx, search, page)
		if err != nil {
			if page == 1 || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return discover.ProviderResult{}, err
			}
			meta.Stopped = fmt.Sprintf("page %d was not read: %v", page, err)
			break
		}
		meta.Pages++
		meta.Total = total
		meta.Fetched += len(raw)

		for _, item := range raw {
			var w wireJob
			if err := json.Unmarshal(item, &w); err != nil {
				meta.Skipped++
				continue
			}
			dedupKey := w.GUID
			if dedupKey == "" {
				dedupKey = w.ApplicationLink
			}
			if dedupKey != "" {
				if seen[dedupKey] {
					meta.Repeated++
					continue
				}
				seen[dedupKey] = true
			}
			b, reason := boardFromLink(w.ApplicationLink, search)
			if reason != "" {
				unreadable[reason]++
				continue
			}
			key := string(b.ATS) + ":" + strings.ToLower(b.Token)
			a := boards[key]
			if a == nil {
				a = &agg{board: b, names: map[string]int{}}
				boards[key] = a
				boardKeys = append(boardKeys, key)
			}
			a.postings++
			company := cleanName(w.CompanyName)
			if company == "" {
				company = cleanName(w.CompanySlug)
			}
			if company != "" {
				if a.names[company] == 0 {
					a.order = append(a.order, company)
				}
				a.names[company]++
			}
		}

		if len(raw) == 0 || meta.Fetched >= total {
			break
		}
	}
	meta.Capped = meta.Fetched < meta.Total

	outBoards := make([]discover.Candidate, 0, len(boardKeys))
	for _, k := range boardKeys {
		a := boards[k]
		a.board.Company = a.board.Token
		best := 0
		for _, n := range a.order {
			if a.names[n] > best {
				best, a.board.Company = a.names[n], n
			}
		}
		outBoards = append(outBoards, discover.Candidate{
			Board:     a.board,
			Postings:  a.postings,
			Providers: []string{ProviderName},
		})
	}
	slices.SortFunc(outBoards, func(x, y discover.Candidate) int {
		return cmp.Or(
			cmp.Compare(y.Postings, x.Postings),
			cmp.Compare(x.Board.ATS, y.Board.ATS),
			strings.Compare(strings.ToLower(x.Board.Token), strings.ToLower(y.Board.Token)),
			strings.Compare(x.Board.Token, y.Board.Token),
		)
	})

	outUnreadable := make([]discover.Unreadable, 0, len(unreadable))
	for reason, n := range unreadable {
		outUnreadable = append(outUnreadable, discover.Unreadable{
			Provider: ProviderName,
			Source:   ProviderName,
			Reason:   reason,
			Count:    n,
		})
	}
	slices.SortFunc(outUnreadable, func(x, y discover.Unreadable) int {
		return cmp.Or(cmp.Compare(y.Count, x.Count), strings.Compare(x.Reason, y.Reason))
	})

	return discover.ProviderResult{
		Meta:       meta,
		Boards:     outBoards,
		Unreadable: outUnreadable,
	}, nil
}

func (p Provider) fetchPage(ctx context.Context, search string, page int) ([]json.RawMessage, int, error) {
	v := url.Values{}
	v.Set("q", search)
	v.Set("page", strconv.Itoa(page))
	body, err := srcutil.GetBodyLimit(ctx, p.Doer, SearchURL+"?"+v.Encode(), "application/json", MaxBody)
	if err != nil {
		return nil, 0, err
	}
	var resp searchResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, 0, fmt.Errorf("himalayas discover: unexpected search response: %w", err)
	}
	if resp.TotalCount == nil || *resp.TotalCount < 0 {
		return nil, 0, errors.New("himalayas discover: response has no totalCount")
	}
	return resp.Jobs, *resp.TotalCount, nil
}

func boardFromLink(rawLink, search string) (sources.Board, string) {
	rawLink = strings.TrimSpace(rawLink)
	if rawLink == "" || len(rawLink) > maxURL {
		return sources.Board{}, reasonBadURL
	}
	u, err := url.Parse(rawLink)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || srcutil.CheckURL("applicationLink", rawLink) != nil {
		return sources.Board{}, reasonBadURL
	}
	b, known, err := sources.BoardFromURL(u)
	if !known || err != nil || b.ATS == posting.Himalayas {
		return sources.Board{}, reasonNoBoard
	}
	if b.ATS == posting.Workday || b.ATS == posting.OracleHCM {
		b.Search = search
	}
	if err := config.ValidBoard(b); err != nil {
		return sources.Board{}, reasonRefused + err.Error()
	}
	if !printable(b.Token) || !printable(b.BoardName) || !printable(b.Host) {
		return sources.Board{}, reasonBadToken
	}
	return b, ""
}

func cleanName(s string) string {
	s = strings.Join(strings.FieldsFunc(s, unicode.IsSpace), " ")
	s = strings.Map(func(r rune) rune {
		if r == ' ' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxName {
		s = string([]rune(s)[:maxName])
	}
	return strings.TrimSpace(s)
}

func printable(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}
