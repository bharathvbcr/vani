// Command autofill-eval scores exported per-portal autofill payloads across all
// three Vani stages (deterministic fill, embedding similarity, and Go LLM rework)
// and emits a unified JSON scorecard with stage attribution and accuracy gates.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/agentcli"
	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/autofill/eval"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
)

const liveReworkMaxTokens = 16000

// buildLiveReworkAsker builds a PortalAsker backed by a real LLM provider for local
// --mode live --live-rework runs. Tests replace this hook to verify live-rework wiring
// without invoking external CLI tools.
var buildLiveReworkAsker = newLiveReworkAsker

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
	liveRework := fs.Bool("live-rework", false, "opt-in: invoke a real LLM provider for Stage 3 rework in local --mode live runs (refused in CI)")
	reworkProvider := fs.String("rework-provider", "", "LLM provider for --live-rework (claude-code or antigravity; defaults to config autofill.provider)")
	reworkModel := fs.String("rework-model", "", "optional model override for --live-rework")
	baselineFile := fs.String("baseline", "", "optional path to baseline scorecard JSON for before/after delta reporting and regression gating")
	maxRecallDrop := fs.Float64("max-recall-drop", 0.0, "maximum allowed recall drop vs --baseline before failing the gate")
	outFile := fs.String("out", "", "optional path to write unified JSON scorecard")
	summaryMD := fs.String("summary-md", "", "optional path to write Markdown stage-attribution summary")
	runBrowser := fs.Bool("run-browser", false, "run extension/test/eval-runner.ts before Go scoring (live mode serves real local Tessl embeddings; rework uses replay unless --live-rework is set)")
	withLive := fs.Bool("with-live", false, "also run the extension functional live.ts browser suite in the same Chromium session (used with --run-browser)")
	chromePath := fs.String("chrome", "", "path to Chromium/Chrome binary (used with --run-browser)")
	minPrecision := fs.Float64("min-precision", 1.0, "minimum aggregate precision for the final stage")
	minRecall := fs.Float64("min-recall", 0.85, "minimum aggregate recall for the final stage")
	minPortalDetRecall := fs.Float64("min-portal-det-recall", 0.40, "minimum per-portal recall for Stage 1 deterministic fill")
	minPortalRecall := fs.Float64("min-portal-recall", 0.85, "minimum per-portal recall for the final stage (cumulative and stage-isolated)")
	minPortalEmbRecall := fs.Float64("min-portal-emb-recall", 0.60, "minimum per-portal recall for Stage 2 embedding fill (cumulative and stage-isolated)")
	minPortalHeldOutRecall := fs.Float64("min-portal-held-out-recall", 0.85, "minimum per-portal held-out recall for the final stage")
	minHeldOutRecall := fs.Float64("min-held-out-recall", 0.85, "minimum aggregate held-out recall for the final stage")
	minDetRecall := fs.Float64("min-det-recall", 0.40, "minimum aggregate recall for Stage 1 deterministic fill")
	minEmbRecall := fs.Float64("min-emb-recall", 0.60, "minimum aggregate recall for Stage 2 embedding fill")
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
		{"min-portal-det-recall", *minPortalDetRecall},
		{"min-portal-recall", *minPortalRecall},
		{"min-portal-emb-recall", *minPortalEmbRecall},
		{"min-portal-held-out-recall", *minPortalHeldOutRecall},
		{"min-held-out-recall", *minHeldOutRecall},
		{"min-det-recall", *minDetRecall},
		{"min-emb-recall", *minEmbRecall},
		{"max-recall-drop", *maxRecallDrop},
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
	if *liveRework && *mode != eval.ModeLive {
		return fmt.Errorf("--live-rework requires --mode live")
	}

	var baselineScorecard *eval.Scorecard
	if *baselineFile != "" {
		base, err := eval.LoadBaseline(*baselineFile)
		if err != nil {
			return err
		}
		baselineScorecard = &base
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	var (
		reworkAsker   eval.PortalAsker
		reworkTimeout time.Duration
	)
	if *liveRework {
		persona, err := eval.LoadPersonaBank(filepath.Join(*fixturesDir, "eval-persona-bank.json"))
		if err != nil {
			return err
		}
		asker, turn, err := buildLiveReworkAsker(ctx, *reworkProvider, *reworkModel)
		if err != nil {
			return err
		}
		reworkAsker, reworkTimeout = eval.GuardPersonalValues(asker, persona), turn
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
			FixturesDir:    *fixturesDir,
			Mode:           *mode,
			ReplayFile:     *replayFile,
			LiveSimilarURL: liveSimilarURL,
			ReworkAsker:    reworkAsker,
			ReworkTimeout:  reworkTimeout,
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
	gate.MinPortalDeterministicRecall = *minPortalDetRecall
	gate.MinPortalRecall = *minPortalRecall
	gate.MinPortalEmbeddingRecall = *minPortalEmbRecall
	gate.MinPortalHeldOutRecall = *minPortalHeldOutRecall
	gate.MinHeldOutRecall = *minHeldOutRecall
	gate.MinDeterministicRecall = *minDetRecall
	gate.MinEmbeddingRecall = *minEmbRecall
	gate.MaxWrongFills = *maxWrongFills

	sc, err := eval.EvaluateAll(ctx, eval.Options{
		PayloadsDir: *payloadsDir,
		FixturesDir: *fixturesDir,
		Mode:        *mode,
		ReplayFile:  *replayFile,
		Asker:       reworkAsker,
		Gate:        gate,
	})
	if err != nil {
		return err
	}

	var diff *eval.BaselineDiff
	if baselineScorecard != nil {
		d := eval.CompareBaseline(sc, *baselineScorecard, *maxRecallDrop)
		diff = &d
		if len(d.Regressions) > 0 {
			sc.Gate.Failures = append(sc.Gate.Failures, d.Regressions...)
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

	md := renderMarkdown(sc, diff)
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

// newLiveReworkAsker builds the configured review provider and returns the longest one turn
// may take. A config that exists but cannot be read is an error, not a silent fall back to defaults.
func newLiveReworkAsker(_ context.Context, providerName, modelOverride string) (eval.PortalAsker, time.Duration, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, 0, fmt.Errorf("live-rework: home directory: %w", err)
	}
	var afCfg config.Autofill
	resolved, err := config.ResolveDefault()
	if err != nil {
		return nil, 0, fmt.Errorf("live-rework: resolve config: %w", err)
	}
	if resolved.ConfigPath != "" {
		if _, statErr := os.Stat(resolved.ConfigPath); statErr == nil {
			cfg, err := config.Load(resolved.ConfigPath)
			if err != nil {
				return nil, 0, fmt.Errorf("live-rework: load config: %w", err)
			}
			afCfg = cfg.Autofill
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, 0, fmt.Errorf("live-rework: config: %w", statErr)
		}
	}
	name := strings.TrimSpace(providerName)
	if name == "" {
		name = afCfg.EffectiveProvider()
	}
	switch name {
	case config.AutofillClaudeCode, config.AutofillAntigravity:
		opt := agentcli.Options{
			Kind:    name,
			Home:    home,
			Timeout: time.Duration(afCfg.EffectiveTimeoutSeconds()) * time.Second,
		}
		if name == config.AutofillClaudeCode {
			opt.Binary = config.ExpandHome(afCfg.ClaudePath, home)
			opt.ConfigDir = config.ExpandHome(afCfg.ClaudeConfigDir, home)
			opt.Model = afCfg.EffectiveClaudeModel()
		} else {
			opt.Binary = config.ExpandHome(afCfg.AntigravityPath, home)
			opt.Model = afCfg.AntigravityModel
		}
		if strings.TrimSpace(modelOverride) != "" {
			opt.Model = strings.TrimSpace(modelOverride)
		}
		p, err := agentcli.New(opt)
		if err != nil {
			return nil, 0, fmt.Errorf("live-rework provider %q: %w", name, err)
		}
		ask := func(ctx context.Context, system, user string, schema json.RawMessage) (string, error) {
			req := llm.Request{
				Model:     opt.Model,
				System:    system,
				Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: user}}}},
				MaxTokens: liveReworkMaxTokens,
			}
			ctx = agentcli.WithJSONSchema(ctx, schema)
			r, err := llmbackend.TurnReply(ctx, p, req)
			switch {
			case err != nil:
				return "", err
			case r.Refused():
				return "", fmt.Errorf("live-rework: %s declined to review the form", p.Name())
			case r.Truncated():
				return "", fmt.Errorf("live-rework: %s's reply was cut off at its token limit", p.Name())
			}
			return r.Text, nil
		}
		turn := opt.Timeout
		if turn <= 0 {
			turn = agentcli.DefaultTimeout
		}
		return func(_ string) (autofill.Asker, error) { return ask, nil }, turn, nil
	default:
		return nil, 0, fmt.Errorf("unsupported --rework-provider %q (want %q or %q)", name, config.AutofillClaudeCode, config.AutofillAntigravity)
	}
}

