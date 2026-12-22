package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

// rankfitParts are what `vani rankfit --part` can fit.
var rankfitParts = []string{"all", "platt", "weights"}

// errRankfitNoGain is a weight fit that ran but did not beat the hand weights
// on the held-out pairs: nothing is written.
var errRankfitNoGain = errors.New("rankfit: the fitted shares do not clearly beat the hand weights on the held-out judged pairs (too few pairs, the gain interval does not clear 0, or the scored stratum regressed); nothing written (--part platt keeps a calibration alone)")

// errRankfitPlattNoGain is a Platt calibration run where neither any slot curve
// nor any backend fallback curve cleared the held-out Brier and log-loss gate.
var errRankfitPlattNoGain = errors.New("rankfit: no slot or fallback calibration beat the uncalibrated baseline on held-out Brier score and log-loss; nothing written")

// cmdRankfit learns Score's constants from judged labels (internal/rankfit):
// per-backend Platt calibration from the eval slot labels, and the shares from
// the audit's judgments (internal/feedback), marks and impressions. Below a threshold it refuses, exits
// non-zero and writes nothing; a refusal reads "could not run", never as a
// result. --dry-run prints the counts and what would run.
func (e *env) cmdRankfit(args []string) error {
	fs := e.newFlags("rankfit")
	labels := fs.String("labels", "", "label directory (default: state dir)")
	out := fs.String("out", "", "file to write (default: <state dir>/rank/weights.json)")
	part := fs.String("part", "all", "what to fit: "+strings.Join(rankfitParts, ", "))
	seed := fs.Uint64("seed", 1, "seed for the held-out split and the pair sample")
	lambda := fs.Float64("lambda", rankfit.DefaultLambda, "L2 pull of each log-share toward the hand weights, in training items")
	holdout := fs.Int("holdout", rankfit.DefaultHoldoutPct, "percent of audit judgments held out to evaluate the fit (1-90)")
	maxPairs := fs.Int("max-pairs", rankfit.DefaultMaxPairs, "training pairs above which they are sampled")
	markWeight := fs.Float64("mark-weight", rankfit.DefaultMarkWeight, "training item weight for explicit marks (saved, applied, hidden)")
	passedWeight := fs.Float64("passed-weight", rankfit.DefaultPassedWeight, "training item weight for passed impressions (shown and left unmarked)")
	dry := fs.Bool("dry-run", false, "print the label counts and what would run; fit and write nothing")
	silverPrior := fs.Bool("silver-prior", false, "with the weight fit: pull it toward shares fitted to the would_apply auditor's answers instead of the hand weights; held out are only owner judgments made after the exemplar freeze, and the gold gate decides as before")
	spare := fs.String("spare-seniority", "", "set the seniority readings (comma list, e.g. mid,senior) at which a mismatch_seniority role_fit is not a mismatch, in the weights file, and fit nothing; \"none\" clears it")
	neutralize := fs.Bool("neutralize-spared-fit", false, "with --spare-seniority: zero the fit part weight on spared mismatch_seniority postings so remaining signals renormalize without shrinking toward UnknownPrior")
	checkShadow := fs.Bool("check-shadow", false, "with --spare-seniority: verify zero negative AUC regression on owner labels before writing")
	asJSON := e.jsonFlag(fs, "one JSON object on stdout: the counts, what ran or would, and the fit")
	if err := parse(fs, args); err != nil {
		return err
	}
	if (*neutralize || *checkShadow) && *spare == "" {
		return usagef("rankfit: --neutralize-spared-fit and --check-shadow require --spare-seniority")
	}
	if *spare != "" {
		path := *out
		if path == "" {
			path = filepath.Join(e.stateDir, "rank", "weights.json")
		}
		return e.rankfitSpareSeniority(path, *labels, *spare, *neutralize, *checkShadow, *dry, *asJSON)
	}
	if !slices.Contains(rankfitParts, *part) {
		return usagef("rankfit: --part must be one of %s", strings.Join(rankfitParts, ", "))
	}
	if *silverPrior && *part == "platt" {
		return usagef("rankfit: --silver-prior is for the weight fit")
	}
	if !(*lambda > 0) || *lambda > 1e6 {
		return usagef("rankfit: --lambda must be more than 0 and at most 1e6")
	}
	if *holdout < 1 || *holdout > 90 {
		return usagef("rankfit: --holdout must be within 1..90")
	}
	if *maxPairs < 1 || *maxPairs > rankfit.MaxPairsLimit {
		return usagef("rankfit: --max-pairs must be within 1..%d", rankfit.MaxPairsLimit)
	}
	if !(*markWeight > 0) || math.IsInf(*markWeight, 0) || *markWeight > 1e6 {
		return usagef("rankfit: --mark-weight must be more than 0 and at most 1e6")
	}
	if !(*passedWeight > 0) || math.IsInf(*passedWeight, 0) || *passedWeight > 1e6 {
		return usagef("rankfit: --passed-weight must be more than 0 and at most 1e6")
	}
	path := *out
	if path == "" {
		path = filepath.Join(e.stateDir, "rank", "weights.json")
	}

	s, err := e.openEvalStore(*labels)
	if err != nil {
		return err
	}
	lab, bad, err := s.Labels()
	if err != nil {
		return fmt.Errorf("rankfit could not run: labels unreadable: %w", err)
	}
	if bad > 0 {
		fmt.Fprintf(e.stderr, "vani: %d malformed label lines skipped\n", bad)
	}
	recs, err := e.ledgerRecords()
	if err != nil {
		return err
	}
	snap := ledger.Snapshot{Records: recs}
	me, err := marks.Read(marks.Dir(e.stateDir))
	if err != nil {
		return fmt.Errorf("rankfit could not run: read marks: %w", err)
	}

	shown, err := feedback.ReadImpressions(e.stateDir)
	if err != nil {
		return fmt.Errorf("rankfit could not run: read impressions: %w", err)
	}
	if shown.Skipped > 0 || shown.Capped > 0 {
		fmt.Fprintf(e.stderr, "vani: impressions: %d unreadable lines skipped, %d older lines past the read cap left out\n", shown.Skipped, shown.Capped)
	}

	// decide.use_domain_fit overlays the weights file's modes, as live ranking
	// (readRankWeights) reads it, and the config also names the configured
	// backends and OpenRouter model for legacy primary normalization. No config
	// is the hand default; a config that exists and cannot be read fails closed.
	readinessOpts, useDomainFit, cfgErr := e.readinessOptions()
	if cfgErr != nil {
		return fmt.Errorf("rankfit: the config cannot be read, so the fit's modes (decide.use_domain_fit) are unknown; nothing written: %w", cfgErr)
	}

	targets, tc, err := rankfit.Targets(lab, shown.Rows, me)
	if err != nil {
		return fmt.Errorf("rankfit could not run: %w", err)
	}
	sampleSet := rankfit.PlattSamples(snap.Records, lab, readinessOpts.Names)
	samples, slotSamples, missing := sampleSet.ByBackend, sampleSet.BySlot, sampleSet.Missing
	readiness := rankfit.BuildReadinessFrom(snap.Records, sampleSet, len(lab), tc.Judged(), readinessOpts)
	rep := rankfit.Report{Labels: len(lab), Targets: tc, PlattInherited: sampleSet.Inherited}
	jr := &rankfitReply{
		DryRun:              *dry,
		Part:                *part,
		Path:                path,
		SlotLabelsMissing:   missing,
		SlotLabelsInherited: sampleSet.Inherited,
		LegacyPrimary:       sampleSet.LegacyPrimary,
		PlattUsable:         map[string]int{},
		PlattSlotUsable:     map[string]map[string]int{},
		Readiness:           &readiness,
		Report:              &rep,
	}
	w := e.stdout
	if *asJSON {
		w = io.Discard // the reply carries what the text says
	}
	fmt.Fprintf(w, "slot labels: %d eval entries (%d not in the ledger)\n", rep.Labels, missing)
	if sampleSet.Inherited > 0 {
		fmt.Fprintf(w, "inherited triage readings excluded from calibration: %d\n", sampleSet.Inherited)
	}
	if sampleSet.LegacyPrimary > 0 {
		fmt.Fprintf(w, "legacy primary readings normalized (%s -> %s): %d\n", eval.LegacyOpenRouterName, eval.LegacyOpenRouterModel, sampleSet.LegacyPrimary)
	}
	fmt.Fprintf(w, "audit judgments: %d yes, %d maybe, %d no (%d skipped); marks: %d saved, %d hidden; shown and left unmarked: %d\n",
		tc.Yes, tc.Maybe, tc.No, tc.Skipped, tc.Saved, tc.Hidden, tc.Passed)
	if tc.Closed > 0 {
		fmt.Fprintf(w, "audit judgments of closed postings (dead or duplicate) left out of the fit: %d\n", tc.Closed)
	}
	if tc.Selected > 0 {
		fmt.Fprintf(w, "audit judgments from the disagreement or yes-neighbour cells left out of the fit: %d\n", tc.Selected)
	}
	if tc.Engineering > 0 {
		fmt.Fprintf(w, "audit judgments from the engineering group left out of the fit (until its weights are post-stratified): %d\n", tc.Engineering)
	}

	doPlatt, doWeights := *part != "weights", *part != "platt"
	var notRun []string
	if doPlatt {
		usable := 0
		for _, br := range readiness.Backends {
			jr.PlattUsable[br.Backend] = br.Have
			slotMap := make(map[string]int, len(br.Slots))
			for _, sl := range br.Slots {
				slotMap[sl.Slot] = sl.Have
			}
			jr.PlattSlotUsable[br.Backend] = slotMap
			usable = max(usable, br.Have)
			verdict := "would run"
			if !br.Ready {
				verdict = fmt.Sprintf("would refuse: %d of %d, deficit %d", br.Have, br.Need, br.Deficit)
			}
			fmt.Fprintf(w, "platt %s: %d judged postings (%s)\n", br.Backend, br.Have, verdict)
			for _, sl := range br.Slots {
				sverdict := "would run"
				if !sl.Ready {
					sverdict = fmt.Sprintf("would refuse: %d/%d, deficit %d", sl.Have, sl.Need, sl.Deficit)
				}
				fmt.Fprintf(w, "  slot %s: %d/%d judged postings (%s)\n", sl.Slot, sl.Have, sl.Need, sverdict)
			}
		}
		if usable < rankfit.MinPlattPostings {
			notRun = append(notRun, (&rankfit.NotRunError{Part: "platt", Have: usable, Need: rankfit.MinPlattPostings,
				What: "judged postings for at least one backend"}).Error())
		}
	}
	if doWeights {
		verdict := "would run"
		if !readiness.WeightFit.Ready {
			verdict = fmt.Sprintf("would refuse: %d of %d, deficit %d", readiness.WeightFit.Have, readiness.WeightFit.Need, readiness.WeightFit.Deficit)
		}
		fmt.Fprintf(w, "weight fit: %d usable audit judgments (%s)\n", readiness.WeightFit.Have, verdict)
		if !readiness.WeightFit.Ready {
			notRun = append(notRun, (&rankfit.NotRunError{Part: "weight fit", Have: readiness.WeightFit.Have, Need: readiness.WeightFit.Need,
				What: "usable audit judgments"}).Error())
		}
	}
	jr.WeightJudged, jr.NotRun = tc.Judged(), nonNil(notRun)
	if *dry {
		fmt.Fprintln(w, "dry run: nothing fitted or written")
		return e.reply(*asJSON, jr, nil, func() {})
	}
	if len(notRun) > 0 {
		return e.reply(*asJSON, jr, fmt.Errorf("rankfit %s; nothing written", strings.Join(notRun, "; ")), nil)
	}

	base, calBefore, err := rankfitFitBase(path, doPlatt, useDomainFit)
	if err != nil {
		return err
	}
	f := rankfit.File{V: rankfit.FileVersion, FittedAt: now().UTC(), Report: &rep}
	if doPlatt {
		rep.Platt, rep.PlattRefused = map[string]rankfit.PlattFit{}, map[string]int{}
		rep.PlattSlots, rep.PlattSlotsRefused = map[string]map[string]rankfit.PlattFit{}, map[string]map[string]int{}
		rep.PlattFallbackSlots = map[string]map[string]rankfit.PlattMetrics{}
		f.Calibration = map[string]jobinsight.Calibration{}
		f.SlotCalibration = map[string]map[string]jobinsight.Calibration{}
		plattOpt := rankfit.PlattOptions{Ridge: rankfit.DefaultPlattRidge, Seed: *seed, HoldoutPct: *holdout}
		for _, b := range slices.Sorted(maps.Keys(samples)) {
			sparseSlots := map[string]bool{}
			for _, sl := range jdtriage.AllSlots() {
				ss := slotSamples[b][sl.Name]
				if len(ss) == 0 {
					continue
				}
				sfit, err := rankfit.FitPlattWithOptions(b+" "+sl.Name, ss, plattOpt)
				var nr *rankfit.NotRunError
				switch {
				case errors.As(err, &nr):
					if rep.PlattSlotsRefused[b] == nil {
						rep.PlattSlotsRefused[b] = map[string]int{}
					}
					rep.PlattSlotsRefused[b][sl.Name] = sfit.Postings
					sparseSlots[sl.Name] = true
					continue
				case err != nil:
					return err
				}
				if rep.PlattSlots[b] == nil {
					rep.PlattSlots[b] = map[string]rankfit.PlattFit{}
				}
				rep.PlattSlots[b][sl.Name] = sfit
				if !sfit.Beats() {
					sparseSlots[sl.Name] = true
					fmt.Fprintf(w, "platt %s/%s: refused (%s)\n", b, sl.Name, sfit.NoGainReason())
					continue
				}
				if f.SlotCalibration[b] == nil {
					f.SlotCalibration[b] = map[string]jobinsight.Calibration{}
				}
				f.SlotCalibration[b][sl.Name] = sfit.Calibration
				printPlattFit(w, b+"/"+sl.Name, sfit)
			}

			fbOpt := plattOpt
			fbOpt.SparseSlots = sparseSlots
			fit, slotMetrics, err := rankfit.FitPlattFallback(b, samples[b], fbOpt)
			var nr *rankfit.NotRunError
			switch {
			case errors.As(err, &nr):
				rep.PlattRefused[b] = fit.N
				continue
			case err != nil:
				return err
			}
			rep.Platt[b] = fit
			if len(slotMetrics) > 0 {
				rep.PlattFallbackSlots[b] = slotMetrics
			}
			if !fit.Beats() {
				fmt.Fprintf(w, "platt %s (fallback): refused (%s)\n", b, fit.NoGainReason())
				continue
			}
			f.Calibration[b] = fit.Calibration
			printPlattFit(w, b, fit)
		}
		if len(f.Calibration) == 0 {
			f.Calibration = nil
		}
		if len(f.SlotCalibration) == 0 {
			f.SlotCalibration = nil
		}
		if len(rep.Platt) == 0 {
			rep.Platt = nil
		}
		if len(rep.PlattSlots) == 0 {
			rep.PlattSlots = nil
		}
		if len(rep.PlattFallbackSlots) == 0 {
			rep.PlattFallbackSlots = nil
		}
		if len(rep.PlattRefused) == 0 {
			rep.PlattRefused = nil
		}
		if len(rep.PlattSlotsRefused) == 0 {
			rep.PlattSlotsRefused = nil
		}
		if !f.HasCalibration() {
			if !doWeights {
				return e.reply(*asJSON, jr, errRankfitPlattNoGain, nil)
			}
			// The weight fit has its own gate: a calibration that failed its
			// held-out gate is left out, not a reason to skip the shares.
			fmt.Fprintln(w, "platt: no slot or fallback calibration beat the uncalibrated baseline; fitting the weights without one")
		}
		base = f.Apply(base)
	}
	if doWeights {
		rules := e.dropRules()
		opt := rankfit.Options{
			Lambda:       *lambda,
			Seed:         *seed,
			HoldoutPct:   *holdout,
			MaxPairs:     *maxPairs,
			PoolCounts:   rankfitPoolCounts(snap.Records, rules),
			MarkWeight:   *markWeight,
			PassedWeight: *passedWeight,
		}
		if *silverPrior {
			sp, err := e.rankfitSilverPrior(snap, me, lab, base, *lambda, w)
			if sp != nil {
				jr.SilverPrior = sp
			}
			if err != nil {
				return e.reply(*asJSON, jr, err, nil)
			}
			opt.TrainOnly = sp.TrainOnly
			fmt.Fprintln(w, "gold-only fit on the same split, for comparison:")
			gold, _, err := e.rankfitWeights(snap, me, targets, base, rules, opt, w)
			if err != nil {
				return err
			}
			sp.GoldOnly = &gold
			opt.Prior = &sp.Prior.Shares
			fmt.Fprintln(w, "fit pulled toward the silver prior (this one is gated and written):")
		}
		res, renamed, err := e.rankfitWeights(snap, me, targets, base, rules, opt, w)
		if err != nil {
			return err
		}
		jr.Renamed = renamed
		rep.Weights = &res
		if !res.Beats() {
			fmt.Fprintf(w, "no gain: %s\n", res.NoGainReason())
			return e.reply(*asJSON, jr, errRankfitNoGain, nil)
		}
		f.Shares = &res.Shares
	}
	if err := rankfit.Update(context.Background(), path, func(cur *rankfit.File, exists bool) error {
		merged, err := mergeRankfitPart(*cur, exists, f, doPlatt, doWeights, calBefore)
		*cur = merged
		return err
	}); err != nil {
		return err
	}
	fmt.Fprintf(w, "wrote %s\nto rank by it, set rank_weights_file to that path in the config\n", path)
	jr.Written = true
	return e.reply(*asJSON, jr, nil, func() {})
}

