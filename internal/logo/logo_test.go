package logo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

var (
	pngBytes = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	icoBytes = []byte{0, 0, 1, 0, 1, 0, 16, 16}
	jpgBytes = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10}
	html     = []byte("<!doctype html><title>Not found</title>")
	svg      = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
)

func TestSniff(t *testing.T) {
	for _, c := range []struct {
		name string
		b    []byte
		want string
	}{
		{"png", pngBytes, "png"},
		{"ico", icoBytes, "ico"},
		{"jpg", jpgBytes, "jpg"},
		{"svg is refused", svg, ""},
		{"html is refused", html, ""},
		{"empty", nil, ""},
		{"short png", pngBytes[:7], ""},
		{"ico with no images", []byte{0, 0, 1, 0, 0, 0}, ""},
		{"cursor, not icon", []byte{0, 0, 2, 0, 1, 0}, ""},
	} {
		got, ok := Sniff(c.b)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("%s: Sniff = %q, %v; want %q", c.name, got, ok, c.want)
		}
	}
}

func TestFetchFallsBackToFavicon(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://www.acme.com/apple-touch-icon.png": {Status: 404},
		"https://www.acme.com/favicon.ico":          {Status: 200, Body: icoBytes},
	})
	b, kind, err := Fetch(context.Background(), d, "www.acme.com", "")
	if err != nil || kind != "ico" || !bytes.Equal(b, icoBytes) {
		t.Fatalf("Fetch = %d bytes, %q, %v", len(b), kind, err)
	}
	if got := d.URLs(); len(got) != 2 || got[0] != "https://www.acme.com/apple-touch-icon.png" {
		t.Fatalf("requests %v", got)
	}
	for _, r := range d.Requests() {
		if r.Method != http.MethodGet {
			t.Fatalf("method %s", r.Method)
		}
	}
}

func TestFetchPrefersTouchIcon(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://www.acme.com/apple-touch-icon.png": {Status: 200, Body: pngBytes},
	})
	_, kind, err := Fetch(context.Background(), d, "www.acme.com", "")
	if err != nil || kind != "png" || len(d.URLs()) != 1 {
		t.Fatalf("kind %q err %v requests %v", kind, err, d.URLs())
	}
}

