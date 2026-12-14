package sources

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestRegistryExhaustive verifies that every concrete posting.ATS constant
// declared in internal/posting/posting.go is present in posting.AllATS and
// registered exactly once in the unified adapter registry with required hooks.
func TestRegistryExhaustive(t *testing.T) {
	// Parse internal/posting/posting.go via go/ast so a newly added ATS
	// constant cannot escape detection even if forgotten in posting.AllATS.
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join("..", "posting", "posting.go"), nil, 0)
	if err != nil {
		t.Fatalf("parse posting.go: %v", err)
	}
	astATS := map[posting.ATS]string{}
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			ident, ok := vs.Type.(*ast.Ident)
			if !ok || ident.Name != "ATS" {
				continue
			}
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				val, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("unquote %s: %v", name.Name, err)
				}
				ats := posting.ATS(val)
				if ats == posting.Other {
					continue
				}
				astATS[ats] = name.Name
			}
		}
	}
	if len(astATS) < 38 {
		t.Fatalf("parsed only %d concrete ATS constants from posting.go", len(astATS))
	}

	// Verify posting.AllATS matches the AST constants 1:1.
	allSet := map[posting.ATS]bool{}
	for _, a := range posting.AllATS {
		if allSet[a] {
			t.Errorf("posting.AllATS contains duplicate %q", a)
		}
		allSet[a] = true
		if _, ok := astATS[a]; !ok {
			t.Errorf("posting.AllATS contains %q not declared as an ATS const in posting.go", a)
		}
	}
	for a, name := range astATS {
		if !allSet[a] {
			t.Errorf("posting.%s (%q) is missing from posting.AllATS", name, a)
		}
	}

	// Verify Registry() covers every concrete ATS exactly once with valid hooks.
	specs := Registry()
	seenATS := map[posting.ATS]bool{}
	seenDiscover := map[string]posting.ATS{}
	// Custom-domain or user-URL adapters that cannot be matched by URL alone.
	customHostATS := map[posting.ATS]bool{
		posting.Eightfold:  true,
		posting.Jibe:       true,
		posting.Avature:    true,
		posting.TalentBrew: true,
		posting.Feed:       true,
		posting.Page:       true,
	}

	for _, s := range specs {
		if s.ATS == "" || s.ATS == posting.Other {
			t.Errorf("registry contains invalid ATS %q", s.ATS)
		}
		if seenATS[s.ATS] {
			t.Errorf("registry contains duplicate ATS %q", s.ATS)
		}
		seenATS[s.ATS] = true
		if s.Name == "" {
			t.Errorf("%s: missing Name", s.ATS)
		}
		if s.Host == nil {
			t.Errorf("%s: missing Host derivation rule", s.ATS)
		}
		if !customHostATS[s.ATS] && s.MatchURL == nil {
			t.Errorf("%s: non-custom-host adapter is missing MatchURL hook", s.ATS)
		}
		if s.TenantSuffix != "" {
			if TenantHostSuffix[s.ATS] != s.TenantSuffix {
				t.Errorf("%s: TenantHostSuffix[%s] = %q, want %q", s.ATS, s.ATS, TenantHostSuffix[s.ATS], s.TenantSuffix)
			}
		}
		for _, src := range s.DiscoverSources {
			if prev, dup := seenDiscover[src]; dup {
				t.Errorf("discovery source %q registered by both %s and %s", src, prev, s.ATS)
			}
			seenDiscover[src] = s.ATS
		}
	}

	for _, a := range posting.AllATS {
		if !seenATS[a] {
			t.Errorf("posting.ATS %q (%s) is missing from adapter registry", a, astATS[a])
		}
	}
	if _, ok := LookupSpec(posting.Other); ok {
		t.Error("posting.Other should not be registered as a concrete adapter")
	}
}

