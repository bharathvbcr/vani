package eval

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/bharathvbcr/Vani/internal/autofill"
)

// PortalAsker returns an autofill.Asker scoped to a specific ATS portal.
type PortalAsker func(portal string) (autofill.Asker, error)

// ReplayPortalAsker builds a deterministic PortalAsker from eval-rework-replay.json.
// It enforces the Stage 3 prompt contract on every call so missing directives,
// malformed <page> payloads, missing field IDs/bank keys, or schema drift fail replay.
func ReplayPortalAsker(replay ReplayReworkFile) PortalAsker {
	return func(portal string) (autofill.Asker, error) {
		raw, ok := replay.Portals[portal]
		if !ok {
			return nil, fmt.Errorf("eval: no recorded rework reply for portal %q", portal)
		}
		reply := string(raw)
		return func(_ context.Context, system, user string, schema json.RawMessage) (string, error) {
			if err := ValidateReworkPromptContract(system, user, schema, reply, nil); err != nil {
				return "", fmt.Errorf("eval: portal %q %w", portal, err)
			}
			return reply, nil
		}, nil
	}
}

// MergeStepResults merges per-step autofill.Run responses recorded by EvalBridgeServer
// into one portal-level Result whose wire IDs match the merged PortalPayload ("s<step>_"
// prefixed for multi-step portals where step > 0, unprefixed for single-step step == 0).
func MergeStepResults(stepResults map[int]autofill.Result) autofill.Result {
	steps := make([]int, 0, len(stepResults))
	for step := range stepResults {
		steps = append(steps, step)
	}
	slices.Sort(steps)

	var merged autofill.Result
	for _, step := range steps {
		r := stepResults[step]
		prefix := ""
		if step > 0 {
			prefix = fmt.Sprintf("s%d_", step)
		}
		for _, f := range r.Fields {
			cp := f
			cp.OptionIndexes = slices.Clone(f.OptionIndexes)
			cp.Values = slices.Clone(f.Values)
			cp.From = slices.Clone(f.From)
			if prefix != "" {
				cp.ID = prefix + cp.ID
			}
			merged.Fields = append(merged.Fields, cp)
		}
		merged.Kept += r.Kept
		for _, rej := range r.Rejected {
			cp := rej
			if prefix != "" {
				cp.ID = prefix + cp.ID
			}
			merged.Rejected = append(merged.Rejected, cp)
		}
		merged.Withheld += r.Withheld
	}
	return merged
}

// EvaluatePortal runs all three stages on one portal payload and ground-truth file.
func EvaluatePortal(
	ctx context.Context,
	payload PortalPayload,
	truth GroundTruthFile,
	persona PersonaBankFile,
	ask autofill.Asker,
) (PortalScorecard, error) {
	return EvaluatePortalWithRework(ctx, payload, truth, persona, ask, nil)
}

