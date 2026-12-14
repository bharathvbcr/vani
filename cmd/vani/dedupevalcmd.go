package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bharathvbcr/Vani/internal/dedupeval"
	"github.com/bharathvbcr/Vani/internal/pipeline"
)

// openDedupEvalStore opens the split dedup-eval store. Labels default to
// <stateDir>/eval/dedup_pairs (or --labels eval/dedup_pairs for version
// control); local posting snapshots always live under
// <stateDir>/eval/dedup_text and are refused inside any git repository root.
func (e *env) openDedupEvalStore(labels string, readOnly bool) (*dedupeval.Store, error) {
	if labels == "" {
		labels = filepath.Join(e.stateDir, "eval", "dedup_pairs")
	}
	textDir := filepath.Join(e.stateDir, "eval", "dedup_text")
	if readOnly {
		return dedupeval.OpenReadOnly(labels, textDir)
	}
	return dedupeval.NewStore(labels, textDir)
}

func (e *env) cmdDedupEval(args []string) error {
	if len(args) == 0 {
		return usagef("dedup-eval: want `dedup-eval draw`, `dedup-eval label`, or `dedup-eval score`")
	}
	switch args[0] {
	case "draw":
		return e.cmdDedupEvalDraw(args[1:])
	case "label":
		return e.cmdDedupEvalLabel(args[1:])
	case "score":
		return e.cmdDedupEvalScore(args[1:])
	default:
		return usagef("dedup-eval: unknown subcommand %q (want draw, label, or score)", args[0])
	}
}

func (e *env) cmdDedupEvalDraw(args []string) error {
	fs := e.newFlags("dedup-eval draw")
	n := fs.Int("n", 30, fmt.Sprintf("maximum pairs to draw (1..%d)", dedupeval.MaxBatch))
	labels := fs.String("labels", "", "label directory for skipping already-labeled pairs (default: state dir)")
	seed := fs.Int64("seed", 0, "deterministic shuffle seed (0: time-based)")
	asJSON := e.jsonFlag(fs, "drawn pair hashes and stratum counts as JSON on stdout")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *n < 1 || *n > dedupeval.MaxBatch {
		return usagef("dedup-eval draw: -n must be within 1..%d", dedupeval.MaxBatch)
	}
	store, err := e.openDedupEvalStore(*labels, false)
	if err != nil {
		return err
	}
	recs, err := e.ledgerRecords()
	if err != nil {
		return err
	}
	sd := *seed
	if sd == 0 {
		sd = now().UnixNano()
	}
	res, err := dedupeval.Draw(recs, store, dedupeval.DrawOptions{
		N:    *n,
		Seed: sd,
		Now:  now().UTC(),
	})
	return e.reply(*asJSON, res, err, func() {
		fmt.Fprintf(e.stdout, "drew %d pair(s) (seed=%d, skipped_labeled=%d)\n", len(res.Drawn), res.Seed, res.SkippedLabeled)
		for _, st := range dedupeval.AllStrata {
			if c := res.ByStratum[st]; c > 0 || res.PoolByStratum[st] > 0 {
				fmt.Fprintf(e.stdout, "  %-24s drawn=%d  pool=%d\n", st, c, res.PoolByStratum[st])
			}
		}
		fmt.Fprintf(e.stdout, "local text snapshots: %s\n", store.TextDir())
	})
}

func (e *env) cmdDedupEvalLabel(args []string) error {
	fs := e.newFlags("dedup-eval label")
	n := fs.Int("n", 20, fmt.Sprintf("maximum pairs to label this session (1..%d)", dedupeval.MaxBatch))
	labels := fs.String("labels", "", "label directory (default: state dir; use eval/dedup_pairs to commit hashes in git)")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *n < 1 || *n > dedupeval.MaxBatch {
		return usagef("dedup-eval label: -n must be within 1..%d", dedupeval.MaxBatch)
	}
	store, err := e.openDedupEvalStore(*labels, false)
	if err != nil {
		return err
	}
	in := e.stdin
	if in == nil {
		in = stdin
	}
	res, err := dedupeval.Label(in, e.stdout, store, *n)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "labeled %d of %d queued pair(s) into %s\n", res.Labeled, res.Queued, store.LabelDir())
	return nil
}