func printPlattFit(w io.Writer, label string, fit rankfit.PlattFit) {
	if c := fit.Calibration; c.UsesP {
		fmt.Fprintf(w, "platt %s: %d readings, %d right; conf = sigmoid(%.4f*logit(p) + %.4f); held-out Brier %.4f vs %.4f, log-loss %.4f vs %.4f\n",
			label, fit.N, fit.Correct, c.A, c.B, fit.HeldOut.HeldOutBrier, fit.HeldOut.BaselineBrier, fit.HeldOut.HeldOutLogLoss, fit.HeldOut.BaselineLogLoss)
	} else {
		fmt.Fprintf(w, "platt %s: %d readings, %d right; no p, so conf = sigmoid(%.4f) = %.4f; held-out Brier %.4f vs %.4f, log-loss %.4f vs %.4f\n",
			label, fit.N, fit.Correct, c.B, 1/(1+math.Exp(-c.B)), fit.HeldOut.HeldOutBrier, fit.HeldOut.BaselineBrier, fit.HeldOut.HeldOutLogLoss, fit.HeldOut.BaselineLogLoss)
	}
}

// calSnapshot records the calibrations and fit-mode flags from a weights file
// so a weight fit can verify none changed on disk before write.
type calSnapshot struct {
	fallback     map[string]jobinsight.Calibration
	slots        map[string]map[string]jobinsight.Calibration
	spare        []string
	neutralize   bool
	useDomainFit bool
}

