package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/logo"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

var testPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")

func cacheIcon(t *testing.T, stateDir, file string) string {
	t.Helper()
	p := filepath.Join(stateDir, "logos", file)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, testPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLogoIndex(t *testing.T) {
	stateDir := t.TempDir()
	cfg := config.Config{Watchlist: []sources.Board{
		{ATS: posting.Greenhouse, Token: "Acme", Company: "Acme", Domain: "www.acme.com"},
		{ATS: posting.Workday, Token: "globex/Ext", Company: "Globex", Domain: "www.globex.com"},
		{ATS: posting.Ashby, Token: "initech", Company: "Initech", Domain: "www.initech.com"}, // nothing cached
		{ATS: posting.Lever, Token: "hooli-a", Company: "Hooli", Domain: "a.hooli.com"},
		{ATS: posting.Lever, Token: "hooli-b", Company: " hooli ", Domain: "b.hooli.com"},
		{ATS: posting.Ashby, Token: "nodomain", Company: "Plain"},
	}}
	acme := cacheIcon(t, stateDir, "www.acme.com.png")
	globex := cacheIcon(t, stateDir, "www.globex.com.png")
	hooliA := cacheIcon(t, stateDir, "a.hooli.com.png")
	ix := newLogoIndex(cfg, stateDir)
	for _, c := range []struct {
		key, company, want string
	}{
		{"gh:acme:123", "Acme Corp", acme},           // by board, whatever the posting calls itself
		{"wd:globex:ext:R1", "Globex", globex},       // Workday's tenant:site prefix
		{"x:0123456789abcdef01234567", "ACME", acme}, // no board: by name
		{"gh:acme-scrape:9", "  acme ", acme},        // the extension's scrapes: by name
		{"ab:initech:1", "Initech", ""},              // a domain with no icon yet
		{"lv:hooli-a:1", "Hooli", hooliA},            // by board
		{"x:1123456789abcdef01234567", "Hooli", ""},  // two boards disagree: no guess
		{"ab:nodomain:1", "Plain", ""},               // no domain
		{"gh:acmesub:1", "Other", ""},                // a prefix of a prefix is not a match
		{"malformed", "", ""},
	} {
		if got := ix.path(posting.Key(c.key), c.company); got != c.want {
			t.Errorf("path(%s, %q) = %q, want %q", c.key, c.company, got, c.want)
		}
	}
	var nilIx *logoIndex
	if got := nilIx.path("gh:acme:1", "Acme"); got != "" {
		t.Errorf("a nil index answered %q", got)
	}
}

func TestLogoSourcesSkipsUnallowed(t *testing.T) {
	cfg := config.Config{
		Watchlist: []sources.Board{
			{ATS: posting.Greenhouse, Token: "a", Domain: "www.a.com"},
			{ATS: posting.Greenhouse, Token: "b", Domain: "www.b.com"},
			{ATS: posting.Greenhouse, Token: "c", Domain: "www.a.com"},
			{ATS: posting.Greenhouse, Token: "d"},
			{ATS: posting.Greenhouse, Token: "e", Domain: "www.e.com", Icon: "https://cdn.e.com/i.png"},
			{ATS: posting.Greenhouse, Token: "f", Domain: "www.f.com", Icon: "https://cdn.f.com/i.png"},
		},
		AllowedHosts: []string{" WWW.A.com ", "boards-api.greenhouse.io", "www.e.com", "cdn.e.com", "www.f.com"},
	}
	got, hosts, missing := logoSources(cfg)
	want := []logo.Source{{Domain: "www.a.com"}, {Domain: "www.a.com"},
		{Domain: "www.e.com", Icon: "https://cdn.e.com/i.png"}, {Domain: "www.f.com"}}
	if !slices.Equal(got, want) {
		t.Fatalf("sources %v, want %v", got, want)
	}
	// f's icon host is not allowed: f is still asked at its fixed paths.
	if !slices.Equal(hosts, []string{"cdn.e.com", "www.a.com", "www.e.com", "www.f.com"}) ||
		!slices.Equal(missing, []string{"cdn.f.com", "www.b.com"}) {
		t.Fatalf("hosts %v missing %v", hosts, missing)
	}
}

func TestWatchlistIcon(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	mustCode(t, 0, "watchlist", "add", "--ats", "gh", "--token", "acme", "--company", "Acme", "--allow-host")
	const icon = "https://cdn.acme-assets.com/icon.png"
	_, e := mustCode(t, 2, "watchlist", "icon", "--ats", "gh", "--token", "acme", "--url", icon)
	if !strings.Contains(e, "no domain") {
		t.Errorf("an icon without a domain: stderr %q", e)
	}
	mustCode(t, 0, "watchlist", "domain", "--ats", "gh", "--token", "acme", "--domain", "www.acme.com", "--allow-host")
	before, _ := os.ReadFile(cfgPath)
	_, e = mustCode(t, 1, "watchlist", "icon", "--ats", "gh", "--token", "acme", "--url", icon)
	if !strings.Contains(e, "allowed_hosts is missing: cdn.acme-assets.com") {
		t.Errorf("stderr %q", e)
	}
	if after, _ := os.ReadFile(cfgPath); string(after) != string(before) {
		t.Fatal("a refused icon changed the config")
	}
	for _, bad := range []string{"http://cdn.acme-assets.com/icon.png", "https://cdn.acme-assets.com:8443/i.png",
		"https://user@cdn.acme-assets.com/i.png", "https://cdn.acme-assets.com/i.png#x", "https://CDN.acme.com/i.png",
		"cdn.acme-assets.com/icon.png", " https://cdn.acme-assets.com/i.png", "https://cdn.acme-assets.com/a b.png"} {
		mustCode(t, 2, "watchlist", "icon", "--ats", "gh", "--token", "acme", "--url", bad, "--allow-host")
	}
	mustCode(t, 0, "watchlist", "icon", "--ats", "gh", "--token", "acme", "--url", icon, "--allow-host")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Watchlist[0].Icon != icon || !slices.Contains(cfg.AllowedHosts, "cdn.acme-assets.com") {
		t.Fatalf("watchlist %+v allowed %v", cfg.Watchlist, cfg.AllowedHosts)
	}
	if o, _ := mustCode(t, 0, "watchlist", "list", "--json"); !strings.Contains(o, `"icon":"`+icon+`"`) {
		t.Errorf("watchlist list --json leaves out the icon: %s", o)
	}
	// The icon is kept under the domain, so the domain cannot be cleared first.
	mustCode(t, 2, "watchlist", "domain", "--ats", "gh", "--token", "acme", "--domain", "")
	o, _ := mustCode(t, 0, "watchlist", "icon", "--ats", "gh", "--token", "acme", "--url", "")
	if !strings.Contains(o, "cleared the icon") {
		t.Errorf("stdout %q", o)
	}
	if cfg, _ = config.Load(cfgPath); cfg.Watchlist[0].Icon != "" {
		t.Fatalf("icon not cleared: %+v", cfg.Watchlist[0])
	}
}

func TestWatchlistAddWithIcon(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	mustCode(t, 2, "watchlist", "add", "--ats", "gh", "--token", "acme", "--company", "Acme", "--icon", "https://cdn.acme-assets.com/i.png")
	mustCode(t, 0, "watchlist", "add", "--ats", "gh", "--token", "acme", "--company", "Acme",
		"--domain", "www.acme.com", "--icon", "https://cdn.acme-assets.com/i.png", "--allow-host")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"boards-api.greenhouse.io", "www.acme.com", "cdn.acme-assets.com"} {
		if !slices.Contains(cfg.AllowedHosts, h) {
			t.Errorf("allowed_hosts %v lacks %s", cfg.AllowedHosts, h)
		}
	}
}

