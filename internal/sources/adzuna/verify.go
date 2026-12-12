package adzuna

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// VerifyReport summarizes an opt-in live verification of Adzuna's search API
// against a real app id and key. It never carries credentials.
type VerifyReport struct {
	Country            string `json:"country"`
	Term               string `json:"term"`
	Requests           int    `json:"requests"`
	CountFirst         int    `json:"count_first"`
	CountSecond        int    `json:"count_second"`
	CountDrift         int    `json:"count_drift"`
	Page1Rows          int    `json:"page1_rows"`
	Page1Decoded       int    `json:"page1_decoded"`
	Page1NoCompany     int    `json:"page1_no_company,omitempty"`
	Page1BadRows       int    `json:"page1_bad_rows,omitempty"`
	PastLastPage       int    `json:"past_last_page"`
	PastLastPageRows   int    `json:"past_last_page_rows"`
	PastLastPageEmpty  bool   `json:"past_last_page_empty"`
	Overlap            int    `json:"overlap"`
	RawRedirectChanged int    `json:"raw_redirect_changed"`
	StableLinkChanged  int    `json:"stable_link_changed"`
	RawRedirectStable  bool   `json:"raw_redirect_stable"`
	StableLinkStable   bool   `json:"stable_link_stable"`
}

// Verify exercises Adzuna's search API through d using the credentials and
// pacing configured in o:
//  1. Decodes page 1 (HTTP 200 payload shape, count, results, row->posting).
//  2. Fetches one page past the last page to check pagination termination.
//  3. Fetches page 1 a second time to measure count drift.
//  4. Compares raw redirect_url and stableLink across overlapping rows from
//     the two page-1 calls.
//
// All requests go through the same host-pinned, secret-scrubbing keyDoer as
// List. No error or report field carries the app id or key.
func Verify(ctx context.Context, d egress.Doer, o Options, country, term string) (VerifyReport, error) {
	if err := ctx.Err(); err != nil {
		return VerifyReport{}, err
	}
	if d == nil {
		return VerifyReport{}, errors.New("adzuna: no http doer configured")
	}
	if !ValidCountry(country) {
		return VerifyReport{}, fmt.Errorf("adzuna: country %q is not one of %v", country, Countries)
	}
	if _, err := checkTerms([]string{term}); err != nil {
		return VerifyReport{}, fmt.Errorf("adzuna %q: %w", country, err)
	}
	s, err := NewWith(d, o)
	if err != nil {
		return VerifyReport{}, err
	}
	src := s.(*source)
	id, key, err := src.credentials(ctx)
	if err != nil {
		return VerifyReport{}, fmt.Errorf("adzuna %q: %w", country, err)
	}
	sec := newSecrets(id, key)
	st := Stats{}
	kd := &keyDoer{inner: d, src: src, id: id, key: key, sec: sec, st: &st}

	rep, err := verify(ctx, kd, country, term, src.now())
	rep.Requests = st.Requests
	if err != nil {
		return rep, sec.scrub(kd.explain(err))
	}
	return rep, nil
}

func verify(ctx context.Context, kd *keyDoer, country, term string, seen time.Time) (VerifyReport, error) {
	rep := VerifyReport{Country: country, Term: term}
	params := url.Values{}
	b := sources.Board{ATS: posting.Adzuna, Token: country, Company: "Adzuna", Search: term}

	fetchPage := func(page int) (response, error) {
		var resp response
		if err := srcutil.GetJSON(ctx, kd, pageURL(country, term, params, page), &resp); err != nil {
			return response{}, err
		}
		if resp.Exception != "" {
			return response{}, exceptionError(resp.Exception)
		}
		if resp.Count == nil || *resp.Count < 0 || resp.Results == nil {
			return response{}, fmt.Errorf("%w: page %d has no count or results list", ErrShape, page)
		}
		return resp, nil
	}

	// 1. Page 1 payload decoding.
	p1, err := fetchPage(1)
	if err != nil {
		return rep, fmt.Errorf("page 1: %w", err)
	}
	rep.CountFirst = *p1.Count
	rep.Page1Rows = len(p1.Results)
	type links struct {
		raw    string
		stable string
	}
	firstLinks := map[string]links{}
	for _, raw := range p1.Results {
		r := decodeRow(raw)
		if r.err != nil {
			rep.Page1BadRows++
			continue
		}
		p, err := r.posting(b, seen, kd.sec)
		if errors.Is(err, errNoCompany) {
			rep.Page1NoCompany++
			continue
		}
		if err != nil {
			rep.Page1BadRows++
			continue
		}
		rep.Page1Decoded++
		firstLinks[r.id] = links{raw: r.j.RedirectURL, stable: p.URL}
	}

	// 2. Pagination past the last page.
	lastPage := 1
	if rep.CountFirst > 0 {
		lastPage = (rep.CountFirst + pageSize - 1) / pageSize
	}
	pastPage := lastPage + 1
	rep.PastLastPage = pastPage
	pPast, err := fetchPage(pastPage)
	if err != nil {
		return rep, fmt.Errorf("past last page (%d): %w", pastPage, err)
	}
	rep.PastLastPageRows = len(pPast.Results)
	rep.PastLastPageEmpty = len(pPast.Results) == 0

	// 3. Second call to page 1 for count drift and redirect_url stability.
	p2, err := fetchPage(1)
	if err != nil {
		return rep, fmt.Errorf("second page 1: %w", err)
	}
	rep.CountSecond = *p2.Count
	rep.CountDrift = rep.CountSecond - rep.CountFirst

	for _, raw := range p2.Results {
		r := decodeRow(raw)
		if r.err != nil {
			continue
		}
		prev, ok := firstLinks[r.id]
		if !ok {
			continue
		}
		rep.Overlap++
		if r.j.RedirectURL != prev.raw {
			rep.RawRedirectChanged++
		}
		if cur, err := stableLink(r.j.RedirectURL, kd.sec); err == nil && cur != prev.stable {
			rep.StableLinkChanged++
		}
	}
	rep.RawRedirectStable = rep.RawRedirectChanged == 0
	rep.StableLinkStable = rep.StableLinkChanged == 0
	return rep, nil
}
