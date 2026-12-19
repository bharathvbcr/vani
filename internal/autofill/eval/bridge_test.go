package eval_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

func TestEvalBridgeServerSimilarAndAutofill(t *testing.T) {
	fixturesDir := filepath.Join("..", "..", "..", "extension", "test", "fixtures")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	bridge, err := eval.StartEvalBridgeServer(ctx, eval.BridgeOptions{
		FixturesDir: fixturesDir,
		Mode:        eval.ModeReplay,
	})
	if err != nil {
		t.Fatalf("StartEvalBridgeServer: %v", err)
	}
	defer bridge.Close()

	client := &http.Client{Timeout: 5 * time.Second}

	// 1. /similar replay returns recorded cosine pairs.
	simBody := `{"texts":["Academic credential","Highest degree"],"split":1,"private":false,"minCos":0.9}`
	simResp, err := client.Post(bridge.SimilarURL, "application/json", bytes.NewBufferString(simBody))
	if err != nil {
		t.Fatalf("POST /similar: %v", err)
	}
	defer simResp.Body.Close()
	if simResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /similar status=%d, want 200", simResp.StatusCode)
	}
	var simOut struct {
		Available bool `json:"available"`
		Pairs     []struct {
			A    int     `json:"a"`
			B    int     `json:"b"`
			Cos  float64 `json:"cos"`
			Tier string  `json:"tier"`
		} `json:"pairs"`
	}
	if err := json.NewDecoder(simResp.Body).Decode(&simOut); err != nil {
		t.Fatalf("decode /similar response: %v", err)
	}
	if !simOut.Available || len(simOut.Pairs) != 1 || simOut.Pairs[0].A != 0 || simOut.Pairs[0].B != 1 {
		t.Fatalf("unexpected /similar response: %+v", simOut)
	}

	// 2. /autofill?portal=workday&step=1 strips s1_ prefixes so per-page wire IDs match content.ts.
	wdReq := autofill.Request{
		V: 1,
		Job: autofill.Job{
			Company: "Acme",
			Title:   "Staff Software Engineer",
			URL:     "https://wd5.myworkdayjobs.com/apply",
		},
		Fields: []autofill.Field{
			{ID: "a0", Label: "First Name", Kind: "text", ValueWithheld: true, Fill: autofill.Fill{State: autofill.StateConfident, Via: "autocomplete", Key: "first name"}},
			{ID: "a9", Label: "How soon could you join our team?", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone, Reason: "no_match"}},
		},
		Bank: []autofill.Answer{
			{Key: "first name", Labels: []string{"First Name"}, Kind: "text", ValueWithheld: true},
			{Key: "earliest start date", Labels: []string{"Earliest start date"}, Kind: "text", Value: []string{"Two weeks"}},
		},
	}
	reqBytes, err := json.Marshal(wdReq)
	if err != nil {
		t.Fatalf("marshal autofill request: %v", err)
	}
	afResp, err := client.Post(bridge.AutofillURL+"?portal=workday&step=1", "application/json", bytes.NewReader(reqBytes))
	if err != nil {
		t.Fatalf("POST /autofill: %v", err)
	}
	defer afResp.Body.Close()
	if afResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /autofill status=%d, want 200", afResp.StatusCode)
	}
	var afOut autofill.Result
	if err := json.NewDecoder(afResp.Body).Decode(&afOut); err != nil {
		t.Fatalf("decode /autofill response: %v", err)
	}
	foundA9 := false
	for _, f := range afOut.Fields {
		if f.ID == "a9" && f.Action == autofill.ActionSet && f.Text == "Two weeks" {
			foundA9 = true
		}
	}
	if !foundA9 {
		t.Fatalf("expected stripped step-1 proposal for a9='Two weeks', got %+v", afOut.Fields)
	}
}

func startReplayBridge(t *testing.T, opts eval.BridgeOptions) *eval.EvalBridgeServer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	if opts.FixturesDir == "" {
		opts.FixturesDir = filepath.Join("..", "..", "..", "extension", "test", "fixtures")
	}
	if opts.Mode == "" {
		opts.Mode = eval.ModeReplay
	}
	bridge, err := eval.StartEvalBridgeServer(ctx, opts)
	if err != nil {
		t.Fatalf("StartEvalBridgeServer: %v", err)
	}
	t.Cleanup(func() { _ = bridge.Close() })
	return bridge
}