func equalSlotCalibration(a, b map[string]map[string]jobinsight.Calibration) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || !maps.Equal(va, vb) {
			return false
		}
	}
	return true
}

func (s calSnapshot) matchesCalibration(f rankfit.File) bool {
	return maps.Equal(f.Calibration, s.fallback) && equalSlotCalibration(f.SlotCalibration, s.slots)
}

func (s calSnapshot) matchesModes(f rankfit.File) bool {
	return slices.Equal(f.SpareSeniorityMismatch, s.spare) &&
		f.NeutralizeSparedFit == s.neutralize &&
		f.UseDomainFit == s.useDomainFit
}

// rankfitFitBase is the weights a fit is evaluated under, and the calibration
// and fit-mode flags the file held when it was read. Both full and weights-only
// fits inherit the file's active fit modes (SpareSeniorityMismatch,
// NeutralizeSparedFit, UseDomainFit) plus config Decide.UseDomainFit so the
// offline fit matches live ranking. A fit that refits the calibration starts
// from hand calibration and applies its own once fitted; a weights-only fit
// keeps the file's calibration. A file at path that cannot be read is refused,
// and the snapshot seen goes to mergeRankfitPart to check under lock.
func rankfitFitBase(path string, doPlatt, useDomainFit bool) (jobinsight.Weights, calSnapshot, error) {
	base := jobinsight.DefaultWeights()
	if useDomainFit {
		base.UseDomainFit = true
	}
	cur, err := rankfit.Load(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return base, calSnapshot{}, nil
	case err != nil:
		return base, calSnapshot{}, fmt.Errorf("rankfit: %s exists and cannot be read, so it is left as it is: %w", path, err)
	}
	snap := calSnapshot{
		spare:        slices.Clone(cur.SpareSeniorityMismatch),
		neutralize:   cur.NeutralizeSparedFit,
		useDomainFit: cur.UseDomainFit,
	}
	overlay := rankfit.File{
		SpareSeniorityMismatch: cur.SpareSeniorityMismatch,
		NeutralizeSparedFit:    cur.NeutralizeSparedFit,
		UseDomainFit:           cur.UseDomainFit,
	}
	if !doPlatt {
		snap.fallback, snap.slots = cur.Calibration, cur.SlotCalibration
		overlay.Calibration, overlay.SlotCalibration = cur.Calibration, cur.SlotCalibration
	}
	return overlay.Apply(base), snap, nil
}

