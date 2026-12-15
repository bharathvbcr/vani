package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
	"github.com/bharathvbcr/Vani/internal/sources/himalayas"
	"github.com/bharathvbcr/Vani/internal/sources/mcphttp"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
	"github.com/bharathvbcr/Vani/internal/sources/ziprecruiter"
	"github.com/bharathvbcr/Vani/internal/vault"
)

const (
	sourceVerifyTimeout  = 45 * time.Second
	defaultVerifyQuery   = "software engineer"
	defaultAdzunaCountry = "us"
)

type verifyCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

type verifyResult struct {
	ATS        posting.ATS           `json:"ats"`
	Name       string                `json:"name"`
	OK         bool                  `json:"ok"`
	Tier       sources.ReadinessTier `json:"tier"`
	Checks     []verifyCheck         `json:"checks"`
	Error      string                `json:"error,omitempty"`
	VerifiedAt time.Time             `json:"verified_at,omitzero"`
}

type verifyOptions struct {
	Query       string
	Country     string
	StateDir    string
	AdzunaCreds func(ctx context.Context) (string, string, error)
	HmlCreds    func(ctx context.Context) (string, error)
	Now         func() time.Time
}

func (e *env) cmdSource(args []string) error {
	if len(args) == 0 || args[0] != "verify" {
		return usagef("source: expected subcommand \"verify <hm|dc|ad|zr>\"")
	}
	fs := e.newFlags("source verify")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout with check results and updated readiness tier")
	query := fs.String("query", defaultVerifyQuery, "bounded search term for the read-only verification probe")
	country := fs.String("country", defaultAdzunaCountry, "Adzuna country code (e.g. us, gb) when verifying ad")
	if err := parsePositional(fs, args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usagef("source verify: expected one job board adapter key: hm, dc, ad or zr")
	}
	ats := posting.ATS(strings.ToLower(strings.TrimSpace(fs.Arg(0))))
	host, err := verifyHostFor(ats)
	if err != nil {
		return usagef("source verify: %v", err)
	}
	client, err := egress.New(egress.Config{
		AllowedHosts: []string{host},
		Timeout:      20 * time.Second,
	})
	if err != nil {
		return fmt.Errorf("source verify: egress: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), sourceVerifyTimeout)
	defer cancel()

	w := &wired{stateDir: e.stateDir, warn: e.stderr}
	opts := verifyOptions{
		Query:       strings.TrimSpace(*query),
		Country:     strings.ToLower(strings.TrimSpace(*country)),
		StateDir:    e.stateDir,
		AdzunaCreds: w.adzunaCredentials,
		HmlCreds:    w.himalayasCredentials,
		Now:         now,
	}
	return e.replyVerify(*asJSON, verifySourceWith(ctx, ats, client, opts))
}

// replyVerify writes a verification result and returns the command's exit
// error. A failed result is written too, checks and all, so the reader sees
// which check failed: as text, then the error, and as JSON the result itself
// (its error naming the failed checks when no command-level error was set),
// with the exit still nonzero.
func (e *env) replyVerify(asJSON bool, res verifyResult) error {
	if res.OK {
		return e.reply(asJSON, res, nil, func() {
			printVerifyResult(e.stdout, res)
		})
	}
	if res.Error == "" {
		var failed []string
		for _, c := range res.Checks {
			if !c.OK {
				failed = append(failed, c.Name)
			}
		}
		res.Error = fmt.Sprintf("source verify %s failed", res.ATS)
		if len(failed) > 0 {
			res.Error += ": " + strings.Join(failed, ", ")
		}
	}
	cmdErr := errors.New(res.Error)
	if asJSON {
		return e.writeReply(res, cmdErr)
	}
	printVerifyResult(e.stdout, res)
	return cmdErr
}

func printVerifyResult(w interface{ Write([]byte) (int, error) }, res verifyResult) {
	status := "PASS"
	if !res.OK {
		status = "FAIL"
	}
	fmt.Fprintf(w, "source verify %s (%s): %s [tier=%s]\n", res.ATS, res.Name, status, res.Tier)
	for _, c := range res.Checks {
		mark := "ok"
		if !c.OK {
			mark = "FAIL"
		}
		if c.Detail != "" {
			fmt.Fprintf(w, "  %-24s %-4s %s\n", c.Name, mark, c.Detail)
		} else {
			fmt.Fprintf(w, "  %-24s %s\n", c.Name, mark)
		}
	}
}

func verifyHostFor(ats posting.ATS) (string, error) {
	switch ats {
	case posting.Himalayas:
		return himalayas.Host, nil
	case posting.Dice:
		return "mcp.dice.com", nil
	case posting.Adzuna:
		return adzuna.Host, nil
	case posting.ZipRecruiter:
		return "api.ziprecruiter.com", nil
	default:
		return "", fmt.Errorf("unsupported adapter %q (expected one of: hm, dc, ad, zr)", ats)
	}
}

// verifySourceWith runs bounded, read-only verification checks for ats through
// d and updates <stateDir>/sources/readiness.json on completion.
func verifySourceWith(ctx context.Context, ats posting.ATS, d egress.Doer, opts verifyOptions) verifyResult {
	if opts.Query == "" {
		opts.Query = defaultVerifyQuery
	}
	if opts.Country == "" {
		opts.Country = defaultAdzunaCountry
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	base, _ := sources.DefaultReadinessOf(ats)
	res := verifyResult{
		ATS:  ats,
		Name: base.Name,
		Tier: base.Tier,
	}
	if cur, ok := readinessOf(opts.StateDir, ats); ok {
		res.Tier = cur.Tier
	}
	switch ats {
	case posting.Adzuna:
		verifyAdzuna(ctx, d, opts, &res)
	case posting.Himalayas:
		verifyHimalayas(ctx, d, opts, &res)
	case posting.Dice:
		verifyDice(ctx, d, opts, &res)
	case posting.ZipRecruiter:
		verifyZipRecruiter(ctx, d, opts, &res)
	default:
		res.Error = fmt.Sprintf("unsupported adapter %q (expected hm, dc, ad, or zr)", ats)
		return res
	}
	allOK := len(res.Checks) > 0 && res.Error == ""
	for _, c := range res.Checks {
		if !c.OK {
			allOK = false
			break
		}
	}
	res.OK = allOK
	at := nowFn().UTC()
	if res.OK {
		if opts.StateDir != "" {
			// The promotion is the command's result: a probe that passed but
			// could not record Verified leaves scheduled listing on the old
			// tier, so it is reported as a failure, not a pass.
			if err := saveBoardReadiness(opts.StateDir, ats, sources.ReadinessVerified, "live probe passed", at); err != nil {
				res.OK = false
				res.Error = fmt.Sprintf("probe passed but readiness was not saved: %v", err)
				return res
			}
		}
		res.Tier = sources.ReadinessVerified
		res.VerifiedAt = at
	} else if res.Tier == sources.ReadinessQuarantined && opts.StateDir != "" {
		if err := saveBoardReadiness(opts.StateDir, ats, sources.ReadinessQuarantined, res.Error, at); err != nil {
			res.Error = strings.TrimSpace(res.Error + "; readiness was not saved: " + err.Error())
		}
	}
	return res
}

func verifyAdzuna(ctx context.Context, d egress.Doer, opts verifyOptions, res *verifyResult) {
	if !adzuna.ValidCountry(opts.Country) {
		res.Error = fmt.Sprintf("adzuna: invalid country %q", opts.Country)
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return
	}
	if opts.AdzunaCreds == nil {
		res.Error = adzuna.ErrNoCredentials.Error()
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return
	}
	id, key, err := opts.AdzunaCreds(ctx)
	if err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return
	}
	id, err = srcutil.CheckCredential("app id", id)
	if err != nil || id == "" {
		res.Error = adzuna.ErrBadCredentials.Error()
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return
	}
	key, err = srcutil.CheckCredential("app key", key)
	if err != nil || key == "" {
		res.Error = adzuna.ErrBadCredentials.Error()
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return
	}
	sec := srcutil.NewSecrets(id, key)
	kd := srcutil.NewKeyDoer(srcutil.KeyDoerConfig{
		Inner:       d,
		Name:        "adzuna",
		Host:        adzuna.Host,
		PathPrefix:  "/v1/api/jobs/",
		Secrets:     sec,
		RedirectErr: adzuna.ErrRedirected,
		Apply: func(r *http.Request) error {
			sep := "&"
			if r.URL.RawQuery == "" {
				sep = ""
			}
			r.URL.RawQuery += sep + "app_id=" + url.QueryEscape(id) + "&app_key=" + url.QueryEscape(key)
			return nil
		},
	})
	type adzRow struct {
		ID          json.RawMessage `json:"id"`
		Title       string          `json:"title"`
		RedirectURL string          `json:"redirect_url"`
	}
	type adzPage struct {
		Count     *int     `json:"count"`
		Results   []adzRow `json:"results"`
		Exception string   `json:"exception"`
	}
	fetchPage := func(page int) (adzPage, error) {
		q := url.Values{}
		q.Set("what", opts.Query)
		q.Set("sort_by", "date")
		q.Set("results_per_page", "10")
		u := fmt.Sprintf("https://%s/v1/api/jobs/%s/search/%d?%s", adzuna.Host, opts.Country, page, q.Encode())
		var p adzPage
		if err := srcutil.GetJSON(ctx, kd, u, &p); err != nil {
			return adzPage{}, sec.Scrub(err)
		}
		if p.Exception != "" {
			return adzPage{}, fmt.Errorf("adzuna exception %s", p.Exception)
		}
		if p.Count == nil || *p.Count < 0 || p.Results == nil {
			return adzPage{}, errors.New("missing count or results")
		}
		return p, nil
	}

	// Assumption 1: 200 payload shape.
	p1, err := fetchPage(1)
	if err != nil {
		res.Error = sec.Scrub(err).Error()
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return
	}
	links1 := map[string]string{}
	shapeErr := ""
	for _, r := range p1.Results {
		rid := strings.Trim(strings.TrimSpace(string(r.ID)), `"`)
		if rid == "" || strings.TrimSpace(r.Title) == "" || strings.TrimSpace(r.RedirectURL) == "" {
			shapeErr = "row missing id, title, or redirect_url"
			break
		}
		norm, ok := normalizeVerifyURL(r.RedirectURL, sec)
		if !ok {
			shapeErr = "row redirect_url invalid or contains credentials"
			break
		}
		links1[rid] = norm
	}
	if shapeErr != "" {
		res.Error = shapeErr
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: shapeErr})
		return
	}
	res.Checks = append(res.Checks, verifyCheck{
		Name:   "payload_shape",
		OK:     true,
		Detail: fmt.Sprintf("HTTP 200 valid JSON: count=%d, page1_rows=%d", *p1.Count, len(p1.Results)),
	})

	// Assumption 2: count exactness (TotalCoversRows on page 1).
	if err := srcutil.TotalCoversRows(*p1.Count, len(p1.Results)); err != nil {
		res.Checks = append(res.Checks, verifyCheck{Name: "count_exactness", OK: false, Detail: err.Error()})
	} else {
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "count_exactness",
			OK:     true,
			Detail: fmt.Sprintf("count=%d covers page1_rows=%d", *p1.Count, len(p1.Results)),
		})
	}

	// Assumption 3: paging past the last page returns empty results cleanly.
	pastPage := min((*p1.Count)/10+2, 1000)
	if pastPage < 2 {
		pastPage = 2
	}
	pPast, err := fetchPage(pastPage)
	if err != nil {
		res.Checks = append(res.Checks, verifyCheck{Name: "paging_past_last", OK: false, Detail: sec.Scrub(err).Error()})
	} else if len(pPast.Results) != 0 {
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "paging_past_last",
			OK:     false,
			Detail: fmt.Sprintf("page %d returned %d rows, expected 0", pastPage, len(pPast.Results)),
		})
	} else {
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "paging_past_last",
			OK:     true,
			Detail: fmt.Sprintf("page %d returned 0 rows cleanly", pastPage),
		})
	}

	// Assumption 4: redirect_url stability across repeated calls.
	p1Again, err := fetchPage(1)
	if err != nil {
		res.Checks = append(res.Checks, verifyCheck{Name: "redirect_url_stability", OK: false, Detail: sec.Scrub(err).Error()})
		return
	}
	compared, drifted := 0, 0
	for _, r := range p1Again.Results {
		rid := strings.Trim(strings.TrimSpace(string(r.ID)), `"`)
		prev, ok := links1[rid]
		if !ok {
			continue
		}
		compared++
		norm, ok := normalizeVerifyURL(r.RedirectURL, sec)
		if !ok || norm != prev {
			drifted++
		}
	}
	switch {
	case compared == 0:
		// Nothing to compare (an empty search, or two first pages sharing no
		// id) proves nothing: inconclusive, so the board keeps its tier.
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "redirect_url_stability",
			OK:     false,
			Detail: fmt.Sprintf("inconclusive: no overlapping redirect_url values to compare (page 1 rows %d, then %d)", len(p1.Results), len(p1Again.Results)),
		})
	case drifted > 0:
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "redirect_url_stability",
			OK:     false,
			Detail: fmt.Sprintf("%d of %d overlapping redirect_url values changed across calls", drifted, compared),
		})
	default:
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "redirect_url_stability",
			OK:     true,
			Detail: fmt.Sprintf("%d overlapping redirect_url values stable across calls", compared),
		})
	}
}

