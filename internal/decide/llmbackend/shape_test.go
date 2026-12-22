package llmbackend

import (
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Manvi/manvi/llm/anthropic"
	"github.com/bharathvbcr/Manvi/manvi/llm/gemini"
)

// anthropicCaps answers Capability from Manvi's real Anthropic catalogue.
type anthropicCaps struct{ fakeProvider }

func (*anthropicCaps) Name() string { return anthropic.Name }
func (*anthropicCaps) Capability(model string) (llm.Capability, bool) {
	return anthropic.Capability(model)
}

// Opus 5.5 rejects temperature with a 400 and Manvi refuses the request before
// sending; a shaped request must pass the adapter's own pre-flight check.
func TestShapePassesAnthropicPreflight(t *testing.T) {
	for _, model := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"} {
		req := llm.Request{Model: model, MaxTokens: DefaultMaxTokens, Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "q"}}}}}
		Shape(&anthropicCaps{}, &req)
		if req.Temperature != nil {
			t.Errorf("%s: temperature set", model)
		}
		if req.Effort != "low" || req.MaxTokens != DefaultMaxTokens+ReasoningHeadroom {
			t.Errorf("%s: effort %q max %d", model, req.Effort, req.MaxTokens)
		}
		for _, mode := range []anthropic.ThinkingMode{anthropic.ThinkingDefault, anthropic.ThinkingAdaptive} {
			if err := anthropic.ValidateRequest(req, mode); err != nil {
				t.Errorf("%s (%q): %v", model, mode, err)
			}
		}
	}
	// The unshaped request is what the backend used to send, and Manvi refuses it.
	zero := 0.0
	old := llm.Request{Model: "claude-opus-5-5", MaxTokens: DefaultMaxTokens, Temperature: &zero, Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "q"}}}}}
	if anthropic.ValidateRequest(old, anthropic.ThinkingDefault) == nil {
		t.Error("a temperature-0 request should be refused; the test no longer proves the bug")
	}
}

// reasoningCaps is a reasoning Anthropic model with the given output ceiling.
type reasoningCaps struct {
	fakeProvider
	ceiling int
}

func (p *reasoningCaps) Capability(model string) (llm.Capability, bool) {
	return llm.Capability{Provider: "anthropic", Model: model, MaxOutputTokens: p.ceiling,
		SupportsReasoning: true, EffortLevels: []string{"low", "high"}}, true
}

// The reasoning headroom must not push a request over the model's output
// ceiling, which Manvi refuses before sending.
func TestShapeClampsHeadroomToTheOutputCeiling(t *testing.T) {
	for _, tc := range []struct{ ceiling, in, want int }{
		{2048, 1000, 1000 + ReasoningHeadroom}, // fits: full headroom
		{2048, 1500, 2048},                     // clamped to the ceiling
		{2048, 2048, 2048},                     // no room for headroom, budget kept
		{2048, 3000, 3000},                     // already over: left for Manvi to refuse, never lowered
		{0, 1500, 1500 + ReasoningHeadroom},    // no declared ceiling
	} {
		p := &reasoningCaps{ceiling: tc.ceiling}
		req := llm.Request{Model: "m", MaxTokens: tc.in}
		Shape(p, &req)
		if req.MaxTokens != tc.want {
			t.Errorf("ceiling %d, max %d: shaped to %d, want %d", tc.ceiling, tc.in, req.MaxTokens, tc.want)
		}
		c, _ := p.Capability("m")
		if tc.in <= tc.ceiling || tc.ceiling == 0 {
			if err := c.Validate(req); err != nil {
				t.Errorf("ceiling %d, max %d: Manvi refuses the shaped request: %v", tc.ceiling, tc.in, err)
			}
		}
	}
}

func TestShapeKeepsTemperatureZeroElsewhere(t *testing.T) {
	req := llm.Request{Model: "m", MaxTokens: 100}
	Shape(&fakeProvider{}, &req)
	if req.Temperature == nil || *req.Temperature != 0 || req.Effort != "" || req.MaxTokens != 100 {
		t.Errorf("non-anthropic request = %+v", req)
	}
}

