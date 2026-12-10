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

// TestJobsSlotFiltersAndStatsUseEffectiveReadings verifies that `vani jobs list`
// filters (--fit, --work-mode, --sponsorship, --seniority) and `vani jobs stats`
// evaluate effective SlotFor readings (manual and escalated), clear Unsure once
// all 4 slots are resolved, and fall back on stale manual or unlisted escalation.
func TestJobsSlotFiltersAndStatsUseEffectiveReadings(t *testing.T) {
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

	// 1) Unsure posting resolved by a current 4-slot manual reading.
	pMan := posting.Posting{
		Key: "gh:slot:manual", ATS: "gh", Company: "Acme", Title: "Systems Engineer",
		Description: "Build distributed storage.", PostedAt: jobsT0,
	}
	if err := l.Append(context.Background(), ledger.Event{
		V: 1, At: jobsT0, Key: pMan.Key, Status: posting.Unsure, Posting: &pMan,
		Annotations: map[string]string{
			ledger.AnnRank:                "80",
			"triage.unsure":               "work_mode abstained",
			"triage.role_fit":             "adjacent",
			"triage.role_fit.reading":     "answered",
			"triage.sponsorship":          "no_sponsorship",
			"triage.sponsorship.reading":  "answered",
			"triage.work_mode":            "onsite",
			"triage.work_mode.reading":    "abstained",
			"triage.seniority":            "mid",
			"triage.seniority.reading":    "answered",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := manualtriage.Set(manualtriage.Dir(state), manualtriage.Reading{
		Key: pMan.Key,
		Slots: map[string]string{
			"role_fit":    "strong_fit",
			"sponsorship": "sponsors_visa",
			"work_mode":   "remote",
			"seniority":   "senior",
		},
		Model:  "test",
		At:     jobsT0,
		Text:   manualtriage.TextSHA256(pMan),
		Prompt: manualtriage.PromptSHA256("p"),
	}); err != nil {
		t.Fatal(err)
	}

	// 2) Low-p primary overridden by escalation on work_mode, sponsorship, seniority.
	pEsc := posting.Posting{
		Key: "gh:slot:esc", ATS: "gh", Company: "Beta", Title: "Platform Engineer",
		Description: "Kubernetes and Go.", PostedAt: jobsT0,
	}
	if err := l.Append(context.Background(), ledger.Event{
		V: 1, At: jobsT0, Key: pEsc.Key, Status: posting.Digested, Posting: &pEsc,
		Annotations: map[string]string{
			ledger.AnnRank:                       "75",
			"triage.role_fit":                    "partial_fit",
			"triage.role_fit.reading":            "answered",
			"triage.role_fit.p":                  "0.95",
			"triage.work_mode":                   "onsite",
			"triage.work_mode.reading":           "answered",
			"triage.work_mode.p":                 "0.35",
			"triage.work_mode.shadow":            "hybrid",
			"triage.work_mode.shadow_backend":    "escalate",
			"triage.work_mode.shadow_reading":    "answered",
			"triage.sponsorship":                 "not_stated",
			"triage.sponsorship.reading":         "answered",
			"triage.sponsorship.p":               "0.30",
			"triage.sponsorship.shadow":          "sponsors_visa",
			"triage.sponsorship.shadow_backend":  "escalate",
			"triage.sponsorship.shadow_reading":  "answered",
			"triage.seniority":                   "mid",
			"triage.seniority.reading":           "answered",
			"triage.seniority.p":                 "0.30",
			"triage.seniority.shadow":            "staff_plus",
			"triage.seniority.shadow_backend":    "escalate",
			"triage.seniority.shadow_reading":    "answered",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 3) Unsure posting with a stale manual reading must stay unsure and fall back to primary.
	pStale := posting.Posting{
		Key: "gh:slot:stale", ATS: "gh", Company: "Gamma", Title: "Infra Engineer",
		Description: "Updated description text.", PostedAt: jobsT0,
	}
	if err := l.Append(context.Background(), ledger.Event{
		V: 1, At: jobsT0, Key: pStale.Key, Status: posting.Unsure, Posting: &pStale,
		Annotations: map[string]string{
			ledger.AnnRank:                "70",
			"triage.unsure":               "work_mode abstained",
			"triage.role_fit":             "partial_fit",
			"triage.role_fit.reading":     "answered",
			"triage.sponsorship":          "not_stated",
			"triage.sponsorship.reading":  "answered",
			"triage.work_mode":            "onsite",
			"triage.work_mode.reading":    "abstained",
			"triage.seniority":            "mid",
			"triage.seniority.reading":    "answered",
		},
	}); err != nil {
		t.Fatal(err)
	}
	staleText := pStale
	staleText.Description = "Old description text."
	if err := manualtriage.Set(manualtriage.Dir(state), manualtriage.Reading{
		Key: pStale.Key,
		Slots: map[string]string{
			"role_fit":    "strong_fit",
			"sponsorship": "sponsors_visa",
			"work_mode":   "remote",
			"seniority":   "senior",
		},
		Model:  "test",
		At:     jobsT0,
		Text:   manualtriage.TextSHA256(staleText),
		Prompt: manualtriage.PromptSHA256("p"),
	}); err != nil {
		t.Fatal(err)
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

	if got := keysFor("--work-mode", "remote"); !slices.Equal(got, []string{"gh:slot:manual"}) {
		t.Errorf("--work-mode remote = %v, want [gh:slot:manual]", got)
	}
	if got := keysFor("--work-mode", "hybrid"); !slices.Equal(got, []string{"gh:slot:esc"}) {
		t.Errorf("--work-mode hybrid = %v, want [gh:slot:esc]", got)
	}
	if got := keysFor("--work-mode", "onsite"); !slices.Equal(got, []string{"gh:slot:stale"}) {
		t.Errorf("--work-mode onsite = %v, want [gh:slot:stale]", got)
	}
	if got := keysFor("--sponsorship", "sponsors_visa"); !slices.Equal(got, []string{"gh:slot:esc", "gh:slot:manual"}) {
		t.Errorf("--sponsorship sponsors_visa = %v, want [gh:slot:esc gh:slot:manual]", got)
	}
	if got := keysFor("--seniority", "senior"); !slices.Equal(got, []string{"gh:slot:manual"}) {
		t.Errorf("--seniority senior = %v, want [gh:slot:manual]", got)
	}
	if got := keysFor("--seniority", "staff_plus"); !slices.Equal(got, []string{"gh:slot:esc"}) {
		t.Errorf("--seniority staff_plus = %v, want [gh:slot:esc]", got)
	}
	if got := keysFor("--seniority", "mid"); !slices.Equal(got, []string{"gh:slot:stale"}) {
		t.Errorf("--seniority mid = %v, want [gh:slot:stale]", got)
	}

	// Verify Unsure is cleared on resolved manual posting and preserved on stale one,
	// while Triage still holds the primary ledger annotations.
	all := listJSON(t, "--view", "all", "--limit", "100")
	byKey := map[posting.Key]jobview.Job{}
	for _, j := range all.Jobs {
		byKey[j.Key] = j
	}
	if byKey[pMan.Key].Unsure != "" {
		t.Errorf("resolved manual posting should have empty Unsure, got %q", byKey[pMan.Key].Unsure)
	}
	if byKey[pMan.Key].Triage["work_mode"] != "onsite" {
		t.Errorf("manual posting Triage[work_mode] = %q, want primary onsite", byKey[pMan.Key].Triage["work_mode"])
	}
	if byKey[pStale.Key].Unsure == "" {
		t.Errorf("stale manual posting should retain Unsure reason")
	}

	// Stats should reflect effective slot readings.
	o, _ := mustCode(t, 0, "jobs", "stats", "--json", "--view", "all")
	var st jobview.Stats
	if err := json.Unmarshal([]byte(o), &st); err != nil {
		t.Fatalf("stats %q: %v", o, err)
	}
	if st.WorkMode["remote"] != 1 || st.WorkMode["hybrid"] != 1 || st.WorkMode["onsite"] != 1 {
		t.Errorf("stats work_mode = %v, want remote=1 hybrid=1 onsite=1", st.WorkMode)
	}
	if st.Sponsorship["sponsors_visa"] != 2 || st.Sponsorship["not_stated"] != 1 {
		t.Errorf("stats sponsorship = %v, want sponsors_visa=2 not_stated=1", st.Sponsorship)
	}
	if st.Seniority["senior"] != 1 || st.Seniority["staff_plus"] != 1 || st.Seniority["mid"] != 1 {
		t.Errorf("stats seniority = %v, want senior=1 staff_plus=1 mid=1", st.Seniority)
	}
}
