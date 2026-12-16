package srcutil

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/bharathvbcr/Vani/internal/egress"
)

// GetBodyTracked is GetBody wrapped in a fresh per-request Tracker so callers
// receive the final response URL (after any redirects followed by the Doer)
// alongside the body and error. Because each call allocates its own Tracker,
// GetBodyTracked is safe for concurrent use by DetailStep workers.
func GetBodyTracked(ctx context.Context, d egress.Doer, rawURL string) ([]byte, *url.URL, error) {
	return GetBodyLimitTracked(ctx, d, rawURL, "text/html,application/xhtml+xml", maxBody)
}

// GetBodyLimitTracked is GetBodyLimit wrapped in a fresh per-request Tracker
// so callers receive the final response URL alongside the body and error. Even
// when the final response fails (such as an HTTP 404 after an off-host
// redirect), final reflects the URL that answered.
func GetBodyLimitTracked(ctx context.Context, d egress.Doer, rawURL, accept string, limit int64) ([]byte, *url.URL, error) {
	if d == nil {
		return nil, nil, errors.New("sources: no http doer configured")
	}
	tr := NewTracker(d)
	body, err := GetBodyLimit(ctx, tr, rawURL, accept, limit)
	return body, tr.Final(), err
}

// DetailRedirect configures ClassifyDetailRedirect for a two-stage adapter's
// detail fetch.
type DetailRedirect struct {
	// Host is the expected hostname of the detail page (compared
	// case-insensitively).
	Host string
	// IsExpectedJob reports whether final is the requested posting's own
	// same-host URL.
	IsExpectedJob func(*url.URL) bool
	// IsAnyJob reports whether final is any posting's detail URL on Host,
	// used to classify cross-job redirects as a BadRow rather than a
	// board-wide failure.
	IsAnyJob func(*url.URL) bool
	// IsGone reports whether final is a same-host destination indicating
	// that the posting closed (such as a search, listing, or home page).
	IsGone func(*url.URL) bool
	// GoneErr is returned when the request returns same-host ErrBoardNotFound
	// or lands on a path matched by IsGone.
	GoneErr error
	// ShapeErr is wrapped for off-host, non-HTTPS, non-default-port,
	// cross-job, or unexpected-path redirects.
	ShapeErr error
}

// ClassifyDetailRedirect classifies the outcome of a tracked detail fetch
// given its final URL and fetch error:
//   - Context errors and ErrRateLimited are returned unchanged.
//   - Off-host, non-HTTPS, or non-default-port destinations return unmarked
//     cfg.ShapeErr, even when fetchErr is ErrBoardNotFound (HTTP 404).
//   - Same-host ErrBoardNotFound or a 200 landing on cfg.IsGone returns
//     cfg.GoneErr.
//   - Other non-404 fetch errors (unfollowed 3xx, 5xx, oversized body,
//     transport errors) are returned unchanged.
//   - A 200 landing on cfg.IsExpectedJob returns nil.
//   - A 200 landing on cfg.IsAnyJob (a different job on the same host)
//     returns MarkBadRow wrapping cfg.ShapeErr.
//   - Any other same-host 200 destination returns unmarked cfg.ShapeErr.
func ClassifyDetailRedirect(final *url.URL, fetchErr error, cfg DetailRedirect) error {
	if fetchErr != nil {
		if errors.Is(fetchErr, context.Canceled) || errors.Is(fetchErr, context.DeadlineExceeded) || errors.Is(fetchErr, ErrRateLimited) {
			return fetchErr
		}
		if final != nil && !sameHTTPSHost(final, cfg.Host) {
			return redirectShapeErr(cfg.ShapeErr, final)
		}
		if errors.Is(fetchErr, ErrBoardNotFound) {
			return cfg.GoneErr
		}
		return fetchErr
	}
	if final == nil {
		return nil
	}
	if !sameHTTPSHost(final, cfg.Host) {
		return redirectShapeErr(cfg.ShapeErr, final)
	}
	if cfg.IsGone != nil && cfg.IsGone(final) {
		return cfg.GoneErr
	}
	if cfg.IsExpectedJob != nil && cfg.IsExpectedJob(final) {
		return nil
	}
	if cfg.IsAnyJob != nil && cfg.IsAnyJob(final) {
		return MarkBadRow(redirectShapeErr(cfg.ShapeErr, final))
	}
	return redirectShapeErr(cfg.ShapeErr, final)
}

// CheckListingRedirect guards a tracked listing or search fetch against
// off-host, non-HTTPS, non-default-port, or unexpected-path redirects.
// Context errors, ErrRateLimited, and same-host fetch errors (such as
// ErrBoardNotFound on a missing board) are preserved unchanged.
func CheckListingRedirect(final *url.URL, fetchErr error, host string, allowPath func(*url.URL) bool, shapeErr error) error {
	if fetchErr != nil {
		if errors.Is(fetchErr, context.Canceled) || errors.Is(fetchErr, context.DeadlineExceeded) || errors.Is(fetchErr, ErrRateLimited) {
			return fetchErr
		}
		if final != nil && !sameHTTPSHost(final, host) {
			return redirectShapeErr(shapeErr, final)
		}
		return fetchErr
	}
	if final == nil {
		return nil
	}
	if !sameHTTPSHost(final, host) {
		return redirectShapeErr(shapeErr, final)
	}
	if allowPath != nil && !allowPath(final) {
		return redirectShapeErr(shapeErr, final)
	}
	return nil
}

// sameHTTPSHost reports whether u is an https URL on host with no userinfo
// and no non-default port.
func sameHTTPSHost(u *url.URL, host string) bool {
	if u == nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	return host != "" && strings.EqualFold(u.Hostname(), host)
}

func redirectShapeErr(shapeErr error, final *url.URL) error {
	if shapeErr == nil {
		shapeErr = errors.New("sources: unexpected redirect")
	}
	dest := ""
	if final != nil {
		dest = fmt.Sprintf("%s://%s%s", final.Scheme, final.Host, final.EscapedPath())
	}
	return fmt.Errorf("%w: redirected to %s", shapeErr, dest)
}