func (e *env) cmdDedupEvalScore(args []string) error {
	fs := e.newFlags("dedup-eval score")
	labels := fs.String("labels", "", "label directory (default: state dir)")
	resamples := fs.Int("resamples", dedupeval.DefaultResamples, fmt.Sprintf("bootstrap resamples for 95%% CIs (1..%d)", dedupeval.MaxResamples))
	seed := fs.Int64("seed", 1, "deterministic bootstrap seed")
	sweep := fs.Bool("sweep", false, "run default threshold sweep over duplicate (0.85,0.90,0.95) and agency_body_share (0.60,0.70,0.80)")
	sweepDup := fs.String("sweep-duplicate", "", "comma-separated NearDupDuplicate thresholds to sweep (e.g. 0.85,0.90,0.95)")
	sweepAgency := fs.String("sweep-agency-body-share", "", "comma-separated NearDupAgencyBodyShare thresholds to sweep (e.g. 0.60,0.70,0.80)")
	sweepCand := fs.String("sweep-candidate", "", "comma-separated NearDupCandidate thresholds to sweep")
	sweepTitle := fs.String("sweep-title-min", "", "comma-separated NearDupTitleMin thresholds to sweep")
	asJSON := e.jsonFlag(fs, "precision, recall, F1, false-merge/split rates, and 95% bootstrap CIs as JSON on stdout")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *resamples < 1 || *resamples > dedupeval.MaxResamples {
		return usagef("dedup-eval score: --resamples must be within 1..%d", dedupeval.MaxResamples)
	}
	store, err := e.openDedupEvalStore(*labels, true)
	if err != nil {
		return err
	}

	dups, err := parseFloatCSV(*sweepDup, "sweep-duplicate")
	if err != nil {
		return usagef("dedup-eval score: %v", err)
	}
	agencies, err := parseFloatCSV(*sweepAgency, "sweep-agency-body-share")
	if err != nil {
		return usagef("dedup-eval score: %v", err)
	}
	cands, err := parseFloatCSV(*sweepCand, "sweep-candidate")
	if err != nil {
		return usagef("dedup-eval score: %v", err)
	}
	titles, err := parseFloatCSV(*sweepTitle, "sweep-title-min")
	if err != nil {
		return usagef("dedup-eval score: %v", err)
	}

	ctx, stop := signalContext()
	defer stop()

	isSweep := *sweep || len(dups) > 0 || len(agencies) > 0 || len(cands) > 0 || len(titles) > 0
	if isSweep {
		if *sweep && len(dups) == 0 && len(agencies) == 0 && len(cands) == 0 && len(titles) == 0 {
			dups = []float64{0.85, pipeline.NearDupDuplicate, 0.95}
			agencies = []float64{0.60, pipeline.NearDupAgencyBodyShare, 0.80}
		}
		rep, err := dedupeval.Sweep(ctx, store, dedupeval.SweepOptions{
			Resamples:       *resamples,
			Seed:            *seed,
			Duplicate:       dups,
			AgencyBodyShare: agencies,
			Candidate:       cands,
			TitleMin:        titles,
		})
		return e.reply(*asJSON, rep, err, func() {
			fmt.Fprint(e.stdout, rep.Table())
		})
	}

	rep, err := dedupeval.Score(ctx, store, dedupeval.ScoreOptions{
		Resamples: *resamples,
		Seed:      *seed,
	})
	return e.reply(*asJSON, rep, err, func() {
		fmt.Fprint(e.stdout, rep.Table())
	})
}

func parseFloatCSV(raw, flagName string) ([]float64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]float64, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			return nil, fmt.Errorf("--%s contains an empty value", flagName)
		}
		v, err := strconv.ParseFloat(p, 64)
		if err != nil || v <= 0 || v > 1 {
			return nil, fmt.Errorf("--%s value %q must be a float in (0, 1]", flagName, p)
		}
		out = append(out, v)
	}
	return out, nil
}
