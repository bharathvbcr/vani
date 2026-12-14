package dedupeval

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

const (
	// DefaultResamples is the default bootstrap resample count for 95% CIs.
	DefaultResamples = 1000
	// MaxResamples bounds bootstrap resampling work.
	MaxResamples = 10000
	// MaxSweepGrid bounds the total number of threshold combinations in a sweep.
	MaxSweepGrid = 64
)

// Interval is a 95% bootstrap confidence interval [Low, High].
type Interval struct {
	Low  float64 `json:"low"`
	High float64 `json:"high"`
}

// MetricSummary holds binary duplicate-folding metrics and 95% bootstrap CIs.
// Ground-truth positive is verdict=="duplicate"; negative is "distinct" or "sibling".
type MetricSummary struct {
	Evaluated        int      `json:"evaluated"`
	TP               int      `json:"tp"`
	FP               int      `json:"fp"`
	FN               int      `json:"fn"`
	TN               int      `json:"tn"`
	Precision        float64  `json:"precision"`
	Recall           float64  `json:"recall"`
	F1               float64  `json:"f1"`
	FalseMergeRate   float64  `json:"false_merge_rate"`
	FalseSplitRate   float64  `json:"false_split_rate"`
	PrecisionCI      Interval `json:"precision_ci"`
	RecallCI         Interval `json:"recall_ci"`
	F1CI             Interval `json:"f1_ci"`
	FalseMergeRateCI Interval `json:"false_merge_rate_ci"`
	FalseSplitRateCI Interval `json:"false_split_rate_ci"`
}

// StratumMetrics is MetricSummary scoped to one sampling stratum.
type StratumMetrics struct {
	Stratum string        `json:"stratum"`
	Metrics MetricSummary `json:"metrics"`
}

// ThresholdConfig is the JSON representation of the thresholds used for a score
// or sweep point.
type ThresholdConfig struct {
	Duplicate        float64 `json:"duplicate"`
	Candidate        float64 `json:"candidate"`
	TitleMin         float64 `json:"title_min"`
	AgencyBodyShare  float64 `json:"agency_body_share"`
	ExcerptBodyShare float64 `json:"excerpt_body_share"`
	ContainMinRatio  float64 `json:"contain_min_ratio"`
}

// ScoreReport is the output of Score.
type ScoreReport struct {
	Total      int              `json:"total"`
	Evaluated  int              `json:"evaluated"`
	Skipped    int              `json:"skipped"`
	Resamples  int              `json:"resamples"`
	Seed       int64            `json:"seed"`
	Thresholds ThresholdConfig  `json:"thresholds"`
	Overall    MetricSummary    `json:"overall"`
	ByStratum  []StratumMetrics `json:"by_stratum"`
}

// ScoreOptions configures Score.
type ScoreOptions struct {
	Resamples  int
	Seed       int64
	Thresholds *pipeline.NearDupThresholds
}

// SweepOptions configures Sweep over a grid of threshold candidates.
type SweepOptions struct {
	Resamples        int
	Seed             int64
	Duplicate        []float64
	AgencyBodyShare  []float64
	Candidate        []float64
	TitleMin         []float64
}

// SweepPoint is one threshold configuration's score in a sweep.
type SweepPoint struct {
	Thresholds ThresholdConfig `json:"thresholds"`
	Overall    MetricSummary   `json:"overall"`
}

// SweepReport is the output of Sweep.
type SweepReport struct {
	Total     int          `json:"total"`
	Evaluated int          `json:"evaluated"`
	Skipped   int          `json:"skipped"`
	Resamples int          `json:"resamples"`
	Seed      int64        `json:"seed"`
	Points    []SweepPoint `json:"points"`
}

type loadedPair struct {
	entry LabelEntry
	snapA PostingSnapshot
	snapB PostingSnapshot
}

type outcome struct {
	truthDup bool
	predDup  bool
}