// TestRegistryBoardHostAndSavedSearch verifies host derivation and saved-search
// capability flags across all adapter families.
func TestRegistryBoardHostAndSavedSearch(t *testing.T) {
	for _, tc := range []struct {
		board    Board
		wantHost string
		wantOK   bool
	}{
		{Board{ATS: posting.Greenhouse, Token: "acme"}, "boards-api.greenhouse.io", true},
		{Board{ATS: posting.Lever, Token: "acme"}, "api.lever.co", true},
		{Board{ATS: posting.Lever, Token: "acme", Region: "eu"}, "api.eu.lever.co", true},
		{Board{ATS: posting.JazzHR, Token: "acme"}, "acme.applytojob.com", true},
		{Board{ATS: posting.JazzHR, Token: "bad.token"}, "", false},
		{Board{ATS: posting.ICIMS, Token: "careers-simventions"}, "careers-simventions.icims.com", true},
		{Board{ATS: posting.ICIMS, Token: "bad/token"}, "", false},
		{Board{ATS: posting.Adzuna, Token: "us"}, "api.adzuna.com", true},
		{Board{ATS: posting.TalentBrew, Token: "intuit", Host: "Jobs.Intuit.com"}, "jobs.intuit.com", true},
		{Board{ATS: posting.Page, Token: "acme", URL: "https://Careers.Acme.com/jobs"}, "careers.acme.com", true},
		{Board{ATS: posting.Other, Token: "x"}, "", false},
	} {
		got, ok := BoardHost(tc.board)
		if ok != tc.wantOK || got != tc.wantHost {
			t.Errorf("BoardHost(%+v) = (%q, %v), want (%q, %v)", tc.board, got, ok, tc.wantHost, tc.wantOK)
		}
	}

	// Previously excluded native adapters must now support saved search.
	for _, a := range []posting.ATS{
		posting.Workable, posting.Rippling,
		posting.Recruitee, posting.Pinpoint, posting.BambooHR, posting.Personio,
		posting.Breezy, posting.Teamtailor, posting.HireHive, posting.HiBob,
		posting.JazzHR, posting.ICIMS,
		posting.Amazon, posting.Google, posting.Apple, posting.IBM,
		posting.DEShaw, posting.Atlassian, posting.Meta, posting.Jobvite,
	} {
		if !SupportsSavedSearch(a) {
			t.Errorf("SupportsSavedSearch(%s) = false, want true", a)
		}
	}
	// Aggregators and custom-URL adapters do not use native URL saved search.
	for _, a := range []posting.ATS{
		posting.Himalayas, posting.RemoteOK, posting.ZipRecruiter, posting.Dice, posting.Adzuna,
		posting.Page, posting.Feed,
	} {
		if SupportsSavedSearch(a) {
			t.Errorf("SupportsSavedSearch(%s) = true, want false", a)
		}
	}
}

// TestRegistryDiscoverFromURLTalentBrew checks the Radancy/TalentBrew discovery
// URL hook used by freehire.Boards.
func TestRegistryDiscoverFromURLTalentBrew(t *testing.T) {
	spec, ok := LookupDiscoverSource("radancy")
	if !ok || spec.ATS != posting.TalentBrew || spec.DiscoverFromURL == nil {
		t.Fatalf("radancy spec = %+v, ok=%v", spec, ok)
	}
	u, _ := url.Parse("https://careers.unitedhealthgroup.com/job/minnetonka/ai-ml-engineer/34088/99654623024")
	b, ok := spec.DiscoverFromURL(u)
	if !ok || b.ATS != posting.TalentBrew || b.Host != "careers.unitedhealthgroup.com" || b.Token != "careers-unitedhealthgroup-com" {
		t.Fatalf("DiscoverFromURL = %+v, ok=%v", b, ok)
	}
}

