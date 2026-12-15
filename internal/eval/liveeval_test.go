package eval

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
)

type fakeLiveDecider struct {
	mu           sync.Mutex
	backend      string
	byKey        map[posting.Key]map[string]string
	wrongSlots   map[string]int // slot -> number of postings to answer wrong
	abstainSlots map[string]int // slot -> number of postings to abstain
	seenSlots    map[string]bool
	spend        decide.Spend
	costPerCall  float64
	calls        int
}

func (f *fakeLiveDecider) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	if f.spend != nil {
		if err := f.spend.Allow(ctx, "live_eval:"+f.backend); err != nil {
			return decide.Answer{}, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	for _, sl := range q.Slots {
		if f.seenSlots == nil {
			f.seenSlots = map[string]bool{}
		}
		f.seenSlots[sl.Name] = true
	}

	labels := f.byKey[posting.Key(q.RecordID)]
	slots := make(map[string]decide.SlotReading, len(q.Slots))
	for _, sl := range q.Slots {
		if f.abstainSlots[sl.Name] > 0 {
			f.abstainSlots[sl.Name]--
			slots[sl.Name] = decide.SlotReading{Reading: decide.Abstained, Detail: "low_margin"}
			continue
		}
		val := labels[sl.Name]
		if val == "" && len(sl.Options) > 0 {
			val = sl.Options[0]
		}
		if f.wrongSlots[sl.Name] > 0 && len(sl.Options) >= 2 {
			f.wrongSlots[sl.Name]--
			// Pick a wrong non-drop option when possible.
			for _, opt := range sl.Options {
				if opt != val && opt != "mismatch_domain" && opt != "mismatch_seniority" && opt != "staff_plus" && opt != "manager" && opt != "no_sponsorship" && opt != "citizenship_or_clearance_required" {
					val = opt
					break
				}
			}
			if val == labels[sl.Name] {
				if sl.Options[0] != val {
					val = sl.Options[0]
				} else {
					val = sl.Options[1]
				}
			}
		}
		slots[sl.Name] = decide.SlotReading{
			Reading: decide.Answered,
			Value:   val,
			Jev:     &decide.JevCalib{Probability: 0.92},
		}
	}

	if f.spend != nil && f.costPerCall > 0 {
		if err := f.spend.Charge(ctx, "live_eval:"+f.backend, f.costPerCall); err != nil {
			return decide.Answer{}, err
		}
	}
	return decide.Answer{Backend: f.backend, Slots: slots}, nil
}

func loadFixtureForLiveTest(t *testing.T) (GoldenFixture, map[posting.Key]map[string]string) {
	t.Helper()
	fx, err := LoadGoldenFixture("testdata/drop_recall_golden.json")
	if err != nil {
		t.Fatalf("LoadGoldenFixture: %v", err)
	}
	byKey := make(map[posting.Key]map[string]string, len(fx.Postings))
	for _, p := range fx.Postings {
		if len(p.TriageLabels) > 0 {
			byKey[p.Key] = p.TriageLabels
		}
	}
	return fx, byKey
}

func TestRunLiveTriageEvalPassesWithExtraSlotsAndStatisticalTolerance(t *testing.T) {
	fx, byKey := loadFixtureForLiveTest(t)
	spendPath := filepath.Join(t.TempDir(), "spend.json")
	meter, err := NewLiveSpendMeter(spendPath, 0.50)
	if err != nil {
		t.Fatalf("NewLiveSpendMeter: %v", err)
	}

	// Simulate minor stochastic drift (e.g. 6 wrong out of 32 on role_fit and
	// domain_fit = 81.25%, and 5 wrong on seniority = 84.4%) — well within
	// statistical tolerance for baseline 0.75 / 0.80.
	dec := &fakeLiveDecider{
		backend:     "d1-3-ultra",
		byKey:       byKey,
		wrongSlots:  map[string]int{"role_fit": 6, "domain_fit": 6, "seniority": 5},
		spend:       meter,
		costPerCall: 0.002,
	}

	cfg := LiveEvalConfig{
		BudgetUSD: 0.50,
		Now:       func() time.Time { return time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC) },
	}
	rep, err := RunLiveTriageEval(context.Background(), fx, dec, "d1-3-ultra", meter, cfg)
	if err != nil {
		t.Fatalf("RunLiveTriageEval: %v", err)
	}
	if !rep.Passed {
		t.Fatalf("expected live eval to pass under minor drift, got failures: %v", rep.Failures)
	}
	if rep.Mode != GateModeLive {
		t.Errorf("mode = %q, want %q", rep.Mode, GateModeLive)
	}
	if !dec.seenSlots[jdtriage.SlotDomainFit] {
		t.Errorf("Triager did not send ExtraSlots domain_fit to Decider; seen=%v", dec.seenSlots)
	}
	for _, sl := range jdtriage.AllSlots() {
		if !dec.seenSlots[sl.Name] {
			t.Errorf("Triager did not send slot %q to Decider", sl.Name)
		}
	}
	if len(rep.Slots) != 5 {
		t.Fatalf("len(rep.Slots) = %d, want 5", len(rep.Slots))
	}
	if rep.SpendUSD <= 0 || rep.SpendUSD >= 0.50 {
		t.Errorf("unexpected SpendUSD = %v", rep.SpendUSD)
	}
	md := rep.Markdown()
	for _, want := range []string{"Live-Model Triage Evaluation Report (PASS)", "`domain_fit`", "Spend / Budget:"} {
		if !strings.Contains(md, want) {
			t.Errorf("live markdown missing %q:\n%s", want, md)
		}
	}
}

