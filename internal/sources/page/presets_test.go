package page

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

const successFactorsCSBFixture = `<!DOCTYPE html>
<html lang="en">
<head><title>Careers | Seagate</title></head>
<body>
  <header><nav><a href="/">Home</a></nav></header>
  <main class="jobDisplayShell">
    <div class="jobTitle">
      <h1 itemprop="title">Principal Firmware Engineer</h1>
    </div>
    <div class="jobGeoLocation">Fremont, CA, US</div>
    <span itemprop="hiringOrganization">Seagate Technology</span>
    <span itemprop="description">
      <p>Lead storage controller firmware architecture for enterprise NVMe drives.</p>
      <ul><li>10+ years C/C++ embedded systems</li><li>PCIe and NVMe protocol mastery</li></ul>
    </span>
  </main>
</body>
</html>`

const taleoEnterpriseFixture = `<!DOCTYPE html>
<html lang="en">
<head><title>Job Description - Oracle Taleo</title></head>
<body>
  <div id="taleoContent">
    <span id="requisitionDescriptionInterface.reqTitleLinkAction.row1" class="titlepage">Staff Distributed Systems Engineer</span>
    <span id="requisitionDescriptionInterface.ID1700.row1" class="location">Seattle, WA, United States</span>
    <span class="companyname">Acme Enterprise</span>
    <div id="requisitionDescriptionInterface.ID1467.row1" class="editablesection">
      <p>Design and operate multi-region consensus and replication services.</p>
      <p>Experience with Go, Raft, and large-scale storage systems required.</p>
    </div>
  </div>
</body>
</html>`

const taleoV2Fixture = `<!DOCTYPE html>
<html lang="en">
<head><title>Taleo Career Portal</title></head>
<body>
  <div id="taleoContent">
    <h1 class="oracletaleocwsv2-head-title">Senior Security Engineer</h1>
    <div class="oracletaleocwsv2-accordion-head-info">Austin, TX</div>
    <div class="oracletaleocwsv2-accordion-block">
      <p>Build detection and response automation across cloud infrastructure.</p>
    </div>
  </div>
</body>
</html>`

func TestSuccessFactorsPresetExtractsFixtureAndPaginates(t *testing.T) {
	b := sources.Board{
		ATS:         posting.Page,
		Token:       "Seagate",
		Company:     "Seagate",
		URL:         "https://careers.example.com/search",
		LinkPattern: `^https://careers\.example\.com/job/[a-z0-9-]+/[0-9]+$`,
		Preset:      PresetSuccessFactors,
	}
	page1 := listing("/job/principal-firmware/1001", "/search?startrow=25")
	page2 := listing("/job/staff-ml/1002")

	// Verify both plain fakeBrowser (HTML fallback) and RichBrowser LoadOptions wiring.
	r := &fakeRichBrowser{pages: map[string]PageDoc{
		"https://careers.example.com/search":                     {HTML: []byte(page1)},
		"https://careers.example.com/search?startrow=25":         {HTML: []byte(page2)},
		"https://careers.example.com/job/principal-firmware/1001": {HTML: []byte(successFactorsCSBFixture)},
		"https://careers.example.com/job/staff-ml/1002":          {HTML: []byte(successFactorsCSBFixture)},
	}}
	got, err := newSrc(r).List(context.Background(), b)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d postings, want 2 (preset next_pattern should follow ?startrow=25)", len(got))
	}
	p := got[0]
	if p.Title != "Principal Firmware Engineer" {
		t.Errorf("title = %q", p.Title)
	}
	if p.Location != "Fremont, CA, US" {
		t.Errorf("location = %q", p.Location)
	}
	if p.Company != "Seagate Technology" {
		t.Errorf("company = %q", p.Company)
	}
	if !strings.Contains(p.Description, "enterprise NVMe drives") {
		t.Errorf("description = %q", p.Description)
	}

	// Verify ExtractSchema and WaitSelector were passed to RichBrowser on posting loads.
	postOpt, ok := r.opts["https://careers.example.com/job/principal-firmware/1001"]
	if !ok {
		t.Fatalf("missing LoadPage opts for posting URL; got keys %v", r.opts)
	}
	if postOpt.WaitSelector == "" {
		t.Errorf("WaitSelector empty for successfactors preset")
	}
	var schema map[string]string
	if err := json.Unmarshal([]byte(postOpt.ExtractSchema), &schema); err != nil {
		t.Fatalf("ExtractSchema invalid JSON %q: %v", postOpt.ExtractSchema, err)
	}
	if schema["title"] == "" || schema["location"] == "" || schema["description"] == "" {
		t.Fatalf("ExtractSchema missing expected keys: %+v", schema)
	}
}

