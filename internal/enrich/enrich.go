// Package enrich implements an opt-in, disabled-by-default post-listing
// enrichment stage for aggregator postings (Adzuna and ZipRecruiter).
//
// It runs after adapter listing and before pipeline.AnnotateNearDuplicates so
// recovered canonical employer ATS links (ApplyURL) and full descriptions can
// fold duplicates through existing exact-identity and full-text lexical rules
// without weakening any near-duplicate threshold.
//
// Security and compliance guardrails:
//   - Disabled by default (Options.Enabled == false sends zero HTTP requests).
//   - Each source requires explicit opt-in (AdzunaRedirects,
//     ZipRecruiterFullText) to gate on terms-of-service review.
//   - All outbound HTTP goes through egress.Doer.
//   - HTTPS only; no userinfo, non-443 ports, IP literals, or loopback hosts;
//     enforces explicit host allowlists, strict hop limits, loop detection,
//     bounded response body reads, and never follows links embedded in HTML.
//   - Failures fail open without blocking ingestion.
package enrich

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/joburl"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
	"github.com/bharathvbcr/Vani/internal/sources/htmltext"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// Defaults and upper bounds for enrichment execution.
const (
	DefaultMaxRequests  = 50
	MaxRequestsCeiling  = adzuna.MaxRequests // respects adzuna.MaxRequests (100)
	DefaultMaxHops      = 5
	MaxHopsCeiling      = 5
	DefaultTimeout      = 15 * time.Second
	MaxTimeout          = 60 * time.Second
	DefaultConcurrency  = 2
	MaxConcurrency      = 4
	DefaultMaxBodyBytes = srcutil.MaxDetailBody

	maxRedirectGetBody = 64 << 10
	zipRecruiterHost   = "www.ziprecruiter.com"
)

// Sentinel errors for adversarial and operational failure modes.
var (
	ErrRedirectLoop     = errors.New("enrich: redirect loop detected")
	ErrTooManyHops      = errors.New("enrich: redirect hop limit exceeded")
	ErrDisallowedHost   = errors.New("enrich: host is not in the allowlist")
	ErrDisallowedScheme = errors.New("enrich: only https URLs are allowed")
	ErrPrivateAddress   = errors.New("enrich: IP literal or loopback host is not allowed")
	ErrRequestBudget    = errors.New("enrich: per-run request budget exhausted")
	ErrStatusBlocked    = errors.New("enrich: endpoint blocked or rate-limited request")
)

// Options configures one enrichment pass.
type Options struct {
	// Enabled turns enrichment on. When false (default), Run is a no-op and
	// issues zero HTTP requests.
	Enabled bool
	// AdzunaRedirects enables bounded HEAD/GET redirect resolution for Adzuna
	// postings. Disabled by default; verify Adzuna ToS compliance first.
	AdzunaRedirects bool
	// ZipRecruiterFullText enables fetching ZipRecruiter Posting.URL pages
	// to extract plain text under the 64 KiB cap. Disabled by default; do not
	// enable without explicit owner review and updated ZipRecruiter terms.
	ZipRecruiterFullText bool
	// Doer is the mandatory egress.Doer used for all outbound HTTP requests.
	Doer egress.Doer
	// AllowedApplyHosts lists optional additional employer destination hosts
	// (exact hostnames or "*.suffix" wildcards) accepted for Posting.ApplyURL
	// beyond recognized employer ATS hosts.
	AllowedApplyHosts []string
	// AllowedFetchHosts optionally enforces an explicit fetch host allowlist
	// before calling Doer (in addition to egress.Client's own allowlist).
	AllowedFetchHosts []string
	// MaxRequests bounds total HTTP requests sent during this run.
	// 0 means DefaultMaxRequests; clamped to MaxRequestsCeiling.
	MaxRequests int
	// MaxHops bounds redirect hops followed per Adzuna posting.
	// 0 means DefaultMaxHops; clamped to MaxHopsCeiling.
	MaxHops int
	// Timeout bounds each HTTP request. 0 means DefaultTimeout; clamped to MaxTimeout.
	Timeout time.Duration
	// MaxBodyBytes bounds response body reads. 0 means DefaultMaxBodyBytes.
	MaxBodyBytes int64
	// Concurrency bounds parallel workers. 0 means DefaultConcurrency; clamped to MaxConcurrency.
	Concurrency int
	// AdzunaMinGap is the minimum pacing interval between Adzuna requests.
	// 0 means adzuna.MinGap (3s). Negative disables pacing (tests only).
	AdzunaMinGap time.Duration
	// ZipRecruiterMinGap is the minimum pacing interval between ZipRecruiter
	// requests. 0 means 1s. Negative disables pacing (tests only).
	ZipRecruiterMinGap time.Duration
	// Wait sleeps for pacing; nil uses srcutil.Sleep. Injectable for tests.
	Wait func(ctx context.Context, d time.Duration) error
	// Secrets are redacted from all errors and warnings (e.g. Adzuna credentials).
	Secrets srcutil.Secrets
	// CachePath is the local JSON cache file path. Empty disables disk persistence.
	CachePath string
	// Now returns the current time; nil uses time.Now.
	Now func() time.Time
	// Warn logs non-fatal warnings; nil suppresses warnings.
	Warn func(format string, args ...any)
}

