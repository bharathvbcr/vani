// Package srcutil holds the pieces every ATS adapter shares: board
// validation, a bounded JSON GET over egress.Doer, and the limits that keep a
// hostile or broken board from exhausting memory.
package srcutil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

const (
	// MaxPostings is the most postings one board may report. A board above it
	// is an error: silently dropping the tail would hide real postings.
	MaxPostings = 15000
	// MaxDescription is the byte cap on one posting's description text.
	MaxDescription = 64 << 10
	// MaxBody is the byte cap on one API response body.
	MaxBody = 64 << 20
	// MaxDetailBody is the byte cap on one posting's detail document, for the
	// adapters that read a detail per posting. A detail is a few KB to a few
	// hundred KB; MaxBody is a whole board's allowance and far too much for one.
	MaxDetailBody = 2 << 20
)

// maxBody is MaxBody; a variable only so the test can exercise the cap
// without allocating 64 MiB.
var maxBody int64 = MaxBody

var (
	// ErrBoardNotFound is returned when the ATS answers 404 for the board.
	ErrBoardNotFound = errors.New("sources: board not found")
	// ErrTooManyPostings is returned when a board exceeds MaxPostings.
	ErrTooManyPostings = errors.New("sources: board exceeds posting limit")
	// ErrBodyTooLarge is returned when a response body exceeds the body cap.
	ErrBodyTooLarge = errors.New("sources: response body too large")
)

// CheckBoard refuses a board that belongs to another ATS or has no token.
func CheckBoard(b sources.Board, want posting.ATS) error {
	if b.ATS != want {
		return fmt.Errorf("sources: board ats %q is not %q", b.ATS, want)
	}
	// The same rule as config.ValidBoard (sources.TokenProblem). The key
	// builders refuse ':' too, but only after the board's first fetch.
	if why := sources.TokenProblem(b.Token); why != "" {
		return fmt.Errorf("sources: board token %q %s", b.Token, why)
	}
	if b.BoardName != "" {
		if want != posting.Ashby {
			return fmt.Errorf("sources: board_name applies to ab only, not %s/%s", b.ATS, b.Token)
		}
		if why := sources.BoardNameProblem(b.BoardName); why != "" {
			return fmt.Errorf("sources: board %q board_name %q %s", b.Token, b.BoardName, why)
		}
	}
	return nil
}

// CheckTenant is CheckBoard for the ATSes that serve each company from its
// own host ({token}.recruitee.com and the like): the token must also be one
// host label (sources.TenantLabelProblem), because the adapter writes it into
// the host. config.ValidBoard refuses the same tokens; an adapter does not
// rely on that.
func CheckTenant(b sources.Board, want posting.ATS) error {
	if err := CheckBoard(b, want); err != nil {
		return err
	}
	if why := sources.TenantLabelProblem(b.Token); why != "" {
		return fmt.Errorf("sources: board token %q %s", b.Token, why)
	}
	return nil
}

// CheckCount returns ErrTooManyPostings when n exceeds MaxPostings.
func CheckCount(n int) error {
	if n > MaxPostings {
		return fmt.Errorf("%w: %d > %d", ErrTooManyPostings, n, MaxPostings)
	}
	return nil
}

// CheckURL accepts an empty string or an absolute http(s) URL. Posting URLs
// come from untrusted payloads and later reach a digest, so other schemes
// (javascript:, file:, data:) are refused here, and so is userinfo:
// "https://jobs.acme.com@evil.test/" reads as acme's but opens evil.test.
func CheckURL(field, raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("sources: %s is not an absolute http(s) url", field)
	}
	if u.User != nil {
		return fmt.Errorf("sources: %s carries userinfo", field)
	}
	return nil
}

// ParseTime parses an RFC 3339 timestamp; an empty string is the zero time.
func ParseTime(field, s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("sources: %s: %w", field, err)
	}
	return t, nil
}

// Retry bounds for a board that asks the caller to slow down. A 429, or a
// gateway 502, 503 or 504, part-way through a large listing would otherwise
// fail the whole board. A Retry-After longer than maxRetryWait is honoured by
// giving up, not by waiting, so one board cannot stall a run. Three things
// bound the waiting: maxRetryWait for any one wait, maxRequestWait for all the
// waits of one request, and the board's budget (WithRetryBudget) for all of
// its requests. A 429 that has used maxAttempts while the board and the run
// can still pay for maxRetryWait takes that one longer wait (see canStretch),
// unless its Retry-After is over maxRetryWait, which still gives up:
// Microsoft's pcsx search on 2026-11-02 gave up after the short backoff with
// most of the board's budget left.
const (
	maxAttempts    = 5
	maxRetryWait   = 30 * time.Second
	maxRequestWait = time.Minute
	// backoffBase is the wait before the first retry when the response names
	// none; each retry doubles it, up to maxBackoff, before jitter.
	backoffBase = 2 * time.Second
	maxBackoff  = 20 * time.Second

	// BoardRetryBudget is the most one board may spend waiting to retry,
	// across every request it makes (see WithRetryBudget).
	BoardRetryBudget = 2 * time.Minute
	// RunRetryBudget is the most a whole run may spend waiting to retry, across
	// every board (see WithRunRetryBudget).
	RunRetryBudget = 10 * time.Minute

	// maxRetryAfterRead is the longest Retry-After read (retryAfter): enough
	// for a daily quota's real duration to be stated in a message. It is not
	// how long a host is left alone (maxStatedQuiet).
	maxRetryAfterRead = 24 * time.Hour
)

