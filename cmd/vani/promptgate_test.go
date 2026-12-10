package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/track"
)

func TestCLIDraftAndSuggestEnforcePromptGateAndScrubber(t *testing.T) {
	// 1. Draft refuses personal/contact questions before building a provider.
	for _, q := range []string{"Email address", "GitHub URL", "Reach me at ada@example.test"} {
		p := &draftLLM{text: "should not be called"}
		draftSetup(t, `{"question":"`+q+`","job":{"company":"Modal","title":"Engineer","description":"Latency matters."}}`, p, true)
		builds := countProviderBuilds(t)
		stdout, _ := mustCode(t, 1, "draft")
		r := draftOut(t, stdout)
		if r.Code != "not_drafted" || r.Draft != "" {
			t.Errorf("draft %q: reply = %+v, want not_drafted", q, r)
		}
		if len(p.reqs) != 0 || *builds != 0 {
			t.Errorf("draft %q: %d turns, %d provider builds", q, len(p.reqs), *builds)
		}
	}

	// 2. Draft scrubs identifying-words.txt, bank headers, emails, and phones from posting lines.
	p := &draftLLM{text: "I want to build reliable latency tooling at Modal."}
	kb := defaultDraftKB()
	draftSetupKB(t, "", p, kb)
	tracksDir := filepath.Join(os.Getenv("VANI_STATE_DIR"), "tracks")
	if err := os.MkdirAll(tracksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tracksDir, track.WordsFile), []byte("Zephyrnet\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	draftInput = strings.NewReader(`{"question":"Why Modal?","job":{"company":"Modal","title":"Engineer","description":"Latency matters.\nCareers: https://modal.com/careers\nSigned in: ada@example.test\nCall +1 555-010-0199\nSecret: Zephyrnet"}}`)
	mustCode(t, 0, "draft")
	if len(p.reqs) != 1 {
		t.Fatalf("got %d draft turns, want 1", len(p.reqs))
	}
	sent := p.reqs[0].Messages[0].Text()
	for _, leak := range []string{"ada@example.test", "555-010-0199", "Zephyrnet"} {
		if strings.Contains(sent, leak) {
			t.Errorf("CLI draft prompt leaked %q", leak)
		}
	}
	if !strings.Contains(sent, "https://modal.com/careers") {
		t.Errorf("CLI draft prompt dropped company URL:\n%s", sent)
	}

	// 3. Suggest pins personal/contact/owner-word fields before triage and scrubs posting lines.
	sp := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
	suggestSetup(t, "", sp)
	tracksDir = filepath.Join(os.Getenv("VANI_STATE_DIR"), "tracks")
	if err := os.MkdirAll(tracksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tracksDir, track.WordsFile), []byte("Zephyrnet\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	suggestInput = strings.NewReader(`{"job":{"company":"Modal","title":"Engineer","description":"Build the fastest serverless GPU platform for inference workloads.\nSigned in: ada@example.test\nOwner: Zephyrnet\nhttps://modal.com/careers"},
"fields":[
 {"id":"q1","label":"Why Modal?","kind":"textarea"},
 {"id":"q2","label":"GitHub URL","kind":"text"},
 {"id":"q3","label":"Email address","kind":"text"},
 {"id":"q4","label":"Select one","kind":"choice","options":["ada@example.test","Other"]},
 {"id":"q5","label":"Tell us about Zephyrnet","kind":"text"}]}`)
	draftProvider = func(context.Context, *wired) (llm.Provider, error) { return sp, nil }
	stdout, _ := mustCode(t, 0, "suggest")
	sr := suggestOut(t, stdout)
	if sr.Error != "" || len(sr.Fields) != 5 {
		t.Fatalf("suggest reply = %+v", sr)
	}
	if sr.Fields[0].Status != "drafted" {
		t.Errorf("q1 = %+v, want drafted", sr.Fields[0])
	}
	for _, f := range sr.Fields[1:] {
		if f.Status != "manual" || f.Draft != "" || f.Choice != "" {
			t.Errorf("pinned %s = %+v, want manual", f.ID, f)
		}
	}
	if len(sp.classify) != 1 || len(sp.drafts) != 1 {
		t.Errorf("got %d classify and %d draft turns, want 1 and 1", len(sp.classify), len(sp.drafts))
	}
	for _, m := range append(append([]string{}, sp.classify...), sp.drafts...) {
		for _, leak := range []string{"GitHub", "Email", "ada@example.test", "Zephyrnet"} {
			if strings.Contains(m, leak) {
				t.Errorf("suggest model payload leaked %q", leak)
			}
		}
	}
}