// Score loads all labels from store, verifies every referenced local snapshot's
// SHA-256 hash (failing closed on missing text or hash mismatch), replays each
// non-skip pair through Reconcile and AnnotateNearDuplicates in an isolated
// in-memory ledger, and computes overall and per-stratum metrics with 95%
// bootstrap confidence intervals.
func Score(ctx context.Context, store *Store, opts ScoreOptions) (ScoreReport, error) {
	if err := ctx.Err(); err != nil {
		return ScoreReport{}, err
	}
	resamples, err := normalizeResamples(opts.Resamples)
	if err != nil {
		return ScoreReport{}, err
	}
	if err := validateThresholds(opts.Thresholds); err != nil {
		return ScoreReport{}, err
	}
	pairs, err := loadVerifiedPairs(store)
	if err != nil {
		return ScoreReport{}, err
	}
	return scoreLoadedPairs(ctx, pairs, opts.Thresholds, resamples, opts.Seed)
}

// Sweep evaluates a Cartesian grid of threshold overrides over the labeled
// pairs without modifying any live ledger.
func Sweep(ctx context.Context, store *Store, opts SweepOptions) (SweepReport, error) {
	if err := ctx.Err(); err != nil {
		return SweepReport{}, err
	}
	resamples, err := normalizeResamples(opts.Resamples)
	if err != nil {
		return SweepReport{}, err
	}
	grid, err := buildSweepGrid(opts)
	if err != nil {
		return SweepReport{}, err
	}
	pairs, err := loadVerifiedPairs(store)
	if err != nil {
		return SweepReport{}, err
	}
	points := make([]SweepPoint, 0, len(grid))
	var total, evaluated, skipped int
	for _, th := range grid {
		if err := ctx.Err(); err != nil {
			return SweepReport{}, err
		}
		thCopy := th
		rep, err := scoreLoadedPairs(ctx, pairs, &thCopy, resamples, opts.Seed)
		if err != nil {
			return SweepReport{}, err
		}
		total, evaluated, skipped = rep.Total, rep.Evaluated, rep.Skipped
		points = append(points, SweepPoint{
			Thresholds: rep.Thresholds,
			Overall:    rep.Overall,
		})
	}
	return SweepReport{
		Total:     total,
		Evaluated: evaluated,
		Skipped:   skipped,
		Resamples: resamples,
		Seed:      opts.Seed,
		Points:    points,
	}, nil
}

func normalizeResamples(n int) (int, error) {
	if n == 0 {
		return DefaultResamples, nil
	}
	if n < 1 || n > MaxResamples {
		return 0, fmt.Errorf("dedupeval: resamples %d must be within 1..%d", n, MaxResamples)
	}
	return n, nil
}

func validateThresholds(th *pipeline.NearDupThresholds) error {
	if th == nil {
		return nil
	}
	checks := []struct {
		name string
		val  float64
	}{
		{"duplicate", th.Duplicate},
		{"candidate", th.Candidate},
		{"title_min", th.TitleMin},
		{"agency_body_share", th.AgencyBodyShare},
		{"excerpt_body_share", th.ExcerptBodyShare},
		{"contain_min_ratio", th.ContainMinRatio},
	}
	for _, c := range checks {
		if c.val == 0 {
			continue
		}
		if math.IsNaN(c.val) || math.IsInf(c.val, 0) || c.val < 0 || c.val > 1 {
			return fmt.Errorf("dedupeval: threshold %s=%v must be in (0, 1]", c.name, c.val)
		}
	}
	return nil
}

func resolveThresholdConfig(th *pipeline.NearDupThresholds) ThresholdConfig {
	cfg := ThresholdConfig{
		Duplicate:        pipeline.NearDupDuplicate,
		Candidate:        pipeline.NearDupCandidate,
		TitleMin:         pipeline.NearDupTitleMin,
		AgencyBodyShare:  pipeline.NearDupAgencyBodyShare,
		ExcerptBodyShare: pipeline.NearDupExcerptBodyShare,
		ContainMinRatio:  pipeline.NearDupContainMinRatio,
	}
	if th == nil {
		return cfg
	}
	if th.Duplicate > 0 {
		cfg.Duplicate = th.Duplicate
	}
	if th.Candidate > 0 {
		cfg.Candidate = th.Candidate
	}
	if th.TitleMin > 0 {
		cfg.TitleMin = th.TitleMin
	}
	if th.AgencyBodyShare > 0 {
		cfg.AgencyBodyShare = th.AgencyBodyShare
	}
	if th.ExcerptBodyShare > 0 {
		cfg.ExcerptBodyShare = th.ExcerptBodyShare
	}
	if th.ContainMinRatio > 0 {
		cfg.ContainMinRatio = th.ContainMinRatio
	}
	return cfg
}