// The variables below are the injection points for tests: they never change
// in production, and tests replace them so nothing waits in real time.
var (
	sleep = Sleep // the one timer wait (pace.go)
	now   = time.Now
	// jitter spreads a backoff over [d/2, d] ("equal jitter"), so a daemon's
	// retries do not fall in step with anyone else's and a wait is never zero.
	jitter = func(d time.Duration) time.Duration {
		half := d / 2
		if half <= 0 {
			return d
		}
		return half + rand.N(half+1)
	}
)

// backoff is the wait before retry n (0 is the first) when the response names
// none: backoffBase doubling to maxBackoff, jittered.
func backoff(n int) time.Duration {
	d := maxBackoff
	if n < 8 && backoffBase<<n < maxBackoff {
		d = backoffBase << n
	}
	return jitter(d)
}

// MaxTitle bounds a posting's title in bytes.
const MaxTitle = 300

// Title is a board's title as one display line: HTML entities decoded, every
// run of whitespace (a no-break space too) one space, trimmed, and at most
// MaxTitle bytes, cut at a rune boundary. AMD's API served "Senior Graphics
// Machine Learning  Engineer" (2026-10-20). Fallback keys and near-duplicate
// detection fold whitespace and case already, so cleaning a title changes
// neither.
func Title(raw string) string {
	t := strings.Join(strings.Fields(html.UnescapeString(raw)), " ")
	if len(t) <= MaxTitle {
		return t
	}
	cut := MaxTitle
	for cut > 0 && !utf8.RuneStart(t[cut]) {
		cut--
	}
	return strings.TrimSpace(t[:cut])
}

// ErrRateLimited marks a request still answered 429 after the retries the
// bounds allow. Test with errors.Is; errors.As to *RateLimitedError for the
// detail, or to *egress.StatusError for the status.
var ErrRateLimited = errors.New("sources: rate limited")

// RateLimitedError is a host that kept answering 429. The board is not broken:
// the caller should leave its postings as they are and try again next run.
type RateLimitedError struct {
	Host     string
	Method   string
	Path     string
	Attempts int
	// Why is the bound that ended the retrying.
	Why    string
	Status *egress.StatusError
	// noRequest is set when the host's memory refused the request, so none was
	// sent: the 429 behind it was seen earlier (this run or a previous one).
	noRequest bool
	// ra is the final 429's Retry-After (at most maxRetryAfterRead), when it
	// gave one. It is what the host's in-run cooldown waits for, and a long one is
	// when the host reopens (HostThrottle).
	ra    time.Duration
	hasRA bool
}

func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("sources: rate limited by %s (HTTP 429), retry next run (%s %s: %s)", e.Host, e.Method, e.Path, e.Why)
}

// Unwrap exposes the 429 as an *egress.StatusError, which callers already read.
func (e *RateLimitedError) Unwrap() error { return e.Status }

// Is makes errors.Is(err, ErrRateLimited) true.
func (e *RateLimitedError) Is(target error) bool { return target == ErrRateLimited }

type budgetKey struct{}

// retryBudget is the wait one scope (a board, a run) has left to spend on
// retries. A budget made inside another is its child: a wait is charged to the
// budget and to every ancestor, and is refused when any of them cannot cover it.
type retryBudget struct {
	mu     sync.Mutex
	left   time.Duration
	name   string // "board" or "run": what a refusal says is spent
	parent *retryBudget
}

func withBudget(ctx context.Context, total time.Duration, name string) context.Context {
	parent, _ := ctx.Value(budgetKey{}).(*retryBudget)
	return context.WithValue(ctx, budgetKey{}, &retryBudget{left: total, name: name, parent: parent})
}