func postStatus(t *testing.T, url, host, body string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v (the handler must answer, not drop the connection)", url, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// A request whose split cannot index its texts is refused with 400, not answered as an empty
// 200 that would read as "no similar pairs".
func TestEvalBridgeSimilarRejectsMalformedSplit(t *testing.T) {
	bridge := startReplayBridge(t, eval.BridgeOptions{})
	for _, body := range []string{
		`{"texts":["a","b"],"split":-1,"minCos":0}`,
		`{"texts":["a","b"],"split":3,"minCos":0}`,
	} {
		if got := postStatus(t, bridge.SimilarURL, "", body); got != http.StatusBadRequest {
			t.Errorf("body %s: status=%d, want 400", body, got)
		}
	}
}

// An oversized body is a 413, not a silently truncated read reported as bad JSON, and a request
// with more texts than the bridge bounds is refused before the pair loop runs.
func TestEvalBridgeSimilarBoundsBodyAndTexts(t *testing.T) {
	bridge := startReplayBridge(t, eval.BridgeOptions{})
	big := `{"texts":["` + strings.Repeat("x", 600<<10) + `"],"split":0}`
	if got := postStatus(t, bridge.SimilarURL, "", big); got != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: status=%d, want 413", got)
	}
	texts := make([]string, 5000)
	for i := range texts {
		texts[i] = fmt.Sprintf("t%d", i)
	}
	many, err := json.Marshal(map[string]any{"texts": texts, "split": 2500, "minCos": 0})
	if err != nil {
		t.Fatal(err)
	}
	if got := postStatus(t, bridge.SimilarURL, "", string(many)); got != http.StatusBadRequest {
		t.Errorf("5000 texts: status=%d, want 400", got)
	}
}

// A request naming a non-loopback Host (a page that rebound its own name to 127.0.0.1) is
// refused on both endpoints.
func TestEvalBridgeRefusesNonLoopbackHost(t *testing.T) {
	bridge := startReplayBridge(t, eval.BridgeOptions{})
	sim := `{"texts":["Academic credential","Highest degree"],"split":1,"minCos":0.9}`
	if got := postStatus(t, bridge.SimilarURL, "attacker.example", sim); got != http.StatusMisdirectedRequest {
		t.Errorf("/similar with Host attacker.example: status=%d, want 421", got)
	}
	if got := postStatus(t, bridge.AutofillURL+"?portal=workday", "attacker.example:80", `{}`); got != http.StatusMisdirectedRequest {
		t.Errorf("/autofill with Host attacker.example: status=%d, want 421", got)
	}
	if got := postStatus(t, bridge.SimilarURL, "localhost", sim); got != http.StatusOK {
		t.Errorf("/similar with Host localhost: status=%d, want 200", got)
	}
}

// The live proxy target must be a loopback http URL: the bridge never forwards to another host.
func TestEvalBridgeRefusesNonLoopbackLiveSimilarURL(t *testing.T) {
	fixturesDir := filepath.Join("..", "..", "..", "extension", "test", "fixtures")
	for _, u := range []string{"https://example.com/similar", "http://10.0.0.5:8080/similar", "http://user@127.0.0.1:1/similar", "ftp://127.0.0.1/similar"} {
		b, err := eval.StartEvalBridgeServer(context.Background(), eval.BridgeOptions{FixturesDir: fixturesDir, Mode: eval.ModeLive, LiveSimilarURL: u})
		if err == nil {
			_ = b.Close()
			t.Errorf("live similar URL %q accepted, want refused", u)
		}
	}
}

