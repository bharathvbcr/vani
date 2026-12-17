package harness

import (
	"context"
	"encoding/json"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

const reviewSuitePath = "../testdata/offline_suite.json"

func loadReviewSuite(t *testing.T) Suite {
	t.Helper()
	s, _, err := LoadSuite(reviewSuitePath)
	if err != nil {
		t.Fatalf("LoadSuite: %v", err)
	}
	return s
}

// A configured wire gate with no cases to run must not pass by omission.
func TestValidateRejectsWireGateWithoutCases(t *testing.T) {
	s := cloneSuite(loadReviewSuite(t))
	s.WireLLMCases = nil
	if s.Thresholds.MinWireLLMCasePassRate <= 0 {
		t.Fatal("fixture no longer configures min_wire_llm_case_pass_rate")
	}
	if err := s.Validate(); err == nil {
		t.Fatal("Validate accepted min_wire_llm_case_pass_rate with no wire_llm_cases")
	}
	s.Thresholds.MinWireLLMCasePassRate = 0
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate with no wire gate and no cases: %v", err)
	}
}

// expected_value and expected_detail are checked only for slots that also
// have an expected_reading; an orphan expectation would never be checked.
func TestValidateRejectsWireExpectationWithoutReading(t *testing.T) {
	for _, field := range []string{"value", "detail"} {
		t.Run(field, func(t *testing.T) {
			s := cloneSuite(loadReviewSuite(t))
			c := s.WireLLMCases[0]
			c.ExpectedReading = map[string]string{"role_fit": "answered"}
			if field == "value" {
				c.ExpectedValue = map[string]string{"domain_fit": "strong_fit"}
				c.ExpectedDetail = nil
			} else {
				c.ExpectedValue = nil
				c.ExpectedDetail = map[string]string{"domain_fit": "x"}
			}
			s.WireLLMCases = append(slices.Clone(s.WireLLMCases[:0]), c)
			if err := s.Validate(); err == nil {
				t.Fatalf("Validate accepted expected_%s for a slot without expected_reading", field)
			}
		})
	}
}

// would_apply is the relevance judgment; a triage label of the same name
// must not overwrite it in the labels the stage scores.
func TestValidateRejectsReservedWouldApplyTriageLabel(t *testing.T) {
	s := cloneSuite(loadReviewSuite(t))
	s.GoldenPostings = slices.Clone(s.GoldenPostings)
	g := s.GoldenPostings[0]
	g.TriageLabels = map[string]string{"would_apply": "no"}
	s.GoldenPostings[0] = g
	if err := s.Validate(); err == nil {
		t.Fatal("Validate accepted a golden triage_labels.would_apply")
	}
}

// The mock looks replies up by the trimmed first "Title: " line, so a title
// that is not already in that form would register under a key never asked.
func TestValidateRejectsNonCanonicalTitles(t *testing.T) {
	cases := map[string]func(*Suite){
		"triage trailing space": func(s *Suite) { s.TriagePostings[0].Title += " " },
		"triage multiline":      func(s *Suite) { s.TriagePostings[0].Title += "\nSecond" },
		"wire leading space":    func(s *Suite) { s.WireLLMCases[0].Title = " " + s.WireLLMCases[0].Title },
		"wire multiline":        func(s *Suite) { s.WireLLMCases[0].Title += "\r\nSecond" },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			s := cloneSuite(loadReviewSuite(t))
			s.TriagePostings = slices.Clone(s.TriagePostings)
			s.WireLLMCases = slices.Clone(s.WireLLMCases)
			mut(&s)
			if err := s.Validate(); err == nil {
				t.Fatal("Validate accepted a title the mock cannot look up")
			}
		})
	}
}

// An explicit 0 probability is a prediction (the worst one for a positive),
// not a missing value: the golden ingest must write it.
func TestGoldenCorpusKeepsExplicitZeroProbability(t *testing.T) {
	s := cloneSuite(loadReviewSuite(t))
	s.GoldenPostings = slices.Clone(s.GoldenPostings)
	var raw map[string]any
	b, _ := json.Marshal(s.GoldenPostings[0])
	_ = json.Unmarshal(b, &raw)
	raw["role_fit_p"] = 0
	delete(raw, "domain_fit_p")
	b, _ = json.Marshal(raw)
	var g GoldenPostingSpec
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	s.GoldenPostings[0] = g
	gc, err := buildGoldenCorpus(context.Background(), s, stage2FixedNow)
	if err != nil {
		t.Fatalf("buildGoldenCorpus: %v", err)
	}
	ann := gc.recByKey[g.Key].Annotations
	pre := ledger.AnnTriagePrefix
	if got, ok := ann[pre+"role_fit"+ledger.AnnTriageSuffixP]; !ok || got != "0.0000" {
		t.Errorf("role_fit p annotation = %q (present %v), want 0.0000", got, ok)
	}
	if got, ok := ann[pre+"domain_fit"+ledger.AnnTriageSuffixP]; ok {
		t.Errorf("omitted domain_fit_p wrote %q, want absent", got)
	}
}