// EvaluatePortalWithRework runs all three stages on one portal payload and ground-truth file.
// When recorded contains bridge-recorded /autofill responses for the portal's steps, those
// exact browser-applied responses are merged and scored without calling autofill.Run again;
// otherwise it falls back to invoking autofill.Run with ask.
func EvaluatePortalWithRework(
	ctx context.Context,
	payload PortalPayload,
	truth GroundTruthFile,
	persona PersonaBankFile,
	ask autofill.Asker,
	recorded map[int]autofill.Result,
) (PortalScorecard, error) {
	sc := PortalScorecard{
		Portal:          payload.Portal,
		Fixture:         payload.Fixture,
		Host:            payload.Host,
		Mode:            payload.Mode,
		SubmitAttempted: payload.Deterministic.SubmitAttempted || payload.Embedding.SubmitAttempted || payload.Rework.SubmitAttempted,
	}

	// Stage 1: Deterministic extension fill.
	detMetrics, detDiags := ScoreStage(payload.Portal, StageDeterministic, payload.Deterministic.Observed, truth)
	sc.Deterministic = detMetrics
	sc.Diagnostics = append(sc.Diagnostics, detDiags...)

	// Stage 2: Embedding similarity fill.
	embMetrics, embDiags := ScoreStage(payload.Portal, StageEmbedding, payload.Embedding.Observed, truth)
	sc.Embedding = embMetrics
	sc.Diagnostics = append(sc.Diagnostics, embDiags...)

	// Stage 3: Go LLM rework pass via internal/autofill.Run, scored exclusively from
	// real post-applyProposal DOM read-backs in payload.Rework.Observed.
	if payload.Embedding.Request == nil {
		return sc, fmt.Errorf("eval: portal %q has no AutofillRequest (error=%q)", payload.Portal, payload.Embedding.RequestError)
	}
	req := *payload.Embedding.Request
	sc.Diagnostics = append(sc.Diagnostics, stepReviewDiagnostics(payload, truth)...)

	withheldCount, personalBankCount, leaks, err := CheckPersonalIsolation(req, payload.Embedding.LocalBank, persona)
	if err != nil {
		return sc, fmt.Errorf("eval: portal %q personal isolation check: %w", payload.Portal, err)
	}
	for _, leak := range leaks {
		sc.Diagnostics = append(sc.Diagnostics, Diagnostic{
			Portal:   payload.Portal,
			Stage:    StageRework,
			FieldID:  "prompt",
			Label:    "UserPrompt",
			Category: CategoryPersonal,
			Kind:     "personal_leak",
			Reason:   leak,
		})
	}

	var res autofill.Result
	if len(recorded) > 0 {
		res = MergeStepResults(recorded)
	} else {
		res, err = autofill.Run(ctx, req, ask)
		if err != nil {
			return sc, fmt.Errorf("eval: portal %q autofill.Run: %w", payload.Portal, err)
		}
	}

	reworkByWire := observedByWire(payload.Rework.Observed)
	// Prefer Pass 3's own pre-Apply DOM snapshot on the same loaded page; fall back to
	// payload.Embedding.Observed when PreApplyObserved is omitted.
	beforeObserved := payload.Rework.PreApplyObserved
	if len(beforeObserved) == 0 {
		beforeObserved = payload.Embedding.Observed
	}
	beforeByWire := observedByWire(beforeObserved)
	applied, flagged := 0, 0
	for _, prop := range res.Fields {
		switch prop.Action {
		case autofill.ActionFlag:
			flagged++
		case autofill.ActionSet:
			if obs, ok := reworkByWire[prop.ID]; ok && wroteField(beforeByWire[prop.ID], obs) {
				applied++
			}
		}
	}

	rewMetrics, rewDiags := ScoreStage(payload.Portal, StageRework, payload.Rework.Observed, truth)
	rewMetrics.ProposalApplied = applied
	rewMetrics.ProposalKept = res.Kept
	rewMetrics.ProposalFlagged = flagged
	rewMetrics.ProposalRejected = len(res.Rejected)
	rewMetrics.ProposalTotal = len(res.Fields) + res.Kept + len(res.Rejected)
	rewMetrics.WithheldCount = res.Withheld
	if res.Withheld == 0 && withheldCount > 0 {
		rewMetrics.WithheldCount = withheldCount
	}
	rewMetrics.PersonalBankCount = personalBankCount
	rewMetrics.PersonalLeaks = len(leaks)
	finalizeRates(&rewMetrics)

	for _, rej := range res.Rejected {
		sc.Diagnostics = append(sc.Diagnostics, Diagnostic{
			Portal:   payload.Portal,
			Stage:    StageRework,
			FieldID:  rej.ID,
			Label:    rej.ID,
			Category: CategoryStandard,
			Kind:     "proposal_rejected",
			Reason:   rej.Why,
		})
	}

	sc.Rework = rewMetrics
	sc.Diagnostics = append(sc.Diagnostics, rewDiags...)
	sc.Attribution = computeAttribution(sc.Deterministic, sc.Embedding, sc.Rework)
	return sc, nil
}

func observedByWire(observed []ObservedField) map[string]ObservedField {
	out := make(map[string]ObservedField, len(observed))
	for _, f := range observed {
		if f.WireID != "" {
			out[f.WireID] = f
		}
	}
	return out
}

// wroteField reports whether Apply wrote the field: it reads back non-empty after Apply and
// differs from its pre-Apply read-back. A field Apply refused keeps its old value, which a
// non-empty check alone would count as a write.
func wroteField(before, after ObservedField) bool {
	now := nonEmptyValues(after.Value)
	return len(now) > 0 && !slices.Equal(nonEmptyValues(before.Value), now)
}

// stepReviewDiagnostics checks, for a multi-step portal, that every step's page
// entered the review request: one step's request must not stand in for another's.
// A step entered it when at least one of its embedding-stage fields carries a wire id.
// A step that did not is recorded as step_not_reviewed when its labels hold only
// personal or abstain fields (nothing Review may send: an intentional exclusion, never
// a reason to send the page), and as the blocking step_request_missing otherwise.
func stepReviewDiagnostics(payload PortalPayload, truth GroundTruthFile) []Diagnostic {
	sent := map[int]bool{}
	var steps []int
	for _, o := range payload.Embedding.Observed {
		if o.Step <= 0 {
			continue
		}
		if _, seen := sent[o.Step]; !seen {
			steps = append(steps, o.Step)
			sent[o.Step] = false
		}
		if o.WireID != "" {
			sent[o.Step] = true
		}
	}
	// A step the runner reported that left no observed field is unreviewed too.
	for _, s := range payload.Steps {
		if _, seen := sent[s.Step]; !seen && s.Step > 0 {
			steps = append(steps, s.Step)
			sent[s.Step] = false
		}
	}
	slices.Sort(steps)
	reasons := map[int]string{}
	for _, s := range payload.Steps {
		reasons[s.Step] = s.RequestError
	}
	reviewableByStep := map[int][]string{}
	for _, l := range truth.Fields {
		if l.Personal || l.Abstain || l.Category == CategoryPersonal || l.Category == CategoryAbstain {
			continue
		}
		targetStep := l.Step
		if targetStep == 0 {
			obs, found := matchObserved(l, payload.Embedding.Observed)
			if !found || obs.Step <= 0 {
				continue
			}
			targetStep = obs.Step
		}
		reviewableByStep[targetStep] = append(reviewableByStep[targetStep], l.MatchLabel)
	}
	var diags []Diagnostic
	for _, step := range steps {
		if sent[step] {
			continue
		}
		reason := reasons[step]
		if reason == "" {
			reason = "no review request carried this step"
		}
		reviewable := reviewableByStep[step]
		d := Diagnostic{Portal: payload.Portal, Stage: StageRework, Step: step, FieldID: "request", Label: "AutofillRequest", Category: CategoryStandard}
		if len(reviewable) > 0 {
			d.Kind = "step_request_missing"
			d.Reason = fmt.Sprintf("%d reviewable labelled field(s) never entered a review request: %s", len(reviewable), reason)
		} else {
			d.Kind = "step_not_reviewed"
			d.Reason = "only personal or abstain fields, nothing Review may send: " + reason
		}
		diags = append(diags, d)
	}
	return diags
}