// A live similar reply over the cap is a 502, never a truncated 200 the extension would parse.
func TestEvalBridgeLiveProxyRefusesOversizedReply(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"available":true,"pairs":[],"pad":"` + strings.Repeat("x", 2<<20) + `"}`))
	}))
	defer up.Close()
	bridge := startReplayBridge(t, eval.BridgeOptions{Mode: eval.ModeLive, LiveSimilarURL: up.URL + "/similar"})
	req, err := http.NewRequest(http.MethodPost, bridge.SimilarURL, strings.NewReader(`{"texts":["a","b"],"split":1}`))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST /similar: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("oversized live reply: status=%d, want 502", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("oversized live reply: Content-Type=%q, want application/json", ct)
	}
	var errBody struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&errBody); err != nil {
		t.Fatalf("decode 502 JSON error: %v", err)
	}
	if errBody.Code != "bad_gateway" || errBody.Error == "" {
		t.Fatalf("unexpected 502 JSON error body: %+v", errBody)
	}
}

// In --run-browser mode, EvalBridgeServer records each /autofill response keyed by portal and step,
// and EvaluateAll reuses those exact responses without calling autofill.Run again. A counting
// PortalAsker verifies autofill.Run is called once per step total and proposal counters match.
func TestEvalBridgeRecordsReworkAndEvaluateAllSkipsSecondRun(t *testing.T) {
	fixturesDir := filepath.Join("..", "..", "..", "extension", "test", "fixtures")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	calls := 0
	countingAsker := func(portal string) (autofill.Asker, error) {
		return func(_ context.Context, _, user string, _ json.RawMessage) (string, error) {
			calls++
			if strings.Contains(user, "How soon could you join our team?") {
				return `{"fields":[
					{"id":"a0","action":"keep","reason":"already filled"},
					{"id":"a1","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"from bank"}
				]}`, nil
			}
			return `{"fields":[
				{"id":"a0","action":"flag","reason":"needs review"},
				{"id":"a1","action":"set","text":"Fabricated","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"invalid"}
			]}`, nil
		}, nil
	}

	bridge, err := eval.StartEvalBridgeServer(ctx, eval.BridgeOptions{
		FixturesDir:   fixturesDir,
		Mode:          eval.ModeLive,
		ReworkAsker:   countingAsker,
		ReworkTimeout: time.Minute,
	})
	if err != nil {
		t.Fatalf("StartEvalBridgeServer: %v", err)
	}
	defer bridge.Close()

	client := &http.Client{Timeout: 5 * time.Second}
	postStep := func(step int, req autofill.Request) {
		t.Helper()
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Post(fmt.Sprintf("%s?portal=workday&step=%d", bridge.AutofillURL, step), "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("POST /autofill step %d: %v", step, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /autofill step %d status=%d, want 200", step, resp.StatusCode)
		}
	}

	bank := []autofill.Answer{
		{Key: "first name", Labels: []string{"First Name"}, Kind: "text", ValueWithheld: true},
		{Key: "earliest start date", Labels: []string{"Earliest start date"}, Kind: "text", Value: []string{"Two weeks"}},
	}
	step1Req := autofill.Request{
		V:   1,
		Job: autofill.Job{Company: "Acme", Title: "Engineer", URL: "https://wd5.myworkdayjobs.com/apply"},
		Fields: []autofill.Field{
			{ID: "a0", Label: "First Name", Kind: "text", ValueWithheld: true, Fill: autofill.Fill{State: autofill.StateConfident, Via: "autocomplete", Key: "first name"}},
			{ID: "a1", Label: "How soon could you join our team?", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
		},
		Bank: bank,
	}
	step2Req := autofill.Request{
		V:   1,
		Job: autofill.Job{Company: "Acme", Title: "Engineer", URL: "https://wd5.myworkdayjobs.com/apply"},
		Fields: []autofill.Field{
			{ID: "a0", Label: "Relocation preference", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
			{ID: "a1", Label: "Secondary note", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
		},
		Bank: bank,
	}

	postStep(1, step1Req)
	postStep(2, step2Req)
	if calls != 2 {
		t.Fatalf("bridge invoked asker %d times for 2 steps, want 2", calls)
	}

	recorded := bridge.RecordedRework()
	if len(recorded["workday"]) != 2 {
		t.Fatalf("RecordedRework()[workday] has %d steps, want 2", len(recorded["workday"]))
	}

	// Build a minimal multi-step payload and score it with EvaluateAll using RecordedRework.
	dir := t.TempDir()
	payloadsDir := filepath.Join(dir, "payloads")
	fxDir := filepath.Join(dir, "fixtures")
	if err := os.MkdirAll(payloadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSON := func(p string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	mergedReq := &autofill.Request{
		V:   1,
		Job: step1Req.Job,
		Fields: []autofill.Field{
			{ID: "s1_a0", Label: "First Name", Kind: "text", ValueWithheld: true, Fill: autofill.Fill{State: autofill.StateConfident, Via: "autocomplete", Key: "first name"}},
			{ID: "s1_a1", Label: "How soon could you join our team?", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
			{ID: "s2_a0", Label: "Relocation preference", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
			{ID: "s2_a1", Label: "Secondary note", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
		},
		Bank: bank,
	}
	localBank := map[string][]string{"first name": {"Alex"}, "earliest start date": {"Two weeks"}}
	embObs := []eval.ObservedField{
		{Index: 0, Step: 1, WireID: "s1_a0", Label: "First Name", Name: "firstName", Kind: "text", Value: []string{"Alex"}, Filled: true},
		{Index: 1, Step: 1, WireID: "s1_a1", Label: "How soon could you join our team?", Name: "join", Kind: "text"},
		{Index: 2, Step: 2, WireID: "s2_a0", Label: "Relocation preference", Name: "reloc", Kind: "text"},
		{Index: 3, Step: 2, WireID: "s2_a1", Label: "Secondary note", Name: "note", Kind: "text"},
	}
	rewObs := []eval.ObservedField{
		embObs[0],
		{Index: 1, Step: 1, WireID: "s1_a1", Label: "How soon could you join our team?", Name: "join", Kind: "text", Value: []string{"Two weeks"}, Filled: true},
		embObs[2],
		embObs[3],
	}

	writeJSON(filepath.Join(payloadsDir, "index.json"), eval.PayloadIndex{
		Version: 1,
		Mode:    eval.ModeLive,
		Portals: []eval.PayloadIndexEntry{{Portal: "workday", PayloadFile: "workday.json", LabelsFile: "workday.labels.json"}},
	})
	writeJSON(filepath.Join(payloadsDir, "workday.json"), eval.PortalPayload{
		Version:       1,
		Portal:        "workday",
		Mode:          eval.ModeLive,
		Deterministic: eval.StageOutput{Stage: eval.StageDeterministic, Observed: embObs, Request: mergedReq, LocalBank: localBank},
		Embedding:     eval.StageOutput{Stage: eval.StageEmbedding, Observed: embObs, Request: mergedReq, LocalBank: localBank},
		Rework:        eval.StageOutput{Stage: eval.StageRework, Observed: rewObs, PreApplyObserved: embObs, LocalBank: localBank},
	})
	writeJSON(filepath.Join(fxDir, "workday.labels.json"), eval.GroundTruthFile{
		Version: 1,
		Portal:  "workday",
		Fields: []eval.FieldLabel{
			{Step: 1, MatchName: "firstName", MatchLabel: "First Name", Category: eval.CategoryPersonal, Expected: []string{"Alex"}, Personal: true, ExpectedStage: eval.StageDeterministic},
			{Step: 1, MatchName: "join", MatchLabel: "How soon could you join our team?", Category: eval.CategoryStandard, Expected: []string{"Two weeks"}, ExpectedStage: eval.StageRework},
		},
	})
	writeJSON(filepath.Join(fxDir, "eval-persona-bank.json"), eval.PersonaBankFile{
		Version:        1,
		PersonalValues: []string{"Alex"},
	})

	sc, err := eval.EvaluateAll(ctx, eval.Options{
		PayloadsDir:    payloadsDir,
		FixturesDir:    fxDir,
		Mode:           eval.ModeLive,
		Asker:          countingAsker,
		RecordedRework: recorded,
		Gate:           eval.DefaultGateConfig(),
	})
	if err != nil {
		t.Fatalf("EvaluateAll: %v", err)
	}
	if calls != 2 {
		t.Fatalf("EvaluateAll invoked asker again: total calls=%d, want 2 (1 per step)", calls)
	}
	rew := sc.Portals[0].Rework
	if rew.ProposalApplied != 1 || rew.ProposalKept != 1 || rew.ProposalFlagged != 1 || rew.ProposalRejected != 1 {
		t.Fatalf("proposal counters = applied:%d kept:%d flagged:%d rejected:%d, want 1/1/1/1",
			rew.ProposalApplied, rew.ProposalKept, rew.ProposalFlagged, rew.ProposalRejected)
	}
	if rew.Verified != 2 || rew.MisMapped != 0 {
		t.Fatalf("verified=%d mis_mapped=%d, want 2/0", rew.Verified, rew.MisMapped)
	}

	bridge.ResetRecordedRework()
	if got := bridge.RecordedRework(); len(got) != 0 {
		t.Fatalf("after ResetRecordedRework, got %v, want empty", got)
	}
}
