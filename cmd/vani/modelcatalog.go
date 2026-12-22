package main

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/credentials"
	"github.com/bharathvbcr/Manvi/manvi/llm/anthropic"
	"github.com/bharathvbcr/Manvi/manvi/llm/gemini"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/egress"
)

// The live model list (`vani config models --catalog P`): what a provider says
// it serves today, so a model released after this binary was built can be
// picked by name instead of waiting for a preset to be compiled in. It is one
// read of the provider's own model-list endpoint. It calls no model, so it
// spends nothing, and it writes nothing: choosing an id is `--set`.
const (
	catalogTimeout = 20 * time.Second
	// catalogPageSize is the most Anthropic and Google return per page (1000).
	catalogPageSize = 1000
	catalogMaxPages = 5
	catalogMaxBody  = 8 << 20
	// catalogMaxModels bounds the reply. OpenRouter lists about 500.
	catalogMaxModels = 2000
	catalogMaxLabel  = 120
)

// catalogReply is `config models --catalog`'s one JSON object. Truncated says
// the list is a part of what the provider serves, never the whole of it.
type catalogReply struct {
	Provider  string         `json:"provider"`
	Models    []catalogModel `json:"models"`
	Truncated bool           `json:"truncated,omitzero"`
	failure
}

// catalogModel is one listed model, in the shape `--save-model` keeps. A zero
// price or limit is "the provider does not say", never free or unlimited.
type catalogModel = config.LLMModelChoice

// catalogDoer builds the egress client for one catalog read (a test seam).
var catalogDoer = func(host string, loopback bool) (egress.Doer, error) {
	if loopback {
		return egress.NewLoopback(catalogTimeout, catalogMaxBody)
	}
	// Only the provider's own host, whatever allowed_hosts holds: the key is
	// sent to nothing else, and no redirect is followed.
	return egress.New(egress.Config{AllowedHosts: []string{host}, Timeout: catalogTimeout, MaxBodyBytes: catalogMaxBody, NoRedirects: true})
}

func (e *env) cmdModelCatalog(id string) error {
	reply := &catalogReply{Provider: id}
	cfg, err := e.loadConfigUnchecked()
	if err != nil {
		return e.reply(true, reply, err, nil)
	}
	ctx, cancel := signalContext()
	defer cancel()
	ctx, stop := context.WithTimeout(ctx, catalogTimeout)
	defer stop()
	w := &wired{cfg: cfg, stateDir: e.stateDir, warn: e.stderr}
	reply.Models, reply.Truncated, err = w.modelCatalog(ctx, id)
	return e.reply(true, reply, err, nil)
}

// catalogPage is one parsed page: its models and the query that asks for the
// next one, nil at the end.
type catalogPage struct {
	models []catalogModel
	next   url.Values
}