// Report summarizes one enrichment run as aggregate counts only (no posting
// keys, descriptions, or host lists).
type Report struct {
	Examined             int
	Enriched             int
	AdzunaResolved       int
	ZipRecruiterEnriched int
	CacheHits            int
	Requests             int
	Failures             int
	Skipped              int
	BudgetCapped         int
	CacheError           string
}

type pacer struct {
	gap  time.Duration
	now  func() time.Time
	wait func(ctx context.Context, d time.Duration) error
	gate chan struct{}
	last time.Time
}

func newPacer(gap time.Duration, now func() time.Time, wait func(context.Context, time.Duration) error) *pacer {
	return &pacer{
		gap:  gap,
		now:  now,
		wait: wait,
		gate: make(chan struct{}, 1),
	}
}

func (p *pacer) space(ctx context.Context) error {
	if p.gap <= 0 {
		return ctx.Err()
	}
	select {
	case p.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-p.gate }()
	if !p.last.IsZero() {
		if d := p.last.Add(p.gap).Sub(p.now()); d > 0 {
			if err := p.wait(ctx, d); err != nil {
				return err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.last = p.now()
	return nil
}

type budget struct {
	mu   sync.Mutex
	used int
	max  int
}

func (b *budget) take() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used >= b.max {
		return false
	}
	b.used++
	return true
}

func (b *budget) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

type taskResult struct {
	event      *ledger.Event
	adzuna     bool
	zip        bool
	cacheHit   bool
	failed     bool
	skipped    bool
	capped     bool
	errMessage string
}

// Run enriches eligible open Adzuna and ZipRecruiter postings in l according
// to opt. When !opt.Enabled, Run returns immediately with a zero Report and
// makes zero HTTP calls. Enrichment failures fail open without blocking
// ingestion.
func Run(ctx context.Context, l ledger.Ledger, opt Options) Report {
	var rep Report
	if !opt.Enabled || (!opt.AdzunaRedirects && !opt.ZipRecruiterFullText) {
		return rep
	}
	if l == nil {
		return rep
	}
	if err := ctx.Err(); err != nil {
		return rep
	}

	nowFn := opt.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	waitFn := opt.Wait
	if waitFn == nil {
		waitFn = srcutil.Sleep
	}
	maxReqs := clampInt(opt.MaxRequests, DefaultMaxRequests, MaxRequestsCeiling)
	maxHops := clampInt(opt.MaxHops, DefaultMaxHops, MaxHopsCeiling)
	timeout := clampDuration(opt.Timeout, DefaultTimeout, MaxTimeout)
	maxBody := opt.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultMaxBodyBytes
	}
	workers := clampInt(opt.Concurrency, DefaultConcurrency, MaxConcurrency)

	adzunaGap := opt.AdzunaMinGap
	if adzunaGap == 0 {
		adzunaGap = adzuna.MinGap
	}
	zipGap := opt.ZipRecruiterMinGap
	if zipGap == 0 {
		zipGap = time.Second
	}

	cache, cacheErr := loadCache(opt.CachePath)
	if cacheErr != nil {
		scrubbed := opt.Secrets.Scrub(cacheErr)
		rep.CacheError = scrubbed.Error()
		warnf(opt.Warn, "enrich: cache load failed (continuing without cache): %v", scrubbed)
	}

	var candidates []ledger.Record
	for _, r := range l.All() {
		if !eligibleStatus(r.Status) {
			continue
		}
		switch r.Key.ATS() {
		case posting.Adzuna:
			if !opt.AdzunaRedirects {
				continue
			}
			candidates = append(candidates, r)
		case posting.ZipRecruiter:
			if !opt.ZipRecruiterFullText {
				continue
			}
			candidates = append(candidates, r)
		}
	}
	rep.Examined = len(candidates)
	if len(candidates) == 0 {
		return rep
	}

	eng := &engine{
		opt:         opt,
		maxHops:     maxHops,
		timeout:     timeout,
		maxBody:     maxBody,
		now:         nowFn,
		budget:      &budget{max: maxReqs},
		adzunaPace:  newPacer(adzunaGap, nowFn, waitFn),
		zipPace:     newPacer(zipGap, nowFn, waitFn),
		cache:       cache,
		redirectMax: min(maxRedirectGetBody, maxBody),
	}

	results := make([]taskResult, len(candidates))
	if workers == 1 || len(candidates) == 1 {
		for i, rec := range candidates {
			if ctx.Err() != nil {
				break
			}
			results[i] = eng.processOne(ctx, rec)
		}
	} else {
		jobs := make(chan int, len(candidates))
		for i := range candidates {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		for w := 0; w < min(workers, len(candidates)); w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range jobs {
					if ctx.Err() != nil {
						return
					}
					results[i] = eng.processOne(ctx, candidates[i])
				}
			}()
		}
		wg.Wait()
	}

	var evs []ledger.Event
	for _, res := range results {
		if res.cacheHit {
			rep.CacheHits++
		}
		if res.failed {
			rep.Failures++
			if res.errMessage != "" {
				warnf(opt.Warn, "enrich: %s", res.errMessage)
			}
		}
		if res.skipped {
			rep.Skipped++
		}
		if res.capped {
			rep.BudgetCapped++
		}
		if res.event != nil {
			evs = append(evs, *res.event)
			if res.adzuna {
				rep.AdzunaResolved++
			}
			if res.zip {
				rep.ZipRecruiterEnriched++
			}
		}
	}
	rep.Requests = eng.budget.count()

	if len(evs) > 0 && ctx.Err() == nil {
		if err := l.AppendBatch(ctx, evs); err != nil {
			scrubbed := opt.Secrets.Scrub(err)
			rep.Failures++
			rep.AdzunaResolved = 0
			rep.ZipRecruiterEnriched = 0
			warnf(opt.Warn, "enrich: ledger write failed (leaving postings intact): %v", scrubbed)
		} else {
			rep.Enriched = len(evs)
		}
	}

	if err := cache.save(opt.CachePath); err != nil {
		scrubbed := opt.Secrets.Scrub(err)
		if rep.CacheError == "" {
			rep.CacheError = scrubbed.Error()
		}
		warnf(opt.Warn, "enrich: cache save failed: %v", scrubbed)
	}
	return rep
}

