package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/autofill"
)

func writeBridgeFixtures(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"eval-rework-replay.json":  `{"version":1,"portals":{"workday":{"fields":[]}}}`,
		"eval-similar-replay.json": `{"version":1,"pairs":[]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func stubPortalAsker(string) (autofill.Asker, error) {
	return func(context.Context, string, string, json.RawMessage) (string, error) { return `{"fields":[]}`, nil }, nil
}

// A live rework turn can take minutes (agentcli's default is 150 s) and the /autofill reply is
// written only when it ends, so the server's write deadline must outlast the turn; at the
// default 60 s the reply was cut off and the extension read the bridge as unreachable.
func TestBridgeWriteTimeoutCoversLiveReworkTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	turn := 150 * time.Second
	b, err := StartEvalBridgeServer(ctx, BridgeOptions{
		FixturesDir:   writeBridgeFixtures(t),
		Mode:          ModeLive,
		ReworkAsker:   stubPortalAsker,
		ReworkTimeout: turn,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if b.srv.WriteTimeout <= turn {
		t.Fatalf("WriteTimeout=%s, want more than the %s rework turn", b.srv.WriteTimeout, turn)
	}
}

// A live asker without a bounded turn, or outside live mode, is refused rather than silently
// served by the replay or left without a write deadline that covers it.
func TestBridgeRefusesUnboundedOrNonLiveReworkAsker(t *testing.T) {
	dir := writeBridgeFixtures(t)
	for name, opts := range map[string]BridgeOptions{
		"no timeout":  {FixturesDir: dir, Mode: ModeLive, ReworkAsker: stubPortalAsker},
		"too long":    {FixturesDir: dir, Mode: ModeLive, ReworkAsker: stubPortalAsker, ReworkTimeout: maxReworkTimeout + time.Second},
		"replay mode": {FixturesDir: dir, Mode: ModeReplay, ReworkAsker: stubPortalAsker, ReworkTimeout: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := StartEvalBridgeServer(context.Background(), opts)
			if err == nil {
				b.Close()
				t.Fatal("bridge started, want an error")
			}
			if !strings.Contains(err.Error(), "live rework") {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func postAutofillJSON(t *testing.T, url string, req autofill.Request) autofill.Result {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal autofill request: %v", err)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s: status=%d, want 200", url, resp.StatusCode)
	}
	var res autofill.Result
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatalf("decode /autofill response: %v", err)
	}
	return res
}

func TestBridgeRecordedReworkAskerSingleStepAndRejectedPreserved(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var calls atomic.Int32
	// Raw reply includes a valid set, a keep, a flag, and an unknown field ID ("ghost") that
	// ValidateReworkPromptContract would reject but autofill.Check must tally as Rejected.
	rawReply := `{"fields":[` +
		`{"id":"a0","action":"keep","reason":"already right"},` +
		`{"id":"a1","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"from bank"},` +
		`{"id":"a2","action":"flag","reason":"needs applicant"},` +
		`{"id":"ghost","action":"set","text":"Nope","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"hallucinated"}` +
		`]}`
	liveAsker := func(portal string) (autofill.Asker, error) {
		return func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
			calls.Add(1)
			return rawReply, nil
		}, nil
	}

	b, err := StartEvalBridgeServer(ctx, BridgeOptions{
		FixturesDir:   writeBridgeFixtures(t),
		Mode:          ModeLive,
		ReworkAsker:   liveAsker,
		ReworkTimeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	req := autofill.Request{
		V:   1,
		Job: autofill.Job{Company: "Acme", Title: "Engineer", URL: "https://boards.greenhouse.io/acme/jobs/1"},
		Fields: []autofill.Field{
			{ID: "a0", Label: "Primary language", Kind: "text", Value: []string{"Go"}, Fill: autofill.Fill{State: autofill.StateConfident, Key: "lang"}},
			{ID: "a1", Label: "How soon can you start?", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
			{ID: "a2", Label: "Desired salary", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
		},
		Bank: []autofill.Answer{
			{Key: "lang", Value: []string{"Go"}},
			{Key: "earliest start date", Value: []string{"Two weeks"}},
		},
	}

	browserRes := postAutofillJSON(t, b.AutofillURL+"?portal=greenhouse", req)
	if calls.Load() != 1 {
		t.Fatalf("live calls after browser pass = %d, want 1", calls.Load())
	}
	if len(browserRes.Fields) != 2 || browserRes.Kept != 1 || len(browserRes.Rejected) != 1 || browserRes.Rejected[0].ID != "ghost" {
		t.Fatalf("unexpected browser result: %+v", browserRes)
	}

	recorded := b.RecordedReworkAsker()
	ask, err := recorded("greenhouse")
	if err != nil {
		t.Fatalf("RecordedReworkAsker(greenhouse): %v", err)
	}
	scoredRes, err := autofill.Run(ctx, req, ask)
	if err != nil {
		t.Fatalf("autofill.Run with recorded asker: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("live calls after scoring pass = %d, want 1 (zero calls during scoring)", calls.Load())
	}
	if len(scoredRes.Fields) != 2 || scoredRes.Kept != 1 || len(scoredRes.Rejected) != 1 || scoredRes.Rejected[0].ID != "ghost" {
		t.Fatalf("scored result diverged from browser result: got %+v, want %+v", scoredRes, browserRes)
	}
}

func TestBridgeRecordedReworkAskerMultiStepReprefixingAndEvaluateAll(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var calls atomic.Int32
	// Step 1 returns a markdown-fenced JSON reply (with a valid set and an unknown ID);
	// Step 2 returns plain JSON (with a keep, a set, and a flag).
	step1Reply := "```json\n" +
		`{"fields":[` +
		`{"id":"a0","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"step 1 set"},` +
		`{"id":"bogus","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"unknown id"}` +
		`]}` + "\n```"
	step2Reply := `{"fields":[` +
		`{"id":"a0","action":"keep","reason":"already filled"},` +
		`{"id":"a1","action":"set","option_indexes":[1],"from":["relocate"],"basis":"bank","confidence":"high","reason":"step 2 set"},` +
		`{"id":"a2","action":"flag","reason":"needs applicant"}` +
		`]}`

	liveAsker := func(portal string) (autofill.Asker, error) {
		return func(_ context.Context, _, user string, _ json.RawMessage) (string, error) {
			n := calls.Add(1)
			if strings.Contains(user, "How soon can you start?") {
				return step1Reply, nil
			}
			if strings.Contains(user, "Open to relocation?") {
				return step2Reply, nil
			}
			t.Errorf("unexpected prompt on call %d for portal %q", n, portal)
			return `{"fields":[]}`, nil
		}, nil
	}

	b, err := StartEvalBridgeServer(ctx, BridgeOptions{
		FixturesDir:   writeBridgeFixtures(t),
		Mode:          ModeLive,
		ReworkAsker:   liveAsker,
		ReworkTimeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	bank := []autofill.Answer{
		{Key: "earliest start date", Labels: []string{"Earliest start date"}, Kind: "text", Value: []string{"Two weeks"}},
		{Key: "lang", Labels: []string{"Primary language"}, Kind: "text", Value: []string{"Go"}},
		{Key: "relocate", Labels: []string{"Open to relocation?"}, Kind: "select", Value: []string{"Yes"}},
	}
	step1Req := autofill.Request{
		V:   1,
		Job: autofill.Job{Company: "Acme", Title: "Engineer", URL: "https://wd5.myworkdayjobs.com/apply"},
		Fields: []autofill.Field{
			{ID: "a0", Label: "How soon can you start?", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
		},
		Bank: bank,
	}
	step2Req := autofill.Request{
		V:   1,
		Job: autofill.Job{Company: "Acme", Title: "Engineer", URL: "https://wd5.myworkdayjobs.com/apply"},
		Fields: []autofill.Field{
			{ID: "a0", Label: "Primary language", Kind: "text", Value: []string{"Go"}, Fill: autofill.Fill{State: autofill.StateConfident, Key: "lang"}},
			{ID: "a1", Label: "Open to relocation?", Kind: "select", Options: []string{"No", "Yes"}, Fill: autofill.Fill{State: autofill.StateNone}},
			{ID: "a2", Label: "Custom essay", Kind: "textarea", Fill: autofill.Fill{State: autofill.StateNone}},
		},
		Bank: bank,
	}

	// Simulate browser pass posting step 2 and step 1 (out of order to also verify ascending sort).
	_ = postAutofillJSON(t, b.AutofillURL+"?portal=workday&step=2", step2Req)
	_ = postAutofillJSON(t, b.AutofillURL+"?portal=workday&step=1", step1Req)
	if calls.Load() != 2 {
		t.Fatalf("live calls after 2-step browser pass = %d, want 2", calls.Load())
	}

	// Build merged multi-step payload and fixtures matching eval-runner.ts output ("s1_", "s2_").
	dir := t.TempDir()
	payloadsDir := filepath.Join(dir, "payloads")
	fixturesDir := filepath.Join(dir, "fixtures")
	if err := os.MkdirAll(payloadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fixturesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSON := func(path string, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	mergedReq := &autofill.Request{
		V:   1,
		Job: step1Req.Job,
		Fields: []autofill.Field{
			{ID: "s1_a0", Label: "How soon can you start?", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
			{ID: "s2_a0", Label: "Primary language", Kind: "text", Value: []string{"Go"}, Fill: autofill.Fill{State: autofill.StateConfident, Key: "lang"}},
			{ID: "s2_a1", Label: "Open to relocation?", Kind: "select", Options: []string{"No", "Yes"}, Fill: autofill.Fill{State: autofill.StateNone}},
			{ID: "s2_a2", Label: "Custom essay", Kind: "textarea", Fill: autofill.Fill{State: autofill.StateNone}},
		},
		Bank: bank,
	}
	embObs := []ObservedField{
		{Index: 0, Step: 1, WireID: "s1_a0", Label: "How soon can you start?", Name: "start", Kind: "text"},
		{Index: 1, Step: 2, WireID: "s2_a0", Label: "Primary language", Name: "lang", Kind: "text", Value: []string{"Go"}, Filled: true, FillState: "confident"},
		{Index: 2, Step: 2, WireID: "s2_a1", Label: "Open to relocation?", Name: "relocate", Kind: "select"},
		{Index: 3, Step: 2, WireID: "s2_a2", Label: "Custom essay", Name: "essay", Kind: "textarea"},
	}
	rewObs := []ObservedField{
		{Index: 0, Step: 1, WireID: "s1_a0", Label: "How soon can you start?", Name: "start", Kind: "text", Value: []string{"Two weeks"}, Filled: true, FillState: "review"},
		embObs[1],
		{Index: 2, Step: 2, WireID: "s2_a1", Label: "Open to relocation?", Name: "relocate", Kind: "select", Value: []string{"Yes"}, Filled: true, FillState: "review"},
		embObs[3],
	}
	localBank := map[string][]string{"earliest start date": {"Two weeks"}, "lang": {"Go"}, "relocate": {"Yes"}}

	writeJSON(filepath.Join(payloadsDir, "index.json"), PayloadIndex{
		Version: 1,
		Mode:    ModeLive,
		Portals: []PayloadIndexEntry{{Portal: "workday", PayloadFile: "workday.json", LabelsFile: "workday.labels.json"}},
	})
	writeJSON(filepath.Join(payloadsDir, "workday.json"), PortalPayload{
		Version:       1,
		Portal:        "workday",
		Mode:          ModeLive,
		Deterministic: StageOutput{Stage: StageDeterministic, Observed: embObs, Request: mergedReq, LocalBank: localBank},
		Embedding:     StageOutput{Stage: StageEmbedding, Observed: embObs, Request: mergedReq, LocalBank: localBank},
		Rework:        StageOutput{Stage: StageRework, PreApplyObserved: embObs, Observed: rewObs, LocalBank: localBank},
	})
	writeJSON(filepath.Join(fixturesDir, "workday.labels.json"), GroundTruthFile{
		Version: 1,
		Portal:  "workday",
		Fields: []FieldLabel{
			{MatchName: "start", MatchLabel: "How soon can you start?", Category: CategoryStandard, Expected: []string{"Two weeks"}, Step: 1, ExpectedStage: StageRework},
			{MatchName: "lang", MatchLabel: "Primary language", Category: CategoryStandard, Expected: []string{"Go"}, Step: 2, ExpectedStage: StageDeterministic},
			{MatchName: "relocate", MatchLabel: "Open to relocation?", Category: CategoryStandard, Expected: []string{"Yes"}, Step: 2, ExpectedStage: StageRework},
			{MatchName: "essay", MatchLabel: "Custom essay", Category: CategoryAbstain, Abstain: true, Step: 2},
		},
	})
	writeJSON(filepath.Join(fixturesDir, "eval-persona-bank.json"), PersonaBankFile{Version: 1})

	sc, err := EvaluateAll(ctx, Options{
		PayloadsDir: payloadsDir,
		FixturesDir: fixturesDir,
		Mode:        ModeLive,
		Asker:       b.RecordedReworkAsker(),
		Gate:        GateConfig{},
	})
	if err != nil {
		t.Fatalf("EvaluateAll with RecordedReworkAsker: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("live calls after EvaluateAll = %d, want 2 (zero calls during EvaluateAll)", calls.Load())
	}
	if len(sc.Portals) != 1 {
		t.Fatalf("got %d portals, want 1", len(sc.Portals))
	}
	rew := sc.Portals[0].Rework
	if rew.ProposalApplied != 2 || rew.ProposalKept != 1 || rew.ProposalFlagged != 1 || rew.ProposalRejected != 1 {
		t.Fatalf("unexpected proposal attribution: applied=%d kept=%d flagged=%d rejected=%d (want 2, 1, 1, 1)",
			rew.ProposalApplied, rew.ProposalKept, rew.ProposalFlagged, rew.ProposalRejected)
	}
}

func TestBridgeRecordedReworkAskerMissingPortalAndNilBridge(t *testing.T) {
	var nilBridge *EvalBridgeServer
	if _, err := nilBridge.RecordedReworkAsker()("workday"); err == nil || !strings.Contains(err.Error(), "no recorded rework reply") {
		t.Fatalf("nil bridge RecordedReworkAsker: want missing-portal error, got %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, err := StartEvalBridgeServer(ctx, BridgeOptions{
		FixturesDir:   writeBridgeFixtures(t),
		Mode:          ModeLive,
		ReworkAsker:   stubPortalAsker,
		ReworkTimeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	if _, err := b.RecordedReworkAsker()("missing-portal"); err == nil || !strings.Contains(err.Error(), "missing-portal") {
		t.Fatalf("RecordedReworkAsker(missing-portal): want error naming portal, got %v", err)
	}
}

func TestBridgeRecordedReworkAskerConcurrentRecording(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	b, err := StartEvalBridgeServer(ctx, BridgeOptions{
		FixturesDir:   writeBridgeFixtures(t),
		Mode:          ModeLive,
		ReworkAsker:   stubPortalAsker,
		ReworkTimeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	req := autofill.Request{
		V:      1,
		Job:    autofill.Job{Company: "Acme", Title: "Engineer"},
		Fields: []autofill.Field{{ID: "a0", Label: "Start", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}}},
	}

	var wg sync.WaitGroup
	for _, portal := range []string{"lever", "greenhouse", "ashby", "workday"} {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			_ = postAutofillJSON(t, b.AutofillURL+"?portal="+p+"&step=1", req)
			_ = postAutofillJSON(t, b.AutofillURL+"?portal="+p+"&step=2", req)
		}(portal)
	}
	wg.Wait()

	recorded := b.RecordedReworkAsker()
	for _, portal := range []string{"lever", "greenhouse", "ashby", "workday"} {
		ask, err := recorded(portal)
		if err != nil {
			t.Fatalf("RecordedReworkAsker(%s): %v", portal, err)
		}
		reply, err := ask(ctx, "", "", nil)
		if err != nil {
			t.Fatalf("ask(%s): %v", portal, err)
		}
		if reply != `{"fields":[]}` {
			t.Fatalf("portal %s merged empty reply = %q, want {\"fields\":[]}", portal, reply)
		}
	}
}

