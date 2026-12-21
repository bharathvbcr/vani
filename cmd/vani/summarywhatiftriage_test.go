package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/track"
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

func TestSummaryWhatIfTriageFailsClosedOnMissingOrEmptyWordsAndAllowsExplicitOverride(t *testing.T) {
	runCases := []struct {
		name  string
		setup func(t *testing.T, state string)
	}{
		{"missing words file", func(t *testing.T, state string) {
			_ = os.Remove(filepath.Join(state, "tracks", track.WordsFile))
		}},
		{"empty words file", func(t *testing.T, state string) {
			writeKBWords(t, state, "# comments only")
		}},
	}
	for _, tc := range runCases {
		t.Run(tc.name, func(t *testing.T) {
			state := seedMismatchJudgedState(t, 2, 2)
			tc.setup(t, state)

			old := openWhatIfTriager
			t.Cleanup(func() { openWhatIfTriager = old })
			opened := 0
			openWhatIfTriager = func(_ context.Context, _ config.Config, _ string, spend decide.Spend) (decide.Decider, error) {
				opened++
				return fakeWhatIfDecider{fn: func(ctx context.Context, _ decide.Question) (decide.Answer, error) {
					_ = spend.Charge(ctx, openRouterSpendKey, 0.01)
					return decide.Answer{Backend: "d1-ultra", Slots: map[string]decide.SlotReading{
						"role_fit": {Reading: decide.Answered, Value: "strong_fit"},
					}}, nil
				}}, nil
			}

			clean := writeDraft(t, "Backend and distributed systems engineering roles")
			// Default must fail closed before calling openWhatIfTriager.
			o, _ := mustCode(t, 0, "relevance", "--json", "--what-if-summary", clean, "--what-if-triage")
			var r relevanceReply
			if err := json.Unmarshal([]byte(o), &r); err != nil {
				t.Fatal(err)
			}
			if r.SummaryWhatIf == nil || r.SummaryWhatIf.Triage == nil || r.SummaryWhatIf.Triage.Error == "" || opened != 0 {
				t.Fatalf("expected fail-closed refusal before openWhatIfTriager; opened=%d triage=%+v", opened, r.SummaryWhatIf)
			}

			// Explicit --allow-missing-identifying-words allows clean summary.
			o, _ = mustCode(t, 0, "relevance", "--json", "--what-if-summary", clean, "--what-if-triage", "--allow-missing-identifying-words")
			r = relevanceReply{}
			if err := json.Unmarshal([]byte(o), &r); err != nil {
				t.Fatal(err)
			}
			if r.SummaryWhatIf == nil || r.SummaryWhatIf.Triage == nil || r.SummaryWhatIf.Triage.Error != "" || opened != 1 {
				t.Fatalf("expected clean summary to run with explicit override; opened=%d triage=%+v", opened, r.SummaryWhatIf)
			}

			// Even with --allow-missing-identifying-words, built-in, letterhead, and Jarvis terms are refused without echoing.
			basePath := filepath.Join(t.TempDir(), "base.json")
			if err := os.WriteFile(basePath, []byte(`{"header":{"name":"ZqWhatIfHeader"},"sections":[]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			cfgPath := os.Getenv("VANI_CONFIG")
			cfg, err := config.Load(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			cfg.KB.Bank = writeBank(t, 0)
			cfg.KB.BaseSelection = basePath
			cfg.KB.Selections = []string{basePath}
			writeConfig(t, cfgPath, cfg)
			setFakeJarvis(t, &afJarvisStore{
				keys:   []string{"given_name", "website"},
				values: map[string]string{"given_name": "ZqWhatIfJarvis", "website": "https://zqwhatifsite.example"},
			}, time.Second)

			for _, secret := range []string{"H-1B", "ZqWhatIfHeader", "ZqWhatIfJarvis", "zqwhatifsite.example"} {
				opened = 0
				bad := writeDraft(t, "Backend engineering roles for "+secret)
				o, _ = mustCode(t, 0, "relevance", "--json", "--what-if-summary", bad, "--what-if-triage", "--allow-missing-identifying-words")
				r = relevanceReply{}
				if err := json.Unmarshal([]byte(o), &r); err != nil {
					t.Fatal(err)
				}
				if r.SummaryWhatIf == nil || r.SummaryWhatIf.Triage == nil || r.SummaryWhatIf.Triage.Error == "" || opened != 0 {
					t.Fatalf("secret %q was not refused under --allow-missing-identifying-words: opened=%d triage=%+v", secret, opened, r.SummaryWhatIf)
				}
				if strings.Contains(strings.ToLower(r.SummaryWhatIf.Triage.Error), strings.ToLower(secret)) {
					t.Errorf("refusal echoed matched term %q: %s", secret, r.SummaryWhatIf.Triage.Error)
				}
			}
		})
	}
}
