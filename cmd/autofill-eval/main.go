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
	baselineFile := fs.String("baseline", "", "optional path to a committed baseline scorecard JSON for per-portal and per-stage delta reporting")
	outFile := fs.String("out", "", "optional path to write unified JSON scorecard")
	summaryMD := fs.String("summary-md", "", "optional path to write Markdown stage-attribution summary")
	runBrowser := fs.Bool("run-browser", false, "run extension/test/eval-runner.ts before Go scoring (live mode serves real local Tessl embeddings)")
	chromePath := fs.String("chrome", "", "path to Chromium/Chrome binary (used with --run-browser)")
	liveRework := fs.Bool("live-rework", false, "opt in to live LLM rework via Manvi in --mode live (off by default; never enabled in PR CI)")
	liveReworkProvider := fs.String("live-rework-provider", "", "Manvi LLM provider for --live-rework (gemini or anthropic)")
	liveReworkModel := fs.String("live-rework-model", "", "model ID for --live-rework")
	minPrecision := fs.Float64("min-precision", 1.0, "minimum aggregate precision for the final stage")
	minRecall := fs.Float64("min-recall", 0.85, "minimum aggregate recall for the final stage")
	minPortalRecall := fs.Float64("min-portal-recall", 0.85, "minimum per-portal recall for the final stage")
	minHeldOutRecall := fs.Float64("min-held-out-recall", 0.85, "minimum aggregate held-out recall for the final stage")
	minDetRecall := fs.Float64("min-det-recall", 0.40, "minimum aggregate recall for Stage 1 deterministic fill")
	minEmbRecall := fs.Float64("min-emb-recall", 0.60, "minimum aggregate recall for Stage 2 embedding fill")
	maxWrongFills := fs.Int("max-wrong-fills", 0, "maximum wrong fills allowed in the final stage")
	failOnGate := fs.Bool("fail-on-gate", true, "exit non-zero when accuracy or invariant gates fail")
	timeout := fs.Duration("timeout", 10*time.Minute, "overall evaluation timeout")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if *mode != eval.ModeReplay && *mode != eval.ModeLive {
		return fmt.Errorf("unknown --mode %q (want %q or %q)", *mode, eval.ModeReplay, eval.ModeLive)
	}
	if *liveRework && *mode != eval.ModeLive {
		return fmt.Errorf("--live-rework requires --mode live")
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

	var asker eval.PortalAsker
	if *liveRework {
		personaRaw, err := os.ReadFile(filepath.Join(*fixturesDir, "eval-persona-bank.json"))
		if err != nil {
			return fmt.Errorf("read persona bank for live rework: %w", err)
		}
		var persona eval.PersonaBankFile
		if err := json.Unmarshal(personaRaw, &persona); err != nil {
			return fmt.Errorf("parse persona bank for live rework: %w", err)
		}
		asker, err = eval.LiveReworkPortalAsker(eval.LiveReworkConfig{
			Provider: *liveReworkProvider,
			Model:    *liveReworkModel,
		}, persona)
		if err != nil {
			return err
		}
	}

	gate := eval.DefaultGateConfig()
	gate.MinPrecision = *minPrecision
	gate.MinRecall = *minRecall
	gate.MinPortalRecall = *minPortalRecall
	gate.MinHeldOutRecall = *minHeldOutRecall
	gate.MinDeterministicRecall = *minDetRecall
	gate.MinEmbeddingRecall = *minEmbRecall
	gate.MaxWrongFills = *maxWrongFills

	sc, err := eval.EvaluateAll(ctx, eval.Options{
		PayloadsDir: *payloadsDir,
		FixturesDir: *fixturesDir,
		Mode:        *mode,
		ReplayFile:  *replayFile,
		Asker:       asker,
		Gate:        gate,
	})
	if err != nil {
		return err
	}

	if *baselineFile != "" {
		baseRaw, err := os.ReadFile(*baselineFile)
		if err != nil {
			return fmt.Errorf("read baseline scorecard %s: %w", *baselineFile, err)
		}
		var base eval.Scorecard
		if err := json.Unmarshal(baseRaw, &base); err != nil {
			return fmt.Errorf("parse baseline scorecard %s: %w", *baselineFile, err)
		}
		diff := eval.DiffScorecards(base, sc)
		sc.BaselineDiff = &diff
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
	b.WriteString("| Portal | Stage 1 Det (P / R / F1 / Wrong) | Stage 2 Emb (P / R / F1 / Wrong) | Stage 3 Rework (P / R / F1 / Wrong) | Held-Out R | Lift (R) | Withheld | Rejected | Leaks |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, p := range sc.Portals {
		fmt.Fprintf(&b, "| %s | %.2f / %.2f / %.2f / %d | %.2f / %.2f / %.2f / %d | %.2f / %.2f / %.2f / %d | %.2f | %+.2f | %d | %d | %d |\n",
			p.Portal,
			p.Deterministic.Precision, p.Deterministic.Recall, p.Deterministic.F1, p.Deterministic.Wrong,
			p.Embedding.Precision, p.Embedding.Recall, p.Embedding.F1, p.Embedding.Wrong,
			p.Rework.Precision, p.Rework.Recall, p.Rework.F1, p.Rework.Wrong,
			p.Rework.HeldOutRecall,
			p.Attribution.TotalRecallLift,
			p.Rework.WithheldCount,
			p.Rework.ProposalRejected,
			p.Rework.PersonalLeaks,
		)
	}
	a := sc.Aggregate
	fmt.Fprintf(&b, "| **Aggregate** | **%.2f / %.2f / %.2f / %d** | **%.2f / %.2f / %.2f / %d** | **%.2f / %.2f / %.2f / %d** | **%.2f** | **%+.2f** | **%d** | **%d** | **%d** |\n\n",
		a.Deterministic.Precision, a.Deterministic.Recall, a.Deterministic.F1, a.Deterministic.Wrong,
		a.Embedding.Precision, a.Embedding.Recall, a.Embedding.F1, a.Embedding.Wrong,
		a.Rework.Precision, a.Rework.Recall, a.Rework.F1, a.Rework.Wrong,
		a.Rework.HeldOutRecall,
		a.Attribution.TotalRecallLift,
		a.Rework.WithheldCount,
		a.Rework.ProposalRejected,
		a.Rework.PersonalLeaks,
	)

	if sc.BaselineDiff != nil {
		d := sc.BaselineDiff
		fmt.Fprintf(&b, "### Baseline Delta (baseline: `%s` -> current: `%s`)\n\n", d.BaselineMode, d.CurrentMode)
		b.WriteString("| Portal | Status | Det ΔR / ΔWrong | Emb ΔR / ΔWrong | Rework ΔP / ΔR / ΔWrong | Held-Out ΔR |\n")
		b.WriteString("| --- | --- | --- | --- | --- | --- |\n")
		for _, p := range d.Portals {
			fmt.Fprintf(&b, "| %s | %s | %+.2f / %+d | %+.2f / %+d | %+.2f / %+.2f / %+d | %+.2f |\n",
				p.Portal,
				p.Status,
				p.Deterministic.RecallDelta, p.Deterministic.WrongDelta,
				p.Embedding.RecallDelta, p.Embedding.WrongDelta,
				p.Rework.PrecisionDelta, p.Rework.RecallDelta, p.Rework.WrongDelta,
				p.Rework.HeldOutRecallDelta,
			)
		}
		ad := d.Aggregate
		fmt.Fprintf(&b, "| **Aggregate** | **compared** | **%+.2f / %+d** | **%+.2f / %+d** | **%+.2f / %+.2f / %+d** | **%+.2f** |\n\n",
			ad.Deterministic.RecallDelta, ad.Deterministic.WrongDelta,
			ad.Embedding.RecallDelta, ad.Embedding.WrongDelta,
			ad.Rework.PrecisionDelta, ad.Rework.RecallDelta, ad.Rework.WrongDelta,
			ad.Rework.HeldOutRecallDelta,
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
