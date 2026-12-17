package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/jev"
)

const (
	defaultWhatIfTriageCap       = 20
	maxWhatIfTriageCap           = 100
	defaultWhatIfTriageBudgetUSD = 0.50
	maxWhatIfTriageBudgetUSD     = 5.00
	whatIfTriageTimeout          = 3 * time.Minute
	maxWhatIfTriageChanges       = 40
)

// whatIfTriageOpts bounds an opt-in triage what-if sample run so it cannot
// spend unbounded tokens or run past its timeout.
type whatIfTriageOpts struct {
	Enabled   bool
	Cap       int
	BudgetUSD float64
	Timeout   time.Duration
}

// whatIfTriageChange records one judged posting whose role_fit reading changed
// under the draft TargetSummary.
type whatIfTriageChange struct {
	Key     posting.Key `json:"key"`
	Title   string      `json:"title"`
	Verdict string      `json:"verdict"`
	Before  string      `json:"before"`
	After   string      `json:"after"`
}

// whatIfTriage is the result of running a bounded triage sample on judged
// postings under a candidate TargetSummary without mutating the ledger.
type whatIfTriage struct {
	Cap                     int                  `json:"cap"`
	BudgetUSD               float64              `json:"budget_usd"`
	SpentUSD                float64              `json:"spent_usd"`
	Sampled                 int                  `json:"sampled"`
	Triaged                 int                  `json:"triaged"`
	Errors                  int                  `json:"errors,omitempty"`
	BudgetExhausted         bool                 `json:"budget_exhausted,omitempty"`
	TimedOut                bool                 `json:"timed_out,omitempty"`
	BeforeSensitivity       eval.Count           `json:"before_sensitivity"`
	AfterSensitivity        eval.Count           `json:"after_sensitivity"`
	BeforeSpecificity       eval.Count           `json:"before_specificity"`
	AfterSpecificity        eval.Count           `json:"after_specificity"`
	BeforePositive          int                  `json:"before_positive"`
	AfterPositive           int                  `json:"after_positive"`
	BeforeMismatchSeniority int                  `json:"before_mismatch_seniority"`
	AfterMismatchSeniority  int                  `json:"after_mismatch_seniority"`
	AUC                     []shadowAUC          `json:"auc"`
	Changes                 []whatIfTriageChange `json:"changes,omitempty"`
	ChangesTotal            int                  `json:"changes_total,omitempty"`
	Error                   string               `json:"error,omitempty"`
}

// runSpendCap enforces both a per-run USD cap and an underlying daily cap.
type runSpendCap struct {
	mu        sync.Mutex
	daily     decide.Spend
	runCapUSD float64
	spentUSD  float64
}

var _ decide.Spend = (*runSpendCap)(nil)

func (c *runSpendCap) Allow(ctx context.Context, key string) error {
	c.mu.Lock()
	over := c.spentUSD >= c.runCapUSD-1e-12
	c.mu.Unlock()
	if over {
		return decide.ErrBudget
	}
	if c.daily != nil {
		return c.daily.Allow(ctx, key)
	}
	return nil
}

func (c *runSpendCap) Charge(ctx context.Context, key string, usd float64) error {
	if !math.IsNaN(usd) && !math.IsInf(usd, 0) && usd > 0 {
		c.mu.Lock()
		c.spentUSD += usd
		c.mu.Unlock()
	}
	if c.daily != nil {
		return c.daily.Charge(ctx, key, usd)
	}
	return nil
}

func (c *runSpendCap) Spent() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.spentUSD
}

// openWhatIfTriager builds the decider for the opt-in triage what-if mode.
// Tests replace it with an offline decider.
var openWhatIfTriager = defaultOpenWhatIfTriager

func defaultOpenWhatIfTriager(ctx context.Context, cfg config.Config, stateDir string, spend decide.Spend) (decide.Decider, error) {
	if !cfg.DecisionConfigured() {
		return nil, errors.New("no decision model is configured (set decide.openrouter_model)")
	}
	w := &wired{cfg: cfg, stateDir: stateDir, warn: io.Discard}
	d, err := egress.New(egress.Config{AllowedHosts: cfg.AllowedHosts})
	if err != nil {
		return nil, fmt.Errorf("egress: %w", err)
	}
	jb, err := w.decisionBackend(ctx, jev.Config{
		Descriptions: triageDescriptions(cfg.Decide),
		Instructions: triageInstructions(cfg.Decide),
		Spend:        spend,
		SpendKey:     openRouterSpendKey,
	}, "", d)
	if err != nil {
		return nil, err
	}
	return decide.NewRouter(jb), nil
}

