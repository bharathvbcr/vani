package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func prefilterPolicy() pipeline.DropPolicy {
	x := config.Exclude{Titles: []string{"intern"}, Locations: []string{"France"}}
	return pipeline.DropPolicy{Exclude: x.Match}
}

// The DropListed the adapters take notes each row it drops, with the rule, in
// the run's sample and counts, and writes the sample once when the run saves it.
func TestListedDropsFeedTheSampleAndTheRunCounts(t *testing.T) {
	state := t.TempDir()
	var warn bytes.Buffer
	w := &wired{stateDir: state, warn: &warn}
	w.openPrefilterSample()
	drop := w.listedDrops(prefilterPolicy())
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			drop(posting.Posting{ATS: posting.Workday, Company: "Acme", Title: "Software Intern", Location: "Austin, TX"})
			drop(posting.Posting{ATS: posting.Workday, Company: "Acme", Title: "Engineer", Location: "Paris, France"})
			if drop(posting.Posting{ATS: posting.Workday, Company: "Acme", Title: "Engineer", Location: "Austin, TX"}) {
				t.Error("a posting no rule matches was dropped")
			}
		}()
	}
	wg.Wait()
	w.mu.Lock()
	counts := w.prefilterRulesLocked()
	w.mu.Unlock()
	if counts["exclude_title"] != 4 || counts["exclude_location"] != 4 || len(counts) != 2 {
		t.Errorf("counts = %v", counts)
	}
	path := filepath.Join(state, "audit", "prefilter-sample.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the sample was written before the run saved it: %v", err)
	}
	w.savePrefilterSample()
	s, err := pipeline.LoadPrefilterSample(path, 50)
	if err != nil {
		t.Fatal(err)
	}
	rows, seen := s.Week(eval.WeekSeed(now()))
	if len(rows) != 2 || seen != 8 {
		t.Fatalf("rows %d seen %d, want the two distinct rows of 8 reports: %+v", len(rows), seen, rows)
	}
	got := map[string]bool{}
	for _, r := range rows {
		got[r.Rule+"|"+r.Title+"|"+r.Location] = true
	}
	if !got["exclude_title|Software Intern|Austin, TX"] || !got["exclude_location|Engineer|Paris, France"] {
		t.Errorf("rows = %v", got)
	}
	// A second run adds to the file and does not repeat a row.
	w2 := &wired{stateDir: state, warn: &warn}
	w2.openPrefilterSample()
	w2.listedDrops(prefilterPolicy())(posting.Posting{ATS: posting.Workday, Company: "Acme", Title: "Software Intern", Location: "Austin, TX"})
	w2.savePrefilterSample()
	s, _ = pipeline.LoadPrefilterSample(path, 50)
	if rows, seen := s.Week(eval.WeekSeed(now())); len(rows) != 2 || seen != 9 {
		t.Errorf("after a second run rows %d seen %d", len(rows), seen)
	}
}