// WithRetryBudget returns ctx carrying a budget of total for the time requests
// spend waiting to retry. A wait the budget cannot cover is not taken: the
// request gives up with the status. One board, one budget: a board that keeps
// being rate limited cannot hold up a run by retrying request after request.
// It nests under any budget ctx already carries (WithRunRetryBudget), which
// is charged for the same waits. Without a budget only the per-request bounds
// apply.
func WithRetryBudget(ctx context.Context, total time.Duration) context.Context {
	return withBudget(ctx, total, "board")
}

// WithRunRetryBudget is WithRetryBudget for a whole run: every board's waits
// are charged to it as well as to the board's own budget, so a run in which
// many boards are throttled still spends at most total waiting in all. Once it
// is spent, a request that would have waited gives up at once.
func WithRunRetryBudget(ctx context.Context, total time.Duration) context.Context {
	return withBudget(ctx, total, "run")
}

// RetryBudgetLeft is what ctx's innermost retry budget has left, and false
// when ctx carries none.
func RetryBudgetLeft(ctx context.Context) (time.Duration, bool) {
	b, ok := ctx.Value(budgetKey{}).(*retryBudget)
	if !ok {
		return 0, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.left, true
}

// RunRetryBudgetLeft is what ctx's run budget (WithRunRetryBudget) has left,
// and false when ctx carries none.
func RunRetryBudgetLeft(ctx context.Context) (time.Duration, bool) {
	for b, _ := ctx.Value(budgetKey{}).(*retryBudget); b != nil; b = b.parent {
		if b.name == "run" {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.left, true
		}
	}
	return 0, false
}

// spend takes d from ctx's budget and each ancestor's, or from none of them.
// ok is false when one could not cover it, and spent names that one.
func spend(ctx context.Context, d time.Duration) (ok bool, spent string) {
	var chain []*retryBudget
	for b, _ := ctx.Value(budgetKey{}).(*retryBudget); b != nil; b = b.parent {
		chain = append(chain, b)
	}
	// Locked innermost first, always: a budget has one parent, so two spenders
	// lock in the same order and cannot deadlock.
	for _, b := range chain {
		b.mu.Lock()
		defer b.mu.Unlock()
	}
	for _, b := range chain {
		if d > b.left {
			return false, b.name
		}
	}
	for _, b := range chain {
		b.left -= d
	}
	return true, ""
}

// GetJSON issues a GET through d and decodes the JSON body into v. A 404 is
// ErrBoardNotFound, any other non-200 status is an error wrapping
// *egress.StatusError, and a body above MaxBody is ErrBodyTooLarge. A 429 or
// 503 is retried (see DoJSON).
func GetJSON(ctx context.Context, d egress.Doer, rawURL string, v any) error {
	return DoJSON(ctx, d, http.MethodGet, rawURL, nil, nil, v)
}

// GetJSONLimit is GetJSON with a body cap of limit bytes (at most MaxBody),
// for a per-posting request where a whole board's allowance is far too much.
func GetJSONLimit(ctx context.Context, d egress.Doer, rawURL string, limit int64, v any) error {
	if limit <= 0 || limit > maxBody {
		limit = maxBody
	}
	return doJSON(ctx, d, http.MethodGet, rawURL, nil, nil, limit, v)
}

// PostJSON POSTs body, marshalled as JSON, and decodes the reply into v under
// GetJSON's contract. It is for read-only search endpoints (a Workday
// listing): a 429 or 503 resends the same body.
func PostJSON(ctx context.Context, d egress.Doer, rawURL string, body any, header http.Header, v any) error {
	return PostJSONLimit(ctx, d, rawURL, body, header, maxBody, v)
}

// PostJSONLimit is PostJSON with a body cap of limit bytes (at most MaxBody),
// for one posting's document when a whole board's allowance is far too much.
func PostJSONLimit(ctx context.Context, d egress.Doer, rawURL string, body any, header http.Header, limit int64, v any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("sources: encode request: %w", err)
	}
	h := header.Clone()
	if h == nil {
		h = http.Header{}
	}
	h.Set("Content-Type", "application/json")
	if limit <= 0 || limit > maxBody {
		limit = maxBody
	}
	return doJSON(ctx, d, http.MethodPost, rawURL, payload, h, limit, v)
}

// DoJSON sends one request through d and decodes the JSON reply into v. It is
// the one place adapters' HTTP status, body-cap and retry rules live. A 429,
// 502, 503 or 504 is retried up to maxAttempts in all, after the response's
// Retry-After (seconds or an HTTP date) or an exponential, jittered backoff. A
// Retry-After of zero is one immediate retry; further answers of zero use the
// backoff, so a board cannot spin. A Retry-After over maxRetryWait, the last
// attempt, or a wait the per-request or the board's budget (WithRetryBudget)
// cannot cover, returns the status error, for a 429 as a *RateLimitedError. A
// 429 that reaches the last attempt with budget left for maxRetryWait takes
// that one longer wait first. The wait ends with ctx.
func DoJSON(ctx context.Context, d egress.Doer, method, rawURL string, body []byte, header http.Header, v any) error {
	return doJSON(ctx, d, method, rawURL, body, header, maxBody, v)
}

