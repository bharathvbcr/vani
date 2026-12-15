package rankfit

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// GateBaselineVersion is the schema version of a local eval gate baseline report.
const GateBaselineVersion = 1

// GateBaselineKind identifies a local eval gate baseline/report document.
const GateBaselineKind = "vani.eval.gate_report.v1"

// Default gate regression tolerances.
const (
	DefaultGateMaxPrecisionDrop = 0.02
	DefaultGateMaxBrierRise     = 0.01
)

// GateOptions controls a local `vani eval gate` replay run.
type GateOptions struct {
	Seed             uint64
	MaxPrecisionDrop float64
	MaxBrierRise     float64
	CandidateFile    *File
	RunFit           bool
	UseDomainFit     bool
	Now              time.Time
}

// GateFitSummary records what rankfit.Fit did during the replay.
type GateFitSummary struct {
	Ran          bool    `json:"ran"`
	Applied      bool    `json:"applied"`
	Reason       string  `json:"reason,omitempty"`
	Judged       int     `json:"judged"`
	HeldOutPairs int     `json:"held_out_pairs,omitempty"`
	HandAccuracy float64 `json:"hand_accuracy,omitempty"`
	FitAccuracy  float64 `json:"fit_accuracy,omitempty"`
}

// GatePrecisionMetric is one Precision@K measurement (and optional baseline diff).
type GatePrecisionMetric struct {
	Ordering  string   `json:"ordering"`
	K         int      `json:"k"`
	Shown     int      `json:"shown"`
	Wanted    int      `json:"wanted"`
	N         int      `json:"n"`
	Precision float64  `json:"precision"`
	Baseline  *float64 `json:"baseline_precision,omitempty"`
	Delta     *float64 `json:"delta,omitempty"`
}

// GateBrierMetric is one backend's Brier score (and optional baseline diff).
type GateBrierMetric struct {
	Backend  string   `json:"backend"`
	Slot     string   `json:"slot"`
	N        int      `json:"n"`
	Brier    float64  `json:"brier"`
	Baseline *float64 `json:"baseline_brier,omitempty"`
	Delta    *float64 `json:"delta,omitempty"`
}

// GateRegression describes one threshold violation against the pinned baseline.
type GateRegression struct {
	Metric   string  `json:"metric"`
	Baseline float64 `json:"baseline"`
	Current  float64 `json:"current"`
	Delta    float64 `json:"delta"`
	Limit    float64 `json:"limit"`
}

// GateReport is the complete deterministic output of a `vani eval gate` run.
type GateReport struct {
	V                int                   `json:"v"`
	Kind             string                `json:"kind"`
	GeneratedAt      time.Time             `json:"generated_at"`
	SnapshotRows     int                   `json:"snapshot_rows"`
	Judged           int                   `json:"judged"`
	MaxPrecisionDrop float64               `json:"max_precision_drop"`
	MaxBrierRise     float64               `json:"max_brier_rise"`
	Fit              GateFitSummary        `json:"fit"`
	Precision        []GatePrecisionMetric `json:"precision"`
	Backends         []GateBrierMetric     `json:"backends"`
	Regressions      []GateRegression      `json:"regressions,omitempty"`
	HasBaseline      bool                  `json:"has_baseline"`
	Passed           bool                  `json:"passed"`
}

