package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/decide"
	"github.com/bharathvbcr/decide/jev"
)

const (
	// DefaultLiveEvalBudgetUSD is the default per-run spend cap for live-model
	// CI evaluations.
	DefaultLiveEvalBudgetUSD = 0.50
	// MaxLiveEvalBudgetUSD bounds the configurable per-run spend cap so a typo
	// in workflow inputs cannot authorize unbounded API spend.
	MaxLiveEvalBudgetUSD = 5.00
	// DefaultLiveMinCoverage is the minimum fraction of labeled postings a live
	// model must answer per slot before accuracy is accepted.
	DefaultLiveMinCoverage = 0.85
	// DefaultLiveMaxAccuracyDrop is the hard floor below baseline accuracy that
	// fails regardless of Wilson confidence interval width.
	DefaultLiveMaxAccuracyDrop = 0.15
	// DefaultLiveMaxFalseDropShare is the maximum tolerated observed wanted
	// false-drop share on non-boundary baseline postings during a live run.
	DefaultLiveMaxFalseDropShare = 0.10
)

// DefaultLiveSlotBaselines are the per-slot baseline accuracy targets used by
// the live-model CI evaluation. Statistical tolerance allows minor stochastic
// variance as long as the 95% Wilson CI upper bound clears the baseline and
// observed accuracy stays above baseline - MaxAccuracyDrop.
var DefaultLiveSlotBaselines = map[string]float64{
	"role_fit":    0.75,
	"seniority":   0.80,
	"sponsorship": 0.85,
	"work_mode":   0.85,
	"domain_fit":  0.75,
}

// GoldenFixture is the decoded structure of testdata/drop_recall_golden.json,
// shared between the offline deterministic gate and the live-model evaluation.
type GoldenFixture struct {
	SchemaVersion  int                   `json:"schema_version"`
	Description    string                `json:"description"`
	TargetSummary  string                `json:"target_summary"`
	PrimaryBackend string                `json:"primary_backend"`
	ShadowBackend  string                `json:"shadow_backend"`
	Exclude        config.Exclude        `json:"exclude"`
	TitleSignals   config.TitleSignals   `json:"title_signals"`
	DropRules      []GoldenDropRule      `json:"drop_rules"`
	Postings       []GoldenPosting       `json:"postings"`
	PrefilterDrops []GoldenPrefilterDrop `json:"prefilter_drops"`
	ClosedPostings []GoldenClosedPosting `json:"closed_postings"`
}

// GoldenDropRule is a drop rule entry in the golden fixture.
type GoldenDropRule struct {
	Slot              string   `json:"slot"`
	Values            []string `json:"values"`
	MinOpenRouterProb float64  `json:"min_openrouter_prob,omitempty"`
	MinLappiScore     float64  `json:"min_lappi_score,omitempty"`
}

// GoldenPosting is one synthetic posting in the golden fixture.
type GoldenPosting struct {
	Key                             posting.Key                   `json:"key"`
	Company                         string                        `json:"company"`
	Title                           string                        `json:"title"`
	Location                        string                        `json:"location"`
	Remote                          bool                          `json:"remote,omitempty"`
	Description                     string                        `json:"description"`
	WouldApply                      string                        `json:"would_apply"`
	ExpectedCell                    string                        `json:"expected_cell"`
	ExpectedStatus                  posting.Status                `json:"expected_status,omitempty"`
	ExpectedExcludeMatch            bool                          `json:"expected_exclude_match,omitempty"`
	ExpectedTitleDrop               bool                          `json:"expected_title_drop,omitempty"`
	ExpectedLocationUnreadable      bool                          `json:"expected_location_unreadable,omitempty"`
	ExpectedFalseDrop               bool                          `json:"expected_false_drop,omitempty"`
	CheckTitleUnless                bool                          `json:"check_title_unless,omitempty"`
	CheckStaffTitleDescGuard        bool                          `json:"check_staff_title_desc_guard,omitempty"`
	CheckStaffEmptyDescGuard        bool                          `json:"check_staff_empty_desc_guard,omitempty"`
	CheckStaffModelDescGuard        bool                          `json:"check_staff_model_desc_guard,omitempty"`
	CheckExcludeOverTitlePrecedence bool                          `json:"check_exclude_over_title_precedence,omitempty"`
	TriageLabels                    map[string]string             `json:"triage_labels,omitempty"`
	Primary                         map[string]decide.SlotReading `json:"primary,omitempty"`
	Shadow                          map[string]decide.SlotReading `json:"shadow,omitempty"`
}