func doJSON(ctx context.Context, d egress.Doer, method, rawURL string, body []byte, header http.Header, limit int64, v any) error {
	x, receipt, err := fetchX(ctx, d, method, rawURL, body, header, "application/json", limit, onlyOK, nil)
	if err != nil {
		return err
	}
	defer receipt.Close()
	if err := json.Unmarshal(x.Body, v); err != nil {
		receipt.MarkInconclusive()
		u := rawURL
		if p, perr := url.Parse(rawURL); perr == nil {
			u = p.Redacted()
		}
		return fmt.Errorf("sources: decode %s: %w", u, err)
	}
	receipt.ConfirmOK()
	return nil
}

// PostBodyLimit POSTs body as given and returns the 200 body under DoJSON's
// status, body-cap (limit, at most MaxBody), retry and host-throttle rules,
// without decoding it. It is for a read-only endpoint whose reply is not
// plain JSON: a remote MCP server answers a tools/call as JSON or as a
// text/event-stream (internal/sources/mcphttp). accept is the Accept header;
// header carries the rest (Content-Type included). A 429 or 503 resends the
// same body, so it is only for calls that change nothing on the server.
func PostBodyLimit(ctx context.Context, d egress.Doer, rawURL string, body []byte, header http.Header, accept string, limit int64) ([]byte, error) {
	return PostBodyLimitCheck(ctx, d, rawURL, body, header, accept, limit, nil)
}

// PostBodyLimitCheck is PostBodyLimit with rateLimited, an optional predicate
// called on each HTTP 200 body inside the retry loop. When rateLimited returns
// true (for an endpoint such as an MCP server that reports an upstream 429 in a
// 200 tool error), the response takes the HTTP 429 retry, family-limit and
// HostThrottle.limitedBy path without calling HostThrottle.answered. A nil
// rateLimited behaves identically to PostBodyLimit.
func PostBodyLimitCheck(ctx context.Context, d egress.Doer, rawURL string, body []byte, header http.Header, accept string, limit int64, rateLimited func([]byte) bool) ([]byte, error) {
	raw, receipt, err := PostBodyLimitReceipt(ctx, d, rawURL, body, header, accept, limit, rateLimited)
	if err != nil {
		return nil, err
	}
	defer receipt.Close()
	receipt.ConfirmOK()
	return raw, nil
}

// PostBodyLimitReceipt is PostBodyLimitCheck returning an uncommitted
// FetchReceipt so the caller can inspect or decode the body before calling
// ConfirmOK, MarkInconclusive, or MarkRateLimited. Callers must always defer
// receipt.Close().
func PostBodyLimitReceipt(ctx context.Context, d egress.Doer, rawURL string, body []byte, header http.Header, accept string, limit int64, rateLimited func([]byte) bool) ([]byte, *FetchReceipt, error) {
	if limit <= 0 || limit > maxBody {
		limit = maxBody
	}
	if accept == "" {
		accept = "application/json"
	}
	x, receipt, err := fetchX(ctx, d, http.MethodPost, rawURL, body, header, accept, limit, onlyOK, rateLimited)
	return x.Body, receipt, err
}

// PostExchange is PostBodyLimit for a reply whose headers or a non-200
// success matter: it also accepts 202 Accepted and 204 No Content (an empty
// body), and returns the status and headers with the body. A remote MCP
// server assigns its session id in a header at initialize and answers a
// notification with 202 (internal/sources/mcphttp).
func PostExchange(ctx context.Context, d egress.Doer, rawURL string, body []byte, header http.Header, accept string, limit int64) (Exchange, error) {
	x, receipt, err := PostExchangeReceipt(ctx, d, rawURL, body, header, accept, limit)
	if err != nil {
		return Exchange{}, err
	}
	defer receipt.Close()
	receipt.ConfirmOK()
	return x, nil
}

// PostExchangeReceipt is PostExchange returning an uncommitted FetchReceipt so
// the caller can validate the reply before settling throttle state. Callers
// must always defer receipt.Close().
func PostExchangeReceipt(ctx context.Context, d egress.Doer, rawURL string, body []byte, header http.Header, accept string, limit int64) (Exchange, *FetchReceipt, error) {
	if limit <= 0 || limit > maxBody {
		limit = maxBody
	}
	if accept == "" {
		accept = "application/json"
	}
	return fetchX(ctx, d, http.MethodPost, rawURL, body, header, accept, limit, func(code int) bool {
		return code == http.StatusOK || code == http.StatusAccepted || code == http.StatusNoContent
	}, nil)
}