func formatDeltaCell(d eval.StageDelta) string {
	return fmt.Sprintf("%+.2f / %+d", d.RecallDelta, d.WrongDelta)
}

func renderMarkdown(sc eval.Scorecard, diff *eval.BaselineDiff) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Vani Autofill Evaluation Scorecard (mode: `%s`)\n\n", sc.Mode)
	if diff != nil {
		b.WriteString("| Portal | Stage 1 Det (P / R / F1 / Wrong) | Δ Det (R / W) | Stage 2 Emb (P / R / F1 / Wrong) | Δ Emb (R / W) | Stage 3 Rework (P / R / F1 / Wrong) | Δ Rework (R / W) | Held-Out R | Lift (R) | Withheld | Rejected | Leaks |\n")
		b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
		for _, p := range sc.Portals {
			detD, embD, rewD := "new", "new", "new"
			if pd, ok := diff.Portals[p.Portal]; ok && pd.InBaseline {
				detD = formatDeltaCell(pd.Deterministic)
				embD = formatDeltaCell(pd.Embedding)
				rewD = formatDeltaCell(pd.Rework)
			}
			fmt.Fprintf(&b, "| %s | %.2f / %.2f / %.2f / %d | %s | %.2f / %.2f / %.2f / %d | %s | %.2f / %.2f / %.2f / %d | %s | %.2f | %+.2f | %d | %d | %d |\n",
				p.Portal,
				p.Deterministic.Precision, p.Deterministic.Recall, p.Deterministic.F1, p.Deterministic.Wrong, detD,
				p.Embedding.Precision, p.Embedding.Recall, p.Embedding.F1, p.Embedding.Wrong, embD,
				p.Rework.Precision, p.Rework.Recall, p.Rework.F1, p.Rework.Wrong, rewD,
				p.Rework.HeldOutRecall,
				p.Attribution.TotalRecallLift,
				p.Rework.WithheldCount,
				p.Rework.ProposalRejected,
				p.Rework.PersonalLeaks,
			)
		}
		a := sc.Aggregate
		fmt.Fprintf(&b, "| **Aggregate** | **%.2f / %.2f / %.2f / %d** | **%s** | **%.2f / %.2f / %.2f / %d** | **%s** | **%.2f / %.2f / %.2f / %d** | **%s** | **%.2f** | **%+.2f** | **%d** | **%d** | **%d** |\n\n",
			a.Deterministic.Precision, a.Deterministic.Recall, a.Deterministic.F1, a.Deterministic.Wrong, formatDeltaCell(diff.Aggregate.Deterministic),
			a.Embedding.Precision, a.Embedding.Recall, a.Embedding.F1, a.Embedding.Wrong, formatDeltaCell(diff.Aggregate.Embedding),
			a.Rework.Precision, a.Rework.Recall, a.Rework.F1, a.Rework.Wrong, formatDeltaCell(diff.Aggregate.Rework),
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

// refuseLiveInCI keeps CI on the recorded replay: live mode and --live-rework open local or
// external models and are owner opt-ins locally, never something a CI run may reach.
func refuseLiveInCI(mode string, liveRework bool, getenv func(string) string) error {
	if mode != eval.ModeLive && !liveRework {
		return nil
	}
	for _, name := range []string{"CI", "GITHUB_ACTIONS"} {
		if v := strings.TrimSpace(getenv(name)); v != "" && !strings.EqualFold(v, "false") && v != "0" {
			if liveRework {
				return fmt.Errorf("--live-rework is refused in CI (%s=%s): CI runs --mode replay only", name, v)
			}
			return fmt.Errorf("--mode live is refused in CI (%s=%s): CI runs --mode replay only", name, v)
		}
	}
	return nil
}