func buildSweepGrid(opts SweepOptions) ([]pipeline.NearDupThresholds, error) {
	dups := opts.Duplicate
	if len(dups) == 0 {
		dups = []float64{pipeline.NearDupDuplicate}
	}
	agencies := opts.AgencyBodyShare
	if len(agencies) == 0 {
		agencies = []float64{pipeline.NearDupAgencyBodyShare}
	}
	cands := opts.Candidate
	if len(cands) == 0 {
		cands = []float64{pipeline.NearDupCandidate}
	}
	titles := opts.TitleMin
	if len(titles) == 0 {
		titles = []float64{pipeline.NearDupTitleMin}
	}
	total := len(dups) * len(agencies) * len(cands) * len(titles)
	if total > MaxSweepGrid {
		return nil, fmt.Errorf("dedupeval: sweep grid has %d combinations, max %d", total, MaxSweepGrid)
	}
	grid := make([]pipeline.NearDupThresholds, 0, total)
	for _, d := range dups {
		for _, a := range agencies {
			for _, c := range cands {
				for _, t := range titles {
					th := pipeline.NearDupThresholds{
						Duplicate:       d,
						AgencyBodyShare: a,
						Candidate:       c,
						TitleMin:        t,
					}
					if err := validateThresholds(&th); err != nil {
						return nil, err
					}
					grid = append(grid, th)
				}
			}
		}
	}
	return grid, nil
}

func loadVerifiedPairs(store *Store) ([]loadedPair, error) {
	if store == nil {
		return nil, errors.New("dedupeval: store is required")
	}
	entries, _, err := store.LoadLabels()
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, errors.New("dedupeval: no labeled pairs found")
	}
	pairs := make([]loadedPair, 0, len(entries))
	for _, e := range entries {
		snapA, err := store.LoadSnapshot(e.HashA)
		if err != nil {
			return nil, fmt.Errorf("pair %s (hash_a): %w", e.PairID, err)
		}
		snapB, err := store.LoadSnapshot(e.HashB)
		if err != nil {
			return nil, fmt.Errorf("pair %s (hash_b): %w", e.PairID, err)
		}
		pairs = append(pairs, loadedPair{entry: e, snapA: snapA, snapB: snapB})
	}
	return pairs, nil
}

func scoreLoadedPairs(ctx context.Context, pairs []loadedPair, th *pipeline.NearDupThresholds, resamples int, seed int64) (ScoreReport, error) {
	var allOutcomes []outcome
	byStratum := map[string][]outcome{}
	skipped := 0

	for _, lp := range pairs {
		if err := ctx.Err(); err != nil {
			return ScoreReport{}, err
		}
		if lp.entry.Verdict == VerdictSkip {
			skipped++
			continue
		}
		pred, err := ReplayPair(ctx, lp.snapA, lp.snapB, th)
		if err != nil {
			return ScoreReport{}, fmt.Errorf("replay pair %s: %w", lp.entry.PairID, err)
		}
		out := outcome{
			truthDup: lp.entry.Verdict == VerdictDuplicate,
			predDup:  pred == VerdictDuplicate,
		}
		allOutcomes = append(allOutcomes, out)
		byStratum[lp.entry.Stratum] = append(byStratum[lp.entry.Stratum], out)
	}

	rng := rand.New(rand.NewSource(seed))
	overall := computeMetrics(allOutcomes, resamples, rng)

	strataNames := make([]string, 0, len(byStratum))
	for name := range byStratum {
		strataNames = append(strataNames, name)
	}
	slices.Sort(strataNames)
	strataOut := make([]StratumMetrics, 0, len(strataNames))
	for _, name := range strataNames {
		strataOut = append(strataOut, StratumMetrics{
			Stratum: name,
			Metrics: computeMetrics(byStratum[name], resamples, rng),
		})
	}

	return ScoreReport{
		Total:      len(pairs),
		Evaluated:  len(allOutcomes),
		Skipped:    skipped,
		Resamples:  resamples,
		Seed:       seed,
		Thresholds: resolveThresholdConfig(th),
		Overall:    overall,
		ByStratum:  strataOut,
	}, nil
}

