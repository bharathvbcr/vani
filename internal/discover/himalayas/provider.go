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

	"github.com/bharathvbcr/Vani/internal/discover"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	shimalayas "github.com/bharathvbcr/Vani/internal/sources/himalayas"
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
	maxURL       = discover.MaxURL
	retryBudget  = 15 * time.Second
)

const (
	reasonBadURL   = "the application link is not a usable https URL"
	reasonNoBoard  = "the application link names no supported ATS board"
	reasonBadToken = "the board token holds non-printable characters"
)

// Provider queries Himalayas' public search API through Doer.
type Provider struct {
	Doer egress.Doer
	// Credentials optionally returns the owner's Himalayas API bearer token.
	// Returning ("", nil) runs keyless (shared quota).
	Credentials func(ctx context.Context) (string, error)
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
// employer ATS candidate boards from applicationLink.
func (p Provider) Search(ctx context.Context, q discover.Query) (discover.ProviderResult, error) {
	pr, err := p.SearchPostings(ctx, q)
	if err != nil {
		return discover.ProviderResult{}, err
	}
	search := strings.TrimSpace(q.Search)

	type agg struct {
		board    sources.Board
		postings int
		names    map[string]int
		order    []string
	}
	boards := map[string]*agg{}
	var boardKeys []string
	unreadable := map[string]int{}

	for _, post := range pr.Postings {
		b, reason := boardFromLink(post.URL, search)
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
		if post.Company != "" {
			if a.names[post.Company] == 0 {
				a.order = append(a.order, post.Company)
			}
			a.names[post.Company]++
		}
	}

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
		Meta:       pr.Meta,
		Boards:     outBoards,
		Unreadable: outUnreadable,
	}, nil
}

// SearchPostings reads up to MaxPages pages from Himalayas' search API and
// returns normalized discover.Posting records for profile-driven discovery.
func (p Provider) SearchPostings(ctx context.Context, q discover.Query) (discover.PostingResult, error) {
	if p.Doer == nil {
		return discover.PostingResult{}, errors.New("himalayas discover: no http doer configured")
	}
	search := strings.TrimSpace(q.Search)
	switch {
	case search == "":
		return discover.PostingResult{}, errors.New("himalayas discover: a search is required")
	case len(search) > MaxSearch:
		return discover.PostingResult{}, fmt.Errorf("himalayas discover: the search is over %d bytes", MaxSearch)
	case !utf8.ValidString(search) || strings.ContainsFunc(search, unicode.IsControl):
		return discover.PostingResult{}, errors.New("himalayas discover: the search holds control characters or invalid UTF-8")
	}
	pages := p.Pages
	if q.Pages > 0 {
		pages = q.Pages
	}
	if pages == 0 {
		pages = DefaultPages
	}
	if pages < 1 || pages > MaxPages {
		return discover.PostingResult{}, fmt.Errorf("himalayas discover: pages %d must be within 1..%d", pages, MaxPages)
	}
	doer, sec, authed, err := shimalayas.AuthDoer(ctx, p.Doer, p.Credentials)
	if err != nil {
		return discover.PostingResult{}, fmt.Errorf("himalayas discover: %w", err)
	}
	gap := p.Gap
	if gap <= 0 {
		gap = PageGap
	}
	pacer := srcutil.Pacer{Every: gap, Budget: gap * MaxPages, Sleep: p.Sleep}
	ctx = srcutil.WithRetryBudget(ctx, retryBudget)

	seen := map[string]bool{}
	var postings []discover.Posting

	meta := discover.ProviderMeta{
		Name:        ProviderName,
		Host:        Host,
		Attribution: Attribution,
	}

	for page := 1; page <= pages; page++ {
		if err := pacer.Wait(ctx); err != nil {
			if page == 1 || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return discover.PostingResult{}, sec.Scrub(err)
			}
			meta.Stopped = fmt.Sprintf("page %d was not read: %v", page, sec.Scrub(err))
			break
		}
		raw, total, err := fetchPage(ctx, doer, search, page)
		if err != nil {
			explained := sec.Scrub(shimalayas.ExplainErr(err, authed))
			if page == 1 || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return discover.PostingResult{}, explained
			}
			meta.Stopped = fmt.Sprintf("page %d was not read: %v", page, explained)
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
			company := cleanName(w.CompanyName)
			if company == "" {
				company = cleanName(w.CompanySlug)
			}
			location := cleanName(strings.Join(w.LocationRestrictions, ", "))
			postings = append(postings, discover.Posting{
				Provider:   ProviderName,
				Source:     ProviderName,
				ExternalID: w.GUID,
				URL:        w.ApplicationLink,
				Title:      cleanName(w.Title),
				Company:    company,
				Location:   location,
			})
		}

		if len(raw) == 0 || meta.Fetched >= total {
			break
		}
	}
	meta.Capped = meta.Fetched < meta.Total

	return discover.PostingResult{
		Meta:     meta,
		Postings: postings,
	}, nil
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
	return discover.BoardFromURL(rawLink, []string{search}, discover.BoardURLOptions{
		FieldName:      "applicationLink",
		ExcludeATS:     posting.Himalayas,
		ReasonBadURL:   reasonBadURL,
		ReasonNoBoard:  reasonNoBoard,
		ReasonBadToken: reasonBadToken,
	})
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