type engine struct {
	opt         Options
	maxHops     int
	timeout     time.Duration
	maxBody     int64
	redirectMax int64
	now         func() time.Time
	budget      *budget
	adzunaPace  *pacer
	zipPace     *pacer
	cache       *cacheStore
}

func (e *engine) processOne(ctx context.Context, rec ledger.Record) taskResult {
	switch rec.Key.ATS() {
	case posting.Adzuna:
		return e.enrichAdzuna(ctx, rec)
	case posting.ZipRecruiter:
		return e.enrichZipRecruiter(ctx, rec)
	default:
		return taskResult{skipped: true}
	}
}

func (e *engine) enrichAdzuna(ctx context.Context, rec ledger.Record) taskResult {
	// Skip postings that already carry a distinct, accepted employer ApplyURL.
	if rec.Posting.ApplyURL != "" && rec.Posting.ApplyURL != rec.Posting.URL {
		if u, err := url.Parse(rec.Posting.ApplyURL); err == nil {
			if _, ok := normalizeAcceptedApplyURL(u, e.opt.AllowedApplyHosts); ok {
				return taskResult{skipped: true}
			}
		}
	}
	srcURL := strings.TrimSpace(rec.Posting.URL)
	if srcURL == "" {
		return taskResult{skipped: true}
	}

	if cached, ok := e.cache.get(rec.Key, srcURL); ok {
		if cached.NoMatch {
			return taskResult{cacheHit: true, skipped: true}
		}
		if cached.ApplyURL != "" {
			if u, err := url.Parse(cached.ApplyURL); err == nil {
				if norm, ok := normalizeAcceptedApplyURL(u, e.opt.AllowedApplyHosts); ok {
					return taskResult{
						cacheHit: true,
						adzuna:   true,
						event:    e.applyURLEvent(rec, norm),
					}
				}
			}
		}
	}

	if e.opt.Doer == nil {
		return taskResult{failed: true, errMessage: "no egress.Doer configured"}
	}

	finalURL, err := e.resolveRedirect(ctx, srcURL)
	if err != nil {
		if errors.Is(err, ErrRequestBudget) {
			return taskResult{capped: true}
		}
		scrubbed := e.opt.Secrets.Scrub(err)
		return taskResult{failed: true, errMessage: scrubbed.Error()}
	}

	norm, ok := normalizeAcceptedApplyURL(finalURL, e.opt.AllowedApplyHosts)
	if !ok {
		e.cache.put(rec.Key, cacheEntry{
			SourceURL: srcURL,
			NoMatch:   true,
			UpdatedAt: e.now().UTC(),
		})
		return taskResult{skipped: true}
	}

	e.cache.put(rec.Key, cacheEntry{
		SourceURL: srcURL,
		ApplyURL:  norm,
		UpdatedAt: e.now().UTC(),
	})
	return taskResult{
		adzuna: true,
		event:  e.applyURLEvent(rec, norm),
	}
}