// GetExchange GETs rawURL under DoJSON's status, body-cap (limit, at most
// MaxBody), retry and host-throttle rules, accepting any status for which ok
// returns true (200 OK when ok is nil) and returning the status, headers and
// body. header carries request headers (such as User-Agent); accept sets
// Accept when non-empty.
func GetExchange(ctx context.Context, d egress.Doer, rawURL string, header http.Header, accept string, limit int64, ok func(int) bool) (Exchange, error) {
	x, receipt, err := GetExchangeReceipt(ctx, d, rawURL, header, accept, limit, ok)
	if err != nil {
		return Exchange{}, err
	}
	defer receipt.Close()
	receipt.ConfirmOK()
	return x, nil
}

// GetExchangeReceipt is GetExchange returning an uncommitted FetchReceipt so
// the caller can validate the reply before settling throttle state. Callers
// must always defer receipt.Close().
func GetExchangeReceipt(ctx context.Context, d egress.Doer, rawURL string, header http.Header, accept string, limit int64, ok func(int) bool) (Exchange, *FetchReceipt, error) {
	if limit <= 0 || limit > maxBody {
		limit = maxBody
	}
	if ok == nil {
		ok = onlyOK
	}
	return fetchX(ctx, d, http.MethodGet, rawURL, nil, header, accept, limit, ok, nil)
}

// GetBody GETs rawURL and returns the body under DoJSON's status, body-cap
// and retry rules, for sources that read an HTML page rather than an API.
func GetBody(ctx context.Context, d egress.Doer, rawURL string) ([]byte, error) {
	return GetBodyLimit(ctx, d, rawURL, "text/html,application/xhtml+xml", maxBody)
}

// GetBodyLimit is GetBody with an Accept header and a body cap of limit
// bytes (at most MaxBody). A feed asks for XML and a cap well under MaxBody
// so one document cannot take a whole board's allowance.
func GetBodyLimit(ctx context.Context, d egress.Doer, rawURL, accept string, limit int64) ([]byte, error) {
	raw, receipt, err := GetBodyLimitReceipt(ctx, d, rawURL, accept, limit)
	if err != nil {
		return nil, err
	}
	defer receipt.Close()
	receipt.ConfirmOK()
	return raw, nil
}

// GetBodyLimitReceipt is GetBodyLimit returning an uncommitted FetchReceipt so
// the caller can validate the payload before settling throttle state. Callers
// must always defer receipt.Close().
func GetBodyLimitReceipt(ctx context.Context, d egress.Doer, rawURL, accept string, limit int64) ([]byte, *FetchReceipt, error) {
	if limit <= 0 || limit > maxBody {
		limit = maxBody
	}
	if accept == "" {
		accept = "application/xml, text/xml"
	}
	x, receipt, err := fetchX(ctx, d, http.MethodGet, rawURL, nil, nil, accept, limit, onlyOK, nil)
	return x.Body, receipt, err
}

// FetchReceipt is a two-phase commit handle returned alongside a successful
// HTTP fetch. Callers inspect or decode the response body and then call
// ConfirmOK, MarkInconclusive, or MarkRateLimited to settle HostThrottle,
// FamilyPace, and status hooks. Always defer receipt.Close() so an uncommitted
// receipt settles HostThrottle as inconclusive and never deadlocks probing
// callers. All methods are nil-safe and idempotent.
type FetchReceipt struct {
	once      sync.Once
	ctx       context.Context
	th        *HostThrottle
	host      string
	reqHost   string
	path      string
	status    int
	ticket    admitTicket
	keepProbe bool
}

// ConfirmOK records that the fetched payload was semantically valid, updating
// status hooks, FamilyPace, and HostThrottle.
func (r *FetchReceipt) ConfirmOK() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		if r.status == http.StatusOK {
			noteStatus(r.ctx, http.StatusOK)
			if r.path != "/robots.txt" && !r.keepProbe {
				familyAnswered(r.ctx, r.reqHost)
			}
		}
		if r.th != nil && r.host != "" {
			if r.path == "/robots.txt" || r.keepProbe || r.status >= 400 {
				// A CDN-cached /robots.txt 200 or an MCP handshake reply does not
				// prove a rate-limited API host has reopened; leave any probe state
				// for the board's own request while still clearing silent. Nor does
				// a 4xx or 5xx the caller's ok accepted (site discovery reads a 404
				// or a 503 itself): it says what the same status says when ok
				// refuses it, which is heard, not answered.
				r.th.heard(r.host)
				r.th.inconclusive(r.host, r.ticket.probeWhy != "")
			} else {
				r.th.answered(r.host)
			}
		}
	})
}

