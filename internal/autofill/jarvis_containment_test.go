package autofill

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Synthetic sentinels only: none is real personal data.
var jarvisTestContacts = map[string]string{
	"given_name":  "Zqjarvisgiven",
	"family_name": "Zqjarvisfamily",
	"email":       "zqjarvis@example.invalid",
	"phone":       "+1 555 019 8888",
	"city":        "Zqjarviscity",
	"country":     "Zqjarviscountry",
	"linkedin":    "https://www.linkedin.com/in/zqjarvislink",
	"github":      "zqjarvishandle",
	"website":     "https://zqjarvissite.example.invalid",
}

var jarvisTestSentinels = []string{
	"Zqjarvisgiven",
	"Zqjarvisfamily",
	"zqjarvis@example.invalid",
	"555 019 8888",
	"Zqjarviscity",
	"Zqjarviscountry",
	"zqjarvislink",
	"zqjarvishandle",
	"zqjarvissite",
}

func TestContactAnswersMapping(t *testing.T) {
	got := ContactAnswers(map[string]string{
		"given_name":  "Zqjarvisgiven",
		"family_name": "Zqjarvisfamily",
		"email":       "zqjarvis@example.invalid",
		"phone":       "+1 555 019 8888",
		"linkedin":    "https://www.linkedin.com/in/zqjarvislink",
		"city":        "   ", // whitespace-only is ignored
	})
	if len(got) != 5 {
		t.Fatalf("len = %d, want 5: %+v", len(got), got)
	}
	byKey := map[string]Answer{}
	for _, a := range got {
		byKey[a.Key] = a
	}
	if byKey["first name"].Kind != "text" || byKey["last name"].Kind != "text" ||
		byKey["email"].Kind != "email" || byKey["phone"].Kind != "tel" || byKey["linkedin"].Kind != "url" {
		t.Fatalf("unexpected mapping: %+v", byKey)
	}
}