// mergeRankfitPart lays the part a fit just ran (fitted) over the weights file
// already on disk (cur, when exists): the run's own calibration and shares
// replace the old ones, and the part it did not run, the spared seniority and
// every other field stay as they were. The report keeps the old Platt
// provenance for a weights-only run. A platt-only run drops the old held-out
// result for the shares (Report.Weights): it was measured under the calibration
// this run replaced, so the kept shares read as unchecked until a weight fit
// checks them again. FittedAt is the last fit of any part. With no file there
// is nothing to keep and the result is the fit alone. A platt-only run that
// fitted no backend is refused rather than refreshing the file's date over
// unchanged numbers. A weights-only run was evaluated under calBefore, the
// calibration read before it ran (rankfitFitBase); if the file's calibration is
// no longer that, the run is refused and nothing is written.
func mergeRankfitPart(cur rankfit.File, exists bool, fitted rankfit.File, doPlatt, doWeights bool, calBefore calSnapshot) (rankfit.File, error) {
	if !doPlatt && !calBefore.matchesCalibration(cur) {
		return cur, errors.New("rankfit: the weights file's calibration changed while the fit ran, so the fit was evaluated under another one; nothing written")
	}
	if doWeights && !calBefore.matchesModes(cur) {
		return cur, errors.New("rankfit: the weights file's fit modes changed while the fit ran, so the fit was evaluated under another mode; nothing written")
	}
	if !exists {
		return fitted, nil
	}
	if doPlatt && !doWeights && !fitted.HasCalibration() {
		return cur, errors.New("rankfit: no backend could be calibrated; nothing written")
	}
	out := cur
	out.V, out.FittedAt = fitted.V, fitted.FittedAt
	if doPlatt && fitted.HasCalibration() {
		out.Calibration = fitted.Calibration
		out.SlotCalibration = fitted.SlotCalibration
	}
	if doWeights {
		out.Shares = fitted.Shares
	}
	rep := rankfit.Report{}
	if fitted.Report != nil {
		rep = *fitted.Report
	}
	if old := cur.Report; old != nil {
		if !doPlatt {
			rep.PlattInherited = old.PlattInherited
			rep.Platt, rep.PlattRefused = old.Platt, old.PlattRefused
			rep.PlattSlots, rep.PlattSlotsRefused = old.PlattSlots, old.PlattSlotsRefused
			rep.PlattFallbackSlots = old.PlattFallbackSlots
		}
	}
	out.Report = &rep
	return out, nil
}