// RunGate replays Targets -> Fit -> File.Apply -> eval.BuildRelevance over snap
// and compares Precision@5/10/20 and per-backend Brier scores against baseline
// (when non-nil).
func RunGate(snap eval.GateSnapshot, baseline *GateReport, opt GateOptions) (GateReport, error) {
	if len(snap.Rows) == 0 {
		return GateReport{}, errors.New("rankfit: gate snapshot has no rows")
	}
	if opt.Seed == 0 {
		opt.Seed = 1
	}
	if opt.MaxPrecisionDrop < 0 || math.IsNaN(opt.MaxPrecisionDrop) || math.IsInf(opt.MaxPrecisionDrop, 0) {
		return GateReport{}, fmt.Errorf("rankfit: invalid max precision drop %v", opt.MaxPrecisionDrop)
	}
	if opt.MaxBrierRise < 0 || math.IsNaN(opt.MaxBrierRise) || math.IsInf(opt.MaxBrierRise, 0) {
		return GateReport{}, fmt.Errorf("rankfit: invalid max brier rise %v", opt.MaxBrierRise)
	}
	ts := opt.Now
	if ts.IsZero() {
		ts = time.Now().UTC()
	}

	// 1. Reconstruct synthetic labels, marks, impressions, and inputs keyed by
	// sha256:<key_sha256> so Targets, Fit, and BuildRelevance run unmodified.
	labels := make(map[posting.Key]eval.Entry, len(snap.Rows))
	marksMap := make(map[posting.Key]marks.Entry)
	var impressions []feedback.Impression
	inputsByKey := make(map[posting.Key]jobinsight.Inputs, len(snap.Rows))
	rowByKey := make(map[posting.Key]eval.GateSnapshotRow, len(snap.Rows))

	for _, row := range snap.Rows {
		key := posting.Key("sha256:" + row.KeySHA256)
		inputsByKey[key] = row.Inputs.ToJobInsightInputs()
		rowByKey[key] = row
		if row.WouldApply != "" {
			labels[key] = eval.Entry{
				V:         eval.SchemaVersion,
				Key:       key,
				Labels:    map[string]string{eval.WouldApply: row.WouldApply},
				LabeledAt: snap.ExportedAt,
				Source:    row.Source,
				PSelect:   row.PSelect,
			}
		}
		switch row.Mark {
		case "saved":
			marksMap[key] = marks.Entry{Mark: marks.Saved, MarkedAt: snap.ExportedAt.Add(-time.Hour)}
		case "applied":
			marksMap[key] = marks.Entry{Mark: marks.Applied, MarkedAt: snap.ExportedAt.Add(-time.Hour)}
		case "hidden":
			marksMap[key] = marks.Entry{Mark: marks.Hidden, MarkedAt: snap.ExportedAt.Add(-time.Hour)}
		}
		if row.Passed {
			impressions = append(impressions, feedback.Impression{
				Key:     key,
				Surface: feedback.SurfaceDigest,
				At:      snap.ExportedAt.Add(-time.Hour),
			})
		}
	}

	targets, tc, err := Targets(labels, impressions, marksMap)
	if err != nil {
		return GateReport{}, fmt.Errorf("rankfit: gate targets: %w", err)
	}

	base := jobinsight.DefaultWeights()
	base.UseDomainFit = opt.UseDomainFit

	// 2. Optionally run rankfit.Fit to exercise the fitting stage on the snapshot.
	fitSummary := GateFitSummary{Judged: tc.Judged()}
	var fittedFile File
	if opt.RunFit {
		if tc.Judged() < MinJudged {
			fitSummary.Reason = fmt.Sprintf("fewer than %d judged rows (%d)", MinJudged, tc.Judged())
		} else {
			items := make([]Item, 0, len(targets))
			for _, key := range slices.Sorted(func(yield func(posting.Key) bool) {
				for k := range targets {
					if !yield(k) {
						return
					}
				}
			}) {
				tgt := targets[key]
				res := jobinsight.ScoreWith(inputsByKey[key], base)
				it, err := ItemFrom(string(key), res, tgt)
				if err != nil {
					return GateReport{}, fmt.Errorf("rankfit: gate item %s: %w", key, err)
				}
				items = append(items, it)
			}
			fres, ferr := Fit(items, base, Options{Seed: opt.Seed, HoldoutPct: DefaultHoldoutPct})
			var nr *NotRunError
			switch {
			case errors.As(ferr, &nr):
				fitSummary.Reason = nr.Error()
			case ferr != nil:
				return GateReport{}, fmt.Errorf("rankfit: gate fit: %w", ferr)
			default:
				fitSummary.Ran = true
				fitSummary.HeldOutPairs = fres.HeldOutPairs
				fitSummary.HandAccuracy = fres.HandAccuracy
				fitSummary.FitAccuracy = fres.FitAccuracy
				sh := fres.Shares
				fittedFile = File{V: FileVersion, FittedAt: ts, Shares: &sh}
			}
		}
	}

	// 3. Apply candidate rankfit.File (explicit --weights takes precedence;
	// otherwise apply fitted shares when Fit ran, or empty File for hand weights).
	var applyFile File
	switch {
	case opt.CandidateFile != nil:
		applyFile = *opt.CandidateFile
	case fitSummary.Ran:
		applyFile = fittedFile
		fitSummary.Applied = true
	}
	candidateWeights := applyFile.Apply(base)
	if opt.UseDomainFit {
		candidateWeights.UseDomainFit = true
	}

	// 4. Score all snapshot rows under candidateWeights and build deterministic
	// Priority and Relevance orderings.
	type scoredRow struct {
		key posting.Key
		pri float64
		rel float64
	}
	scored := make([]scoredRow, 0, len(snap.Rows))
	for _, row := range snap.Rows {
		key := posting.Key("sha256:" + row.KeySHA256)
		res := jobinsight.ScoreWith(inputsByKey[key], candidateWeights)
		scored = append(scored, scoredRow{key: key, pri: res.Score, rel: res.Relevance})
	}
	byPri := append([]scoredRow(nil), scored...)
	slices.SortFunc(byPri, func(a, b scoredRow) int {
		if c := cmp.Compare(b.pri, a.pri); c != 0 {
			return c
		}
		if c := cmp.Compare(b.rel, a.rel); c != 0 {
			return c
		}
		return cmp.Compare(a.key, b.key)
	})
	byRel := append([]scoredRow(nil), scored...)
	slices.SortFunc(byRel, func(a, b scoredRow) int {
		if c := cmp.Compare(b.rel, a.rel); c != 0 {
			return c
		}
		if c := cmp.Compare(b.pri, a.pri); c != 0 {
			return c
		}
		return cmp.Compare(a.key, b.key)
	})
	extractKeys := func(s []scoredRow) []posting.Key {
		out := make([]posting.Key, len(s))
		for i, x := range s {
			out[i] = x.key
		}
		return out
	}
	orderings := []eval.Ordering{
		{Name: "Priority", Keys: extractKeys(byPri)},
		{Name: "Relevance", Keys: extractKeys(byRel)},
	}

	// 5. Reconstruct minimal triage-annotation records for eval.BuildRelevance,
	// applying candidateWeights' Platt calibration to recorded p when present.
	recs := make([]ledger.Record, 0, len(snap.Rows))
	for _, row := range snap.Rows {
		key := posting.Key("sha256:" + row.KeySHA256)
		ann := map[string]string{}
		writeSlot := func(slotName string, sl eval.ScrubbedSlot) {
			if !sl.Answered || sl.Value == "" {
				return
			}
			pre := ledger.AnnTriagePrefix + slotName
			ann[pre] = sl.Value
			ann[pre+ledger.AnnTriageSuffixReading] = "answered"
			if sl.Backend != "" {
				ann[pre+ledger.AnnTriageSuffixBackend] = sl.Backend
			}
			if sl.HasP {
				p := calibratedProb(candidateWeights, sl.Backend, slotName, sl.P)
				ann[pre+ledger.AnnTriageSuffixP] = strconv.FormatFloat(p, 'f', 6, 64)
			}
		}
		writeSlot("role_fit", row.Inputs.RoleFit)
		writeSlot(jdtriage.SlotDomainFit, row.Inputs.DomainFit)
		writeSlot("seniority", row.Inputs.Seniority)
		recs = append(recs, ledger.Record{Key: key, Annotations: ann})
	}

	names := eval.Names{
		UseDomainFit:    candidateWeights.UseDomainFit,
		SparedSeniority: candidateWeights.SpareSeniorityMismatch,
	}
	rel := eval.BuildRelevance(labels, recs, orderings, eval.DefaultPrecisionKs, names)

	rep := GateReport{
		V:                GateBaselineVersion,
		Kind:             GateBaselineKind,
		GeneratedAt:      ts.UTC(),
		SnapshotRows:     len(snap.Rows),
		Judged:           rel.Judged,
		MaxPrecisionDrop: opt.MaxPrecisionDrop,
		MaxBrierRise:     opt.MaxBrierRise,
		Fit:              fitSummary,
		HasBaseline:      baseline != nil,
		Passed:           true,
	}

	// Build baseline lookup maps.
	type pk struct {
		ordering string
		k        int
	}
	basePrec := map[pk]GatePrecisionMetric{}
	type bk struct {
		backend string
		slot    string
	}
	baseBrier := map[bk]GateBrierMetric{}
	if baseline != nil {
		for _, p := range baseline.Precision {
			if p.N > 0 {
				basePrec[pk{p.Ordering, p.K}] = p
			}
		}
		for _, b := range baseline.Backends {
			if b.N > 0 {
				baseBrier[bk{b.Backend, b.Slot}] = b
			}
		}
	}

	for _, pr := range rel.Precision {
		val := 0.0
		if pr.N > 0 {
			val = float64(pr.Wanted) / float64(pr.N)
		}
		m := GatePrecisionMetric{
			Ordering:  pr.Ordering,
			K:         pr.K,
			Shown:     pr.Shown,
			Wanted:    pr.Wanted,
			N:         pr.N,
			Precision: val,
		}
		if bp, ok := basePrec[pk{pr.Ordering, pr.K}]; ok && pr.N > 0 {
			bVal := bp.Precision
			d := val - bVal
			m.Baseline = &bVal
			m.Delta = &d
			if d < -opt.MaxPrecisionDrop-1e-12 {
				rep.Passed = false
				rep.Regressions = append(rep.Regressions, GateRegression{
					Metric:   fmt.Sprintf("%s Precision@%d", pr.Ordering, pr.K),
					Baseline: bVal,
					Current:  val,
					Delta:    d,
					Limit:    -opt.MaxPrecisionDrop,
				})
			}
		}
		rep.Precision = append(rep.Precision, m)
	}

	for _, br := range rel.Backends {
		brier, ok := br.Brier()
		if !ok {
			continue
		}
		m := GateBrierMetric{
			Backend: br.Backend,
			Slot:    br.Slot,
			N:       br.N,
			Brier:   brier,
		}
		if bb, ok := baseBrier[bk{br.Backend, br.Slot}]; ok {
			bVal := bb.Brier
			d := brier - bVal
			m.Baseline = &bVal
			m.Delta = &d
			if d > opt.MaxBrierRise+1e-12 {
				rep.Passed = false
				rep.Regressions = append(rep.Regressions, GateRegression{
					Metric:   fmt.Sprintf("Backend %s (%s) Brier", br.Backend, br.Slot),
					Baseline: bVal,
					Current:  brier,
					Delta:    d,
					Limit:    opt.MaxBrierRise,
				})
			}
		}
		rep.Backends = append(rep.Backends, m)
	}

	return rep, nil
}