// GoldenPrefilterDrop is a listing-time pre-ledger drop in the golden fixture.
type GoldenPrefilterDrop struct {
	Company      string `json:"company"`
	Title        string `json:"title"`
	Location     string `json:"location"`
	Remote       bool   `json:"remote,omitempty"`
	WouldApply   string `json:"would_apply"`
	ExpectedRule string `json:"expected_rule"`
}

// GoldenClosedPosting is a closed posting in the golden fixture.
type GoldenClosedPosting struct {
	Key          posting.Key `json:"key"`
	Company      string      `json:"company"`
	Title        string      `json:"title"`
	Location     string      `json:"location"`
	ClosedClass  string      `json:"closed_class"`
	WouldApply   string      `json:"would_apply"`
	ExpectedCell string      `json:"expected_cell"`
}

// ToPosting converts a GoldenPosting into a posting.Posting.
func (g GoldenPosting) ToPosting(now time.Time) posting.Posting {
	return posting.Posting{
		Key:         g.Key,
		ATS:         posting.Greenhouse,
		Company:     g.Company,
		Title:       g.Title,
		Location:    g.Location,
		Remote:      g.Remote,
		URL:         "https://example.invalid/jobs/" + string(g.Key),
		Description: g.Description,
		SeenAt:      now,
	}
}

// LoadGoldenFixture reads and decodes a golden fixture file.
func LoadGoldenFixture(path string) (GoldenFixture, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return GoldenFixture{}, fmt.Errorf("eval: read golden fixture %s: %w", path, err)
	}
	var fx GoldenFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		return GoldenFixture{}, fmt.Errorf("eval: parse golden fixture %s: %w", path, err)
	}
	if fx.SchemaVersion != 1 {
		return GoldenFixture{}, fmt.Errorf("eval: golden fixture schema_version = %d, want 1", fx.SchemaVersion)
	}
	return fx, nil
}

// LiveEvalConfig configures a live-model triage evaluation run.
type LiveEvalConfig struct {
	Provider          string
	Model             string
	BudgetUSD         float64
	TargetSummary     string
	SlotBaselines     map[string]float64
	MinCoverage       float64
	MaxAccuracyDrop   float64
	MaxFalseDropShare float64
	// Getenv resolves API key environment variables; defaults to os.Getenv.
	Getenv func(string) string
	// Now returns the timestamp for the report; defaults to time.Now.
	Now func() time.Time
}

func (c LiveEvalConfig) withDefaults(targetSummary string) LiveEvalConfig {
	if c.Provider == "" {
		c.Provider = config.DecisionOpenRouter
	}
	if c.BudgetUSD <= 0 {
		c.BudgetUSD = DefaultLiveEvalBudgetUSD
	}
	if c.TargetSummary == "" {
		c.TargetSummary = targetSummary
	}
	if len(c.SlotBaselines) == 0 {
		c.SlotBaselines = make(map[string]float64, len(DefaultLiveSlotBaselines))
		for k, v := range DefaultLiveSlotBaselines {
			c.SlotBaselines[k] = v
		}
	}
	if c.MinCoverage <= 0 {
		c.MinCoverage = DefaultLiveMinCoverage
	}
	if c.MaxAccuracyDrop <= 0 {
		c.MaxAccuracyDrop = DefaultLiveMaxAccuracyDrop
	}
	if c.MaxFalseDropShare <= 0 {
		c.MaxFalseDropShare = DefaultLiveMaxFalseDropShare
	}
	if c.Getenv == nil {
		c.Getenv = os.Getenv
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return c
}

// LiveSpendMeter wraps decide.DailyCap so callers can enforce the strict
// decide/spend.go budget while reading back the run's total spend for reporting.
type LiveSpendMeter struct {
	cap   *decide.DailyCap
	mu    sync.Mutex
	total float64
}

var _ decide.Spend = (*LiveSpendMeter)(nil)

// NewLiveSpendMeter creates a file-backed DailyCap at spendPath bounded by budgetUSD.
func NewLiveSpendMeter(spendPath string, budgetUSD float64) (*LiveSpendMeter, error) {
	if math.IsNaN(budgetUSD) || math.IsInf(budgetUSD, 0) || budgetUSD <= 0 || budgetUSD > MaxLiveEvalBudgetUSD {
		return nil, fmt.Errorf("eval: live eval budget $%.4f must be in (0, $%.2f]", budgetUSD, MaxLiveEvalBudgetUSD)
	}
	cap, err := decide.NewDailyCap(spendPath, budgetUSD)
	if err != nil {
		return nil, err
	}
	return &LiveSpendMeter{cap: cap}, nil
}

// Allow delegates to decide.DailyCap.Allow (returning decide.ErrBudget when exhausted).
func (m *LiveSpendMeter) Allow(ctx context.Context, key string) error {
	return m.cap.Allow(ctx, key)
}

// Charge delegates to decide.DailyCap.Charge and records the charged USD for reporting.
func (m *LiveSpendMeter) Charge(ctx context.Context, key string, usd float64) error {
	if err := m.cap.Charge(ctx, key, usd); err != nil {
		return err
	}
	m.mu.Lock()
	m.total += usd
	m.mu.Unlock()
	return nil
}

// TotalUSD returns the total USD charged in this run.
func (m *LiveSpendMeter) TotalUSD() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.total
}

