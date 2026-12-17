package contacts

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/decide"
)

const secret = "contact-secret-example-9f3a"

type mem struct {
	keys []string
	text map[string]string
	err  error
	gets int
	list int
}

func (m *mem) List(context.Context) ([]string, error) {
	m.list++
	if m.err != nil {
		return nil, m.err
	}
	return append([]string(nil), m.keys...), nil
}

func (m *mem) Get(_ context.Context, key string) (string, error) {
	m.gets++
	if m.err != nil {
		return "", m.err
	}
	t, ok := m.text[key]
	if !ok {
		return "", &jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "inputs value is not stored"}
	}
	return t, nil
}

type ask struct {
	rd   decide.SlotReading
	err  error
	saw  []decide.Question
	hits int
}

func (a *ask) Ask(_ context.Context, q decide.Question) (decide.SlotReading, error) {
	a.hits++
	a.saw = append(a.saw, q)
	return a.rd, a.err
}

func field() Field { return Field{Label: "Portfolio URL", Kind: "text"} }

func answered(v string) decide.SlotReading {
	return decide.SlotReading{Reading: decide.Answered, Value: v}
}

func TestEmptyCatalogDoesNotAsk(t *testing.T) {
	store := &mem{}
	route, claude := &ask{}, &ask{}
	got := Choose(context.Background(), field(), store, route, claude)
	if got.Status != Empty || route.hits != 0 || claude.hits != 0 || store.gets != 0 {
		t.Fatalf("%+v route %d claude %d gets %d", got, route.hits, claude.hits, store.gets)
	}
	if got.Text != "" || got.Status == Filled {
		t.Fatalf("empty catalog looked filled: %+v", got)
	}
}

func TestServeDownIsNotRun(t *testing.T) {
	store := &mem{err: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis executable is missing"}}
	route := &ask{rd: answered("website")}
	got := Choose(context.Background(), field(), store, route, &ask{})
	if got.Status != NotRun || got.Note != NotRunNote || route.hits != 0 || got.Text != "" {
		t.Fatalf("%+v hits %d", got, route.hits)
	}
}

func TestBankMissingIsNotAnEmptyCatalog(t *testing.T) {
	store := &mem{keys: []string{"website"}, text: map[string]string{"website": secret},
		err: &jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "inputs read failed: bank executable is missing"}}
	route := &ask{rd: answered("website")}
	got := Choose(context.Background(), field(), store, route, &ask{})
	if got.Status != NotRun || got.Status == Empty || got.Status == Filled {
		t.Fatalf("bank missing looked like empty or filled: %+v", got)
	}
	if !strings.Contains(got.Note, "bank executable is missing") || got.Note == NotRunNote && !strings.Contains(got.Note, "bank") {
		t.Fatalf("note %q", got.Note)
	}
	if route.hits != 0 || strings.Contains(got.Note, secret) || got.Text != "" {
		t.Fatalf("asked or leaked: %+v hits %d", got, route.hits)
	}
}

func TestAReplyThatIsNotAKeyIsRefused(t *testing.T) {
	store := &mem{keys: []string{"email", "website"}, text: map[string]string{"website": secret}}
	route := &ask{rd: answered("Ada Lovelace")}
	claude := &ask{rd: answered("website")}
	got := Choose(context.Background(), field(), store, route, claude)
	if got.Status != Refused || claude.hits != 0 || store.gets != 0 || got.Text != "" {
		t.Fatalf("%+v claude %d gets %d", got, claude.hits, store.gets)
	}
	if strings.Contains(questionText(route), secret) {
		t.Fatal("the value reached the decision question")
	}
}

