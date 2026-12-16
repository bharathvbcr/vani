// Package logo fetches and caches the icon of each company whose watchlist
// board names its website host (sources.Board.Domain), so the Jobs list can
// show it in place of the company's monogram.
//
// The icon is asked for at fixed, well-known paths on that host, after the
// board's owner-set icon URL (sources.Board.Icon) when there is one. The
// site's HTML is never fetched and no link from it is followed, and a reply is
// kept only if its bytes are a PNG, ICO or JPEG image: an SVG (which can carry
// script) or an HTML "not found" page served with status 200 is refused.
package logo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/egress"
)

// Paths are asked for in order; the first image wins. apple-touch-icon is
// usually 180px, favicon.ico usually 16-48px; some sites serve only
// favicon.png.
var Paths = []string{"/apple-touch-icon.png", "/favicon.ico", "/favicon.png"}

// Source is one domain whose icon is cached, with the owner-set icon URL
// asked for before Paths ("" when there is none).
type Source struct {
	Domain string
	Icon   string
}

const (
	// MaxBytes bounds an icon; a larger reply is refused, never truncated.
	// 1 MiB, because some sites serve only a large multi-size favicon.ico
	// (status.openai.com's is 285,478 bytes). The egress client that carries
	// the request is capped at MaxBytes+1 (cmd/vani logoEgressConfig) so this
	// package is what reports an overrun, and the Jobs list decodes the file
	// by its extension with no size assumption of its own.
	MaxBytes = 1 << 20
	// RefreshAfter is how long a cached icon is kept before it is fetched again.
	RefreshAfter = 30 * 24 * time.Hour
	// RetryAfter is how long a domain whose fetch failed waits for another try.
	RetryAfter = 7 * 24 * time.Hour
	// MaxPerRun bounds the domains one Refresh fetches; the rest wait for the
	// next run and are counted in Result.Deferred.
	MaxPerRun = 50
	// refreshWorkers bounds concurrent domain fetches in Cache.Refresh.
	refreshWorkers = 8

	stateFile    = "state.json"
	stateVersion = 1
	maxStateSize = 1 << 20
	maxErrorLen  = 300
)

// exts are the cached file extensions, one per image kind Sniff accepts.
var exts = []string{"png", "ico", "jpg"}

// ErrNotImage is returned for a reply whose bytes are not an accepted image.
var ErrNotImage = errors.New("logo: not a PNG, ICO or JPEG image")

// Sniff names the image kind of b by its leading bytes: "png", "ico" or "jpg".
func Sniff(b []byte) (string, bool) {
	switch {
	case len(b) >= 8 && string(b[:8]) == "\x89PNG\r\n\x1a\n":
		return "png", true
	// ICONDIR: reserved 0, type 1 (icon), then at least one image.
	case len(b) >= 6 && b[0] == 0 && b[1] == 0 && b[2] == 1 && b[3] == 0 && (b[4] != 0 || b[5] != 0):
		return "ico", true
	case len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return "jpg", true
	}
	return "", false
}

