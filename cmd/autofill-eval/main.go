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

	"github.com/bharathvbcr/Vani/internal/autofill"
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
	baselineFile := fs.String("baseline", "", "optional path to a prior baseline JSON scorecard (e.g. from main) for delta reporting and regression gating")
	maxRecallDrop := fs.Float64("max-recall-drop", 0.02, "maximum allowed recall drop relative to --baseline before failing the gate")
	outFile := fs.String("out", "", "optional path to write unified JSON scorecard")
	summaryMD := fs.String("summary-md", "", "optional path to write Markdown stage-attribution summary")
	runBrowser := fs.Bool("run-browser", false, "run extension/test/eval-runner.ts before Go scoring (live mode serves real local Tessl embeddings; pass --live-rework for live Stage 3 LLM calls)")
	withLive := fs.Bool("with-live", false, "also run the extension functional live.ts browser suite in the same Chromium session (used with --run-browser)")
	chromePath := fs.String("chrome", "", "path to Chromium/Chrome binary (used with --run-browser)")
	liveRework := fs.Bool("live-rework", false, "execute Stage 3 rework prompts against a real LLM provider instead of static replay (blocked in PR CI)")
	liveProvider := fs.String("live-provider", eval.DefaultLiveReworkProvider, "LLM provider for --live-rework: anthropic or gemini")
	liveModel := fs.String("live-model", "", "optional model override for --live-rework (defaults to provider default)")
	maxLiveRequests := fs.Int("max-live-requests", eval.DefaultLiveReworkMaxRequests, "maximum live LLM requests allowed when --live-rework is set")
	liveReworkTimeout := fs.Duration("live-rework-timeout", eval.DefaultLiveReworkTimeout, "per-request timeout when --live-rework is set")
	minPrecision := fs.Float64("min-precision", 1.0, "minimum aggregate precision for the final stage")
	minRecall := fs.Float64("min-recall", 0.85, "minimum aggregate recall for the final stage")
	minPortalRecall := fs.Float64("min-portal-recall", 0.85, "minimum per-portal recall for the final stage (cumulative and stage-isolated)")
	minPortalDetRecall := fs.Float64("min-portal-det-recall", 0.40, "minimum per-portal recall for Stage 1 deterministic fill (cumulative and stage-isolated)")
	minPortalEmbRecall := fs.Float64("min-portal-emb-recall", 0.60, "minimum per-portal recall for Stage 2 embedding fill (cumulative and stage-isolated)")
	minPortalHeldOutRecall := fs.Float64("min-portal-held-out-recall", 0.85, "minimum per-portal held-out recall for the final stage")
	minHeldOutRecall := fs.Float64("min-held-out-recall", 0.85, "minimum aggregate held-out recall for the final stage")
	minDetRecall := fs.Float64("min-det-recall", 0.40, "minimum aggregate recall for Stage 1 deterministic fill")
	minEmbRecall := fs.Float64("min-emb-recall", 0.60, "minimum aggregate recall for Stage 2 embedding fill")
	maxWrongFills := fs.Int("max-wrong-fills", 0, "maximum wrong fills allowed in the final stage")
	maxRejectionRate := fs.Float64("max-rejection-rate", 0, "maximum allowed proposal rejection rate in Stage 3 (0 fails on any rejected proposal)")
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
		{"min-portal-det-recall", *minPortalDetRecall},
		{"min-portal-emb-recall", *minPortalEmbRecall},
		{"min-portal-held-out-recall", *minPortalHeldOutRecall},
		{"min-held-out-recall", *minHeldOutRecall},
		{"min-det-recall", *minDetRecall},
		{"min-emb-recall", *minEmbRecall},
		{"max-recall-drop", *maxRecallDrop},
		{"max-rejection-rate", *maxRejectionRate},
	} {
		if math.IsNaN(th.v) || math.IsInf(th.v, 0) || th.v < 0 || th.v > 1 {
			return fmt.Errorf("--%s=%v: want a finite rate in [0, 1] (0 turns the floor off)", th.name, th.v)
		}
	}

	if *mode != eval.ModeReplay && *mode != eval.ModeLive {
		return fmt.Errorf("unknown --mode %q (want %q or %q)", *mode, eval.ModeReplay, eval.ModeLive)
	}
	if err := refuseLiveInCI(*mode, *liveRework, os.Getenv); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	var (
		liveAsker   autofill.Asker
		livePersona eval.PersonaBankFile
	)
	if *liveRework {
		var err error
		livePersona, err = eval.LoadPersonaBank(filepath.Join(*fixturesDir, "eval-persona-bank.json"))
		if err != nil {
			return err
		}
		liveAsker, err = eval.NewLiveReworkAsker(eval.LiveReworkConfig{
			Provider:       *liveProvider,
			Model:          *liveModel,
			MaxRequests:    *maxLiveRequests,
			RequestTimeout: *liveReworkTimeout,
			Persona:        livePersona,
		})
		if err != nil {
			return err
		}
		modelName := strings.TrimSpace(*liveModel)
		if modelName == "" {
			modelName = eval.DefaultLiveModel(*liveProvider)
		}
		fmt.Fprintf(os.Stderr, "live Stage 3 rework enabled (provider=%s model=%s budget=%d timeout=%s)\n", *liveProvider, modelName, *maxLiveRequests, *liveReworkTimeout)
	}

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
			FixturesDir:       *fixturesDir,
			Mode:              *mode,
			ReplayFile:        *replayFile,
			LiveSimilarURL:    liveSimilarURL,
			LiveRework:        *liveRework,
			ReworkAsker:       liveAsker,
			Persona:           livePersona,
			LiveReworkTimeout: *liveReworkTimeout,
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
	gate.MinPortalDeterministicRecall = *minPortalDetRecall
	gate.MinPortalEmbeddingRecall = *minPortalEmbRecall
	gate.MinPortalHeldOutRecall = *minPortalHeldOutRecall
	gate.MinHeldOutRecall = *minHeldOutRecall
	gate.MinDeterministicRecall = *minDetRecall
	gate.MinEmbeddingRecall = *minEmbRecall
	gate.MaxWrongFills = *maxWrongFills
	gate.MaxProposalRejectionRate = *maxRejectionRate
	gate.FailOnProposalRejected = *maxRejectionRate == 0

	var portalAsker eval.PortalAsker
	if *liveRework {
		portalAsker = func(_ string) (autofill.Asker, error) {
			return liveAsker, nil
		}
	}

	sc, err := eval.EvaluateAll(ctx, eval.Options{
		PayloadsDir: *payloadsDir,
		FixturesDir: *fixturesDir,
		Mode:        *mode,
		LiveRework:  *liveRework,
		ReplayFile:  *replayFile,
		Asker:       portalAsker,
		Gate:        gate,
	})
	if err != nil {
		return err
	}

	if *baselineFile != "" {
		base, err := eval.LoadScorecard(*baselineFile)
		if err != nil {
			return err
		}
		diff, baseFailures := eval.CompareBaseline(sc, base, *maxRecallDrop)
		sc.Baseline = &diff
		if len(baseFailures) > 0 {
			sc.Gate.Failures = append(sc.Gate.Failures, baseFailures...)
			sc.Gate.Passed = false
		}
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
	if sc.Baseline != nil {
		fmt.Fprintf(&b, "_Compared against baseline (mode: `%s`, max recall drop: `%.2f`)_\n\n", sc.Baseline.BaselineMode, sc.Baseline.MaxRecallDrop)
		b.WriteString("| Portal | Stage 1 Det (P / R / F1 / Wrong) | Δ Det R | Stage 2 Emb (P / R / F1 / Wrong) | Δ Emb R | Stage 3 Rework (P / R / F1 / Wrong) | Δ Rework R | Held-Out R | Lift (R) | Withheld | Rejected | Leaks |\n")
		b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
		for _, p := range sc.Portals {
			detDelta, embDelta, rewDelta := "new", "new", "new"
			if pd, ok := sc.Baseline.Portals[p.Portal]; ok && !pd.IsNew {
				detDelta = fmt.Sprintf("%+.2f", pd.DeterministicRecallDelta)
				embDelta = fmt.Sprintf("%+.2f", pd.EmbeddingRecallDelta)
				rewDelta = fmt.Sprintf("%+.2f", pd.ReworkRecallDelta)
			}
			fmt.Fprintf(&b, "| %s | %.2f / %.2f / %.2f / %d | %s | %.2f / %.2f / %.2f / %d | %s | %.2f / %.2f / %.2f / %d | %s | %.2f | %+.2f | %d | %d | %d |\n",
				p.Portal,
				p.Deterministic.Precision, p.Deterministic.Recall, p.Deterministic.F1, p.Deterministic.Wrong, detDelta,
				p.Embedding.Precision, p.Embedding.Recall, p.Embedding.F1, p.Embedding.Wrong, embDelta,
				p.Rework.Precision, p.Rework.Recall, p.Rework.F1, p.Rework.Wrong, rewDelta,
				p.Rework.HeldOutRecall,
				p.Attribution.TotalRecallLift,
				p.Rework.WithheldCount,
				p.Rework.ProposalRejected,
				p.Rework.PersonalLeaks,
			)
		}
		a := sc.Aggregate
		ad := sc.Baseline.Aggregate
		fmt.Fprintf(&b, "| **Aggregate** | **%.2f / %.2f / %.2f / %d** | **%+.2f** | **%.2f / %.2f / %.2f / %d** | **%+.2f** | **%.2f / %.2f / %.2f / %d** | **%+.2f** | **%.2f** | **%+.2f** | **%d** | **%d** | **%d** |\n\n",
			a.Deterministic.Precision, a.Deterministic.Recall, a.Deterministic.F1, a.Deterministic.Wrong, ad.DeterministicRecallDelta,
			a.Embedding.Precision, a.Embedding.Recall, a.Embedding.F1, a.Embedding.Wrong, ad.EmbeddingRecallDelta,
			a.Rework.Precision, a.Rework.Recall, a.Rework.F1, a.Rework.Wrong, ad.ReworkRecallDelta,
			a.Rework.HeldOutRecall,
			a.Attribution.TotalRecallLift,
			a.Rework.WithheldCount,
			a.Rework.ProposalRejected,
			a.Rework.PersonalLeaks,
		)
	} else {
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

func isTruthyEnv(v string) bool {
	v = strings.TrimSpace(v)
	return v != "" && !strings.EqualFold(v, "false") && v != "0"
}

// refuseLiveInCI keeps PR CI on the recorded replay:
//   - --mode live (local Tessl model) is always refused whenever CI or GITHUB_ACTIONS is set.
//   - --live-rework (live Stage 3 LLM) is refused in CI unless explicitly authorized via
//     VANI_ALLOW_LIVE_REWORK_CI=1 AND the GitHub event is neither pull_request nor pull_request_target
//     (only schedule / workflow_dispatch may invoke live rework in GitHub Actions).
func refuseLiveInCI(mode string, liveRework bool, getenv func(string) string) error {
	var ciName, ciVal string
	for _, name := range []string{"CI", "GITHUB_ACTIONS"} {
		if v := strings.TrimSpace(getenv(name)); isTruthyEnv(v) {
			ciName, ciVal = name, v
			break
		}
	}
	if ciName == "" {
		return nil
	}
	if mode == eval.ModeLive {
		return fmt.Errorf("--mode live is refused in CI (%s=%s): CI runs --mode replay only", ciName, ciVal)
	}
	if liveRework {
		event := strings.ToLower(strings.TrimSpace(getenv("GITHUB_EVENT_NAME")))
		if event == "pull_request" || event == "pull_request_target" {
			return fmt.Errorf("--live-rework is refused in CI on %s workflows", event)
		}
		if !isTruthyEnv(getenv("VANI_ALLOW_LIVE_REWORK_CI")) {
			return fmt.Errorf("--live-rework is refused in CI (%s=%s): requires VANI_ALLOW_LIVE_REWORK_CI=1 in scheduled/dispatch workflows", ciName, ciVal)
		}
		if isTruthyEnv(getenv("GITHUB_ACTIONS")) && event != "schedule" && event != "workflow_dispatch" {
			return fmt.Errorf("--live-rework is refused in CI for GITHUB_EVENT_NAME=%q (only schedule or workflow_dispatch allowed)", event)
		}
	}
	return nil
}