func (e *engine) applyURLEvent(rec ledger.Record, applyURL string) *ledger.Event {
	updated := rec.Posting
	updated.ApplyURL = applyURL
	// Preserve Posting.URL on the stable Adzuna attribution link.
	return &ledger.Event{
		V:       ledger.SchemaVersion,
		At:      e.now().UTC(),
		Key:     rec.Key,
		Status:  rec.Status,
		Posting: &updated,
		Reason:  "enriched",
	}
}

func (e *engine) resolveRedirect(ctx context.Context, startRaw string) (*url.URL, error) {
	curr, err := validateFetchURL(startRaw, e.opt.AllowedFetchHosts)
	if err != nil {
		return nil, err
	}
	visited := map[string]bool{}
	for hop := 0; hop <= e.maxHops; hop++ {
		key := curr.String()
		if visited[key] {
			return nil, ErrRedirectLoop
		}
		visited[key] = true

		resp, err := e.doRedirectHop(ctx, http.MethodHead, curr)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusMethodNotAllowed {
			closeBody(resp)
			resp, err = e.doRedirectHop(ctx, http.MethodGet, curr)
			if err != nil {
				return nil, err
			}
		}

		// Bound any response body read (especially on GET fallback).
		bodyErr := drainBounded(resp.Body, e.redirectMax)
		resp.Body.Close()
		if bodyErr != nil {
			return nil, bodyErr
		}

		switch {
		case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
			return nil, fmt.Errorf("%w: HTTP %d", ErrStatusBlocked, resp.StatusCode)
		case isRedirectStatus(resp.StatusCode):
			loc := strings.TrimSpace(resp.Header.Get("Location"))
			if loc == "" {
				return nil, fmt.Errorf("enrich: redirect HTTP %d without Location header", resp.StatusCode)
			}
			if hop == e.maxHops {
				return nil, fmt.Errorf("%w: more than %d hops", ErrTooManyHops, e.maxHops)
			}
			next, err := curr.Parse(loc)
			if err != nil {
				return nil, fmt.Errorf("enrich: invalid redirect Location: %w", err)
			}
			next, err = validateFetchURL(next.String(), e.opt.AllowedFetchHosts)
			if err != nil {
				return nil, err
			}
			curr = next
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			final := curr
			if resp.Request != nil && resp.Request.URL != nil {
				final = resp.Request.URL
			}
			return validateFetchURL(final.String(), e.opt.AllowedFetchHosts)
		default:
			return nil, fmt.Errorf("enrich: unexpected HTTP %d", resp.StatusCode)
		}
	}
	return nil, fmt.Errorf("%w: more than %d hops", ErrTooManyHops, e.maxHops)
}

