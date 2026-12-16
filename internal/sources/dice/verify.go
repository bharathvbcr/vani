package dice

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/mcphttp"
)

type verifier struct{}

// Verifier returns the live verification probe for Dice.
func Verifier() sources.Verifier { return verifier{} }

func (verifier) Verify(ctx context.Context, d egress.Doer, opts sources.VerifyOptions) sources.VerifyResult {
	return Verify(ctx, d, opts)
}

// Verify runs bounded, read-only live verification checks against Dice's MCP
// server using the adapter's own rate-limit matcher, response decoder, and
// CheckIdentity rules.
func Verify(ctx context.Context, d egress.Doer, opts sources.VerifyOptions) sources.VerifyResult {
	base, _ := sources.DefaultReadinessOf(posting.Dice)
	res := sources.VerifyResult{
		ATS:  posting.Dice,
		Name: base.Name,
	}
	query := strings.TrimSpace(opts.Query)
	if query == "" {
		query = sources.DefaultVerifyQuery
	}
	c, err := mcphttp.New(d, Endpoint)
	if err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return res
	}
	c.RateLimited = rateLimitRE.MatchString
	if err := c.Open(ctx); err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return res
	}

	callPage := func(page int) (searchResult, error) {
		var r searchResult
		args := map[string]any{
			"keyword":       query,
			"jobs_per_page": 10,
			"page_number":   page,
			"sort":          "datePosted",
		}
		if err := c.Call(ctx, "search_jobs", args, &r); err != nil {
			return searchResult{}, toolErr(err)
		}
		if r.Metadata == nil || r.Metadata.Total == nil || r.Metadata.TotalPages == nil || r.Data == nil {
			return searchResult{}, errors.New("missing metadata or data list")
		}
		return r, nil
	}

	p1, err := callPage(1)
	if err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return res
	}
	res.Checks = append(res.Checks, sources.VerifyCheck{
		Name:   "payload_shape",
		OK:     true,
		Detail: fmt.Sprintf("MCP search_jobs ok: total=%d, totalPages=%d, page1_rows=%d", *p1.Metadata.Total, *p1.Metadata.TotalPages, len(p1.Data)),
	})

	p2, err := callPage(2)
	if err != nil {
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "paging", OK: false, Detail: err.Error()})
	} else if bad := p2.Data.RowErrs(); bad > 0 {
		// A page whose rows do not decode is not a page the adapter can read.
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "paging",
			OK:     false,
			Detail: fmt.Sprintf("page 2: %d of %d rows did not decode", bad, len(p2.Data)),
		})
	} else {
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "paging",
			OK:     true,
			Detail: fmt.Sprintf("page 2 returned %d rows", len(p2.Data)),
		})
	}

	badLinks := 0
	for _, dr := range p1.Data {
		if dr.Err != nil {
			badLinks++
			continue
		}
		// The adapter's own identity check: a row it would refuse is no
		// evidence the board's identities are stable.
		if _, err := CheckIdentity(dr.Value.GUID, dr.Value.DetailsPageURL); err != nil {
			badLinks++
		}
	}
	if badLinks > 0 {
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "link_stability",
			OK:     false,
			Detail: fmt.Sprintf("%d of %d rows had invalid guid or detailsPageUrl", badLinks, len(p1.Data)),
		})
	} else {
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "link_stability",
			OK:     true,
			Detail: fmt.Sprintf("all %d page-1 guid and detailsPageUrl values valid", len(p1.Data)),
		})
	}
	sources.FinalizeVerifyResult(&res)
	return res
}
