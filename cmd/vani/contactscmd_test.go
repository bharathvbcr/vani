package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/decide"
)

const contactSecret = "contact-secret-example-9f3a"

type fakeCatalog struct {
	keys []string
	text map[string]string
	err  error
	puts int
}

func (f *fakeCatalog) List(context.Context) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return append([]string(nil), f.keys...), nil
}

func (f *fakeCatalog) Get(_ context.Context, key string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	t, ok := f.text[key]
	if !ok {
		return "", &jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "inputs value is not stored"}
	}
	return t, nil
}

func (f *fakeCatalog) Put(context.Context, string, string) error {
	f.puts++
	return f.err
}

type scriptAsk struct {
	rd  decide.SlotReading
	saw int
}

func (s *scriptAsk) Ask(context.Context, decide.Question) (decide.SlotReading, error) {
	s.saw++
	return s.rd, nil
}

func runContacts(t *testing.T, body string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	e := &env{stdout: &out, stderr: &errb, stateDir: t.TempDir()}
	old := contactsInput
	contactsInput = strings.NewReader(body)
	t.Cleanup(func() { contactsInput = old })
	err := e.cmdContacts(nil)
	code := exitCode("contacts", err)
	return code, out.String(), errb.String()
}

func TestContactsBadRequestDoesNotStore(t *testing.T) {
	code, out, errb := runContacts(t, "{")
	if code == 0 || !strings.Contains(out, jarvisio.CodeBadRequest) || strings.Contains(out, `"stored":true`) {
		t.Fatalf("code %d out %s err %s", code, out, errb)
	}
}

func TestContactsListBankMissingIsNotEmpty(t *testing.T) {
	prev := openCatalog
	openCatalog = func() catalog {
		return &fakeCatalog{err: &jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "inputs read failed: bank executable is missing"}}
	}
	t.Cleanup(func() { openCatalog = prev })
	code, out, errb := runContacts(t, `{"op":"list"}`)
	if code == 0 || strings.Contains(out, `"keys"`) || !strings.Contains(out, "bank executable is missing") {
		t.Fatalf("list looked empty or successful: code %d out %s err %s", code, out, errb)
	}
	if strings.Contains(errb, contactSecret) {
		t.Fatal(errb)
	}
}

func TestContactsPutStillStoresWhenListedReadsFail(t *testing.T) {
	cat := &fakeCatalog{}
	prev := openCatalog
	openCatalog = func() catalog { return cat }
	t.Cleanup(func() { openCatalog = prev })
	code, out, errb := runContacts(t, `{"op":"put","key":"email","text":"`+contactSecret+`"}`)
	if code != 0 || !strings.Contains(out, `"stored":true`) || strings.Contains(out, contactSecret) || strings.Contains(errb, contactSecret) {
		t.Fatalf("code %d out %s err %s puts %d", code, out, errb, cat.puts)
	}
	if cat.puts != 1 {
		t.Fatalf("puts %d", cat.puts)
	}
}

func TestContactsChooseAbstainThenClaude(t *testing.T) {
	cat := &fakeCatalog{keys: []string{"website"}, text: map[string]string{"website": contactSecret}}
	prevCat := openCatalog
	openCatalog = func() catalog { return cat }
	route := &scriptAsk{rd: decide.SlotReading{Reading: decide.Abstained}}
	claude := &scriptAsk{rd: decide.SlotReading{Reading: decide.Answered, Value: "website"}}
	prevModels := contactModels
	contactModels = func(context.Context, *env) (contacts.Asker, contacts.Asker, error) {
		return route, claude, nil
	}
	t.Cleanup(func() {
		openCatalog = prevCat
		contactModels = prevModels
	})
	code, out, errb := runContacts(t, `{"op":"choose","label":"Portfolio URL","kind":"text"}`)
	if code != 0 || claude.saw != 1 || route.saw != 1 {
		t.Fatalf("code %d route %d claude %d out %s", code, route.saw, claude.saw, out)
	}
	var got contactChoice
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != string(contacts.Filled) || got.Key != "website" || !got.Review || got.Text != contactSecret {
		t.Fatalf("%+v", got)
	}
	if strings.Contains(errb, contactSecret) {
		t.Fatal("stderr holds the value")
	}
}

