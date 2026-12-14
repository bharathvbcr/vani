package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/remoteok"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type fakePageSource struct {
	postings []posting.Posting
	err      error
}

func (f fakePageSource) ATS() posting.ATS { return posting.Page }
func (f fakePageSource) List(context.Context, sources.Board) ([]posting.Posting, error) {
	return f.postings, f.err
}

// mcpHandler builds an srctest handler for MCP-over-HTTP adapters (ZipRecruiter, Dice)
// that answers initialize, notifications/initialized, and tools/call with toolResultJSON.
func mcpHandler(toolResultJSON string) func(srctest.Request) (srctest.Reply, bool) {
	return func(r srctest.Request) (srctest.Reply, bool) {
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(r.Body, &rpc)
		hdr := http.Header{"Mcp-Session-Id": []string{"sess-1"}}
		switch rpc.Method {
		case "initialize":
			return srctest.Reply{Status: 200, Header: hdr, Body: []byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{},"serverInfo":{"name":"test","version":"1"}}}`)}, true
		case "notifications/initialized":
			return srctest.Reply{Status: 202, Header: hdr}, true
		default:
			idRaw, _ := json.Marshal(rpc.ID)
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"structuredContent":%s}}`, idRaw, toolResultJSON)
			return srctest.Reply{Status: 200, Header: hdr, Body: []byte(body)}, true
		}
	}
}