// rankfitSpareSeniority sets the weights file's spared seniority levels
// (`vani rankfit --spare-seniority`): read the file at path if there is one
// (a file that cannot be read is an error, never overwritten), set the list,
// keep everything else, write it back validated. "none" clears the list; a
// file left with nothing in it is refused rather than written empty.
func (e *env) rankfitSpareSeniority(path, labelsDir, list string, neutralize, checkShadow, dry, asJSON bool) error {
	var levels []string
	if strings.TrimSpace(list) != "none" {
		for _, v := range strings.Split(list, ",") {
			if v = strings.TrimSpace(v); v != "" {
				levels = append(levels, v)
			}
		}
		if len(levels) == 0 {
			return usagef("rankfit: --spare-seniority wants a comma list of seniority readings, or none")
		}
	} else if neutralize {
		return usagef("rankfit: --neutralize-spared-fit cannot be used with --spare-seniority none")
	}
	var shadowChecked bool
	var shadowNoRegression bool
	var shadowRegressed []eval.LabelMode
	if checkShadow {
		s, err := e.openEvalStore(labelsDir)
		if err != nil {
			return err
		}
		done, _, err := s.Labels()
		if err != nil {
			return fmt.Errorf("rankfit --check-shadow: labels unreadable: %w", err)
		}
		sampled, _ := eval.WithoutSelectedOnReading(done)
		recs, err := e.ledgerRecords()
		if err != nil {
			return fmt.Errorf("rankfit --check-shadow: ledger unreadable: %w", err)
		}
		setup, err := e.newShadowSetup(ledger.Snapshot{Records: recs})
		if err != nil {
			return fmt.Errorf("rankfit --check-shadow: %w", err)
		}
		baseRel := setup.scores(setup.base, resultRelevance)
		w := setup.base
		w.SpareSeniorityMismatch = slices.Clone(levels)
		w.NeutralizeSparedFit = neutralize
		sv := compareArms("candidate", setup.recs, sampled, setup.eng, baseRel, setup.scores(w, resultRelevance))
		shadowChecked = true
		shadowNoRegression, shadowRegressed = checkShadowRegression(sv.AUC)
		if !shadowNoRegression {
			modes := make([]string, len(shadowRegressed))
			for i, m := range shadowRegressed {
				modes[i] = string(m)
			}
			return fmt.Errorf("rankfit --check-shadow: refused promotion due to negative AUC regression in %s; nothing written", strings.Join(modes, ", "))
		}
	}
	setLevels := func(cur *rankfit.File, exists bool) error {
		if !exists {
			*cur = rankfit.File{V: rankfit.FileVersion, FittedAt: now().UTC()}
		}
		cur.SpareSeniorityMismatch = levels
		cur.NeutralizeSparedFit = neutralize
		if err := cur.Validate(); err != nil {
			return usagef("%v", err)
		}
		return nil
	}
	reply := struct {
		Path               string   `json:"path"`
		Spared             []string `json:"spared"`
		NeutralizeFit      bool     `json:"neutralize_spared_fit,omitempty"`
		ShadowChecked      bool     `json:"shadow_checked,omitempty"`
		ShadowNoRegression bool     `json:"shadow_no_regression,omitempty"`
		DryRun             bool     `json:"dry_run"`
		Written            bool     `json:"written"`
	}{Path: path, Spared: nonNil(levels), NeutralizeFit: neutralize, ShadowChecked: shadowChecked, ShadowNoRegression: shadowNoRegression, DryRun: dry}
	if dry {
		// A dry run checks the same file the same way, under no lock and with no write.
		f, err := rankfit.Load(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			err = setLevels(&f, false)
		case err != nil:
			err = fmt.Errorf("rankfit: %s exists and cannot be read, so it is left as it is: %w", path, err)
		default:
			err = setLevels(&f, true)
		}
		if err != nil {
			return err
		}
	} else {
		if err := rankfit.Update(context.Background(), path, setLevels); err != nil {
			return err
		}
		reply.Written = true
	}
	return e.reply(asJSON, reply, nil, func() {
		switch {
		case dry:
			fmt.Fprintf(e.stdout, "dry run: would set spared seniority to %v (neutralize_spared_fit=%v) in %s\n", nonNil(levels), neutralize, path)
		case len(levels) == 0:
			fmt.Fprintf(e.stdout, "cleared spared seniority in %s\n", path)
		default:
			fmt.Fprintf(e.stdout, "spared seniority %v (neutralize_spared_fit=%v) written to %s\nto rank by it, set rank_weights_file to that path in the config\n", levels, neutralize, path)
		}
	})
}