func (e *engine) doRedirectHop(ctx context.Context, method string, target *url.URL) (*http.Response, error) {
	if !e.budget.take() {
		return nil, ErrRequestBudget
	}
	if err := e.adzunaPace.space(ctx); err != nil {
		return nil, err
	}
	hopCtx, cancel := context.WithTimeout(ctx, e.timeout)
	req, err := http.NewRequestWithContext(hopCtx, method, target.String(), nil)
	if err != nil {
		cancel()
		return nil, err
	}
	resp, err := e.opt.Doer.Do(hopCtx, req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.Body == nil {
		resp.Body = http.NoBody
	}
	resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

func (e *engine) enrichZipRecruiter(ctx context.Context, rec ledger.Record) taskResult {
	lead, hasBody := splitLead(rec.Posting.Description)
	if hasBody {
		return taskResult{skipped: true}
	}
	srcURL := strings.TrimSpace(rec.Posting.URL)
	if srcURL == "" {
		return taskResult{skipped: true}
	}
	parsed, err := validateFetchURL(srcURL, e.opt.AllowedFetchHosts)
	if err != nil {
		return taskResult{failed: true, errMessage: e.opt.Secrets.Scrub(err).Error()}
	}
	if !strings.EqualFold(strings.TrimSuffix(parsed.Hostname(), "."), zipRecruiterHost) {
		return taskResult{failed: true, errMessage: fmt.Errorf("%w: %q", ErrDisallowedHost, parsed.Hostname()).Error()}
	}

	if cached, ok := e.cache.get(rec.Key, srcURL); ok {
		if cached.NoMatch {
			return taskResult{cacheHit: true, skipped: true}
		}
		if cached.Description != "" {
			return taskResult{
				cacheHit: true,
				zip:      true,
				event:    e.descriptionEvent(rec, lead, cached.Description),
			}
		}
	}

	if e.opt.Doer == nil {
		return taskResult{failed: true, errMessage: "no egress.Doer configured"}
	}
	if !e.budget.take() {
		return taskResult{capped: true}
	}
	if err := e.zipPace.space(ctx); err != nil {
		return taskResult{failed: true, errMessage: e.opt.Secrets.Scrub(err).Error()}
	}

	reqCtx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return taskResult{failed: true, errMessage: e.opt.Secrets.Scrub(err).Error()}
	}
	resp, err := e.opt.Doer.Do(reqCtx, req)
	if err != nil {
		return taskResult{failed: true, errMessage: e.opt.Secrets.Scrub(err).Error()}
	}
	if resp.Body == nil {
		resp.Body = http.NoBody
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return taskResult{failed: true, errMessage: fmt.Errorf("%w: HTTP %d", ErrStatusBlocked, resp.StatusCode).Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return taskResult{failed: true, errMessage: fmt.Errorf("enrich: unexpected HTTP %d", resp.StatusCode).Error()}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, e.maxBody+1))
	if err != nil {
		return taskResult{failed: true, errMessage: e.opt.Secrets.Scrub(err).Error()}
	}
	if int64(len(body)) > e.maxBody {
		return taskResult{failed: true, errMessage: fmt.Errorf("%w: exceeds %d bytes", srcutil.ErrBodyTooLarge, e.maxBody).Error()}
	}

	room := srcutil.MaxDescription - len(lead)
	if room <= 0 {
		return taskResult{skipped: true}
	}
	// Extract plain text only; never follow links embedded in HTML.
	text := strings.TrimSpace(htmltext.MainText(string(body), room))
	if text == "" {
		e.cache.put(rec.Key, cacheEntry{
			SourceURL: srcURL,
			NoMatch:   true,
			UpdatedAt: e.now().UTC(),
		})
		return taskResult{skipped: true}
	}

	e.cache.put(rec.Key, cacheEntry{
		SourceURL:   srcURL,
		Description: text,
		UpdatedAt:   e.now().UTC(),
	})
	return taskResult{
		zip:   true,
		event: e.descriptionEvent(rec, lead, text),
	}
}

func (e *engine) descriptionEvent(rec ledger.Record, lead, bodyText string) *ledger.Event {
	room := srcutil.MaxDescription - len(lead)
	if room <= 0 {
		return nil
	}
	if len(bodyText) > room {
		bodyText = trimUTF8(bodyText, room)
	}
	updated := rec.Posting
	updated.Description = lead + bodyText
	return &ledger.Event{
		V:       ledger.SchemaVersion,
		At:      e.now().UTC(),
		Key:     rec.Key,
		Status:  rec.Status,
		Posting: &updated,
		Annotations: map[string]string{
			ledger.AnnDescHash: updated.DescriptionHash(),
		},
		Reason: "enriched",
	}
}

// validateFetchURL enforces HTTPS-only, no userinfo, no non-443 ports, no IP
// literals or loopback hosts, and optional host allowlisting.
func validateFetchURL(raw string, allowedHosts []string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Opaque != "" {
		return nil, fmt.Errorf("enrich: invalid URL")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, fmt.Errorf("%w: %q", ErrDisallowedScheme, u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("enrich: URL carries credentials")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return nil, errors.New("enrich: URL names no host")
	}
	if p := u.Port(); p != "" && p != "443" {
		return nil, fmt.Errorf("enrich: port %s is not allowed", p)
	}
	if egress.IsLoopbackHost(host) {
		return nil, fmt.Errorf("%w: %q", ErrPrivateAddress, host)
	}
	if _, perr := netip.ParseAddr(strings.Trim(host, "[]")); perr == nil {
		return nil, fmt.Errorf("%w: %q", ErrPrivateAddress, host)
	}
	if len(allowedHosts) > 0 && !egress.AllowsHost(allowedHosts, host) {
		return nil, fmt.Errorf("%w: %q", ErrDisallowedHost, host)
	}
	return u, nil
}

// normalizeAcceptedApplyURL returns the normalized ApplyURL if u points to a
// recognized employer ATS (via sources.BoardFromURL) or an explicitly allowed
// non-aggregator host.
func normalizeAcceptedApplyURL(u *url.URL, allowedApplyHosts []string) (string, bool) {
	if u == nil {
		return "", false
	}
	if _, err := validateFetchURL(u.String(), nil); err != nil {
		return "", false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if posting.IsAggregatorHost(host) {
		return "", false
	}
	accepted := false
	if b, known, err := sources.BoardFromURL(u); known && err == nil {
		// Accept recognized employer ATS hosts only (never another job board).
		if posting.SourceOf(posting.Key(string(b.ATS)+":"+b.Token+":x")).Name == "" {
			accepted = true
		}
	}
	if !accepted && len(allowedApplyHosts) > 0 && egress.AllowsHost(allowedApplyHosts, host) {
		accepted = true
	}
	if !accepted {
		return "", false
	}
	norm, err := joburl.Normalize(u.String())
	if err != nil {
		return "", false
	}
	if err := srcutil.CheckURL("apply_url", norm); err != nil {
		return "", false
	}
	return norm, true
}

func splitLead(desc string) (lead string, hasBody bool) {
	if strings.TrimSpace(srcutil.SourceText(desc)) != "" {
		return "", true
	}
	var lines []string
	for _, line := range strings.Split(desc, "\n") {
		if l := strings.TrimSpace(line); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return "", false
	}
	lead, _ = srcutil.Lead(lines...)
	return lead, false
}

func eligibleStatus(st posting.Status) bool {
	return !st.Terminal() || st == posting.Digested
}

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

func drainBounded(rc io.ReadCloser, limit int64) error {
	if rc == nil {
		return nil
	}
	n, err := io.Copy(io.Discard, io.LimitReader(rc, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("%w: exceeds %d bytes", srcutil.ErrBodyTooLarge, limit)
	}
	return nil
}

func closeBody(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

func clampInt(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

func clampDuration(v, def, max time.Duration) time.Duration {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

func trimUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}

func warnf(fn func(string, ...any), format string, args ...any) {
	if fn != nil {
		fn(format, args...)
	}
}
