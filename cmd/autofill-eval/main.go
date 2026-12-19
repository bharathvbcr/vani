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
	"strconv"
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
	runs := fs.Int("runs", 1, "number of evaluation runs to execute for run-to-run recall spread measurement")
	maxRecallSpread := fs.Float64("max-recall-spread", 0.0, "maximum allowed recall spread (max - min) across --runs before failing the gate (0 turns the check off unless explicitly set)")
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
	minFileAttachRecall := fs.Float64("min-file-attach-recall", 0.90, "minimum aggregate file-attachment recall across captured portals")
	minComplexWidgetAccuracy := fs.Float64("min-complex-widget-accuracy", 0.85, "minimum aggregate accuracy across complex widgets (comboboxes, prompts, checkboxes, dates, repeaters)")
	maxWrongFills := fs.Int("max-wrong-fills", 0, "maximum wrong fills allowed in the final stage")
	failOnGate := fs.Bool("fail-on-gate", true, "exit non-zero when accuracy or invariant gates fail")
	timeout := fs.Duration("timeout", 10*time.Minute, "overall evaluation timeout")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if *runs < 1 {
		return fmt.Errorf("--runs=%d: want >= 1", *runs)
	}
	explicitMaxSpread := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "max-recall-spread" {
			explicitMaxSpread = true
		}
	})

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
		{"max-recall-spread", *maxRecallSpread},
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

	var bridge *eval.EvalBridgeServer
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
		var err error
		bridge, err = eval.StartEvalBridgeServer(ctx, eval.BridgeOptions{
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
	gate.MinFileAttachRecall = *minFileAttachRecall
	gate.MinComplexWidgetAccuracy = *minComplexWidgetAccuracy
	gate.MaxWrongFills = *maxWrongFills

	runScorecards := make([]eval.Scorecard, 0, *runs)
	for runIdx := 0; runIdx < *runs; runIdx++ {
		runPayloadsDir := *payloadsDir
		if *runs > 1 {
			candidate := filepath.Join(*payloadsDir, fmt.Sprintf("run-%d", runIdx+1))
			if *runBrowser {
				runPayloadsDir = candidate
			} else if _, statErr := os.Stat(filepath.Join(candidate, "index.json")); statErr == nil {
				runPayloadsDir = candidate
			}
		}

		var recorded map[string]map[int]autofill.Result
		if *runBrowser {
			bridge.ResetRecordedRework()
			bunArgs := evalRunnerArgs(*fixturesDir, *mode, runPayloadsDir, bridge.SimilarURL, bridge.AutofillURL, *chromePath, *withLive && runIdx == 0, reworkTimeout)
			cmd := exec.CommandContext(ctx, "bun", bunArgs...)
			cmd.Stdout = os.Stderr
			cmd.Stderr = os.Stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("browser stage runner failed (run %d/%d): %w", runIdx+1, *runs, err)
			}
			recorded = bridge.RecordedRework()
		}

		runSC, err := eval.EvaluateAll(ctx, eval.Options{
			PayloadsDir:    runPayloadsDir,
			FixturesDir:    *fixturesDir,
			Mode:           *mode,
			ReplayFile:     *replayFile,
			Asker:          reworkAsker,
			RecordedRework: recorded,
			Gate:           gate,
		})
		if err != nil {
			return err
		}
		runScorecards = append(runScorecards, runSC)
	}

	var sc eval.Scorecard
	if len(runScorecards) == 1 {
		sc = runScorecards[0]
	} else {
		var err error
		checkSpread := *maxRecallSpread > 0 || explicitMaxSpread
		sc, err = eval.AggregateRuns(runScorecards, *maxRecallSpread, checkSpread)
		if err != nil {
			return err
		}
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

func stageCell(m eval.StageMetrics) string {
	return fmt.Sprintf("%.2f / %.2f / %.2f / %d", m.Precision, m.Recall, m.F1, m.Wrong)
}

// sliceCell prints a slice rate, or n/a when the slice had nothing to measure: a rate over an
// empty slice must not read as a perfect score.
func sliceCell(n int, rate float64) string {
	if n == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.2f", rate)
}

func formatDeltaCell(d eval.StageDelta) string {
	return fmt.Sprintf("%+.2f / %+d", d.RecallDelta, d.WrongDelta)
}

func formatSpreadCell(sp *eval.MetricSpread) string {
	if sp == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.2f–%.2f / %.2f / %.2f", sp.Min, sp.Max, sp.Range, sp.StdDev)
}

func renderMarkdown(sc eval.Scorecard, diff *eval.BaselineDiff) string {
	var b strings.Builder
	if sc.Runs > 1 {
		fmt.Fprintf(&b, "## Vani Autofill Evaluation Scorecard (mode: `%s`, runs: %d)\n\n", sc.Mode, sc.Runs)
	} else {
		fmt.Fprintf(&b, "## Vani Autofill Evaluation Scorecard (mode: `%s`)\n\n", sc.Mode)
	}
	withDelta := diff != nil
	head := "| Portal | Stage 1 Det (P / R / F1 / Wrong) |"
	sep := "| --- | --- |"
	addCol := func(name string) { head += " " + name + " |"; sep += " --- |" }
	if withDelta {
		addCol("Δ Det (R / W)")
	}
	addCol("Stage 2 Emb (P / R / F1 / Wrong)")
	if withDelta {
		addCol("Δ Emb (R / W)")
	}
	addCol("Stage 3 Rework (P / R / F1 / Wrong)")
	if withDelta {
		addCol("Δ Rework (R / W)")
	}
	for _, c := range []string{"Held-Out R", "Files R", "Dropzone P", "Widget Acc", "Lift (R)", "Withheld", "Rejected", "Leaks"} {
		addCol(c)
	}
	b.WriteString(head + "\n" + sep + "\n")
	row := func(name string, bold bool, det, emb, rew eval.StageMetrics, lift float64, dDet, dEmb, dRew string) {
		cells := []string{name, stageCell(det)}
		if withDelta {
			cells = append(cells, dDet)
		}
		cells = append(cells, stageCell(emb))
		if withDelta {
			cells = append(cells, dEmb)
		}
		cells = append(cells, stageCell(rew))
		if withDelta {
			cells = append(cells, dRew)
		}
		cells = append(cells,
			fmt.Sprintf("%.2f", rew.HeldOutRecall),
			sliceCell(rew.FileUploadFillable, rew.FileUploadRecall),
			sliceCell(rew.ParserDropzoneTotal, rew.ParserDropzoneAbstainPrecision),
			sliceCell(rew.ComplexWidgetFillable, rew.ComplexWidgetAccuracy),
			fmt.Sprintf("%+.2f", lift),
			fmt.Sprintf("%d", rew.WithheldCount),
			fmt.Sprintf("%d", rew.ProposalRejected),
			fmt.Sprintf("%d", rew.PersonalLeaks),
		)
		if bold {
			for i, c := range cells {
				cells[i] = "**" + c + "**"
			}
		}
		b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
	}
	for _, p := range sc.Portals {
		detD, embD, rewD := "new", "new", "new"
		if withDelta {
			if pd, ok := diff.Portals[p.Portal]; ok && pd.InBaseline {
				detD, embD, rewD = formatDeltaCell(pd.Deterministic), formatDeltaCell(pd.Embedding), formatDeltaCell(pd.Rework)
			}
		}
		row(p.Portal, false, p.Deterministic, p.Embedding, p.Rework, p.Attribution.TotalRecallLift, detD, embD, rewD)
	}
	a := sc.Aggregate
	var aDet, aEmb, aRew string
	if withDelta {
		aDet, aEmb, aRew = formatDeltaCell(diff.Aggregate.Deterministic), formatDeltaCell(diff.Aggregate.Embedding), formatDeltaCell(diff.Aggregate.Rework)
	}
	row("Aggregate", true, a.Deterministic, a.Embedding, a.Rework, a.Attribution.TotalRecallLift, aDet, aEmb, aRew)
	if sc.Runs > 1 {
		fmt.Fprintf(&b, "\n### Run-to-Run Recall Spread (%d runs, max range: %.4f)\n\n", sc.Runs, sc.MaxRecallSpread)
		b.WriteString("| Portal | Stage 1 Det (min–max / range / σ) | Stage 2 Emb (min–max / range / σ) | Stage 3 Rework (min–max / range / σ) |\n")
		b.WriteString("| --- | --- | --- | --- |\n")
		for _, p := range sc.Portals {
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n",
				p.Portal,
				formatSpreadCell(p.Deterministic.RecallSpread),
				formatSpreadCell(p.Embedding.RecallSpread),
				formatSpreadCell(p.Rework.RecallSpread),
			)
		}
		fmt.Fprintf(&b, "| **Aggregate** | **%s** | **%s** | **%s** |\n",
			formatSpreadCell(a.Deterministic.RecallSpread),
			formatSpreadCell(a.Embedding.RecallSpread),
			formatSpreadCell(a.Rework.RecallSpread),
		)
	}
	b.WriteString("\n")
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

// evalRunnerArgs is the bun command line for extension/test/eval-runner.ts.
func evalRunnerArgs(fixturesDir, mode, payloadsDir, similarURL, autofillURL, chromePath string, withLive bool, reworkTurn time.Duration) []string {
	args := []string{
		"run", "extension/test/eval-runner.ts",
		"--fixtures", fixturesDir,
		"--mode", mode,
		"--out", payloadsDir,
		"--similar-url", similarURL,
		"--autofill-url", autofillURL,
	}
	if chromePath != "" {
		args = append(args, "--chrome", chromePath)
	}
	if withLive {
		args = append(args, "--with-live", "true")
	}
	// A live rework turn can outlast the runner's default waits for the /autofill post and
	// the Review preview; the runner stretches both to cover it.
	if reworkTurn > 0 {
		args = append(args, "--rework-turn-ms", strconv.FormatInt(reworkTurn.Milliseconds(), 10))
	}
	return args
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