// rankfitReply is `vani rankfit --json`: the label counts, each part that would
// run or was refused, and the fit as the weights file records it. A refusal
// or a fit that does not beat the hand weights carries the failure, and
// nothing is written. Report.Targets has the weights file's field names.
type rankfitReply struct {
	DryRun bool   `json:"dry_run"`
	Part   string `json:"part"`
	Path   string `json:"path"`
	// SlotLabelsMissing counts eval entries with no ledger record.
	SlotLabelsMissing int `json:"slot_labels_missing"`
	// SlotLabelsInherited counts eval entries excluded because their triage reading was inherited.
	SlotLabelsInherited int `json:"slot_labels_inherited,omitempty"`
	// LegacyPrimary counts answered triage readings normalized from eval.LegacyOpenRouterName.
	LegacyPrimary int `json:"legacy_primary,omitempty"`
	// PlattUsable is each backend's judged postings, when platt is fitted.
	PlattUsable map[string]int `json:"platt_usable"`
	// PlattSlotUsable is each backend's per-slot judged postings, when platt is fitted.
	PlattSlotUsable map[string]map[string]int `json:"platt_slot_usable,omitempty"`
	WeightJudged    int                       `json:"weight_judged"`
	// Readiness is the shared per-backend, per-slot, and weight-fit readiness summary.
	Readiness *rankfit.Readiness `json:"readiness,omitempty"`
	// Renamed counts audit labels whose legacy drop-class source was
	// canonicalized to their posting's current audit cell.
	Renamed int             `json:"renamed,omitempty"`
	NotRun  []string        `json:"not_run"`
	Report  *rankfit.Report `json:"report"`
	Written bool            `json:"written"`
	// SilverPrior is the prior and the gold-only comparison, with --silver-prior.
	SilverPrior *silverPriorFit `json:"silver_prior,omitempty"`
	failure
}

