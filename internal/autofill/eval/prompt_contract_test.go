package eval_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

func TestValidateReworkPromptContractAndReplayPortalAsker(t *testing.T) {
	payload, _ := samplePayloadAndTruth()
	req := *payload.Embedding.Request
	user, err := autofill.UserPrompt(req)
	if err != nil {
		t.Fatalf("UserPrompt: %v", err)
	}
	reply := `{"fields":[
		{"id":"a0","action":"keep","reason":"already filled"},
		{"id":"a3","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"matches saved start date"}
	]}`

	// Valid system, user, and schema pass both direct validation and ReplayPortalAsker.
	if err := eval.ValidateReworkPromptContract(autofill.SystemPrompt, user, autofill.Schema, reply, &req); err != nil {
		t.Fatalf("expected valid prompt contract to pass, got: %v", err)
	}
	askerFn := eval.ReplayPortalAsker(eval.ReplayReworkFile{
		Version: 1,
		Portals: map[string]json.RawMessage{"workday": json.RawMessage(reply)},
	})
	ask, err := askerFn("workday")
	if err != nil {
		t.Fatalf("ReplayPortalAsker: %v", err)
	}
	got, err := ask(context.Background(), autofill.SystemPrompt, user, autofill.Schema)
	if err != nil || got != reply {
		t.Fatalf("ReplayPortalAsker valid call: got=%q err=%v", got, err)
	}

	// Adversarial / malformed cases must fail closed.
	cases := []struct {
		name   string
		system string
		user   string
		schema json.RawMessage
		want   string
	}{
		{"empty system", "", user, autofill.Schema, "system prompt is empty"},
		{"system missing withheld directive", strings.ReplaceAll(autofill.SystemPrompt, `"value_withheld"`, `"redacted"`), user, autofill.Schema, "missing required directive"},
		{"empty user", autofill.SystemPrompt, "", autofill.Schema, "user prompt is empty"},
		{"user missing page block", autofill.SystemPrompt, "Review this form.", autofill.Schema, "untrusted framing markers"},
		{"user malformed json", autofill.SystemPrompt, strings.Replace(user, `"today"`, `{bad`, 1), autofill.Schema, "malformed <page> json"},
		{"user missing replay field id", autofill.SystemPrompt, strings.ReplaceAll(user, `"a3"`, `"a99"`), autofill.Schema, `missing field id "a3"`},
		{"user missing replay bank key", autofill.SystemPrompt, strings.ReplaceAll(user, `"earliest start date"`, `"other key"`), autofill.Schema, `missing bank key "earliest start date"`},
		{"empty schema", autofill.SystemPrompt, user, nil, "schema is empty"},
		{"malformed schema", autofill.SystemPrompt, user, json.RawMessage(`{bad`), "invalid schema json"},
		{"schema missing action enum", autofill.SystemPrompt, user, json.RawMessage(`{"type":"object","required":["fields"],"properties":{"fields":{"type":"array","items":{"type":"object","required":["id","action","reason"],"properties":{"action":{"type":"string","enum":["keep","set"]}}}}}}`), `schema action enum missing "flag"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ask(context.Background(), tc.system, tc.user, tc.schema); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ReplayPortalAsker(%s): want error containing %q, got %v", tc.name, tc.want, err)
			}
		})
	}
}

func TestEvalBridgeLiveReworkAskerInvokedInLiveMode(t *testing.T) {
	called := 0
	var gotPortal, gotSystem, gotUser string
	var gotSchema json.RawMessage

	bridge := startReplayBridge(t, eval.BridgeOptions{
		Mode:          eval.ModeLive,
		ReworkTimeout: time.Minute,
		ReworkAsker: func(portal string) (autofill.Asker, error) {
			gotPortal = portal
			return func(_ context.Context, system, user string, schema json.RawMessage) (string, error) {
				called++
				gotSystem, gotUser, gotSchema = system, user, schema
				return `{"fields":[{"id":"a1","action":"set","text":"Two weeks","from":["earliest start date"],"basis":"bank","confidence":"high","reason":"live model proposal"}]}`, nil
			}, nil
		},
	})

	req := autofill.Request{
		V:   1,
		Job: autofill.Job{Company: "Acme", Title: "Staff Engineer", URL: "https://example.invalid/apply"},
		Fields: []autofill.Field{
			{ID: "a1", Label: "How soon could you join our team?", Kind: "text", Fill: autofill.Fill{State: autofill.StateNone}},
		},
		Bank: []autofill.Answer{
			{Key: "earliest start date", Labels: []string{"Earliest start date"}, Kind: "text", Value: []string{"Two weeks"}},
		},
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Post(bridge.AutofillURL+"?portal=custom-live-portal", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("POST /autofill: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}
	if called != 1 || gotPortal != "custom-live-portal" {
		t.Fatalf("expected live ReworkAsker called once for custom-live-portal, got called=%d portal=%q", called, gotPortal)
	}
	if gotSystem == "" || !strings.Contains(gotUser, `"a1"`) || len(gotSchema) == 0 {
		t.Fatalf("live ReworkAsker did not receive full system/user/schema inputs")
	}
}