func TestWatchlistDomain(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	mustCode(t, 0, "watchlist", "add", "--ats", "gh", "--token", "acme", "--company", "Acme", "--allow-host")
	before, _ := os.ReadFile(cfgPath)

	_, e := mustCode(t, 1, "watchlist", "domain", "--ats", "gh", "--token", "acme", "--domain", "www.acme.com")
	if !strings.Contains(e, "allowed_hosts is missing: www.acme.com") {
		t.Errorf("stderr %q", e)
	}
	if after, _ := os.ReadFile(cfgPath); string(after) != string(before) {
		t.Fatal("a refused domain changed the config")
	}
	mustCode(t, 2, "watchlist", "domain", "--ats", "gh", "--token", "acme", "--domain", "https://www.acme.com")
	mustCode(t, 2, "watchlist", "domain", "--ats", "gh")
	mustCode(t, 1, "watchlist", "domain", "--ats", "gh", "--token", "nope", "--domain", "www.acme.com")

	mustCode(t, 0, "watchlist", "domain", "--ats", "gh", "--token", "ACME", "--domain", "www.acme.com", "--allow-host")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Watchlist[0].Domain != "www.acme.com" || !slices.Contains(cfg.AllowedHosts, "www.acme.com") {
		t.Fatalf("watchlist %+v allowed %v", cfg.Watchlist, cfg.AllowedHosts)
	}
	mustCode(t, 0, "watchlist", "domain", "--ats", "gh", "--token", "acme", "--domain", "www.acme.com", "--allow-host")
	if cfg, _ = config.Load(cfgPath); countOf(cfg.AllowedHosts, "www.acme.com") != 1 {
		t.Fatalf("allowed_hosts repeats the domain: %v", cfg.AllowedHosts)
	}
	if o, _ := mustCode(t, 0, "watchlist", "list", "--json"); !strings.Contains(o, `"domain":"www.acme.com"`) {
		t.Errorf("watchlist list --json leaves out the domain: %s", o)
	}

	o, _ := mustCode(t, 0, "watchlist", "domain", "--ats", "gh", "--token", "acme", "--domain", "")
	if !strings.Contains(o, "cleared") {
		t.Errorf("stdout %q", o)
	}
	if cfg, _ = config.Load(cfgPath); cfg.Watchlist[0].Domain != "" {
		t.Fatalf("domain not cleared: %+v", cfg.Watchlist[0])
	}
}