// calibratedProb applies slot-specific or backend-level Platt calibration from
// w to p when configured, returning the raw p otherwise.
func calibratedProb(w jobinsight.Weights, backend, slot string, p float64) float64 {
	if backend == "" {
		return p
	}
	if cal, ok := w.SlotCalibration[jobinsight.CalibrationKey{Backend: backend, Slot: slot}]; ok {
		if c, cok := cal.Conf(p, true); cok {
			return c
		}
	}
	if cal, ok := w.Calibration[backend]; ok {
		if c, cok := cal.Conf(p, true); cok {
			return c
		}
	}
	return p
}

// Markdown renders r as a human-readable Markdown report.
func (r GateReport) Markdown() string {
	var b strings.Builder
	status := "PASS"
	if !r.Passed {
		status = "FAIL"
	} else if !r.HasBaseline {
		status = "BASELINE"
	}
	fmt.Fprintf(&b, "# Vani Eval Gate (%s)\n\n", status)
	fmt.Fprintf(&b, "- Snapshot rows: %d (judged: %d)\n", r.SnapshotRows, r.Judged)
	fmt.Fprintf(&b, "- Thresholds: max Precision@K drop = %.4f, max Brier rise = %.4f\n", r.MaxPrecisionDrop, r.MaxBrierRise)
	if r.Fit.Ran {
		fmt.Fprintf(&b, "- Rankfit replay: ran (held-out pairs=%d, hand=%.4f, fit=%.4f, applied=%v)\n",
			r.Fit.HeldOutPairs, r.Fit.HandAccuracy, r.Fit.FitAccuracy, r.Fit.Applied)
	} else if r.Fit.Reason != "" {
		fmt.Fprintf(&b, "- Rankfit replay: not run (%s)\n", r.Fit.Reason)
	}
	b.WriteString("\n## Precision@K\n\n")
	if r.HasBaseline {
		b.WriteString("| ordering | k | shown | wanted/n | precision | baseline | delta |\n|---|---|---|---|---|---|---|\n")
		for _, p := range r.Precision {
			baseStr, deltaStr := "n/a", "n/a"
			if p.Baseline != nil {
				baseStr = fmt.Sprintf("%.4f", *p.Baseline)
			}
			if p.Delta != nil {
				deltaStr = fmt.Sprintf("%+.4f", *p.Delta)
			}
			fmt.Fprintf(&b, "| %s | %d | %d | %d/%d | %.4f | %s | %s |\n",
				p.Ordering, p.K, p.Shown, p.Wanted, p.N, p.Precision, baseStr, deltaStr)
		}
	} else {
		b.WriteString("| ordering | k | shown | wanted/n | precision |\n|---|---|---|---|---|\n")
		for _, p := range r.Precision {
			fmt.Fprintf(&b, "| %s | %d | %d | %d/%d | %.4f |\n",
				p.Ordering, p.K, p.Shown, p.Wanted, p.N, p.Precision)
		}
	}

	b.WriteString("\n## Backend Brier Scores\n\n")
	if len(r.Backends) == 0 {
		b.WriteString("no data: no judged postings with backend p values\n")
	} else if r.HasBaseline {
		b.WriteString("| backend | slot | n | brier | baseline | delta |\n|---|---|---|---|---|---|\n")
		for _, br := range r.Backends {
			baseStr, deltaStr := "n/a", "n/a"
			if br.Baseline != nil {
				baseStr = fmt.Sprintf("%.4f", *br.Baseline)
			}
			if br.Delta != nil {
				deltaStr = fmt.Sprintf("%+.4f", *br.Delta)
			}
			fmt.Fprintf(&b, "| %s | %s | %d | %.4f | %s | %s |\n",
				br.Backend, br.Slot, br.N, br.Brier, baseStr, deltaStr)
		}
	} else {
		b.WriteString("| backend | slot | n | brier |\n|---|---|---|---|\n")
		for _, br := range r.Backends {
			fmt.Fprintf(&b, "| %s | %s | %d | %.4f |\n", br.Backend, br.Slot, br.N, br.Brier)
		}
	}

	if len(r.Regressions) > 0 {
		b.WriteString("\n## Regressions\n\n")
		b.WriteString("| metric | baseline | current | delta | limit |\n|---|---|---|---|---|\n")
		for _, reg := range r.Regressions {
			fmt.Fprintf(&b, "| %s | %.4f | %.4f | %+.4f | %+.4f |\n",
				reg.Metric, reg.Baseline, reg.Current, reg.Delta, reg.Limit)
		}
	}
	return b.String()
}

// JSON marshals r as indented JSON with a trailing newline.
func (r GateReport) JSON() ([]byte, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// WriteGateBaseline atomically writes rep to path after verifying path is
// outside any Git repository tree.
func WriteGateBaseline(path string, rep GateReport) error {
	if err := eval.RefuseInsideGitRepo(path); err != nil {
		return err
	}
	data, err := rep.JSON()
	if err != nil {
		return fmt.Errorf("rankfit: marshal gate baseline: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("rankfit: create baseline dir: %w", err)
	}
	return atomicfile.Write(path, data)
}

// ReadGateBaseline reads and validates a stored GateReport baseline from path.
func ReadGateBaseline(path string) (GateReport, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return GateReport{}, err
	}
	var rep GateReport
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rep); err != nil {
		return GateReport{}, fmt.Errorf("rankfit: decode gate baseline %s: %w", path, err)
	}
	if rep.V != GateBaselineVersion {
		return GateReport{}, fmt.Errorf("rankfit: unsupported gate baseline version %d (want %d)", rep.V, GateBaselineVersion)
	}
	if rep.Kind != GateBaselineKind {
		return GateReport{}, fmt.Errorf("rankfit: unexpected gate baseline kind %q", rep.Kind)
	}
	return rep, nil
}
