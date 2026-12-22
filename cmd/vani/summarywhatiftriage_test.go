package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

type fakeWhatIfDecider struct {
	fn func(ctx context.Context, q decide.Question) (decide.Answer, error)
}

func (f fakeWhatIfDecider) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	return f.fn(ctx, q)
}

// seedMismatchJudgedState builds a state with judged postings whose baseline
// role_fit is mismatch_seniority (0% sensitivity), ready for triage what-if.
func seedMismatchJudgedState(t *testing.T, nWanted, nUnwanted int) string {
	t.Helper()
	_, state := setup(t)
	mustCode(t, 0, "init")
	writeKBWords(t, state, kbTestOwnWord)
	l, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := eval.NewStore(filepath.Join(state, "eval", "labels"), filepath.Join(state, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	add := func(idx int, verdict string) {
		k := posting.Key(fmt.Sprintf("gh:tw:%03d", idx))
		p := posting.Posting{
			Key: k, ATS: "gh", Company: "Acme",
			Title:       fmt.Sprintf("Senior Software Engineer %d", idx),
			Location:    "Remote",
			Description: "Build distributed Go services and backend infrastructure.",
		}
		ann := map[string]string{
			"triage.role_fit":          "mismatch_seniority",
			"triage.role_fit.reading":  "answered",
			"triage.role_fit.backend":  "d1-ultra",
			"triage.role_fit.p":        "0.95",
			"triage.seniority":         "senior",
			"triage.seniority.reading": "answered",
			"triage.seniority.backend": "d1-ultra",
			"triage.seniority.p":       "0.90",
		}
		if err := l.Append(context.Background(), ledger.Event{
			V: 1, At: jobsT0, Key: k, Status: posting.Scored, Posting: &p, Annotations: ann,
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.Put(eval.Entry{
			Key: k, Labels: map[string]string{eval.WouldApply: verdict},
			Source: "decile:8", PSelect: 0.5,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < nWanted; i++ {
		add(i, "yes")
	}
	for i := 0; i < nUnwanted; i++ {
		add(nWanted+i, "no")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestSummaryWhatIfTriageMeasuresSensitivityAndAUCWithoutLedgerWrite(t *testing.T) {
	state := seedMismatchJudgedState(t, 4, 4)
	ledgerBefore := treeDigest(t, filepath.Join(state, "ledger"))

	old := openWhatIfTriager
	t.Cleanup(func() { openWhatIfTriager = old })

	calls := 0
	openWhatIfTriager = func(_ context.Context, _ config.Config, _ string, spend decide.Spend) (decide.Decider, error) {
		return fakeWhatIfDecider{fn: func(ctx context.Context, q decide.Question) (decide.Answer, error) {
			calls++
			if !strings.Contains(string(q.Context), "mid, senior, and staff") {
				t.Errorf("draft summary not rendered into triage context: %s", string(q.Context))
			}
			_ = spend.Charge(ctx, openRouterSpendKey, 0.01)
			val := "mismatch_domain"
			if strings.HasPrefix(q.RecordID, "gh:tw:000") || strings.HasPrefix(q.RecordID, "gh:tw:001") ||
				strings.HasPrefix(q.RecordID, "gh:tw:002") || strings.HasPrefix(q.RecordID, "gh:tw:003") {
				val = "strong_fit"
			}
			return decide.Answer{
				Backend: "d1-ultra",
				Slots: map[string]decide.SlotReading{
					"role_fit":  {Reading: decide.Answered, Value: val, Jev: &decide.JevCalib{Probability: 0.90}},
					"seniority": {Reading: decide.Answered, Value: "senior", Jev: &decide.JevCalib{Probability: 0.90}},
				},
			}, nil
		}}, nil
	}

	draft := writeDraft(t, "Backend and systems engineering roles at mid, senior, and staff levels")
	o, _ := mustCode(t, 0, "relevance", "--json", "--what-if-summary", draft, "--what-if-triage", "--what-if-triage-cap", "10", "--what-if-triage-budget-usd", "1.00")
	var r relevanceReply
	if err := json.Unmarshal([]byte(o), &r); err != nil {
		t.Fatal(err)
	}
	if r.SummaryWhatIf == nil || r.SummaryWhatIf.Triage == nil {
		t.Fatalf("missing triage what-if result: %+v", r.SummaryWhatIf)
	}
	tr := r.SummaryWhatIf.Triage
	if tr.Error != "" || tr.BudgetExhausted || tr.TimedOut {
		t.Fatalf("unexpected triage status: %+v", tr)
	}
	if calls != 8 || tr.Sampled != 8 || tr.Triaged != 8 {
		t.Errorf("calls=%d sampled=%d triaged=%d, want 8", calls, tr.Sampled, tr.Triaged)
	}
	if tr.BeforeSensitivity != (eval.Count{Wanted: 0, N: 4}) || tr.AfterSensitivity != (eval.Count{Wanted: 4, N: 4}) {
		t.Errorf("sensitivity before=%+v after=%+v, want 0/4 -> 4/4", tr.BeforeSensitivity, tr.AfterSensitivity)
	}
	if tr.BeforeMismatchSeniority != 8 || tr.AfterMismatchSeniority != 0 || tr.BeforePositive != 0 || tr.AfterPositive != 4 {
		t.Errorf("counts before/after unexpected: %+v", tr)
	}
	if len(tr.AUC) != len(shadowModes) {
		t.Errorf("AUC rows = %d, want %d", len(tr.AUC), len(shadowModes))
	}
	// Ledger must be byte-for-byte untouched.
	ledgerAfter := treeDigest(t, filepath.Join(state, "ledger"))
	if len(ledgerAfter) != len(ledgerBefore) {
		t.Fatalf("ledger file count changed: %d -> %d", len(ledgerBefore), len(ledgerAfter))
	}
	for p, h := range ledgerBefore {
		if ledgerAfter[p] != h {
			t.Errorf("ledger file %s was modified", p)
		}
	}

	// Text output prints before-and-after sensitivity.
	text, _ := mustCode(t, 0, "relevance", "--what-if-summary", draft, "--what-if-triage", "--what-if-triage-cap", "8", "--what-if-triage-budget-usd", "1.00")
	for _, want := range []string{"### Triage sample what-if", "role_fit sensitivity", "0/4", "4/4"} {
		if !strings.Contains(text, want) {
			t.Errorf("text report lacks %q:\n%s", want, text)
		}
	}
}

func TestSummaryWhatIfTriageRespectsPostingCapAndBudgetExhaustion(t *testing.T) {
	state := seedMismatchJudgedState(t, 4, 4)

	old := openWhatIfTriager
	t.Cleanup(func() { openWhatIfTriager = old })

	// 1. Posting cap strictly bounds calls.
	calls := 0
	openWhatIfTriager = func(_ context.Context, _ config.Config, _ string, spend decide.Spend) (decide.Decider, error) {
		return fakeWhatIfDecider{fn: func(ctx context.Context, _ decide.Question) (decide.Answer, error) {
			calls++
			_ = spend.Charge(ctx, openRouterSpendKey, 0.01)
			return decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
				"role_fit": {Reading: decide.Answered, Value: "partial_fit"},
			}}, nil
		}}, nil
	}
	draft := writeDraft(t, "Mid and senior backend engineering roles")
	o, _ := mustCode(t, 0, "relevance", "--json", "--what-if-summary", draft, "--what-if-triage", "--what-if-triage-cap", "3", "--what-if-triage-budget-usd", "1.00")
	var r relevanceReply
	if err := json.Unmarshal([]byte(o), &r); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || r.SummaryWhatIf.Triage.Sampled != 3 || r.SummaryWhatIf.Triage.Triaged != 3 {
		t.Errorf("posting cap violated: calls=%d triage=%+v", calls, r.SummaryWhatIf.Triage)
	}

	// 2. Mid-run budget exhaustion stops immediately.
	calls = 0
	openWhatIfTriager = func(_ context.Context, _ config.Config, _ string, spend decide.Spend) (decide.Decider, error) {
		return fakeWhatIfDecider{fn: func(ctx context.Context, _ decide.Question) (decide.Answer, error) {
			calls++
			_ = spend.Charge(ctx, openRouterSpendKey, 0.06)
			return decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
				"role_fit": {Reading: decide.Answered, Value: "partial_fit"},
			}}, nil
		}}, nil
	}
	o, _ = mustCode(t, 0, "relevance", "--json", "--what-if-summary", draft, "--what-if-triage", "--what-if-triage-cap", "8", "--what-if-triage-budget-usd", "0.10")
	r = relevanceReply{}
	if err := json.Unmarshal([]byte(o), &r); err != nil {
		t.Fatal(err)
	}
	if !r.SummaryWhatIf.Triage.BudgetExhausted || calls != 2 || r.SummaryWhatIf.Triage.Triaged != 2 {
		t.Errorf("mid-run budget exhaustion: calls=%d triage=%+v", calls, r.SummaryWhatIf.Triage)
	}

	// 3. Pre-exhausted daily cap makes zero calls.
	daily, err := decide.NewDailyCap(filepath.Join(state, "budget", openRouterBudgetFile), config.Default().Decide.DailyUSD.OpenRouter)
	if err != nil {
		t.Fatal(err)
	}
	if err := daily.Charge(context.Background(), openRouterSpendKey, config.Default().Decide.DailyUSD.OpenRouter+1); err != nil {
		t.Fatal(err)
	}
	calls = 0
	o, _ = mustCode(t, 0, "relevance", "--json", "--what-if-summary", draft, "--what-if-triage", "--what-if-triage-cap", "8", "--what-if-triage-budget-usd", "1.00")
	r = relevanceReply{}
	if err := json.Unmarshal([]byte(o), &r); err != nil {
		t.Fatal(err)
	}
	if !r.SummaryWhatIf.Triage.BudgetExhausted || calls != 0 || r.SummaryWhatIf.Triage.Triaged != 0 {
		t.Errorf("pre-exhausted daily cap: calls=%d triage=%+v", calls, r.SummaryWhatIf.Triage)
	}
}

func TestSummaryWhatIfTriageAdversarialInputsAndTimeout(t *testing.T) {
	seedMismatchJudgedState(t, 3, 3)

	// Invalid flag combinations and out-of-range caps/budgets -> exit 2.
	draft := writeDraft(t, "Senior backend engineering roles")
	mustCode(t, 2, "relevance", "--what-if-triage")
	mustCode(t, 2, "relevance", "--what-if-summary", draft, "--what-if-triage", "--what-if-triage-cap", "0")
	mustCode(t, 2, "relevance", "--what-if-summary", draft, "--what-if-triage", "--what-if-triage-cap", "101")
	mustCode(t, 2, "relevance", "--what-if-summary", draft, "--what-if-triage", "--what-if-triage-budget-usd", "0")
	mustCode(t, 2, "relevance", "--what-if-summary", draft, "--what-if-triage", "--what-if-triage-budget-usd", "-1")
	mustCode(t, 2, "relevance", "--what-if-summary", draft, "--what-if-triage", "--what-if-triage-budget-usd", "10")

	old := openWhatIfTriager
	t.Cleanup(func() { openWhatIfTriager = old })

	calls := 0
	openWhatIfTriager = func(_ context.Context, _ config.Config, _ string, _ decide.Spend) (decide.Decider, error) {
		return fakeWhatIfDecider{fn: func(_ context.Context, _ decide.Question) (decide.Answer, error) {
			calls++
			return decide.Answer{}, context.DeadlineExceeded
		}}, nil
	}

	// Empty summary refused before triager is called.
	empty := writeDraft(t, "   \n\t ")
	o, _ := mustCode(t, 0, "relevance", "--json", "--what-if-summary", empty, "--what-if-triage")
	var r relevanceReply
	if err := json.Unmarshal([]byte(o), &r); err != nil {
		t.Fatal(err)
	}
	if r.SummaryWhatIf.Error == "" || calls != 0 {
		t.Errorf("empty summary: err=%q calls=%d", r.SummaryWhatIf.Error, calls)
	}

	// Draft with built-in PII/work-auth wording refused by checkPromptSummary before triager is called.
	pii := writeDraft(t, "Senior backend engineer requiring H-1B visa sponsorship")
	o, _ = mustCode(t, 0, "relevance", "--json", "--what-if-summary", pii, "--what-if-triage")
	r = relevanceReply{}
	if err := json.Unmarshal([]byte(o), &r); err != nil {
		t.Fatal(err)
	}
	if r.SummaryWhatIf.Triage == nil || r.SummaryWhatIf.Triage.Error == "" || calls != 0 {
		t.Errorf("PII summary not refused: triage=%+v calls=%d", r.SummaryWhatIf.Triage, calls)
	}

	// Context timeout stops cleanly and sets TimedOut.
	o, _ = mustCode(t, 0, "relevance", "--json", "--what-if-summary", draft, "--what-if-triage", "--what-if-triage-cap", "5")
	r = relevanceReply{}
	if err := json.Unmarshal([]byte(o), &r); err != nil {
		t.Fatal(err)
	}
	if !r.SummaryWhatIf.Triage.TimedOut || calls != 1 {
		t.Errorf("timeout handling: triage=%+v calls=%d", r.SummaryWhatIf.Triage, calls)
	}

	// Verify runSpendCap unit behavior directly.
	cap := &runSpendCap{runCapUSD: 0.05}
	if err := cap.Allow(context.Background(), "k"); err != nil {
		t.Fatalf("fresh cap refused: %v", err)
	}
	_ = cap.Charge(context.Background(), "k", 0.05)
	if err := cap.Allow(context.Background(), "k"); !errors.Is(err, decide.ErrBudget) {
		t.Errorf("exhausted cap returned %v, want ErrBudget", err)
	}
	_ = time.Second
}

func TestSummaryWhatIfTriageDomainFitParity(t *testing.T) {
	// 1. applyTriageAnswer copies domain_fit into jobinsight.Inputs.DomainFit.
	base := jobinsight.Inputs{
		RoleFit:   jobinsight.Slot{Value: "mismatch_seniority", Answered: true, HasP: true, P: 0.9, Backend: "d1-ultra"},
		DomainFit: jobinsight.Slot{Value: "mismatch_domain", Answered: true, HasP: true, P: 0.9, Backend: "d1-ultra"},
		AgeKnown:  true,
	}
	ans := decide.Answer{
		Backend: "d1-ultra",
		Slots: map[string]decide.SlotReading{
			"role_fit":             {Reading: decide.Answered, Value: "mismatch_seniority", Jev: &decide.JevCalib{Probability: 0.9}},
			jdtriage.SlotDomainFit: {Reading: decide.Answered, Value: "strong_fit", Jev: &decide.JevCalib{Probability: 0.92}},
		},
	}
	after := applyTriageAnswer(base, ans)
	if !after.DomainFit.Answered || after.DomainFit.Value != "strong_fit" || !after.DomainFit.HasP || after.DomainFit.P != 0.92 || after.DomainFit.Backend != "d1-ultra" {
		t.Fatalf("applyTriageAnswer DomainFit = %+v, want strong_fit p=0.92", after.DomainFit)
	}
	w := jobinsight.DefaultWeights()
	w.UseDomainFit = true
	if !(jobinsight.ScoreWith(after, w).Relevance > jobinsight.ScoreWith(base, w).Relevance) {
		t.Fatalf("ScoreWith did not improve after DomainFit update: before=%v after=%v",
			jobinsight.ScoreWith(base, w).Relevance, jobinsight.ScoreWith(after, w).Relevance)
	}

	// 2. runWhatIfTriage requests ExtraSlots (category + domain_fit when cfg.Decide.DomainFit is true).
	cfgPath, state := setup(t)
	mustCode(t, 0, "init")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Decide.DomainFit = true
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	writeKBWords(t, state, kbTestOwnWord)
	l, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := eval.NewStore(filepath.Join(state, "eval", "labels"), filepath.Join(state, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	k := posting.Key("gh:df:001")
	p := posting.Posting{Key: k, ATS: "gh", Company: "Acme", Title: "ML Engineer", Description: "Serve models."}
	if err := l.Append(context.Background(), ledger.Event{
		V: 1, At: jobsT0, Key: k, Status: posting.Scored, Posting: &p,
		Annotations: map[string]string{
			"triage.role_fit":         "mismatch_seniority",
			"triage.role_fit.reading": "answered",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Put(eval.Entry{Key: k, Labels: map[string]string{eval.WouldApply: "yes"}, Source: "decile:9", PSelect: 0.5}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	old := openWhatIfTriager
	t.Cleanup(func() { openWhatIfTriager = old })
	var seenSlots []string
	openWhatIfTriager = func(_ context.Context, _ config.Config, _ string, _ decide.Spend) (decide.Decider, error) {
		return fakeWhatIfDecider{fn: func(_ context.Context, q decide.Question) (decide.Answer, error) {
			for _, sl := range q.Slots {
				seenSlots = append(seenSlots, sl.Name)
			}
			return decide.Answer{
				Backend: "d1-ultra",
				Slots: map[string]decide.SlotReading{
					"role_fit":             {Reading: decide.Answered, Value: "strong_fit", Jev: &decide.JevCalib{Probability: 0.9}},
					jdtriage.SlotDomainFit: {Reading: decide.Answered, Value: "strong_fit", Jev: &decide.JevCalib{Probability: 0.9}},
				},
			}, nil
		}}, nil
	}

	draft := writeDraft(t, "ML systems and inference engineering roles")
	mustCode(t, 0, "relevance", "--json", "--what-if-summary", draft, "--what-if-triage", "--what-if-triage-cap", "5")
	hasCat, hasDF := false, false
	for _, s := range seenSlots {
		if s == "category" {
			hasCat = true
		}
		if s == jdtriage.SlotDomainFit {
			hasDF = true
		}
	}
	if !hasCat || !hasDF {
		t.Fatalf("runWhatIfTriage slots = %v, want both category and domain_fit", seenSlots)
	}
}
