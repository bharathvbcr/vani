// Command autofill-eval scores exported per-portal autofill payloads across all
// three Vani stages (deterministic fill, embedding similarity, and Go LLM rework)
// and emits a unified JSON scorecard with stage attribution and accuracy gates.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "autofill-eval: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("autofill-eval", flag.ContinueOnError)
	payloadsDir := fs.String("payloads", "/tmp/autofill-eval-payloads", "directory containing exported portal payloads and index.json")
	fixturesDir := fs.String("fixtures", "extension/test/fixtures", "directory containing .labels.json, eval-persona-bank.json, and replay fixtures")
	mode := fs.String("mode", eval.ModeReplay, "execution mode: replay or live")
	replayFile := fs.String("replay", "", "path to eval-rework-replay.json (defaults to <fixtures>/eval-rework-replay.json)")
	baselineFile := fs.String("baseline", "", "optional path to a baseline scorecard JSON to compute per-portal and aggregate accuracy deltas")
	outFile := fs.String("out", "", "optional path to write unified JSON scorecard")
	summaryMD := fs.String("summary-md", "", "optional path to write Markdown stage-attribution summary")
	runBrowser := fs.Bool("run-browser", false, "run extension/test/eval-runner.ts before Go scoring (live mode serves real local Tessl embeddings; rework stays on the recorded replay, no model is called)")
	chromePath := fs.String("chrome", "", "path to Chromium/Chrome binary (used with --run-browser)")
	minPrecision := fs.Float64("min-precision", 1.0, "minimum aggregate precision for the final stage")
	minRecall := fs.Float64("min-recall", 0.85, "minimum aggregate recall for the final stage")
	maxWrongFills := fs.Int("max-wrong-fills", 0, "maximum wrong fills allowed in the final stage")
	failOnGate := fs.Bool("fail-on-gate", true, "exit non-zero when accuracy or invariant gates fail")
	timeout := fs.Duration("timeout", 10*time.Minute, "overall evaluation timeout")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if *mode != eval.ModeReplay && *mode != eval.ModeLive {
		return fmt.Errorf("unknown --mode %q (want %q or %q)", *mode, eval.ModeReplay, eval.ModeLive)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	var similarURL string
	if *runBrowser {
		if *mode == eval.ModeLive {
			srv, err := eval.StartLiveSimilarServer(ctx)
			if err != nil {
				return err
			}
			defer srv.Close()
			similarURL = srv.URL
			fmt.Fprintf(os.Stderr, "live Tessl similar bridge listening at %s\n", similarURL)
		}
		bunArgs := []string{
			"run", "extension/test/eval-runner.ts",
			"--fixtures", *fixturesDir,
			"--mode", *mode,
			"--out", *payloadsDir,
		}
		if *chromePath != "" {
			bunArgs = append(bunArgs, "--chrome", *chromePath)
		}
		if similarURL != "" {
			bunArgs = append(bunArgs, "--similar-url", similarURL)
		}
		cmd := exec.CommandContext(ctx, "bun", bunArgs...)
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("browser stage runner failed: %w", err)
		}
	}

	gate := eval.DefaultGateConfig()
	gate.MinPrecision = *minPrecision
	gate.MinRecall = *minRecall
	gate.MaxWrongFills = *maxWrongFills

	sc, err := eval.EvaluateAll(ctx, eval.Options{
		PayloadsDir: *payloadsDir,
		FixturesDir: *fixturesDir,
		Mode:        *mode,
		ReplayFile:  *replayFile,
		Gate:        gate,
	})
	if err != nil {
		return err
	}

	if *baselineFile != "" {
		rawBase, err := os.ReadFile(*baselineFile)
		if err != nil {
			return fmt.Errorf("read baseline scorecard: %w", err)
		}
		var base eval.Scorecard
		if err := json.Unmarshal(rawBase, &base); err != nil {
			return fmt.Errorf("parse baseline scorecard: %w", err)
		}
		delta := eval.ComputeBaselineDelta(sc, base)
		sc.Delta = &delta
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

	md := renderMarkdown(sc)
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

func renderMarkdown(sc eval.Scorecard) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Vani Autofill Evaluation Scorecard (mode: `%s`)\n\n", sc.Mode)
	b.WriteString("| Portal | Stage 1 Det (P / R / F1 / Wrong) | Stage 2 Emb (P / R / F1 / Wrong) | Stage 3 Rework (P / R / F1 / Wrong) | Filled / Verified / Missed / Mis-mapped | Lift (R) | Withheld | Rejected | Leaks |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, p := range sc.Portals {
		label := p.Portal
		if p.FixtureID != "" && p.FixtureID != p.Portal {
			label = fmt.Sprintf("%s (%s)", p.Portal, p.FixtureID)
		}
		fmt.Fprintf(&b, "| %s | %.2f / %.2f / %.2f / %d | %.2f / %.2f / %.2f / %d | %.2f / %.2f / %.2f / %d | %d / %d / %d / %d | %+.2f | %d | %d | %d |\n",
			label,
			p.Deterministic.Precision, p.Deterministic.Recall, p.Deterministic.F1, p.Deterministic.Wrong,
			p.Embedding.Precision, p.Embedding.Recall, p.Embedding.F1, p.Embedding.Wrong,
			p.Rework.Precision, p.Rework.Recall, p.Rework.F1, p.Rework.Wrong,
			p.Rework.Filled, p.Rework.Verified, p.Rework.Missed, p.Rework.MisMapped,
			p.Attribution.TotalRecallLift,
			p.Rework.WithheldCount,
			p.Rework.ProposalRejected,
			p.Rework.PersonalLeaks,
		)
	}
	a := sc.Aggregate
	fmt.Fprintf(&b, "| **Aggregate** | **%.2f / %.2f / %.2f / %d** | **%.2f / %.2f / %.2f / %d** | **%.2f / %.2f / %.2f / %d** | **%d / %d / %d / %d** | **%+.2f** | **%d** | **%d** | **%d** |\n\n",
		a.Deterministic.Precision, a.Deterministic.Recall, a.Deterministic.F1, a.Deterministic.Wrong,
		a.Embedding.Precision, a.Embedding.Recall, a.Embedding.F1, a.Embedding.Wrong,
		a.Rework.Precision, a.Rework.Recall, a.Rework.F1, a.Rework.Wrong,
		a.Rework.Filled, a.Rework.Verified, a.Rework.Missed, a.Rework.MisMapped,
		a.Attribution.TotalRecallLift,
		a.Rework.WithheldCount,
		a.Rework.ProposalRejected,
		a.Rework.PersonalLeaks,
	)
	if sc.Delta != nil {
		b.WriteString("### Baseline Delta (Stage 3 Rework)\n\n")
		b.WriteString("| Fixture / Portal | ΔPrecision | ΔRecall | ΔF1 | ΔFilled | ΔVerified | ΔMissed | ΔMis-mapped |\n")
		b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- |\n")
		for _, d := range sc.Delta.Portals {
			name := d.Key
			if d.NewFixture {
				name += " (new)"
			}
			fmt.Fprintf(&b, "| %s | %+.4f | %+.4f | %+.4f | %+d | %+d | %+d | %+d |\n",
				name,
				d.Rework.PrecisionDelta, d.Rework.RecallDelta, d.Rework.F1Delta,
				d.Rework.FilledDelta, d.Rework.VerifiedDelta, d.Rework.MissedDelta, d.Rework.MisMappedDelta,
			)
		}
		ad := sc.Delta.Rework
		fmt.Fprintf(&b, "| **Aggregate** | **%+.4f** | **%+.4f** | **%+.4f** | **%+d** | **%+d** | **%+d** | **%+d** |\n\n",
			ad.PrecisionDelta, ad.RecallDelta, ad.F1Delta,
			ad.FilledDelta, ad.VerifiedDelta, ad.MissedDelta, ad.MisMappedDelta,
		)
	}
	if sc.Gate.Passed {
		b.WriteString("**Gate:** PASS\n")
	} else {
		fmt.Fprintf(&b, "**Gate:** FAIL (%d failure(s))\n", len(sc.Gate.Failures))
		for _, f := range sc.Gate.Failures {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}
	return b.String()
}