// geminiCaps answers Capability from Manvi's real Gemini catalogue.
type geminiCaps struct{ fakeProvider }

func (*geminiCaps) Name() string { return gemini.Name }
func (*geminiCaps) Capability(model string) (llm.Capability, bool) {
	return gemini.Capability(model)
}

func TestShapeAndShapeHighOnGeminiAndAnthropicCapabilities(t *testing.T) {
	// Reasoning Gemini models get low/high effort, headroom, no pinned temperature,
	// and pass Manvi's gemini pre-flight validation.
	for _, model := range []string{"gemini-4-hydrogen", "gemini-3.8-flash", "gemini-2.5-pro"} {
		req := llm.Request{Model: model, MaxTokens: DefaultMaxTokens}
		Shape(&geminiCaps{}, &req)
		if req.Temperature != nil || req.Effort != "low" || req.MaxTokens != DefaultMaxTokens+ReasoningHeadroom {
			t.Errorf("Shape(%s) = temp:%v effort:%q max:%d", model, req.Temperature, req.Effort, req.MaxTokens)
		}
		if err := gemini.ValidateRequest(req); err != nil {
			t.Errorf("Shape(%s) failed gemini.ValidateRequest: %v", model, err)
		}

		hi := llm.Request{Model: model, MaxTokens: DefaultMaxTokens}
		ShapeHigh(&geminiCaps{}, &hi)
		if hi.Temperature != nil || hi.Effort != "high" || hi.MaxTokens != DefaultMaxTokens+ReasoningHeadroom+HighEffortRoom {
			t.Errorf("ShapeHigh(%s) = temp:%v effort:%q max:%d", model, hi.Temperature, hi.Effort, hi.MaxTokens)
		}
		if err := gemini.ValidateRequest(hi); err != nil {
			t.Errorf("ShapeHigh(%s) failed gemini.ValidateRequest: %v", model, err)
		}
	}

	// Non-reasoning Gemini models keep Temperature = 0.0 and untouched MaxTokens.
	for _, model := range []string{"gemini-2.5-flash", "gemini-3.5-flash-lite"} {
		req := llm.Request{Model: model, MaxTokens: DefaultMaxTokens}
		ShapeHigh(&geminiCaps{}, &req)
		if req.Temperature == nil || *req.Temperature != 0 || req.Effort != "" || req.MaxTokens != DefaultMaxTokens {
			t.Errorf("ShapeHigh(%s) = %+v, want temp=0 effort=\"\" max=%d", model, req, DefaultMaxTokens)
		}
		if err := gemini.ValidateRequest(req); err != nil {
			t.Errorf("ShapeHigh(%s) failed gemini.ValidateRequest: %v", model, err)
		}
	}

	// Non-reasoning Anthropic model (claude-haiku-4-5) rejects sampling so
	// Temperature stays nil, while Effort stays empty and MaxTokens unchanged.
	haiku45 := llm.Request{Model: "claude-haiku-4-5", MaxTokens: DefaultMaxTokens,
		Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "q"}}}}}
	ShapeHigh(&anthropicCaps{}, &haiku45)
	if haiku45.Temperature != nil || haiku45.Effort != "" || haiku45.MaxTokens != DefaultMaxTokens {
		t.Errorf("ShapeHigh(claude-haiku-4-5) = %+v", haiku45)
	}
	if err := anthropic.ValidateRequest(haiku45, anthropic.ThinkingDefault); err != nil {
		t.Errorf("ShapeHigh(claude-haiku-4-5) failed anthropic.ValidateRequest: %v", err)
	}

	// Reasoning Anthropic model under ShapeHigh gets "high" and both rooms.
	opus := llm.Request{Model: "claude-opus-5-5", MaxTokens: DefaultMaxTokens,
		Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: "q"}}}}}
	ShapeHigh(&anthropicCaps{}, &opus)
	if opus.Temperature != nil || opus.Effort != "high" || opus.MaxTokens != DefaultMaxTokens+ReasoningHeadroom+HighEffortRoom {
		t.Errorf("ShapeHigh(claude-opus-5-5) = temp:%v effort:%q max:%d", opus.Temperature, opus.Effort, opus.MaxTokens)
	}
	if err := anthropic.ValidateRequest(opus, anthropic.ThinkingAdaptive); err != nil {
		t.Errorf("ShapeHigh(claude-opus-5-5) failed anthropic.ValidateRequest: %v", err)
	}
}