// MarkInconclusive settles any active HostThrottle probe without reopening the
// host or advancing FamilyPace or concurrencyGate recovery.
func (r *FetchReceipt) MarkInconclusive() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		if r.th != nil && r.host != "" {
			r.th.heard(r.host)
			r.th.inconclusive(r.host, r.ticket.probeWhy != "")
		}
	})
}

// MarkRateLimited records an application-level rate limit discovered after
// reading the response body, updating status hooks, FamilyPace, and
// HostThrottle.
func (r *FetchReceipt) MarkRateLimited() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		noteStatus(r.ctx, http.StatusTooManyRequests)
		familyLimited(r.ctx, r.reqHost)
		if r.th != nil && r.host != "" {
			r.th.heard(r.host)
			r.th.limitedBy(r.host, r.ticket, nil)
		}
	})
}

// Close settles an uncommitted receipt as inconclusive so HostThrottle probe
// waiters never deadlock. It is a no-op once ConfirmOK, MarkInconclusive, or
// MarkRateLimited has been called.
func (r *FetchReceipt) Close() {
	r.MarkInconclusive()
}

// onlyOK is fetch's success rule: a 200 and nothing else.
func onlyOK(code int) bool { return code == http.StatusOK }

// Exchange is one answered request: its success status, headers, body, and
// final URL (after any redirects followed by the Doer).
type Exchange struct {
	Status   int
	Header   http.Header
	Body     []byte
	FinalURL *url.URL
}

type keepHostProbeKey struct{}

// WithKeepHostProbe returns ctx marked so a successful HTTP reply does not
// clear a host's HostThrottle probe or cooldown state. Requests that answer
// locally without hitting the rate-limited upstream (such as MCP initialize
// handshakes) use it so the next real request remains the host's probe.
func WithKeepHostProbe(ctx context.Context) context.Context {
	return context.WithValue(ctx, keepHostProbeKey{}, true)
}

func keepHostProbe(ctx context.Context) bool {
	keep, _ := ctx.Value(keepHostProbeKey{}).(bool)
	return keep
}

type statusHookKey struct{}

// withStatusHook attaches a per-response HTTP status callback to ctx.
// fetchLoop calls it on HTTP 200 (after body read and any rateLimited check)
// and on HTTP 429 (including intermediate retries and rateLimited 200 bodies).
func withStatusHook(ctx context.Context, fn func(status int)) context.Context {
	if fn == nil {
		return ctx
	}
	if prev, _ := ctx.Value(statusHookKey{}).(func(int)); prev != nil {
		next := fn
		fn = func(status int) {
			prev(status)
			next(status)
		}
	}
	return context.WithValue(ctx, statusHookKey{}, fn)
}

func noteStatus(ctx context.Context, status int) {
	if fn, _ := ctx.Value(statusHookKey{}).(func(int)); fn != nil {
		fn(status)
	}
}

// fetchX is fetch with the success statuses ok accepts, returning the
// response's status and headers with its body plus an uncommitted FetchReceipt
// on success. When rateLimited is non-nil and returns true for an HTTP 200
// body, fetchLoop treats that reply as HTTP 429.
func fetchX(ctx context.Context, d egress.Doer, method, rawURL string, body []byte, header http.Header, accept string, limit int64, ok func(int) bool, rateLimited func([]byte) bool) (Exchange, *FetchReceipt, error) {
	if d == nil {
		return Exchange{}, nil, errors.New("sources: no http doer configured")
	}
	th, _ := ctx.Value(throttleKey{}).(*HostThrottle)
	var host string
	if u, err := url.Parse(rawURL); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	if th == nil || host == "" {
		return fetchLoop(ctx, d, method, rawURL, body, header, accept, limit, "", ok, rateLimited)
	}
	ticket, err := th.admit(ctx, host, method, rawURL)
	if err != nil {
		return Exchange{}, nil, err
	}
	settled := false
	defer func() {
		if !settled {
			th.inconclusive(host, ticket.probeWhy != "")
		}
	}()
	out, receipt, err := fetchLoop(ctx, d, method, rawURL, body, header, accept, limit, ticket.probeWhy, ok, rateLimited)
	if err == nil {
		receipt.th = th
		receipt.host = host
		receipt.ticket = ticket
		settled = true
		return out, receipt, nil
	}
	var rl *RateLimitedError
	if answeredHTTP(err) {
		th.heard(host)
	}
	switch {
	case errors.As(err, &rl) && !rl.noRequest:
		th.limitedBy(host, ticket, rl)
	default:
		th.inconclusive(host, ticket.probeWhy != "")
	}
	settled = true
	return out, nil, err
}

