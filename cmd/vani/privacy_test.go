package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/track"
)

func testWordsPath(t *testing.T) string {
	t.Helper()
	cfg, err := config.Load(os.Getenv("VANI_CONFIG"))
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(track.Dir(cfg, os.Getenv("VANI_STATE_DIR")), track.WordsFile)
}

func TestDraftAndSuggestLoadIdentifyingWordsAndScrubPrompts(t *testing.T) {
	// 1. vani draft scrubs owner identifying words and email/phone from posting,
	// preserves company URLs, and refuses identifying questions with 0 turns.
	p := &draftLLM{text: "I want to build distributed inference systems at Modal."}
	draftSetup(t, `{"question":"Why Modal?","job":{"company":"Modal","title":"Engineer","description":"Build distributed inference systems.\nSigned in as Jordan Rivera (jordan@example.org).\nCall 415-555-0199.\nRead https://modal.example/blog."}}`, p, false)

	wordsPath := testWordsPath(t)
	if err := os.MkdirAll(filepath.Dir(wordsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wordsPath, []byte("Jordan Rivera\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, _ := mustCode(t, 0, "draft")
	if !strings.Contains(stdout, "distributed inference") {
		t.Fatalf("draft stdout = %q", stdout)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("got %d draft calls, want 1", len(p.reqs))
	}
	sent := p.reqs[0].Messages[0].Text()
	for _, leak := range []string{"Jordan Rivera", "jordan@example.org", "415-555-0199"} {
		if strings.Contains(sent, leak) {
			t.Errorf("vani draft prompt leaked %q:\n%s", leak, sent)
		}
	}
	if !strings.Contains(sent, "https://modal.example/blog") {
		t.Errorf("vani draft stripped ordinary company URL:\n%s", sent)
	}

	// Question naming the owner is refused before calling the LLM.
	p2 := &draftLLM{text: "should not be called"}
	draftInput = strings.NewReader(`{"question":"Why Modal, Jordan Rivera?","job":{"company":"Modal","title":"Engineer","description":"Build distributed inference systems."}}`)
	draftProvider = func(_ context.Context, _ *wired) (llm.Provider, error) { return p2, nil }
	stdout, _ = mustCode(t, 1, "draft")
	if !strings.Contains(stdout, `"not_drafted"`) || len(p2.reqs) != 0 {
		t.Fatalf("identifying draft question: stdout=%q reqs=%d", stdout, len(p2.reqs))
	}

	// 2. vani suggest pins identifying and personal fields without calling the
	// decision model or drafter, and scrubs posting lines before drafting.
	sp := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay", "Years of Go": "applicant_fact"}}
	req := `{"job":{"company":"Modal","title":"Engineer","description":"Build distributed inference systems.\nApplicant: Jordan Rivera\nContact ops@modal.example\nCall 415-555-0199\nDocs https://modal.example/docs"},
"fields":[
 {"id":"q1","label":"Why Modal?","kind":"textarea"},
 {"id":"q2","label":"Years of Go","kind":"text"},
 {"id":"q3","label":"Why Modal, Jordan Rivera?","kind":"textarea"},
 {"id":"q4","label":"Email address","kind":"text"}]}`
	suggestInput = strings.NewReader(req)
	draftProvider = func(_ context.Context, _ *wired) (llm.Provider, error) { return sp, nil }
	stdout, _ = mustCode(t, 0, "suggest")
	r := suggestOut(t, stdout)
	if r.Error != "" || len(r.Fields) != 4 {
		t.Fatalf("suggest reply = %+v", r)
	}
	if r.Fields[2].Status != "manual" || r.Fields[3].Status != "manual" {
		t.Errorf("personal/identifying fields not manual: q3=%+v q4=%+v", r.Fields[2], r.Fields[3])
	}
	allSuggest := strings.Join(append(append([]string{}, sp.classify...), sp.drafts...), "\n")
	for _, leak := range []string{"Jordan Rivera", "Email address", "ops@modal.example", "415-555-0199"} {
		if strings.Contains(allSuggest, leak) {
			t.Errorf("vani suggest leaked %q:\n%s", leak, allSuggest)
		}
	}
	if !strings.Contains(allSuggest, "https://modal.example/docs") {
		t.Errorf("vani suggest stripped ordinary company URL:\n%s", allSuggest)
	}
}

func TestDraftAndSuggestFailClosedOnUnreadableIdentifyingWords(t *testing.T) {
	p := &draftLLM{text: "should never run"}
	draftSetup(t, `{"question":"Why Modal?","job":{"company":"Modal","title":"Engineer","description":"Build distributed inference systems."}}`, p, false)

	// Place a directory where identifying-words.txt is expected so LoadWords fails.
	wordsPath := testWordsPath(t)
	_ = os.Remove(wordsPath)
	if err := os.MkdirAll(wordsPath, 0o700); err != nil {
		t.Fatal(err)
	}

	stdout, _ := mustCode(t, 1, "draft")
	if len(p.reqs) != 0 {
		t.Fatalf("vani draft called LLM despite unreadable identifying-words.txt: stdout=%q", stdout)
	}

	sp := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
	suggestInput = strings.NewReader(`{"job":{"company":"Modal","title":"Engineer","description":"Build distributed inference systems."},"fields":[{"id":"q1","label":"Why Modal?","kind":"textarea"}]}`)
	draftProvider = func(_ context.Context, _ *wired) (llm.Provider, error) { return sp, nil }
	stdout, _ = mustCode(t, 1, "suggest")
	if len(sp.classify) != 0 || len(sp.drafts) != 0 {
		t.Fatalf("vani suggest called LLM despite unreadable identifying-words.txt: stdout=%q", stdout)
	}
}