func normalizeVerifyURL(raw string, sec srcutil.Secrets) (string, bool) {
	raw = strings.TrimSpace(raw)
	if err := srcutil.CheckURL("url", raw); err != nil {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	if u.RawQuery != "" {
		var kept []string
		for _, part := range strings.Split(u.RawQuery, "&") {
			if part == "" {
				continue
			}
			name, _, _ := strings.Cut(part, "=")
			if strings.HasPrefix(strings.ToLower(name), "utm_") || sec.InURL(part) {
				continue
			}
			kept = append(kept, part)
		}
		u.RawQuery = strings.Join(kept, "&")
	}
	out := u.String()
	if sec.InURL(out) {
		return "", false
	}
	return out, true
}

var hmlGUIDRE = regexp.MustCompile(`^https://himalayas\.app/companies/[a-z0-9][a-z0-9_-]*/jobs/[a-z0-9][a-z0-9_-]*$`)

func verifyHimalayas(ctx context.Context, d egress.Doer, opts verifyOptions, res *verifyResult) {
	doer := d
	var sec srcutil.Secrets
	authed := false
	if opts.HmlCreds != nil {
		if raw, err := opts.HmlCreds(ctx); err == nil && strings.TrimSpace(raw) != "" {
			key, cerr := srcutil.CheckCredential("API key", raw)
			if cerr != nil {
				res.Error = himalayas.ErrBadCredentials.Error()
				res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
				return
			}
			if key != "" {
				sec = srcutil.NewSecrets(key)
				authed = true
				doer = srcutil.NewKeyDoer(srcutil.KeyDoerConfig{
					Inner:      d,
					Name:       "himalayas",
					Host:       himalayas.Host,
					PathPrefix: "/jobs/api/",
					Secrets:    sec,
					Apply: func(r *http.Request) error {
						r.Header.Set("Authorization", "Bearer "+key)
						return nil
					},
				})
			}
		}
	}
	type hmlRow struct {
		Title           string `json:"title"`
		CompanyName     string `json:"companyName"`
		GUID            string `json:"guid"`
		ApplicationLink string `json:"applicationLink"`
	}
	type hmlPage struct {
		TotalCount *int     `json:"totalCount"`
		Jobs       []hmlRow `json:"jobs"`
	}
	fetchPage := func(page int) (hmlPage, error) {
		q := url.Values{}
		q.Set("q", opts.Query)
		q.Set("page", strconv.Itoa(page))
		u := "https://" + himalayas.Host + "/jobs/api/search?" + q.Encode()
		var p hmlPage
		if err := srcutil.GetJSON(ctx, doer, u, &p); err != nil {
			if !authed && errors.Is(err, srcutil.ErrRateLimited) {
				return hmlPage{}, fmt.Errorf("keyless quota exhausted (HTTP 429); set %s or login Keychain item %q: %w",
					himalayasAPIKeyEnv, vault.HimalayasService, err)
			}
			return hmlPage{}, sec.Scrub(err)
		}
		if p.TotalCount == nil || *p.TotalCount < 0 || p.Jobs == nil {
			return hmlPage{}, errors.New("missing totalCount or jobs list")
		}
		return p, nil
	}

	p1, err := fetchPage(1)
	if err != nil {
		res.Error = sec.Scrub(err).Error()
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return
	}
	if err := srcutil.TotalCoversRows(*p1.TotalCount, len(p1.Jobs)); err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return
	}
	mode := "keyless"
	if authed {
		mode = "authenticated"
	}
	res.Checks = append(res.Checks, verifyCheck{
		Name:   "payload_shape",
		OK:     true,
		Detail: fmt.Sprintf("HTTP 200 (%s): totalCount=%d, page1_rows=%d", mode, *p1.TotalCount, len(p1.Jobs)),
	})

	// Paging check: page 2 decodes cleanly.
	p2, err := fetchPage(2)
	if err != nil {
		res.Checks = append(res.Checks, verifyCheck{Name: "paging", OK: false, Detail: sec.Scrub(err).Error()})
	} else {
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "paging",
			OK:     true,
			Detail: fmt.Sprintf("page 2 returned %d rows (totalCount=%d)", len(p2.Jobs), *p2.TotalCount),
		})
	}

	// Link stability check: guid matches expected format and applicationLink is valid.
	badLinks := 0
	for _, j := range p1.Jobs {
		if !hmlGUIDRE.MatchString(strings.TrimSpace(j.GUID)) {
			badLinks++
			continue
		}
		if err := srcutil.CheckURL("applicationLink", strings.TrimSpace(j.ApplicationLink)); err != nil {
			badLinks++
		}
	}
	if badLinks > 0 {
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "link_stability",
			OK:     false,
			Detail: fmt.Sprintf("%d of %d rows had unexpected guid or applicationLink", badLinks, len(p1.Jobs)),
		})
	} else {
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "link_stability",
			OK:     true,
			Detail: fmt.Sprintf("all %d page-1 guid and applicationLink values valid", len(p1.Jobs)),
		})
	}
}