func TestWatchlistAddWithDomain(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	mustCode(t, 2, "watchlist", "add", "--ats", "gh", "--token", "acme", "--company", "Acme", "--domain", "acme")
	mustCode(t, 0, "watchlist", "add", "--ats", "gh", "--token", "acme", "--company", "Acme", "--domain", "www.acme.com", "--allow-host")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"boards-api.greenhouse.io", "www.acme.com"} {
		if !slices.Contains(cfg.AllowedHosts, h) {
			t.Errorf("allowed_hosts %v lacks %s", cfg.AllowedHosts, h)
		}
	}
}

func TestJobsListCarriesTheCachedLogo(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	mustCode(t, 0, "watchlist", "add", "--ats", "gh", "--token", "acme", "--company", "Acme", "--domain", "www.acme.com", "--allow-host")
	mustCode(t, 0, "watchlist", "add", "--ats", "gh", "--token", "globex", "--company", "Globex", "--domain", "www.globex.com", "--allow-host")
	seedJobs(t, stateDir,
		seedJob{key: "gh:acme:1", title: "Engineer", status: posting.Explained},
		seedJob{key: "gh:globex:2", title: "Engineer", status: posting.Explained, company: "Globex"},
	)
	icon := cacheIcon(t, stateDir, "www.acme.com.png")
	byKey := map[posting.Key]string{}
	for _, j := range listJSON(t, "--view", "all").Jobs {
		byKey[j.Key] = j.Logo
	}
	if byKey["gh:acme:1"] != icon || byKey["gh:globex:2"] != "" {
		t.Fatalf("logos %v; want acme's icon and none for globex (not fetched)", byKey)
	}
	o, _ := mustCode(t, 0, "jobs", "show", "--json", "gh:acme:1")
	var shown jobview.Job
	if err := json.Unmarshal([]byte(o), &shown); err != nil || shown.Logo != icon {
		t.Fatalf("show logo %q, %v", shown.Logo, err)
	}
	if strings.Contains(o, `"logo":""`) {
		t.Fatal("an absent logo must be omitted")
	}
}

func TestLogosCommand(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")
	mustCode(t, 2, "logos")
	mustCode(t, 2, "logos", "fetch")
	o, _ := mustCode(t, 0, "logos", "refresh")
	if !strings.Contains(o, "no board has a domain") {
		t.Errorf("stdout %q", o)
	}
	o, _ = mustCode(t, 0, "logos", "refresh", "--json")
	var res struct {
		Fetched, Failed int
	}
	if err := json.Unmarshal([]byte(o), &res); err != nil || res.Fetched != 0 {
		t.Fatalf("json %q: %v", o, err)
	}
}

