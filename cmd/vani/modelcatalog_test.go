package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
)

func catalogOf(t *testing.T, id, typ string, h http.HandlerFunc) ([]catalogModel, bool, error) {
	t.Helper()
	clearKeys(t)
	t.Setenv(noKeychainEnv, "1")
	t.Setenv("CATALOG_KEY", "test-not-a-real-key")
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderConfig{id: {Type: typ, Label: "Fake", BaseURL: srv.URL, KeyEnvs: []string{"CATALOG_KEY"}}}
	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	return w.modelCatalog(context.Background(), id)
}

func TestCatalogReadsAnthropicPagesAndLimits(t *testing.T) {
	var asked []string
	got, truncated, err := catalogOf(t, "gw", config.ProviderTypeAnthropic, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RequestURI())
		if r.URL.Path != "/v1/models" || r.Header.Get("x-api-key") != "test-not-a-real-key" || r.Header.Get("anthropic-version") == "" {
			t.Errorf("request %s headers %v", r.URL, r.Header)
		}
		if r.URL.Query().Get("after_id") == "" {
			fmt.Fprint(w, `{"data":[{"id":"claude-new-1","display_name":"Claude New 1","max_input_tokens":1000000,"max_tokens":128000,"capabilities":{"effort":{"supported":true,"low":{"supported":true},"high":{"supported":true},"max":{"supported":false},"xhigh":null}}}],"has_more":true,"last_id":"claude-new-1"}`)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"claude-new-1"},{"id":"claude-old","capabilities":null}],"has_more":false}`)
	})
	if err != nil || truncated || len(asked) != 2 {
		t.Fatalf("err=%v truncated=%v asked=%v", err, truncated, asked)
	}
	if len(got) != 2 || got[0].ID != "claude-new-1" || got[0].Label != "Claude New 1" || got[0].ContextWindow != 1_000_000 ||
		got[0].MaxOutputTokens != 128_000 || !slices.Equal(got[0].EffortLevels, []string{"low", "high"}) || got[1].ID != "claude-old" {
		t.Errorf("models = %+v", got)
	}
}

func TestCatalogReadsOpenRouterPrices(t *testing.T) {
	got, _, err := catalogOf(t, "or", config.ProviderTypeOpenAICompat, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" || r.Header.Get("Authorization") != "Bearer test-not-a-real-key" {
			t.Errorf("request %s auth=%q", r.URL, r.Header.Get("Authorization"))
		}
		fmt.Fprint(w, `{"data":[
			{"id":"a/b","name":"A: B","context_length":1050000,"pricing":{"prompt":"0.00004","completion":"0.0002","overrides":[{"prompt":"0.00008","completion":"0.0003"}]},"top_provider":{"max_completion_tokens":128000}},
			{"id":"router/auto","pricing":{"prompt":"-1","completion":"-1"},"top_provider":{"max_completion_tokens":null}},
			{"id":"tiny","pricing":{"prompt":"0.0000000001","completion":"0"}},
			{"id":"bad id"},{"id":""},{"id":"a/b"}]}`)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].InputNanoUSD != 80_000 || got[0].OutputNanoUSD != 300_000 || got[0].MaxOutputTokens != 128_000 {
		t.Fatalf("models = %+v", got)
	}
	if got[1].InputNanoUSD != 0 || got[2].InputNanoUSD != 1 || got[2].OutputNanoUSD != 0 {
		t.Errorf("unstated and tiny prices = %+v", got[1:])
	}
}

func TestCatalogKeepsOnlyGeminiTextModels(t *testing.T) {
	got, _, err := catalogOf(t, "gemini", config.ProviderTypeGemini, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") == "" || strings.Contains(r.URL.RawQuery, "key=") {
			t.Errorf("the key must travel in its header: %s %v", r.URL, r.Header)
		}
		fmt.Fprint(w, `{"models":[{"name":"models/gemini-99","displayName":"Gemini 99","inputTokenLimit":10,"outputTokenLimit":5,"supportedGenerationMethods":["generateContent"]},
			{"name":"models/embed","supportedGenerationMethods":["embedContent"]}]}`)
	})
	if err != nil || len(got) != 1 || got[0].ID != "gemini-99" || got[0].ContextWindow != 10 {
		t.Errorf("models = %+v, %v", got, err)
	}
}

// A list that could not be read is an error, never an empty list.
func TestCatalogFailuresAreNotEmptyLists(t *testing.T) {
	for name, tc := range map[string]struct {
		h    http.HandlerFunc
		want string
	}{
		"key refused": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401); fmt.Fprint(w, "test-not-a-real-key") }, "key was refused"},
		"no endpoint": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) }, "type the model id"},
		"server down": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }, "HTTP 503"},
		"redirect":    {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) }, "HTTP 302"},
		"not json":    {func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<html>") }, "cannot read"},
		"other json":  {func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"object":"x"}`) }, "cannot read"},
		"empty list":  {func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"data":[]}`) }, "no usable model"},
		"too large": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(bytes.Repeat([]byte(" "), catalogMaxBody+10))
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, _, err := catalogOf(t, "gw", config.ProviderTypeOpenAICompat, tc.h)
			if err == nil || len(got) != 0 || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "test-not-a-real-key") {
				t.Errorf("got %v, %v; want an error with %q and no key", got, err, tc.want)
			}
		})
	}
}

func TestCatalogStopsAtItsBounds(t *testing.T) {
	pages := 0
	got, truncated, err := catalogOf(t, "gw", config.ProviderTypeAnthropic, func(w http.ResponseWriter, _ *http.Request) {
		pages++
		fmt.Fprintf(w, `{"data":[{"id":"m%d"}],"has_more":true,"last_id":"m%d"}`, pages, pages)
	})
	if err != nil || !truncated || pages != catalogMaxPages || len(got) != catalogMaxPages {
		t.Errorf("pages=%d models=%d truncated=%v err=%v", pages, len(got), truncated, err)
	}
}

// A gateway the config defines must never be handed the owner's Claude key.
func TestCustomAnthropicGatewayNeverGetsTheOwnersKey(t *testing.T) {
	clearKeys(t)
	t.Setenv(noKeychainEnv, "1")
	t.Setenv("ANTHROPIC_API_KEY", "owner-key-not-real")
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked++ }))
	defer srv.Close()
	cfg := defaultWithLLM()
	cfg.Decide.OpenRouterModel = ""
	cfg.Providers = map[string]config.ProviderConfig{"gw": {Type: config.ProviderTypeAnthropic, BaseURL: srv.URL, InputNanoUSDPerToken: 1, OutputNanoUSDPerToken: 1}}
	cfg.LLM = config.LLM{Provider: "gw", Model: "claude-opus-5-5"}
	w := &wired{cfg: cfg, stateDir: t.TempDir(), warn: &bytes.Buffer{}}
	if _, err := w.provider(context.Background()); err == nil {
		t.Error("a gateway with no key of its own was built on ANTHROPIC_API_KEY")
	}
	if _, _, err := w.modelCatalog(context.Background(), "gw"); err == nil || asked != 0 {
		t.Errorf("catalog err=%v requests=%d", err, asked)
	}
}

func TestConfigModelsSetsTheDecisionModelID(t *testing.T) {
	cfgPath, _ := setup(t)
	initWithLLM(t, cfgPath)
	o, _ := mustCode(t, 0, "config", "models", "--set", "--decision-model", "google/gemini-decision-99")
	if r := modelsOut(t, o); r.Decision.Provider != "openrouter" || r.Decision.Model != "google/gemini-decision-99" {
		t.Errorf("openrouter: %+v", r.Decision)
	}
	o, _ = mustCode(t, 0, "config", "models", "--set", "--decision", "subq", "--decision-model", "subq-snap-99")
	r := modelsOut(t, o)
	if r.Decision.Provider != "subq" || r.Decision.Model != "subq-snap-99" {
		t.Errorf("subq: %+v", r.Decision)
	}
	// Each provider keeps its own id, so switching back loses nothing, and the
	// workflow choices show the ids in force, not the compiled defaults.
	o, _ = mustCode(t, 0, "config", "models", "--set", "--decision", "openrouter")
	r = modelsOut(t, o)
	if r.Decision.Model != "google/gemini-decision-99" {
		t.Errorf("switching back: %+v", r.Decision)
	}
	for _, wf := range r.Workflows {
		if wf.Workflow == config.WorkflowAutofillDecision && wf.Choices[0].DefaultModel != "google/gemini-decision-99" {
			t.Errorf("workflow choice = %+v", wf.Choices[0])
		}
		seen := map[string]bool{}
		for _, c := range wf.Choices {
			if seen[c.Provider] {
				t.Errorf("%s offers %q twice", wf.Workflow, c.Provider)
			}
			seen[c.Provider] = true
		}
	}
	before, _ := os.ReadFile(cfgPath)
	for _, bad := range []string{"claude-opus-5-5", "has space", strings.Repeat("x", config.MaxModelName+1)} {
		o, _ = mustCode(t, exitRuntime, "config", "models", "--set", "--decision-model", bad)
		if modelsOut(t, o).Error == "" {
			t.Errorf("%.20q was accepted", bad)
		}
	}
	if after, _ := os.ReadFile(cfgPath); !bytes.Equal(before, after) {
		t.Error("a refused id changed the config")
	}
}

func TestSavedModelsAreOfferedPricedAndForgotten(t *testing.T) {
	cfgPath, _ := setup(t)
	initWithLLM(t, cfgPath)
	o, _ := mustCode(t, 0, "config", "models", "--set",
		"--save-model", `{"provider":"openrouter","id":"openai/gpt-99","label":"GPT 99","input_nano_usd_per_token":5000,"output_nano_usd_per_token":30000,"context_window":400000}`,
		"--llm", "openrouter", "--model", "openai/gpt-99")
	r := modelsOut(t, o)
	if r.LLM.Model != "openai/gpt-99" || r.LLM.InputNanoUSD != 5000 || r.LLM.OutputNanoUSD != 30000 {
		t.Fatalf("llm = %+v", r.LLM)
	}
	offered := func(r modelsReply) bool {
		for _, p := range r.LLM.Choices {
			if p.ID == "openrouter" {
				// The compiled presets stay beside it.
				return len(p.Models) == 3 && p.Models[2].Label == "GPT 99" && p.Models[2].ContextWindow == 400_000
			}
		}
		return false
	}
	if !offered(r) {
		t.Errorf("not offered: %+v", r.LLM.Choices)
	}
	// An id typed by hand is remembered too, at a price that overstates.
	o, _ = mustCode(t, 0, "config", "models", "--set", "--llm", "anthropic", "--model", "claude-opus-99")
	if r = modelsOut(t, o); r.LLM.InputNanoUSD != config.AnthropicInputNanoUSD || r.LLM.OutputNanoUSD != config.AnthropicOutputNanoUSD {
		t.Errorf("assumed price = %+v", r.LLM)
	}
	mustCode(t, 0, "config", "models", "--remove-model", "openrouter=openai/gpt-99")
	o, _ = mustCode(t, 0, "config", "models")
	if offered(modelsOut(t, o)) {
		t.Error("still offered after --remove-model")
	}
	mustCode(t, exitRuntime, "config", "models", "--remove-model", "anthropic=claude-opus-5-5")
	for _, bad := range []string{"", "x", "[]", `{"id":"m","typo":1}`} {
		if code, _, _ := do(t, "config", "models", "--set", "--save-model", bad); code != exitUsage {
			t.Errorf("--save-model %q: code %d", bad, code)
		}
	}
}

func TestKeyRoutesCoverEveryWorkflow(t *testing.T) {
	cfgPath, _ := setup(t)
	initWithLLM(t, cfgPath)
	o, _ := mustCode(t, 0, "config", "models",
		"--add-provider", "my-gw", "--base-url", "https://gw.example.com/v1", "--keychain-service", "my-gw-api-key", "--input-price", "1", "--output-price", "2",
		"--set", "--workflow", "cover=my-gw:some-model")
	r := modelsOut(t, o)
	// The variable is derived, so naming the Keychain item is enough.
	if !slices.Contains(r.Keys, modelKeyRoute{Service: "my-gw-api-key", Env: "MY_GW_API_KEY"}) ||
		!slices.Contains(r.Keys, modelKeyRoute{Service: "openrouter-api-key", Env: "OPENROUTER_API_KEY"}) {
		t.Errorf("keys = %+v", r.Keys)
	}
	// A provider a workflow still uses cannot be removed from under it.
	mustCode(t, exitRuntime, "config", "models", "--remove-provider", "my-gw")
	mustCode(t, 0, "config", "models", "--set", "--workflow", "cover=default")
	mustCode(t, 0, "config", "models", "--remove-provider", "my-gw")
}

// providers.gemini.base_url is the LLM's gateway. The decision model that shares
// the id keeps its own endpoint.
func TestLLMGatewayDoesNotMoveTheDecisionEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderConfig{"gemini": {BaseURL: "https://gw.example.com/v1beta", DefaultModel: "gemini-llm"}}
	p, ok := cfg.LookupDecisionProvider(config.DecisionGemini)
	if !ok || !strings.HasSuffix(p.Endpoint, "/v1beta/decisions") || p.Host == "gw.example.com" || p.DefaultModel != "gemini-decision-1" {
		t.Errorf("decision provider = %+v", p)
	}
}