// A sample that cannot be read is said and left alone, and the run still
// drops and counts.
func TestListedDropsWithAnUnreadableSampleStillDropAndLeaveTheFile(t *testing.T) {
	state := t.TempDir()
	path := filepath.Join(state, "audit", "prefilter-sample.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"v":7}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var warn bytes.Buffer
	w := &wired{stateDir: state, warn: &warn}
	w.openPrefilterSample()
	if !w.listedDrops(prefilterPolicy())(posting.Posting{ATS: posting.Workday, Title: "Intern"}) {
		t.Error("an unreadable sample stopped the drop")
	}
	w.savePrefilterSample()
	if b, _ := os.ReadFile(path); string(b) != `{"v":7}` {
		t.Errorf("the unreadable file was overwritten: %q", b)
	}
	if !strings.Contains(warn.String(), "prefilter sample not kept") {
		t.Errorf("no warning:\n%s", warn.String())
	}
	w.mu.Lock()
	counts := w.prefilterRulesLocked()
	w.mu.Unlock()
	if counts["exclude_title"] != 1 {
		t.Errorf("counts = %v", counts)
	}
}

// No exclusions, no listing drop: the adapters see nil, as before, and a run
// with no state dir records nothing but still counts.
func TestListedDropsNilWithoutAPolicyAndNoStateDirKeepsNothing(t *testing.T) {
	w := &wired{warn: &bytes.Buffer{}}
	w.openPrefilterSample()
	if w.listedDrops(pipeline.DropPolicy{}) != nil {
		t.Error("a policy with no rules must give the adapters nil")
	}
	if !w.listedDrops(prefilterPolicy())(posting.Posting{Title: "Intern"}) {
		t.Error("no drop")
	}
	w.savePrefilterSample() // nothing to write, nowhere to write it: no panic, no file
	var nilRun wired
	nilRun.notePrefilter(posting.Posting{Title: "x"}, "exclude_title") // before openPrefilterSample: ignored
}

// The production listing opens the sample, and a run that reads no board still
// saves nothing and leaves an existing file alone.
func TestReadBoardsOpensAndSavesThePrefilterSample(t *testing.T) {
	l := newTestLedger(t)
	cfg := config.Default()
	cfg.Watchlist = nil
	d, err := egress.New(egress.Config{AllowedHosts: []string{"boards.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	w := &wired{cfg: cfg, stateDir: state, led: l, warn: &bytes.Buffer{}, live: &liveNote{}}
	if _, err := w.readBoards(t.Context(), d, prefilterPolicy(), nil); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	opened := w.prefilter != nil && w.prefilter.sample != nil
	w.mu.Unlock()
	if !opened {
		t.Error("readBoards did not open the prefilter sample")
	}
	if _, err := os.Stat(filepath.Join(state, "audit", "prefilter-sample.json")); !os.IsNotExist(err) {
		t.Errorf("a run that dropped nothing wrote a sample: %v", err)
	}
}

func TestListedDropsWithoutLocationFeedSampleWithListedPlace(t *testing.T) {
	state := t.TempDir()
	var warn bytes.Buffer
	w := &wired{stateDir: state, warn: &warn}
	w.openPrefilterSample()
	x := config.Exclude{
		Titles:        []string{"intern"},
		Companies:     []string{"BadCo"},
		Locations:     []string{"France"},
		OnlyLocations: []string{"United States"},
	}
	pol := pipeline.DropPolicy{Exclude: x.Match}
	if w.listedDropsWithoutLocation(pipeline.DropPolicy{}) != nil {
		t.Error("empty policy must give nil")
	}
	drop := w.listedDropsWithoutLocation(pol)
	if drop(posting.Posting{ATS: posting.BambooHR, Company: "Acme", Title: "Software Engineer", Location: "Smallville"}) {
		t.Error("unrecognised city must pass listing prefilter under location-deferred mode")
	}
	if drop(posting.Posting{ATS: posting.Workday, Company: "Acme", Title: "Software Engineer", Location: "Paris, France", Remote: true}) {
		t.Error("foreign location must pass listing prefilter under location-deferred mode")
	}
	if !drop(posting.Posting{ATS: posting.BambooHR, Company: "Acme", Title: "Software Intern", Location: "Smallville", Remote: true}) {
		t.Error("excluded title must still drop before detail fetch")
	}
	if !drop(posting.Posting{ATS: posting.Workable, Company: "BadCo", Title: "Platform Engineer", Location: "Paris, France", Remote: false}) {
		t.Error("excluded company must still drop before detail fetch")
	}
	w.mu.Lock()
	counts := w.prefilterRulesLocked()
	w.mu.Unlock()
	if counts["exclude_title"] != 1 || counts["exclude_company"] != 1 || len(counts) != 2 {
		t.Fatalf("counts = %v", counts)
	}
	w.savePrefilterSample()
	path := filepath.Join(state, "audit", "prefilter-sample.json")
	s, err := pipeline.LoadPrefilterSample(path, 50)
	if err != nil {
		t.Fatal(err)
	}
	rows, seen := s.Week(eval.WeekSeed(now()))
	if len(rows) != 2 || seen != 2 {
		t.Fatalf("rows %d seen %d: %+v", len(rows), seen, rows)
	}
	byTitle := map[string]pipeline.PrefilterRow{}
	for _, r := range rows {
		byTitle[r.Title] = r
	}
	if r := byTitle["Software Intern"]; r.Rule != "exclude_title" || r.Location != "Smallville" || !r.Remote {
		t.Errorf("intern row = %+v, want rule=exclude_title location=Smallville remote=true", r)
	}
	if r := byTitle["Platform Engineer"]; r.Rule != "exclude_company" || r.Location != "Paris, France" || r.Remote {
		t.Errorf("company row = %+v, want rule=exclude_company location=Paris, France remote=false", r)
	}
}

// End-to-end verification through readBoards: incomplete-location adapters
// (BambooHR, TalentBrew, Workday, Workable) defer location exclusions until
// detail payloads populate country, additional locations, or remote status,
// while still dropping excluded titles before detail fetch and recording their
// listed location in PrefilterSample. Complete-location adapters
// (SmartRecruiters) still drop out-of-location rows before any detail request.
func TestReadBoardsGatesLocationPrefilterByAdapter(t *testing.T) {
	l := newTestLedger(t)
	cfg := config.Default()
	cfg.Exclude = config.Exclude{
		Titles:        []string{"intern"},
		OnlyLocations: []string{"United States"},
	}
	cfg.Watchlist = []sources.Board{
		{ATS: posting.BambooHR, Token: "acmehr", Company: "AcmeHR"},
		{ATS: posting.TalentBrew, Token: "acmetb", Company: "AcmeTB", Host: "jobs.acmetb.example"},
		{ATS: posting.Workday, Token: "acmewd/External", Company: "AcmeWD", Host: "acmewd.wd1.myworkdayjobs.com"},
		{ATS: posting.Workable, Token: "acmewk", Company: "AcmeWK"},
		{ATS: posting.SmartRecruiters, Token: "AcmeSR", Company: "AcmeSR"},
	}

	var mu sync.Mutex
	requested := map[string]int{}
	recordReq := func(u string) {
		mu.Lock()
		requested[u]++
		mu.Unlock()
	}

	const (
		bhrList    = "https://acmehr.bamboohr.com/careers/list"
		bhrUS      = "https://acmehr.bamboohr.com/careers/101/detail"
		bhrForeign = "https://acmehr.bamboohr.com/careers/102/detail"
		bhrIntern  = "https://acmehr.bamboohr.com/careers/103/detail"

		tbRobots  = "https://jobs.acmetb.example/robots.txt"
		tbSitemap = "https://jobs.acmetb.example/sitemap.xml"
		tbKeep    = "https://jobs.acmetb.example/job/smallville/backend-engineer/27595/201"
		tbIntern  = "https://jobs.acmetb.example/job/smallville/software-intern/27595/202"

		wdList   = "https://acmewd.wd1.myworkdayjobs.com/wday/cxs/acmewd/External/jobs"
		wdKeep   = "https://acmewd.wd1.myworkdayjobs.com/wday/cxs/acmewd/External/job/London/Platform-Engineer_R1"
		wdIntern = "https://acmewd.wd1.myworkdayjobs.com/wday/cxs/acmewd/External/job/London/Software-Intern_R2"

		wkList   = "https://apply.workable.com/api/v1/widget/accounts/acmewk"
		wkKeep   = "https://apply.workable.com/api/v2/accounts/acmewk/jobs/WKKEEP1"
		wkIntern = "https://apply.workable.com/api/v2/accounts/acmewk/jobs/WKINT02"

		srList = "https://api.smartrecruiters.com/v1/companies/AcmeSR/postings?limit=100&offset=0"
		srUS   = "https://api.smartrecruiters.com/v1/companies/AcmeSR/postings/744000001"
		srFR   = "https://api.smartrecruiters.com/v1/companies/AcmeSR/postings/744000002"
	)

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		recordReq(r.URL)
		switch r.URL {
		// BambooHR: unrecognised US city with no country in list, addressCountry in detail.
		case bhrList:
			return srctest.Reply{Status: 200, Body: []byte(`{"meta":{"totalCount":3},"result":[` +
				`{"id":"101","jobOpeningName":"Backend Engineer","location":{"city":"Smallville","state":""}},` +
				`{"id":"102","jobOpeningName":"Systems Engineer","location":{"city":"Smallberg","state":""}},` +
				`{"id":"103","jobOpeningName":"Software Intern","location":{"city":"Smallville","state":""}}` +
				`]}`)}, true
		case bhrUS:
			return srctest.Reply{Status: 200, Body: []byte(`{"result":{"jobOpening":{` +
				`"jobOpeningShareUrl":"https://acmehr.bamboohr.com/careers/101","jobOpeningName":"Backend Engineer",` +
				`"jobOpeningStatus":"Open","description":"<p>Build Go services.</p>","datePosted":"2026-10-20",` +
				`"location":{"city":"Smallville","state":"Kansas","addressCountry":"United States"}}}}`)}, true
		case bhrForeign:
			return srctest.Reply{Status: 200, Body: []byte(`{"result":{"jobOpening":{` +
				`"jobOpeningShareUrl":"https://acmehr.bamboohr.com/careers/102","jobOpeningName":"Systems Engineer",` +
				`"jobOpeningStatus":"Open","description":"<p>Build systems.</p>","datePosted":"2026-10-20",` +
				`"location":{"city":"Smallberg","state":"Bavaria","addressCountry":"Germany"}}}}`)}, true

		// TalentBrew: unrecognised city slug in sitemap, TELECOMMUTE + US JobLocation in JSON-LD.
		case tbRobots:
			return srctest.Reply{Status: 200, Body: []byte("User-agent: *\n")}, true
		case tbSitemap:
			return srctest.Reply{Status: 200, Body: []byte(`<?xml version="1.0" encoding="UTF-8"?>` +
				`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` +
				`<url><loc>` + tbKeep + `</loc></url>` +
				`<url><loc>` + tbIntern + `</loc></url>` +
				`</urlset>`)}, true
		case tbKeep:
			return srctest.Reply{Status: 200, Body: []byte(`<html><head><script type="application/ld+json">{` +
				`"@type":"JobPosting","url":"` + tbKeep + `","title":"Backend Engineer","datePosted":"2026-10-20",` +
				`"description":"<p>Build services.</p>","jobLocationType":"TELECOMMUTE",` +
				`"hiringOrganization":{"name":"AcmeTB"},` +
				`"jobLocation":[{"address":{"addressLocality":"Austin","addressRegion":"Texas","addressCountry":"United States"}}]` +
				`}</script></head><body></body></html>`)}, true

		// Workday: foreign primary LocationsText in list, US AdditionalLocations + RemoteType in detail.
		case wdList:
			return srctest.Reply{Status: 200, Body: []byte(`{"total":2,"jobPostings":[` +
				`{"title":"Platform Engineer","externalPath":"/job/London/Platform-Engineer_R1","locationsText":"London, United Kingdom","postedOn":"Posted Today"},` +
				`{"title":"Software Intern","externalPath":"/job/London/Software-Intern_R2","locationsText":"London, United Kingdom","postedOn":"Posted Today"}` +
				`]}`)}, true
		case wdKeep:
			return srctest.Reply{Status: 200, Body: []byte(`{"jobPostingInfo":{` +
				`"jobReqId":"R1","jobPostingId":"Platform-Engineer_R1","title":"Platform Engineer",` +
				`"location":"London, United Kingdom","additionalLocations":["Austin, TX"],` +
				`"remoteType":"Remote","jobDescription":"<p>Platform work.</p>","startDate":"2026-10-20",` +
				`"externalUrl":"https://acmewd.wd1.myworkdayjobs.com/en-US/External/job/London/Platform-Engineer_R1"}}`)}, true

		// Workable: foreign primary widget row, US d.Locations + remote Workplace in detail.
		case wkList:
			return srctest.Reply{Status: 200, Body: []byte(`{"name":"AcmeWK","jobs":[` +
				`{"title":"Data Engineer","shortcode":"WKKEEP1","url":"https://apply.workable.com/acmewk/j/WKKEEP1/","city":"London","state":"","country":"United Kingdom","telecommuting":false},` +
				`{"title":"Software Intern","shortcode":"WKINT02","url":"https://apply.workable.com/acmewk/j/WKINT02/","city":"London","state":"","country":"United Kingdom","telecommuting":false}` +
				`]}`)}, true
		case wkKeep:
			return srctest.Reply{Status: 200, Body: []byte(`{"shortcode":"WKKEEP1","title":"Data Engineer",` +
				`"state":"published","published":"2026-10-20T00:00:00Z","workplace":"remote",` +
				`"description":"<p>Data pipelines.</p>",` +
				`"locations":[{"city":"Austin","region":"TX","country":"United States"}]}`)}, true

		// SmartRecruiters: complete location in list; foreign row must drop before detail fetch.
		case srList:
			return srctest.Reply{Status: 200, Body: []byte(`{"totalFound":2,"offset":0,"limit":100,"content":[` +
				`{"id":"744000001","name":"Site Reliability Engineer","releasedDate":"2026-10-20T00:00:00.000Z",` +
				`"location":{"city":"Austin","region":"TX","country":"us","remote":false,"fullLocation":"Austin, TX, United States"}},` +
				`{"id":"744000002","name":"Site Reliability Engineer","releasedDate":"2026-10-20T00:00:00.000Z",` +
				`"location":{"city":"Paris","region":"IDF","country":"fr","remote":false,"fullLocation":"Paris, France"}}` +
				`]}`)}, true
		case srUS:
			return srctest.Reply{Status: 200, Body: []byte(`{"id":"744000001","name":"Site Reliability Engineer",` +
				`"releasedDate":"2026-10-20T00:00:00.000Z","postingUrl":"https://jobs.smartrecruiters.com/AcmeSR/744000001",` +
				`"location":{"city":"Austin","region":"TX","country":"us","remote":false,"fullLocation":"Austin, TX, United States"},` +
				`"jobAd":{"sections":{"jobDescription":{"text":"<p>SRE role.</p>"}}}}`)}, true
		}
		return srctest.Reply{}, false
	})

	state := t.TempDir()
	var warn bytes.Buffer
	w := &wired{cfg: cfg, stateDir: state, led: l, warn: &warn, live: &liveNote{}}
	w.openPrefilterSample()
	policy := dropPolicy(cfg, "")
	srcs, err := w.readBoardSources(d, policy, func(sources.Board) []posting.Posting { return nil }, nil)
	if err != nil {
		t.Fatalf("readBoardSources: %v\nwarn:\n%s", err, warn.String())
	}
	recs := map[posting.Key]posting.Posting{}
	for _, b := range cfg.Watchlist {
		src := srcs[b.ATS]
		if src == nil {
			t.Fatalf("no source wired for %s", b.ATS)
		}
		listed, err := src.List(context.Background(), b)
		if err != nil {
			t.Fatalf("List(%s/%s): %v", b.ATS, b.Token, err)
		}
		for _, p := range listed {
			recs[p.Key] = p
		}
	}
	w.savePrefilterSample()

	// Verify detail requests: non-matching/unrecognised list rows on the 4
	// incomplete-location adapters WERE fetched; excluded titles on all 4 and
	// the foreign SmartRecruiters row were NOT fetched.
	for _, mustFetch := range []string{bhrUS, bhrForeign, tbKeep, wdKeep, wkKeep, srUS} {
		if requested[mustFetch] != 1 {
			t.Errorf("expected 1 detail request to %s, got %d", mustFetch, requested[mustFetch])
		}
	}
	for _, mustSkip := range []string{bhrIntern, tbIntern, wdIntern, wkIntern, srFR} {
		if requested[mustSkip] != 0 {
			t.Errorf("expected 0 detail requests to %s, got %d", mustSkip, requested[mustSkip])
		}
	}

	// Verify post-detail triage (DropPolicy.EvaluatePosting) keeps the 5 US/remote
	// postings and drops the foreign BambooHR detail.
	for _, keepKey := range []posting.Key{
		"bh:acmehr:101",
		"tb:acmetb:201",
		"wd:acmewd:external:r1",
		"wk:acmewk:wkkeep1",
		"sr:acmesr:744000001",
	} {
		p, ok := recs[keepKey]
		if !ok {
			t.Errorf("expected posting %s from List; have %v", keepKey, recs)
			continue
		}
		if _, why, dropped := policy.EvaluatePosting(p); dropped {
			t.Errorf("post-detail EvaluatePosting(%s, loc=%q, remote=%v) dropped: %s", keepKey, p.Location, p.Remote, why)
		}
	}
	if p, ok := recs["bh:acmehr:102"]; !ok {
		t.Errorf("expected foreign BambooHR detail bh:acmehr:102 from List before triage")
	} else if _, _, dropped := policy.EvaluatePosting(p); !dropped {
		t.Errorf("post-detail EvaluatePosting(bh:acmehr:102, loc=%q) must drop foreign country", p.Location)
	}

	// Verify PrefilterSample recorded the 4 title drops with their listed
	// locations intact (BambooHR's listedPosting omits Location because
	// /careers/list omits country), plus the SmartRecruiters location drop.
	s, err := pipeline.LoadPrefilterSample(filepath.Join(state, "audit", "prefilter-sample.json"), 50)
	if err != nil {
		t.Fatal(err)
	}
	rows, seen := s.Week(eval.WeekSeed(now()))
	if seen != 5 || len(rows) != 5 {
		t.Fatalf("prefilter sample rows=%d seen=%d, want 5: %+v", len(rows), seen, rows)
	}
	gotSample := map[string]string{}
	for _, r := range rows {
		gotSample[string(r.ATS)+"|"+r.Rule] = r.Location
	}
	wantSample := map[string]string{
		"bh|exclude_title":    "",
		"tb|exclude_title":    "Smallville",
		"wd|exclude_title":    "London, United Kingdom",
		"wk|exclude_title":    "London, United Kingdom",
		"sr|exclude_location": "Paris, France",
	}
	for k, wantLoc := range wantSample {
		if gotLoc, ok := gotSample[k]; !ok || gotLoc != wantLoc {
			t.Errorf("sample[%s] = %q (ok=%v), want %q (all=%v)", k, gotLoc, ok, wantLoc, gotSample)
		}
	}
}