// Options configures an EvaluateAll run.
type Options struct {
	PayloadsDir    string
	FixturesDir    string
	Mode           string
	ReplayFile     string
	PersonaFile    string
	Asker          PortalAsker
	RecordedRework map[string]map[int]autofill.Result
	Gate           GateConfig
}

func readJSON[T any](path string) (T, error) {
	var zero T
	raw, err := os.ReadFile(path)
	if err != nil {
		return zero, err
	}
	if err := json.Unmarshal(raw, &zero); err != nil {
		return zero, fmt.Errorf("%s: %w", path, err)
	}
	return zero, nil
}

// EvaluateAll evaluates all exported portals in PayloadsDir against ground truth in FixturesDir.
func EvaluateAll(ctx context.Context, opts Options) (Scorecard, error) {
	if opts.Mode == "" {
		opts.Mode = ModeReplay
	}
	index, err := readJSON[PayloadIndex](filepath.Join(opts.PayloadsDir, "index.json"))
	if err != nil {
		return Scorecard{}, fmt.Errorf("eval: read payload index: %w", err)
	}
	if len(index.Portals) == 0 {
		return Scorecard{}, fmt.Errorf("eval: payload index lists no portals")
	}

	personaPath := opts.PersonaFile
	if personaPath == "" {
		personaPath = filepath.Join(opts.FixturesDir, "eval-persona-bank.json")
	}
	persona, err := readJSON[PersonaBankFile](personaPath)
	if err != nil {
		return Scorecard{}, fmt.Errorf("eval: read persona bank: %w", err)
	}

	if opts.Asker == nil && opts.Mode != ModeReplay && opts.Mode != ModeLive {
		return Scorecard{}, fmt.Errorf("eval: unknown mode %q (want %q or %q)", opts.Mode, ModeReplay, ModeLive)
	}
	portalAsker := opts.Asker
	loadReplayAsker := func() (PortalAsker, error) {
		if portalAsker != nil {
			return portalAsker, nil
		}
		replayPath := opts.ReplayFile
		if replayPath == "" {
			replayPath = filepath.Join(opts.FixturesDir, "eval-rework-replay.json")
		}
		replay, err := readJSON[ReplayReworkFile](replayPath)
		if err != nil {
			return nil, fmt.Errorf("eval: read rework replay: %w", err)
		}
		portalAsker = ReplayPortalAsker(replay)
		return portalAsker, nil
	}

	portals := make([]PortalScorecard, 0, len(index.Portals))
	for _, entry := range index.Portals {
		payload, err := readJSON[PortalPayload](filepath.Join(opts.PayloadsDir, entry.PayloadFile))
		if err != nil {
			return Scorecard{}, fmt.Errorf("eval: read payload %s: %w", entry.Portal, err)
		}
		truth, err := readJSON[GroundTruthFile](filepath.Join(opts.FixturesDir, entry.LabelsFile))
		if err != nil {
			return Scorecard{}, fmt.Errorf("eval: read labels %s: %w", entry.Portal, err)
		}
		recorded := opts.RecordedRework[entry.Portal]
		var ask autofill.Asker
		if len(recorded) == 0 {
			pa, err := loadReplayAsker()
			if err != nil {
				return Scorecard{}, err
			}
			ask, err = pa(entry.Portal)
			if err != nil {
				return Scorecard{}, err
			}
		}
		ps, err := EvaluatePortalWithRework(ctx, payload, truth, persona, ask, recorded)
		if err != nil {
			return Scorecard{}, err
		}
		portals = append(portals, ps)
	}

	slices.SortFunc(portals, func(a, b PortalScorecard) int { return cmp.Compare(a.Portal, b.Portal) })
	sc := Scorecard{
		Version:   1,
		Mode:      opts.Mode,
		Portals:   portals,
		Aggregate: Aggregate(portals),
	}
	sc.Gate = EvaluateGate(sc, opts.Gate)
	return sc, nil
}
