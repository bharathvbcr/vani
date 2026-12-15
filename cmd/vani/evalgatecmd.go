package main

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

func (e *env) evalGateSnapshotPath() string {
	return filepath.Join(e.stateDir, "eval", "gate", "snapshot.json")
}

func (e *env) evalGateBaselinePath() string {
	return filepath.Join(e.stateDir, "eval", "gate", "baseline.json")
}

type evalSnapshotReply struct {
	Path       string `json:"path"`
	Rows       int    `json:"rows"`
	Judged     int    `json:"judged"`
	Skipped    int    `json:"skipped"`
	NotInState int    `json:"not_in_ledger,omitempty"`
	failure
}

// cmdExportEvalSnapshot is `vani export eval-snapshot [--out PATH] [--labels DIR] [--json]`.
// It writes a strictly scrubbed numeric/enum feature snapshot of owner
// judgments, marks, and passed impressions into the local Vani state directory,
// refusing any target path inside a Git repository tree.
func (e *env) cmdExportEvalSnapshot(args []string) error {
	fsFlags := e.newFlags("export eval-snapshot")
	out := fsFlags.String("out", "", "output snapshot file (default: <state dir>/eval/gate/snapshot.json; must be outside any Git repo)")
	labelsDir := fsFlags.String("labels", "", "label directory (default: state dir)")
	asJSON := e.jsonFlag(fsFlags, `{"path","rows","judged","skipped"} on stdout`)
	if err := parse(fsFlags, args); err != nil {
		return err
	}
	path := *out
	if path == "" {
		path = e.evalGateSnapshotPath()
	}
	if err := eval.RefuseInsideGitRepo(path); err != nil {
		return fmt.Errorf("export eval-snapshot: %w", err)
	}

	s, err := e.openEvalStore(*labelsDir)
	if err != nil {
		return err
	}
	lab, bad, err := s.Labels()
	if err != nil {
		return fmt.Errorf("export eval-snapshot: labels unreadable: %w", err)
	}
	if bad > 0 {
		fmt.Fprintf(e.stderr, "vani: %d malformed label lines skipped\n", bad)
	}
	recs, err := e.ledgerRecords()
	if err != nil {
		return err
	}
	me, err := marks.Read(marks.Dir(e.stateDir))
	if err != nil {
		return fmt.Errorf("export eval-snapshot: read marks: %w", err)
	}
	shown, err := feedback.ReadImpressions(e.stateDir)
	if err != nil {
		return fmt.Errorf("export eval-snapshot: read impressions: %w", err)
	}

	cfg, cfgErr := e.loadConfig()
	mk := make(map[posting.Key]marks.Mark, len(me))
	for k, entry := range me {
		mk[k] = entry.Mark
	}
	built := newRankContext(cfg, e.stateDir, recs, mk, rankContextOpts{
		Now:             now(),
		ConfigErr:       cfgErr,
		IncludeSemantic: true,
	})

	byKey := make(map[posting.Key]ledger.Record, len(recs))
	for _, r := range recs {
		byKey[r.Key] = r
	}
	passable := make(map[posting.Key]bool)
	for _, im := range shown.Rows {
		if im.Surface != feedback.SurfaceAudit {
			passable[im.Key] = true
		}
	}

	// Collect all keys that have a would_apply label, a mark, or a passed impression.
	keySet := make(map[posting.Key]bool)
	for k, entry := range lab {
		if _, ok := entry.Labels[eval.WouldApply]; ok {
			keySet[k] = true
		}
	}
	for k, entry := range me {
		if entry.Mark == marks.Saved || entry.Mark == marks.Applied || entry.Mark == marks.Hidden {
			keySet[k] = true
		}
	}
	for k := range passable {
		keySet[k] = true
	}

	sources := make([]eval.GateSnapshotSource, 0, len(keySet))
	notInLedger := 0
	judged := 0
	skipped := 0
	for _, k := range slices.Sorted(maps.Keys(keySet)) {
		r, ok := byKey[k]
		if !ok {
			notInLedger++
			continue
		}
		entry := lab[k]
		wa := entry.Labels[eval.WouldApply]
		switch wa {
		case "yes", "maybe", "no":
			judged++
		case eval.Skip:
			skipped++
		}
		var markStr string
		switch me[k].Mark {
		case marks.Saved:
			markStr = "saved"
		case marks.Applied:
			markStr = "applied"
		case marks.Hidden:
			markStr = "hidden"
		}
		sources = append(sources, eval.GateSnapshotSource{
			Key:        k,
			WouldApply: wa,
			Source:     entry.Source,
			PSelect:    entry.PSelect,
			Mark:       markStr,
			Passed:     passable[k] && markStr == "" && wa == "",
			Inputs:     jobinsight.InputsFor(r, built.rc),
		})
	}

	snap, err := eval.BuildGateSnapshot(sources, now().UTC())
	if err != nil {
		return fmt.Errorf("export eval-snapshot: %w", err)
	}
	if err := eval.WriteGateSnapshot(path, snap); err != nil {
		return fmt.Errorf("export eval-snapshot: %w", err)
	}

	rep := evalSnapshotReply{
		Path:       path,
		Rows:       len(snap.Rows),
		Judged:     judged,
		Skipped:    skipped,
		NotInState: notInLedger,
	}
	return e.reply(*asJSON, rep, nil, func() {
		fmt.Fprintf(e.stdout, "exported %d scrubbed posting(s) (%d judged, %d skipped) to %s\n",
			rep.Rows, rep.Judged, rep.Skipped, rep.Path)
	})
}

