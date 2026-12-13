package page

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

// MaxURLLen bounds any URL accepted by ValidateHTTPSURL and FetchWithRedirects.
const MaxURLLen = 2048

var (
	// ErrInvalidURL is returned when an initial or redirect-hop URL fails HTTPS,
	// host, port, userinfo, length, or encoding validation.
	ErrInvalidURL = errors.New("page: invalid https URL")
	// ErrRobotsDisallowed is returned when robots.txt disallows an initial or
	// redirect-hop path.
	ErrRobotsDisallowed = errors.New("page: path disallowed by robots.txt")

	bareHostRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
)

// ValidateHTTPSURL parses and normalizes raw, requiring a clean https URL with
// a bare hostname of at least two labels, no userinfo, no explicit port, no IP
// literal, valid UTF-8, no control characters, and length <= MaxURLLen.
func ValidateHTTPSURL(raw string) (*url.URL, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, "", fmt.Errorf("%w: empty URL", ErrInvalidURL)
	}
	if len(raw) > MaxURLLen {
		return nil, "", fmt.Errorf("%w: exceeds %d bytes", ErrInvalidURL, MaxURLLen)
	}
	if !utf8.ValidString(raw) || strings.ContainsFunc(raw, unicode.IsControl) {
		return nil, "", fmt.Errorf("%w: contains invalid UTF-8 or control characters", ErrInvalidURL)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidURL, err)
	}
	if !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" {
		return nil, "", fmt.Errorf("%w: only https URLs are allowed", ErrInvalidURL)
	}
	if u.User != nil {
		return nil, "", fmt.Errorf("%w: userinfo is not allowed", ErrInvalidURL)
	}
	if u.Port() != "" {
		return nil, "", fmt.Errorf("%w: explicit port is not allowed", ErrInvalidURL)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || len(host) > 253 {
		return nil, "", fmt.Errorf("%w: missing or oversized host", ErrInvalidURL)
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return nil, "", fmt.Errorf("%w: IP literals are not allowed", ErrInvalidURL)
	}
	if !bareHostRE.MatchString(host) {
		return nil, "", fmt.Errorf("%w: host %q must be a bare hostname with at least two labels", ErrInvalidURL, host)
	}
	u.Scheme = "https"
	u.Host = host
	u.Fragment = ""
	u.RawFragment = ""
	return u, u.String(), nil
}