func verifyDice(ctx context.Context, d egress.Doer, opts verifyOptions, res *verifyResult) {
	c, err := mcphttp.New(d, dice.Endpoint)
	if err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return
	}
	if err := c.Open(ctx); err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return
	}
	type diceRow struct {
		GUID           string `json:"guid"`
		Title          string `json:"title"`
		DetailsPageURL string `json:"detailsPageUrl"`
	}
	type diceMeta struct {
		Page       *int `json:"page"`
		PageSize   *int `json:"pageSize"`
		Total      *int `json:"total"`
		TotalPages *int `json:"totalPages"`
	}
	type diceResp struct {
		Data     []diceRow `json:"data"`
		Metadata *diceMeta `json:"metadata"`
	}
	callPage := func(page int) (diceResp, error) {
		var r diceResp
		args := map[string]any{
			"keyword":       opts.Query,
			"jobs_per_page": 10,
			"page_number":   page,
			"sort":          "datePosted",
		}
		if err := c.Call(ctx, "search_jobs", args, &r); err != nil {
			return diceResp{}, err
		}
		if r.Metadata == nil || r.Metadata.Total == nil || r.Metadata.TotalPages == nil || r.Data == nil {
			return diceResp{}, errors.New("missing metadata or data list")
		}
		return r, nil
	}

	p1, err := callPage(1)
	if err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return
	}
	res.Checks = append(res.Checks, verifyCheck{
		Name:   "payload_shape",
		OK:     true,
		Detail: fmt.Sprintf("MCP search_jobs ok: total=%d, totalPages=%d, page1_rows=%d", *p1.Metadata.Total, *p1.Metadata.TotalPages, len(p1.Data)),
	})

	p2, err := callPage(2)
	if err != nil {
		res.Checks = append(res.Checks, verifyCheck{Name: "paging", OK: false, Detail: err.Error()})
	} else {
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "paging",
			OK:     true,
			Detail: fmt.Sprintf("page 2 returned %d rows", len(p2.Data)),
		})
	}

	badLinks := 0
	for _, r := range p1.Data {
		// The adapter's own identity check: a row it would refuse is no
		// evidence the board's identities are stable.
		if _, err := dice.CheckIdentity(r.GUID, r.DetailsPageURL); err != nil {
			badLinks++
		}
	}
	if badLinks > 0 {
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "link_stability",
			OK:     false,
			Detail: fmt.Sprintf("%d of %d rows had invalid guid or detailsPageUrl", badLinks, len(p1.Data)),
		})
	} else {
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "link_stability",
			OK:     true,
			Detail: fmt.Sprintf("all %d page-1 guid and detailsPageUrl values valid", len(p1.Data)),
		})
	}
}