func TestAbstainThenClaudeFetchesTheKey(t *testing.T) {
	store := &mem{keys: []string{"website", "email"}, text: map[string]string{"website": secret}}
	route := &ask{rd: decide.SlotReading{Reading: decide.Abstained}}
	claude := &ask{rd: answered("website")}
	got := Choose(context.Background(), field(), store, route, claude)
	if got.Status != Filled || got.Key != "website" || !got.Review || got.Text != secret || store.gets != 1 || claude.hits != 1 {
		t.Fatalf("%+v gets %d claude %d", got, store.gets, claude.hits)
	}
	for _, who := range []*ask{route, claude} {
		q := questionText(who)
		if strings.Contains(q, secret) || strings.Contains(q, "Ada") {
			t.Fatalf("prompt holds a value: %s", q)
		}
		if !strings.Contains(q, "website") || !strings.Contains(q, "email") || !strings.Contains(q, Descriptions["website"]) {
			t.Fatalf("prompt missing keys or descriptions: %s", q)
		}
		if strings.Contains(q, "phone") {
			t.Fatal("a key that is not stored was offered")
		}
	}
}

func TestClaudeProseIsRefused(t *testing.T) {
	store := &mem{keys: []string{"email"}, text: map[string]string{"email": secret}}
	route := &ask{rd: decide.SlotReading{Reading: decide.Abstained}}
	claude := &ask{rd: answered("probably the email address")}
	got := Choose(context.Background(), field(), store, route, claude)
	if got.Status != Refused || store.gets != 0 || got.Text != "" {
		t.Fatalf("%+v", got)
	}
}

func TestNoneDoesNotAskClaude(t *testing.T) {
	store := &mem{keys: []string{"email"}}
	route := &ask{rd: answered(None)}
	claude := &ask{}
	got := Choose(context.Background(), field(), store, route, claude)
	if got.Status != NoneHit || claude.hits != 0 || store.gets != 0 || got.Text != "" {
		t.Fatalf("%+v claude %d", got, claude.hits)
	}
}

func TestDecisionUnavailableDoesNotAskClaude(t *testing.T) {
	store := &mem{keys: []string{"email"}, text: map[string]string{"email": secret}}
	route := &ask{rd: decide.SlotReading{Reading: decide.Unavailable, Detail: "no_binary"}}
	claude := &ask{rd: answered("email")}
	got := Choose(context.Background(), field(), store, route, claude)
	if got.Status != NotRun || got.Note != NotRunNote || claude.hits != 0 || got.Text != "" || got.Status == Filled {
		t.Fatalf("%+v claude %d", got, claude.hits)
	}
}

func TestBlockedLabelsAreNotAsked(t *testing.T) {
	store := &mem{keys: []string{"email"}, text: map[string]string{"email": secret}}
	route := &ask{rd: answered("email")}
	for _, f := range []Field{
		{Label: "Will you now or in the future require visa sponsorship?", Kind: "text"},
		{Label: "I agree to the privacy policy", Kind: "text"},
		{Label: "Gender", Kind: "text"},
		{Label: "Date of birth", Kind: "text"},
		{Label: "National ID", Kind: "text"},
		{Label: "Account password", Kind: "text"},
		{Label: "Anything", Kind: "password"},
	} {
		got := Choose(context.Background(), f, store, route, &ask{})
		if got.Status != Skipped || route.hits != 0 || store.list != 0 {
			t.Fatalf("%q: %+v hits %d list %d", f.Label, got, route.hits, store.list)
		}
	}
}

func TestGetFailureAfterAKeyIsNotAFill(t *testing.T) {
	store := &mem{keys: []string{"website"}, err: nil}
	store.text = nil
	route := &ask{rd: answered("website")}
	got := Choose(context.Background(), field(), store, route, &ask{})
	if got.Status != Missing || got.Text != "" || got.Status == Filled {
		t.Fatalf("%+v", got)
	}
	store.err = &jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "inputs read failed: bank executable is missing"}
	store.gets = 0
	got = Choose(context.Background(), field(), store, route, &ask{})
	if got.Status != NotRun || !strings.Contains(got.Note, "bank executable is missing") || got.Text != "" {
		t.Fatalf("get bank-missing = %+v", got)
	}
}

