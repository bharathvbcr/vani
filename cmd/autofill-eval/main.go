// Command autofill-eval scores exported per-portal autofill payloads across all
// three Vani stages (deterministic fill, embedding similarity, and Go LLM rework)
// and emits a unified JSON scorecard with stage attribution and accuracy gates.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math"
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
	outFile := fs.String("out", "", "optional path to write unified JSON scorecard")
	summaryMD := fs.String("summary-md", "", "optional path to write Markdown stage-attribution summary")
	runBrowser := fs.Bool("run-browser", false, "run extension/test/eval-runner.ts before Go scoring (live mode serves real local Tessl embeddings; rework stays on the recorded replay, no model is called)")
	withLive := fs.Bool("with-live", false, "also run the extension functional live.ts browser suite in the same Chromium session (used with --run-browser)")
	chromePath := fs.String("chrome", "", "path to Chromium/Chrome binary (used with --run-browser)")
	minPrecision := fs.Float64("min-precision", 1.0, "minimum aggregate precision for the final stage")
	minRecall := fs.Float64("min-recall", 0.85, "minimum aggregate recall for the final stage")
	minPortalRecall := fs.Float64("min-portal-recall", 0.85, "minimum per-portal recall for the final stage (cumulative and stage-isolated)")
	minPortalEmbRecall := fs.Float64("min-portal-emb-recall", 0.60, "minimum per-portal recall for Stage 2 embedding fill (cumulative and stage-isolated)")
	minPortalHeldOutRecall := fs.Float64("min-portal-held-out-recall", 0.85, "minimum per-portal held-out recall for the final stage")
	minHeldOutRecall := fs.Float64("min-held-out-recall", 0.85, "minimum aggregate held-out recall for the final stage")
	minDetRecall := fs.Float64("min-det-recall", 0.40, "minimum aggregate recall for Stage 1 deterministic fill")
	minEmbRecall := fs.Float64("min-emb-recall", 0.60, "minimum aggregate recall for Stage 2 embedding fill")
	minFileAttachRecall := fs.Float64("min-file-attach-recall", 0.90, "minimum aggregate file-attachment recall for true resume/cover-letter uploads")
	minComplexWidgetAccuracy := fs.Float64("min-complex-widget-accuracy", 0.85, "minimum aggregate accuracy for complex widgets (checkboxes, dates, multi-selects, comboboxes, repeaters)")
	failOnParserDropzoneAttach := fs.Bool("fail-on-parser-dropzone-attach", true, "fail gate if any file is attached to a parser/autofill dropzone")
	maxWrongFills := fs.Int("max-wrong-fills", 0, "maximum wrong fills allowed in the final stage")
	failOnGate := fs.Bool("fail-on-gate", true, "exit non-zero when accuracy or invariant gates fail")
	timeout := fs.Duration("timeout", 10*time.Minute, "overall evaluation timeout")

	if err := fs.Parse(args); err != nil {
		return err
	}

	// Each floor is a rate. NaN makes every comparison false (a NaN floor passes zero recall), so
	// a non-finite or out-of-range value is refused before anything runs; 0 stays the off switch.
	for _, th := range []struct {
		name string
		v    float64
	}{
		{"min-precision", *minPrecision},
		{"min-recall", *minRecall},
		{"min-portal-recall", *minPortalRecall},
		{"min-portal-emb-recall", *minPortalEmbRecall},
		{"min-portal-held-out-recall", *minPortalHeldOutRecall},
		{"min-held-out-recall", *minHeldOutRecall},
		{"min-det-recall", *minDetRecall},
		{"min-emb-recall", *minEmbRecall},
		{"min-file-attach-recall", *minFileAttachRecall},
		{"min-complex-widget-accuracy", *minComplexWidgetAccuracy},
	} {
		if math.IsNaN(th.v) || math.IsInf(th.v, 0) || th.v < 0 || th.v > 1 {
			return fmt.Errorf("--%s=%v: want a finite rate in [0, 1] (0 turns the floor off)", th.name, th.v)
		}
	}

	if *mode != eval.ModeReplay && *mode != eval.ModeLive {
		return fmt.Errorf("unknown --mode %q (want %q or %q)", *mode, eval.ModeReplay, eval.ModeLive)
	}
	if err := refuseLiveInCI(*mode, os.Getenv); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	if *runBrowser {
		var liveSimilarURL string
		if *mode == eval.ModeLive {
			srv, err := eval.StartLiveSimilarServer(ctx)
			if err != nil {
				return err
			}
			defer srv.Close()
			liveSimilarURL = srv.URL
			fmt.Fprintf(os.Stderr, "live Tessl similar bridge listening at %s\n", liveSimilarURL)
		}
		bridge, err := eval.StartEvalBridgeServer(ctx, eval.BridgeOptions{
			FixturesDir:    *fixturesDir,
			Mode:           *mode,
			ReplayFile:     *replayFile,
			LiveSimilarURL: liveSimilarURL,
		})
		if err != nil {
			return err
		}
		defer bridge.Close()
		fmt.Fprintf(os.Stderr, "eval loopback bridge listening (similar=%s autofill=%s)\n", bridge.SimilarURL, bridge.AutofillURL)

		bunArgs := []string{
			"run", "extension/test/eval-runner.ts",
			"--fixtures", *fixturesDir,
			"--mode", *mode,
			"--out", *payloadsDir,
			"--similar-url", bridge.SimilarURL,
			"--autofill-url", bridge.AutofillURL,
		}
		if *chromePath != "" {
			bunArgs = append(bunArgs, "--chrome", *chromePath)
		}
		if *withLive {
			bunArgs = append(bunArgs, "--with-live", "true")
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
	gate.MinPortalRecall = *minPortalRecall
	gate.MinPortalEmbeddingRecall = *minPortalEmbRecall
	gate.MinPortalHeldOutRecall = *minPortalHeldOutRecall
	gate.MinHeldOutRecall = *minHeldOutRecall
	gate.MinDeterministicRecall = *minDetRecall
	gate.MinEmbeddingRecall = *minEmbRecall
	gate.MinFileAttachRecall = *minFileAttachRecall
	gate.MinComplexWidgetAccuracy = *minComplexWidgetAccuracy
	gate.FailOnParserDropzoneAttach = *failOnParserDropzoneAttach
	gate.RequireSliceCoverage = true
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
	fmt.Fprintf(&b, "### Slice Metrics (Final Stage)\n\n")
	fmt.Fprintf(&b, "- **File-attachment recall:** %.2f (%d/%d)\n", a.Rework.FileUploadRecall, a.Rework.FileUploadCorrect, a.Rework.FileUploadFillable)
	fmt.Fprintf(&b, "- **Parser-dropzone false attaches:** %d/%d\n", a.Rework.ParserDropzoneFilled, a.Rework.ParserDropzoneTotal)
	fmt.Fprintf(&b, "- **Complex-widget accuracy:** %.2f (%d/%d, wrong=%d)\n\n", a.Rework.ComplexWidgetAccuracy, a.Rework.ComplexWidgetCorrect, a.Rework.ComplexWidgetFillable, a.Rework.ComplexWidgetWrong)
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

// refuseLiveInCI keeps CI on the recorded replay: live mode opens the local Tessl model and is an
// owner's opt-in on a Mac, never something a CI run may reach, whatever the build tags.
func refuseLiveInCI(mode string, getenv func(string) string) error {
	if mode != eval.ModeLive {
		return nil
	}
	for _, name := range []string{"CI", "GITHUB_ACTIONS"} {
		if v := strings.TrimSpace(getenv(name)); v != "" && !strings.EqualFold(v, "false") && v != "0" {
			return fmt.Errorf("--mode live is refused in CI (%s=%s): CI runs --mode replay only", name, v)
		}
	}
	return nil
}