// ReplayPair replays two PostingSnapshots through pipeline.Reconcile and
// pipeline.AnnotateNearDuplicates in an isolated in-memory ledger and returns
// the predicted relationship ("duplicate", "sibling", or "distinct").
func ReplayPair(ctx context.Context, snapA, snapB PostingSnapshot, th *pipeline.NearDupThresholds) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	postA := snapA.ToPosting()
	postB := snapB.ToPosting()
	if postA.Key == "" || postB.Key == "" {
		return "", errors.New("dedupeval: posting snapshot missing key")
	}
	if postA.Key == postB.Key {
		return "", fmt.Errorf("dedupeval: pair shares identical posting key %q", postA.Key)
	}

	replayTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, t := range []time.Time{postA.SeenAt, postB.SeenAt, postA.PostedAt, postB.PostedAt} {
		if t.After(replayTime) {
			replayTime = t
		}
	}
	if postA.SeenAt.IsZero() {
		postA.SeenAt = replayTime
	}
	if postB.SeenAt.IsZero() {
		postB.SeenAt = replayTime
	}

	mem := NewMemLedger()
	boardA := boardForPosting(postA)
	boardB := boardForPosting(postB)

	if boardA.ATS == boardB.ATS && boardA.Token == boardB.Token {
		if _, err := pipeline.Reconcile(ctx, mem, boardA, []posting.Posting{postA, postB}, replayTime); err != nil {
			return "", fmt.Errorf("reconcile: %w", err)
		}
	} else {
		if _, err := pipeline.Reconcile(ctx, mem, boardA, []posting.Posting{postA}, replayTime); err != nil {
			return "", fmt.Errorf("reconcile A: %w", err)
		}
		if _, err := pipeline.Reconcile(ctx, mem, boardB, []posting.Posting{postB}, replayTime); err != nil {
			return "", fmt.Errorf("reconcile B: %w", err)
		}
	}

	opt := pipeline.NearDupOptions{
		Deadline:   10 * time.Second,
		Thresholds: th,
	}
	if _, err := pipeline.AnnotateNearDuplicates(ctx, mem, replayTime, opt); err != nil {
		return "", fmt.Errorf("near-dup: %w", err)
	}

	recA, _ := mem.Get(postA.Key)
	recB, _ := mem.Get(postB.Key)
	if (recA.Status == posting.Duplicate && recA.Annotations[pipeline.DuplicateOfKey] == string(postB.Key)) ||
		(recB.Status == posting.Duplicate && recB.Annotations[pipeline.DuplicateOfKey] == string(postA.Key)) {
		return VerdictDuplicate, nil
	}
	if recA.Annotations[pipeline.AnnDupSiblingOf] == string(postB.Key) ||
		recB.Annotations[pipeline.AnnDupSiblingOf] == string(postA.Key) {
		return VerdictSibling, nil
	}
	return VerdictDistinct, nil
}

func boardForPosting(p posting.Posting) sources.Board {
	ats := p.ATS
	token := "eval"
	parts := strings.SplitN(string(p.Key), ":", 3)
	if len(parts) >= 2 {
		if ats == "" {
			ats = posting.ATS(parts[0])
		}
		if parts[1] != "" {
			token = parts[1]
		}
	}
	if ats == "" {
		ats = posting.Other
	}
	return sources.Board{
		ATS:     ats,
		Token:   token,
		Company: p.Company,
	}
}

