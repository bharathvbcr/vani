package himalayas

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type verifier struct{}

// Verifier returns the live verification probe for Himalayas.
func Verifier() sources.Verifier { return verifier{} }

func (verifier) Verify(ctx context.Context, d egress.Doer, opts sources.VerifyOptions) sources.VerifyResult {
	return Verify(ctx, d, opts)
}

// Verify runs bounded, read-only live verification checks against Himalayas
// using the adapter's own AuthDoer, ExplainErr, GUID regexp, and companySlug
// checks.
func Verify(ctx context.Context, d egress.Doer, opts sources.VerifyOptions) sources.VerifyResult {
	base, _ := sources.DefaultReadinessOf(posting.Himalayas)
	res := sources.VerifyResult{
		ATS:  posting.Himalayas,
		Name: base.Name,
	}
	query := strings.TrimSpace(opts.Query)
	if query == "" {
		query = sources.DefaultVerifyQuery
	}
	if d == nil {
		res.Error = "himalayas: no http doer configured"
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return res
	}
	doer, sec, authed, err := AuthDoer(ctx, d, opts.HmlCreds)
	if err != nil {
		res.Error = sec.Scrub(err).Error()
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return res
	}

	fetchPage := func(page int) (response, error) {
		var p response
		if err := srcutil.GetJSON(ctx, doer, pageURL(query, nil, page), &p); err != nil {
			return response{}, sec.Scrub(ExplainErr(err, authed))
		}
		if p.TotalCount == nil || *p.TotalCount < 0 || p.Jobs == nil {
			return response{}, errors.New("missing totalCount or jobs list")
		}
		return p, nil
	}

	p1, err := fetchPage(1)
	if err != nil {
		res.Error = sec.Scrub(err).Error()
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return res
	}
	if err := srcutil.TotalCoversRows(*p1.TotalCount, len(p1.Jobs)); err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return res
	}
	mode := "keyless"
	if authed {
		mode = "authenticated"
	}
	res.Checks = append(res.Checks, sources.VerifyCheck{
		Name:   "payload_shape",
		OK:     true,
		Detail: fmt.Sprintf("HTTP 200 (%s): totalCount=%d, page1_rows=%d", mode, *p1.TotalCount, len(p1.Jobs)),
	})

	// Paging check: page 2 decodes cleanly.
	p2, err := fetchPage(2)
	if err != nil {
		res.Checks = append(res.Checks, sources.VerifyCheck{Name: "paging", OK: false, Detail: sec.Scrub(err).Error()})
	} else if bad := p2.Jobs.RowErrs(); bad > 0 {
		// A page whose rows do not decode is not a page the adapter can read.
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "paging",
			OK:     false,
			Detail: fmt.Sprintf("page 2: %d of %d rows did not decode", bad, len(p2.Jobs)),
		})
	} else {
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "paging",
			OK:     true,
			Detail: fmt.Sprintf("page 2 returned %d rows (totalCount=%d)", len(p2.Jobs), *p2.TotalCount),
		})
	}

	// Link stability check: guid matches the adapter's strict guidRE,
	// companySlug (when present) matches the guid's company segment, and
	// applicationLink is valid.
	badLinks := 0
	for _, dr := range p1.Jobs {
		if dr.Err != nil {
			badLinks++
			continue
		}
		j := dr.Value
		guid := strings.TrimSpace(j.GUID)
		m := guidRE.FindStringSubmatch(guid)
		if m == nil {
			badLinks++
			continue
		}
		if cs := strings.TrimSpace(j.CompanySlug); cs != "" && cs != m[1] {
			badLinks++
			continue
		}
		if err := srcutil.CheckURL("applicationLink", strings.TrimSpace(j.ApplicationLink)); err != nil {
			badLinks++
		}
	}
	if badLinks > 0 {
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "link_stability",
			OK:     false,
			Detail: fmt.Sprintf("%d of %d rows had unexpected guid, companySlug, or applicationLink", badLinks, len(p1.Jobs)),
		})
	} else {
		res.Checks = append(res.Checks, sources.VerifyCheck{
			Name:   "link_stability",
			OK:     true,
			Detail: fmt.Sprintf("all %d page-1 guid and applicationLink values valid", len(p1.Jobs)),
		})
	}
	sources.FinalizeVerifyResult(&res)
	return res
}
