package pipeline

// Decoupled offline evaluation harness for ingest-time identity reconciliation
// (reconcile_identity.go, reconcile_requisition.go, reconcile.go, reconcile_revive.go).
// Lives strictly in _test.go files and testdata/reconcile_identity/ with zero
// production binary impact, zero network/model calls, and hand-written synthetic
// corpora only.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

const (
	// ReconcileIdentityCorpusVersion is the schema version of the synthetic
	// ingest-reconciliation evaluation corpus.
	ReconcileIdentityCorpusVersion = "reconcile-identity-eval.v1"
	// ReconcileIdentityMetricsSchema identifies the structured
	// RECONCILE_IDENTITY_EVAL_METRICS payload.
	ReconcileIdentityMetricsSchema = "reconcile-identity-eval-metrics.v1"
	// ReconcileIdentityBaselineSchema identifies the committed baseline JSON file.
	ReconcileIdentityBaselineSchema = "reconcile-identity-eval-baseline.v1"

	// MaxReconcileEvalCorpusBytes bounds the corpus file size loaded from disk.
	MaxReconcileEvalCorpusBytes = 16 << 20
	// MaxReconcileEvalSteps bounds the number of chronological steps in a corpus.
	MaxReconcileEvalSteps = 500
)

// ReconcileIdentityCorpus is a hand-written synthetic multi-board ingest
// sequence paired with ground-truth cluster, survivor, and status labels.
type ReconcileIdentityCorpus struct {
	Version     string               `json:"version"`
	Description string               `json:"description,omitempty"`
	Steps       []ReconcileEvalStep  `json:"steps"`
	GroundTruth []ReconcileEvalLabel `json:"ground_truth"`
}

// ReconcileEvalStep is one chronological step: a full Reconcile batch, a
// ReconcilePartial batch, or a direct ledger_event transition (e.g., digest,
// drop, or pre-existing duplicate seed between runs).
type ReconcileEvalStep struct {
	Step     int                        `json:"step"`
	Now      time.Time                  `json:"now"`
	Kind     string                     `json:"kind"` // "reconcile", "reconcile_partial", "ledger_event"
	Board    *ReconcileEvalBoard        `json:"board,omitempty"`
	Postings []ReconcileEvalPosting     `json:"postings,omitempty"`
	Events   []ReconcileEvalLedgerEvent `json:"events,omitempty"`
	Note     string                     `json:"note,omitempty"`
}

// ReconcileEvalBoard identifies the board reconciled by a step.
type ReconcileEvalBoard struct {
	ATS     posting.ATS `json:"ats"`
	Token   string      `json:"token"`
	Company string      `json:"company"`
}

// ReconcileEvalPosting is one synthetic posting in a Reconcile or
// ReconcilePartial listing batch.
type ReconcileEvalPosting struct {
	Key         posting.Key `json:"key"`
	ATS         posting.ATS `json:"ats"`
	Company     string      `json:"company"`
	Title       string      `json:"title"`
	Location    string      `json:"location,omitempty"`
	Remote      bool        `json:"remote,omitempty"`
	URL         string      `json:"url,omitempty"`
	ApplyURL    string      `json:"apply_url,omitempty"`
	Description string      `json:"description,omitempty"`
	SourceHost  string      `json:"source_host,omitempty"`
	Protected   bool        `json:"protected,omitempty"`
	WorkedOn    bool        `json:"worked_on,omitempty"`
	CarryOver   bool        `json:"carry_over,omitempty"`
}

// ReconcileEvalLedgerEvent is one inter-run ledger event (such as marking a
// posting Digested or Dropped, setting owner-work policy flags, or seeding a
// pre-existing Duplicate with DuplicateFrom).
type ReconcileEvalLedgerEvent struct {
	Key           posting.Key           `json:"key"`
	Status        posting.Status        `json:"status"`
	DuplicateOf   posting.Key           `json:"duplicate_of,omitempty"`
	DuplicateFrom posting.Status        `json:"duplicate_from,omitempty"`
	Posting       *ReconcileEvalPosting `json:"posting,omitempty"`
	Protected     bool                  `json:"protected,omitempty"`
	WorkedOn      bool                  `json:"worked_on,omitempty"`
	CarryOver     bool                  `json:"carry_over,omitempty"`
}

// ReconcileEvalLabel is the ground-truth cluster, survivor, and status
// assignment for one labeled posting key.
type ReconcileEvalLabel struct {
	Key            posting.Key    `json:"key"`
	ClusterID      string         `json:"cluster_id"`
	SurvivorKey    posting.Key    `json:"survivor_key,omitempty"`
	Category       string         `json:"category"`
	ExpectedStatus posting.Status `json:"expected_status,omitempty"`
	Note           string         `json:"note,omitempty"`
}