// rankfitItems builds each target's Score parts, the one way the fit and the
// relevance report's part AUC both read them: as feedback recorded them when
// the posting was judged or shown, else scored now under base. recorded counts
// the first kind; absent counts targets with no ledger record (left out);
// renamed counts sampled audit labels whose legacy drop-class source matched
// eval.LegacyDropCell for a currently dropped ledger record and was resolved
// to its current eval.AuditCell.
func (e *env) rankfitItems(snap ledger.Snapshot, me map[posting.Key]marks.Entry, targets map[posting.Key]rankfit.Target,
	base jobinsight.Weights, rules []eval.DropRule) (items []rankfit.Item, recorded, absent, renamed int, err error) {
	var in *insight
	byKey := make(map[posting.Key]ledger.Record, len(snap.Records))
	for _, r := range snap.Records {
		byKey[r.Key] = r
	}
	pools := rankfitPoolCounts(snap.Records, rules)
	for _, k := range slices.Sorted(maps.Keys(targets)) {
		t := targets[k]
		r, ok := byKey[k]
		if rankfit.Sampled(t.Source) {
			if ok {
				if cell, matched := eval.ResolveAuditCell(t.Source, eval.CanonicalDropCell(r, rules), eval.LegacyDropCell(r, rules)); matched {
					t.Cell = cell
					renamed++
				}
			}
			if t.Cell == "" && pools != nil && pools[rankfit.CellOf(t.Source)] == 0 {
				if ok && jobview.KeptStatus(r.Status) && pools[eval.CellKept] > 0 {
					t.Cell = eval.CellKept
					renamed++
				} else if !ok {
					if cell, matched := staticLegacyDropCell(t.Source, pools); matched {
						t.Cell = cell
						renamed++
					}
				}
			}
		}
		if t.Scores != nil {
			it, err := rankfit.ItemFromScores(string(k), *t.Scores, base, t)
			if err != nil {
				return nil, 0, 0, 0, err
			}
			items, recorded = append(items, it), recorded+1
			continue
		}
		if !ok {
			absent++
			continue
		}
		if in == nil {
			if in, err = e.newInsight(jobinsight.DefaultScoreHalfLifeDays, snap, me); err != nil {
				return nil, 0, 0, 0, err
			}
		}
		it, err := rankfit.ItemFrom(string(k), jobinsight.ScoreWith(jobinsight.InputsFor(r, in.rc), base), t)
		if err != nil {
			return nil, 0, 0, 0, err
		}
		items = append(items, it)
	}
	return items, recorded, absent, renamed, nil
}

