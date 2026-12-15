package srcutil

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/egress"
)

const (
	// MaxCredentialBytes bounds a single API credential value.
	MaxCredentialBytes = 128
	redactedToken      = "REDACTED"
)

// ErrRedirected is returned when a keyed API request was answered from another
// scheme, host, or path after a transport-followed redirect.
var ErrRedirected = errors.New("srcutil: the API answered from another address (a redirect was followed); the answer is refused")

// ErrBadCredential means a credential value contains whitespace, control
// characters, invalid UTF-8, or exceeds MaxCredentialBytes. The value is never
// echoed.
var ErrBadCredential = errors.New("malformed credential")

// CheckCredential trims and validates a credential value without ever echoing
// it in an error. Empty values return ("", nil) so callers can decide whether
// credentials are required or optional.
func CheckCredential(name, v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	switch {
	case len(v) > MaxCredentialBytes:
		return "", fmt.Errorf("%w: the %s is over %d bytes", ErrBadCredential, name, MaxCredentialBytes)
	case !utf8.ValidString(v):
		return "", fmt.Errorf("%w: the %s is not valid UTF-8", ErrBadCredential, name)
	case strings.IndexFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return "", fmt.Errorf("%w: the %s holds whitespace or a control character", ErrBadCredential, name)
	}
	return v, nil
}

// KeyDoerConfig configures a host/path-pinned keyed-API egress.Doer wrapper.
type KeyDoerConfig struct {
	// Inner is the underlying egress.Doer.
	Inner egress.Doer
	// Name labels the adapter in error messages (e.g. "adzuna", "himalayas").
	Name string
	// Host is the exact HTTPS host the credentials may be sent to.
	Host string
	// PathPrefix is the required URL path prefix the credentials may be sent to.
	PathPrefix string
	// Secrets are redacted from all returned errors and body read errors.
	Secrets Secrets
	// Before is called before cloning/signing each request (e.g. budget & pacing).
	Before func(ctx context.Context) error
	// Apply attaches credentials to the cloned request (query params or headers).
	// It may also reject requests that already carry credentials.
	Apply func(req *http.Request) error
	// RedirectErr overrides ErrRedirected when a redirect was followed.
	RedirectErr error
	// OnNon2xx is called for non-2xx responses after Location and Content-Location
	// headers have been stripped.
	OnNon2xx func(resp *http.Response)
}

// KeyDoer is an egress.Doer that pins keyed API calls to one HTTPS host and
// path prefix, strips redirect headers on non-2xx answers, refuses answers from
// redirected addresses, restores the keyless request on responses, and scrubs
// all secret forms from every returned error and response body read error.
type KeyDoer struct {
	cfg KeyDoerConfig
}

// NewKeyDoer constructs a KeyDoer from cfg.
func NewKeyDoer(cfg KeyDoerConfig) *KeyDoer {
	return &KeyDoer{cfg: cfg}
}

// Unwrap returns the underlying egress.Doer so decorators such as fetchX can
// inspect wrapped throttling state.
func (k *KeyDoer) Unwrap() egress.Doer { return k.cfg.Inner }

// Do executes req through Inner after enforcing host/path pinning and applying
// credentials to a clone of req.
func (k *KeyDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	name := k.cfg.Name
	if name == "" {
		name = "keydoer"
	}
	if k.cfg.Inner == nil {
		return nil, fmt.Errorf("%s: no http doer configured", name)
	}
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("%s: nil request", name)
	}
	u := req.URL
	if u.Scheme != "https" || u.Host != k.cfg.Host || u.User != nil || !strings.HasPrefix(u.Path, k.cfg.PathPrefix) {
		return nil, fmt.Errorf("%s: refusing to send credentials to %s", name, u.Redacted())
	}
	if k.cfg.Before != nil {
		if err := k.cfg.Before(ctx); err != nil {
			return nil, k.cfg.Secrets.Scrub(err)
		}
	}
	r := req.Clone(ctx)
	clonedURL := *u
	r.URL = &clonedURL
	// A redirect the transport follows would otherwise carry a keyed URL as
	// Referer; setting an explicit keyless Referer prevents leaking query keys.
	r.Header.Set("Referer", "https://"+k.cfg.Host+"/")
	if k.cfg.Apply != nil {
		if err := k.cfg.Apply(r); err != nil {
			return nil, k.cfg.Secrets.Scrub(err)
		}
	}
	resp, err := k.cfg.Inner.Do(ctx, r)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		return nil, k.cfg.Secrets.Scrub(err)
	}
	if resp == nil {
		return nil, nil
	}
	// Refuse answers from another scheme, host, or path (a transport-followed
	// redirect): no other host's body may stand in for the pinned API.
	if fin := resp.Request; fin != nil && fin.URL != nil &&
		(fin.URL.Scheme != "https" || fin.URL.Host != k.cfg.Host || fin.URL.Path != clonedURL.Path) {
		if resp.Body != nil {
			_, _ = io.CopyN(io.Discard, resp.Body, 64<<10)
			resp.Body.Close()
		}
		if k.cfg.RedirectErr != nil {
			return nil, k.cfg.RedirectErr
		}
		return nil, ErrRedirected
	}
	resp.Request = req // restore the keyless request
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if resp.Body != nil {
			resp.Body = &scrubBody{rc: resp.Body, sec: k.cfg.Secrets}
		}
		return resp, nil
	}
	resp.Header.Del("Location")
	resp.Header.Del("Content-Location")
	if k.cfg.OnNon2xx != nil {
		k.cfg.OnNon2xx(resp)
	}
	if resp.Body != nil {
		resp.Body = &scrubBody{rc: resp.Body, sec: k.cfg.Secrets}
	}
	return resp, nil
}