type evalGateReply struct {
	SnapshotPath string              `json:"snapshot_path"`
	BaselinePath string              `json:"baseline_path"`
	Report       *rankfit.GateReport `json:"report,omitempty"`
	Written      bool                `json:"baseline_written,omitempty"`
	failure
}

// cmdEvalGate is `vani eval gate`: loads the local scrubbed owner snapshot and
// pinned local baseline, replays Targets -> Fit -> File.Apply -> BuildRelevance,
// emits Markdown or JSON Precision@5/10/20 and per-backend Brier diff reports,
// and exits non-zero on regression or when no snapshot/baseline exists.
func (e *env) cmdEvalGate(args []string) error {
	fsFlags := e.newFlags("eval gate")
	snapshotPath := fsFlags.String("snapshot", "", "local scrubbed snapshot file (default: <state dir>/eval/gate/snapshot.json)")
	baselinePath := fsFlags.String("baseline", "", "local pinned baseline report (default: <state dir>/eval/gate/baseline.json)")
	weightsPath := fsFlags.String("weights", "", "candidate rank weights file (rankfit JSON) to evaluate instead of default/fitted weights")
	writeBaseline := fsFlags.Bool("write-baseline", false, "write the current candidate report as the local baseline (must be outside any Git repo)")
	runFit := fsFlags.Bool("fit", true, "run rankfit.Fit during replay when enough judged rows are present")
	maxPDrop := fsFlags.Float64("max-p-drop", rankfit.DefaultGateMaxPrecisionDrop, "maximum allowed Precision@K drop relative to baseline")
	maxBrierRise := fsFlags.Float64("max-brier-rise", rankfit.DefaultGateMaxBrierRise, "maximum allowed backend Brier score rise relative to baseline")
	seed := fsFlags.Uint64("seed", 1, "deterministic seed for rankfit replay")
	outMD := fsFlags.String("out-md", "", "optional path to write Markdown report (must be outside any Git repo)")
	outJSON := fsFlags.String("out-json", "", "optional path to write JSON report (must be outside any Git repo)")
	asJSON := e.jsonFlag(fsFlags, `{"snapshot_path","baseline_path","report","baseline_written"?} on stdout`)
	if err := parse(fsFlags, args); err != nil {
		return err
	}
	if math.IsNaN(*maxPDrop) || math.IsInf(*maxPDrop, 0) || *maxPDrop < 0 || *maxPDrop > 1 {
		return usagef("eval gate: --max-p-drop must be within 0..1")
	}
	if math.IsNaN(*maxBrierRise) || math.IsInf(*maxBrierRise, 0) || *maxBrierRise < 0 || *maxBrierRise > 1 {
		return usagef("eval gate: --max-brier-rise must be within 0..1")
	}
	if *seed == 0 {
		return usagef("eval gate: --seed must be positive")
	}

	sPath := *snapshotPath
	if sPath == "" {
		sPath = e.evalGateSnapshotPath()
	}
	bPath := *baselinePath
	if bPath == "" {
		bPath = e.evalGateBaselinePath()
	}

	if *outMD != "" {
		if err := eval.RefuseInsideGitRepo(*outMD); err != nil {
			return fmt.Errorf("eval gate --out-md: %w", err)
		}
	}
	if *outJSON != "" {
		if err := eval.RefuseInsideGitRepo(*outJSON); err != nil {
			return fmt.Errorf("eval gate --out-json: %w", err)
		}
	}
	if *writeBaseline {
		if err := eval.RefuseInsideGitRepo(bPath); err != nil {
			return fmt.Errorf("eval gate --write-baseline: %w", err)
		}
	}

	snap, err := eval.ReadGateSnapshot(sPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			msg := fmt.Errorf("eval gate could not run: no local snapshot at %s (run `vani export eval-snapshot` first)", sPath)
			return e.reply(*asJSON, &evalGateReply{SnapshotPath: sPath, BaselinePath: bPath}, msg, nil)
		}
		return e.reply(*asJSON, &evalGateReply{SnapshotPath: sPath, BaselinePath: bPath}, fmt.Errorf("eval gate could not run: %w", err), nil)
	}

	var baseline *rankfit.GateReport
	if !*writeBaseline {
		b, berr := rankfit.ReadGateBaseline(bPath)
		if berr != nil {
			if errors.Is(berr, fs.ErrNotExist) {
				msg := fmt.Errorf("eval gate could not run: no local baseline at %s (run `vani eval gate --write-baseline` to pin one)", bPath)
				return e.reply(*asJSON, &evalGateReply{SnapshotPath: sPath, BaselinePath: bPath}, msg, nil)
			}
			return e.reply(*asJSON, &evalGateReply{SnapshotPath: sPath, BaselinePath: bPath}, fmt.Errorf("eval gate could not run: %w", berr), nil)
		}
		baseline = &b
	}

	var candFile *rankfit.File
	if *weightsPath != "" {
		f, lerr := rankfit.Load(*weightsPath)
		if lerr != nil {
			return e.reply(*asJSON, &evalGateReply{SnapshotPath: sPath, BaselinePath: bPath}, fmt.Errorf("eval gate: load --weights: %w", lerr), nil)
		}
		candFile = &f
	}

	useDomainFit := false
	if cfg, cerr := e.loadConfig(); cerr == nil {
		useDomainFit = cfg.Decide.UseDomainFit
	}

	rep, err := rankfit.RunGate(snap, baseline, rankfit.GateOptions{
		Seed:             *seed,
		MaxPrecisionDrop: *maxPDrop,
		MaxBrierRise:     *maxBrierRise,
		CandidateFile:    candFile,
		RunFit:           *runFit,
		UseDomainFit:     useDomainFit,
		Now:              now().UTC(),
	})
	if err != nil {
		return e.reply(*asJSON, &evalGateReply{SnapshotPath: sPath, BaselinePath: bPath}, fmt.Errorf("eval gate: %w", err), nil)
	}

	written := false
	if *writeBaseline {
		if err := rankfit.WriteGateBaseline(bPath, rep); err != nil {
			return e.reply(*asJSON, &evalGateReply{SnapshotPath: sPath, BaselinePath: bPath, Report: &rep}, fmt.Errorf("eval gate: write baseline: %w", err), nil)
		}
		written = true
	}

	md := rep.Markdown()
	if *outMD != "" {
		if err := os.MkdirAll(filepath.Dir(*outMD), 0o700); err != nil {
			return fmt.Errorf("eval gate --out-md: %w", err)
		}
		if err := atomicfile.Write(*outMD, []byte(md)); err != nil {
			return fmt.Errorf("eval gate --out-md: %w", err)
		}
	}
	if *outJSON != "" {
		raw, err := rep.JSON()
		if err != nil {
			return fmt.Errorf("eval gate --out-json: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(*outJSON), 0o700); err != nil {
			return fmt.Errorf("eval gate --out-json: %w", err)
		}
		if err := atomicfile.Write(*outJSON, raw); err != nil {
			return fmt.Errorf("eval gate --out-json: %w", err)
		}
	}

	var gateErr error
	if !rep.Passed {
		gateErr = fmt.Errorf("eval gate failed: %d regression(s) exceeded configured thresholds", len(rep.Regressions))
	}

	reply := &evalGateReply{
		SnapshotPath: sPath,
		BaselinePath: bPath,
		Report:       &rep,
		Written:      written,
	}
	if *asJSON {
		return e.reply(true, reply, gateErr, nil)
	}
	fmt.Fprint(e.stdout, md)
	if written {
		fmt.Fprintf(e.stdout, "\nbaseline written to %s\n", bPath)
	}
	return gateErr
}