// A posting the suite expects to be dropped that the replay keeps must fail
// the gate, even when no wanted posting was dropped.
func TestExpectedDropKeptFailsGate(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	s := cloneSuite(loadReviewSuite(t))
	s.TriagePostings = slices.Clone(s.TriagePostings)
	marked := false
	for i, p := range s.TriagePostings {
		if !p.ExpectedDrop && p.WouldApply == "yes" && p.ExpectedStatus != posting.Unsure {
			s.TriagePostings[i].ExpectedDrop = true
			marked = true
			break
		}
	}
	if !marked {
		t.Fatal("no kept would_apply=yes posting to mark")
	}
	sc, err := Run(context.Background(), s, RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	found := false
	for _, b := range sc.Breached() {
		if b.Name == "expected_drop_recall" {
			found = true
		}
	}
	if sc.Passed || !found {
		t.Fatalf("gate passed=%v breaches=%+v; want expected_drop_recall breached", sc.Passed, sc.Breached())
	}
}

func TestExpectedDropGatePassesOnFixture(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	sc, err := Run(context.Background(), loadReviewSuite(t), RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, st := range sc.Stages {
		for _, m := range st.Metrics {
			if m.Name == "expected_drop_recall" {
				if !m.Passed {
					t.Fatalf("expected_drop_recall breached on the fixture: %+v", m)
				}
				return
			}
		}
	}
	t.Fatal("no expected_drop_recall metric although the fixture marks expected drops")
}

// Hygiene must see what json.Unmarshal will decode, and its errors must not
// repeat the personal data they found.
func TestPersonalDataHygieneDecodedAndQuiet(t *testing.T) {
	escaped := map[string]string{
		"escaped key":   `{"\u0065mail":"synthetic"}`,
		"escaped at":    `{"note":"reach jane.doe\u0040example.com"}`,
		"escaped dash":  `{"note":"id 123\u002d45-6789"}`,
		"escaped key 2": `{"full\u005fname":"synthetic"}`,
	}
	for name, raw := range escaped {
		if err := CheckPersonalDataHygiene([]byte(raw)); err == nil {
			t.Errorf("%s: CheckPersonalDataHygiene accepted %s", name, raw)
		}
	}
	quiet := map[string]string{
		"jane.doe@example.com": `{"note":"reach jane.doe@example.com"}`,
		"555-234-5678":         `{"note":"call 555-234-5678"}`,
		"123-45-6789":          `{"note":"id 123-45-6789"}`,
		"example.com/jobs/1":   `{"url":"https://example.com/jobs/1"}`,
	}
	for secret, raw := range quiet {
		err := CheckPersonalDataHygiene([]byte(raw))
		if err == nil {
			t.Errorf("CheckPersonalDataHygiene accepted %s", raw)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("hygiene error repeats the matched text: %v", err)
		}
	}
}

// A local client that stalls mid-body must not keep Close waiting.
func TestMockTransportCloseWithStalledClient(t *testing.T) {
	mt, err := NewMockTransport()
	if err != nil {
		t.Fatalf("NewMockTransport: %v", err)
	}
	conn, err := net.Dial("tcp", mt.Stats().ListenAddr)
	if err != nil {
		mt.Close()
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("POST " + decisionsPath + " HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: 4096\r\n\r\n{"))
	time.Sleep(200 * time.Millisecond) // let the handler start reading the body
	done := make(chan struct{})
	go func() { mt.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("MockTransport.Close still waiting on a stalled client after 5s")
	}
}

// A refused Platt fit is not applied: production (vani rank-fit) installs
// only fits whose held-out gate passed.
func TestInstallAcceptedPlattSkipsRefusedFits(t *testing.T) {
	var accepted, refused rankfit.PlattFit
	accepted.Accepted = true
	accepted.Calibration = jobinsight.Calibration{A: 1, B: 0.5}
	refused.Calibration = jobinsight.Calibration{A: 9, B: 9}

	var f rankfit.File
	installAcceptedPlatt(&f, "b", refused, refused, refused)
	if f.Calibration != nil || f.SlotCalibration != nil {
		t.Fatalf("refused fits installed: cal=%v slot=%v", f.Calibration, f.SlotCalibration)
	}
	f = rankfit.File{}
	installAcceptedPlatt(&f, "b", accepted, refused, accepted)
	if got := f.SlotCalibration["b"]; len(got) != 1 || got["role_fit"] != accepted.Calibration {
		t.Errorf("slot calibration = %v, want only role_fit", got)
	}
	if f.Calibration["b"] != accepted.Calibration {
		t.Errorf("fallback calibration = %v, want the accepted fit", f.Calibration)
	}
}

// Each sensitivity check passes only when the metric it declares breaches.
func TestSensitivityRequiresDeclaredBreach(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	for _, r := range RunSensitivityChecks(context.Background(), loadReviewSuite(t)) {
		if r.Passed && !slices.Contains(r.BreachedMetrics, r.ExpectedBreach) {
			t.Errorf("%s passed without its declared breach %q (breached %v)", r.Name, r.ExpectedBreach, r.BreachedMetrics)
		}
	}
}

// PR #660 review round 2: a wire case with no expectation would pass any
// reply, malformed JSON included. One that expects only a failed reading, or
// only Rule 7's unsure, still asserts something and stays valid.
func TestValidateRejectsWireCaseWithoutAssertions(t *testing.T) {
	s := cloneSuite(loadReviewSuite(t))
	c := s.WireLLMCases[0]
	c.ExpectedReading, c.ExpectedValue, c.ExpectedDetail, c.ExpectUnsure = nil, nil, nil, false
	s.WireLLMCases = append(slices.Clone(s.WireLLMCases[1:]), c)
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "asserts nothing") {
		t.Fatalf("Validate accepted a wire case with no assertion: %v", err)
	}
	for name, mod := range map[string]func(*WireLLMCase){
		"failed reading only": func(c *WireLLMCase) { c.ExpectedReading = map[string]string{"role_fit": "failed"} },
		"unsure only":         func(c *WireLLMCase) { c.ExpectUnsure = true },
	} {
		s := cloneSuite(loadReviewSuite(t))
		c := s.WireLLMCases[0]
		c.ExpectedReading, c.ExpectedValue, c.ExpectedDetail, c.ExpectUnsure = nil, nil, nil, false
		mod(&c)
		s.WireLLMCases = append(slices.Clone(s.WireLLMCases[1:]), c)
		if err := s.Validate(); err != nil {
			t.Errorf("%s: Validate: %v", name, err)
		}
	}
}

// PR #660 review round 2: a key is checked as decoded, and the error path
// never carries key text (keys that pass one by one can still join into a
// phone-shaped path).
func TestPersonalDataHygieneChecksDecodedKeys(t *testing.T) {
	for name, raw := range map[string]string{
		"tab-separated phone key":     `{"555\t234\t5678":"synthetic"}`,
		"phone key, unsafe child":     `{"555\t234\t5678":"id 123\u002d45-6789"}`,
		"newline-separated phone key": `{"555\n234\n5678":"synthetic"}`,
	} {
		err := CheckPersonalDataHygiene([]byte(raw))
		if err == nil {
			t.Errorf("%s: CheckPersonalDataHygiene accepted %s", name, raw)
			continue
		}
		if strings.Contains(err.Error(), "555") || strings.Contains(err.Error(), "5678") {
			t.Errorf("%s: hygiene error carries key text: %v", name, err)
		}
	}
	// Keys that each pass, under an unsafe child: the path names no key.
	err := CheckPersonalDataHygiene([]byte(`{"555":{"234":{"5678":"id 123\u002d45-6789"}}}`))
	if err == nil {
		t.Fatal("CheckPersonalDataHygiene accepted an SSN-shaped value")
	}
	if strings.Contains(err.Error(), "555") || strings.Contains(err.Error(), "5678") {
		t.Errorf("hygiene error path carries key text: %v", err)
	}
	if err := CheckPersonalDataHygiene([]byte(`{"role_fit":{"note":"synthetic"}}`)); err != nil {
		t.Errorf("clean fixture rejected: %v", err)
	}
}

// PR #660 review round 2: stage 3 fits the shares on the base it scores the
// fitted digest with (domain_fit scoring and the accepted calibrations), not
// on the default weights, which have neither.
func TestStage3FitsOnTheScoredBase(t *testing.T) {
	var accepted, refused rankfit.PlattFit
	accepted.Accepted = true
	accepted.Calibration = jobinsight.Calibration{A: 1, B: 0.5}
	refused.Calibration = jobinsight.Calibration{A: 9, B: 9}

	if def := jobinsight.DefaultWeights(); def.UseDomainFit || len(def.Calibration) != 0 || len(def.SlotCalibration) != 0 {
		t.Fatalf("default weights now carry domain fit or calibration; this test's contrast is stale: %+v", def)
	}
	f, base := stage3Base("b", accepted, refused, accepted)
	if f.Shares != nil {
		t.Fatal("stage3Base set shares before the fit")
	}
	if !base.UseDomainFit {
		t.Error("fit base does not score domain_fit")
	}
	if got := base.SlotCalibration[jobinsight.CalibrationKey{Backend: "b", Slot: "role_fit"}]; got != accepted.Calibration {
		t.Errorf("fit base role_fit calibration = %v, want the accepted fit", got)
	}
	if _, ok := base.SlotCalibration[jobinsight.CalibrationKey{Backend: "b", Slot: "domain_fit"}]; ok {
		t.Error("fit base carries the refused domain_fit calibration")
	}
	if base.Calibration["b"] != accepted.Calibration {
		t.Errorf("fit base fallback calibration = %v, want the accepted fit", base.Calibration)
	}
	// The fitted weights differ from the base only in the shares.
	shares := rankfit.Shares{Fit: 0.5, Coverage: 0.1, Semantic: 0.1, Keyword: 0.1, Title: 0.1, Employer: 0.05, KBMatch: 0.05}
	f.Shares = &shares
	fitted := f.Apply(base)
	if fitted.UseDomainFit != base.UseDomainFit || !reflect.DeepEqual(fitted.Calibration, base.Calibration) || !reflect.DeepEqual(fitted.SlotCalibration, base.SlotCalibration) {
		t.Errorf("fitted weights score other evidence than the fit base:\nbase   %+v\nfitted %+v", base, fitted)
	}
}

func TestValidateRejectsInvalidPrefilterListings(t *testing.T) {
	cases := map[string]func(*Suite){
		"expected_rule_without_expected_drop": func(s *Suite) {
			s.PrefilterListings = append(slices.Clone(s.PrefilterListings), PrefilterListingSpec{
				Key:          "gh:syn:pf-orphan-rule",
				Company:      "Alder Cloud",
				Title:        "Backend Engineer",
				Location:     "Seattle, WA",
				WouldApply:   "yes",
				ExpectedRule: "exclude_title",
			})
		},
		"duplicate_prefilter_key": func(s *Suite) {
			s.PrefilterListings = append(slices.Clone(s.PrefilterListings), s.PrefilterListings[0])
		},
		"expected_drop_threshold_without_cases": func(s *Suite) {
			s.PrefilterListings = nil
			s.Thresholds.MinPrefilterExpectedDrop = 1.0
		},
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			s := cloneSuite(loadReviewSuite(t))
			mut(&s)
			if err := s.Validate(); err == nil {
				t.Fatalf("Validate accepted %s", name)
			}
		})
	}
}

// Projecting TriagePostings into listing-only rows (empty Description) must
// catch over-broad rules even when PrefilterListings is empty, while ignoring
// description-only exclusions at listing time.
func TestStage1ProjectsTriagePostingsForPrefilterGate(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	s := cloneSuite(loadReviewSuite(t))
	s.PrefilterListings = nil
	s.Thresholds.MinPrefilterExpectedDrop = 0
	s.Exclude.Titles = append(s.Exclude.Titles, "backend")

	sc, err := Run(context.Background(), s, RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if sc.Passed {
		t.Fatal("gate passed despite over-broad title rule dropping wanted TriagePostings at listing time")
	}
	found := false
	for _, b := range sc.Breached() {
		if b.Name == "prefilter_wanted_recall" {
			found = true
			if !strings.Contains(b.Detail, "exclude_title") {
				t.Errorf("prefilter_wanted_recall detail = %q, want rule name exclude_title", b.Detail)
			}
		}
	}
	if !found {
		t.Errorf("breaches %+v do not name prefilter_wanted_recall", sc.Breached())
	}
}