func TestQuestionRejectsAValueShapedOption(t *testing.T) {
	q, err := Question(field(), []string{"website", secret})
	if err != nil {
		t.Fatal(err)
	}
	blob := q.Prompt + string(q.Context)
	for _, s := range q.Slots[0].Options {
		blob += " " + s
	}
	if strings.Contains(blob, secret) {
		t.Fatal("a non-key was offered to the model")
	}
	if _, err := Question(Field{Label: "", Kind: "text"}, []string{"email"}); err == nil {
		t.Fatal("empty label accepted")
	}
}

func questionText(a *ask) string {
	if len(a.saw) == 0 {
		return ""
	}
	q := a.saw[0]
	s := q.Prompt + "\n" + string(q.Context)
	for _, slot := range q.Slots {
		for _, o := range slot.Options {
			s += "\n" + o
			if d, ok := Descriptions[o]; ok {
				s += " " + d
			}
		}
	}
	return s
}

func TestCanceledListIsNotRun(t *testing.T) {
	store := &mem{err: context.Canceled}
	got := Choose(context.Background(), field(), store, &ask{}, &ask{})
	if got.Status != NotRun || !errors.Is(context.Canceled, context.Canceled) || got.Text != "" {
		t.Fatalf("%+v", got)
	}
}

func TestChooseBlocksPersonalShapesIdentifyingAndAdversarialLabels(t *testing.T) {
	hasOwner := func(s string) bool {
		return strings.Contains(strings.ToLower(s), "ada lovelace")
	}
	cases := []struct {
		name  string
		label string
	}{
		{"email", "Contact ada@example.com for details"},
		{"phone", "Call +1 415-555-0199"},
		{"local_phone", "Extension 555-0199"},
		{"https_url", "Profile https://linkedin.com/in/adalovelace"},
		{"www_url", "Site www.ada.example/cv"},
		{"owner_name", "Portfolio for Ada Lovelace"},
		{"oversized", strings.Repeat("a", maxLabelRunes+1)},
		{"malformed_utf8", "Portfolio \xff\xfe label"},
		{"mixed_script", "Preferred n\u0430me"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &mem{keys: []string{"website"}, text: map[string]string{"website": secret}}
			route, claude := &ask{rd: answered("website")}, &ask{rd: answered("website")}
			f := Field{Label: tc.label, Kind: "text"}
			if !Blocked(f, hasOwner) {
				t.Fatalf("Blocked(%q) = false, want true", tc.name)
			}
			got := Choose(context.Background(), f, store, route, claude, hasOwner)
			if got.Status != Skipped || got.Detail != "blocked" {
				t.Fatalf("Choose = %+v, want Skipped/blocked", got)
			}
			if route.hits != 0 || claude.hits != 0 || store.list != 0 || store.gets != 0 {
				t.Fatalf("blocked label touched backend or store: route=%d claude=%d list=%d gets=%d", route.hits, claude.hits, store.list, store.gets)
			}
		})
	}

	// Clean label still passes when HasIdentifying returns false.
	store := &mem{keys: []string{"website"}, text: map[string]string{"website": secret}}
	route := &ask{rd: answered("website")}
	got := Choose(context.Background(), field(), store, route, &ask{}, hasOwner)
	if got.Status != Filled || got.Key != "website" || route.hits != 1 {
		t.Fatalf("clean label failed: %+v route=%d", got, route.hits)
	}
}