// LiveTriageDescriptions returns the slot -> option -> description map for all
// five triage slots (the four fixture slots plus domain_fit).
func LiveTriageDescriptions() map[string]map[string]string {
	desc := jdtriage.Descriptions()
	desc[jdtriage.SlotDomainFit] = jdtriage.DomainFitDescriptions()
	return desc
}

// LiveTriageInstructions returns per-slot question text for providers that ask
// each slot independently (SubQ, Gemini), and nil for OpenRouter.
func LiveTriageInstructions(providerID string) map[string]string {
	if providerID == config.DecisionOpenRouter || providerID == "" {
		return nil
	}
	instr := make(map[string]string, len(jdtriage.Families)+1)
	for _, fam := range jdtriage.Families {
		instr[fam.Slot.Name] = fam.Question
	}
	instr[jdtriage.SlotDomainFit] = jdtriage.DomainFitPrompt
	return instr
}

// NewLiveDecider constructs a real decide.Decider backed by decide/jev,
// egress.Client, and decide.DailyCap for the configured decision provider.
// It fails closed if the provider is invalid, the budget is out of range,
// or the required API key is missing.
func NewLiveDecider(cfg LiveEvalConfig, spendPath string) (decide.Decider, string, *LiveSpendMeter, error) {
	cfg = cfg.withDefaults("")
	p, ok := config.LookupDecisionProvider(cfg.Provider)
	if !ok {
		return nil, "", nil, fmt.Errorf("eval: unknown decision provider %q", cfg.Provider)
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = p.DefaultModel
	}
	backendName := config.BackendName(model)

	meter, err := NewLiveSpendMeter(spendPath, cfg.BudgetUSD)
	if err != nil {
		return nil, "", nil, err
	}

	doer, err := egress.New(egress.Config{
		AllowedHosts: []string{p.Host},
		Timeout:      30 * time.Second,
	})
	if err != nil {
		return nil, "", nil, fmt.Errorf("eval: egress client for %s: %w", p.Host, err)
	}

	jc := jev.Config{
		Endpoint:        p.Endpoint,
		Model:           model,
		Name:            backendName,
		Descriptions:    LiveTriageDescriptions(),
		Instructions:    LiveTriageInstructions(p.ID),
		Spend:           meter,
		SpendKey:        "live_eval:" + backendName,
		InputUSDPerMTok: p.InputUSDPerMTok,
	}
	if p.Gemini {
		jc.Wire = jev.WireGemini
	}
	if p.ID == config.DecisionOpenRouter {
		jc.KeyEnv = jev.DefaultKeyEnv
		jc.Getenv = cfg.Getenv
	} else {
		var key string
		for _, envName := range p.KeyEnvs {
			if v := strings.TrimSpace(cfg.Getenv(envName)); v != "" {
				key = v
				break
			}
		}
		if key == "" {
			return nil, "", nil, fmt.Errorf("eval: missing API key for provider %s (set %s)", p.ID, strings.Join(p.KeyEnvs, " or "))
		}
		jc.Key = key
	}

	jb, err := jev.New(jc, doer)
	if err != nil {
		return nil, "", nil, fmt.Errorf("eval: init decision backend %s: %w", p.ID, err)
	}
	return decide.NewRouter(jb), backendName, meter, nil
}