func TestRunLiveTriageEvalRejectsSignificantRegressionAndLowCoverage(t *testing.T) {
	fx, byKey := loadFixtureForLiveTest(t)

	// 18 wrong out of 32 on domain_fit (43.8% accuracy, Wilson 95% upper ~60.4% < 75%)
	// and 10 abstentions on work_mode (68.8% coverage < 85%).
	dec := &fakeLiveDecider{
		backend:      "d1-3-ultra",
		byKey:        byKey,
		wrongSlots:   map[string]int{"domain_fit": 18},
		abstainSlots: map[string]int{"work_mode": 10},
	}

	rep, err := RunLiveTriageEval(context.Background(), fx, dec, "d1-3-ultra", nil, LiveEvalConfig{BudgetUSD: 0.50})
	if err != nil {
		t.Fatalf("RunLiveTriageEval: %v", err)
	}
	if rep.Passed {
		t.Fatalf("expected live eval to fail on significant domain_fit regression and low work_mode coverage")
	}
	joined := strings.Join(rep.Failures, "\n")
	if !strings.Contains(joined, "domain_fit") || !strings.Contains(joined, "work_mode") {
		t.Errorf("failures should name both domain_fit and work_mode, got:\n%s", joined)
	}
}

func TestRunLiveTriageEvalFailsClosedOnBudgetExceeded(t *testing.T) {
	fx, byKey := loadFixtureForLiveTest(t)
	spendPath := filepath.Join(t.TempDir(), "spend.json")
	meter, err := NewLiveSpendMeter(spendPath, 0.01)
	if err != nil {
		t.Fatalf("NewLiveSpendMeter: %v", err)
	}

	dec := &fakeLiveDecider{
		backend:     "d1-3-ultra",
		byKey:       byKey,
		spend:       meter,
		costPerCall: 0.005, // hits $0.01 after 2 calls
	}

	rep, err := RunLiveTriageEval(context.Background(), fx, dec, "d1-3-ultra", meter, LiveEvalConfig{BudgetUSD: 0.01})
	if !errors.Is(err, decide.ErrBudget) {
		t.Fatalf("expected decide.ErrBudget, got err=%v", err)
	}
	if rep.Passed {
		t.Fatalf("expected failed report on budget exhaustion")
	}
	if dec.calls > 3 {
		t.Errorf("budget cap did not stop calls promptly: calls=%d", dec.calls)
	}

	// Also verify jev.Backend's wire convention: Allow returning ErrBudget is
	// surfaced as NotAsked with NotAskedReason == ReasonBudget and nil error.
	jevBudgetDec := testDeciderFunc(func(_ context.Context, q decide.Question) (decide.Answer, error) {
		slots := make(map[string]decide.SlotReading, len(q.Slots))
		for _, sl := range q.Slots {
			slots[sl.Name] = decide.SlotReading{
				Reading:        decide.NotAsked,
				NotAskedReason: decide.ReasonBudget,
				Detail:         string(decide.ReasonBudget),
			}
		}
		return decide.Answer{Backend: "d1-3-ultra", Slots: slots}, nil
	})
	rep2, err2 := RunLiveTriageEval(context.Background(), fx, jevBudgetDec, "d1-3-ultra", nil, LiveEvalConfig{BudgetUSD: 0.01})
	if !errors.Is(err2, decide.ErrBudget) || rep2.Passed {
		t.Fatalf("expected fail-closed decide.ErrBudget on ReasonBudget reading, got rep.Passed=%v err=%v", rep2.Passed, err2)
	}
}

type testDeciderFunc func(context.Context, decide.Question) (decide.Answer, error)

func (f testDeciderFunc) Decide(ctx context.Context, q decide.Question) (decide.Answer, error) {
	return f(ctx, q)
}

func TestNewLiveDeciderValidationFailsClosed(t *testing.T) {
	spendPath := filepath.Join(t.TempDir(), "spend.json")
	emptyEnv := func(string) string { return "" }

	if _, _, _, err := NewLiveDecider(LiveEvalConfig{Provider: "unknown", Getenv: emptyEnv}, spendPath); err == nil {
		t.Error("expected error for unknown provider")
	}
	if _, _, _, err := NewLiveDecider(LiveEvalConfig{Provider: "openrouter", BudgetUSD: 99.0, Getenv: emptyEnv}, spendPath); err == nil {
		t.Error("expected error for budget above MaxLiveEvalBudgetUSD")
	}
	if _, _, _, err := NewLiveDecider(LiveEvalConfig{Provider: "openrouter", BudgetUSD: 0.50, Getenv: emptyEnv}, spendPath); err == nil {
		t.Error("expected error when OPENROUTER_API_KEY is missing")
	}
	if _, _, _, err := NewLiveDecider(LiveEvalConfig{Provider: "subq", BudgetUSD: 0.50, Getenv: emptyEnv}, spendPath); err == nil {
		t.Error("expected error when SUBQ_API_KEY is missing")
	}
}