func TestContactsChooseRejectsANameThatIsNotAKey(t *testing.T) {
	cat := &fakeCatalog{keys: []string{"email"}, text: map[string]string{"email": contactSecret}}
	prevCat := openCatalog
	openCatalog = func() catalog { return cat }
	route := &scriptAsk{rd: decide.SlotReading{Reading: decide.Answered, Value: "Ada"}}
	claude := &scriptAsk{rd: decide.SlotReading{Reading: decide.Answered, Value: "email"}}
	prevModels := contactModels
	contactModels = func(context.Context, *env) (contacts.Asker, contacts.Asker, error) {
		return route, claude, nil
	}
	t.Cleanup(func() {
		openCatalog = prevCat
		contactModels = prevModels
	})
	code, out, _ := runContacts(t, `{"op":"choose","label":"Preferred name","kind":"text"}`)
	if code != 0 || claude.saw != 0 || strings.Contains(out, contactSecret) || !strings.Contains(out, `"refused"`) {
		t.Fatalf("code %d claude %d out %s", code, claude.saw, out)
	}
}

func TestContactsServeDownChooseDoesNotPass(t *testing.T) {
	prev := openCatalog
	openCatalog = func() catalog {
		return &fakeCatalog{err: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis executable is missing"}}
	}
	models := 0
	prevModels := contactModels
	contactModels = func(context.Context, *env) (contacts.Asker, contacts.Asker, error) {
		models++
		return &scriptAsk{rd: decide.SlotReading{Reading: decide.Answered, Value: "email"}}, nil, nil
	}
	t.Cleanup(func() {
		openCatalog = prev
		contactModels = prevModels
	})
	code, out, _ := runContacts(t, `{"op":"choose","label":"Email address","kind":"text"}`)
	if code != 0 || models != 0 || !strings.Contains(out, `"not_run"`) || strings.Contains(out, `"filled"`) {
		t.Fatalf("code %d models %d out %s", code, models, out)
	}
	if !strings.Contains(out, contacts.NotRunNote) {
		t.Fatalf("missing the did-not-run note: %s", out)
	}
}

// When the owner identity cannot be loaded (Jarvis installed but not answering),
// choose must report not_run, not a policy "skipped": Fill latches the route
// down only on not_run.
func TestContactsChooseIdentityLoadFailureIsNotRun(t *testing.T) {
	prev := openCatalog
	openCatalog = func() catalog {
		return &fakeCatalog{err: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve did not answer"}}
	}
	models := 0
	prevModels := contactModels
	contactModels = func(context.Context, *env) (contacts.Asker, contacts.Asker, error) {
		models++
		return &scriptAsk{rd: decide.SlotReading{Reading: decide.Answered, Value: "email"}}, nil, nil
	}
	t.Cleanup(func() {
		openCatalog = prev
		contactModels = prevModels
	})
	code, out, _ := runContacts(t, `{"op":"choose","label":"Hobby","kind":"text"}`)
	if code != 0 || models != 0 || !strings.Contains(out, `"not_run"`) || strings.Contains(out, `"skipped"`) {
		t.Fatalf("code %d models %d out %s", code, models, out)
	}
	if !strings.Contains(out, contacts.NotRunNote) {
		t.Fatalf("missing the did-not-run note: %s", out)
	}
}

func TestContactsEmptyCatalogDoesNotStartAModel(t *testing.T) {
	prev := openCatalog
	openCatalog = func() catalog { return &fakeCatalog{} }
	models := 0
	prevModels := contactModels
	contactModels = func(context.Context, *env) (contacts.Asker, contacts.Asker, error) {
		models++
		t.Fatal("model started for an empty catalog")
		return nil, nil, nil
	}
	t.Cleanup(func() {
		openCatalog = prev
		contactModels = prevModels
	})
	code, out, _ := runContacts(t, `{"op":"choose","label":"Hobby","kind":"text"}`)
	if code != 0 || models != 0 || !strings.Contains(out, `"empty"`) || strings.Contains(out, `"filled"`) {
		t.Fatalf("code %d models %d out %s", code, models, out)
	}
}

func TestContactsChooseBlocksJarvisNameHandleCityAndCountry(t *testing.T) {
	cat := &fakeCatalog{
		keys: []string{"given_name", "family_name", "github", "city", "country"},
		text: map[string]string{
			"given_name":  "Zqjarvisgiven",
			"family_name": "Zqjarvisfamily",
			"github":      "https://github.com/zqjarvishandle",
			"city":        "Zqportland",
			"country":     "Zqcanada",
		},
	}
	prevCat := openCatalog
	openCatalog = func() catalog { return cat }
	models := 0
	prevModels := contactModels
	contactModels = func(context.Context, *env) (contacts.Asker, contacts.Asker, error) {
		models++
		return &scriptAsk{rd: decide.SlotReading{Reading: decide.Answered, Value: "city"}}, nil, nil
	}
	t.Cleanup(func() {
		openCatalog = prevCat
		contactModels = prevModels
	})

	for _, label := range []string{
		"Applicant Zqjarvisgiven",
		"Family Zqjarvisfamily",
		"Profile github.com/zqjarvishandle",
		"Relocate from Zqportland?",
		"Work in Zqcanada?",
	} {
		code, out, errb := runContacts(t, `{"op":"choose","label":"`+label+`","kind":"text"}`)
		if code != 0 || models != 0 || !strings.Contains(out, `"skipped"`) {
			t.Fatalf("label %q: code %d models %d out %s err %s", label, code, models, out, errb)
		}
		for _, secret := range []string{"Zqjarvisgiven", "Zqjarvisfamily", "zqjarvishandle", "Zqportland", "Zqcanada"} {
			if strings.Contains(out, secret) || strings.Contains(errb, secret) {
				t.Errorf("label %q leaked Jarvis value %q", label, secret)
			}
		}
	}
}

type failOnSecondListCatalog struct {
	fakeCatalog
	listCalls int
	secondErr error
}

func (f *failOnSecondListCatalog) List(ctx context.Context) ([]string, error) {
	f.listCalls++
	if f.listCalls >= 2 {
		return nil, f.secondErr
	}
	return f.fakeCatalog.List(ctx)
}

func TestContactsChooseEmitsFailureScope(t *testing.T) {
	decode := func(t *testing.T, out string) contactChoice {
		t.Helper()
		var got contactChoice
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("unmarshal %q: %v", out, err)
		}
		return got
	}

	t.Run("model_decision", func(t *testing.T) {
		prevCat, prevModels := openCatalog, contactModels
		openCatalog = func() catalog { return &fakeCatalog{keys: []string{"website"}} }
		contactModels = func(context.Context, *env) (contacts.Asker, contacts.Asker, error) {
			return &scriptAsk{rd: decide.SlotReading{Reading: decide.Unavailable}}, nil, nil
		}
		t.Cleanup(func() { openCatalog, contactModels = prevCat, prevModels })
		code, out, _ := runContacts(t, `{"op":"choose","label":"Portfolio URL","kind":"text"}`)
		got := decode(t, out)
		if code != 0 || got.Status != string(contacts.NotRun) || got.Detail != "decision" || got.FailureScope != string(contacts.FailureModel) {
			t.Fatalf("code=%d got=%+v", code, got)
		}
	})

	t.Run("model_claude", func(t *testing.T) {
		prevCat, prevModels := openCatalog, contactModels
		openCatalog = func() catalog { return &fakeCatalog{keys: []string{"website"}} }
		contactModels = func(context.Context, *env) (contacts.Asker, contacts.Asker, error) {
			return &scriptAsk{rd: decide.SlotReading{Reading: decide.Abstained}}, nil, nil
		}
		t.Cleanup(func() { openCatalog, contactModels = prevCat, prevModels })
		code, out, _ := runContacts(t, `{"op":"choose","label":"Portfolio URL","kind":"text"}`)
		got := decode(t, out)
		if code != 0 || got.Status != string(contacts.NotRun) || got.Detail != "claude" || got.FailureScope != string(contacts.FailureModel) {
			t.Fatalf("code=%d got=%+v", code, got)
		}
	})

	t.Run("model_owner_identity_unavailable", func(t *testing.T) {
		prevCat, prevModels := openCatalog, contactModels
		openCatalog = func() catalog {
			return &fakeCatalog{err: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve did not answer"}}
		}
		contactModels = func(context.Context, *env) (contacts.Asker, contacts.Asker, error) {
			return &scriptAsk{rd: decide.SlotReading{Reading: decide.Answered, Value: "website"}}, nil, nil
		}
		t.Cleanup(func() { openCatalog, contactModels = prevCat, prevModels })
		code, out, _ := runContacts(t, `{"op":"choose","label":"Portfolio URL","kind":"text"}`)
		got := decode(t, out)
		if code != 0 || got.Status != string(contacts.NotRun) || got.Detail != "owner identity unavailable" || got.FailureScope != string(contacts.FailureModel) {
			t.Fatalf("code=%d got=%+v", code, got)
		}
	})

	storeCases := []struct {
		name   string
		err    error
		detail string
	}{
		{name: "store_jarvis", err: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis down"}, detail: "jarvis"},
		{name: "store_bank_missing", err: &jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "inputs read failed: bank executable is missing"}, detail: "bank_missing"},
		{name: "store_deadline", err: context.DeadlineExceeded, detail: "deadline"},
	}
	for _, tc := range storeCases {
		t.Run(tc.name, func(t *testing.T) {
			prevCat, prevModels := openCatalog, contactModels
			openCatalog = func() catalog {
				return &failOnSecondListCatalog{
					fakeCatalog: fakeCatalog{keys: []string{"website"}, text: map[string]string{"website": "https://example.invalid"}},
					secondErr:   tc.err,
				}
			}
			contactModels = func(context.Context, *env) (contacts.Asker, contacts.Asker, error) {
				return &scriptAsk{rd: decide.SlotReading{Reading: decide.Answered, Value: "website"}}, nil, nil
			}
			t.Cleanup(func() { openCatalog, contactModels = prevCat, prevModels })
			code, out, _ := runContacts(t, `{"op":"choose","label":"Portfolio URL","kind":"text"}`)
			got := decode(t, out)
			if code != 0 || got.Status != string(contacts.NotRun) || got.Detail != tc.detail || got.FailureScope != string(contacts.FailureStore) {
				t.Fatalf("code=%d got=%+v want detail=%q scope=store", code, got, tc.detail)
			}
		})
	}
}

func TestContactModelsClaudeFallbackAllowsNoneOption(t *testing.T) {
	cases := []struct {
		name       string
		keys       []string
		reply      string
		wantStatus contacts.Status
		wantKey    string
		wantDetail string
		wantOpts   string
	}{
		{
			name:       "single_key_hit",
			keys:       []string{"email"},
			reply:      `{"key":"email"}`,
			wantStatus: contacts.Filled,
			wantKey:    "email",
			wantDetail: "key",
			wantOpts:   `["email"]`,
		},
		{
			name:       "single_key_none",
			keys:       []string{"email"},
			reply:      `{"key":"none"}`,
			wantStatus: contacts.NoneHit,
			wantDetail: "none",
			wantOpts:   `["email"]`,
		},
		{
			name:       "multi_key_hit",
			keys:       []string{"email", "website"},
			reply:      `{"key":"website"}`,
			wantStatus: contacts.Filled,
			wantKey:    "website",
			wantDetail: "key",
			wantOpts:   `["email","website"]`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("VANI_NO_KEYCHAIN", "1")
			cfg := anthropicConfig(t)
			cfg.LLM.TriageModel = "claude-haiku-5-5"
			claudeURL, bodies := sseMessages(t, tc.reply)
			t.Setenv("ANTHROPIC_BASE_URL", claudeURL)

			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.json")
			rawCfg, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
				t.Fatal(err)
			}

			cat := &fakeCatalog{
				keys: tc.keys,
				text: map[string]string{
					"email":   contactSecret,
					"website": contactSecret,
				},
			}
			prevCat := openCatalog
			openCatalog = func() catalog { return cat }
			t.Cleanup(func() { openCatalog = prevCat })

			var out, errb bytes.Buffer
			e := &env{stdout: &out, stderr: &errb, configPath: cfgPath, stateDir: t.TempDir()}
			_, claude, err := e.contactModels(context.Background())
			if err != nil {
				t.Fatalf("contactModels: %v (stderr: %s)", err, errb.String())
			}
			if claude == nil {
				t.Fatalf("contactModels returned nil claude asker (stderr: %s)", errb.String())
			}

			route := &scriptAsk{rd: decide.SlotReading{Reading: decide.Abstained}}
			got := contacts.Choose(context.Background(), contacts.Field{Label: "Portfolio URL", Kind: "text"}, cat, route, claude)
			if got.Status != tc.wantStatus || got.Key != tc.wantKey || got.Detail != tc.wantDetail {
				t.Fatalf("got=%+v want status=%q key=%q detail=%q (stderr: %s)", got, tc.wantStatus, tc.wantKey, tc.wantDetail, errb.String())
			}
			if len(*bodies) != 1 {
				t.Fatalf("claude requests = %d, want 1", len(*bodies))
			}
			var req struct {
				Messages []struct {
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"messages"`
			}
			if err := json.Unmarshal([]byte((*bodies)[0]), &req); err != nil {
				t.Fatalf("unmarshal request body: %v", err)
			}
			if len(req.Messages) != 1 || len(req.Messages[0].Content) != 1 {
				t.Fatalf("unexpected request messages: %+v", req.Messages)
			}
			userText := req.Messages[0].Content[0].Text
			if !strings.Contains(userText, tc.wantOpts) {
				t.Errorf("user message missing stripped options %s:\n%s", tc.wantOpts, userText)
			}
			if strings.Contains(userText, `"none"`) {
				t.Errorf("user message should not list none as an option:\n%s", userText)
			}
			if tc.wantStatus == contacts.Filled && got.Text != contactSecret {
				t.Fatalf("filled text = %q, want secret", got.Text)
			}
		})
	}
}
