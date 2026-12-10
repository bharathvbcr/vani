package llmbackend

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/decide"
)

type stubOwnerWords []string

func (w stubOwnerWords) FoundOwner(s string) []string {
	low := strings.ToLower(s)
	var hits []string
	for _, term := range w {
		if strings.Contains(low, strings.ToLower(term)) {
			hits = append(hits, term)
		}
	}
	return hits
}

func TestTurnReplyRejectsPersonalDataBeforeEgress(t *testing.T) {
	ownerWords := stubOwnerWords{"Ada Lovelace", "BabbageWorks"}
	cases := []struct {
		name   string
		ctx    context.Context
		req    llm.Request
		reject bool
	}{
		{
			name: "clean prompt passes",
			ctx:  WithIdentifyingWords(context.Background(), ownerWords),
			req: llm.Request{
				Model:    "m",
				System:   "You classify job postings.",
				Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "Build distributed Go services at https://acme.example/careers."}}}},
			},
			reject: false,
		},
		{
			name: "email in user message rejected",
			ctx:  context.Background(),
			req: llm.Request{
				Model:    "m",
				Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "Contact recruiter at hr@acme.example for details."}}}},
			},
			reject: true,
		},
		{
			name: "phone in user message rejected",
			ctx:  context.Background(),
			req: llm.Request{
				Model:    "m",
				Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "Call +1 415 555 0199 to schedule."}}}},
			},
			reject: true,
		},
		{
			name: "email in system prompt rejected",
			ctx:  context.Background(),
			req: llm.Request{
				Model:    "m",
				System:   "Reply to applicant@example.org",
				Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "Hello"}}}},
			},
			reject: true,
		},
		{
			name: "owner identifying word in user message rejected",
			ctx:  WithIdentifyingWords(context.Background(), ownerWords),
			req: llm.Request{
				Model:    "m",
				Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "Welcome back Ada Lovelace to the portal."}}}},
			},
			reject: true,
		},
		{
			name: "email past MaxLabelRunes boundary caught by windowed scan",
			ctx:  context.Background(),
			req: llm.Request{
				Model:    "m",
				Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: strings.Repeat("a ", 700) + "leak@example.test" + strings.Repeat(" b", 700)}}}},
			},
			reject: true,
		},
		{
			name: "invalid utf8 fails closed",
			ctx:  context.Background(),
			req: llm.Request{
				Model:    "m",
				Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: string([]byte{0xff, 0xfe, 0xfd})}}}},
			},
			reject: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakeProvider{text: "ok"}
			_, err := TurnReply(tc.ctx, p, tc.req)
			if tc.reject {
				if !errors.Is(err, ErrPersonalData) {
					t.Fatalf("err = %v, want ErrPersonalData", err)
				}
				if len(p.reqs) != 0 {
					t.Fatalf("provider.Stream called %d times on PII payload, want 0", len(p.reqs))
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err = %v", err)
			}
			if len(p.reqs) != 1 {
				t.Fatalf("provider.Stream called %d times, want 1", len(p.reqs))
			}
		})
	}
}

func TestBackendDecideRefusesPersonalDataWithoutCallingStream(t *testing.T) {
	p := &fakeProvider{text: `{"mode":"remote","level":"senior"}`}
	b, err := New(p, Config{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	q := question()
	q.Context = []byte("Apply by emailing jobs@company.example")
	ans, err := b.Decide(context.Background(), q)
	if !errors.Is(err, ErrPersonalData) {
		t.Fatalf("Decide err = %v, want ErrPersonalData", err)
	}
	if len(p.reqs) != 0 {
		t.Fatalf("provider.Stream called %d times, want 0", len(p.reqs))
	}
	for _, s := range q.Slots {
		rd := ans.Slots[s.Name]
		if rd.Reading != decide.Refused || rd.Detail != "personal_data" {
			t.Errorf("slot %s = %+v, want Refused/personal_data", s.Name, rd)
		}
	}
}