type customCapProvider struct {
	fakeProvider
	cap llm.Capability
	ok  bool
}

func (p *customCapProvider) Capability(string) (llm.Capability, bool) { return p.cap, p.ok }

func TestShapeAndShapeHighEdgeCases(t *testing.T) {
	// Custom non-Anthropic reasoning provider with zero ceiling and low/high levels.
	p := &customCapProvider{
		cap: llm.Capability{Provider: "custom", Model: "r1", MaxOutputTokens: 0, SupportsReasoning: true, EffortLevels: []string{"low", "high"}},
		ok:  true,
	}
	req := llm.Request{Model: "r1", MaxTokens: 512}
	Shape(p, &req)
	if req.Temperature != nil || req.Effort != "low" || req.MaxTokens != 512+ReasoningHeadroom {
		t.Errorf("Shape(custom) = temp:%v effort:%q max:%d", req.Temperature, req.Effort, req.MaxTokens)
	}
	hi := llm.Request{Model: "r1", MaxTokens: 512}
	ShapeHigh(p, &hi)
	if hi.Temperature != nil || hi.Effort != "high" || hi.MaxTokens != 512+ReasoningHeadroom+HighEffortRoom {
		t.Errorf("ShapeHigh(custom) = temp:%v effort:%q max:%d", hi.Temperature, hi.Effort, hi.MaxTokens)
	}

	// Reasoning model without "high" keeps Shape's effort and budget.
	noHigh := &customCapProvider{
		cap: llm.Capability{Provider: "custom", Model: "r-mid", MaxOutputTokens: 8192, SupportsReasoning: true, EffortLevels: []string{"low", "medium"}},
		ok:  true,
	}
	sreq := llm.Request{Model: "r-mid", MaxTokens: 512}
	ShapeHigh(noHigh, &sreq)
	if sreq.Effort != "low" || sreq.MaxTokens != 512+ReasoningHeadroom {
		t.Errorf("ShapeHigh(no-high) = effort:%q max:%d", sreq.Effort, sreq.MaxTokens)
	}

	// Tight ceiling clamps HighEffortRoom too.
	tight := &customCapProvider{
		cap: llm.Capability{Provider: "custom", Model: "r-tight", MaxOutputTokens: 2048, SupportsReasoning: true, EffortLevels: []string{"low", "high"}},
		ok:  true,
	}
	treq := llm.Request{Model: "r-tight", MaxTokens: 512}
	ShapeHigh(tight, &treq)
	if treq.Effort != "high" || treq.MaxTokens != 2048 {
		t.Errorf("ShapeHigh(tight) = effort:%q max:%d, want high / 2048", treq.Effort, treq.MaxTokens)
	}

	// Unknown model keeps Temperature = 0.0 and untouched MaxTokens.
	unk := &customCapProvider{ok: false}
	ureq := llm.Request{Model: "unknown", MaxTokens: 128}
	ShapeHigh(unk, &ureq)
	if ureq.Temperature == nil || *ureq.Temperature != 0 || ureq.Effort != "" || ureq.MaxTokens != 128 {
		t.Errorf("ShapeHigh(unknown) = %+v", ureq)
	}

	// Nil provider or nil request does not panic.
	nreq := llm.Request{Model: "m", MaxTokens: 64}
	ShapeHigh(nil, &nreq)
	if nreq.Temperature == nil || *nreq.Temperature != 0 || nreq.MaxTokens != 64 {
		t.Errorf("ShapeHigh(nil provider) = %+v", nreq)
	}
	ShapeHigh(p, nil)
}