func computeMetrics(outcomes []outcome, resamples int, rng *rand.Rand) MetricSummary {
	var tp, fp, fn, tn int
	for _, o := range outcomes {
		switch {
		case o.truthDup && o.predDup:
			tp++
		case !o.truthDup && o.predDup:
			fp++
		case o.truthDup && !o.predDup:
			fn++
		default:
			tn++
		}
	}
	prec, rec, f1, fmr, fsr := rates(tp, fp, fn, tn)
	m := MetricSummary{
		Evaluated:      len(outcomes),
		TP:             tp,
		FP:             fp,
		FN:             fn,
		TN:             tn,
		Precision:      prec,
		Recall:         rec,
		F1:             f1,
		FalseMergeRate: fmr,
		FalseSplitRate: fsr,
	}
	if len(outcomes) == 0 || resamples <= 0 {
		return m
	}

	precSamples := make([]float64, resamples)
	recSamples := make([]float64, resamples)
	f1Samples := make([]float64, resamples)
	fmrSamples := make([]float64, resamples)
	fsrSamples := make([]float64, resamples)

	n := len(outcomes)
	for r := 0; r < resamples; r++ {
		var btp, bfp, bfn, btn int
		for i := 0; i < n; i++ {
			o := outcomes[rng.Intn(n)]
			switch {
			case o.truthDup && o.predDup:
				btp++
			case !o.truthDup && o.predDup:
				bfp++
			case o.truthDup && !o.predDup:
				bfn++
			default:
				btn++
			}
		}
		p, rc, f, fm, fs := rates(btp, bfp, bfn, btn)
		precSamples[r] = p
		recSamples[r] = rc
		f1Samples[r] = f
		fmrSamples[r] = fm
		fsrSamples[r] = fs
	}

	m.PrecisionCI = percentileCI(precSamples)
	m.RecallCI = percentileCI(recSamples)
	m.F1CI = percentileCI(f1Samples)
	m.FalseMergeRateCI = percentileCI(fmrSamples)
	m.FalseSplitRateCI = percentileCI(fsrSamples)
	return m
}

func rates(tp, fp, fn, tn int) (precision, recall, f1, falseMerge, falseSplit float64) {
	if tp+fp > 0 {
		precision = float64(tp) / float64(tp+fp)
	}
	if tp+fn > 0 {
		recall = float64(tp) / float64(tp+fn)
		falseSplit = float64(fn) / float64(tp+fn)
	}
	if precision+recall > 0 {
		f1 = 2 * precision * recall / (precision + recall)
	}
	if fp+tn > 0 {
		falseMerge = float64(fp) / float64(fp+tn)
	}
	return precision, recall, f1, falseMerge, falseSplit
}

func percentileCI(samples []float64) Interval {
	if len(samples) == 0 {
		return Interval{}
	}
	slices.Sort(samples)
	loIdx := int(math.Floor(0.025 * float64(len(samples)-1)))
	hiIdx := int(math.Ceil(0.975 * float64(len(samples)-1)))
	if loIdx < 0 {
		loIdx = 0
	}
	if hiIdx >= len(samples) {
		hiIdx = len(samples) - 1
	}
	return Interval{Low: samples[loIdx], High: samples[hiIdx]}
}

// Table formats ScoreReport as a human-readable Markdown table.
func (r ScoreReport) Table() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Dedup eval: %d evaluated, %d skipped (%d total), resamples=%d, seed=%d\n",
		r.Evaluated, r.Skipped, r.Total, r.Resamples, r.Seed)
	fmt.Fprintf(&b, "Thresholds: duplicate=%.2f candidate=%.2f title_min=%.2f agency_body_share=%.2f\n\n",
		r.Thresholds.Duplicate, r.Thresholds.Candidate, r.Thresholds.TitleMin, r.Thresholds.AgencyBodyShare)
	fmt.Fprintln(&b, "| Stratum | N | Precision (95% CI) | Recall (95% CI) | F1 (95% CI) | False-Merge (95% CI) | False-Split (95% CI) |")
	fmt.Fprintln(&b, "|---|---:|---|---|---|---|---|")
	writeMetricRow(&b, "overall", r.Overall)
	for _, st := range r.ByStratum {
		writeMetricRow(&b, st.Stratum, st.Metrics)
	}
	return b.String()
}

