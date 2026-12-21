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
		{Board{ATS: posting.SuccessFactors, Token: "seagate", Host: "SeagateCareers.com"}, "seagatecareers.com", true},
		{Board{ATS: posting.SuccessFactors, Token: "AcmeCorp", Host: "Career4.SuccessFactors.com"}, "career4.successfactors.com", true},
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
		posting.JazzHR, posting.ICIMS, posting.Jibe,
		posting.Amazon, posting.Google, posting.Apple, posting.IBM,
		posting.DEShaw, posting.Atlassian, posting.Meta, posting.Jobvite, posting.SuccessFactors,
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

// TestRegistrySuccessFactors checks hosted RCM URL matching across all four
// SAP SuccessFactors vendor host families and custom-domain CSB discovery.
func TestRegistrySuccessFactors(t *testing.T) {
	for _, raw := range []struct {
		url      string
		wantHost string
		wantTok  string
	}{
		{"https://career4.successfactors.com/career?company=AcmeCorp&career_ns=job_listing_summary", "career4.successfactors.com", "AcmeCorp"},
		{"https://career5.successfactors.eu/career?company=EuroCo", "career5.successfactors.eu", "EuroCo"},
		{"https://career8.sapsf.com/sfcareer/jobreqcareer?jobId=12345&company=GlobalCo", "career8.sapsf.com", "GlobalCo"},
		{"https://career2.sapsf.eu/career?company=Nordic_1", "career2.sapsf.eu", "Nordic_1"},
	} {
		u, err := url.Parse(raw.url)
		if err != nil {
			t.Fatal(err)
		}
		b, known, err := BoardFromURL(u)
		if err != nil || !known || b.ATS != posting.SuccessFactors || b.Host != raw.wantHost || b.Token != raw.wantTok {
			t.Errorf("BoardFromURL(%q) = (%+v, %v, %v), want sf/%s on %s", raw.url, b, known, err, raw.wantTok, raw.wantHost)
		}
	}

	// Vendor host without ?company= must return known=true with an error.
	noCompany, _ := url.Parse("https://career4.successfactors.com/career")
	if _, known, err := BoardFromURL(noCompany); !known || err == nil {
		t.Errorf("BoardFromURL(no company) = (known=%v, err=%v), want known=true and error", known, err)
	}

	// Custom-domain CSB discovery via DiscoverFromURL.
	spec, ok := LookupDiscoverSource("successfactors")
	if !ok || spec.ATS != posting.SuccessFactors || spec.DiscoverFromURL == nil {
		t.Fatalf("successfactors spec = %+v, ok=%v", spec, ok)
	}
	csbURL, _ := url.Parse("https://seagatecareers.com/job/Fremont-Staff-Firmware-Engineer/123456789/")
	b, ok := spec.DiscoverFromURL(csbURL)
	if !ok || b.ATS != posting.SuccessFactors || b.Host != "seagatecareers.com" || b.Token != "seagatecareers-com" {
		t.Fatalf("DiscoverFromURL(CSB) = %+v, ok=%v", b, ok)
	}
}
