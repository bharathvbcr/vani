package eval_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	if got := postStatus(t, bridge.SimilarURL, "", `{"texts":["a","b"],"split":1}`); got != http.StatusBadGateway {
		t.Errorf("oversized live reply: status=%d, want 502", got)
	}
}

func TestEvalBridgeLiveReworkExecutesAskerAndBlocksPIILeaks(t *testing.T) {
	var called int
	ask := func(_ context.Context, system, user string, schema json.RawMessage) (string, error) {
		called++
		if system == "" || user == "" || len(schema) == 0 {
			t.Errorf("expected non-empty system, user, and schema in live rework")
		}
		return `{"fields":[{"id":"a1","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"matches saved start date"}]}`, nil
	}
	persona := samplePersona()
	persona.PersonalValues = append(persona.PersonalValues, "SENTINEL-PII-TOKEN")
	bridge := startReplayBridge(t, eval.BridgeOptions{
		LiveRework:  true,
		ReworkAsker: ask,
		Persona:     persona,
	})

	// 1. Clean request reaches live asker and returns validated proposals.
	cleanReq := autofill.Request{
		V:   1,
		Job: autofill.Job{Company: "Acme", Title: "Staff Engineer", URL: "https://jobs.example.com/apply"},
		Fields: []autofill.Field{
			{ID: "a0", Label: "First Name", Kind: "text", ValueWithheld: true, Fill: autofill.Fill{State: autofill.StateConfident, Via: "autocomplete", Key: "first name"}},
			{ID: "a1", Label: "How soon could you join our team?", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone, Reason: "no_match"}},
		},
		Bank: []autofill.Answer{
			{Key: "first name", Labels: []string{"First Name"}, Kind: "text", ValueWithheld: true},
			{Key: "earliest start date", Labels: []string{"Earliest start date"}, Kind: "text", Value: []string{"Two weeks"}},
		},
	}
	rawClean, _ := json.Marshal(cleanReq)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Post(bridge.AutofillURL+"?portal=custom&step=1", "application/json", bytes.NewReader(rawClean))
	if err != nil {
		t.Fatalf("POST /autofill clean: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /autofill clean status=%d, want 200", resp.StatusCode)
	}
	if called != 1 {
		t.Fatalf("expected live asker to be called once, got %d", called)
	}

	// 2. Request leaking a persona PII value into UserPrompt is blocked before calling the live asker.
	leakyReq := cleanReq
	leakyReq.Fields = []autofill.Field{
		{ID: "a1", Label: "Custom note mentioning SENTINEL-PII-TOKEN", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
	}
	rawLeaky, _ := json.Marshal(leakyReq)
	if got := postStatus(t, bridge.AutofillURL+"?portal=custom&step=1", "", string(rawLeaky)); got != http.StatusBadRequest {
		t.Fatalf("POST /autofill leaky status=%d, want 400", got)
	}
	if called != 1 {
		t.Fatalf("live asker must not be called when PII leaks, calls=%d", called)
	}
}
