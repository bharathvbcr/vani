// Command dedup-eval runs the labeled deduplication evaluation corpus through
// Vani's exact-identity reconciliation, near-duplicate shingling, cross-board
// widening, digested handoff, candidate-cap, and semantic similarity/veto
// stages, emits JSON and Markdown scorecards, and enforces per-stratum gates.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/pipeline/dedupeval"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "dedup-eval: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("dedup-eval", flag.ContinueOnError)
	corpusDir := fs.String("corpus", "internal/pipeline/testdata/dedup-eval", "directory containing pairs.jsonl and vectors.json")
	mode := fs.String("mode", dedupeval.ModeReplay, "execution mode: replay or live")
	vectorsFile := fs.String("vectors", "", "optional path to replay vectors JSON (defaults to <corpus>/vectors.json)")
	baselineFile := fs.String("baseline", "", "optional path to baseline scorecard JSON for delta comparison")
	gatesFile := fs.String("gates", "", "optional path to JSON GateConfig overriding per-stratum thresholds")
	outFile := fs.String("out", "", "optional path to write structured JSON scorecard")
	summaryMD := fs.String("summary-md", "", "optional path to write Markdown scorecard summary")
	minPrecision := fs.Float64("min-precision", 1.0, "minimum precision threshold")
	minRecall := fs.Float64("min-recall", 1.0, "minimum recall threshold")
	maxFalseMerge := fs.Float64("max-false-merge", 0.0, "maximum false-merge rate threshold")
	maxWrongWay := fs.Int("max-wrong-way", 0, "maximum wrong-way folds allowed")
	maxAnnMismatches := fs.Int("max-annotation-mismatches", 0, "maximum annotation mismatches allowed")
	failOnGate := fs.Bool("fail-on-gate", true, "exit non-zero when any gate threshold fails")
	timeout := fs.Duration("timeout", 2*time.Minute, "overall evaluation timeout")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if *mode != dedupeval.ModeReplay && *mode != dedupeval.ModeLive {
		return fmt.Errorf("unknown --mode %q (want %q or %q)", *mode, dedupeval.ModeReplay, dedupeval.ModeLive)
	}

	gate := dedupeval.DefaultGateConfig()
	if *gatesFile != "" {
		raw, err := os.ReadFile(*gatesFile)
		if err != nil {
			return fmt.Errorf("read --gates %s: %w", *gatesFile, err)
		}
		if err := json.Unmarshal(raw, &gate); err != nil {
			return fmt.Errorf("decode --gates %s: %w", *gatesFile, err)
		}
	} else {
		sg := dedupeval.StratumGate{
			MinPrecision:            *minPrecision,
			MinRecall:               *minRecall,
			MaxFalseMergeRate:       *maxFalseMerge,
			MaxWrongWayFolds:        *maxWrongWay,
			MaxAnnotationMismatches: *maxAnnMismatches,
		}
		gate.Overall = sg
		for k := range gate.Strata {
			gate.Strata[k] = sg
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	sc, err := dedupeval.Evaluate(ctx, dedupeval.Options{
		CorpusDir:    *corpusDir,
		Mode:         *mode,
		VectorsFile:  *vectorsFile,
		BaselineFile: *baselineFile,
		Gate:         gate,
	})
	if err != nil {
		return err
	}

	pretty, err := json.MarshalIndent(sc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal scorecard: %w", err)
	}
	pretty = append(pretty, '\n')

	if *outFile != "" {
		if err := os.MkdirAll(filepath.Dir(*outFile), 0o755); err != nil {
			return fmt.Errorf("create output dir: %w", err)
		}
		if err := os.WriteFile(*outFile, pretty, 0o644); err != nil {
			return fmt.Errorf("write scorecard: %w", err)
		}
	}

	md := dedupeval.RenderMarkdown(sc)
	fmt.Print(md)
	if *summaryMD != "" {
		if err := os.MkdirAll(filepath.Dir(*summaryMD), 0o755); err != nil {
			return fmt.Errorf("create summary dir: %w", err)
		}
		if err := os.WriteFile(*summaryMD, []byte(md), 0o644); err != nil {
			return fmt.Errorf("write summary markdown: %w", err)
		}
	}

	if *failOnGate && !sc.Gate.Passed {
		return fmt.Errorf("gate failed (%d failure(s)):\n  - %s", len(sc.Gate.Failures), strings.Join(sc.Gate.Failures, "\n  - "))
	}
	return nil
}