// validDomain is the check that keeps a domain safe as a URL host and a file
// name: lower-case letters, digits, '-' and '.', no empty label. The config
// (config.ValidBoard) has already refused anything that is not a host name;
// this is the cache's own guard, not a second definition of one.
func validDomain(d string) bool {
	if d == "" || len(d) > 253 || strings.HasPrefix(d, ".") || strings.HasSuffix(d, ".") || strings.Contains(d, "..") {
		return false
	}
	for _, r := range d {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

// Fetch asks for icon (when not "") and then https://domain plus each of Paths
// in turn, and returns the first reply that is an accepted image, with its
// kind. The error names every URL that failed and why, including a host the
// egress policy refused. icon is not checked here beyond being https: the
// config (config.IconHost) has, and egress allows only listed hosts.
func Fetch(ctx context.Context, d egress.Doer, domain, icon string) ([]byte, string, error) {
	if !validDomain(domain) {
		return nil, "", fmt.Errorf("logo: domain %q is not a host name", domain)
	}
	type try struct{ label, url string }
	var tries []try
	if icon != "" {
		if !strings.HasPrefix(icon, "https://") {
			return nil, "", fmt.Errorf("logo: icon %q is not an https URL", oneLine(icon, 120))
		}
		tries = append(tries, try{"icon " + oneLine(icon, 120), icon})
	}
	for _, p := range Paths {
		tries = append(tries, try{p, "https://" + domain + p})
	}
	var errs []error
	for _, t := range tries {
		b, kind, err := fetchOne(ctx, d, t.url)
		if err == nil {
			return b, kind, nil
		}
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		errs = append(errs, fmt.Errorf("%s: %w", t.label, err))
	}
	return nil, "", errors.Join(errs...)
}

func fetchOne(ctx context.Context, d egress.Doer, url string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "image/png,image/x-icon,image/jpeg;q=0.9,*/*;q=0.1")
	resp, err := d.Do(ctx, req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(b) > MaxBytes {
		return nil, "", fmt.Errorf("larger than %d bytes", MaxBytes)
	}
	kind, ok := Sniff(b)
	if !ok {
		return nil, "", fmt.Errorf("%w (Content-Type %q)", ErrNotImage, oneLine(resp.Header.Get("Content-Type"), 80))
	}
	return b, kind, nil
}

// Cache is the icon directory: <Dir>/<domain>.<png|ico|jpg>, plus state.json,
// which remembers failed fetches so a broken domain is not asked every run.
type Cache struct {
	Dir string
}

// Path returns the cached icon of domain, if there is one.
func (c Cache) Path(domain string) (string, bool) {
	p, _, ok := c.file(domain)
	return p, ok
}

// file returns the cached icon of domain and its modification time.
func (c Cache) file(domain string) (string, time.Time, bool) {
	if c.Dir == "" || !validDomain(domain) {
		return "", time.Time{}, false
	}
	for _, ext := range exts {
		p := filepath.Join(c.Dir, domain+"."+ext)
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			return p, fi.ModTime(), true
		}
	}
	return "", time.Time{}, false
}

// Failure is one domain's last failed fetch.
type Failure struct {
	At    time.Time `json:"at"`
	Error string    `json:"error"`
	// Icon is the owner-set icon URL the fetch asked for; a different one
	// now is tried at once, without waiting RetryAfter.
	Icon string `json:"icon,omitempty"`
}

type state struct {
	Version  int                `json:"version"`
	Failures map[string]Failure `json:"failures"`
	// Icons is the owner-set icon URL each cached icon was fetched under (a
	// domain fetched with none is absent). An icon cached under another URL
	// is refetched at once, however fresh.
	Icons map[string]string `json:"icons,omitempty"`
}

// Result says what one Refresh did. Every domain asked about is counted in
// exactly one of Fetched, Fresh, Waiting, Failed and Deferred.
type Result struct {
	Fetched int `json:"fetched"`
	// Fresh had a cached icon younger than RefreshAfter.
	Fresh int `json:"fresh"`
	// Waiting failed within RetryAfter and was not asked again.
	Waiting int `json:"waiting"`
	Failed  int `json:"failed"`
	// Deferred were over MaxPerRun and wait for the next run.
	Deferred int `json:"deferred"`
	// Errors names each failed domain and why, sorted by domain.
	Errors []string `json:"errors,omitempty"`
	// StateReset is why state.json could not be read and was started afresh
	// (failures are then retried at once). Empty when it was read.
	StateReset string `json:"state_reset,omitempty"`
}

// Refresh fetches the icon of every domain that has none, or one older than
// RefreshAfter, skipping domains that failed within RetryAfter; force asks
// every domain regardless. A domain whose icon URL changed since its last
// fetch, cached or failed, is asked at once. A failed refetch keeps the icon
// already cached. It stops at MaxPerRun fetches and when ctx ends (returning
// ctx's error with the counts so far). Distinct domains are fetched with
// bounded concurrency while URL probes within each domain remain sequential; a
// domain listed twice is asked once, with the first icon URL that is set
// (config.Validate refuses two different ones).
func (c Cache) Refresh(ctx context.Context, d egress.Doer, sources []Source, now time.Time, force bool) (Result, error) {
	var res Result
	if c.Dir == "" {
		return res, errors.New("logo: cache directory is not set")
	}
	st, reset := c.load()
	res.StateReset = reset
	icon := map[string]string{}
	var uniq []string
	for _, s := range sources {
		prev, seen := icon[s.Domain]
		if !seen {
			uniq = append(uniq, s.Domain)
		}
		if prev == "" {
			icon[s.Domain] = s.Icon
		}
	}
	slices.Sort(uniq)

	type domainWork struct {
		domain string
		icon   string
	}
	var (
		errs []string
		todo []domainWork
		stop error
	)
	for _, dom := range uniq {
		if dom == "" {
			continue
		}
		want := icon[dom]
		if !validDomain(dom) {
			res.Failed++
			errs = append(errs, fmt.Sprintf("%s: not a host name", dom))
			continue
		}
		_, mod, cached := c.file(dom)
		if !force {
			if cached && now.Sub(mod) < RefreshAfter && st.Icons[dom] == want {
				res.Fresh++
				continue
			}
			if f, ok := st.Failures[dom]; ok && now.Sub(f.At) < RetryAfter && f.Icon == want {
				res.Waiting++
				continue
			}
		}
		if len(todo) >= MaxPerRun {
			res.Deferred++
			continue
		}
		todo = append(todo, domainWork{domain: dom, icon: want})
	}

	if len(todo) > 0 {
		if err := ctx.Err(); err != nil {
			stop = err
			res.Deferred += len(todo)
		} else {
			type outcomeStatus uint8
			const (
				outcomeDeferred outcomeStatus = iota
				outcomeFetched
				outcomeFailed
			)
			type domainOutcome struct {
				status outcomeStatus
				err    error
			}
			outcomes := make([]domainOutcome, len(todo))
			workers := min(refreshWorkers, len(todo))
			var next atomic.Int64
			var wg sync.WaitGroup
			// A worker's panic is a bug, not a failed domain: the first is
			// carried back and re-raised on the caller's goroutine, where the
			// run's own recover can record it, and the other workers stop
			// taking domains.
			var (
				panicked  atomic.Bool
				panicOnce sync.Once
				panicVal  any
			)
			for range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() {
						if p := recover(); p != nil {
							panicOnce.Do(func() { panicVal = p })
							panicked.Store(true)
						}
					}()
					for {
						if ctx.Err() != nil || panicked.Load() {
							return
						}
						idx := int(next.Add(1) - 1)
						if idx >= len(todo) {
							return
						}
						w := todo[idx]
						b, kind, err := Fetch(ctx, d, w.domain, w.icon)
						if err == nil {
							err = c.store(w.domain, kind, b)
						}
						if err != nil {
							if ctx.Err() != nil {
								outcomes[idx] = domainOutcome{status: outcomeDeferred, err: ctx.Err()}
								return
							}
							outcomes[idx] = domainOutcome{status: outcomeFailed, err: err}
							continue
						}
						outcomes[idx] = domainOutcome{status: outcomeFetched}
					}
				}()
			}
			wg.Wait()
			if panicked.Load() {
				panic(panicVal)
			}

			for i, w := range todo {
				o := outcomes[i]
				switch o.status {
				case outcomeDeferred:
					res.Deferred++
					if stop == nil {
						if o.err != nil {
							stop = o.err
						} else {
							stop = ctx.Err()
						}
					}
				case outcomeFailed:
					res.Failed++
					msg := oneLine(o.err.Error(), maxErrorLen)
					errs = append(errs, w.domain+": "+msg)
					st.Failures[w.domain] = Failure{At: now, Error: msg, Icon: w.icon}
				case outcomeFetched:
					res.Fetched++
					delete(st.Failures, w.domain)
					if w.icon == "" {
						delete(st.Icons, w.domain)
					} else {
						st.Icons[w.domain] = w.icon
					}
				}
			}
		}
	}

	slices.Sort(errs)
	res.Errors = errs
	if err := c.save(st); err != nil {
		return res, errors.Join(stop, err)
	}
	return res, stop
}