// failClosedTriager wraps jdtriage.Triager so any budget exhaustion or fatal
// backend error is captured and surfaced immediately to the caller.
type failClosedTriager struct {
	inner     jdtriage.Triager
	mu        sync.Mutex
	budgetErr error
	lastErr   error
}

func (f *failClosedTriager) Triage(ctx context.Context, p posting.Posting) (decide.Answer, error) {
	ans, err := f.inner.Triage(ctx, p)
	if err != nil {
		f.mu.Lock()
		f.lastErr = err
		if errors.Is(err, decide.ErrBudget) {
			f.budgetErr = err
		}
		f.mu.Unlock()
		return ans, err
	}
	for _, sr := range ans.Slots {
		if sr.Reading == decide.NotAsked && sr.NotAskedReason == decide.ReasonBudget {
			f.mu.Lock()
			f.budgetErr = decide.ErrBudget
			f.lastErr = decide.ErrBudget
			f.mu.Unlock()
			return ans, decide.ErrBudget
		}
	}
	return ans, nil
}

func (f *failClosedTriager) BudgetErr() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.budgetErr
}

// buildGoldenDropPolicy constructs the pipeline.DropPolicy and eval.DropRule
// slice for a GoldenFixture using backendName as the primary probability backend.
func buildGoldenDropPolicy(fx GoldenFixture, backendName string) (pipeline.DropPolicy, []DropRule) {
	pRules := make([]pipeline.DropRule, len(fx.DropRules))
	eRules := make([]DropRule, len(fx.DropRules))
	for i, r := range fx.DropRules {
		pRules[i] = pipeline.DropRule{
			Slot:              r.Slot,
			Values:            r.Values,
			MinOpenRouterProb: r.MinOpenRouterProb,
			MinLappiScore:     r.MinLappiScore,
		}
		eRules[i] = DropRule{Slot: r.Slot, Values: r.Values}
	}
	policy := pipeline.DropPolicy{
		Rules:      pRules,
		OpenRouter: backendName,
		ReadTitle: func(title string) []pipeline.TitleReading {
			reads := fx.TitleSignals.Reads(title)
			out := make([]pipeline.TitleReading, len(reads))
			for i, r := range reads {
				out[i] = pipeline.TitleReading{Slot: r.Slot, Value: r.Value, Matched: r.Matched}
			}
			return out
		},
		Exclude:                  fx.Exclude.Match,
		ExcludeUnreadable:        fx.Exclude.LocationUnreadable,
		ExcludeReadsDescriptions: fx.Exclude.ReadsDescriptions,
	}
	return policy, eRules
}

