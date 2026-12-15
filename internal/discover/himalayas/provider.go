// Package himalayas implements a board-discovery provider backed by Himalayas'
// approved public search API (GET https://himalayas.app/jobs/api/search,
// docs/LEGAL.md). It extracts employer ATS boards from each job's
// applicationLink via discover.ExtractBoard so the owner can add those boards
// to their watchlist; it never creates postings directly.
package himalayas

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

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
	apiPrefix = "/jobs/api"

	// Bounds. All are ceilings.
	PageSize     = 20
	DefaultPages = 1
	MaxPages     = 3
	PageGap      = 2 * time.Second
	MaxBody      = 4 << 20
	MaxSearch    = 200
	maxName      = 120
	maxTitle     = 200
	maxLocation  = 200
	retryBudget  = 15 * time.Second
)

var (
	// ErrBadCredentials is a malformed Himalayas API key (whitespace, control
	// characters, invalid UTF-8, or over 128 bytes). The value is never echoed.
	ErrBadCredentials = errors.New("himalayas discover: the API key is malformed")
	// ErrAuth is Himalayas refusing the configured bearer token (HTTP 401/403).
	ErrAuth = errors.New("himalayas discover: API key rejected")
)

// Provider queries Himalayas' public search API through Doer.
type Provider struct {
	Doer egress.Doer
	// Credentials optionally returns the owner's Himalayas API bearer token.
	// Returning ("", nil) runs keyless (shared quota).
	Credentials func(ctx context.Context) (apiKey string, err error)
	Pages       int
	Gap         time.Duration
	Sleep       func(ctx context.Context, d time.Duration) error
}

func (Provider) Name() string        { return ProviderName }
func (Provider) Host() string        { return Host }
func (Provider) Attribution() string { return Attribution }

type searchResponse struct {
	TotalCount *int              `json:"totalCount"`
	Jobs       []json.RawMessage `json:"jobs"`
}

type wireJob struct {
	Title                string   `json:"title"`
	CompanyName          string   `json:"companyName"`
	CompanySlug          string   `json:"companySlug"`
	LocationRestrictions []string `json:"locationRestrictions"`
	ApplicationLink      string   `json:"applicationLink"`
	GUID                 string   `json:"guid"`
}

// Search reads up to MaxPages pages from Himalayas' search API and extracts
// employer ATS candidate boards from applicationLink, plus normalized postings
// for profile mode.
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
	doer, sec, authed, err := p.requestDoer(ctx)
	if err != nil {
		return discover.ProviderResult{}, err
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
	var outPostings []discover.Posting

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
		raw, total, err := fetchPage(ctx, doer, search, page)
		if err != nil {
			err = sec.Scrub(explainErr(err, authed))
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
			company := cleanText(w.CompanyName, maxName)
			if company == "" {
				company = cleanText(w.CompanySlug, maxName)
			}
			outPostings = append(outPostings, discover.Posting{
				Provider:   ProviderName,
				Source:     ProviderName,
				ExternalID: dedupKey,
				URL:        strings.TrimSpace(w.ApplicationLink),
				Company:    company,
				Title:      cleanText(w.Title, maxTitle),
				Location:   joinLocations(w.LocationRestrictions),
				ExcludeATS: posting.Himalayas,
			})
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
		Postings:   outPostings,
	}, nil
}

// requestDoer returns the egress.Doer for this Search: wrapped in srcutil.KeyDoer
// with Authorization: Bearer <key> when a key is configured, else p.Doer directly.
func (p Provider) requestDoer(ctx context.Context) (egress.Doer, srcutil.Secrets, bool, error) {
	if p.Credentials == nil {
		return p.Doer, srcutil.Secrets{}, false, nil
	}
	raw, err := p.Credentials(ctx)
	if err != nil {
		return nil, srcutil.Secrets{}, false, fmt.Errorf("himalayas discover: reading the API key: %w", err)
	}
	key, err := srcutil.CheckCredential("API key", raw)
	if err != nil {
		return nil, srcutil.Secrets{}, false, fmt.Errorf("%w: %v", ErrBadCredentials, err)
	}
	if key == "" {
		return p.Doer, srcutil.Secrets{}, false, nil
	}
	sec := srcutil.NewSecrets(key)
	kd := srcutil.NewKeyDoer(srcutil.KeyDoerConfig{
		Inner:      p.Doer,
		Name:       ProviderName,
		Host:       Host,
		PathPrefix: apiPrefix,
		Secrets:    sec,
		Apply: func(r *http.Request) error {
			if r.Header.Get("Authorization") != "" {
				return errors.New("himalayas discover: request already carries an Authorization header")
			}
			r.Header.Set("Authorization", "Bearer "+key)
			return nil
		},
	})
	return kd, sec, true, nil
}

// explainErr enriches auth failures and keyless HTTP 429s with actionable
// guidance while preserving error chains (including *srcutil.RateLimitedError).
func explainErr(err error, authed bool) error {
	if err == nil {
		return nil
	}
	var se *egress.StatusError
	if authed && errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden) {
		return fmt.Errorf("%w (HTTP %d): check VANI_HIMALAYAS_API_KEY or login Keychain item \"himalayas-api-key\"", ErrAuth, se.Code)
	}
	if !authed && errors.Is(err, srcutil.ErrRateLimited) {
		return fmt.Errorf("keyless quota exhausted (HTTP 429); configure VANI_HIMALAYAS_API_KEY or login Keychain item \"himalayas-api-key\" for 60 req/min (10,000/day): %w", err)
	}
	return err
}

func fetchPage(ctx context.Context, doer egress.Doer, search string, page int) ([]json.RawMessage, int, error) {
	v := url.Values{}
	v.Set("q", search)
	v.Set("page", strconv.Itoa(page))
	body, err := srcutil.GetBodyLimit(ctx, doer, SearchURL+"?"+v.Encode(), "application/json", MaxBody)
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
	return discover.ExtractBoard(rawLink, discover.ExtractOptions{
		ExcludeATS: posting.Himalayas,
		Searches:   []string{search},
		URLField:   "applicationLink",
	})
}

func joinLocations(locs []string) string {
	var parts []string
	for _, loc := range locs {
		if s := cleanText(loc, maxLocation); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return cleanText(strings.Join(parts, ", "), maxLocation)
}

func cleanText(s string, maxRunes int) string {
	s = strings.Join(strings.FieldsFunc(s, unicode.IsSpace), " ")
	s = strings.Map(func(r rune) rune {
		if r == ' ' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxRunes {
		s = string([]rune(s)[:maxRunes])
	}
	return strings.TrimSpace(s)
}