// store writes the icon and removes any cached icon of another kind.
func (c Cache) store(domain, kind string, b []byte) error {
	if err := atomicfile.Write(filepath.Join(c.Dir, domain+"."+kind), b); err != nil {
		return err
	}
	for _, ext := range exts {
		if ext == kind {
			continue
		}
		if err := os.Remove(filepath.Join(c.Dir, domain+"."+ext)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// load reads state.json. A missing file is an empty state; an unreadable one
// is started afresh and the reason returned, never a failed refresh.
func (c Cache) load() (state, string) {
	empty := state{Version: stateVersion, Failures: map[string]Failure{}, Icons: map[string]string{}}
	f, err := atomicfile.Open(filepath.Join(c.Dir, stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return empty, ""
	}
	if err != nil {
		return empty, oneLine(err.Error(), maxErrorLen)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxStateSize+1))
	switch {
	case err != nil:
		return empty, oneLine(err.Error(), maxErrorLen)
	case len(raw) > maxStateSize:
		return empty, fmt.Sprintf("larger than %d bytes", maxStateSize)
	}
	var st state
	if err := json.Unmarshal(raw, &st); err != nil {
		return empty, oneLine(err.Error(), maxErrorLen)
	}
	if st.Version != stateVersion {
		return empty, fmt.Sprintf("version %d, want %d", st.Version, stateVersion)
	}
	if st.Failures == nil {
		st.Failures = map[string]Failure{}
	}
	if st.Icons == nil {
		st.Icons = map[string]string{}
	}
	return st, ""
}

func (c Cache) save(st state) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(c.Dir, stateFile), raw)
}

// oneLine collapses s to one line of at most n bytes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "")
	}
	return s
}
