package adzuna

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type verifier struct{}

// Verifier returns the live verification probe for Adzuna.
func Verifier() sources.Verifier { return verifier{} }

func (verifier) Verify(ctx context.Context, d egress.Doer, opts sources.VerifyOptions) sources.VerifyResult {
	return Verify(ctx, d, opts)
}

// Verify runs bounded, read-only live verification checks against Adzuna using
// the adapter's own request pacing, credential wrapper, response decoder, and
// redirect_url normalizer.
func Verify(ctx context.Context, d egress.Doer, opts sources.VerifyOptions) sources.VerifyResult {
	base, _ := sources.DefaultReadinessOf(posting.Adzuna)
	res := sources.VerifyResult{
		ATS:  posting.Adzuna,
		Name: base.Name,
	}
	query := strings.TrimSpace(opts.Query)
	if query == "" {
		query = sources.DefaultVerifyQuery
	}
	country := strings.ToLower(strings.TrimSpace(opts.Country))
	if country == "" {
		country = sources.DefaultAdzunaCountry
	}
	if !ValidCountry(country) {
		res.Error = fmt.Sprintf("adzuna: invalid country %q", country)
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return res
	}
	if d == nil {
		res.Error = "adzuna: no http doer configured"
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return res
	}
	wait := opts.Wait
	if wait == nil {
		wait = srcutil.Sleep
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	s := &source{
		d:    d,
		opt:  Options{Credentials: opts.AdzunaCreds, Wait: wait},
		now:  nowFn,
		gate: make(chan struct{}, 1),
	}
	id, key, err := s.credentials(ctx)
	if err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return res
	}
	sec := srcutil.NewSecrets(id, key)
	var st Stats
	kd := newKeyDoer(s, id, key, sec, &st)

	fetchPage := func(page int) (response, error) {
		var p response
		if err := srcutil.GetJSON(ctx, kd, pageURL(country, query, nil, page), &p); err != nil {
			return response{}, sec.Scrub(kd.explain(err))
		}
		if p.Exception != "" {
			return response{}, sec.Scrub(exceptionError(p.Exception))
		}
		if p.Count == nil || *p.Count < 0 || p.Results == nil {
			return response{}, errors.New("missing count or results")
		}
		return p, nil
	}

	// Assumption 1: 200 payload shape.
	p1, err := fetchPage(1)
	if err != nil {
		res.Error = sec.Scrub(err).Error()
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return res
	}
	links1 := map[string]string{}
	shapeErr := ""
	for _, raw := range p1.Results {
		r := decodeRow(raw)
		if r.err != nil {
			shapeErr = sec.Scrub(r.err).Error()
			break
		}
		if strings.TrimSpace(r.j.Title) == "" || strings.TrimSpace(r.j.RedirectURL) == "" {
			shapeErr = "row missing id, title, or redirect_url"
			break
		}
		norm, err := stableLink(r.j.RedirectURL, sec)
		if err != nil {
			shapeErr = sec.Scrub(err).Error()
			break
		}
		links1[r.id] = norm
	}
	if shapeErr != "" {
		res.Error = shapeErr
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: shapeErr})
		return res
	}
	res.Checks = append(res.Checks, sources.VerifyCheck{
		Name:   "payload_shape",
		OK:     true,
		Detail: fmt.Sprintf("HTTP 200 valid JSON: count=%d, page1_rows=%d", *p1.Count, len(p1.Results)),
	})

	// Assumption 2: count exactness (TotalCoversRows on page 1).
	if err := srcutil.TotalCoversRows(*p1.Count, len(p1.Results)); err != nil {
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "count_exactness", OK: false, Detail: err.Error()})
	} else {
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "count_exactness",
			OK:     true,
			Detail: fmt.Sprintf("count=%d covers page1_rows=%d", *p1.Count, len(p1.Results)),
		})
	}

	// Assumption 3: paging past the last page returns empty results cleanly.
	pastPage := (*p1.Count)/pageSize + 2
	if pastPage < 2 {
		pastPage = 2
	}
	pPast, err := fetchPage(pastPage)
	if err != nil {
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "paging_past_last", OK: false, Detail: sec.Scrub(err).Error()})
	} else if len(pPast.Results) != 0 {
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "paging_past_last",
			OK:     false,
			Detail: fmt.Sprintf("page %d returned %d rows, expected 0", pastPage, len(pPast.Results)),
		})
	} else {
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "paging_past_last",
			OK:     true,
			Detail: fmt.Sprintf("page %d returned 0 rows cleanly", pastPage),
		})
	}

	// Assumption 4: redirect_url stability across repeated calls.
	p1Again, err := fetchPage(1)
	if err != nil {
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "redirect_url_stability", OK: false, Detail: sec.Scrub(err).Error()})
		sources.FinalizeVerifyResult(&res)
		return res
	}
	compared, drifted, undecoded := 0, 0, 0
	for _, raw := range p1Again.Results {
		r := decodeRow(raw)
		if r.err != nil {
			// A repeated row that no longer decodes is a failed comparison,
			// not one to leave out: skipping it would shrink the evidence.
			undecoded++
			continue
		}
		prev, ok := links1[r.id]
		if !ok {
			continue
		}
		compared++
		norm, err := stableLink(r.j.RedirectURL, sec)
		if err != nil || norm != prev {
			drifted++
		}
	}
	switch {
	case undecoded > 0:
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "redirect_url_stability",
			OK:     false,
			Detail: fmt.Sprintf("%d of %d rows of the repeated page 1 did not decode", undecoded, len(p1Again.Results)),
		})
	case compared == 0:
		// Nothing to compare (an empty search, or two first pages sharing no
		// id) proves nothing: inconclusive, so the board keeps its tier.
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "redirect_url_stability",
			OK:     false,
			Detail: fmt.Sprintf("inconclusive: no overlapping redirect_url values to compare (page 1 rows %d, then %d)", len(p1.Results), len(p1Again.Results)),
		})
	case drifted > 0:
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "redirect_url_stability",
			OK:     false,
			Detail: fmt.Sprintf("%d of %d overlapping redirect_url values changed across calls", drifted, compared),
		})
	default:
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "redirect_url_stability",
			OK:     true,
			Detail: fmt.Sprintf("%d overlapping redirect_url values stable across calls", compared),
		})
	}
	sources.FinalizeVerifyResult(&res)
	return res
}