// rankfitWeights builds each labelled posting's Score parts: as feedback
// recorded them when it was judged or shown, which is what the owner saw;
// else scored now under base, as `vani jobs` would rank it (the same insight).
// It fits the shares and prints the comparison with the hand weights.
func (e *env) rankfitWeights(snap ledger.Snapshot, me map[posting.Key]marks.Entry, targets map[posting.Key]rankfit.Target,
	base jobinsight.Weights, rules []eval.DropRule, opt rankfit.Options, w io.Writer) (rankfit.FitResult, int, error) {
	items, recorded, absent, renamed, err := e.rankfitItems(snap, me, targets, base, rules)
	if err != nil {
		return rankfit.FitResult{}, 0, err
	}
	fmt.Fprintf(w, "weight fit: %d labelled postings with the scores recorded when judged or shown, %d scored now, %d not in the ledger and left out\n",
		recorded, len(items)-recorded, absent)
	if renamed > 0 {
		fmt.Fprintf(w, "weight fit: %d audit labels canonicalized from renamed drop classes\n", renamed)
	}
	res, err := rankfit.Fit(items, base, opt)
	if err != nil {
		return res, renamed, fmt.Errorf("rankfit %w; nothing written", err)
	}
	fmt.Fprintf(w, "weight fit: %d training items (n_eff %.1f), %d of %d pairs used; %d held-out items (n_eff %.1f), %d pairs\n",
		res.TrainItems, res.TrainNEff, res.TrainPairs, res.TrainPairsTotal, res.HeldOutItems, res.HeldOutNEff, res.HeldOutPairs)
	if res.ZeroPoolSkipped > 0 {
		fmt.Fprintf(w, "weight fit: %d sampled items in zero-pool strata excluded from weighting\n", res.ZeroPoolSkipped)
	}
	fmt.Fprintf(w, "held-out pairwise accuracy: fitted %.4f, hand %.4f (pairs weighted by post-stratified stratum weights); n = %d held-out pairs\n",
		res.FitAccuracy, res.HandAccuracy, res.HeldOutPairs)
	fmt.Fprintf(w, "gain interval (95%%, %d item resamples): [%+.4f, %+.4f]; a gain needs n >= %d and the lower end above 0\n",
		res.Resamples, res.GainLo, res.GainHi, rankfit.MinHeldOutPairs)
	for _, s := range res.Strata {
		if s.Items > 0 {
			fmt.Fprintf(w, "  stratum %-12s %6d pairs (%d items): fitted %.4f, hand %.4f, gain 95%% CI [%+.4f, %+.4f]\n",
				s.Stratum, s.Pairs, s.Items, s.FitAccuracy, s.HandAccuracy, s.GainLo, s.GainHi)
		} else {
			fmt.Fprintf(w, "  stratum %-12s %6d pairs: fitted %.4f, hand %.4f\n", s.Stratum, s.Pairs, s.FitAccuracy, s.HandAccuracy)
		}
	}
	if res.Stratified {
		if res.ScoredPairs > 0 {
			fmt.Fprintf(w, "scored-stratum pairs: %d (a gain needs %d); scored-stratum gain interval (95%%, %d item resamples): [%+.4f, %+.4f] (needs >= 0)\n",
				res.ScoredPairs, rankfit.MinScoredStratumPairs, res.Resamples, res.ScoredGainLo, res.ScoredGainHi)
		} else {
			fmt.Fprintf(w, "scored-stratum pairs: %d (a gain needs %d)\n", res.ScoredPairs, rankfit.MinScoredStratumPairs)
		}
	}
	hand, fit := res.Hand.Array(), res.Shares.Array()
	for i, n := range rankfit.PartNames {
		fmt.Fprintf(w, "  %-9s hand %.4f  fitted %.4f\n", n, hand[i], fit[i])
	}
	fmt.Fprintf(w, "diagnostic exponents with gate and freshness free: gate %.3f, fresh %.3f (1 is what Score uses)\n", res.GateExp, res.FreshExp)
	if !res.Converged {
		fmt.Fprintf(w, "warning: the optimizer stopped at its iteration cap (%d)\n", res.Iterations)
	}
	if !res.DiagConverged {
		fmt.Fprintln(w, "warning: the diagnostic fit did not converge; ignore its exponents")
	}
	return res, renamed, nil
}

// rankfitPoolCounts counts the current ledger pool per audit cell using
// eval.AuditCell, matching droprecall's cell model: kept postings group under
// eval.CellKept and each dropped posting counts in its drop class cell.
// Closed and untriaged postings are excluded. Returns nil when the ledger
// holds no kept or dropped postings.
func rankfitPoolCounts(recs []ledger.Record, rules []eval.DropRule) map[string]int {
	counts := map[string]int{}
	seen := make(map[posting.Key]bool, len(recs))
	for _, r := range recs {
		if r.Key == "" || seen[r.Key] {
			continue
		}
		seen[r.Key] = true
		switch {
		case jobview.KeptStatus(r.Status):
			counts[eval.AuditCell(eval.AuditCandidate{Key: r.Key})]++
		case r.Status == posting.Dropped:
			c, _ := closedOrDropped(r, rules)
			counts[eval.AuditCell(c)]++
		}
	}
	if len(counts) == 0 {
		return nil
	}
	return counts
}

// staticLegacyDropCell maps a legacy dropped:* audit source whose posting has
// left the ledger and whose legacy cell has zero current pool to a canonical
// exclusion cell present in pools (preferring dropped:exclude:other, else the
// largest active dropped:exclude:* cell with deterministic lexicographic
// tie-breaking).
func staticLegacyDropCell(source string, pools map[string]int) (string, bool) {
	if !strings.HasPrefix(source, eval.DroppedPrefix) || strings.HasPrefix(source, eval.DroppedPrefix+"exclude:") {
		return "", false
	}
	const fallbackOther = eval.DroppedPrefix + "exclude:other"
	if pools[fallbackOther] > 0 {
		return fallbackOther, true
	}
	bestCell := ""
	bestCount := 0
	for _, cell := range slices.Sorted(maps.Keys(pools)) {
		if !strings.HasPrefix(cell, eval.DroppedPrefix+"exclude:") {
			continue
		}
		if c := pools[cell]; c > bestCount {
			bestCell, bestCount = cell, c
		}
	}
	if bestCell != "" {
		return bestCell, true
	}
	return "", false
}