// scrubBody scrubs read/close errors of a response body.
type scrubBody struct {
	rc  io.ReadCloser
	sec Secrets
}

func (b *scrubBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if err != nil && err != io.EOF {
		err = b.sec.Scrub(err)
	}
	return n, err
}

func (b *scrubBody) Close() error { return b.sec.Scrub(b.rc.Close()) }

// Secrets holds all encoded forms of secret values (longest first) for
// redaction across error messages, URLs, and wrapped error chains.
type Secrets struct {
	forms []string
}

var pctRE = regexp.MustCompile(`%[0-9A-F]{2}`)

// NewSecrets builds a Secrets set containing raw, URL-escaped (upper and lower
// percent encoding), Go-quoted, and JSON-escaped forms of vals.
func NewSecrets(vals ...string) Secrets {
	set := map[string]bool{}
	var s Secrets
	for _, v := range vals {
		if v == "" {
			continue
		}
		q := strconv.Quote(v)
		js, _ := json.Marshal(v)
		for _, f := range []string{
			v,
			url.QueryEscape(v), url.PathEscape(v),
			pctRE.ReplaceAllStringFunc(url.QueryEscape(v), strings.ToLower),
			pctRE.ReplaceAllStringFunc(url.PathEscape(v), strings.ToLower),
			q[1 : len(q)-1], string(js[1 : len(js)-1]),
		} {
			if f != "" && !set[f] {
				set[f] = true
				s.forms = append(s.forms, f)
			}
		}
	}
	slices.SortFunc(s.forms, func(a, b string) int { return len(b) - len(a) })
	return s
}

// In reports whether str contains any form of any secret.
func (s Secrets) In(str string) bool {
	for _, f := range s.forms {
		if strings.Contains(str, f) {
			return true
		}
	}
	return false
}

// InURL reports whether str contains a secret form long enough (>= 4 bytes)
// to avoid false positives in stored URLs.
func (s Secrets) InURL(str string) bool {
	for _, f := range s.forms {
		if len(f) >= 4 && strings.Contains(str, f) {
			return true
		}
	}
	return false
}

// Clean replaces every form of every secret in str with REDACTED.
func (s Secrets) Clean(str string) string {
	for _, f := range s.forms {
		str = strings.ReplaceAll(str, f, redactedToken)
	}
	return str
}

// Scrub returns err with every form of the secrets replaced in its text while
// preserving *url.Error, Unwrap, errors.Is, and Timeout() semantics.
func (s Secrets) Scrub(err error) error {
	if err == nil || len(s.forms) == 0 || !s.In(err.Error()) {
		return err
	}
	if ue, ok := err.(*url.Error); ok {
		out := &url.Error{Op: s.Clean(ue.Op), URL: s.Clean(ue.URL), Err: s.Scrub(ue.Err)}
		if !s.In(out.Error()) {
			return out
		}
	}
	return &scrubbedError{msg: s.Clean(err.Error()), orig: err, sec: s}
}

type scrubbedError struct {
	msg  string
	orig error
	sec  Secrets
}

func (e *scrubbedError) Error() string { return e.msg }

func (e *scrubbedError) Unwrap() []error {
	var inner []error
	switch u := e.orig.(type) {
	case interface{ Unwrap() error }:
		if w := u.Unwrap(); w != nil {
			inner = []error{w}
		}
	case interface{ Unwrap() []error }:
		inner = u.Unwrap()
	}
	out := make([]error, 0, len(inner))
	for _, w := range inner {
		if w != nil {
			out = append(out, e.sec.Scrub(w))
		}
	}
	return out
}

// Is answers for the original chain: a sentinel comparison leaks nothing.
func (e *scrubbedError) Is(target error) bool { return errors.Is(e.orig, target) }

// Timeout answers for the original chain so timed-out requests remain transient.
func (e *scrubbedError) Timeout() bool { return scrubTimedOut(e.orig, 0) }

func scrubTimedOut(err error, depth int) bool {
	if err == nil || depth > 32 {
		return false
	}
	if t, ok := err.(interface{ Timeout() bool }); ok && t.Timeout() {
		return true
	}
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		return scrubTimedOut(u.Unwrap(), depth+1)
	case interface{ Unwrap() []error }:
		for _, c := range u.Unwrap() {
			if scrubTimedOut(c, depth+1) {
				return true
			}
		}
	}
	return false
}