// RequestPath returns the robots.txt-matchable path and query for u.
func RequestPath(u *url.URL) string {
	if u == nil {
		return "/"
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if u.RawQuery != "" {
		return p + "?" + u.RawQuery
	}
	return p
}

// FetchOptions configures FetchWithRedirects.
type FetchOptions struct {
	// Accept sets the Accept header when non-empty.
	Accept string
	// Timeout bounds each HTTP attempt (connection through body read).
	Timeout time.Duration
	// MaxBodyBytes bounds each response body.
	MaxBodyBytes int64
	// MaxRedirects bounds the redirect chain. Zero defaults to
	// egress.DefaultMaxRedirects (5); values above it are capped at it.
	MaxRedirects int
	// AcceptStatus reports whether a non-redirect status code is accepted as
	// the final response. Nil defaults to 2xx (200..299).
	AcceptStatus func(int) bool
	// ValidateHop runs additional caller-specific validation (such as same-host
	// enforcement) on the initial URL and every redirect target before fetching.
	ValidateHop func(*url.URL) error
	// SkipInitialRobots skips the robots.txt check for the initial URL when the
	// caller has already checked it. Every redirect hop still checks robots.txt.
	SkipInitialRobots bool
	// InitialPolicyHost and InitialPolicy, when set, supply an already-fetched
	// RobotsPolicy for InitialPolicyHost so same-host redirect hops can reuse it
	// without an extra network round-trip when ctx carries no RobotsCache.
	InitialPolicyHost string
	InitialPolicy     *RobotsPolicy
}

// FetchResult is the final response returned by FetchWithRedirects.
type FetchResult struct {
	Status   int
	Header   http.Header
	Body     []byte
	FinalURL *url.URL
}

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

// FetchWithRedirects performs a GET for rawURL through d via srcutil.GetExchange,
// stepping through 3xx responses up to MaxRedirects hops (capped at
// egress.DefaultMaxRedirects). Before each hop, it validates the target URL,
// runs opts.ValidateHop (if any), checks HostThrottle, and enforces robots.txt
// via FetchRobotsPolicy. HTTP 429 retries and HostThrottle cooldowns are
// attributed to each hop's own host by srcutil.GetExchange.
func FetchWithRedirects(ctx context.Context, d egress.Doer, rawURL string, opts FetchOptions) (FetchResult, error) {
	if ctx == nil {
		return FetchResult{}, errors.New("page: nil context")
	}
	if err := ctx.Err(); err != nil {
		return FetchResult{}, err
	}
	if d == nil {
		return FetchResult{}, errors.New("sources: no http doer configured")
	}

	curURL, curStr, err := ValidateHTTPSURL(rawURL)
	if err != nil {
		return FetchResult{}, err
	}
	if opts.ValidateHop != nil {
		if err := opts.ValidateHop(curURL); err != nil {
			return FetchResult{}, err
		}
	}

	maxRedirects := opts.MaxRedirects
	if maxRedirects <= 0 || maxRedirects > egress.DefaultMaxRedirects {
		maxRedirects = egress.DefaultMaxRedirects
	}
	acceptFinal := opts.AcceptStatus
	if acceptFinal == nil {
		acceptFinal = func(code int) bool { return code >= 200 && code < 300 }
	}
	acceptHop := func(code int) bool {
		return isRedirectStatus(code) || acceptFinal(code)
	}

	policyHost := strings.ToLower(opts.InitialPolicyHost)
	checkHopRobots := func(target *url.URL) error {
		host := strings.ToLower(target.Hostname())
		reqPath := RequestPath(target)
		if opts.InitialPolicy != nil && host == policyHost {
			if err := srcutil.AdmitHost(ctx, host, http.MethodGet, target.String()); err != nil {
				return err
			}
			if !opts.InitialPolicy.Allowed(reqPath) {
				return fmt.Errorf("%w: %s disallows %s", ErrRobotsDisallowed, host, reqPath)
			}
			return nil
		}
		pol, err := FetchRobotsPolicy(ctx, d, host, opts.Timeout)
		if err != nil {
			return err
		}
		if !pol.Allowed(reqPath) {
			return fmt.Errorf("%w: %s disallows %s", ErrRobotsDisallowed, host, reqPath)
		}
		return nil
	}

	if !opts.SkipInitialRobots {
		if err := checkHopRobots(curURL); err != nil {
			return FetchResult{}, err
		}
	}

	hdr := http.Header{"User-Agent": {UserAgent}}
	noRedirCtx := egress.WithNoRedirects(ctx)

	for hops := 0; ; hops++ {
		if err := ctx.Err(); err != nil {
			return FetchResult{}, err
		}

		fetchCtx, cancelFetch := context.WithCancel(noRedirCtx)
		td := &attemptTimeoutDoer{next: d, timeout: opts.Timeout, onTimeout: cancelFetch}
		x, err := srcutil.GetExchange(fetchCtx, td, curStr, hdr, opts.Accept, opts.MaxBodyBytes, acceptHop)
		cancelFetch()
		if err != nil {
			if ctx.Err() != nil {
				return FetchResult{}, ctx.Err()
			}
			return FetchResult{}, err
		}

		if isRedirectStatus(x.Status) {
			loc := strings.TrimSpace(x.Header.Get("Location"))
			if loc == "" {
				return FetchResult{}, fmt.Errorf("%w: redirect HTTP %d missing Location header", ErrInvalidURL, x.Status)
			}
			if hops >= maxRedirects {
				return FetchResult{}, fmt.Errorf("%w: more than %d", egress.ErrTooManyRedirects, maxRedirects)
			}
			if len(loc) > MaxURLLen || !utf8.ValidString(loc) || strings.ContainsFunc(loc, unicode.IsControl) {
				return FetchResult{}, fmt.Errorf("%w: invalid redirect Location", ErrInvalidURL)
			}
			ref, err := url.Parse(loc)
			if err != nil {
				return FetchResult{}, fmt.Errorf("%w: invalid redirect Location: %v", ErrInvalidURL, err)
			}
			resolved := curURL.ResolveReference(ref)
			nextURL, nextStr, err := ValidateHTTPSURL(resolved.String())
			if err != nil {
				return FetchResult{}, err
			}
			if opts.ValidateHop != nil {
				if err := opts.ValidateHop(nextURL); err != nil {
					return FetchResult{}, err
				}
			}
			if err := checkHopRobots(nextURL); err != nil {
				return FetchResult{}, err
			}
			curURL, curStr = nextURL, nextStr
			continue
		}

		finalURL := curURL
		if x.FinalURL != nil {
			if !strings.EqualFold(x.FinalURL.Scheme, "https") {
				return FetchResult{}, fmt.Errorf("%w: redirected to non-https scheme %q", ErrInvalidURL, x.FinalURL.Scheme)
			}
			if opts.ValidateHop != nil {
				if err := opts.ValidateHop(x.FinalURL); err != nil {
					return FetchResult{}, err
				}
			}
			finalURL = x.FinalURL
		}

		return FetchResult{
			Status:   x.Status,
			Header:   x.Header,
			Body:     x.Body,
			FinalURL: finalURL,
		}, nil
	}
}
