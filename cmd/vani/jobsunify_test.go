package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestJobsSlotFiltersStatsAndUnsureResolution(t *testing.T) {
	cfgPath, state := setup(t)
	fixedNow(t)

	cfg := config.Default()
	cfg.LLM = config.LLM{
		Provider: "anthropic", Model: "claude-test", TriageModel: "claude-test-small",
		InputNanoUSDPerToken: 3000, OutputNanoUSDPerToken: 15000,
	}
	cfg.Decide.DailyUSD.LLM = 10
	cfg.Decide.Escalate = &config.Escalate{Enabled: true}
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	l, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	// 1. Unsure posting resolved by a current 4-slot manual reading.
	pMan := posting.Posting{
		Key: "gh:u:man", ATS: "gh", Company: "Acme", Title: "Manual Resolved Engineer",
		Description: "Build distributed inference systems.", PostedAt: jobsT0,
	}
	annMan := map[string]string{
		ledger.AnnRank:               "70",
		"triage.role_fit":            "adjacent",
		"triage.role_fit.reading":    "answered",
		"triage.work_mode":           "onsite",
		"triage.work_mode.reading":   "answered",
		"triage.sponsorship.reading": "abstained",
		"triage.seniority":           "intern_or_new_grad",
		"triage.seniority.reading":   "answered",
	}
	if err := l.Append(context.Background(), ledger.Event{V: 1, At: jobsT0, Key: pMan.Key, Status: posting.Unsure, Posting: &pMan, Annotations: annMan}); err != nil {
		t.Fatal(err)
	}
	if err := manualtriage.Set(manualtriage.Dir(state), manualtriage.Reading{
		Key: pMan.Key,
		Slots: map[string]string{
			"role_fit":    "strong_fit",
			"work_mode":   "remote",
			"sponsorship": "sponsors_visa",
			"seniority":   "senior",
		},
		Model: "test", At: jobsT0, Text: manualtriage.TextSHA256(pMan), Prompt: manualtriage.PromptSHA256("p"),
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Unsure posting with a stale manual reading (mismatched text hash): stays unsure and falls back to primary.
	pStale := posting.Posting{
		Key: "gh:u:stale", ATS: "gh", Company: "Beta", Title: "Stale Manual Engineer",
		Description: "Current text after edit.", PostedAt: jobsT0,
	}
	annStale := map[string]string{
		ledger.AnnRank:               "70",
		"triage.role_fit":            "adjacent",
		"triage.role_fit.reading":    "answered",
		"triage.work_mode":           "onsite",
		"triage.work_mode.reading":   "answered",
		"triage.sponsorship.reading": "abstained",
		"triage.seniority":           "intern_or_new_grad",
		"triage.seniority.reading":   "answered",
	}
	if err := l.Append(context.Background(), ledger.Event{V: 1, At: jobsT0, Key: pStale.Key, Status: posting.Unsure, Posting: &pStale, Annotations: annStale}); err != nil {
		t.Fatal(err)
	}
	staleText := pStale
	staleText.Description = "Old text before edit."
	if err := manualtriage.Set(manualtriage.Dir(state), manualtriage.Reading{
		Key: pStale.Key,
		Slots: map[string]string{
			"role_fit":    "strong_fit",
			"work_mode":   "remote",
			"sponsorship": "sponsors_visa",
			"seniority":   "senior",
		},
		Model: "test", At: jobsT0, Text: manualtriage.TextSHA256(staleText), Prompt: manualtriage.PromptSHA256("p"),
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Posting whose work_mode, sponsorship, seniority were escalated from low-p primaries.
	pEsc := posting.Posting{
		Key: "gh:u:esc", ATS: "gh", Company: "Gamma", Title: "Escalated Engineer",
		Description: "Build cloud platforms.", PostedAt: jobsT0,
	}
	annEsc := map[string]string{
		ledger.AnnRank:                       "70",
		"triage.role_fit":                    "partial_fit",
		"triage.role_fit.reading":            "answered",
		"triage.role_fit.p":                  "0.95",
		"triage.work_mode":                   "onsite",
		"triage.work_mode.reading":           "answered",
		"triage.work_mode.p":                 "0.30",
		"triage.work_mode.shadow":            "hybrid",
		"triage.work_mode.shadow_backend":    "escalate",
		"triage.work_mode.shadow_reading":    "answered",
		"triage.sponsorship":                 "no_sponsorship",
		"triage.sponsorship.reading":         "answered",
		"triage.sponsorship.p":               "0.30",
		"triage.sponsorship.shadow":          "not_stated",
		"triage.sponsorship.shadow_backend":  "escalate",
		"triage.sponsorship.shadow_reading":  "answered",
		"triage.seniority":                   "intern_or_new_grad",
		"triage.seniority.reading":           "answered",
		"triage.seniority.p":                 "0.30",
		"triage.seniority.shadow":            "mid",
		"triage.seniority.shadow_backend":    "escalate",
		"triage.seniority.shadow_reading":    "answered",
	}
	if err := l.Append(context.Background(), ledger.Event{V: 1, At: jobsT0, Key: pEsc.Key, Status: posting.Digested, Posting: &pEsc, Annotations: annEsc}); err != nil {
		t.Fatal(err)
	}

	// Check Job.Unsure: cleared for gh:u:man, preserved for gh:u:stale.
	all := listJSON(t, "--view", "all", "--limit", "100")
	byKey := map[posting.Key]jobview.Job{}
	for _, j := range all.Jobs {
		byKey[j.Key] = j
	}
	if byKey["gh:u:man"].Unsure != "" {
		t.Errorf("gh:u:man Job.Unsure = %q, want empty", byKey["gh:u:man"].Unsure)
	}
	if byKey["gh:u:stale"].Unsure == "" {
		t.Errorf("gh:u:stale Job.Unsure should remain non-empty for stale manual reading")
	}

	keysFor := func(args ...string) []string {
		t.Helper()
		full := append([]string{"--view", "all", "--limit", "100"}, args...)
		var ks []string
		for _, j := range listJSON(t, full...).Jobs {
			ks = append(ks, string(j.Key))
		}
		slices.Sort(ks)
		return ks
	}

	// Effective --work-mode filters.
	if got := keysFor("--work-mode", "remote"); !slices.Equal(got, []string{"gh:u:man"}) {
		t.Errorf("--work-mode remote: %v, want [gh:u:man]", got)
	}
	if got := keysFor("--work-mode", "hybrid"); !slices.Equal(got, []string{"gh:u:esc"}) {
		t.Errorf("--work-mode hybrid: %v, want [gh:u:esc]", got)
	}
	if got := keysFor("--work-mode", "onsite"); !slices.Equal(got, []string{"gh:u:stale"}) {
		t.Errorf("--work-mode onsite: %v, want [gh:u:stale]", got)
	}

	// Effective --sponsorship filters.
	if got := keysFor("--sponsorship", "sponsors_visa"); !slices.Equal(got, []string{"gh:u:man"}) {
		t.Errorf("--sponsorship sponsors_visa: %v, want [gh:u:man]", got)
	}
	if got := keysFor("--sponsorship", "not_stated"); !slices.Equal(got, []string{"gh:u:esc"}) {
		t.Errorf("--sponsorship not_stated: %v, want [gh:u:esc]", got)
	}
	if got := keysFor("--sponsorship", "no_sponsorship"); len(got) != 0 {
		t.Errorf("--sponsorship no_sponsorship: %v, want empty (escalated away)", got)
	}

	// Effective --seniority filters.
	if got := keysFor("--seniority", "senior"); !slices.Equal(got, []string{"gh:u:man"}) {
		t.Errorf("--seniority senior: %v, want [gh:u:man]", got)
	}
	if got := keysFor("--seniority", "mid"); !slices.Equal(got, []string{"gh:u:esc"}) {
		t.Errorf("--seniority mid: %v, want [gh:u:esc]", got)
	}
	if got := keysFor("--seniority", "intern_or_new_grad"); !slices.Equal(got, []string{"gh:u:stale"}) {
		t.Errorf("--seniority intern_or_new_grad: %v, want [gh:u:stale]", got)
	}

	// Effective stats counts.
	o, _ := mustCode(t, 0, "jobs", "stats", "--json", "--view", "all")
	var st jobview.Stats
	if err := json.Unmarshal([]byte(o), &st); err != nil {
		t.Fatalf("stats %q: %v", o, err)
	}
	if st.WorkMode["remote"] != 1 || st.WorkMode["hybrid"] != 1 || st.WorkMode["onsite"] != 1 {
		t.Errorf("stats work_mode = %v, want remote=1 hybrid=1 onsite=1", st.WorkMode)
	}
	if st.Sponsorship["sponsors_visa"] != 1 || st.Sponsorship["not_stated"] != 1 || st.Sponsorship["none"] != 1 {
		t.Errorf("stats sponsorship = %v, want sponsors_visa=1 not_stated=1 none=1", st.Sponsorship)
	}
	if st.Seniority["senior"] != 1 || st.Seniority["mid"] != 1 || st.Seniority["intern_or_new_grad"] != 1 {
		t.Errorf("stats seniority = %v, want senior=1 mid=1 intern_or_new_grad=1", st.Seniority)
	}
}