func countOf(xs []string, x string) int {
	n := 0
	for _, v := range xs {
		if v == x {
			n++
		}
	}
	return n
}

// The egress body cap sits one byte past the logo bound, so logo.Fetch (not
// egress) decides: exactly MaxBytes is read whole, one more is refused.
func TestLogoEgressConfigCapIsOneBytePastTheLogoBound(t *testing.T) {
	cfg := logoEgressConfig([]string{"status.openai.com"})
	if cfg.MaxBodyBytes != logo.MaxBytes+1 {
		t.Fatalf("MaxBodyBytes = %d, want logo.MaxBytes+1 = %d", cfg.MaxBodyBytes, logo.MaxBytes+1)
	}
	if _, err := egress.New(cfg); err != nil {
		t.Fatalf("egress refuses the logo config: %v", err)
	}
}

func TestWarnLogosConcurrentWithWarnfAndRunReport(t *testing.T) {
	var buf bytes.Buffer
	w := &wired{warn: &buf, backendErrs: newBackendErrors()}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(3)
		go func(i int) {
			defer wg.Done()
			w.warnLogos(logo.Result{Fetched: i + 1, Fresh: 2, Errors: []string{"www.bad.com: status 500"}}, []string{"www.missing.com"}, nil)
		}(i)
		go func(i int) {
			defer wg.Done()
			w.warnf("advance worker %d warning", i)
		}(i)
		go func() {
			defer wg.Done()
			_ = w.runReport()
		}()
	}
	wg.Wait()
	rep := w.runReport()
	if rep.Logos == nil || rep.Logos.Fresh != 2 {
		t.Fatalf("runReport().Logos = %+v, want Fresh=2", rep.Logos)
	}
	if !strings.Contains(buf.String(), "logos: fetched") {
		t.Fatalf("expected logos summary in warnings: %s", buf.String())
	}
}

func TestLogoProgressGuardPreventsOverwrite(t *testing.T) {
	// Before Warm/Backfill starts (--list-only), progressLogos is recorded.
	var g1 logoProgressGuard
	var stages1 []string
	g1.noteLogos(func(p runProgress) { stages1 = append(stages1, p.Stage) })
	if !slices.Equal(stages1, []string{progressLogos}) {
		t.Fatalf("list-only stages = %v, want [%s]", stages1, progressLogos)
	}

	// Once Warm starts, a late Logos goroutine must not overwrite progressWarm.
	var g2 logoProgressGuard
	var stages2 []string
	g2.notePostLogos(func(p runProgress) { stages2 = append(stages2, p.Stage) }, runProgress{Stage: progressWarm})
	g2.noteLogos(func(p runProgress) { stages2 = append(stages2, p.Stage) })
	g2.notePostLogos(func(p runProgress) { stages2 = append(stages2, p.Stage) }, runProgress{Stage: progressBackfill})
	g2.noteLogos(func(p runProgress) { stages2 = append(stages2, p.Stage) })
	if !slices.Equal(stages2, []string{progressWarm, progressBackfill}) {
		t.Fatalf("stages = %v, want [%s %s]", stages2, progressWarm, progressBackfill)
	}

	// Concurrent calls under -race never emit progressLogos after progressWarm.
	var g3 logoProgressGuard
	var (
		mu      sync.Mutex
		stages3 []string
		wg      sync.WaitGroup
	)
	note := func(p runProgress) {
		mu.Lock()
		stages3 = append(stages3, p.Stage)
		mu.Unlock()
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		g3.noteLogos(note)
	}()
	go func() {
		defer wg.Done()
		g3.notePostLogos(note, runProgress{Stage: progressWarm})
	}()
	wg.Wait()
	warmIdx := slices.Index(stages3, progressWarm)
	logoIdx := slices.Index(stages3, progressLogos)
	if warmIdx < 0 {
		t.Fatalf("missing progressWarm in %v", stages3)
	}
	if logoIdx > warmIdx {
		t.Fatalf("progressLogos overwrote progressWarm: %v", stages3)
	}
}