func TestChooseFailureScope(t *testing.T) {
	t.Run("model_decision_nil_route", func(t *testing.T) {
		store := &mem{keys: []string{"email"}}
		got := Choose(context.Background(), field(), store, nil, &ask{})
		if got.Status != NotRun || got.Detail != "decision" || got.FailureScope != FailureModel {
			t.Fatalf("got %+v, want NotRun/decision/model", got)
		}
	})
	t.Run("model_decision_unavailable", func(t *testing.T) {
		store := &mem{keys: []string{"email"}}
		route := &ask{rd: decide.SlotReading{Reading: decide.Unavailable}}
		got := Choose(context.Background(), field(), store, route, &ask{})
		if got.Status != NotRun || got.Detail != "decision" || got.FailureScope != FailureModel {
			t.Fatalf("got %+v, want NotRun/decision/model", got)
		}
	})
	t.Run("model_claude_nil", func(t *testing.T) {
		store := &mem{keys: []string{"email"}}
		route := &ask{rd: decide.SlotReading{Reading: decide.Abstained}}
		got := Choose(context.Background(), field(), store, route, nil)
		if got.Status != NotRun || got.Detail != "claude" || got.FailureScope != FailureModel {
			t.Fatalf("got %+v, want NotRun/claude/model", got)
		}
	})
	t.Run("model_claude_error", func(t *testing.T) {
		store := &mem{keys: []string{"email"}}
		route := &ask{rd: decide.SlotReading{Reading: decide.Abstained}}
		claude := &ask{err: errors.New("upstream failed")}
		got := Choose(context.Background(), field(), store, route, claude)
		if got.Status != NotRun || got.Detail != "claude" || got.FailureScope != FailureModel {
			t.Fatalf("got %+v, want NotRun/claude/model", got)
		}
	})
	t.Run("store_jarvis", func(t *testing.T) {
		store := &mem{err: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis down"}}
		got := Choose(context.Background(), field(), store, &ask{}, &ask{})
		if got.Status != NotRun || got.Detail != "jarvis" || got.FailureScope != FailureStore {
			t.Fatalf("got %+v, want NotRun/jarvis/store", got)
		}
	})
	t.Run("store_bank_missing", func(t *testing.T) {
		store := &mem{err: &jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "inputs read failed: bank executable is missing"}}
		got := Choose(context.Background(), field(), store, &ask{}, &ask{})
		if got.Status != NotRun || got.Detail != "bank_missing" || got.FailureScope != FailureStore {
			t.Fatalf("got %+v, want NotRun/bank_missing/store", got)
		}
	})
	t.Run("store_deadline_pre_store", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		got := Choose(ctx, field(), &mem{keys: []string{"email"}}, &ask{}, &ask{})
		if got.Status != NotRun || got.Detail != "deadline" || got.FailureScope != FailureStore {
			t.Fatalf("got %+v, want NotRun/deadline/store", got)
		}
	})
	t.Run("store_deadline_on_list", func(t *testing.T) {
		store := &mem{err: context.DeadlineExceeded}
		got := Choose(context.Background(), field(), store, &ask{}, &ask{})
		if got.Status != NotRun || got.Detail != "deadline" || got.FailureScope != FailureStore {
			t.Fatalf("got %+v, want NotRun/deadline/store", got)
		}
	})
}

type fakeLLMStream struct {
	text      string
	delivered bool
}

func (s *fakeLLMStream) Next() (llm.Chunk, error) {
	if !s.delivered {
		s.delivered = true
		return llm.Chunk{Kind: llm.ChunkText, Text: s.text}, nil
	}
	return llm.Chunk{}, io.EOF
}

func (s *fakeLLMStream) Response() (llm.Response, error) {
	return llm.Response{
		Message:    llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock{Text: s.text}}},
		StopReason: llm.StopEndTurn,
	}, nil
}

func (s *fakeLLMStream) Close() error { return nil }

type fakeLLMProvider struct {
	reply string
	reqs  []llm.Request
}

func (p *fakeLLMProvider) Name() string { return "fake" }

func (p *fakeLLMProvider) Capability(model string) (llm.Capability, bool) {
	return llm.Capability{Provider: "fake", Model: model, MaxOutputTokens: 2048}, true
}

func (p *fakeLLMProvider) Stream(_ context.Context, req llm.Request) (llm.Stream, error) {
	p.reqs = append(p.reqs, req)
	return &fakeLLMStream{text: p.reply}, nil
}

type backendSlotAsker struct{ d decide.Decider }