func TestTaleoPresetExtractsFixtures(t *testing.T) {
	b := sources.Board{
		ATS:         posting.Page,
		Token:       "TaleoCo",
		Company:     "TaleoCo",
		URL:         "https://careers.example.com/careersection/ext/jobsearch.ftl",
		LinkPattern: `^https://careers\.example\.com/careersection/ext/jobdetail\.ftl\?job=[0-9]+$`,
		Preset:      PresetTaleo,
	}
	u1 := "https://careers.example.com/careersection/ext/jobdetail.ftl?job=101"
	u2 := "https://careers.example.com/careersection/ext/jobdetail.ftl?job=102"
	r := &fakeBrowser{pages: map[string]string{
		b.URL: listing(u1, u2),
		u1:    taleoEnterpriseFixture,
		u2:    taleoV2Fixture,
	}}
	got, err := newSrc(r).List(context.Background(), b)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d postings, want 2", len(got))
	}
	if got[0].Title != "Staff Distributed Systems Engineer" ||
		got[0].Location != "Seattle, WA, United States" ||
		got[0].Company != "Acme Enterprise" ||
		!strings.Contains(got[0].Description, "multi-region consensus") {
		t.Errorf("taleo enterprise posting = %+v", got[0])
	}
	if got[1].Title != "Senior Security Engineer" ||
		got[1].Location != "Austin, TX" ||
		!strings.Contains(got[1].Description, "detection and response automation") {
		t.Errorf("taleo v2 posting = %+v", got[1])
	}
}

func TestJSONLDPresetAndOperatorOverrides(t *testing.T) {
	b := board()
	b.Preset = PresetJSONLD
	r := &fakeRichBrowser{pages: map[string]PageDoc{
		listURL: {HTML: []byte(listing("/jobs/eng-1"))},
		"https://careers.example.com/jobs/eng-1": {
			HTML: []byte(ldPage("ServiceNow Job", `{"@type":"JobPosting","title":"Staff Platform Engineer","description":"Run cloud workflows","jobLocationType":"TELECOMMUTE"}`)),
		},
	}}
	got, err := newSrc(r).List(context.Background(), b)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(got) != 1 || got[0].Title != "Staff Platform Engineer" || !got[0].Remote {
		t.Fatalf("got = %+v", got)
	}
	if gotOpt := r.opts["https://careers.example.com/jobs/eng-1"]; gotOpt.WaitSelector != presets[PresetJSONLD].waitSelector {
		t.Errorf("WaitSelector = %q, want %q", gotOpt.WaitSelector, presets[PresetJSONLD].waitSelector)
	}

	// Operator Extract field overrides only the specified field of a preset.
	b2 := board()
	b2.Preset = PresetSuccessFactors
	b2.Extract = &sources.PageExtract{Location: ".custom-loc"}
	r2 := &fakeBrowser{pages: map[string]string{
		listURL: listing("/jobs/sf-1"),
		"https://careers.example.com/jobs/sf-1": `<html><body>
			<h1 itemprop="title">Platform Engineer</h1>
			<div class="jobGeoLocation">Wrong City</div>
			<div class="custom-loc">Remote - US</div>
			<span itemprop="description"><p>Build distributed systems.</p></span>
		</body></html>`,
	}}
	got2, err := newSrc(r2).List(context.Background(), b2)
	if err != nil {
		t.Fatalf("List with override failed: %v", err)
	}
	if len(got2) != 1 || got2[0].Title != "Platform Engineer" || got2[0].Location != "Remote - US" {
		t.Fatalf("override posting = %+v", got2)
	}
}

func TestPresetRejectsBotWallAndUnknownPreset(t *testing.T) {
	b := board()
	b.Preset = PresetTaleo
	r := &fakeBrowser{pages: map[string]string{
		listURL: listing("/jobs/role-1"),
		"https://careers.example.com/jobs/role-1": `<html><head><title>Just a moment...</title></head><body><div id="taleoContent"><p>Verify you are human.</p></div></body></html>`,
	}}
	if _, err := newSrc(r).List(context.Background(), b); !errors.Is(err, ErrBotChallenge) {
		t.Fatalf("bot wall under preset: err = %v, want ErrBotChallenge", err)
	}

	b.Preset = "unknown-ats"
	if _, err := newSrc(r).List(context.Background(), b); err == nil {
		t.Fatal("unknown preset accepted")
	}
}