// Cloudflare's own statuses for an origin it could not get an answer from
// (developers.cloudflare.com, "Cloudflare 5xx errors"): 520 the origin
// returned an unknown error, 521 it is down, 522 the connection timed out,
// 523 it is unreachable, 524 it timed out answering. Its 525 and 526 are the
// origin's TLS and 530 its DNS or configuration, which another attempt does
// not change.
const (
	cfOriginError       = 520
	cfOriginTimeoutLast = 524
)

// retryableStatus is a response worth asking for again: rate limited, a
// gateway that failed in front of the origin (NVIDIA's listing POST returned
// 502 once on 2026-11-02 and 200 for the same body an hour later), or
// Cloudflare's word that the origin behind it failed (Micron's Workday POST
// returned 520 once on 2026-11-11 and read in the runs either side). A 500
// stays final: it may be the request, and retrying it would not change the
// answer.
func retryableStatus(code int) bool {
	if code >= cfOriginError && code <= cfOriginTimeoutLast {
		return true
	}
	switch code {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// canStretch reports whether a 429 that has used its short attempts may take
// one maxRetryWait wait. The per-request cap and every retry budget ctx carries
// must be able to pay; a context with no board budget cannot, so a caller that
// did not opt into a budget keeps the short schedule.
func canStretch(ctx context.Context, waited time.Duration) bool {
	if waited+maxRetryWait > maxRequestWait {
		return false
	}
	left, ok := RetryBudgetLeft(ctx)
	if !ok || left < maxRetryWait {
		return false
	}
	if run, ok := RunRetryBudgetLeft(ctx); ok && run < maxRetryWait {
		return false
	}
	return true
}

// fetchLoop is fetch's retry loop. probeWhy is non-empty for the one probe of a
// throttled host: a single attempt, whose 429 ends it with probeWhy as the
// reason. On success it returns an uncommitted FetchReceipt; status hooks and
// FamilyPace recovery are deferred until receipt.ConfirmOK is called.
func fetchLoop(ctx context.Context, d egress.Doer, method, rawURL string, body []byte, header http.Header, accept string, limit int64, probeWhy string, ok func(int) bool, rateLimited func([]byte) bool) (Exchange, *FetchReceipt, error) {
	verb := strings.ToLower(method)
	var waited time.Duration // spent waiting to retry this request
	stretched := false
	transportRetries := 0 // retries after a failure with no response (retryTransport)
	for attempt := 0; ; attempt++ {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
		if err != nil {
			return Exchange{}, nil, fmt.Errorf("sources: build request: %w", err)
		}
		for k, vs := range header {
			req.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		reqHost := strings.ToLower(req.URL.Hostname())
		if err := paceFamily(ctx, reqHost); err != nil {
			return Exchange{}, nil, fmt.Errorf("sources: %s %s: waiting for the %s family's turn: %w", verb, req.URL.Redacted(), RateFamily(reqHost), err)
		}
		resp, err := d.Do(ctx, req)
		if err != nil {
			if retryTransport(ctx, reqHost, method, probeWhy, transportRetries, &waited, err) {
				transportRetries++
				continue
			}
			noteTransportGiveUp(ctx, reqHost, transportRetries, err)
			return Exchange{}, nil, fmt.Errorf("sources: %s %s: %w", verb, req.URL.Redacted(), err)
		}
		if resp == nil || resp.Body == nil {
			return Exchange{}, nil, fmt.Errorf("sources: %s %s: empty response", verb, req.URL.Redacted())
		}
		code, hdr := resp.StatusCode, resp.Header
		if ok(code) {
			// readBody closes the body, so a retry starts from a fresh response.
			// A read cut short is the same transient class as a failed Do and
			// shares its one retry; a body over the cap is not transient.
			raw, err := readBody(resp.Body, req, limit)
			if err != nil {
				if retryTransport(ctx, reqHost, method, probeWhy, transportRetries, &waited, err) {
					transportRetries++
					continue
				}
				noteTransportGiveUp(ctx, reqHost, transportRetries, err)
				return Exchange{}, nil, err
			}
			if code != http.StatusOK || rateLimited == nil || !rateLimited(raw) {
				var finalURL *url.URL
				if resp.Request != nil && resp.Request.URL != nil {
					finalURL = resp.Request.URL
				}
				receipt := &FetchReceipt{
					ctx:       ctx,
					reqHost:   reqHost,
					path:      req.URL.Path,
					status:    code,
					keepProbe: keepHostProbe(ctx),
				}
				return Exchange{Status: code, Header: hdr, Body: raw, FinalURL: finalURL}, receipt, nil
			}
			code = http.StatusTooManyRequests
		} else {
			// Drain a little so the connection can be reused, then let it go.
			_, _ = io.CopyN(io.Discard, resp.Body, 64<<10)
			resp.Body.Close()
		}
		if code == http.StatusTooManyRequests {
			noteStatus(ctx, http.StatusTooManyRequests)
			familyLimited(ctx, reqHost)
		}
		if code == http.StatusNotFound {
			return Exchange{}, nil, fmt.Errorf("%w: %s", ErrBoardNotFound, req.URL.Redacted())
		}
		se := &egress.StatusError{Code: code, Method: method, Host: req.URL.Hostname()}
		if !retryableStatus(code) {
			return Exchange{}, nil, fmt.Errorf("sources: %s %s: %w", verb, req.URL.Redacted(), se)
		}
		// giveUp ends the retrying: a 429 as a *RateLimitedError, so the board is
		// told apart from one that is broken, a gateway status as the plain status.
		giveUp := func(why string) error {
			if code == http.StatusTooManyRequests {
				ra, hasRA := retryAfter(hdr, now())
				return &RateLimitedError{Host: se.Host, Method: method, Path: req.URL.Path, Attempts: attempt + 1, Why: why, Status: se, ra: ra, hasRA: hasRA}
			}
			return fmt.Errorf("sources: %s %s: %w (%s)", verb, req.URL.Redacted(), se, why)
		}
		if probeWhy != "" {
			if code == http.StatusTooManyRequests {
				return Exchange{}, nil, giveUp(probeWhy)
			}
			return Exchange{}, nil, giveUp("probe of a throttled host: one attempt, no retries")
		}
		// stretch is the one longer wait a 429 may take after its short attempts,
		// and only when the budgets can pay. It is decided before the host-limited
		// check so a host already known limited is still not waited on.
		stretch := false
		if attempt+1 >= maxAttempts {
			if !stretched && code == http.StatusTooManyRequests && canStretch(ctx, waited) {
				stretch = true
				stretched = true
			} else {
				return Exchange{}, nil, giveUp(fmt.Sprintf("gave up after %d attempts", attempt+1))
			}
		}
		// Another request has since found the host throttled: waiting on it for
		// this one would spend the budget the host's memory exists to save.
		if why, limited := hostLimitedWhy(ctx, se.Host); limited {
			return Exchange{}, nil, giveUp(why)
		}
		wait := backoff(attempt)
		ra, hasRA := retryAfter(hdr, now())
		switch {
		case hasRA && ra > maxRetryWait:
			return Exchange{}, nil, giveUp(fmt.Sprintf("asked to retry after %s, over the %s limit", ra.Round(time.Second), maxRetryWait))
		case stretch:
			wait = maxRetryWait
		case hasRA && ra > 0:
			wait = ra
		case hasRA && attempt == 0:
			// Retry-After: 0, or a date already past, means the server allows one
			// immediate retry. A later answer of the same is the backoff: five
			// immediate retries would hammer the host that just refused.
			wait = 0
		}
		if waited+wait > maxRequestWait {
			return Exchange{}, nil, giveUp(fmt.Sprintf("gave up after %d attempts: waiting %s more would pass the %s limit for one request", attempt+1, wait, maxRequestWait))
		}
		if ok, spent := spend(ctx, wait); !ok {
			return Exchange{}, nil, giveUp(fmt.Sprintf("gave up after %d attempts: the %s's retry budget is spent", attempt+1, spent))
		}
		waited += wait
		if err := sleep(ctx, wait); err != nil {
			return Exchange{}, nil, fmt.Errorf("sources: %s %s: waiting to retry %w: %w", verb, req.URL.Redacted(), se, err)
		}
	}
}

func readBody(rc io.ReadCloser, req *http.Request, limit int64) ([]byte, error) {
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, fmt.Errorf("sources: read %s: %w", req.URL.Redacted(), err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%w: over %d bytes from %s", ErrBodyTooLarge, limit, req.URL.Redacted())
	}
	return body, nil
}

// retryAfter reads a Retry-After header: delay-seconds or an HTTP date. ok is
// false when it is absent or malformed; a date in the past is a zero wait. A
// longer delay than maxRetryAfterRead, in either form, is read as that: a
// message can state the real duration of any plausible quota, while a run never
// waits that long (maxRetryWait, maxInRunCool) and the host's memory keeps at
// most maxStatedQuiet of it.
func retryAfter(h http.Header, now time.Time) (time.Duration, bool) {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n < 0 {
			return 0, false
		}
		if n > int64(maxRetryAfterRead/time.Second) { // also keeps the multiplication in range
			n = int64(maxRetryAfterRead / time.Second)
		}
		return time.Duration(n) * time.Second, true
	}
	t, err := http.ParseTime(v)
	if err != nil {
		return 0, false
	}
	if d := t.Sub(now); d > 0 {
		return min(d, maxRetryAfterRead), true
	}
	return 0, true
}