func TestUserPromptAndCheckWithJarvisContacts(t *testing.T) {
	req := Request{
		V: 1,
		Job: Job{
			Company:     "Acme for Zqjarvisgiven",
			Title:       "Engineer (zqjarvishandle)",
			Description: "Build distributed systems.\nPrepared for Zqjarvisfamily.\nReach zqjarvis@example.invalid or https://www.linkedin.com/in/zqjarvislink.\nRemote friendly.",
			URL:         "https://boards.example.invalid/acme/1",
		},
		Fields: []Field{
			{ID: "a0", Label: "Welcome back, Zqjarvisgiven! Confirm role?", Kind: "text", Fill: Fill{State: StateNone}},
			{ID: "a1", Label: "Select profile", Kind: "select", Options: []string{"Primary (zqjarvishandle)", "Other"}, Fill: Fill{State: StateNone}},
			{ID: "a2", Label: "Notes", Kind: "text", Value: []string{"Contact Zqjarvisfamily for details"}, Fill: Fill{State: StateTyped}},
			{ID: "a3", Label: "Office preference", Kind: "text", Value: []string{"Zqjarviscity"}, Fill: Fill{State: StateTyped}},
			{ID: "a4", Label: "Region", Kind: "text", Value: []string{"Zqjarviscountry"}, Fill: Fill{State: StateTyped}},
			{ID: "a5", Label: "Portfolio link", Kind: "text", Value: []string{"https://www.linkedin.com/in/zqjarvislink"}, Fill: Fill{State: StateTyped}},
			{ID: "a6", Label: "Personal link", Kind: "text", Value: []string{"https://zqjarvissite.example.invalid"}, Fill: Fill{State: StateTyped}},
			{ID: "a7", Label: "Notification target", Kind: "text", Value: []string{"zqjarvis@example.invalid"}, Fill: Fill{State: StateTyped}},
			{ID: "a8", Label: "Callback", Kind: "text", Value: []string{"+1 555 019 8888"}, Fill: Fill{State: StateTyped}},
			{ID: "a9", Label: "Years of Go", Kind: "text", Value: []string{"7"}, Fill: Fill{State: StateConfident, Key: "years of go"}},
		},
		Bank: []Answer{
			{Key: "years of go", Labels: []string{"Years of Go"}, Value: []string{"7"}, Kind: "text"},
			{Key: "referral note", Labels: []string{"Referral note"}, Value: []string{"Referred by Zqjarvisgiven"}, Kind: "text"},
		},
	}

	// Verify wire request validates with DisallowUnknownFields and holds no Jarvis contact keys in Bank.
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Request
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&decoded); err != nil {
		t.Fatalf("decode with DisallowUnknownFields: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}

	extra := ContactAnswers(jarvisTestContacts)
	prompt, err := UserPrompt(decoded, extra...)
	if err != nil {
		t.Fatal(err)
	}
	lowerPrompt := strings.ToLower(prompt)
	for _, s := range jarvisTestSentinels {
		if strings.Contains(lowerPrompt, strings.ToLower(s)) {
			t.Errorf("prompt leaked Jarvis-only sentinel %q", s)
		}
	}

	const open, shut = "<page>\n", "</page>"
	var got promptPage
	if err := json.Unmarshal([]byte(prompt[strings.Index(prompt, open)+len(open):strings.LastIndex(prompt, shut)]), &got); err != nil {
		t.Fatalf("unmarshal prompt page: %v", err)
	}
	if got.Posting.Company != "" || got.Posting.Title != "" || got.Posting.Description != "Build distributed systems.\nRemote friendly." {
		t.Errorf("unexpected scrubbed posting: %+v", got.Posting)
	}

	// Synthesized Jarvis contacts must never enter saved_answers.
	if len(got.Bank) != 2 {
		t.Fatalf("saved_answers len = %d, want 2: %+v", len(got.Bank), got.Bank)
	}
	for _, a := range got.Bank {
		if a.Key == "referral note" && (!a.Withheld || len(a.Value) != 0) {
			t.Errorf("referral note should be withheld: %+v", a)
		}
		if a.Key == "years of go" && (a.Withheld || len(a.Value) != 1 || a.Value[0] != "7") {
			t.Errorf("years of go should remain intact: %+v", a)
		}
	}

	// Omitted fields (a0, a1) must be absent; a2..a8 withheld; a9 intact.
	if len(got.Fields) != 8 {
		t.Fatalf("fields len = %d, want 8: %+v", len(got.Fields), got.Fields)
	}
	for _, f := range got.Fields {
		if f.ID == "a0" || f.ID == "a1" {
			t.Errorf("omitted field %s reached prompt", f.ID)
		}
		if f.ID == "a9" {
			if f.Withheld || len(f.Value) != 1 || f.Value[0] != "7" {
				t.Errorf("non-personal field a9 altered: %+v", f)
			}
			continue
		}
		if !f.Withheld || len(f.Value) != 0 {
			t.Errorf("field %s should be withheld: %+v", f.ID, f)
		}
	}

	// Check must reject proposals referencing an omitted field or a Jarvis-only key not in req.Bank.
	res, err := Check(decoded, `{"fields":[
		{"id":"a0","action":"flag","reason":"confirm"},
		{"id":"a9","action":"set","from":["first name"],"basis":"bank","reason":"use jarvis key"}
	]}`, extra...)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fields) != 0 || len(res.Rejected) != 2 {
		t.Fatalf("expected both proposals rejected, got fields=%+v rejected=%+v", res.Fields, res.Rejected)
	}

	// Run forwards extra to UserPrompt, Check, and Withheld.
	runRes, err := Run(context.Background(), decoded, func(_ context.Context, _, user string, _ json.RawMessage) (string, error) {
		for _, s := range jarvisTestSentinels {
			if strings.Contains(strings.ToLower(user), strings.ToLower(s)) {
				t.Errorf("Run prompt leaked %q", s)
			}
		}
		return `{"fields":[]}`, nil
	}, extra...)
	if err != nil {
		t.Fatal(err)
	}
	// Withheld count: 1 bank answer (referral note) + 2 omitted fields (a0, a1) + 7 withheld fields (a2..a8) = 10.
	if runRes.Withheld != 10 {
		t.Errorf("Withheld = %d, want 10", runRes.Withheld)
	}
}

func TestJarvisCityCountryParityWithExtension(t *testing.T) {
	req := Request{
		V:   1,
		Job: Job{Company: "Acme", Title: "Engineer", Description: "Based in Zqjarviscity."},
		Fields: []Field{
			{ID: "a0", Label: "Preferred office", Kind: "select", Options: []string{"Zqjarviscity", "Remote"}, Value: []string{"Remote"}, Fill: Fill{State: StateTyped}},
			{ID: "a1", Label: "Hub", Kind: "text", Value: []string{"Zqjarviscity"}, Fill: Fill{State: StateTyped}},
		},
		Bank: []Answer{{Key: "years of go", Labels: []string{"Years of Go"}, Value: []string{"7"}, Kind: "text"}},
	}
	extra := ContactAnswers(map[string]string{"city": "Zqjarviscity", "country": "Zqjarviscountry"})
	prompt, err := UserPrompt(req, extra...)
	if err != nil {
		t.Fatal(err)
	}
	const open, shut = "<page>\n", "</page>"
	var got promptPage
	if err := json.Unmarshal([]byte(prompt[strings.Index(prompt, open)+len(open):strings.LastIndex(prompt, shut)]), &got); err != nil {
		t.Fatalf("unmarshal prompt page: %v", err)
	}
	if len(got.Fields) != 2 {
		t.Fatalf("fields len = %d, want 2", len(got.Fields))
	}
	if got.Fields[0].Withheld || len(got.Fields[0].Value) != 1 || got.Fields[0].Value[0] != "Remote" {
		t.Errorf("a0 should keep Remote value: %+v", got.Fields[0])
	}
	if !got.Fields[1].Withheld || len(got.Fields[1].Value) != 0 {
		t.Errorf("a1 holding Jarvis city should be withheld: %+v", got.Fields[1])
	}
}