// runWhatIfTriage runs an opt-in, strictly bounded triage sample on judged
// postings under draft, measuring before-and-after role_fit sensitivity and
// Relevance AUC without writing to the ledger.
func (e *env) runWhatIfTriage(ctx context.Context, cfg config.Config, draft string, recs []ledger.Record, done map[posting.Key]eval.Entry, in *insight, w jobinsight.Weights, eng func(posting.Key) bool, opts whatIfTriageOpts) *whatIfTriage {
	out := &whatIfTriage{
		Cap:       opts.Cap,
		BudgetUSD: opts.BudgetUSD,
		AUC:       []shadowAUC{},
	}
	dcfg := cfg
	dcfg.TargetSummary = draft
	if err := checkPromptSummary(dcfg, e.stateDir, true); err != nil {
		out.Error = err.Error()
		return out
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = whatIfTriageTimeout
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	dailyCapUSD := cfg.Decide.DailyUSD.OpenRouter
	if math.IsNaN(dailyCapUSD) || math.IsInf(dailyCapUSD, 0) || dailyCapUSD <= 0 {
		dailyCapUSD = opts.BudgetUSD
	}
	daily, err := decide.NewDailyCap(filepath.Join(e.stateDir, "budget", openRouterBudgetFile), dailyCapUSD)
	if err != nil {
		out.Error = "daily budget: " + err.Error()
		return out
	}
	spend := &runSpendCap{daily: daily, runCapUSD: opts.BudgetUSD}

	decider, err := openWhatIfTriager(tctx, cfg, e.stateDir, spend)
	if err != nil {
		out.Error = "triager: " + err.Error()
		return out
	}

	// Pick up to opts.Cap judged postings deterministically, prioritizing those
	// that have a baseline answered role_fit reading.
	type candidate struct {
		idx     int
		rec     ledger.Record
		verdict string
		hasBase bool
	}
	var cands []candidate
	for i, r := range recs {
		ent, ok := done[r.Key]
		if !ok {
			continue
		}
		v := ent.Labels[eval.WouldApply]
		if _, judged := eval.ModeYesOrMaybe.Remap(v, false); !judged {
			continue
		}
		pre := ledger.AnnTriagePrefix + "role_fit"
		hasBase := r.Annotations[pre+ledger.AnnTriageSuffixReading] == string(decide.Answered) && r.Annotations[pre] != ""
		cands = append(cands, candidate{idx: i, rec: r, verdict: v, hasBase: hasBase})
	}
	slices.SortFunc(cands, func(a, b candidate) int {
		if a.hasBase != b.hasBase {
			if a.hasBase {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.rec.Key, b.rec.Key)
	})
	if len(cands) > opts.Cap {
		cands = cands[:opts.Cap]
	}
	out.Sampled = len(cands)

	triager := jdtriage.Triager{D: decider, TargetSummary: draft, ExtraSlots: triageExtraSlots(cfg.Decide)}
	overrides := make(map[posting.Key]decide.Answer, len(cands))

	for _, c := range cands {
		if err := tctx.Err(); err != nil {
			out.TimedOut = true
			break
		}
		if err := spend.Allow(tctx, openRouterSpendKey); err != nil {
			if errors.Is(err, decide.ErrBudget) {
				out.BudgetExhausted = true
				break
			}
			out.Error = err.Error()
			break
		}
		ans, err := triager.Triage(tctx, c.rec.Posting)
		if err != nil {
			switch {
			case errors.Is(err, decide.ErrBudget):
				out.BudgetExhausted = true
			case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || tctx.Err() != nil:
				out.TimedOut = true
			default:
				out.Errors++
				continue
			}
			break
		}
		out.Triaged++
		overrides[c.rec.Key] = ans

		isWanted := c.verdict == "yes" || c.verdict == "maybe"
		pre := ledger.AnnTriagePrefix + "role_fit"
		beforeVal := ""
		if c.rec.Annotations[pre+ledger.AnnTriageSuffixReading] == string(decide.Answered) {
			beforeVal = c.rec.Annotations[pre]
		}
		if beforeVal != "" {
			tallyRoleFit(beforeVal, isWanted, &out.BeforeSensitivity, &out.BeforeSpecificity, &out.BeforePositive, &out.BeforeMismatchSeniority)
		}
		afterVal := ""
		if d, ok := ans.Slots["role_fit"]; ok && d.Reading == decide.Answered && d.Value != "" {
			afterVal = d.Value
			tallyRoleFit(afterVal, isWanted, &out.AfterSensitivity, &out.AfterSpecificity, &out.AfterPositive, &out.AfterMismatchSeniority)
		}
		if beforeVal != afterVal {
			out.ChangesTotal++
			if len(out.Changes) < maxWhatIfTriageChanges {
				bLabel, aLabel := beforeVal, afterVal
				if bLabel == "" {
					bLabel = eval.NoReading
				}
				if aLabel == "" {
					aLabel = eval.NoReading
				}
				out.Changes = append(out.Changes, whatIfTriageChange{
					Key:     c.rec.Key,
					Title:   oneLine(c.rec.Posting.Title, 120),
					Verdict: c.verdict,
					Before:  bLabel,
					After:   aLabel,
				})
			}
		}
	}
	out.SpentUSD = spend.Spent()

	if len(overrides) > 0 {
		baseRel := make([]float64, len(recs))
		afterRel := make([]float64, len(recs))
		for i, r := range recs {
			baseIn := jobinsight.InputsFor(r, in.rc)
			baseRel[i] = jobinsight.ScoreWith(baseIn, w).Relevance
			if ans, ok := overrides[r.Key]; ok {
				afterIn := applyTriageAnswer(baseIn, ans)
				afterRel[i] = jobinsight.ScoreWith(afterIn, w).Relevance
			} else {
				afterRel[i] = baseRel[i]
			}
		}
		sv := compareArms("draft summary, triage sample", recs, done, eng, baseRel, afterRel)
		out.AUC = sv.AUC
	}
	return out
}

func tallyRoleFit(val string, isWanted bool, sens, spec *eval.Count, pos, misSen *int) {
	isPos := eval.PositiveReadings[val]
	if isPos {
		*pos++
	}
	if val == "mismatch_seniority" {
		*misSen++
	}
	if isWanted {
		sens.N++
		if isPos {
			sens.Wanted++
		}
	} else {
		spec.N++
		if !isPos {
			spec.Wanted++
		}
	}
}

func slotFromReading(d decide.SlotReading, backend string) jobinsight.Slot {
	s := jobinsight.Slot{
		Value:    d.Value,
		Answered: d.Reading == decide.Answered,
		Backend:  backend,
	}
	if d.Jev != nil {
		s.P = d.Jev.Probability
		s.HasP = true
	}
	return s
}

func applyTriageAnswer(in jobinsight.Inputs, ans decide.Answer) jobinsight.Inputs {
	if d, ok := ans.Slots["role_fit"]; ok {
		in.RoleFit = slotFromReading(d, ans.Backend)
	}
	if d, ok := ans.Slots["seniority"]; ok {
		in.Seniority = slotFromReading(d, ans.Backend)
	}
	if d, ok := ans.Slots[jdtriage.SlotDomainFit]; ok {
		in.DomainFit = slotFromReading(d, ans.Backend)
	}
	return in
}

func (t *whatIfTriage) Markdown() string {
	var b strings.Builder
	b.WriteString("\n### Triage sample what-if (opt-in, bounded)\n\n")
	if t.Error != "" {
		fmt.Fprintf(&b, "not completed: %s\n", t.Error)
		return b.String()
	}
	fmt.Fprintf(&b, "- bounds: posting cap %d, budget cap $%.2f (spent $%.4f)\n", t.Cap, t.BudgetUSD, t.SpentUSD)
	fmt.Fprintf(&b, "- sampled: %d judged postings, triaged: %d", t.Sampled, t.Triaged)
	if t.Errors > 0 {
		fmt.Fprintf(&b, ", errors: %d", t.Errors)
	}
	if t.BudgetExhausted {
		b.WriteString(" (stopped: budget cap reached)")
	}
	if t.TimedOut {
		b.WriteString(" (stopped: timeout reached)")
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "- role_fit sensitivity (wanted read as strong_fit/partial_fit): before %s -> after %s\n", t.BeforeSensitivity, t.AfterSensitivity)
	fmt.Fprintf(&b, "- role_fit specificity (unwanted not read as positive): before %s -> after %s\n", t.BeforeSpecificity, t.AfterSpecificity)
	fmt.Fprintf(&b, "- positive readings in sample: %d -> %d; mismatch_seniority in sample: %d -> %d\n", t.BeforePositive, t.AfterPositive, t.BeforeMismatchSeniority, t.AfterMismatchSeniority)
	if len(t.AUC) > 0 {
		b.WriteString("\n| mode | wanted / unwanted | AUC of Relevance, before (95%; exact p) | with draft triage (95%; exact p) |\n|---|---|---|---|\n")
		for _, a := range t.AUC {
			if !a.OK {
				fmt.Fprintf(&b, "| %s | %d / %d | insufficient | insufficient |\n", a.Mode, a.Pos, a.Neg)
				continue
			}
			fmt.Fprintf(&b, "| %s | %d / %d | %.2f (%.2f-%.2f; p %.3f) | %.2f (%.2f-%.2f; p %.3f) |\n", a.Mode, a.Pos, a.Neg, a.Base, a.BaseLo, a.BaseHi, a.BaseP, a.Spare, a.SpareLo, a.SpareHi, a.SpareP)
		}
	}
	if len(t.Changes) > 0 {
		b.WriteString("\n| posting | answer | role_fit before | role_fit after |\n|---|---|---|---|\n")
		for _, ch := range t.Changes {
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", strings.ReplaceAll(ch.Title, "|", "/"), ch.Verdict, ch.Before, ch.After)
		}
		if t.ChangesTotal > len(t.Changes) {
			fmt.Fprintf(&b, "\n(%d more changes not listed)\n", t.ChangesTotal-len(t.Changes))
		}
	}
	return b.String()
}