// TestSourceWiringParityThroughReadBoards exercises EVERY registered ATS adapter
// in SourceRegistry end to end through readBoards with srctest.Doer:
//   - Verifies zero-listing path updates health.json (LastListed == 0, FailureNone, ZeroReads == 1)
//   - Verifies Report hooks flow into w.fetches / w.boards
//   - Verifies 404 / ErrBoardNotFound path marks FailureNotFound in health.json and Gone in evaluateBoardHealth
//   - Verifies SourceRegistry coverage so a newly added adapter cannot skip parity testing
func TestSourceWiringParityThroughReadBoards(t *testing.T) {
	t.Setenv("VANI_ADZUNA_APP_ID", "test-id")
	t.Setenv("VANI_ADZUNA_APP_KEY", "test-key")

	readFixture := func(rel string) []byte {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "sources", rel))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	robotsAllow := func(r srctest.Request) (srctest.Reply, bool) {
		if strings.HasSuffix(r.URL, "/robots.txt") {
			return srctest.Reply{Status: 200, Body: []byte("User-agent: *\nAllow: /\n")}, true
		}
		return srctest.Reply{}, false
	}
	jsonOK := func(body string) func(srctest.Request) (srctest.Reply, bool) {
		return func(r srctest.Request) (srctest.Reply, bool) {
			if rep, ok := robotsAllow(r); ok {
				return rep, true
			}
			return srctest.Reply{Status: 200, Body: []byte(body)}, true
		}
	}
	htmlOK := func(body string) func(srctest.Request) (srctest.Reply, bool) {
		return func(r srctest.Request) (srctest.Reply, bool) {
			if rep, ok := robotsAllow(r); ok {
				return rep, true
			}
			return srctest.Reply{Status: 200, Header: http.Header{"Content-Type": []string{"text/html"}}, Body: []byte(body)}, true
		}
	}
	xmlOK := func(body string) func(srctest.Request) (srctest.Reply, bool) {
		return func(r srctest.Request) (srctest.Reply, bool) {
			if rep, ok := robotsAllow(r); ok {
				return rep, true
			}
			return srctest.Reply{Status: 200, Header: http.Header{"Content-Type": []string{"application/xml"}}, Body: []byte(body)}, true
		}
	}
	notFound404 := func(r srctest.Request) (srctest.Reply, bool) {
		if rep, ok := robotsAllow(r); ok {
			return rep, true
		}
		return srctest.Reply{Status: 404, Body: []byte("not found")}, true
	}

	type parityCase struct {
		board          sources.Board
		zeroHandler    func(srctest.Request) (srctest.Reply, bool)
		notFound       func(srctest.Request) (srctest.Reply, bool) // nil if adapter does not map 404 -> ErrBoardNotFound
		expectReport   bool                                        // true if Report hook fires on listing
		expectWindowed bool                                        // true if Report hook sets Windowed
		expectNonZero  bool                                        // true for adapters that reject empty listings by design
		useAppleDoer   bool
		isPage         bool
		// verified marks a quarantined-by-default job board (ZipRecruiter)
		// as verified in the state's readiness file, so the run lists it.
		verified bool
	}

	cases := map[posting.ATS]parityCase{
		posting.Greenhouse: {
			board:       sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"},
			zeroHandler: jsonOK(`{"jobs":[]}`),
			notFound:    notFound404,
		},
		posting.Lever: {
			board:       sources.Board{ATS: posting.Lever, Token: "acme", Company: "Acme"},
			zeroHandler: jsonOK(`[]`),
			notFound:    notFound404,
		},
		posting.Ashby: {
			board:       sources.Board{ATS: posting.Ashby, Token: "acme", Company: "Acme"},
			zeroHandler: jsonOK(`{"jobs":[]}`),
			notFound:    notFound404,
		},
		posting.Workday: {
			board:        sources.Board{ATS: posting.Workday, Token: "acme/Site", Company: "Acme", Host: "acme.wd5.myworkdayjobs.com"},
			zeroHandler:  jsonOK(`{"total":0,"jobPostings":[]}`),
			notFound:     notFound404,
			expectReport: true,
		},
		posting.Amazon: {
			board:       sources.Board{ATS: posting.Amazon, Token: "amazon", Company: "Amazon", Search: "engineer"},
			zeroHandler: jsonOK(`{"hits":0,"jobs":[]}`),
			notFound:    notFound404,
		},
		posting.Google: {
			board:       sources.Board{ATS: posting.Google, Token: "google", Company: "Google", Search: "engineer"},
			zeroHandler: htmlOK(`<html><body><script>AF_initDataCallback({key: 'ds:1', data: [[], null, 0]});</script></body></html>`),
			notFound:    notFound404,
		},
		posting.Apple: {
			board:        sources.Board{ATS: posting.Apple, Token: "apple", Company: "Apple", Search: "engineer"},
			zeroHandler:  htmlOK(`<html><body><div id="search-result-count">0 Results</div></body></html>`),
			notFound:     notFound404,
			expectReport: true,
			useAppleDoer: true,
		},
		posting.Eightfold: {
			board:        sources.Board{ATS: posting.Eightfold, Token: "acme.com", Company: "Acme", Host: "apply.acme.com", Search: "engineer"},
			zeroHandler:  jsonOK(`{"status":200,"error":{},"data":{"count":0,"positions":[]}}`),
			notFound:     notFound404,
			expectReport: true,
		},
		posting.Jibe: {
			board:       sources.Board{ATS: posting.Jibe, Token: "acme", Company: "Acme", Host: "careers.acme.com"},
			zeroHandler: jsonOK(`{"jobs":[],"totalCount":0}`),
			notFound:    notFound404,
		},
		posting.Gem: {
			board:       sources.Board{ATS: posting.Gem, Token: "acme", Company: "Acme"},
			zeroHandler: jsonOK(`[]`),
			notFound:    notFound404,
		},
		posting.SmartRecruiters: {
			board:        sources.Board{ATS: posting.SmartRecruiters, Token: "acme", Company: "Acme"},
			zeroHandler:  jsonOK(`{"totalFound":0,"content":[]}`),
			expectReport: true,
			// SmartRecruiters declares UnknownReadsEmpty=true; verified below.
		},
		posting.IBM: {
			board:        sources.Board{ATS: posting.IBM, Token: "ibm", Company: "IBM", Search: "engineer"},
			zeroHandler:  jsonOK(`{"hits":{"total":{"value":0,"relation":"eq"},"hits":[]}}`),
			notFound:     notFound404,
			expectReport: true,
		},
		posting.Avature: {
			board:        sources.Board{ATS: posting.Avature, Token: "acme", Company: "Acme", Host: "acme.avature.net", URL: "https://acme.avature.net/careers/SearchJobs"},
			zeroHandler:  htmlOK(`<html><body><div class="results__panel"><article class="article--result">No jobs found</article></div></body></html>`),
			notFound:     notFound404,
			expectReport: true,
		},
		posting.DEShaw: {
			board:         sources.Board{ATS: posting.DEShaw, Token: "deshaw", Company: "D. E. Shaw"},
			zeroHandler:   htmlOK(`<html><body><script id="__NEXT_DATA__" type="application/json">` + string(readFixture("deshaw/testdata/nextdata.json")) + `</script></body></html>`),
			notFound:      notFound404,
			expectNonZero: true,
		},
		posting.Atlassian: {
			board:         sources.Board{ATS: posting.Atlassian, Token: "atlassian", Company: "Atlassian"},
			zeroHandler:   jsonOK(string(readFixture("atlassian/testdata/listings.json"))),
			notFound:      notFound404,
			expectNonZero: true,
		},
		posting.Meta: {
			board: sources.Board{ATS: posting.Meta, Token: "meta", Company: "Meta"},
			zeroHandler: func(r srctest.Request) (srctest.Reply, bool) {
				if rep, ok := robotsAllow(r); ok {
					return rep, true
				}
				if strings.HasSuffix(r.URL, "sitemap.xml") {
					return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>https://www.metacareers.com/profile/job_details/1826062781882324/</loc></url></urlset>`)}, true
				}
				return srctest.Reply{Status: 200, Body: readFixture("meta/testdata/job.html")}, true
			},
			notFound:      notFound404,
			expectReport:  true,
			expectNonZero: true,
		},
		posting.Jobvite: {
			board: sources.Board{ATS: posting.Jobvite, Token: "nutanix", Company: "Nutanix"},
			zeroHandler: func(r srctest.Request) (srctest.Reply, bool) {
				if rep, ok := robotsAllow(r); ok {
					return rep, true
				}
				if strings.Contains(r.URL, "/job/") {
					return srctest.Reply{Status: 200, Body: readFixture("jobvite/testdata/job.html")}, true
				}
				return srctest.Reply{Status: 200, Body: []byte(`<html><body><table class="jv-job-list"><tbody><tr><td class="jv-job-list-name"><a href="/nutanix/job/oUQKAfwO">Role</a></td><td class="jv-job-list-location">San Jose, California</td></tr></tbody></table></body></html>`)}, true
			},
			notFound:      notFound404,
			expectReport:  true,
			expectNonZero: true,
		},
		posting.OracleHCM: {
			board:        sources.Board{ATS: posting.OracleHCM, Token: "acme/CX_1", Company: "Acme", Host: "acme.fa.us2.oraclecloud.com"},
			zeroHandler:  jsonOK(`{"items":[{"TotalJobsCount":0,"requisitionList":[]}]}`),
			notFound:     notFound404,
			expectReport: true,
		},
		posting.Rippling: {
			board:        sources.Board{ATS: posting.Rippling, Token: "acme", Company: "Acme"},
			zeroHandler:  jsonOK(`[]`),
			notFound:     notFound404,
			expectReport: true,
		},
		posting.Workable: {
			board:        sources.Board{ATS: posting.Workable, Token: "acme", Company: "Acme"},
			zeroHandler:  jsonOK(`{"name":"Acme","jobs":[]}`),
			notFound:     notFound404,
			expectReport: true,
		},
		posting.Recruitee: {
			board:       sources.Board{ATS: posting.Recruitee, Token: "acme", Company: "Acme"},
			zeroHandler: jsonOK(`{"offers":[]}`),
			notFound:    notFound404,
		},
		posting.Pinpoint: {
			board:       sources.Board{ATS: posting.Pinpoint, Token: "acme", Company: "Acme"},
			zeroHandler: jsonOK(`{"data":[]}`),
			notFound:    notFound404,
		},
		posting.BambooHR: {
			board:        sources.Board{ATS: posting.BambooHR, Token: "acme", Company: "Acme"},
			zeroHandler:  jsonOK(`{"meta":{"totalCount":0},"result":[]}`),
			notFound:     notFound404,
			expectReport: true,
		},
		posting.Personio: {
			board:       sources.Board{ATS: posting.Personio, Token: "acme", Company: "Acme"},
			zeroHandler: xmlOK(`<?xml version="1.0" encoding="UTF-8"?><workzag-jobs></workzag-jobs>`),
			notFound:    notFound404,
		},
		posting.Breezy: {
			board:       sources.Board{ATS: posting.Breezy, Token: "acme", Company: "Acme"},
			zeroHandler: jsonOK(`[]`),
			notFound:    notFound404,
		},
		posting.Teamtailor: {
			board:       sources.Board{ATS: posting.Teamtailor, Token: "acme", Company: "Acme"},
			zeroHandler: jsonOK(`{"version":"https://jsonfeed.org/version/1.1","title":"Acme","items":[]}`),
			notFound:    notFound404,
		},
		posting.HireHive: {
			board:       sources.Board{ATS: posting.HireHive, Token: "acme", Company: "Acme"},
			zeroHandler: jsonOK(`{"items":[],"meta":{"total_items":0,"has_next_page":false}}`),
			notFound:    notFound404,
		},
		posting.HiBob: {
			board:       sources.Board{ATS: posting.HiBob, Token: "acme", Company: "Acme"},
			zeroHandler: jsonOK(`{"jobAdDetails":[]}`),
			notFound:    notFound404,
		},
		posting.Manatal: {
			board:       sources.Board{ATS: posting.Manatal, Token: "acme", Company: "Acme"},
			zeroHandler: jsonOK(`{"count":0,"results":[]}`),
			notFound:    notFound404,
		},
		posting.ICIMS: {
			board: sources.Board{ATS: posting.ICIMS, Token: "careers-acme", Company: "Acme"},
			zeroHandler: func(r srctest.Request) (srctest.Reply, bool) {
				if rep, ok := robotsAllow(r); ok {
					return rep, true
				}
				if strings.HasSuffix(r.URL, "/sitemap.xml") {
					return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0" encoding="utf-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>https://careers-acme.icims.com/jobs/100/ml-engineer/job</loc></url></urlset>`)}, true
				}
				return srctest.Reply{Status: 200, Body: []byte(`<!doctype html><html><head><script type="application/ld+json">{"@context":"http://schema.org","@type":"JobPosting","title":"ML Engineer","description":"<p>Train models.</p>","datePosted":"2026-12-01","hiringOrganization":{"@type":"Organization","name":"Acme"},"jobLocation":[{"@type":"Place","address":{"addressLocality":"Austin","addressRegion":"TX","addressCountry":"US"}}]}</script></head><body></body></html>`)}, true
			},
			notFound:      notFound404,
			expectReport:  true,
			expectNonZero: true,
		},
		posting.JazzHR: {
			board:        sources.Board{ATS: posting.JazzHR, Token: "acme", Company: "Acme"},
			zeroHandler:  htmlOK(`<html class="resumator"><div class="jobs-list">No open positions</div></html>`),
			notFound:     notFound404,
			expectReport: true,
		},
		posting.TikTok: {
			board:       sources.Board{ATS: posting.TikTok, Token: "tiktok", Company: "TikTok", Search: "engineer"},
			zeroHandler: jsonOK(`{"code":0,"data":{"count":0,"job_post_list":[]}}`),
			notFound:    notFound404,
		},
		posting.TalentBrew: {
			board: sources.Board{ATS: posting.TalentBrew, Token: "citi", Company: "Citi", Host: "jobs.citi.com"},
			zeroHandler: func(r srctest.Request) (srctest.Reply, bool) {
				if rep, ok := robotsAllow(r); ok {
					return rep, true
				}
				if strings.Contains(r.URL, "sitemap") {
					return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>https://jobs.citi.com/job/pune/java-angular-full-stack-technical-lead/287/102161084880</loc></url></urlset>`)}, true
				}
				return srctest.Reply{Status: 200, Body: readFixture("talentbrew/testdata/citi-job.html")}, true
			},
			notFound:      notFound404,
			expectReport:  true,
			expectNonZero: true,
		},
		posting.SuccessFactors: {
			board: sources.Board{ATS: posting.SuccessFactors, Token: "seagate", Company: "Seagate", Host: "seagatecareers.com"},
			zeroHandler: func(r srctest.Request) (srctest.Reply, bool) {
				if rep, ok := robotsAllow(r); ok {
					return rep, true
				}
				if strings.Contains(r.URL, "sitemap") {
					return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>https://seagatecareers.com/job/Fremont-Firmware-Engineer/1234567890/</loc></url></urlset>`)}, true
				}
				return srctest.Reply{Status: 200, Body: []byte(`<!doctype html><html><body><h1 data-careersite-propertyid="title">Firmware Engineer</h1><span data-careersite-propertyid="date">Dec 01, 2026</span><span data-careersite-propertyid="description">Build storage firmware in C and Rust for hyperscale drives.</span></body></html>`)}, true
			},
			notFound:      notFound404,
			expectReport:  true,
			expectNonZero: true,
		},
		posting.Sitemap: {
			board: sources.Board{ATS: posting.Sitemap, Token: "acme", Company: "Acme", Host: "careers.acme.com", LinkPattern: `/jobs/\d+$`},
			zeroHandler: func(r srctest.Request) (srctest.Reply, bool) {
				if rep, ok := robotsAllow(r); ok {
					return rep, true
				}
				if strings.Contains(r.URL, "sitemap") {
					return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>https://careers.acme.com/jobs/101</loc></url></urlset>`)}, true
				}
				return srctest.Reply{Status: 200, Body: []byte(`<!doctype html><html><head><script type="application/ld+json">{"@context":"https://schema.org","@type":"JobPosting","title":"Systems Engineer","description":"<p>Design distributed systems.</p>","datePosted":"2026-12-01","hiringOrganization":{"@type":"Organization","name":"Acme"},"jobLocation":[{"@type":"Place","address":{"addressLocality":"Austin","addressRegion":"TX","addressCountry":"US"}}]}</script></head><body></body></html>`)}, true
			},
			notFound:      notFound404,
			expectReport:  true,
			expectNonZero: true,
		},
		posting.Himalayas: {
			board:       sources.Board{ATS: posting.Himalayas, Token: "himalayas", Company: "Himalayas", Search: "golang"},
			zeroHandler: jsonOK(`{"jobs":[],"totalCount":0}`),
			notFound:    notFound404,
		},
		posting.RemoteOK: {
			board:          sources.Board{ATS: posting.RemoteOK, Token: remoteok.Token, Company: "Remote OK"},
			zeroHandler:    jsonOK(`[{"legal":"Remote OK"}]`),
			notFound:       notFound404,
			expectReport:   true,
			expectWindowed: true,
		},
		posting.ZipRecruiter: {
			board:          sources.Board{ATS: posting.ZipRecruiter, Token: "ziprecruiter", Company: "ZipRecruiter", Search: "golang"},
			zeroHandler:    mcpHandler(`{"status":"NO_RESULTS","results":[],"meta":{"count":0,"limit":5,"total":0}}`),
			expectReport:   true,
			expectWindowed: true,
			verified:       true,
		},
		posting.Adzuna: {
			board:        sources.Board{ATS: posting.Adzuna, Token: "us", Company: "Adzuna", Search: "golang"},
			zeroHandler:  jsonOK(`{"count":0,"results":[]}`),
			notFound:     notFound404,
			expectReport: true,
		},
		posting.Dice: {
			board:        sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice", Search: "golang"},
			zeroHandler:  mcpHandler(`{"data":[],"metadata":{"page":1,"pageSize":100,"total":0,"totalPages":0}}`),
			expectReport: true,
		},
		posting.Feed: {
			board:       sources.Board{ATS: posting.Feed, Token: "acme", Company: "Acme", URL: "https://feeds.example.com/jobs.xml"},
			zeroHandler: xmlOK(`<?xml version="1.0" encoding="UTF-8"?><source></source>`),
			notFound:    notFound404,
		},
		posting.Page: {
			board:  sources.Board{ATS: posting.Page, Token: "acme", Company: "Acme", URL: "https://careers.acme.com/jobs"},
			isPage: true,
		},
	}

	// Ensure every single entry in SourceRegistry is covered by the parity table.
	for _, reg := range SourceRegistry {
		if _, ok := cases[reg.ATS]; !ok {
			t.Fatalf("SourceRegistry contains %q which is missing from TestSourceWiringParityThroughReadBoards", reg.ATS)
		}
	}
	if len(cases) != len(SourceRegistry) {
		t.Fatalf("parity table has %d entries, SourceRegistry has %d", len(cases), len(SourceRegistry))
	}

	// Verify SmartRecruiters declares UnknownReadsEmpty via CapabilityProvider.
	if !sourceCapabilities(posting.SmartRecruiters).UnknownReadsEmpty {
		t.Fatal("SmartRecruiters must declare UnknownReadsEmpty via BoardCapabilities")
	}
	if sourceCapabilities(posting.Greenhouse).UnknownReadsEmpty {
		t.Fatal("Greenhouse should not declare UnknownReadsEmpty")
	}

	for _, reg := range SourceRegistry {
		tc := cases[reg.ATS]
		t.Run(string(reg.ATS)+"/zero_listing", func(t *testing.T) {
			l := newTestLedger(t)
			state := t.TempDir()
			cfg := config.Default()
			cfg.Watchlist = []sources.Board{tc.board}
			w := &wired{cfg: cfg, stateDir: state, led: l, warn: &bytes.Buffer{}, live: &liveNote{}}

			var deps SourceDeps
			var pageStopped atomic.Bool
			var appleDoer *srctest.Doer
			if tc.isPage {
				deps = SourceDeps{
					Doer: srctest.New(nil),
					PageFactory: func(context.Context) (sources.Source, func(), error) {
						return fakePageSource{postings: nil}, func() { pageStopped.Store(true) }, nil
					},
				}
			} else if tc.useAppleDoer {
				appleDoer = srctest.NewFunc(tc.zeroHandler)
				deps = SourceDeps{
					Doer:      srctest.New(nil), // Apple must use AppleDoer, not Doer
					AppleDoer: appleDoer,
				}
			} else {
				deps = SourceDeps{Doer: srctest.NewFunc(tc.zeroHandler)}
			}

			if tc.verified {
				if err := saveBoardReadiness(state, tc.board.ATS, sources.ReadinessVerified, "test", time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			counts, err := w.readBoards(context.Background(), deps, pipeline.DropPolicy{}, nil)
			if err != nil {
				t.Fatalf("readBoards error: %v", err)
			}
			if counts.Configured != 1 || counts.Read != 1 {
				t.Fatalf("counts = %+v, want Configured=1 Read=1 (warn: %s)", counts, w.warn.(*bytes.Buffer).String())
			}
			if tc.isPage && !pageStopped.Load() {
				t.Error("PageFactory stop callback was not invoked")
			}
			if tc.useAppleDoer && len(appleDoer.URLs()) == 0 {
				t.Error("Apple adapter did not use SourceDeps.AppleDoer")
			}
			if tc.expectWindowed && (w.boards == nil || w.boards.Windowed != 1) {
				t.Errorf("expected Windowed=1 via Report hook, got %+v", w.boards)
			}
			if tc.expectReport {
				w.mu.Lock()
				_, gotFetch := w.fetches[boardKey{string(tc.board.ATS), oneLine(tc.board.Token, maxBoardNameRunes)}]
				w.mu.Unlock()
				if !gotFetch {
					t.Errorf("expected Report hook to record boardFetch for %s", tc.board.ATS)
				}
			}

			// Verify health.json recorded v2 zero-listing state.
			doc, ok, warn := loadBoardHealth(boardHealthPath(state))
			if !ok || warn != "" {
				t.Fatalf("loadBoardHealth: ok=%v warn=%q", ok, warn)
			}
			rec, ok := doc.Boards[boardHealthKey(string(tc.board.ATS), tc.board.Token)]
			if !ok {
				t.Fatalf("health record missing for %s:%s", tc.board.ATS, tc.board.Token)
			}
			if tc.expectNonZero {
				if rec.FailureClass != FailureNone || rec.LastListed == nil || *rec.LastListed <= 0 {
					t.Errorf("non-zero listing health rec = %+v, want FailureNone, LastListed>0", rec)
				}
			} else if rec.FailureClass != FailureNone || rec.LastListed == nil || *rec.LastListed != 0 || rec.ZeroReads != 1 {
				t.Errorf("zero-listing health rec = %+v, want FailureNone, LastListed=0, ZeroReads=1", rec)
			}
		})

		if tc.notFound != nil || tc.isPage {
			t.Run(string(reg.ATS)+"/not_found", func(t *testing.T) {
				l := newTestLedger(t)
				state := t.TempDir()
				cfg := config.Default()
				cfg.Watchlist = []sources.Board{tc.board}
				w := &wired{cfg: cfg, stateDir: state, led: l, warn: &bytes.Buffer{}, live: &liveNote{}}

				var deps SourceDeps
				if tc.isPage {
					deps = SourceDeps{
						Doer: srctest.New(nil),
						PageFactory: func(context.Context) (sources.Source, func(), error) {
							return fakePageSource{err: fmt.Errorf("page: %w", srcutil.ErrBoardNotFound)}, func() {}, nil
						},
					}
				} else if tc.useAppleDoer {
					deps = SourceDeps{Doer: srctest.New(nil), AppleDoer: srctest.NewFunc(tc.notFound)}
				} else {
					deps = SourceDeps{Doer: srctest.NewFunc(tc.notFound)}
				}

				counts, err := w.readBoards(context.Background(), deps, pipeline.DropPolicy{}, nil)
				if err != nil {
					t.Fatalf("readBoards error: %v", err)
				}
				if counts.Read != 0 {
					t.Fatalf("expected Read=0 on 404, got %+v", counts)
				}
				doc, ok, warn := loadBoardHealth(boardHealthPath(state))
				if !ok || warn != "" {
					t.Fatalf("loadBoardHealth: ok=%v warn=%q", ok, warn)
				}
				rec, ok := doc.Boards[boardHealthKey(string(tc.board.ATS), tc.board.Token)]
				if !ok {
					t.Fatalf("health record missing for %s:%s", tc.board.ATS, tc.board.Token)
				}
				if rec.FailureClass != FailureNotFound {
					t.Errorf("404 FailureClass = %q, want %q (error: %q)", rec.FailureClass, FailureNotFound, rec.LastError)
				}
				eval := evaluateBoardHealth(doc, cfg.Watchlist, nil, false, time.Now())
				if eval.GoneCount != 1 {
					t.Errorf("evaluateBoardHealth GoneCount = %d, want 1", eval.GoneCount)
				}
			})
		}
	}
}

// TestWindowedAdapterWiredEndToEndThroughReadBoards replaces synthetic
// boardFetch injection by running RemoteOK end to end through readBoards with
// srctest.Doer and verifying that its Report hook triggers ReconcileWindow
// (no mass absence when only a subset of ledger postings appears in the window).
func TestWindowedAdapterWiredEndToEndThroughReadBoards(t *testing.T) {
	l := newTestLedger(t)
	b := sources.Board{ATS: posting.RemoteOK, Token: remoteok.Token, Company: "Remote OK"}
	t0 := time.Now().UTC().Add(-24 * time.Hour)
	for i := 1; i <= 10; i++ {
		k, err := posting.RemoteOKKey(b.Token, fmt.Sprint(1000+i))
		if err != nil {
			t.Fatal(err)
		}
		p := posting.Posting{Key: k, ATS: posting.RemoteOK, Company: "Acme", Title: fmt.Sprintf("Engineer %d", i), Description: "Go backend."}
		if err := l.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}

	// RemoteOK returns only 1 of the 10 open postings in its recent window.
	d := srctest.NewFunc(func(srctest.Request) (srctest.Reply, bool) {
		body := `[{"legal":"Remote OK"},{"id":"1001","epoch":1790000000,"company":"Acme","position":"Engineer 1","description":"Go backend.","location":"Remote","apply_url":"https://remoteok.com/l/1001"}]`
		return srctest.Reply{Status: 200, Body: []byte(body)}, true
	})

	cfg := config.Default()
	cfg.Watchlist = []sources.Board{b}
	w := &wired{cfg: cfg, stateDir: t.TempDir(), led: l, warn: &bytes.Buffer{}, live: &liveNote{}}
	counts, err := w.readBoards(context.Background(), SourceDeps{Doer: d}, pipeline.DropPolicy{}, nil)
	if err != nil {
		t.Fatalf("readBoards: %v", err)
	}
	if counts.Read != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	if w.boards == nil || w.boards.Windowed != 1 || w.boards.Mass != 0 || w.boards.MassMarked != 0 {
		t.Fatalf("expected windowed read with no mass absence, got %+v", w.boards)
	}
	k10, _ := posting.RemoteOKKey(b.Token, "1010")
	r, ok := l.Get(k10)
	if !ok || r.Status != posting.Live || r.MissedRuns != 1 || r.Annotations[pipeline.MassShortKey] != "short" {
		t.Fatalf("absent posting not held as windowed short: %+v ok=%v", r, ok)
	}
}