func TestRegistryDiscoverCustomAndAdzuna(t *testing.T) {
	t.Run("adzuna", func(t *testing.T) {
		spec, ok := LookupDiscoverSource("adzuna")
		if !ok || spec.ATS != posting.Adzuna || !spec.DiscoverSearch {
			t.Fatalf("adzuna spec = %+v, ok=%v", spec, ok)
		}
		u, _ := url.Parse("https://www.adzuna.co.uk/land/ad/123456")
		b, known, err := BoardFromURL(u)
		if !known || err != nil || b.ATS != posting.Adzuna || b.Token != "gb" {
			t.Fatalf("BoardFromURL(adzuna) = (%+v, %v, %v)", b, known, err)
		}
	})

	t.Run("eightfold", func(t *testing.T) {
		spec, ok := LookupDiscoverSource("eightfold")
		if !ok || spec.ATS != posting.Eightfold || spec.DiscoverFromURL == nil || !spec.DiscoverSearch {
			t.Fatalf("eightfold spec = %+v, ok=%v", spec, ok)
		}
		valid := []struct {
			raw    string
			token  string
			host   string
			search string
		}{
			{"https://aexp.eightfold.ai/careers?domain=aexp.com&query=ml", "aexp.com", "aexp.eightfold.ai", "ml"},
			{"https://apply.careers.microsoft.com/careers?domain=microsoft.com&pid=123", "microsoft.com", "apply.careers.microsoft.com", ""},
			{"https://explore.jobs.netflix.net/careers/job/12345", "netflix.net", "explore.jobs.netflix.net", ""},
			{"https://careers.acme.co.uk/careers/job/99", "acme.co.uk", "careers.acme.co.uk", ""},
		}
		for _, tc := range valid {
			u, _ := url.Parse(tc.raw)
			b, ok := spec.DiscoverFromURL(u)
			if !ok || b.ATS != posting.Eightfold || b.Token != tc.token || b.Host != tc.host || b.Search != tc.search {
				t.Errorf("eightfold %q = (%+v, %v), want token=%q host=%q search=%q", tc.raw, b, ok, tc.token, tc.host, tc.search)
			}
		}
		invalid := []string{
			"http://aexp.eightfold.ai/careers?domain=aexp.com",
			"https://www.eightfold.ai/careers?domain=acme.com",
			"https://aexp.eightfold.ai/careers",
			"https://a.b.eightfold.ai/careers?domain=acme.com",
			"https://user@apply.careers.microsoft.com/careers?domain=microsoft.com",
			"https://apply.careers.microsoft.com:8443/careers?domain=microsoft.com",
			"https://127.0.0.1/careers?domain=acme.com",
			"https://careers.acme.com/about",
		}
		for _, raw := range invalid {
			u, _ := url.Parse(raw)
			if b, ok := spec.DiscoverFromURL(u); ok {
				t.Errorf("eightfold %q unexpectedly matched %+v", raw, b)
			}
		}
	})

	t.Run("jibe", func(t *testing.T) {
		spec, ok := LookupDiscoverSource("jibe")
		if !ok || spec.ATS != posting.Jibe || spec.DiscoverFromURL == nil {
			t.Fatalf("jibe spec = %+v, ok=%v", spec, ok)
		}
		valid := []struct {
			raw   string
			token string
			host  string
		}{
			{"https://amd.jibeapply.com/jobs/12345", "amd", "amd.jibeapply.com"},
			{"https://careers.amd.com/careers-home/jobs/12345", "amd", "careers.amd.com"},
			{"https://careers.acme.co.uk/jobs/999", "acme", "careers.acme.co.uk"},
		}
		for _, tc := range valid {
			u, _ := url.Parse(tc.raw)
			b, ok := spec.DiscoverFromURL(u)
			if !ok || b.ATS != posting.Jibe || b.Token != tc.token || b.Host != tc.host {
				t.Errorf("jibe %q = (%+v, %v), want token=%q host=%q", tc.raw, b, ok, tc.token, tc.host)
			}
		}
		invalid := []string{
			"http://amd.jibeapply.com/jobs/12345",
			"https://www.jibeapply.com/jobs/12345",
			"https://a.b.jibeapply.com/jobs/12345",
			"https://jibeapply.com/jobs/12345",
			"https://careers.amd.com/about",
			"https://127.0.0.1/jobs/1",
		}
		for _, raw := range invalid {
			u, _ := url.Parse(raw)
			if b, ok := spec.DiscoverFromURL(u); ok {
				t.Errorf("jibe %q unexpectedly matched %+v", raw, b)
			}
		}
	})

	t.Run("avature", func(t *testing.T) {
		spec, ok := LookupDiscoverSource("avature")
		if !ok || spec.ATS != posting.Avature || spec.DiscoverFromURL == nil {
			t.Fatalf("avature spec = %+v, ok=%v", spec, ok)
		}
		valid := []struct {
			raw   string
			token string
			host  string
			url   string
		}{
			{"https://bloomberg.avature.net/careers/SearchJobs", "bloomberg", "bloomberg.avature.net", "https://bloomberg.avature.net/careers/SearchJobs"},
			{"https://bloomberg.avature.net/careers/JobDetail/ML-Engineer/12345", "bloomberg", "bloomberg.avature.net", "https://bloomberg.avature.net/careers/SearchJobs"},
			{"https://careers.twosigma.com/careers/OpenRoles", "careers-twosigma-com", "careers.twosigma.com", "https://careers.twosigma.com/careers/OpenRoles"},
			{"https://careers.twosigma.com/careers/JobDetail/Software-Engineer/999", "careers-twosigma-com", "careers.twosigma.com", "https://careers.twosigma.com/careers/SearchJobs"},
		}
		for _, tc := range valid {
			u, _ := url.Parse(tc.raw)
			b, ok := spec.DiscoverFromURL(u)
			if !ok || b.ATS != posting.Avature || b.Token != tc.token || b.Host != tc.host || b.URL != tc.url {
				t.Errorf("avature %q = (%+v, %v), want token=%q host=%q url=%q", tc.raw, b, ok, tc.token, tc.host, tc.url)
			}
		}
		invalid := []string{
			"http://bloomberg.avature.net/careers/SearchJobs",
			"https://www.avature.net/careers/SearchJobs",
			"https://a.b.avature.net/careers/SearchJobs",
			"https://user@bloomberg.avature.net/careers/SearchJobs",
			"https://careers.twosigma.com:443/careers/OpenRoles",
			"https://careers.twosigma.com/careers/UnknownPage",
			"https://127.0.0.1/careers/SearchJobs",
		}
		for _, raw := range invalid {
			u, _ := url.Parse(raw)
			if b, ok := spec.DiscoverFromURL(u); ok {
				t.Errorf("avature %q unexpectedly matched %+v", raw, b)
			}
		}
	})
}