func (a backendSlotAsker) Ask(ctx context.Context, q decide.Question) (decide.SlotReading, error) {
	ans, err := a.d.Decide(ctx, q)
	if err != nil {
		return decide.SlotReading{}, err
	}
	rd, ok := ans.Slots[Slot]
	if !ok {
		return decide.SlotReading{Reading: decide.NotAsked, Detail: "missing_slot"}, nil
	}
	return rd, nil
}

func TestChooseClaudeFallbackWithLLMBackend(t *testing.T) {
	cases := []struct {
		name        string
		keys        []string
		reply       string
		allowNone   bool
		wantStatus  Status
		wantKey     string
		wantDetail  string
		wantGets    int
		wantReqs    int
		wantOptions string
	}{
		{
			name:        "multi_key_hit",
			keys:        []string{"email", "website"},
			reply:       `{"key":"website"}`,
			allowNone:   true,
			wantStatus:  Filled,
			wantKey:     "website",
			wantDetail:  "key",
			wantGets:    1,
			wantReqs:    1,
			wantOptions: `["email","website"]`,
		},
		{
			name:        "multi_key_none",
			keys:        []string{"email", "website"},
			reply:       `{"key":"none"}`,
			allowNone:   true,
			wantStatus:  NoneHit,
			wantDetail:  "none",
			wantGets:    0,
			wantReqs:    1,
			wantOptions: `["email","website"]`,
		},
		{
			name:        "single_key_hit",
			keys:        []string{"email"},
			reply:       `{"key":"email"}`,
			allowNone:   true,
			wantStatus:  Filled,
			wantKey:     "email",
			wantDetail:  "key",
			wantGets:    1,
			wantReqs:    1,
			wantOptions: `["email"]`,
		},
		{
			name:        "single_key_none",
			keys:        []string{"email"},
			reply:       `{"key":"none"}`,
			allowNone:   true,
			wantStatus:  NoneHit,
			wantDetail:  "none",
			wantGets:    0,
			wantReqs:    1,
			wantOptions: `["email"]`,
		},
		{
			name:       "allow_none_false_refuses_without_calling_provider",
			keys:       []string{"email", "website"},
			reply:      `{"key":"website"}`,
			allowNone:  false,
			wantStatus: Refused,
			wantDetail: "not_a_key",
			wantGets:   0,
			wantReqs:   0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := map[string]string{"email": secret, "website": secret}
			store := &mem{keys: tc.keys, text: text}
			route := &ask{rd: decide.SlotReading{Reading: decide.Abstained}}
			prov := &fakeLLMProvider{reply: tc.reply}
			lb, err := llmbackend.New(prov, llmbackend.Config{Model: "m", AllowNoneOption: tc.allowNone})
			if err != nil {
				t.Fatal(err)
			}
			got := Choose(context.Background(), field(), store, route, backendSlotAsker{lb})
			if got.Status != tc.wantStatus || got.Key != tc.wantKey || got.Detail != tc.wantDetail {
				t.Fatalf("got %+v, want status=%q key=%q detail=%q", got, tc.wantStatus, tc.wantKey, tc.wantDetail)
			}
			if store.gets != tc.wantGets || len(prov.reqs) != tc.wantReqs {
				t.Fatalf("gets=%d reqs=%d, want gets=%d reqs=%d", store.gets, len(prov.reqs), tc.wantGets, tc.wantReqs)
			}
			if tc.wantStatus == Filled && got.Text != secret {
				t.Fatalf("filled text = %q, want secret", got.Text)
			}
			if tc.wantStatus != Filled && got.Text != "" {
				t.Fatalf("unexpected text on %s: %q", got.Status, got.Text)
			}
			if tc.wantReqs == 1 {
				user := prov.reqs[0].Messages[0].Text()
				if !strings.Contains(user, tc.wantOptions) || strings.Contains(user, `"none"`) {
					t.Errorf("prompt options mismatch; want %s without none:\n%s", tc.wantOptions, user)
				}
			}
		})
	}
}
