// Package remoteok implements a board-discovery provider backed by Remote OK's
// approved public API (GET https://remoteok.com/api, docs/LEGAL.md). It filters
// the recent feed against the owner's search terms and extracts employer ATS
// boards from each matching job's apply_url via sources.BoardFromURL.
package remoteok

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	// ProviderName is the discover.Provider identifier for Remote OK.
	ProviderName = "remoteok"
	// Host is the single egress host this provider contacts.
	Host = "remoteok.com"
	// Attribution is the source credit required by Remote OK's API terms.
	Attribution = "Remote OK (https://remoteok.com)"
	// APIURL is the public feed endpoint.
	APIURL = "https://" + Host + "/api"

	// Bounds.
	MaxBody     = 4 << 20
	MaxSearch   = 200
	maxName     = 120
	maxURL      = discover.MaxURL
	retryBudget = 15 * time.Second
)

const (
	reasonBadURL   = "the apply URL is not a usable https URL"
	reasonNoBoard  = "the apply URL names no supported employer ATS board"
	reasonBadToken = "the board token holds non-printable characters"
)

// Provider queries Remote OK's public API through Doer.
type Provider struct {
	Doer egress.Doer
}

func (Provider) Name() string        { return ProviderName }
func (Provider) Host() string        { return Host }
func (Provider) Attribution() string { return Attribution }

type wireJob struct {
	ID       json.RawMessage `json:"id"`
	Company  string          `json:"company"`
	Position string          `json:"position"`
	Location string          `json:"location"`
	Tags     []string        `json:"tags"`
	ApplyURL string          `json:"apply_url"`
	Legal    *string         `json:"legal"`
}

// Search reads Remote OK's recent feed, filters rows matching q.Search, and
// extracts employer ATS candidate boards from apply_url.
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
		b, reason := boardFromApplyURL(post.URL, search)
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

// SearchPostings reads Remote OK's recent feed, filters rows matching q.Search,
// and returns normalized discover.Posting records for profile-driven discovery.
func (p Provider) SearchPostings(ctx context.Context, q discover.Query) (discover.PostingResult, error) {
	if p.Doer == nil {
		return discover.PostingResult{}, errors.New("remoteok discover: no http doer configured")
	}
	search := strings.TrimSpace(q.Search)
	switch {
	case search == "":
		return discover.PostingResult{}, errors.New("remoteok discover: a search is required")
	case len(search) > MaxSearch:
		return discover.PostingResult{}, fmt.Errorf("remoteok discover: the search is over %d bytes", MaxSearch)
	case !utf8.ValidString(search) || strings.ContainsFunc(search, unicode.IsControl):
		return discover.PostingResult{}, errors.New("remoteok discover: the search holds control characters or invalid UTF-8")
	}
	ctx = srcutil.WithRetryBudget(ctx, retryBudget)

	body, err := srcutil.GetBodyLimit(ctx, p.Doer, APIURL, "application/json", MaxBody)
	if err != nil {
		return discover.PostingResult{}, err
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return discover.PostingResult{}, fmt.Errorf("remoteok discover: unexpected api response: %w", err)
	}
	if raw == nil {
		return discover.PostingResult{}, errors.New("remoteok discover: response is not an array")
	}

	terms := strings.Fields(strings.ToLower(search))
	seen := map[string]bool{}
	var postings []discover.Posting

	meta := discover.ProviderMeta{
		Name:        ProviderName,
		Host:        Host,
		Attribution: Attribution,
		Pages:       1,
	}

	for i, item := range raw {
		var w wireJob
		if err := json.Unmarshal(item, &w); err != nil {
			meta.Skipped++
			continue
		}
		if i == 0 && w.Legal != nil {
			continue
		}
		meta.Fetched++
		if !matchesTerms(w, terms) {
			continue
		}
		meta.Total++
		idKey := strings.TrimSpace(string(w.ID))
		if idKey != "" && idKey != "null" {
			if seen[idKey] {
				meta.Repeated++
				continue
			}
			seen[idKey] = true
		}
		extID := strings.Trim(idKey, `"`)
		if extID == "null" {
			extID = ""
		}
		postings = append(postings, discover.Posting{
			Provider:   ProviderName,
			Source:     ProviderName,
			ExternalID: extID,
			URL:        w.ApplyURL,
			Title:      cleanName(w.Position),
			Company:    cleanName(w.Company),
			Location:   cleanName(w.Location),
		})
	}

	return discover.PostingResult{
		Meta:     meta,
		Postings: postings,
	}, nil
}

func matchesTerms(w wireJob, terms []string) bool {
	haystack := strings.ToLower(w.Position + " " + w.Company + " " + w.Location + " " + strings.Join(w.Tags, " "))
	for _, t := range terms {
		if !strings.Contains(haystack, t) {
			return false
		}
	}
	return true
}

func boardFromApplyURL(rawLink, search string) (sources.Board, string) {
	return discover.BoardFromURL(rawLink, []string{search}, discover.BoardURLOptions{
		FieldName:      "apply_url",
		ExcludeATS:     posting.RemoteOK,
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
