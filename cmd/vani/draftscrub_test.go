package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/draft"
)

type captureProvider struct {
	text string
	reqs []llm.Request
}

type captureStream struct {
	text string
	done bool
}

func (s *captureStream) Next() (llm.Chunk, error) {
	if !s.done {
		s.done = true
		return llm.Chunk{Kind: llm.ChunkText, Text: s.text}, nil
	}
	return llm.Chunk{}, io.EOF
}

func (s *captureStream) Response() (llm.Response, error) {
	return llm.Response{
		Message:    llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock{Text: s.text}}},
		StopReason: llm.StopEndTurn,
	}, nil
}

func (s *captureStream) Close() error { return nil }

func (p *captureProvider) Name() string { return "fake" }

func (p *captureProvider) Capability(model string) (llm.Capability, bool) {
	return llm.Capability{Provider: "fake", Model: model, MaxOutputTokens: 4096}, true
}

func (p *captureProvider) Stream(_ context.Context, req llm.Request) (llm.Stream, error) {
	p.reqs = append(p.reqs, req)
	return &captureStream{text: p.text}, nil
}

func TestDrafterWithLoadsBankHeaderStringsForPromptRedaction(t *testing.T) {
	const (
		ownerName  = "Synthetic Owner"
		ownerEmail = "synthetic.owner@example.invalid"
		ownerLink  = "github.com/synthetic-owner"
	)
	bankPath := filepath.Join(t.TempDir(), "bank.json")
	bankJSON := `{
		"headers": {
			"default": {
				"name": "` + ownerName + `",
				"contact": ["` + ownerEmail + `", "` + ownerLink + `"]
			}
		},
		"entries": {},
		"bullets": {}
	}`
	if err := os.WriteFile(bankPath, []byte(bankJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	p := &captureProvider{text: "I want to build distributed systems at Modal."}
	cfg := config.Config{
		LLM: config.LLM{Provider: "fake", Model: "m"},
		KB:  config.KB{Bank: bankPath},
	}
	e := &env{stdout: &strings.Builder{}, stderr: &strings.Builder{}}
	d, code, err := e.drafterWith(context.Background(), cfg, p, 0)
	if err != nil {
		t.Fatalf("drafterWith failed (code=%s): %v", code, err)
	}

	_, err = d.Draft(context.Background(), draft.Request{
		Question: "Why Modal?",
		Job: draft.Job{
			Company: "Modal",
			Title:   "Engineer",
			Description: strings.Join([]string{
				"About Modal",
				"Visit https://modal.example/careers",
				"Logged in as " + ownerName + " (" + ownerLink + ")",
				"Contact: " + ownerEmail,
				"Build distributed systems.",
			}, "\n"),
		},
	})
	if err != nil {
		t.Fatalf("Draft: %v", err)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("got %d turns, want 1", len(p.reqs))
	}
	sent := p.reqs[0].Messages[0].Text()
	for _, forbidden := range []string{ownerName, ownerEmail, ownerLink} {
		if strings.Contains(sent, forbidden) {
			t.Errorf("outbound prompt leaked bank header string %q:\n%s", forbidden, sent)
		}
	}
	if !strings.Contains(sent, "https://modal.example/careers") {
		t.Errorf("outbound prompt dropped company URL:\n%s", sent)
	}
}