func verifyZipRecruiter(ctx context.Context, d egress.Doer, opts verifyOptions, res *verifyResult) {
	c, err := mcphttp.New(d, ziprecruiter.Endpoint)
	if err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, verifyCheck{Name: "mcp_initialize", OK: false, Detail: res.Error})
		return
	}
	if err := c.Open(ctx); err != nil {
		var se *egress.StatusError
		if (errors.As(err, &se) && (se.Code == http.StatusForbidden || se.Code == http.StatusTooManyRequests)) ||
			errors.Is(err, srcutil.ErrRateLimited) {
			res.Tier = sources.ReadinessQuarantined
			res.Error = fmt.Sprintf("api.ziprecruiter.com/mcp refused initialize (%v); adapter stays quarantined", err)
		} else {
			res.Error = err.Error()
		}
		res.Checks = append(res.Checks, verifyCheck{Name: "mcp_initialize", OK: false, Detail: res.Error})
		return
	}
	res.Checks = append(res.Checks, verifyCheck{Name: "mcp_initialize", OK: true, Detail: "MCP initialize handshake succeeded"})

	type zrRow struct {
		ListingKey string `json:"listing_key"`
		Title      string `json:"title"`
	}
	type zrResp struct {
		Status  string  `json:"status"`
		Results []zrRow `json:"results"`
		Meta    *struct {
			Count *int `json:"count"`
			Total *int `json:"total"`
		} `json:"meta"`
	}
	callOffset := func(offset int) (zrResp, error) {
		var r zrResp
		args := map[string]any{
			"job_role":           opts.Query,
			"country_admin_code": "US",
		}
		if offset > 0 {
			args["offset"] = offset
		}
		if err := c.Call(ctx, "search_jobs", args, &r); err != nil {
			return zrResp{}, err
		}
		if r.Status != "OK" && r.Status != "NO_RESULTS" {
			return zrResp{}, fmt.Errorf("unexpected status %q", mcphttp.Clean(r.Status))
		}
		if r.Meta == nil || r.Meta.Total == nil {
			return zrResp{}, errors.New("missing meta.total")
		}
		return r, nil
	}

	p0, err := callOffset(0)
	if err != nil {
		res.Error = err.Error()
		res.Checks = append(res.Checks, verifyCheck{Name: "payload_shape", OK: false, Detail: res.Error})
		return
	}
	res.Checks = append(res.Checks, verifyCheck{
		Name:   "payload_shape",
		OK:     true,
		Detail: fmt.Sprintf("offset 0 returned %d rows (status=%s, total=%d)", len(p0.Results), p0.Status, *p0.Meta.Total),
	})

	p5, err := callOffset(5)
	if err != nil {
		res.Checks = append(res.Checks, verifyCheck{Name: "paging", OK: false, Detail: err.Error()})
	} else {
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "paging",
			OK:     true,
			Detail: fmt.Sprintf("offset 5 returned %d rows", len(p5.Results)),
		})
	}

	badKeys := 0
	for _, j := range p0.Results {
		if strings.TrimSpace(j.ListingKey) == "" {
			badKeys++
		}
	}
	if badKeys > 0 {
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "link_stability",
			OK:     false,
			Detail: fmt.Sprintf("%d of %d rows missing listing_key", badKeys, len(p0.Results)),
		})
	} else {
		res.Checks = append(res.Checks, verifyCheck{
			Name:   "link_stability",
			OK:     true,
			Detail: fmt.Sprintf("all %d rows carry stable listing_key values", len(p0.Results)),
		})
	}
}