// RunLiveTriageEval executes jdtriage.Triager (with ExtraSlots for domain_fit)
// across the golden corpus through pipeline.Runner, enforces spend fail-closed,
// evaluates all five triage slots with statistical tolerance bounds, and
// returns a structured GateReport.
func RunLiveTriageEval(ctx context.Context, fx GoldenFixture, d decide.Decider, backendName string, meter *LiveSpendMeter, cfg LiveEvalConfig) (GateReport, error) {
	cfg = cfg.withDefaults(fx.TargetSummary)
	now := cfg.Now().UTC()

	tmpDir, err := os.MkdirTemp("", "vani-live-eval-*")
	if err != nil {
		return GateReport{}, fmt.Errorf("eval: temp ledger dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	l, err := ledger.Open(filepath.Join(tmpDir, "ledger"))
	if err != nil {
		return GateReport{}, fmt.Errorf("eval: ledger.Open: %w", err)
	}
	defer func() { _ = l.Close() }()

	for _, g := range fx.Postings {
		p := g.ToPosting(now)
		ev := ledger.Event{
			V:       ledger.SchemaVersion,
			At:      now,
			SeenAt:  now,
			Key:     g.Key,
			Status:  posting.Live,
			Posting: &p,
			Reason:  "live eval ingest",
		}
		if err := l.Append(ctx, ev); err != nil {
			return GateReport{}, fmt.Errorf("eval: ledger.Append(%s): %w", g.Key, err)
		}
	}

	policy, evalRules := buildGoldenDropPolicy(fx, backendName)
	triager := &failClosedTriager{
		inner: jdtriage.Triager{
			D:             d,
			TargetSummary: cfg.TargetSummary,
			ExtraSlots:    []decide.Slot{jdtriage.DomainFitSlot()},
		},
	}

	runner := &pipeline.Runner{
		Ledger:      l,
		Triager:     triager,
		Policy:      policy,
		Now:         func() time.Time { return now },
		SkipScoring: true,
		SkipExplain: true,
	}

	var failures []string
	for _, g := range fx.Postings {
		if err := runner.Advance(ctx, g.Key); err != nil {
			if errors.Is(err, decide.ErrBudget) || triager.BudgetErr() != nil {
				return buildFailedLiveReport(cfg, backendName, meter, now, fmt.Sprintf("spend budget of $%.2f exceeded at %s: %v", cfg.BudgetUSD, g.Key, err)), decide.ErrBudget
			}
			return buildFailedLiveReport(cfg, backendName, meter, now, fmt.Sprintf("runner.Advance(%s): %v", g.Key, err)), err
		}
		if bErr := triager.BudgetErr(); bErr != nil {
			return buildFailedLiveReport(cfg, backendName, meter, now, fmt.Sprintf("spend budget of $%.2f exceeded at %s: %v", cfg.BudgetUSD, g.Key, bErr)), decide.ErrBudget
		}
	}

	recs := l.All()
	recByKey := make(map[posting.Key]ledger.Record, len(recs))
	for _, r := range recs {
		recByKey[r.Key] = r
	}

	// Build recall members, audit labels, and evaluate non-boundary false drops.
	members := make([]RecallMember, 0, len(fx.Postings)+len(fx.ClosedPostings))
	auditLabels := make(map[posting.Key]Entry, len(fx.Postings)+len(fx.PrefilterDrops)+len(fx.ClosedPostings))
	nonBoundaryWanted := 0
	nonBoundaryFalseDropped := 0

	for _, g := range fx.Postings {
		rec := recByKey[g.Key]
		isDropped := rec.Status == posting.Dropped
		class := DropClass(rec, evalRules)
		cell := AuditCell(AuditCandidate{Key: rec.Key, Dropped: isDropped, Class: class})
		members = append(members, RecallMember{Key: g.Key, Cell: cell})
		src := cell
		if cell == CellKept {
			src = "decile:10"
		}
		auditLabels[g.Key] = Entry{
			V:       SchemaVersion,
			Key:     g.Key,
			Labels:  map[string]string{WouldApply: g.WouldApply},
			Source:  src,
			PSelect: 0.25,
		}
		if !g.ExpectedFalseDrop && (g.WouldApply == "yes" || g.WouldApply == "maybe") {
			nonBoundaryWanted++
			if isDropped {
				nonBoundaryFalseDropped++
			}
		}
	}

	// Include prefilter drops and closed postings in auditLabels for completeness.
	pfSample := pipeline.NewPrefilterSample(50)
	dropListed := policy.ListedDropsRecorded(func(post posting.Posting, rule string) {
		pfSample.Note(post, rule, "2026-W44", now)
	})
	pfWouldApply := make(map[posting.Key]string, len(fx.PrefilterDrops))
	for _, pf := range fx.PrefilterDrops {
		p := posting.Posting{ATS: posting.Greenhouse, Company: pf.Company, Title: pf.Title, Location: pf.Location, Remote: pf.Remote}
		if dropListed != nil && dropListed(p) {
			pfWouldApply[pipeline.PrefilterKey(p)] = pf.WouldApply
		}
	}
	pfRows, _ := pfSample.Week("2026-W44")
	for _, row := range pfRows {
		cell := AuditCell(AuditCandidate{Key: row.Key, Dropped: true, Class: row.Class()})
		auditLabels[row.Key] = Entry{
			V:       SchemaVersion,
			Key:     row.Key,
			Labels:  map[string]string{WouldApply: pfWouldApply[row.Key]},
			Source:  cell,
			PSelect: 0.5,
		}
	}
	for _, cp := range fx.ClosedPostings {
		cell := AuditCell(AuditCandidate{Key: cp.Key, Closed: true, Class: cp.ClosedClass})
		members = append(members, RecallMember{Key: cp.Key, Cell: cell})
		auditLabels[cp.Key] = Entry{
			V:       SchemaVersion,
			Key:     cp.Key,
			Labels:  map[string]string{WouldApply: cp.WouldApply},
			Source:  cell,
			PSelect: 0.5,
		}
	}

	dr := BuildDropRecall(auditLabels, members)
	rel := BuildRelevance(auditLabels, recs, nil, DefaultPrecisionKs, Names{OpenRouter: backendName, UseDomainFit: true})

	// Evaluate all five triage slots with statistical tolerance bounds.
	slots := make([]GateSlotVerdict, 0, len(jdtriage.AllSlots()))
	for _, sl := range jdtriage.AllSlots() {
		labeled, answered, correct := 0, 0, 0
		pre := ledger.AnnTriagePrefix + sl.Name
		for _, g := range fx.Postings {
			want := g.TriageLabels[sl.Name]
			if want == "" || want == Skip {
				continue
			}
			labeled++
			rec := recByKey[g.Key]
			if rec.Annotations[pre+ledger.AnnTriageSuffixReading] == string(decide.Answered) {
				answered++
				if rec.Annotations[pre] == want {
					correct++
				}
			}
		}
		var cov, acc float64
		if labeled > 0 {
			cov = float64(answered) / float64(labeled)
		}
		if answered > 0 {
			acc = float64(correct) / float64(answered)
		}
		lo, hi, _ := Wilson(correct, answered)
		baseline := cfg.SlotBaselines[sl.Name]
		delta := acc - baseline
		verdict := "pass"
		hardFloor := math.Max(0, baseline-cfg.MaxAccuracyDrop)

		switch {
		case labeled == 0:
			verdict = "fail: no labeled postings"
			failures = append(failures, fmt.Sprintf("slot %s has 0 labeled postings", sl.Name))
		case cov < cfg.MinCoverage:
			verdict = fmt.Sprintf("fail: coverage %.1f%% < %.1f%%", 100*cov, 100*cfg.MinCoverage)
			failures = append(failures, fmt.Sprintf("slot %s %s", sl.Name, verdict))
		case hi < baseline:
			verdict = fmt.Sprintf("fail: 95%% CI upper %.1f%% < baseline %.1f%%", 100*hi, 100*baseline)
			failures = append(failures, fmt.Sprintf("slot %s %s (acc=%.1f%%, n=%d)", sl.Name, verdict, 100*acc, answered))
		case acc < hardFloor:
			verdict = fmt.Sprintf("fail: accuracy %.1f%% < hard floor %.1f%%", 100*acc, 100*hardFloor)
			failures = append(failures, fmt.Sprintf("slot %s %s", sl.Name, verdict))
		}

		slots = append(slots, GateSlotVerdict{
			Slot:             sl.Name,
			Labeled:          labeled,
			Answered:         answered,
			Correct:          correct,
			Coverage:         cov,
			Accuracy:         acc,
			AccuracyLo:       lo,
			AccuracyHi:       hi,
			BaselineAccuracy: baseline,
			AccuracyDelta:    delta,
			Verdict:          verdict,
		})
	}

	if nonBoundaryWanted > 0 {
		falseDropShare := float64(nonBoundaryFalseDropped) / float64(nonBoundaryWanted)
		if falseDropShare > cfg.MaxFalseDropShare {
			failures = append(failures, fmt.Sprintf("non-boundary wanted false-drop share %.1f%% (%d/%d) exceeds limit %.1f%%",
				100*falseDropShare, nonBoundaryFalseDropped, nonBoundaryWanted, 100*cfg.MaxFalseDropShare))
		}
	}

	var spendUSD float64
	if meter != nil {
		spendUSD = meter.TotalUSD()
	}

	rep := GateReport{
		Mode:        GateModeLive,
		GeneratedAt: now,
		Backend:     backendName,
		SpendUSD:    spendUSD,
		BudgetUSD:   cfg.BudgetUSD,
		Overall:     BuildGateRecallSummary(dr),
		Classes:     BuildGateClasses(dr),
		Closed:      rel.Closed,
		Slots:       slots,
		DropRecall:  dr,
		Passed:      len(failures) == 0,
		Failures:    failures,
	}
	return rep, nil
}

func buildFailedLiveReport(cfg LiveEvalConfig, backendName string, meter *LiveSpendMeter, now time.Time, reason string) GateReport {
	var spendUSD float64
	if meter != nil {
		spendUSD = meter.TotalUSD()
	}
	return GateReport{
		Mode:        GateModeLive,
		GeneratedAt: now,
		Backend:     backendName,
		SpendUSD:    spendUSD,
		BudgetUSD:   cfg.BudgetUSD,
		Passed:      false,
		Failures:    []string{reason},
	}
}