// LoadReconcileIdentityCorpus reads and strictly validates a corpus JSON file.
func LoadReconcileIdentityCorpus(path string) (*ReconcileIdentityCorpus, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("reconcile eval: stat %s: %w", path, err)
	}
	if fi.Size() > MaxReconcileEvalCorpusBytes {
		return nil, fmt.Errorf("reconcile eval: corpus %s exceeds %d bytes", path, MaxReconcileEvalCorpusBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reconcile eval: read %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var corpus ReconcileIdentityCorpus
	if err := dec.Decode(&corpus); err != nil {
		return nil, fmt.Errorf("reconcile eval: decode %s: %w", path, err)
	}
	if err := corpus.Validate(); err != nil {
		return nil, err
	}
	return &corpus, nil
}

// Validate checks structural invariants on a ReconcileIdentityCorpus.
func (c *ReconcileIdentityCorpus) Validate() error {
	if c == nil {
		return errors.New("reconcile eval: nil corpus")
	}
	if c.Version != ReconcileIdentityCorpusVersion {
		return fmt.Errorf("reconcile eval: unsupported version %q (want %q)", c.Version, ReconcileIdentityCorpusVersion)
	}
	if len(c.Steps) == 0 {
		return errors.New("reconcile eval: corpus has no steps")
	}
	if len(c.Steps) > MaxReconcileEvalSteps {
		return fmt.Errorf("reconcile eval: too many steps (%d > %d)", len(c.Steps), MaxReconcileEvalSteps)
	}
	if len(c.GroundTruth) == 0 {
		return errors.New("reconcile eval: corpus has no ground truth labels")
	}

	seenKey := map[posting.Key]bool{}
	for i, s := range c.Steps {
		if i > 0 && s.Step <= c.Steps[i-1].Step {
			return fmt.Errorf("reconcile eval: steps not strictly increasing at index %d (%d <= %d)", i, s.Step, c.Steps[i-1].Step)
		}
		if s.Now.IsZero() {
			return fmt.Errorf("reconcile eval: step %d has zero now timestamp", s.Step)
		}
		switch s.Kind {
		case "reconcile", "reconcile_partial":
			if s.Board == nil || s.Board.ATS == "" || s.Board.Token == "" {
				return fmt.Errorf("reconcile eval: step %d (%s) requires board ats and token", s.Step, s.Kind)
			}
			for _, p := range s.Postings {
				if p.Key == "" || p.Key.ATS() == "" {
					return fmt.Errorf("reconcile eval: step %d has posting with invalid key %q", s.Step, p.Key)
				}
				seenKey[p.Key] = true
			}
		case "ledger_event":
			if len(s.Events) == 0 {
				return fmt.Errorf("reconcile eval: step %d (ledger_event) has no events", s.Step)
			}
			for _, ev := range s.Events {
				if ev.Key == "" || ev.Key.ATS() == "" {
					return fmt.Errorf("reconcile eval: step %d has event with invalid key %q", s.Step, ev.Key)
				}
				if !ev.Status.Valid() {
					return fmt.Errorf("reconcile eval: step %d key %s has invalid status %q", s.Step, ev.Key, ev.Status)
				}
				if ev.DuplicateFrom != "" && !ev.DuplicateFrom.Valid() {
					return fmt.Errorf("reconcile eval: step %d key %s has invalid duplicate_from %q", s.Step, ev.Key, ev.DuplicateFrom)
				}
				seenKey[ev.Key] = true
			}
		default:
			return fmt.Errorf("reconcile eval: step %d has unsupported kind %q", s.Step, s.Kind)
		}
	}

	seenLabel := map[posting.Key]bool{}
	for _, lbl := range c.GroundTruth {
		if lbl.Key == "" || lbl.ClusterID == "" || lbl.Category == "" {
			return fmt.Errorf("reconcile eval: incomplete ground truth label %+v", lbl)
		}
		if seenLabel[lbl.Key] {
			return fmt.Errorf("reconcile eval: duplicate ground truth label for %s", lbl.Key)
		}
		if !seenKey[lbl.Key] {
			return fmt.Errorf("reconcile eval: ground truth key %s never appears in steps", lbl.Key)
		}
		if lbl.ExpectedStatus != "" && !lbl.ExpectedStatus.Valid() {
			return fmt.Errorf("reconcile eval: ground truth key %s has invalid expected_status %q", lbl.Key, lbl.ExpectedStatus)
		}
		seenLabel[lbl.Key] = true
	}
	return nil
}

// ReconcileIdentityCategoryMetrics holds pairwise cluster confusion counts,
// rates, directional survivor accuracy, and status accuracy for either the
// overall replay or one evaluation category.
type ReconcileIdentityCategoryMetrics struct {
	Pairs            int     `json:"pairs"`
	TP               int     `json:"tp"`
	FP               int     `json:"fp"`
	TN               int     `json:"tn"`
	FN               int     `json:"fn"`
	Precision        float64 `json:"precision"`
	Recall           float64 `json:"recall"`
	F1               float64 `json:"f1"`
	FalseMergeRate   float64 `json:"false_merge_rate"`
	SurvivorAccuracy float64 `json:"survivor_accuracy"`
	StatusAccuracy   float64 `json:"status_accuracy"`

	survivorChecked int
	survivorCorrect int
	statusChecked   int
	statusCorrect   int
}

func (m *ReconcileIdentityCategoryMetrics) finalize() {
	if m.TP+m.FP > 0 {
		m.Precision = roundMetric(float64(m.TP) / float64(m.TP+m.FP))
	} else if m.FN == 0 {
		m.Precision = 1.0
	}
	if m.TP+m.FN > 0 {
		m.Recall = roundMetric(float64(m.TP) / float64(m.TP+m.FN))
	} else if m.FP == 0 {
		m.Recall = 1.0
	}
	if m.Precision+m.Recall > 0 {
		m.F1 = roundMetric(2 * m.Precision * m.Recall / (m.Precision + m.Recall))
	}
	if m.FP+m.TN > 0 {
		m.FalseMergeRate = roundMetric(float64(m.FP) / float64(m.FP+m.TN))
	}
	m.SurvivorAccuracy = 1.0
	if m.survivorChecked > 0 {
		m.SurvivorAccuracy = roundMetric(float64(m.survivorCorrect) / float64(m.survivorChecked))
	}
	m.StatusAccuracy = 1.0
	if m.statusChecked > 0 {
		m.StatusAccuracy = roundMetric(float64(m.statusCorrect) / float64(m.statusChecked))
	}
}

// ReconcileIdentityEvalMetrics is the structured metrics payload emitted as
// `RECONCILE_IDENTITY_EVAL_METRICS <json>` by TestReconcileIdentityEval.
type ReconcileIdentityEvalMetrics struct {
	Schema           string                                      `json:"schema"`
	CorpusVersion    string                                      `json:"corpus_version"`
	Steps            int                                         `json:"steps"`
	Postings         int                                         `json:"postings"`
	Overall          ReconcileIdentityCategoryMetrics            `json:"overall"`
	Categories       map[string]ReconcileIdentityCategoryMetrics `json:"categories"`
	SurvivorAccuracy float64                                     `json:"survivor_accuracy"`
	StatusAccuracy   float64                                     `json:"status_accuracy"`
	MultiHopChains   int                                         `json:"multi_hop_chains"`
}

// ReconcileIdentityEvalTolerances bounds allowed metric regressions against baseline.
type ReconcileIdentityEvalTolerances struct {
	PrecisionDrop          float64 `json:"precision_drop"`
	RecallDrop             float64 `json:"recall_drop"`
	F1Drop                 float64 `json:"f1_drop"`
	FalseMergeRateIncrease float64 `json:"false_merge_rate_increase"`
	SurvivorAccuracyDrop   float64 `json:"survivor_accuracy_drop"`
	StatusAccuracyDrop     float64 `json:"status_accuracy_drop"`
}

// ReconcileIdentityEvalBaseline is the committed versioned baseline JSON file.
type ReconcileIdentityEvalBaseline struct {
	Schema     string                          `json:"schema"`
	Tolerances ReconcileIdentityEvalTolerances `json:"tolerances"`
	Metrics    ReconcileIdentityEvalMetrics    `json:"metrics"`
}

// ReconcilePairMismatch records a false merge (fp) or missed fold (fn).
type ReconcilePairMismatch struct {
	Kind     string      `json:"kind"` // "fp" or "fn"
	KeyA     posting.Key `json:"key_a"`
	KeyB     posting.Key `json:"key_b"`
	Category string      `json:"category"`
}

// ReconcileSurvivorMismatch records a wrong-way or unexpected cluster survivor.
type ReconcileSurvivorMismatch struct {
	Key      posting.Key `json:"key"`
	Expected posting.Key `json:"expected"`
	Actual   posting.Key `json:"actual"`
	Category string      `json:"category"`
}

// ReconcileStatusMismatch records a final ledger status mismatch.
type ReconcileStatusMismatch struct {
	Key      posting.Key    `json:"key"`
	Expected posting.Status `json:"expected"`
	Actual   posting.Status `json:"actual"`
	Category string         `json:"category"`
}

// ReconcileMultiHopChain records a multi-hop duplicate_of chain violation
// where Key is Duplicate of Target and Target is itself Duplicate of TargetOf.
type ReconcileMultiHopChain struct {
	Key      posting.Key `json:"key"`
	Target   posting.Key `json:"target"`
	TargetOf posting.Key `json:"target_of"`
}

// ReconcileIdentityReplayResult holds full metrics and diagnostics from
// ReplayReconcileIdentityCorpus.
type ReconcileIdentityReplayResult struct {
	Metrics            ReconcileIdentityEvalMetrics `json:"metrics"`
	Mismatches         []ReconcilePairMismatch      `json:"mismatches,omitempty"`
	SurvivorMismatches []ReconcileSurvivorMismatch  `json:"survivor_mismatches,omitempty"`
	StatusMismatches   []ReconcileStatusMismatch    `json:"status_mismatches,omitempty"`
	MultiHopChains     []ReconcileMultiHopChain     `json:"multi_hop_chains,omitempty"`
}

func toPosting(p ReconcileEvalPosting, now time.Time) posting.Posting {
	ats := p.ATS
	if ats == "" {
		ats = p.Key.ATS()
	}
	desc := p.Description
	if desc == "" {
		desc = "synthetic role description for " + string(p.Key)
	}
	return posting.Posting{
		Key:         p.Key,
		ATS:         ats,
		Company:     p.Company,
		Title:       p.Title,
		Location:    p.Location,
		Remote:      p.Remote,
		URL:         p.URL,
		ApplyURL:    p.ApplyURL,
		Description: desc,
		SourceHost:  p.SourceHost,
		SeenAt:      now,
	}
}

// ReplayReconcileIdentityCorpus replays corpus chronologically into a temporary
// ledger.File through NewReconciler with production-equivalent Protect,
// WorkedOn, CanCarryOver, and CarryOver callbacks, exercising Reconcile and
// ReconcilePartial without any network or model calls.
func ReplayReconcileIdentityCorpus(ctx context.Context, corpus *ReconcileIdentityCorpus) (*ReconcileIdentityReplayResult, error) {
	if err := corpus.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	tmpDir, err := os.MkdirTemp("", "vani-reconcile-eval-*")
	if err != nil {
		return nil, fmt.Errorf("reconcile eval: temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	led, err := ledger.Open(tmpDir)
	if err != nil {
		return nil, fmt.Errorf("reconcile eval: open ledger: %w", err)
	}
	defer led.Close()

	protectedSet := map[posting.Key]bool{}
	workedOnSet := map[posting.Key]bool{}
	carryOverEligible := map[posting.Key]bool{}
	carriedOver := map[posting.Key]bool{}

	protectFn := func(k posting.Key) bool { return protectedSet[k] }
	workedOnFn := func(copyKey, survivorKey posting.Key) bool {
		if !workedOnSet[copyKey] || carriedOver[copyKey] {
			return false
		}
		// Mirror cmd/vani/neardupworked.go: if the survivor already has work or a
		// mark, folding loses nothing.
		if protectedSet[survivorKey] || workedOnSet[survivorKey] {
			return false
		}
		return true
	}
	canCarryOverFn := func(copyKey, _ posting.Key) bool {
		return carryOverEligible[copyKey] && !protectedSet[copyKey]
	}
	carryOverFn := func(copyKey, survivorKey posting.Key) bool {
		if !carryOverEligible[copyKey] || protectedSet[copyKey] {
			return false
		}
		carriedOver[copyKey] = true
		workedOnSet[survivorKey] = true
		return true
	}

	newRC := func() *Reconciler {
		rc := NewReconciler(led)
		rc.Protect(protectFn)
		rc.WorkedOn(workedOnFn)
		rc.CanCarryOver(canCarryOverFn)
		rc.CarryOver(carryOverFn)
		return rc
	}
	rc := newRC()

	for _, step := range corpus.Steps {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch step.Kind {
		case "reconcile", "reconcile_partial":
			b := sources.Board{
				ATS:     step.Board.ATS,
				Token:   step.Board.Token,
				Company: step.Board.Company,
			}
			listed := make([]posting.Posting, 0, len(step.Postings))
			for _, sp := range step.Postings {
				if sp.Protected {
					protectedSet[sp.Key] = true
				}
				if sp.WorkedOn {
					workedOnSet[sp.Key] = true
				}
				if sp.CarryOver {
					carryOverEligible[sp.Key] = true
				}
				listed = append(listed, toPosting(sp, step.Now))
			}
			var (
				sum  Summary
				rErr error
			)
			if step.Kind == "reconcile" {
				sum, rErr = rc.Reconcile(ctx, b, listed, step.Now)
			} else {
				sum, rErr = rc.ReconcilePartial(ctx, b, listed, step.Now)
			}
			if rErr != nil {
				return nil, fmt.Errorf("reconcile eval: step %d (%s %s:%s): %w", step.Step, step.Kind, b.ATS, b.Token, rErr)
			}
			if sum.Invalid > 0 {
				return nil, fmt.Errorf("reconcile eval: step %d (%s %s:%s) reported %d invalid postings", step.Step, step.Kind, b.ATS, b.Token, sum.Invalid)
			}

		case "ledger_event":
			for _, ev := range step.Events {
				if ev.Protected {
					protectedSet[ev.Key] = true
				}
				if ev.WorkedOn {
					workedOnSet[ev.Key] = true
				}
				if ev.CarryOver {
					carryOverEligible[ev.Key] = true
				}
				le := ledger.Event{
					V:      ledger.SchemaVersion,
					At:     step.Now,
					Key:    ev.Key,
					Status: ev.Status,
					Reason: "eval transition",
				}
				ann := map[string]string{}
				if ev.DuplicateOf != "" {
					ann[DuplicateOfKey] = string(ev.DuplicateOf)
				}
				if ev.DuplicateFrom != "" {
					ann[DuplicateFromKey] = string(ev.DuplicateFrom)
				}
				if ev.Posting != nil {
					p := toPosting(*ev.Posting, step.Now)
					p.Key = ev.Key
					ann[DescHashKey] = p.DescriptionHash()
					le.SeenAt = step.Now
					le.Posting = &p
				}
				if len(ann) > 0 {
					le.Annotations = ann
				}
				if err := led.Append(ctx, le); err != nil {
					return nil, fmt.Errorf("reconcile eval: step %d append %s: %w", step.Step, ev.Key, err)
				}
			}
			// Reconciler expects to be the only writer between calls, so after
			// inter-run ledger events we open a fresh Reconciler just as a new
			// production run does.
			rc = newRC()
		}
	}

	allRecs := led.All()
	recByKey := make(map[posting.Key]ledger.Record, len(allRecs))
	for _, r := range allRecs {
		recByKey[r.Key] = r
	}

	// Explicitly check that no multi-hop duplicate_of chains exist in the final ledger.
	var multiHop []ReconcileMultiHopChain
	for _, r := range allRecs {
		if r.Status != posting.Duplicate {
			continue
		}
		target := posting.Key(r.Annotations[DuplicateOfKey])
		if target == "" {
			continue
		}
		if tr, ok := recByKey[target]; ok && tr.Status == posting.Duplicate {
			multiHop = append(multiHop, ReconcileMultiHopChain{
				Key:      r.Key,
				Target:   target,
				TargetOf: posting.Key(tr.Annotations[DuplicateOfKey]),
			})
		}
	}

	predRoot := func(k posting.Key) posting.Key {
		cur := k
		for range 32 {
			r, ok := recByKey[cur]
			if !ok || r.Status != posting.Duplicate {
				break
			}
			next := posting.Key(r.Annotations[DuplicateOfKey])
			if next == "" || next == cur {
				break
			}
			cur = next
		}
		return cur
	}

	labels := corpus.GroundTruth
	predClusters := make(map[posting.Key]posting.Key, len(labels))
	catCounts := map[string]*ReconcileIdentityCategoryMetrics{}
	var (
		overall            ReconcileIdentityCategoryMetrics
		mismatches         []ReconcilePairMismatch
		survivorMismatches []ReconcileSurvivorMismatch
		statusMismatches   []ReconcileStatusMismatch
	)

	ensureCat := func(name string) *ReconcileIdentityCategoryMetrics {
		m, ok := catCounts[name]
		if !ok {
			m = &ReconcileIdentityCategoryMetrics{}
			catCounts[name] = m
		}
		return m
	}

	for _, lbl := range labels {
		cm := ensureCat(lbl.Category)
		root := predRoot(lbl.Key)
		predClusters[lbl.Key] = root
		if lbl.SurvivorKey != "" {
			overall.survivorChecked++
			cm.survivorChecked++
			if root == lbl.SurvivorKey {
				overall.survivorCorrect++
				cm.survivorCorrect++
			} else {
				survivorMismatches = append(survivorMismatches, ReconcileSurvivorMismatch{
					Key:      lbl.Key,
					Expected: lbl.SurvivorKey,
					Actual:   root,
					Category: lbl.Category,
				})
			}
		}
		if lbl.ExpectedStatus != "" {
			overall.statusChecked++
			cm.statusChecked++
			actualStatus := recByKey[lbl.Key].Status
			if actualStatus == lbl.ExpectedStatus {
				overall.statusCorrect++
				cm.statusCorrect++
			} else {
				statusMismatches = append(statusMismatches, ReconcileStatusMismatch{
					Key:      lbl.Key,
					Expected: lbl.ExpectedStatus,
					Actual:   actualStatus,
					Category: lbl.Category,
				})
			}
		}
	}

	for i := 0; i < len(labels); i++ {
		for j := i + 1; j < len(labels); j++ {
			li, lj := labels[i], labels[j]
			trueSame := li.ClusterID == lj.ClusterID
			predSame := predClusters[li.Key] == predClusters[lj.Key]

			overall.Pairs++
			switch {
			case trueSame && predSame:
				overall.TP++
			case !trueSame && predSame:
				overall.FP++
				cat := li.Category
				if li.Category != lj.Category {
					cat = li.Category + "|" + lj.Category
				}
				mismatches = append(mismatches, ReconcilePairMismatch{
					Kind: "fp", KeyA: li.Key, KeyB: lj.Key, Category: cat,
				})
			case trueSame && !predSame:
				overall.FN++
				mismatches = append(mismatches, ReconcilePairMismatch{
					Kind: "fn", KeyA: li.Key, KeyB: lj.Key, Category: li.Category,
				})
			default:
				overall.TN++
			}

			if li.Category == lj.Category {
				cm := ensureCat(li.Category)
				cm.Pairs++
				switch {
				case trueSame && predSame:
					cm.TP++
				case !trueSame && predSame:
					cm.FP++
				case trueSame && !predSame:
					cm.FN++
				default:
					cm.TN++
				}
			} else if predSame {
				// Cross-category false merges penalize both involved categories so no
				// false merge hides in per-category scores.
				for _, cat := range []string{li.Category, lj.Category} {
					cm := ensureCat(cat)
					cm.Pairs++
					cm.FP++
				}
			}
		}
	}

	overall.finalize()
	categories := make(map[string]ReconcileIdentityCategoryMetrics, len(catCounts))
	for name, cm := range catCounts {
		cm.finalize()
		categories[name] = *cm
	}

	metrics := ReconcileIdentityEvalMetrics{
		Schema:           ReconcileIdentityMetricsSchema,
		CorpusVersion:    corpus.Version,
		Steps:            len(corpus.Steps),
		Postings:         len(labels),
		Overall:          overall,
		Categories:       categories,
		SurvivorAccuracy: overall.SurvivorAccuracy,
		StatusAccuracy:   overall.StatusAccuracy,
		MultiHopChains:   len(multiHop),
	}

	return &ReconcileIdentityReplayResult{
		Metrics:            metrics,
		Mismatches:         mismatches,
		SurvivorMismatches: survivorMismatches,
		StatusMismatches:   statusMismatches,
		MultiHopChains:     multiHop,
	}, nil
}

// ReconcileIdentityMetricRow is one row in the baseline diff table.
type ReconcileIdentityMetricRow struct {
	Scope                 string   `json:"scope"`
	BasePrecision         float64  `json:"base_precision"`
	CurrPrecision         float64  `json:"curr_precision"`
	DeltaPrecision        float64  `json:"delta_precision"`
	BaseRecall            float64  `json:"base_recall"`
	CurrRecall            float64  `json:"curr_recall"`
	DeltaRecall           float64  `json:"delta_recall"`
	BaseF1                float64  `json:"base_f1"`
	CurrF1                float64  `json:"curr_f1"`
	DeltaF1               float64  `json:"delta_f1"`
	BaseFalseMerge        float64  `json:"base_false_merge_rate"`
	CurrFalseMerge        float64  `json:"curr_false_merge_rate"`
	DeltaFalseMerge       float64  `json:"delta_false_merge_rate"`
	BaseSurvivorAccuracy  float64  `json:"base_survivor_accuracy"`
	CurrSurvivorAccuracy  float64  `json:"curr_survivor_accuracy"`
	DeltaSurvivorAccuracy float64  `json:"delta_survivor_accuracy"`
	BaseStatusAccuracy    float64  `json:"base_status_accuracy"`
	CurrStatusAccuracy    float64  `json:"curr_status_accuracy"`
	DeltaStatusAccuracy   float64  `json:"delta_status_accuracy"`
	Regressed             bool     `json:"regressed"`
	RegressionReasons     []string `json:"regression_reasons,omitempty"`
}

// ReconcileIdentityBaselineDiff summarizes all metric deltas and regressions.
type ReconcileIdentityBaselineDiff struct {
	Passed      bool                         `json:"passed"`
	Rows        []ReconcileIdentityMetricRow `json:"rows"`
	Regressions []string                     `json:"regressions,omitempty"`
	Current     ReconcileIdentityEvalMetrics `json:"current"`
	Baseline    ReconcileIdentityEvalMetrics `json:"baseline"`
}

// LoadReconcileIdentityBaseline reads and strictly validates a committed baseline JSON file.
func LoadReconcileIdentityBaseline(path string) (ReconcileIdentityEvalBaseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ReconcileIdentityEvalBaseline{}, fmt.Errorf("reconcile baseline: read %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var b ReconcileIdentityEvalBaseline
	if err := dec.Decode(&b); err != nil {
		return ReconcileIdentityEvalBaseline{}, fmt.Errorf("reconcile baseline: decode %s: %w", path, err)
	}
	if b.Schema != ReconcileIdentityBaselineSchema {
		return ReconcileIdentityEvalBaseline{}, fmt.Errorf("reconcile baseline: unsupported schema %q (want %q)", b.Schema, ReconcileIdentityBaselineSchema)
	}
	return b, nil
}

// CompareReconcileIdentityBaseline compares current metrics against baseline
// and reports exact deltas plus any regression exceeding baseline.Tolerances.
// Any multi-hop duplicate_of chain (current.MultiHopChains > 0) always fails
// regardless of tolerances.
func CompareReconcileIdentityBaseline(baseline ReconcileIdentityEvalBaseline, current ReconcileIdentityEvalMetrics) ReconcileIdentityBaselineDiff {
	const eps = 1e-9
	tol := baseline.Tolerances
	diff := ReconcileIdentityBaselineDiff{
		Passed:   true,
		Current:  current,
		Baseline: baseline.Metrics,
	}

	if current.MultiHopChains > 0 {
		diff.Passed = false
		diff.Regressions = append(diff.Regressions, fmt.Sprintf("multi-hop duplicate_of chain violation: %d chain(s) found (must be 0)", current.MultiHopChains))
	}

	checkRow := func(scope string, base, curr ReconcileIdentityCategoryMetrics) ReconcileIdentityMetricRow {
		row := ReconcileIdentityMetricRow{
			Scope:                 scope,
			BasePrecision:         base.Precision,
			CurrPrecision:         curr.Precision,
			DeltaPrecision:        roundMetric(curr.Precision - base.Precision),
			BaseRecall:            base.Recall,
			CurrRecall:            curr.Recall,
			DeltaRecall:           roundMetric(curr.Recall - base.Recall),
			BaseF1:                base.F1,
			CurrF1:                curr.F1,
			DeltaF1:               roundMetric(curr.F1 - base.F1),
			BaseFalseMerge:        base.FalseMergeRate,
			CurrFalseMerge:        curr.FalseMergeRate,
			DeltaFalseMerge:       roundMetric(curr.FalseMergeRate - base.FalseMergeRate),
			BaseSurvivorAccuracy:  base.SurvivorAccuracy,
			CurrSurvivorAccuracy:  curr.SurvivorAccuracy,
			DeltaSurvivorAccuracy: roundMetric(curr.SurvivorAccuracy - base.SurvivorAccuracy),
			BaseStatusAccuracy:    base.StatusAccuracy,
			CurrStatusAccuracy:    curr.StatusAccuracy,
			DeltaStatusAccuracy:   roundMetric(curr.StatusAccuracy - base.StatusAccuracy),
		}
		if base.Precision-curr.Precision > tol.PrecisionDrop+eps {
			msg := fmt.Sprintf("%s precision dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.Precision-curr.Precision, base.Precision, curr.Precision, tol.PrecisionDrop)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if base.Recall-curr.Recall > tol.RecallDrop+eps {
			msg := fmt.Sprintf("%s recall dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.Recall-curr.Recall, base.Recall, curr.Recall, tol.RecallDrop)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if base.F1-curr.F1 > tol.F1Drop+eps {
			msg := fmt.Sprintf("%s F1 dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.F1-curr.F1, base.F1, curr.F1, tol.F1Drop)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if curr.FalseMergeRate-base.FalseMergeRate > tol.FalseMergeRateIncrease+eps {
			msg := fmt.Sprintf("%s false_merge_rate increased %.4f (%.4f -> %.4f, tol %.4f)", scope, curr.FalseMergeRate-base.FalseMergeRate, base.FalseMergeRate, curr.FalseMergeRate, tol.FalseMergeRateIncrease)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if base.SurvivorAccuracy-curr.SurvivorAccuracy > tol.SurvivorAccuracyDrop+eps {
			msg := fmt.Sprintf("%s survivor_accuracy dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.SurvivorAccuracy-curr.SurvivorAccuracy, base.SurvivorAccuracy, curr.SurvivorAccuracy, tol.SurvivorAccuracyDrop)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if base.StatusAccuracy-curr.StatusAccuracy > tol.StatusAccuracyDrop+eps {
			msg := fmt.Sprintf("%s status_accuracy dropped %.4f (%.4f -> %.4f, tol %.4f)", scope, base.StatusAccuracy-curr.StatusAccuracy, base.StatusAccuracy, curr.StatusAccuracy, tol.StatusAccuracyDrop)
			row.Regressed = true
			row.RegressionReasons = append(row.RegressionReasons, msg)
			diff.Regressions = append(diff.Regressions, msg)
		}
		if row.Regressed {
			diff.Passed = false
		}
		return row
	}

	diff.Rows = append(diff.Rows, checkRow("overall", baseline.Metrics.Overall, current.Overall))

	catSet := map[string]bool{}
	for c := range baseline.Metrics.Categories {
		catSet[c] = true
	}
	for c := range current.Categories {
		catSet[c] = true
	}
	cats := make([]string, 0, len(catSet))
	for c := range catSet {
		cats = append(cats, c)
	}
	slices.Sort(cats)

	for _, c := range cats {
		baseCM, inBase := baseline.Metrics.Categories[c]
		currCM, inCurr := current.Categories[c]
		if inBase && !inCurr {
			msg := fmt.Sprintf("category %s missing from current metrics", c)
			diff.Passed = false
			diff.Regressions = append(diff.Regressions, msg)
			diff.Rows = append(diff.Rows, ReconcileIdentityMetricRow{
				Scope:                 c,
				BasePrecision:         baseCM.Precision,
				BaseRecall:            baseCM.Recall,
				BaseF1:                baseCM.F1,
				BaseFalseMerge:        baseCM.FalseMergeRate,
				BaseSurvivorAccuracy:  baseCM.SurvivorAccuracy,
				BaseStatusAccuracy:    baseCM.StatusAccuracy,
				DeltaPrecision:        -baseCM.Precision,
				DeltaRecall:           -baseCM.Recall,
				DeltaF1:               -baseCM.F1,
				DeltaFalseMerge:       -baseCM.FalseMergeRate,
				DeltaSurvivorAccuracy: -baseCM.SurvivorAccuracy,
				DeltaStatusAccuracy:   -baseCM.StatusAccuracy,
				Regressed:             true,
				RegressionReasons:     []string{msg},
			})
			continue
		}
		if !inBase {
			diff.Rows = append(diff.Rows, ReconcileIdentityMetricRow{
				Scope:                 c + " (new)",
				CurrPrecision:         currCM.Precision,
				DeltaPrecision:        currCM.Precision,
				CurrRecall:            currCM.Recall,
				DeltaRecall:           currCM.Recall,
				CurrF1:                currCM.F1,
				DeltaF1:               currCM.F1,
				CurrFalseMerge:        currCM.FalseMergeRate,
				DeltaFalseMerge:       currCM.FalseMergeRate,
				CurrSurvivorAccuracy:  currCM.SurvivorAccuracy,
				DeltaSurvivorAccuracy: currCM.SurvivorAccuracy,
				CurrStatusAccuracy:    currCM.StatusAccuracy,
				DeltaStatusAccuracy:   currCM.StatusAccuracy,
			})
			continue
		}
		diff.Rows = append(diff.Rows, checkRow(c, baseCM, currCM))
	}

	return diff
}

func fmtReconcileDelta(d float64) string {
	if math.Abs(d) < 1e-9 {
		return "0.0000"
	}
	return fmt.Sprintf("%+.4f", d)
}

// FormatReconcileIdentityDiffMarkdown renders a Markdown summary table of
// current metrics and baseline deltas suitable for logs or $GITHUB_STEP_SUMMARY.
func FormatReconcileIdentityDiffMarkdown(diff ReconcileIdentityBaselineDiff) string {
	var b strings.Builder
	status := "PASS"
	if !diff.Passed {
		status = "FAIL (regression detected)"
	}
	fmt.Fprintf(&b, "## Reconcile Identity Evaluation — %s\n\n", status)
	fmt.Fprintf(&b, "- **Corpus**: `%s` (%d steps, %d labeled postings, multi-hop chains: `%d`)\n",
		diff.Current.CorpusVersion, diff.Current.Steps, diff.Current.Postings, diff.Current.MultiHopChains)
	fmt.Fprintf(&b, "- **Overall**: Precision `%.4f` (%s), Recall `%.4f` (%s), F1 `%.4f` (%s), False-Merge Rate `%.4f` (%s), Survivor Accuracy `%.4f` (%s), Status Accuracy `%.4f` (%s)\n\n",
		diff.Current.Overall.Precision, fmtReconcileDelta(diff.Current.Overall.Precision-diff.Baseline.Overall.Precision),
		diff.Current.Overall.Recall, fmtReconcileDelta(diff.Current.Overall.Recall-diff.Baseline.Overall.Recall),
		diff.Current.Overall.F1, fmtReconcileDelta(diff.Current.Overall.F1-diff.Baseline.Overall.F1),
		diff.Current.Overall.FalseMergeRate, fmtReconcileDelta(diff.Current.Overall.FalseMergeRate-diff.Baseline.Overall.FalseMergeRate),
		diff.Current.SurvivorAccuracy, fmtReconcileDelta(diff.Current.SurvivorAccuracy-diff.Baseline.SurvivorAccuracy),
		diff.Current.StatusAccuracy, fmtReconcileDelta(diff.Current.StatusAccuracy-diff.Baseline.StatusAccuracy),
	)

	b.WriteString("| Scope | Precision (Δ) | Recall (Δ) | F1 (Δ) | False-Merge Rate (Δ) | Survivor Acc (Δ) | Status Acc (Δ) | Status |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|---|\n")
	for _, r := range diff.Rows {
		rowStatus := "OK"
		if r.Regressed {
			rowStatus = "REGRESSED"
		}
		fmt.Fprintf(&b, "| `%s` | %.4f (%s) | %.4f (%s) | %.4f (%s) | %.4f (%s) | %.4f (%s) | %.4f (%s) | %s |\n",
			r.Scope,
			r.CurrPrecision, fmtReconcileDelta(r.DeltaPrecision),
			r.CurrRecall, fmtReconcileDelta(r.DeltaRecall),
			r.CurrF1, fmtReconcileDelta(r.DeltaF1),
			r.CurrFalseMerge, fmtReconcileDelta(r.DeltaFalseMerge),
			r.CurrSurvivorAccuracy, fmtReconcileDelta(r.DeltaSurvivorAccuracy),
			r.CurrStatusAccuracy, fmtReconcileDelta(r.DeltaStatusAccuracy),
			rowStatus,
		)
	}

	if len(diff.Regressions) > 0 {
		b.WriteString("\n### Regressions\n\n")
		for _, msg := range diff.Regressions {
			fmt.Fprintf(&b, "- %s\n", msg)
		}
	}
	return b.String()
}
