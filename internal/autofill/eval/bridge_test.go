package eval_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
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