func TestFetchRefusesSoft404AndSVG(t *testing.T) {
	d := srctest.New(map[string]srctest.Reply{
		"https://www.acme.com/apple-touch-icon.png": {Status: 200, Body: html, Header: http.Header{"Content-Type": {"text/html"}}},
		"https://www.acme.com/favicon.ico":          {Status: 200, Body: svg, Header: http.Header{"Content-Type": {"image/svg+xml"}}},
	})
	_, _, err := Fetch(context.Background(), d, "www.acme.com", "")
	if !errors.Is(err, ErrNotImage) {
		t.Fatalf("err = %v, want ErrNotImage", err)
	}
	for _, want := range []string{"/apple-touch-icon.png", "/favicon.ico", "text/html", "image/svg+xml"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestFetchRefusesOversized(t *testing.T) {
	big := append(append([]byte{}, pngBytes...), make([]byte, MaxBytes)...)
	d := srctest.New(map[string]srctest.Reply{
		"https://www.acme.com/apple-touch-icon.png": {Status: 200, Body: big},
		"https://www.acme.com/favicon.ico":          {Status: 500},
	})
	_, _, err := Fetch(context.Background(), d, "www.acme.com", "")
	if err == nil || !strings.Contains(err.Error(), "larger than") || !strings.Contains(err.Error(), "status 500") {
		t.Fatalf("err = %v", err)
	}
}

// padded returns head followed by zero bytes, n bytes in all.
func padded(head []byte, n int) []byte {
	return append(append([]byte{}, head...), make([]byte, n-len(head))...)
}

func TestFetchBoundIsExact(t *testing.T) {
	// status.openai.com/favicon.ico is the one reachable OpenAI icon: an
	// image/x-icon of 285,478 bytes, which the old 256 KiB bound refused.
	for _, c := range []struct {
		name string
		body []byte
		kind string
		want bool
	}{
		{"openai-sized ico", padded(icoBytes, 285478), "ico", true},
		{"exactly MaxBytes", padded(icoBytes, MaxBytes), "ico", true},
		{"MaxBytes+1", padded(icoBytes, MaxBytes+1), "", false},
		{"far over", padded(icoBytes, 4*MaxBytes), "", false},
	} {
		d := srctest.New(map[string]srctest.Reply{
			"https://www.acme.com/apple-touch-icon.png": {Status: 200, Body: c.body},
		})
		b, kind, err := Fetch(context.Background(), d, "www.acme.com", "")
		if c.want {
			if err != nil || kind != c.kind || len(b) != len(c.body) {
				t.Errorf("%s: Fetch = %d bytes, %q, %v; want the whole %d-byte body", c.name, len(b), kind, err, len(c.body))
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("larger than %d bytes", MaxBytes)) || b != nil {
			t.Errorf("%s: Fetch = %d bytes, %q, %v; want refused whole, never cut", c.name, len(b), kind, err)
		}
	}
	if MaxBytes != 1<<20 {
		t.Errorf("MaxBytes = %d, want 1 MiB", MaxBytes)
	}
}

func TestFetchNamesTheRefusedHost(t *testing.T) {
	// The egress client refuses a redirect to a host not in allowed_hosts; the
	// error must reach the warning so the owner can fix the domain.
	d := doerFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New(`egress: host is not in the allowlist: "acme.com"`)
	})
	_, _, err := Fetch(context.Background(), d, "www.acme.com", "")
	if err == nil || !strings.Contains(err.Error(), `"acme.com"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestFetchRefusesBadDomainWithoutARequest(t *testing.T) {
	d := srctest.New(nil)
	for _, dom := range []string{"", "../etc", "acme.com/x", "Acme.com", "acme..com", ".acme.com", "acme.com.", "acme.com:8443", "a b.com"} {
		if _, _, err := Fetch(context.Background(), d, dom, ""); err == nil {
			t.Errorf("Fetch(%q) succeeded", dom)
		}
	}
	if n := len(d.URLs()); n != 0 {
		t.Fatalf("%d requests sent for bad domains", n)
	}
}

func TestFetchTimeoutStops(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	calls := 0
	d := doerFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	_, _, err := Fetch(ctx, d, "www.acme.com", "")
	if !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Fatalf("err %v after %d calls; want the deadline after one", err, calls)
	}
}

func TestRefreshCachesAndSkipsFresh(t *testing.T) {
	c := Cache{Dir: t.TempDir()}
	d := srctest.New(map[string]srctest.Reply{
		"https://www.acme.com/apple-touch-icon.png": {Status: 200, Body: pngBytes},
	})
	now := time.Now()
	res, err := c.Refresh(context.Background(), d, doms("www.acme.com", "www.acme.com", ""), now, false)
	if err != nil || res.Fetched != 1 || len(d.URLs()) != 1 {
		t.Fatalf("first refresh %+v, %v, requests %v", res, err, d.URLs())
	}
	p, ok := c.Path("www.acme.com")
	if !ok || filepath.Base(p) != "www.acme.com.png" {
		t.Fatalf("Path = %q, %v", p, ok)
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, pngBytes) {
		t.Fatalf("cached bytes differ")
	}
	res, err = c.Refresh(context.Background(), d, doms("www.acme.com"), now.Add(time.Hour), false)
	if err != nil || res.Fresh != 1 || res.Fetched != 0 || len(d.URLs()) != 1 {
		t.Fatalf("second refresh %+v, %v; a fresh icon must not be refetched", res, err)
	}
	res, err = c.Refresh(context.Background(), d, doms("www.acme.com"), now.Add(time.Hour), true)
	if err != nil || res.Fetched != 1 || len(d.URLs()) != 2 {
		t.Fatalf("forced refresh %+v, %v", res, err)
	}
}

func TestRefreshFailureWaitsAndKeepsTheOldIcon(t *testing.T) {
	c := Cache{Dir: t.TempDir()}
	ok := true
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		if ok && strings.HasSuffix(r.URL, ".png") {
			return srctest.Reply{Status: 200, Body: pngBytes}, true
		}
		return srctest.Reply{Status: 503}, true
	})
	now := time.Now()
	if res, err := c.Refresh(context.Background(), d, doms("www.acme.com"), now, false); err != nil || res.Fetched != 1 {
		t.Fatalf("seed %+v %v", res, err)
	}
	p, _ := c.Path("www.acme.com")
	old := now.Add(-RefreshAfter - time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	ok = false
	res, err := c.Refresh(context.Background(), d, doms("www.acme.com"), now, false)
	if err != nil || res.Failed != 1 || len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "status 503") {
		t.Fatalf("stale refetch %+v %v", res, err)
	}
	if got, _ := c.Path("www.acme.com"); got != p {
		t.Fatalf("a failed refetch dropped the cached icon")
	}
	n := len(d.URLs())
	res, _ = c.Refresh(context.Background(), d, doms("www.acme.com"), now.Add(RetryAfter-time.Hour), false)
	if res.Waiting != 1 || len(d.URLs()) != n {
		t.Fatalf("within RetryAfter: %+v, %d new requests", res, len(d.URLs())-n)
	}
	ok = true
	res, _ = c.Refresh(context.Background(), d, doms("www.acme.com"), now.Add(RetryAfter+time.Hour), false)
	if res.Fetched != 1 {
		t.Fatalf("after RetryAfter: %+v", res)
	}
	st, reset := c.load()
	if reset != "" || len(st.Failures) != 0 {
		t.Fatalf("a success must clear the failure: %+v %q", st, reset)
	}
}

func TestRefreshReplacesTheOtherKind(t *testing.T) {
	c := Cache{Dir: t.TempDir()}
	png := true
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		switch {
		case strings.HasSuffix(r.URL, ".png") && png:
			return srctest.Reply{Status: 200, Body: pngBytes}, true
		case strings.HasSuffix(r.URL, ".ico"):
			return srctest.Reply{Status: 200, Body: icoBytes}, true
		}
		return srctest.Reply{Status: 404}, true
	})
	now := time.Now()
	c.Refresh(context.Background(), d, doms("www.acme.com"), now, false)
	png = false
	c.Refresh(context.Background(), d, doms("www.acme.com"), now, true)
	p, ok := c.Path("www.acme.com")
	if !ok || filepath.Ext(p) != ".ico" {
		t.Fatalf("Path = %q", p)
	}
	if _, err := os.Stat(filepath.Join(c.Dir, "www.acme.com.png")); !os.IsNotExist(err) {
		t.Fatalf("the old png is still cached: %v", err)
	}
}

func TestRefreshCapsFetchesPerRun(t *testing.T) {
	c := Cache{Dir: t.TempDir()}
	d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		return srctest.Reply{Status: 200, Body: pngBytes}, true
	})
	var many []string
	for i := range MaxPerRun + 3 {
		many = append(many, fmt.Sprintf("www.c%03d.com", i))
	}
	res, err := c.Refresh(context.Background(), d, doms(many...), time.Now(), false)
	if err != nil || res.Fetched != MaxPerRun || res.Deferred != 3 || len(d.URLs()) != MaxPerRun {
		t.Fatalf("%+v %v, %d requests", res, err, len(d.URLs()))
	}
}

func TestRefreshStopsOnCancel(t *testing.T) {
	c := Cache{Dir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	d := doerFunc(func(r *http.Request) (*http.Response, error) {
		cancel()
		return nil, r.Context().Err()
	})
	res, err := c.Refresh(ctx, d, doms("www.a.com", "www.b.com", "www.c.com"), time.Now(), false)
	if !errors.Is(err, context.Canceled) || res.Deferred != 3 || res.Failed != 0 {
		t.Fatalf("%+v %v; a cancelled run is not a failure and records none", res, err)
	}
	if st, _ := c.load(); len(st.Failures) != 0 {
		t.Fatalf("cancel recorded failures %+v", st.Failures)
	}
}

func TestRefreshRefusesBadDomain(t *testing.T) {
	dir := t.TempDir()
	c := Cache{Dir: filepath.Join(dir, "logos")}
	d := srctest.New(nil)
	res, err := c.Refresh(context.Background(), d, doms("../escape"), time.Now(), false)
	if err != nil || res.Failed != 1 || len(d.URLs()) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, ok := c.Path("../escape"); ok {
		t.Fatal("Path answered for a bad domain")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "logos" {
			t.Fatalf("wrote %s outside the cache", e.Name())
		}
	}
}

func TestRefreshStartsAfreshFromACorruptState(t *testing.T) {
	c := Cache{Dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(c.Dir, stateFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := srctest.New(map[string]srctest.Reply{
		"https://www.acme.com/apple-touch-icon.png": {Status: 200, Body: pngBytes},
	})
	res, err := c.Refresh(context.Background(), d, doms("www.acme.com"), time.Now(), false)
	if err != nil || res.StateReset == "" || res.Fetched != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, reset := c.load(); reset != "" {
		t.Fatalf("state not rewritten: %s", reset)
	}
}

func TestPathIgnoresEmptyAndNonRegularFiles(t *testing.T) {
	c := Cache{Dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(c.Dir, "www.a.com.png"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(c.Dir, "www.b.com.png"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(c.Dir, "www.c.com.png")); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"www.a.com", "www.b.com", "www.c.com", "www.none.com"} {
		if p, ok := c.Path(d); ok {
			t.Errorf("Path(%q) = %q", d, p)
		}
	}
	if _, ok := (Cache{}).Path("www.a.com"); ok {
		t.Error("an unset cache answered")
	}
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(ctx context.Context, r *http.Request) (*http.Response, error) {
	return f(r.WithContext(ctx))
}

// BenchmarkRefresh50DomainsWithSlowAndHangingHosts measures Cache.Refresh across
// MaxPerRun (50) domains with a mix of fast hosts, slow hosts, and hanging hosts
// whose requests time out.
func BenchmarkRefresh50DomainsWithSlowAndHangingHosts(b *testing.B) {
	sources := make([]Source, MaxPerRun)
	for i := range MaxPerRun {
		sources[i] = Source{Domain: fmt.Sprintf("www.d%02d.example.com", i)}
	}
	d := doerFunc(func(r *http.Request) (*http.Response, error) {
		host := r.URL.Hostname()
		var delay time.Duration
		hanging := false
		switch host {
		case "www.d00.example.com", "www.d15.example.com", "www.d30.example.com":
			// Hanging host: each probe stalls until per-request timeout (25ms) or context cancel.
			delay = 25 * time.Millisecond
			hanging = true
		case "www.d05.example.com", "www.d10.example.com", "www.d20.example.com",
			"www.d25.example.com", "www.d35.example.com", "www.d40.example.com", "www.d45.example.com":
			delay = 15 * time.Millisecond
		default:
			delay = 2 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-timer.C:
		}
		if hanging {
			return nil, context.DeadlineExceeded
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"image/png"}},
			Body:       http.NoBody,
		}, nil
	})
	// Use a real PNG body via bytes.NewReader so Sniff succeeds.
	dWithBody := doerFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := d.Do(r.Context(), r)
		if err != nil {
			return nil, err
		}
		resp.Body = newBytesReadCloser(pngBytes)
		return resp, nil
	})

	b.ResetTimer()
	for b.Loop() {
		b.StopTimer()
		c := Cache{Dir: b.TempDir()}
		b.StartTimer()
		res, err := c.Refresh(context.Background(), dWithBody, sources, time.Now(), false)
		if err != nil {
			b.Fatalf("Refresh: %v", err)
		}
		if res.Fetched != 47 || res.Failed != 3 {
			b.Fatalf("got %+v, want Fetched=47 Failed=3", res)
		}
	}
}

type bytesReadCloser struct{ *bytes.Reader }

func (bytesReadCloser) Close() error { return nil }

func newBytesReadCloser(b []byte) bytesReadCloser {
	return bytesReadCloser{bytes.NewReader(b)}
}

func TestRefreshConcurrentBoundedAndSorted(t *testing.T) {
	c := Cache{Dir: t.TempDir()}
	var (
		active    atomic.Int64
		maxActive atomic.Int64
		seenMu    sync.Mutex
		seenHosts = map[string]bool{}
	)
	d := doerFunc(func(r *http.Request) (*http.Response, error) {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)

		host := r.URL.Hostname()
		seenMu.Lock()
		seenHosts[host] = true
		seenMu.Unlock()

		time.Sleep(15 * time.Millisecond)
		if strings.HasPrefix(host, "www.fail") {
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Header:     http.Header{},
				Body:       http.NoBody,
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"image/png"}},
			Body:       newBytesReadCloser(pngBytes),
		}, nil
	})

	sources := []Source{{Domain: "../bad"}}
	for i := range 16 {
		sources = append(sources, Source{Domain: fmt.Sprintf("www.ok%02d.example.com", i)})
	}
	for i := range 4 {
		sources = append(sources, Source{Domain: fmt.Sprintf("www.fail%02d.example.com", i)})
	}
	res, err := c.Refresh(context.Background(), d, sources, time.Now(), false)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if res.Fetched != 16 || res.Failed != 5 || res.Deferred != 0 {
		t.Fatalf("got %+v, want Fetched=16 Failed=5 Deferred=0", res)
	}
	if !slices.IsSorted(res.Errors) {
		t.Fatalf("Errors not sorted by domain: %v", res.Errors)
	}
	if peak := maxActive.Load(); peak <= 1 || peak > refreshWorkers {
		t.Fatalf("max concurrent fetches = %d, want in (1, %d]", peak, refreshWorkers)
	}
}

// A host that hangs holds only its own worker: the other domains are fetched
// while it hangs, and when its request fails (as egress's request timeout
// fails it) only that domain is recorded failed.
func TestRefreshHangingDomainDoesNotHoldOthers(t *testing.T) {
	c := Cache{Dir: t.TempDir()}
	var okDone atomic.Int64
	release := make(chan struct{})
	d := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "www.hang.example.com" {
			select {
			case <-release:
				return nil, errors.New("request timed out")
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		defer func() {
			if okDone.Add(1) == 3 {
				close(release)
			}
		}()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"image/png"}},
			Body:       newBytesReadCloser(pngBytes),
		}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := c.Refresh(ctx, d, doms(
		"www.hang.example.com",
		"www.ok1.example.com",
		"www.ok2.example.com",
		"www.ok3.example.com",
	), time.Now(), false)
	if err != nil {
		t.Fatalf("a hanging domain must not fail the whole Refresh: err=%v res=%+v", err, res)
	}
	if res.Fetched != 3 || res.Failed != 1 || res.Deferred != 0 {
		t.Fatalf("got %+v, want Fetched=3 Failed=1 Deferred=0", res)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "www.hang.example.com") {
		t.Fatalf("errors = %v, want the hanging domain's failure", res.Errors)
	}
	if st, _ := c.load(); len(st.Failures) != 1 {
		t.Fatalf("expected the hanging domain recorded in state.Failures, got %+v", st.Failures)
	}
}

// A fetch worker's panic is carried back and re-raised on Refresh's caller,
// where the run's recover can record it, instead of ending the process.
func TestRefreshWorkerPanicIsReraisedOnTheCaller(t *testing.T) {
	c := Cache{Dir: t.TempDir()}
	d := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "www.boom.example.com" {
			panic("fetch boom")
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"image/png"}},
			Body:       newBytesReadCloser(pngBytes),
		}, nil
	})
	var got any
	func() {
		defer func() { got = recover() }()
		_, _ = c.Refresh(context.Background(), d, doms("www.boom.example.com", "www.ok1.example.com", "www.ok2.example.com"), time.Now(), false)
	}()
	if got != "fetch boom" {
		t.Fatalf("recovered %v, want the worker's panic", got)
	}
}