func writeMetricRow(b *strings.Builder, name string, m MetricSummary) {
	fmt.Fprintf(b, "| %s | %d | %.3f [%.3f, %.3f] | %.3f [%.3f, %.3f] | %.3f [%.3f, %.3f] | %.3f [%.3f, %.3f] | %.3f [%.3f, %.3f] |\n",
		name, m.Evaluated,
		m.Precision, m.PrecisionCI.Low, m.PrecisionCI.High,
		m.Recall, m.RecallCI.Low, m.RecallCI.High,
		m.F1, m.F1CI.Low, m.F1CI.High,
		m.FalseMergeRate, m.FalseMergeRateCI.Low, m.FalseMergeRateCI.High,
		m.FalseSplitRate, m.FalseSplitRateCI.Low, m.FalseSplitRateCI.High,
	)
}

// Table formats SweepReport as a human-readable Markdown table.
func (r SweepReport) Table() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Dedup threshold sweep: %d evaluated, %d skipped (%d total), resamples=%d, seed=%d\n\n",
		r.Evaluated, r.Skipped, r.Total, r.Resamples, r.Seed)
	fmt.Fprintln(&b, "| Dup | AgencyBody | Cand | TitleMin | Precision | Recall | F1 | False-Merge | False-Split |")
	fmt.Fprintln(&b, "|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, pt := range r.Points {
		m := pt.Overall
		fmt.Fprintf(&b, "| %.2f | %.2f | %.2f | %.2f | %.3f | %.3f | %.3f | %.3f | %.3f |\n",
			pt.Thresholds.Duplicate, pt.Thresholds.AgencyBodyShare, pt.Thresholds.Candidate, pt.Thresholds.TitleMin,
			m.Precision, m.Recall, m.F1, m.FalseMergeRate, m.FalseSplitRate,
		)
	}
	return b.String()
}

// MemLedger is an isolated, in-memory ledger.Ledger implementation for offline
// pair replay.
type MemLedger struct {
	mu   sync.Mutex
	recs map[posting.Key]ledger.Record
}

// NewMemLedger returns an empty in-memory ledger.
func NewMemLedger() *MemLedger {
	return &MemLedger{recs: map[posting.Key]ledger.Record{}}
}

func (m *MemLedger) Append(ctx context.Context, e ledger.Event) error {
	return m.AppendBatch(ctx, []ledger.Event{e})
}

func (m *MemLedger) AppendBatch(ctx context.Context, evs []ledger.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range evs {
		if e.Key == "" || !e.Status.Valid() {
			return fmt.Errorf("dedupeval: invalid ledger event for key %q status %q", e.Key, e.Status)
		}
		r, exists := m.recs[e.Key]
		if !exists {
			r = ledger.Record{
				Key:         e.Key,
				Annotations: map[string]string{},
				FirstSeen:   e.At,
			}
		}
		r.Status = e.Status
		r.LastEvent = e.At
		if !e.SeenAt.IsZero() {
			r.LastSeenAt = e.SeenAt
		}
		if e.Posting != nil {
			r.Posting = *e.Posting
		}
		if r.Annotations == nil {
			r.Annotations = map[string]string{}
		}
		for k, v := range e.Annotations {
			if v == "" {
				delete(r.Annotations, k)
			} else {
				r.Annotations[k] = v
			}
		}
		m.recs[e.Key] = r
	}
	return nil
}

func (m *MemLedger) Get(k posting.Key) (ledger.Record, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recs[k]
	if !ok {
		return ledger.Record{}, false
	}
	r.Annotations = maps.Clone(r.Annotations)
	return r, true
}

func (m *MemLedger) All() []ledger.Record {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ledger.Record, 0, len(m.recs))
	for _, r := range m.recs {
		r.Annotations = maps.Clone(r.Annotations)
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b ledger.Record) int {
		return cmp.Compare(a.Key, b.Key)
	})
	return out
}

func (m *MemLedger) Close() error { return nil }
