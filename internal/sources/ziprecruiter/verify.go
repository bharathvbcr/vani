package ziprecruiter

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/mcphttp"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type verifier struct{}

// Verifier returns the live verification probe for ZipRecruiter.
func Verifier() sources.Verifier { return verifier{} }

func (verifier) Verify(ctx context.Context, d egress.Doer, opts sources.VerifyOptions) sources.VerifyResult {
	return Verify(ctx, d, opts)
}

func isQuarantineErr(err error) bool {
	var se *egress.StatusError
	return (errors.As(err, &se) && (se.Code == http.StatusForbidden || se.Code == http.StatusTooManyRequests)) ||
		errors.Is(err, srcutil.ErrRateLimited)
}

// Verify runs bounded, read-only live verification checks against
// ZipRecruiter's MCP server using the adapter's own reply validation,
// listing_key rules, and quarantine classification on HTTP 403/429 or
// srcutil.ErrRateLimited.
func Verify(ctx context.Context, d egress.Doer, opts sources.VerifyOptions) sources.VerifyResult {
	base, _ := sources.DefaultReadinessOf(posting.ZipRecruiter)
	res := sources.VerifyResult{
		ATS:  posting.ZipRecruiter,
		Name: base.Name,
	}
	searchTerm := strings.TrimSpace(opts.Query)
	if searchTerm == "" {
		searchTerm = sources.DefaultVerifyQuery
	}
	c, err := mcphttp.New(d, Endpoint)
	if err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "mcp_initialize", OK: false, Detail: res.Error})
		return res
	}
	if err := c.Open(ctx); err != nil {
		if isQuarantineErr(err) {
			res.Tier = sources.ReadinessQuarantined
			res.Error = fmt.Sprintf("api.ziprecruiter.com/mcp refused initialize (%v); adapter stays quarantined", err)
		} else {
			res.Error = err.Error()
		}
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "mcp_initialize", OK: false, Detail: res.Error})
		return res
	}
	res.Checks = append(res.Checks, sources.VerifyCheck{Name: "mcp_initialize", OK: true, Detail: "MCP initialize handshake succeeded"})

	q := query{country: "US"}
	callOffset := func(offset int) (reply, int, error) {
		var r reply
		if err := c.Call(ctx, tool, q.args(searchTerm, offset), &r); err != nil {
			return reply{}, 0, err
		}
		total, _, err := r.check(offset)
		if err != nil {
			return reply{}, 0, err
		}
		return r, total, nil
	}

	p0, total0, err := callOffset(0)
	if err != nil {
		if isQuarantineErr(err) {
			res.Tier = sources.ReadinessQuarantined
			res.Error = fmt.Sprintf("api.ziprecruiter.com/mcp refused search_jobs (%v); adapter stays quarantined", err)
		} else {
			res.Error = err.Error()
		}
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return res
	}
	res.Checks = append(res.Checks, sources.VerifyCheck{
		Name:   "payload_shape",
		OK:     true,
		Detail: fmt.Sprintf("offset 0 returned %d rows (status=%s, total=%d)", len(p0.Results), p0.Status, total0),
	})

	p5, _, err := callOffset(5)
	if err != nil {
		detail := err.Error()
		if isQuarantineErr(err) {
			res.Tier = sources.ReadinessQuarantined
			res.Error = fmt.Sprintf("api.ziprecruiter.com/mcp refused search_jobs (%v); adapter stays quarantined", err)
			detail = res.Error
		}
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "paging", OK: false, Detail: detail})
	} else {
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "paging",
			OK:     true,
			Detail: fmt.Sprintf("offset 5 returned %d rows", len(p5.Results)),
		})
	}

	badKeys := 0
	for _, dr := range p0.Results {
		if dr.Err != nil {
			badKeys++
			continue
		}
		if _, _, _, err := checkListingKey(Token, dr.Value.ListingKey); err != nil {
			badKeys++
		}
	}
	if badKeys > 0 {
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "link_stability",
			OK:     false,
			Detail: fmt.Sprintf("%d of %d rows had invalid or missing listing_key", badKeys, len(p0.Results)),
		})
	} else {
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "link_stability",
			OK:     true,
			Detail: fmt.Sprintf("all %d rows carry stable listing_key values", len(p0.Results)),
		})
	}
	sources.FinalizeVerifyResult(&res)
	return res
}