func (w *wired) modelCatalog(ctx context.Context, id string) ([]catalogModel, bool, error) {
	p, ok := w.cfg.LookupProvider(id)
	if !ok {
		return nil, false, fmt.Errorf("model list: provider %q is not configured", id)
	}
	var (
		base  = p.BaseURL
		path  = "/models"
		query = url.Values{}
		head  = http.Header{}
		parse func([]byte) (catalogPage, error)
	)
	switch p.Type {
	case config.ProviderTypeAnthropic:
		if base == "" {
			base = cmp.Or(strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL")), anthropic.DefaultBaseURL)
		}
		path, parse = "/v1/models", parseAnthropicModels
		query.Set("limit", strconv.Itoa(catalogPageSize))
		head.Set(anthropic.VersionHeader, anthropic.APIVersion)
		if ws := strings.TrimSpace(os.Getenv(credentials.AnthropicWorkspaceEnv)); ws != "" {
			head.Set(anthropic.WorkspaceHeader, ws)
		}
		envs := []string{anthropicAPIKeyEnv}
		if !config.IsBuiltinProvider(id) {
			envs = nil // never the owner's key to a gateway the config defines
		}
		key, err := w.catalogKey(ctx, id, p, envs)
		if err != nil {
			return nil, false, err
		}
		head.Set(anthropic.APIKeyHeader, key)
	case config.ProviderTypeGemini:
		base, parse = cmp.Or(base, gemini.DefaultBaseURL), parseGeminiModels
		query.Set("pageSize", strconv.Itoa(catalogPageSize))
		key, err := w.catalogKey(ctx, id, p, config.GeminiKeyEnvs)
		if err != nil {
			return nil, false, err
		}
		head.Set(gemini.APIKeyHeader, key)
	case config.ProviderTypeOpenAICompat:
		parse = parseOpenAIModels
		// OpenRouter's list is public, and a provider with no key takes none.
		if id != config.DecisionOpenRouter && (len(p.KeyEnvs) > 0 || p.KeychainService != "") {
			key, err := w.catalogKey(ctx, id, p, nil)
			if err != nil {
				return nil, false, err
			}
			head.Set("Authorization", "Bearer "+key)
		}
	default:
		return nil, false, fmt.Errorf("model list: %s publishes no list of decision models; type the model id", p.Label)
	}
	host, loopback, err := config.CheckProviderBaseURL(base)
	if err != nil {
		return nil, false, fmt.Errorf("model list: provider %q base_url: %w", id, err)
	}
	d, err := catalogDoer(host, loopback)
	if err != nil {
		return nil, false, fmt.Errorf("model list: %w", err)
	}

	seen := map[string]bool{}
	var out []catalogModel
	for range catalogMaxPages {
		body, err := fetchCatalog(ctx, d, strings.TrimRight(base, "/")+path, query, head)
		if err != nil {
			return nil, false, fmt.Errorf("model list: %s: %w", p.Label, err)
		}
		page, err := parse(body)
		if err != nil {
			return nil, false, fmt.Errorf("model list: %s sent a reply vani cannot read: %w", p.Label, err)
		}
		for _, m := range page.models {
			// The list is the provider's text: an id the config would refuse is
			// not offered, and a label is one bounded line.
			if m.ID == "" || seen[m.ID] || config.CheckModelID(m.ID) != nil {
				continue
			}
			if len(out) == catalogMaxModels {
				return out, true, nil
			}
			seen[m.ID] = true
			m.Label = oneLine(m.Label, catalogMaxLabel)
			out = append(out, m)
		}
		if page.next == nil {
			if len(out) == 0 {
				return nil, false, fmt.Errorf("model list: %s listed no usable model", p.Label)
			}
			return out, false, nil
		}
		for k, v := range page.next {
			query[k] = v
		}
	}
	return out, true, nil
}

// catalogKey is the provider's key for a list read, resolved as a model call's
// is: the environment first, then its Keychain item.
func (w *wired) catalogKey(ctx context.Context, id string, p config.ProviderConfig, envs []string) (string, error) {
	if len(p.KeyEnvs) > 0 {
		envs = p.KeyEnvs
	}
	if len(envs) == 0 {
		return "", fmt.Errorf("model list: %s names no API key variable", p.Label)
	}
	if p.KeychainService == "" {
		for _, name := range envs {
			if v := strings.TrimSpace(os.Getenv(name)); v != "" {
				return v, nil
			}
		}
		return "", fmt.Errorf("model list: %s needs its API key (%s is not set)", p.Label, strings.Join(envs, " or "))
	}
	key, _, why := w.modelKey(ctx, id, envs, p.KeychainService)
	if key == "" {
		if why != "" {
			why = "; " + why
		}
		return "", fmt.Errorf("model list: %s needs its API key (%s is not set%s)", p.Label, strings.Join(envs, " or "), why)
	}
	return key, nil
}

func fetchCatalog(ctx context.Context, d egress.Doer, endpoint string, query url.Values, head http.Header) ([]byte, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, errors.New("the model-list URL is not valid")
	}
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header = head.Clone()
	req.Header.Set("Accept", "application/json")
	resp, err := d.Do(ctx, req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, fmt.Errorf("the key was refused (HTTP %d)", resp.StatusCode)
	case http.StatusNotFound:
		return nil, errors.New("it has no model list at this address (HTTP 404); type the model id")
	default:
		// The body is the provider's text and may echo the request: not shown.
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, catalogMaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > catalogMaxBody {
		return nil, fmt.Errorf("the list is larger than %d MB", catalogMaxBody>>20)
	}
	return body, nil
}

// parseAnthropicModels reads GET /v1/models
// (platform.claude.com/docs/en/api/models/list, read 2026-12-21).
func parseAnthropicModels(b []byte) (catalogPage, error) {
	var r struct {
		Data *[]struct {
			ID           string `json:"id"`
			DisplayName  string `json:"display_name"`
			MaxInput     int    `json:"max_input_tokens"`
			MaxOutput    int    `json:"max_tokens"`
			Capabilities struct {
				Effort map[string]jsontext.Value `json:"effort"`
			} `json:"capabilities"`
		} `json:"data"`
		HasMore bool   `json:"has_more"`
		LastID  string `json:"last_id"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return catalogPage{}, errNotAModelList
	}
	if r.Data == nil {
		return catalogPage{}, errNotAModelList
	}
	var page catalogPage
	for _, m := range *r.Data {
		page.models = append(page.models, catalogModel{ID: m.ID, Label: m.DisplayName,
			ContextWindow: boundTokens(m.MaxInput), MaxOutputTokens: boundTokens(m.MaxOutput), EffortLevels: effortLevels(m.Capabilities.Effort)})
	}
	if r.HasMore && r.LastID != "" {
		page.next = url.Values{"after_id": {r.LastID}}
	}
	return page, nil
}

// parseGeminiModels reads GET /v1beta/models
// (aistudio.google.com/api-reference/models/list-models, read 2026-12-21),
// keeping the models that generate text.
func parseGeminiModels(b []byte) (catalogPage, error) {
	var r struct {
		Models *[]struct {
			Name        string   `json:"name"`
			DisplayName string   `json:"displayName"`
			MaxInput    int      `json:"inputTokenLimit"`
			MaxOutput   int      `json:"outputTokenLimit"`
			Methods     []string `json:"supportedGenerationMethods"`
		} `json:"models"`
		Next string `json:"nextPageToken"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return catalogPage{}, errNotAModelList
	}
	if r.Models == nil {
		return catalogPage{}, errNotAModelList
	}
	var page catalogPage
	for _, m := range *r.Models {
		if slices.Contains(m.Methods, "generateContent") {
			page.models = append(page.models, catalogModel{ID: strings.TrimPrefix(m.Name, "models/"), Label: m.DisplayName,
				ContextWindow: boundTokens(m.MaxInput), MaxOutputTokens: boundTokens(m.MaxOutput)})
		}
	}
	if r.Next != "" {
		page.next = url.Values{"pageToken": {r.Next}}
	}
	return page, nil
}

// parseOpenAIModels reads an OpenAI-compatible GET /models. OpenRouter adds a
// name and per-token prices as decimal strings in USD (its public list, read
// 2026-12-21); others send neither.
func parseOpenAIModels(b []byte) (catalogPage, error) {
	var r struct {
		Data *[]struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Context int    `json:"context_length"`
			Top     struct {
				MaxOutput int `json:"max_completion_tokens"`
			} `json:"top_provider"`
			Pricing struct {
				Prompt     string `json:"prompt"`
				Completion string `json:"completion"`
				Overrides  []struct {
					Prompt     string `json:"prompt"`
					Completion string `json:"completion"`
				} `json:"overrides"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return catalogPage{}, errNotAModelList
	}
	if r.Data == nil {
		return catalogPage{}, errNotAModelList
	}
	var page catalogPage
	for _, m := range *r.Data {
		in, out := usdToNano(m.Pricing.Prompt), usdToNano(m.Pricing.Completion)
		// A long prompt can cost more; metering at the dearest tier only
		// overstates, and the daily cap then refuses early.
		for _, o := range m.Pricing.Overrides {
			in, out = max(in, usdToNano(o.Prompt)), max(out, usdToNano(o.Completion))
		}
		page.models = append(page.models, catalogModel{ID: m.ID, Label: m.Name, InputNanoUSD: in, OutputNanoUSD: out,
			ContextWindow: boundTokens(m.Context), MaxOutputTokens: boundTokens(m.Top.MaxOutput)})
	}
	return page, nil
}

// effortLevels is the levels a capabilities.effort object supports, lowest
// first. It maps a level to {"supported": bool}, beside its own "supported".
func effortLevels(effort map[string]jsontext.Value) []string {
	var out []string
	for _, level := range []string{"low", "medium", "high", "xhigh", "max"} {
		var c struct {
			Supported bool `json:"supported"`
		}
		if json.Unmarshal(effort[level], &c) == nil && c.Supported {
			out = append(out, level)
		}
	}
	return out
}

// boundTokens is n when the config accepts it as a limit, else 0 (not stated).
func boundTokens(n int) int {
	if n < 0 || n > config.MaxModelTokens {
		return 0
	}
	return n
}

var errNotAModelList = errors.New("not a model list")

// usdToNano turns a USD-per-token decimal string into nano-USD, rounded up. A
// missing, negative ("varies"), zero or absurd price is 0: not stated.
func usdToNano(s string) int64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) || f <= 0 {
		return 0
	}
	n := math.Ceil(math.Round(f*1e12) / 1e3)
	if n > config.MaxNanoUSDPerToken {
		return 0
	}
	return int64(n)
}
